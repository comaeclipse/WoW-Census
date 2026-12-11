package foreverpulse

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"regexp"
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

// WhoCapture carries the reviewed export with exact original bytes, as the
// legacy importer requires. Channel rosters and scan cells are never /who rows.
type WhoCapture struct {
	Raw     []byte          `json:"raw"`
	Summary json.RawMessage `json:"summary"`
	CSV     string          `json:"csv"`
}
type batch struct {
	ID          string
	First, Last time.Time
	Reason      string
}
type sighting struct {
	Batch, Name, Class, Race, Guild, Zone string
	Level                                 int64
}

var batchID = regexp.MustCompile(`^[0-9a-f-]{36}$`)

func PrepareWho(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Edition != "forever" {
		return nil, fmt.Errorf("/who edition must be Forever")
	}
	var capture WhoCapture
	d := json.NewDecoder(bytes.NewReader(in.Payload))
	d.DisallowUnknownFields()
	if err := d.Decode(&capture); err != nil {
		return nil, err
	}
	summary, err := source.Object(capture.Summary)
	if err != nil {
		return nil, err
	}
	digest := staging.Hash(capture.Raw)
	scope := source.Map(summary["scope"])
	if len(capture.Raw) == 0 || digest != source.Text(summary["source_sha256"]) {
		return nil, fmt.Errorf("reviewed source SHA mismatch")
	}
	if source.Int(scope["realm_id"]) != 6798 || source.Text(scope["realm_name"]) != "CAMWOW US1 Realm 2 PvP" || source.Text(scope["faction"]) != "Alliance" || source.Text(scope["region"]) != "1" || source.Text(scope["environment"]) != "live" {
		return nil, fmt.Errorf("unexpected reviewed /who scope")
	}
	scopeID := "6798-PVP-Alliance"
	reader := csv.NewReader(strings.NewReader(capture.CSV))
	records, err := reader.ReadAll()
	if err != nil || len(records) < 2 {
		return nil, fmt.Errorf("invalid reviewed /who CSV")
	}
	if len(records) > 500000 {
		return nil, fmt.Errorf("/who observation budget exceeded")
	}
	header := map[string]int{}
	for i, k := range records[0] {
		header[k] = i
	}
	required := []string{"scope_id", "batch_id", "name", "class", "race", "level", "guild", "player_zone", "batch_start_utc", "batch_end_utc", "batch_close_reason"}
	for _, k := range required {
		if _, ok := header[k]; !ok {
			return nil, fmt.Errorf("missing /who field %s", k)
		}
	}
	batches := map[string]batch{}
	seen := map[string]bool{}
	var rows []sighting
	for _, rec := range records[1:] {
		field := func(k string) string { return rec[header[k]] }
		id, name := field("batch_id"), field("name")
		if field("scope_id") != scopeID || !batchID.MatchString(id) || name == "" || field("class") == "" || field("race") == "" {
			return nil, fmt.Errorf("invalid reviewed /who identity")
		}
		key := id + ":" + name
		if seen[key] {
			return nil, fmt.Errorf("duplicate reviewed sighting")
		}
		seen[key] = true
		level, e := strconv.ParseInt(field("level"), 10, 64)
		if e != nil || level < 1 || level > 90 {
			return nil, fmt.Errorf("invalid /who level")
		}
		start, e := time.Parse(time.RFC3339Nano, field("batch_start_utc"))
		end, f := time.Parse(time.RFC3339Nano, field("batch_end_utc"))
		if e != nil || f != nil || start.After(end) {
			return nil, fmt.Errorf("invalid reviewed batch time")
		}
		b := batch{id, start, end, field("batch_close_reason")}
		if old, ok := batches[id]; ok && (!old.First.Equal(start) || !old.Last.Equal(end) || old.Reason != b.Reason) {
			return nil, fmt.Errorf("conflicting reviewed batch metadata")
		}
		batches[id] = b
		rows = append(rows, sighting{id, name, field("class"), field("race"), field("guild"), field("player_zone"), level})
	}
	if int64(len(rows)) != source.Int(summary["who_rows"]) || int64(len(batches)) != source.Int(summary["who_batches"]) {
		return nil, fmt.Errorf("reviewed counts differ from summary")
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Batch != b.Batch {
			return a.Batch < b.Batch
		}
		return a.Name < b.Name
	})
	plans := []ingest.Apply{func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var oldRows, oldBatches int64
		err := tx.QueryRow(ctx, `SELECT row_count,batch_count FROM marketlens_import.external_who_sources WHERE sha256=$1`, digest).Scan(&oldRows, &oldBatches)
		if err != nil && err != pgx.ErrNoRows {
			return 0, err
		}
		if err == nil && (oldRows != int64(len(rows)) || oldBatches != int64(len(batches))) {
			return 0, fmt.Errorf("source already has different reviewed counts")
		}
		_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.external_who_sources(sha256,addon,addon_version,scope_id,realm_id,realm_name,region,faction,row_count,batch_count) VALUES($1,'ForeverPulse','4.6.0',$2,6798,'CAMWOW US1 Realm 2 PvP','us','Alliance',$3,$4) ON CONFLICT DO NOTHING`, digest, scopeID, len(rows), len(batches))
		return 0, err
	}}
	ids := make([]string, 0, len(batches))
	for id := range batches {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		b := batches[id]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			var first, last time.Time
			var reason string
			err := tx.QueryRow(ctx, `SELECT first_observed_at,last_observed_at,close_reason FROM marketlens_import.external_who_batches WHERE scope_id=$1 AND batch_id=$2 FOR UPDATE`, scopeID, b.ID).Scan(&first, &last, &reason)
			if err != nil && err != pgx.ErrNoRows {
				return 0, err
			}
			if err == nil {
				if !first.Equal(b.First) || !last.Equal(b.Last) || reason != b.Reason {
					return 0, fmt.Errorf("conflicting existing batch evidence")
				}
				return 0, nil
			}
			_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.external_who_batches VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, scopeID, b.ID, b.First, b.Last, b.Reason, digest)
			return 0, err
		})
	}
	for start := 0; start < len(rows); start += 100 {
		end := min(start+100, len(rows))
		batch := rows[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			inputs := make([]identity.Character, len(batch))
			for i, r := range batch {
				inputs[i] = identity.Character{Edition: "forever", Region: "us", Name: r.Name}
			}
			ids, err := identity.ResolveCharacters(ctx, tx, inputs)
			if err != nil {
				return 0, err
			}
			var changed int64
			var activity source.Activity
			keys := []string{}
			for i, r := range batch {
				var class, race, guild, zone string
				var level int64
				err = tx.QueryRow(ctx, `SELECT class,race,level,guild,player_zone FROM marketlens_import.external_who_sightings WHERE scope_id=$1 AND batch_id=$2 AND name=$3 FOR UPDATE`, scopeID, r.Batch, r.Name).Scan(&class, &race, &level, &guild, &zone)
				if err != nil && err != pgx.ErrNoRows {
					return 0, err
				}
				if err == nil {
					if class != r.Class || race != r.Race || level != r.Level || guild != r.Guild || zone != r.Zone {
						return 0, fmt.Errorf("conflicting existing sighting evidence")
					}
					continue
				}
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.external_who_sightings(scope_id,batch_id,name,class,race,level,guild,player_zone,source_sha256,identity_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, scopeID, r.Batch, r.Name, r.Class, r.Race, r.Level, r.Guild, r.Zone, digest, ids[i])
				if err != nil {
					return 0, err
				}
				changed += tag.RowsAffected()
				if tag.RowsAffected() > 0 {
					var last time.Time
					if err := tx.QueryRow(ctx, `SELECT last_observed_at FROM marketlens_import.external_who_batches WHERE scope_id=$1 AND batch_id=$2`, scopeID, r.Batch).Scan(&last); err != nil {
						return 0, err
					}
					activity.Add(ids[i], last.Unix())
					keys = append(keys, strconv.FormatInt(ids[i], 10))
				}
			}
			if err := activity.Record(ctx, tx, "forever", true); err != nil {
				return 0, err
			}
			return changed, feed.Emit(ctx, tx, "character", "forever", keys)
		})
	}
	plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.local_source_files(sha256,relative_path,source_modified_utc,bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, digest, "external/foreverpulse-"+digest[:12]+"/ForeverPulse.lua", time.Now().UTC().Format(time.RFC3339), len(capture.Raw))
		return 0, err
	})
	return plans, nil
}
