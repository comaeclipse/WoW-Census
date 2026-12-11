package jobs

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/blizzard"
	"wowcensus.io/go-site/internal/ingest/discovery"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

type discoveryAPI struct{ calls int }

func (a *discoveryAPI) Get(_ context.Context, raw string) (blizzard.Response, error) {
	a.calls++
	u, _ := url.Parse(raw)
	body := `{}`
	switch {
	case strings.HasSuffix(u.Path, "/realm/index"):
		body = `{"realms":[{"slug":"test-realm","name":"Test Realm"}]}`
	case strings.HasSuffix(u.Path, "/pvp-season/index"):
		body = `{"current_season":{"id":1}}`
	case strings.HasSuffix(u.Path, "/pvp-leaderboard/index"):
		body = `{"leaderboards":[{"name":"2v2"}]}`
	case strings.HasSuffix(u.Path, "/pvp-leaderboard/2v2"):
		body = `{"entries":[{"character":{"id":42,"name":"Pvper","realm":{"slug":"test-realm"}}}]}`
	case strings.Contains(u.Path, "/guild/"):
		if strings.Contains(u.Query().Get("namespace"), "forever") {
			body = `{"guild":{"id":1,"name":"Guild","faction":{"name":"Alliance"},"ruleset":{"id":1}},"members":[{"character":{"id":44,"name":"Other","surname":"Hero","name_search":"Other Hero"}}]}`
		} else {
			body = `{"guild":{"id":2,"name":"Guild","realm":{"slug":"test-realm"},"faction":{"name":"Alliance"}},"members":[{"character":{"id":43,"name":"Guildie","realm":{"slug":"test-realm"}}}]}`
		}
	case strings.HasSuffix(u.Path, "/static-data"):
		body = `{"seasons":[{"slug":"season-test","is_main_season":true,"starts":{"eu":"2026-01-01T00:00:00Z"},"ends":{"eu":"2027-01-01T00:00:00Z"}}]}`
	case strings.HasSuffix(u.Path, "/runs"):
		body = `{"rankings":[{"run":{"roster":[{"character":{"id":99,"name":"Runner","region":{"slug":"eu"},"realm":{"name":"Test Realm","slug":"test-realm","wowRealmId":1}}},{"isBanned":true,"character":{"name":"Banned"}}]}}]}`
	}
	return blizzard.Response{Status: 200, Body: json.RawMessage(body)}, nil
}
func TestDiscoveryQueuesCursorAndDuplicate(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('discovery-test','grok','{character,guild}'); INSERT INTO marketlens_import.ingest_discovery_guild_queue(source,region,realm,slug) VALUES('mop-classic','eu','test-realm','guild'),('forever','eu','','guild')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{discovery.Kind: discovery.Prepare}}
	api := &discoveryAPI{}
	at := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	r := Runner{Worker: w, API: api, Now: func() time.Time { return at }, Guard: func(context.Context) error { return nil }}
	if err = r.BlizzardDiscovery(context.Background(), []string{"eu"}, 2); err != nil {
		t.Fatal(err)
	}
	if err = r.RaiderIODiscovery(context.Background(), []string{"eu"}, 1, 11); err != nil {
		t.Fatal(err)
	}
	var count, page, version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.hourly_armory_queue),(SELECT next_page FROM marketlens_import.raiderio_discovery_cursor),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&count, &page, &version); err != nil {
		t.Fatal(err)
	}
	if count != 4 || page != 1 || version != 12 {
		t.Fatal(count, page, version)
	}
	var scope string
	if err = d.Pool.QueryRow(context.Background(), `SELECT n.scope_key FROM marketlens_import.blizzard_guild_rosters r JOIN wc.guild_name n ON n.id=r.identity_id WHERE r.source_game='forever'`).Scan(&scope); err != nil || !strings.Contains(scope, "normal") {
		t.Fatal("incorrect guild ruleset scope", scope, err)
	}

	at = at.Add(time.Hour)
	if err = r.BlizzardDiscovery(context.Background(), []string{"eu"}, 2); err != nil {
		t.Fatal(err)
	}
	if err = r.RaiderIODiscovery(context.Background(), []string{"eu"}, 1, 11); err != nil {
		t.Fatal(err)
	}
	var again int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT sum(version) FROM wc.feed_pending`).Scan(&again); err != nil || again != version+2 {
		t.Fatal(again, err)
	}
}
