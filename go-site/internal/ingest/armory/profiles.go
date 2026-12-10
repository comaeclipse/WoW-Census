// Package armory imports bounded Blizzard profile batches. Fetching and the
// additional endpoint snapshots are separate adapters; unsupported data is
// rejected, never acknowledged as if it had been imported.
package armory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

const Kind = "blizzard_profiles_v1"
const MaxBatch = 100

// Record matches sync-character-armory.py's collected profile fields, with
// the existing public id explicitly supplied. It is not a stable identity id.
type Record struct {
	Source    string          `json:"source"`
	PublicID  string          `json:"public_id"`
	Region    string          `json:"region"`
	Realm     string          `json:"realm"`
	RealmSlug string          `json:"realm_slug"`
	Name      string          `json:"name"`
	NameSlug  string          `json:"name_slug"`
	FetchedAt time.Time       `json:"fetched_at"`
	Profile   json.RawMessage `json:"profile"`
}

type named struct {
	ID   *int64  `json:"id"`
	Name *string `json:"name"`
	Slug string  `json:"slug"`
}
type profile struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Realm        named  `json:"realm"`
	Class        named  `json:"character_class"`
	Race         named  `json:"race"`
	Faction      named  `json:"faction"`
	Gender       named  `json:"gender"`
	Guild        named  `json:"guild"`
	Level        *int   `json:"level"`
	AverageIL    *int   `json:"average_item_level"`
	EquippedIL   *int   `json:"equipped_item_level"`
	Achievements *int   `json:"achievement_points"`
	LastLogin    *int64 `json:"last_login_timestamp"`
}

type prepared struct {
	record Record
	p      profile
	hash   string
}
type Resolve func(context.Context, pgx.Tx, []identity.Character) ([]int64, error)

// Prepare uses the real shared identity API. Until migration 1002 lands an
// attempted import returns ErrNotReady and the worker retains its submission.
func Prepare(ctx context.Context, in staging.Submission) (ingest.Apply, error) {
	return prepare(ctx, in, identity.ResolveCharacters)
}

