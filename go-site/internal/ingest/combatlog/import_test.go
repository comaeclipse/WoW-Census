package combatlog

import (
	"context"
	"github.com/jackc/pgx/v5"
	"strings"
	"testing"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestPublishOnlyAfterChunksAndDuplicate(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('combat-test','grok','{combatlog}')`)
	raw := []byte("12/9/2026 18:43:50.8570  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1\n12/9/2026 18:44:00.000  SPELL_CAST_SUCCESS,Creature-0-1-42-2-123-ABC,\"Mob\",0x0,0x0,Player-0-00000000,\"\",0x0,0x0,77,\"Fireball\",4\n")
	in := staging.Submission{Source: "test", ID: "capture", Kind: Kind, Edition: "forever", Filename: "WoWCombatLog-test.txt", Payload: raw}
	plans, err := Prepare(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, apply := range plans[:len(plans)-1] {
		if err = pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error { _, e := apply(context.Background(), tx); return e }); err != nil {
			t.Fatal(err)
		}
	}
	var current string
	var events int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT content_sha256,(SELECT count(*) FROM wc.feed_pending) FROM marketlens_import.combatlog_files`).Scan(&current, &events); err != nil || current != "" || events != 0 {
		t.Fatal(current, events, err)
	}
	for repeat := 0; repeat < 2; repeat++ {
		for _, apply := range plans {
			if err = pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error { _, e := apply(context.Background(), tx); return e }); err != nil {
				t.Fatal(err)
			}
		}
	}
	var version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT content_sha256,(SELECT sum(version) FROM wc.feed_pending) FROM marketlens_import.combatlog_files`).Scan(&current, &version); err != nil || current != staging.Hash(raw) || version != 1 {
		t.Fatal(current, version, err)
	}
	if _, err = timestamp("12/9/2026 18:44:00.123-6"); err != nil {
		t.Fatal(err)
	}
	if fields := pythonCSV(`a,"Tapoke \"Slim\" Jahn",b`); len(fields) != 3 || !strings.Contains(fields[1], "Jahn") {
		t.Fatal(fields)
	}
}
