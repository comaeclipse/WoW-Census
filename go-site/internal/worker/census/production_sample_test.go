package census

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

// Restore actual production DDL and a bounded read-only source capture into a
// fresh disposable PG16 database. Private captures never belong in Git.
func TestProductionSchemaSample(t *testing.T) {
	dir := os.Getenv("WC_PRODUCTION_SAMPLE_DIR")
	if dir == "" {
		t.Skip("set WC_PRODUCTION_SAMPLE_DIR to private schema/sample capture")
	}
	ctx := context.Background()
	var d *testkit.DB
	if target := os.Getenv("WC_PRODUCTION_EXISTING_DATABASE_URL"); target != "" {
		u, err := url.Parse(target)
		if err != nil || !strings.HasPrefix(strings.TrimPrefix(u.Path, "/"), "wc_compat_") {
			t.Fatal("existing compatibility target must be an isolated wc_compat_* database")
		}
		pool, err := pgxpool.New(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		var actual string
		if err = pool.QueryRow(ctx, `SELECT current_database()`).Scan(&actual); err != nil || actual != strings.TrimPrefix(u.Path, "/") {
			t.Fatal("compatibility target differs", err)
		}
		d = &testkit.DB{Pool: pool}
		d.Exec(t, `CREATE SCHEMA IF NOT EXISTS wc; CREATE SCHEMA IF NOT EXISTS marketlens_import`)
	} else {
		d = testkit.New(t)
	}
	var version int
	if err := d.Pool.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil || version/10000 != 16 {
		t.Fatal("production compatibility requires PG16", version, err)
	}
	schema, err := os.ReadFile(filepath.Join(dir, "production-schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sample.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sample struct {
		Tables     map[string][]json.RawMessage `json:"tables"`
		Reference  []json.RawMessage            `json:"reference"`
		CapturedAt string                       `json:"captured_at"`
	}
	if err = json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `DROP SCHEMA wc CASCADE; DROP SCHEMA marketlens_import CASCADE; CREATE EXTENSION IF NOT EXISTS pg_stat_statements; CREATE EXTENSION IF NOT EXISTS pgstattuple`)
	lines := []string{}
	for _, line := range strings.Split(string(schema), "\n") {
		if !strings.HasPrefix(line, `\restrict`) && !strings.HasPrefix(line, `\unrestrict`) {
			lines = append(lines, line)
		}
	}
	if _, err = d.Pool.Exec(ctx, strings.Join(lines, "\n")); err != nil {
		t.Fatal("actual production schema restore", err)
	}
	tables := []string{"wc.character_identity", "wc.character_name", "wc.legacy_identity", "marketlens_import.ingest_character_identity", "marketlens_import.characters", "marketlens_import.character_observations", "marketlens_import.character_location_observations", "marketlens_import.datasets", "marketlens_import.census_collection_realms", "wc.collection_alias", "wc.feed_consumer"}
	err = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role=replica`); err != nil {
			return err
		}
		for _, table := range tables {
			rows := sample.Tables[table]
			if len(rows) >= 20000 {
				t.Fatalf("source capture exceeded its completeness bound: %s", table)
			}
			for start := 0; start < len(rows); start += 100 {
				data, err := json.Marshal(rows[start:min(start+100, len(rows))])
				if err != nil {
					return err
				}
				// Table names come only from the compiled allowlist above. Values remain
				// protocol parameters, including character strings and JSON punctuation.
				override := ""
				if table == "wc.character_identity" {
					override = " OVERRIDING SYSTEM VALUE"
				}
				if _, err = tx.Exec(ctx, `INSERT INTO `+table+override+` SELECT * FROM json_populate_recordset(NULL::`+table+`,$1::json)`, string(data)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal("source restore", err)
	}
	// A post-cutover capture contains the consumer that 1034 creates.
	// Restore the pre-migration registry in this isolated test only.
	d.Exec(t, `DELETE FROM wc.feed_consumer WHERE name='census_collections';
 UPDATE wc.feed_consumer SET enabled=(name='census');
 CREATE TABLE public.sample_reference AS SELECT * FROM wc.census_member WHERE false`)
	data, _ := json.Marshal(sample.Reference)
	d.Exec(t, `INSERT INTO public.sample_reference SELECT * FROM json_populate_recordset(NULL::public.sample_reference,$1::json)`, string(data))
	for _, name := range []string{"1034_collection_reconcile.sql", "2041_collection_scope_feed.sql"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "db", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		d.Exec(t, string(data))
	}
	d.Exec(t, `SELECT wc.feed_emit('character',edition,array_agg(id::text)) FROM wc.character_identity GROUP BY edition`)
	drain := func(name string) {
		t.Helper()
		c := feed.Consumer{Pool: d.Pool, Name: name, Owner: "pg16-private-sample", Lease: time.Minute}
		for page := 0; page < 2000; page++ {
			batch := 100
			if name == CollectionConsumer {
				batch = 1
			}
			progress, err := c.ProcessBatch(ctx, batch, Apply)
			if err != nil {
				t.Fatal(name, err)
			}
			if progress.Applied == 0 {
				return
			}
		}
		t.Fatal("sample queue did not drain", name)
	}
	drain(Consumer)
	var differences int
	checkParity := func() {
		t.Helper()
		if err = d.Pool.QueryRow(ctx, `SELECT count(*) FROM (
  (SELECT * FROM public.sample_reference EXCEPT ALL SELECT * FROM wc.census_member)
  UNION ALL (SELECT * FROM wc.census_member EXCEPT ALL SELECT * FROM public.sample_reference)) diff`).Scan(&differences); err != nil || differences != 0 {
			t.Fatal("production-reference parity", differences, err)
		}
	}
	checkParity()
	d.Exec(t, `SELECT wc.feed_emit('collection',source_game,array_agg(DISTINCT game)) FROM marketlens_import.characters GROUP BY source_game`)
	drain(CollectionConsumer)
	checkParity()
	// A timestamp-only change must not invoke any member/aggregate recomputation.
	d.Exec(t, `ALTER FUNCTION wc.census_apply(text,bigint[]) RENAME TO census_apply_sample_original;
 CREATE FUNCTION wc.census_apply(text,bigint[]) RETURNS integer LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'timestamp-only event recomputed members';END$$;
 UPDATE marketlens_import.datasets SET updated_at='sample-irrelevant-capture-update';
 SELECT wc.feed_emit('collection',source_game,array_agg(DISTINCT game)) FROM marketlens_import.characters GROUP BY source_game`)
	d.Pool.Reset()
	drain(CollectionConsumer)
	t.Logf("captured_at=%s production_identities=%d production_characters=%d reference_members=%d parity_differences=%d; timestamp-only aggregate calls=0", sample.CapturedAt, len(sample.Tables["wc.character_identity"]), len(sample.Tables["marketlens_import.characters"]), len(sample.Reference), differences)
}

func TestCollectionRollbackPreservesConcurrentVersions(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_pending(consumer,kind,edition,key,version,changed_at) VALUES
 ('census','collection','classic','same',7,'2026-01-01'),
 ('census_collections','collection','classic','same',11,'2026-01-02'),
 ('census_collections','collection','classic','other',3,'2026-01-03');
 INSERT INTO wc.census_collection_cursor(edition,game,after,phase,after_key) VALUES('classic','same',123,'native','partial')`)
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "rollback-collection-reconcile.sql"))
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(t, string(body))
	var version int64
	var oldest string
	var enabled, subscribed bool
	var pending, after int
	err = d.Pool.QueryRow(context.Background(), `SELECT
 (SELECT version FROM wc.feed_pending WHERE consumer='census' AND key='same'),
 (SELECT changed_at::date::text FROM wc.feed_pending WHERE consumer='census' AND key='same'),
 (SELECT enabled FROM wc.feed_consumer WHERE name='census_collections'),
 (SELECT 'collection'=ANY(kinds) FROM wc.feed_consumer WHERE name='census'),
 (SELECT count(*) FROM wc.feed_pending WHERE consumer='census' AND kind='collection'),
 (SELECT after FROM wc.census_collection_cursor WHERE game='same')`).Scan(&version, &oldest, &enabled, &subscribed, &pending, &after)
	if err != nil || version != 12 || oldest != "2026-01-01" || enabled || !subscribed || pending != 2 || after != 0 {
		t.Fatalf("rollback lost state: %d %s %t %t %d %d %v", version, oldest, enabled, subscribed, pending, after, err)
	}
}
