package db_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/db"
	"wowcensus.io/go-site/internal/testkit"
)

func TestMigrationsAreNumberedAndOwned(t *testing.T) {
	all, err := db.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version < 1000 || m.Version > 4999 {
			t.Errorf("%04d_%s: outside the owned ranges 1000-4999", m.Version, m.Name)
		}
	}
}

func TestRollingPrebuiltMergeIndex(t *testing.T) {
	d := testkit.New(t)
	all, err := db.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version != 1032 {
			continue
		}
		guard, _, ok := strings.Cut(m.SQL, "CREATE TABLE wc.rolling_scope")
		if !ok {
			t.Fatal("missing index preflight")
		}
		d.Exec(t, guard)
		d.Exec(t, `DROP INDEX wc.character_identity_merge_parent;
		 CREATE INDEX character_identity_merge_parent ON wc.character_identity(id)`)
		if _, err := d.Pool.Exec(context.Background(), guard); err == nil || !strings.Contains(err.Error(), "Prebuild") {
			t.Fatal("accepted incorrect merge index", err)
		}
		return
	}
	t.Fatal("missing rolling migration")
}

// asRole connects to the test database as a login role (local trust auth).
func asRole(t *testing.T, d *testkit.DB, role string) *pgx.Conn {
	t.Helper()
	u, err := url.Parse(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User(role)
	c, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		t.Skipf("cannot log in as %s (needs trust or a password): %v", role, err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func TestRoleSettingsAndPrivileges(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `CREATE TABLE wc.t_probe (id int); CREATE TABLE wc_serve.t_page (id int);
		INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('census', 'claude', '{character}') ON CONFLICT (name) DO NOTHING`)

	want := map[string]map[string]string{
		// 1037 supersedes 1001: ingest's lock_timeout is the longest (rule 5).
		"wc_web":    {"statement_timeout": "10s", "lock_timeout": "500ms", "idle_in_transaction_session_timeout": "10s", "default_transaction_read_only": "on", "search_path": "wc_serve, wc, marketlens_import, public", "temp_file_limit": "256MB"},
		"wc_ingest": {"statement_timeout": "30s", "lock_timeout": "5s", "temp_file_limit": "1GB"},
		"wc_worker": {"statement_timeout": "30s", "lock_timeout": "2s", "temp_file_limit": "1GB"},
		"wc_maint":  {"statement_timeout": "30min", "lock_timeout": "5s", "temp_file_limit": "6GB"},
	}
	for role, settings := range want {
		c := asRole(t, d, role)
		for k, v := range settings {
			var got string
			if err := c.QueryRow(ctx, "SELECT current_setting($1)", k).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != v {
				t.Errorf("%s %s = %s, want %s", role, k, got, v)
			}
		}
	}

	denied := func(c *pgx.Conn, what, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err == nil {
			t.Errorf("%s: allowed, want denied", what)
		} else if !strings.Contains(err.Error(), "permission denied") && !strings.Contains(err.Error(), "read-only") {
			t.Errorf("%s: %v", what, err)
		}
	}
	allowed := func(c *pgx.Conn, what, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}

	web := asRole(t, d, "wc_web")
	allowed(web, "web reads wc", `SELECT * FROM wc.t_probe`)
	allowed(web, "web reads wc_serve", `SELECT * FROM wc_serve.t_page`)
	denied(web, "web writes wc_serve", `INSERT INTO wc_serve.t_page VALUES (1)`)

	ingest := asRole(t, d, "wc_ingest")
	allowed(ingest, "ingest emits", `SELECT wc.feed_emit('character', 'retail', '{1,2}')`)
	denied(ingest, "ingest writes the feed table directly", `INSERT INTO wc.feed_pending (consumer, kind, edition, key) VALUES ('census', 'x', 'y', 'z')`)
	denied(ingest, "ingest writes wc_serve", `INSERT INTO wc_serve.t_page VALUES (1)`)

	worker := asRole(t, d, "wc_worker")
	allowed(worker, "worker writes wc", `INSERT INTO wc.t_probe VALUES (1)`)
	allowed(worker, "worker writes wc_serve", `INSERT INTO wc_serve.t_page VALUES (1)`)
	allowed(worker, "worker claims", `SELECT * FROM wc.feed_claim('census', 'w', 10, '1 minute')`)
	allowed(worker, "worker invalidates", `SELECT wc.invalidate('realm', '{us/x}')`)

	var n int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending`).Scan(&n); err != nil || n != 2 {
		t.Errorf("feed rows from ingest emit = %d (%v), want 2", n, err)
	}
}
