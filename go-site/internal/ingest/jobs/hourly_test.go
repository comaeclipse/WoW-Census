package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/blizzard"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

type fixtureAPI struct{ calls int }

func (a *fixtureAPI) Get(_ context.Context, raw string) (blizzard.Response, error) {
	a.calls++
	u, _ := url.Parse(raw)
	body := `{}`
	switch {
	case strings.HasSuffix(u.Path, "/professions"):
		body = `{"primaries":[{"profession":{"id":164,"name":"Blacksmithing"},"tiers":[{"skill_points":300,"known_recipes":[{"id":1234,"name":"Test recipe"}]}]}]}`
	case strings.HasSuffix(u.Path, "/equipment"):
		body = `{"equipped_items":[{"item":{"id":123},"slot":{"name":"Head"}}]}`
	case strings.HasSuffix(u.Path, "/specializations"):
		body = `{"specialization_groups":[{"is_active":true,"specializations":[{"specialization":{"id":1,"name":"Arms"},"spent_points":31,"talents":[{"talent":{"id":2,"name":"A"},"talent_rank":1,"spell_tooltip":{"spell":{"id":3}}}]}]}]}`
	case strings.HasSuffix(u.Path, "/character-media"):
		body = `{"assets":[]}`
	case strings.Contains(u.Query().Get("namespace"), "forever"):
		body = `{"id":8,"name":"Test","surname":"Hero","name_search":"Test Hero","slug":"test-hero","ruleset":{"id":2,"name":"PvP"},"level":60}`
	default:
		body = `{"id":7,"name":"Test","realm":{"id":3,"name":"Test Realm","slug":"test-realm"},"level":70}`
	}
	return blizzard.Response{Status: 200, Body: json.RawMessage(body)}, nil
}

func TestHourlyQueueFetchAndUnchangedDocuments(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('job-test','grok','{character,armory_profile,inspect,profession}');
 INSERT INTO marketlens_import.hourly_armory_queue(source,region,realm,name,realm_key,name_key) VALUES('retail','eu','Test Realm','Test','test realm','test'),('forever','eu','','Test Hero','','test hero')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: spool, Adapters: map[string]ingest.Prepare{armory.ResponseKind: armory.PrepareResult}}
	api := &fixtureAPI{}
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	guardCalls := 0
	r := Runner{Worker: w, API: api, Now: func() time.Time { return at }, Guard: func(context.Context) error {
		guardCalls++
		if guardCalls < 3 {
			return errors.New("feed lag")
		}
		return nil
	}, Sleep: func(context.Context, time.Duration) error { return nil }}
	if err = r.Hourly(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if api.calls != 8 {
		t.Fatalf("API calls=%d", api.calls)
	}
	var snapshots, versions int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.character_armory_snapshots)+(SELECT count(*) FROM marketlens_import.forever_armory_snapshots),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&snapshots, &versions); err != nil {
		t.Fatal(err)
	}
	if snapshots != 2 {
		t.Fatal(snapshots)
	}
	d.Exec(t, `UPDATE marketlens_import.hourly_armory_queue SET due_at='-infinity'`)
	at = at.Add(time.Hour)
	if err = r.Hourly(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	var again, againVersions int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.character_armory_snapshots)+(SELECT count(*) FROM marketlens_import.forever_armory_snapshots),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&again, &againVersions); err != nil {
		t.Fatal(err)
	}
	if again != snapshots || againVersions != versions {
		t.Fatal("unchanged response rewrote/emitted", snapshots, again, versions, againVersions)
	}
	var checked time.Time
	if err = d.Pool.QueryRow(context.Background(), `SELECT checked_at FROM marketlens_import.forever_armory_profiles`).Scan(&checked); err != nil || !checked.Equal(at) {
		t.Fatal(checked, at, err)
	}
}
