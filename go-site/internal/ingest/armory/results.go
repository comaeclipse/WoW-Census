package armory

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

const ResponseKind = "armory_response_v1"

type Result struct {
	Source         string                     `json:"source"`
	Region         string                     `json:"region"`
	Realm          string                     `json:"realm"`
	Name           string                     `json:"name"`
	RealmSlug      string                     `json:"realm_slug"`
	NameSlug       string                     `json:"name_slug"`
	Slug           string                     `json:"slug"`
	PublicID       string                     `json:"public_id"`
	Status         int                        `json:"status"`
	Profile        json.RawMessage            `json:"profile"`
	Endpoints      map[string]json.RawMessage `json:"endpoints"`
	EndpointStatus json.RawMessage            `json:"endpoint_status"`
	FetchedAt      time.Time                  `json:"fetched_at"`
	RunID          int64                      `json:"run_id"`
	Job            string                     `json:"job"`
	CharacterID    int64                      `json:"character_id,omitempty"`
}

var endpointColumns = map[string]string{"specializations": "specializations_json", "equipment": "equipment_json", "statistics": "statistics_json", "professions": "professions_json", "achievements": "achievements_json", "reputations": "reputations_json", "pvp-summary": "pvp_summary_json", "appearance": "appearance_json", "character-media": "character_media_json", "titles": "titles_json", "mounts": "mounts_json", "hunter-pets": "hunter_pets_json"}

