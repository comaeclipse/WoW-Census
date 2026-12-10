package web

import (
	"strings"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/store"
)

func TestAdminPagesRender(t *testing.T) {
	now := time.Now().UTC()
	day := now.Format("2006-01-02")
	m := &adminModel{generatedAt: now.Unix(),
		rows: []store.ActivityRow{
			{SourceGame: "forever", Game: "realm:CAMWOW US2 Realm 5 PvE-Alliance", Region: "us", Day: day, Kind: "alliance", Total: 12},
			{SourceGame: "classic", Game: "realm:us:classic:Whitemane-Horde", Region: "us", Day: day, Kind: "ah", Total: 3},
		},
		peaks: []store.SweepPeak{{SourceGame: "forever", Game: "realm:CAMWOW US2 Realm 5 PvE-Alliance", Region: "us", Characters: 900, Queries: 40}},
		whoHours: []store.WhoHourRow{{SourceGame: "forever", Game: "realm:CAMWOW US2 Realm 5 PvE-Alliance", Region: "us",
			LocalDay: now.In(pensacola).Format("2006-01-02"), LocalHour: 3, RealmDay: day, RealmHour: 4, Total: 5}},
	}
	page := renderCollectionStats(m, "both", "population", "/admin/", "<nav></nav>", "note")
	for _, want := range []string{">PvE<", "900</strong> seen", "12 who", "Whitemane", "realms / groups with activity"} {
		if !strings.Contains(page, want) {
			t.Errorf("stats page lacks %q", want)
		}
	}
	heat := renderCollectionHeatmapPage(m, "us", "local", "", "/admin/", "", "note", "")
	if !strings.Contains(heat, "/who command times") || !strings.Contains(heat, "5 /who commands") || !strings.Contains(heat, ".heat-grid{") {
		t.Errorf("heatmap page incomplete")
	}
}
