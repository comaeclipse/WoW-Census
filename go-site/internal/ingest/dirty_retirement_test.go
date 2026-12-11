package ingest_test

import (
	"context"
	"strings"
	"testing"
	"wowcensus.io/go-site/db"
	"wowcensus.io/go-site/internal/testkit"
)

func TestDirtyRetirementRequiresReplacementAndKeepsOtherTriggers(t *testing.T) {
	d := testkit.New(t)
	migrations, err := db.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	sql := ""
	for _, m := range migrations {
		if m.Version == 2035 {
			sql = m.SQL
		}
	}
	if sql == "" {
		t.Fatal("missing retirement migration")
	}
	d.Exec(t, `CREATE FUNCTION public.fixture_trigger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TABLE marketlens_import.dirty_fixture(id int);
 CREATE TRIGGER census_dirty_ins AFTER INSERT ON marketlens_import.dirty_fixture FOR EACH STATEMENT EXECUTE FUNCTION public.fixture_trigger();
 CREATE TRIGGER keep_me AFTER INSERT ON marketlens_import.dirty_fixture FOR EACH STATEMENT EXECUTE FUNCTION public.fixture_trigger();`)
	if _, err = d.Pool.Exec(context.Background(), sql); err == nil || !strings.Contains(err.Error(), "replacement missing") {
		t.Fatalf("unsafe retirement accepted: %v", err)
	}
	d.Exec(t, `CREATE TRIGGER wc_feed_ins AFTER INSERT ON marketlens_import.dirty_fixture FOR EACH STATEMENT EXECUTE FUNCTION public.fixture_trigger();`)
	d.Exec(t, sql)
	var names []string
	if err = d.Pool.QueryRow(context.Background(), `SELECT array_agg(tgname::text ORDER BY tgname) FROM pg_trigger WHERE tgrelid='marketlens_import.dirty_fixture'::regclass`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "keep_me,wc_feed_ins" {
		t.Fatal(names)
	}
}
