package web

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

func TestDiscoveryHome(t *testing.T) {
	counts := map[string]int64{"retail": 17076059, "classic-progression": 1417804, "forever": 5973704, "mop-classic": 416382, "classic": 123167, "classic-beta": 179921, "hardcore": 41924, "sod": 16974}
	stamp := time.Date(2026, 12, 11, 12, 23, 0, 0, time.UTC)
	d := discoveryForHome(stamp, counts)
	if d == nil || d.Total != 25245935 || len(d.Editions) != 8 {
		t.Fatalf("wrong baseline: %+v", d)
	}
	page := template.Must(template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/backdrop.html", "templates/home.html"))
	p := homePage{Discovery: d, Tracked: 8785452, Seen7: 1253566, AllObservations: true}
	render := func() string {
		var out strings.Builder
		if err := page.ExecuteTemplate(&out, "main", map[string]any{"Body": p}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	html := render()
	for _, key := range []string{"25,245,935 characters discovered", "Dec 11, 2026", "17,076,059", "179,921", "8,785,452", "1,253,566", "Observed last 7 days"} {
		if !strings.Contains(html, key) {
			t.Errorf("missing %q", key)
		}
	}
	delete(counts, "classic-beta")
	p.Discovery = discoveryForHome(stamp, counts)
	if p.Discovery != nil || strings.Contains(render(), "characters discovered") {
		t.Fatal("partial snapshot")
	}
	counts["unknown"] = 1
	if discoveryForHome(stamp, counts) != nil {
		t.Fatal("unknown edition")
	}
}