func prepare(_ context.Context, in staging.Submission, resolve Resolve) (ingest.Apply, error) {
	if len(in.Payload) > 8<<20 {
		return nil, fmt.Errorf("profile batch exceeds 8 MiB")
	}
	var records []Record
	d := json.NewDecoder(bytes.NewReader(in.Payload))
	d.DisallowUnknownFields()
	if err := d.Decode(&records); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("trailing profile batch data")
	}
	if len(records) == 0 || len(records) > MaxBatch {
		return nil, fmt.Errorf("profile batch must have 1..%d rows", MaxBatch)
	}
	batch := make([]prepared, 0, len(records))
	seen := map[string]bool{}
	for _, r := range records {
		switch r.Source {
		case "retail", "mop-classic", "classic-progression", "classic", "sod", "hardcore":
		default:
			return nil, fmt.Errorf("unsupported Blizzard source %q", r.Source)
		}
		switch r.Region {
		case "us", "eu", "kr", "tw", "cn":
		default:
			return nil, fmt.Errorf("invalid region")
		}
		if r.Source != in.Edition || r.Realm == "" || r.Name == "" || r.RealmSlug == "" || r.NameSlug == "" || r.FetchedAt.IsZero() {
			return nil, fmt.Errorf("incomplete or mismatched source metadata")
		}
		if len(r.PublicID) != 12 {
			return nil, fmt.Errorf("existing public id must have 12 digits")
		}
		for _, c := range r.PublicID {
			if c < '0' || c > '9' {
				return nil, fmt.Errorf("invalid public id")
			}
		}
		var p profile
		if err := json.Unmarshal(r.Profile, &p); err != nil {
			return nil, err
		}
		if p.ID <= 0 {
			return nil, fmt.Errorf("missing Blizzard character id")
		}
		if p.Name != "" {
			r.Name = p.Name
		}
		if p.Realm.Name != nil {
			r.Realm = *p.Realm.Name
		}
		if p.Realm.Slug != "" {
			r.RealmSlug = p.Realm.Slug
		}
		if r.Name == "" || r.Realm == "" {
			return nil, fmt.Errorf("empty character identity")
		}
		// Canonical JSON excludes object key order/whitespace from change detection
		// while retaining exact numeric literals, unlike float64 decoding.
		var document any
		decoder := json.NewDecoder(bytes.NewReader(r.Profile))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			return nil, err
		}
		canonical, err := json.Marshal(document)
		if err != nil {
			return nil, err
		}
		key := r.Region + ":" + strconv.FormatInt(p.ID, 10)
		if seen[key] {
			return nil, fmt.Errorf("duplicate character in batch")
		}
		seen[key] = true
		batch = append(batch, prepared{r, p, staging.Hash(canonical)})
	}
	sort.Slice(batch, func(i, j int) bool {
		a, b := batch[i], batch[j]
		if a.record.Region != b.record.Region {
			return a.record.Region < b.record.Region
		}
		return a.p.ID < b.p.ID
	})
	return func(ctx context.Context, tx pgx.Tx) (int64, error) {
		characters := make([]identity.Character, len(batch))
		for i, v := range batch {
			characters[i] = identity.Character{Edition: v.record.Source, Region: v.record.Region, Realm: v.record.Realm, Name: v.record.Name, ArmoryID: v.p.ID}
		}
		ids, err := resolve(ctx, tx, characters)
		if err != nil {
			return 0, err
		}
		if len(ids) != len(batch) {
			return 0, fmt.Errorf("identity result length mismatch")
		}
		var keys []string
		for i, v := range batch {
			if ids[i] <= 0 {
				return 0, fmt.Errorf("invalid shared identity id")
			}
			r, p := v.record, v.p
			var login *time.Time
			if p.LastLogin != nil {
				value := time.UnixMilli(*p.LastLogin)
				login = &value
			}
			var id int64
			err = tx.QueryRow(ctx, `INSERT INTO marketlens_import.character_armory_profiles
			 (source_game,public_id,region,character_id,realm_id,realm_name,realm_slug,name,name_slug,level,
			 class_id,class_name,race_id,race_name,faction,gender,guild_name,average_item_level,
			 equipped_item_level,achievement_points,last_login_at,fetched_at,profile_json,identity_id,content_sha256,checked_at)
			 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$22)
			 ON CONFLICT(source_game,region,character_id) DO UPDATE SET
			 public_id=excluded.public_id,realm_id=excluded.realm_id,realm_name=excluded.realm_name,
			 realm_slug=excluded.realm_slug,name=excluded.name,name_slug=excluded.name_slug,level=excluded.level,
			 class_id=excluded.class_id,class_name=excluded.class_name,race_id=excluded.race_id,race_name=excluded.race_name,
			 faction=excluded.faction,gender=excluded.gender,guild_name=excluded.guild_name,
			 average_item_level=excluded.average_item_level,equipped_item_level=excluded.equipped_item_level,
			 achievement_points=excluded.achievement_points,last_login_at=excluded.last_login_at,
			 fetched_at=excluded.fetched_at,profile_json=excluded.profile_json,identity_id=excluded.identity_id,
			 content_sha256=excluded.content_sha256,checked_at=excluded.checked_at
			 WHERE excluded.fetched_at>COALESCE(character_armory_profiles.checked_at,character_armory_profiles.fetched_at)
			 AND (character_armory_profiles.content_sha256,character_armory_profiles.public_id,
			 character_armory_profiles.realm_name,character_armory_profiles.realm_slug,character_armory_profiles.name,
			 character_armory_profiles.name_slug,character_armory_profiles.identity_id)
			 IS DISTINCT FROM (excluded.content_sha256,excluded.public_id,excluded.realm_name,excluded.realm_slug,
			 excluded.name,excluded.name_slug,excluded.identity_id)
			 RETURNING identity_id`, r.Source, r.PublicID, r.Region, p.ID, p.Realm.ID, r.Realm, r.RealmSlug, r.Name, r.NameSlug, p.Level,
				p.Class.ID, p.Class.Name, p.Race.ID, p.Race.Name, p.Faction.Name, p.Gender.Name, p.Guild.Name, p.AverageIL, p.EquippedIL,
				p.Achievements, login, r.FetchedAt, string(r.Profile), ids[i], v.hash).Scan(&id)
			if err == nil {
				keys = append(keys, strconv.FormatInt(id, 10))
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return 0, err
			}
			// Even an unchanged fetch advances the freshness watermark. An older
			// differing document must never overwrite a newer successful check.
			if errors.Is(err, pgx.ErrNoRows) {
				_, err = tx.Exec(ctx, `UPDATE marketlens_import.character_armory_profiles SET checked_at=$4
				 WHERE source_game=$1 AND region=$2 AND character_id=$3
				 AND $4>COALESCE(checked_at,fetched_at)`, r.Source, r.Region, p.ID, r.FetchedAt)
				if err != nil {
					return 0, err
				}
			}
		}
		if err := feed.Emit(ctx, tx, "armory_profile", in.Edition, keys); err != nil {
			return 0, err
		}
		if err := feed.Emit(ctx, tx, "character", in.Edition, keys); err != nil {
			return 0, err
		}
		return int64(len(keys)), nil
	}, nil
}