func PrepareResult(ctx context.Context, in staging.Submission) (ingest.Apply, error) {
	var r Result
	d := json.NewDecoder(strings.NewReader(string(in.Payload)))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return nil, err
	}
	if r.Source != in.Edition || r.Region == "" || r.Name == "" || r.FetchedAt.IsZero() {
		return nil, fmt.Errorf("incomplete Armory capture")
	}
	if r.Status != 200 {
		return func(ctx context.Context, tx pgx.Tx) (int64, error) { return 0, finishAttempt(ctx, tx, r) }, nil
	}
	p, err := source.Object(r.Profile)
	if err != nil {
		return nil, err
	}
	characterID := source.Int(p["id"])
	if characterID <= 0 {
		return nil, fmt.Errorf("missing character id")
	}
	normalized := map[string]json.RawMessage{}
	for key, body := range r.Endpoints {
		key = strings.ReplaceAll(key, "_", "-")
		if endpointColumns[key] == "" {
			return nil, fmt.Errorf("unsupported Armory endpoint")
		}
		if _, err := source.Object(body); err != nil {
			return nil, err
		}
		normalized[key] = body
	}
	r.Endpoints = normalized
	if len(r.EndpointStatus) == 0 {
		r.EndpointStatus = json.RawMessage(`{}`)
	}
	var base ingest.Apply
	if r.Source != "forever" {
		b, _ := json.Marshal([]Record{{Source: r.Source, PublicID: r.PublicID, Region: r.Region, Realm: r.Realm, RealmSlug: r.RealmSlug, Name: r.Name, NameSlug: r.NameSlug, FetchedAt: r.FetchedAt, Profile: r.Profile}})
		base, err = Prepare(ctx, staging.Submission{ID: in.ID, Edition: r.Source, Payload: b})
		if err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var changed int64
		var id int64
		if r.Source == "forever" {
			ids, err := identity.ResolveCharacters(ctx, tx, []identity.Character{{Edition: r.Source, Region: r.Region, Name: fullName(p)}})
			if err != nil {
				return 0, err
			}
			id = ids[0]
			var owner int64
			var checked time.Time
			err = tx.QueryRow(ctx, `SELECT character_id,COALESCE(checked_at,fetched_at) FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND lower(full_name)=lower($2) FOR UPDATE`, r.Region, fullName(p)).Scan(&owner, &checked)
			if err != nil && err != pgx.ErrNoRows {
				return 0, err
			}
			if err == nil && !r.FetchedAt.After(checked) {
				if owner != characterID {
					r.Status = 409
				}
				return 0, finishAttempt(ctx, tx, r)
			}
		} else {
			n, err := base(ctx, tx)
			if err != nil {
				return 0, err
			}
			changed += n
			var checked time.Time
			err = tx.QueryRow(ctx, `SELECT identity_id,checked_at FROM marketlens_import.character_armory_profiles WHERE source_game=$1 AND region=$2 AND character_id=$3`, r.Source, r.Region, characterID).Scan(&id, &checked)
			if err == pgx.ErrNoRows {
				return 0, finishAttempt(ctx, tx, r)
			}
			if err != nil {
				return 0, err
			}
			if checked.After(r.FetchedAt) {
				return 0, finishAttempt(ctx, tx, r)
			}
		}
		// Preserve missing standard endpoint bodies from the most recent source
		// snapshot, as Python's preserve_missing=True does; do not rewrite them.
		bodies := map[string]any{}
		if r.Source != "forever" {
			for endpoint, col := range endpointColumns {
				if endpoint == "titles" || endpoint == "mounts" || endpoint == "hunter-pets" {
					continue
				}
				if _, ok := r.Endpoints[endpoint]; ok {
					continue
				}
				var old []byte
				err := tx.QueryRow(ctx, "SELECT "+col+" FROM marketlens_import.character_armory_snapshots WHERE source_game=$1 AND region=$2 AND character_id=$3 AND "+col+" IS NOT NULL AND snapshot_at<$4 ORDER BY snapshot_at DESC LIMIT 1", r.Source, r.Region, characterID, r.FetchedAt).Scan(&old)
				if err != nil && err != pgx.ErrNoRows {
					return 0, err
				}
				if len(old) > 0 {
					bodies[col] = string(old)
				}
			}
		}
		endpoints := make([]string, 0, len(r.Endpoints))
		for k := range r.Endpoints {
			endpoints = append(endpoints, k)
		}
		sort.Strings(endpoints)
		anyDocument := false
		profileChanged := false
		inspectChanged := false
		professionChanged := false
		docs := append([]string{"profile"}, endpoints...)
		for _, endpoint := range docs {
			raw := r.Profile
			if endpoint != "profile" {
				raw = r.Endpoints[endpoint]
			}
			doc, err := source.Object(raw)
			if err != nil {
				return 0, err
			}
			var oldHash string
			var checked time.Time
			err = tx.QueryRow(ctx, `SELECT content_sha256,checked_at FROM marketlens_import.ingest_armory_documents WHERE source_game=$1 AND region=$2 AND character_id=$3 AND endpoint=$4 FOR UPDATE`, r.Source, r.Region, characterID, endpoint).Scan(&oldHash, &checked)
			if err != nil && err != pgx.ErrNoRows {
				return 0, err
			}
			if err == nil && !r.FetchedAt.After(checked) {
				continue
			}
			hash := source.Hash(doc)
			if oldHash != hash {
				if _, err = source.Upsert(ctx, tx, "ingest_armory_documents", []string{"source_game", "region", "character_id", "endpoint"}, map[string]any{"source_game": r.Source, "region": r.Region, "character_id": characterID, "endpoint": endpoint, "content_sha256": hash, "checked_at": r.FetchedAt, "document": string(raw)}, "excluded.checked_at>ingest_armory_documents.checked_at"); err != nil {
					return 0, err
				}
				anyDocument = true
				if endpoint == "profile" {
					profileChanged = true
				}
				if endpoint == "equipment" || endpoint == "specializations" {
					inspectChanged = true
				}
				if endpoint == "professions" {
					professionChanged = true
				}
			} else {
				if _, err = tx.Exec(ctx, `UPDATE marketlens_import.ingest_armory_documents SET checked_at=$5 WHERE source_game=$1 AND region=$2 AND character_id=$3 AND endpoint=$4 AND checked_at<$5`, r.Source, r.Region, characterID, endpoint, r.FetchedAt); err != nil {
					return 0, err
				}
			}
			if endpoint != "profile" {
				bodies[endpointColumns[endpoint]] = string(raw)
			}
		}
		if r.Source == "forever" {
			n, err := storeForever(ctx, tx, in, r, p, id, profileChanged)
			if err != nil {
				return 0, err
			}
			changed += n
		}
		if anyDocument {
			guild := source.Map(p["guild"])
			slug, realm := source.Text(guild["slug"]), r.RealmSlug
			if r.Source == "forever" {
				realm = ""
			}
			if gr := source.Text(source.Map(guild["realm"])["slug"]); gr != "" {
				realm = gr
			}
			if slug == "" && r.Source == "mop-classic" {
				slug = strings.Join(strings.Fields(strings.ToLower(source.Text(guild["name"]))), "-")
			}
			if slug != "" && (r.Source == "forever" || r.Source == "mop-classic") {
				if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_discovery_guild_queue(source,region,realm,slug) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, r.Source, r.Region, realm, slug); err != nil {
					return 0, err
				}
			}
			row := map[string]any{"region": r.Region, "character_id": characterID, "snapshot_at": r.FetchedAt, "profile_json": string(r.Profile), "endpoint_status_json": string(r.EndpointStatus)}
			for _, col := range endpointColumns {
				if r.Source != "forever" && (col == "titles_json" || col == "mounts_json" || col == "hunter_pets_json") {
					continue
				}
				row[col] = bodies[col]
			}
			table := "character_armory_snapshots"
			keys := []string{"source_game", "region", "character_id", "snapshot_at"}
			if r.Source == "forever" {
				table = "forever_armory_snapshots"
				keys = []string{"region", "character_id", "snapshot_at"}
				row["run_id"] = r.RunID
				row["last_login_at"] = source.Login(p["last_login_timestamp"])
			} else {
				row["source_game"] = r.Source
			}
			n, err := source.Upsert(ctx, tx, table, keys, row, "")
			if err != nil {
				return 0, err
			}
			changed += n
			if err = storeEquipmentAndTalents(ctx, tx, r, characterID); err != nil {
				return 0, err
			}
			for kind, yes := range map[string]bool{"armory_profile": true, "character": profileChanged, "inspect": inspectChanged, "profession": professionChanged} {
				if yes {
					if err = feed.Emit(ctx, tx, kind, r.Source, []string{strconv.FormatInt(id, 10)}); err != nil {
						return 0, err
					}
				}
			}
		}
		return changed, finishAttempt(ctx, tx, r)
	}, nil
}

