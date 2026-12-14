package rolling

import (
	"context"
	"testing"
)

func TestScopedCaptureFiltersBeforeQueue(t *testing.T) {
	db, _, _ := fixtureEngine(t)
	db.Exec(t, `UPDATE wc.rolling_bootstrap SET capture_editions=ARRAY['hardcore','sod'];
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 INSERT INTO wc.character_identity(edition,region) VALUES ('hardcore','us'),('forever','us');
 SELECT wc.feed_emit('rolling_identity','forever',ARRAY['12']);
 SELECT wc.feed_emit('rolling_identity','sod',ARRAY['18']);
 INSERT INTO wc.rolling_edition_bootstrap(edition) VALUES('hardcore');
 DO $$ DECLARE r record; BEGIN
 FOR r IN SELECT tgrelid::regclass tbl FROM pg_trigger WHERE tgname='rolling_del' LOOP
 EXECUTE format('DELETE FROM %s WHERE false',r.tbl);
 END LOOP; END $$`)
	var ok bool
	if err := db.Pool.QueryRow(context.Background(), `SELECT array_agg(edition ORDER BY edition)=ARRAY['hardcore','sod'] FROM wc.feed_pending WHERE consumer='rolling_activity'`).Scan(&ok); err != nil || !ok {
		t.Fatal("capture leaked", err)
	}
	if _, err := db.Pool.Exec(context.Background(), `INSERT INTO wc.rolling_edition_bootstrap(edition) VALUES('forever')`); err == nil {
		t.Fatal("uncaptured edition admitted")
	}
	if _, err := db.Pool.Exec(context.Background(), `UPDATE wc.rolling_bootstrap SET capture_editions=NULL`); err == nil {
		t.Fatal("scope changed")
	}
	db.Exec(t, `INSERT INTO marketlens_import.datasets(game,source_game) VALUES ('g','hardcore'),('h','sod');
 DELETE FROM wc.rolling_gap;
 UPDATE marketlens_import.datasets SET game=CASE WHEN game='g' THEN 'new' ELSE game END;`)
	if err := db.Pool.QueryRow(context.Background(), `SELECT array_agg(edition)=ARRAY['hardcore'] FROM wc.rolling_gap`).Scan(&ok); err != nil || !ok {
		t.Fatal("dataset key attribution", err)
	}
}

func TestExtendCaptureOnlyBeforeFirstWalk(t *testing.T) {
	db, _, _ := fixtureEngine(t)
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('classic','us');
 UPDATE wc.rolling_bootstrap SET capture_editions=ARRAY['hardcore'],through_identity=(SELECT max(id) FROM wc.character_identity);
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 INSERT INTO wc.character_identity(edition,region) VALUES('retail','us')`)
	ctx := context.Background()
	for _, list := range []string{"'classic'", "'hardcore','retail'", "'hardcore','classic','retail'"} {
		if _, err := db.Pool.Exec(ctx, "UPDATE wc.rolling_bootstrap SET capture_editions=ARRAY["+list+"]"); err == nil {
			t.Fatal("invalid extension", list)
		}
	}
	const extend = "UPDATE wc.rolling_bootstrap SET capture_editions=ARRAY['hardcore','classic']"
	const admit = "INSERT INTO wc.rolling_edition_bootstrap(edition) VALUES('classic')"
	if _, err := db.Pool.Exec(ctx, extend+";"+admit); err == nil {
		t.Fatal("admitted before capture committed")
	}
	db.Exec(t, extend)
	db.Exec(t, admit)
}