func fullName(p map[string]any) string {
	full := source.Text(p["name_search"])
	if full == "" {
		full = source.Text(p["name"]) + " " + source.Text(p["surname"])
	}
	return strings.Join(strings.Fields(full), " ")
}
func finishAttempt(ctx context.Context, tx pgx.Tx, r Result) error {
	due := r.FetchedAt.Add(time.Hour)
	switch r.Status {
	case 200, 403, 404, 409:
		due = r.FetchedAt.Add(7 * 24 * time.Hour)
	}
	var err error
	if r.Job != "professions" {
		_, err = tx.Exec(ctx, `UPDATE marketlens_import.hourly_armory_queue SET due_at=$5,last_status=$6 WHERE source=$1 AND region=$2 AND realm_key=lower($3) AND name_key=lower($4) AND due_at<$5`, r.Source, r.Region, r.Realm, r.Name, due, r.Status)
		if err != nil {
			return err
		}
	}
	if r.Job == "professions" {
		_, err = source.Upsert(ctx, tx, "forever_profession_checks", []string{"region", "character_id"}, map[string]any{"region": r.Region, "character_id": r.CharacterID, "status": r.Status, "checked_at": r.FetchedAt}, "excluded.checked_at>forever_profession_checks.checked_at")
		if err != nil {
			return err
		}
		due = r.FetchedAt.Add(23 * time.Hour)
		if r.Status == 404 {
			due = r.FetchedAt.Add(7 * 24 * time.Hour)
		}
		_, err = tx.Exec(ctx, `UPDATE marketlens_import.ingest_profession_queue SET due_at=$3,last_status=$4,last_sample_at=CASE WHEN $4=200 THEN $5 ELSE last_sample_at END WHERE region=$1 AND character_id=$2 AND due_at<$3`, r.Region, r.CharacterID, due, r.Status, r.FetchedAt)
	}
	return err
}
