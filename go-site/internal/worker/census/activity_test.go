package census_test

import (
	"context"
	"math/rand"
	"testing"
	"time"
)

// Random activity batches against a brute-force count of the homepage numbers.
func TestActivityWindowsMatchBruteForce(t *testing.T) {
	d := setup(t)
	ctx := context.Background()
	now := time.Now().Unix()
	near := func(s, edge int64) bool { return s > edge-300 && s < edge+300 }

	type ev struct {
		id, s  int64
		active bool
	}
	var evs []ev
	rng := rand.New(rand.NewSource(7))
	for b := 0; b < 40; b++ {
		active := rng.Intn(3) > 0
		var ids, stamps []int64
		for i := 0; i < 1+rng.Intn(30); i++ {
			s := now - 20*86400 + rng.Int63n(21*86400)
			if near(s, now-604800) || near(s, now-1209600) || near(s, now-16*86400) || near(s, now) {
				continue
			}
			id := int64(100001 + rng.Intn(60))
			ids, stamps = append(ids, id), append(stamps, s)
			evs = append(evs, ev{id, s, active})
		}
		d.Exec(t, `SELECT wc.record_activity('classic', $1, $2, $3)`, ids, stamps, active)
	}
	if _, err := d.Pool.Exec(ctx, `SELECT wc.home_activity_windows('classic')`); err != nil {
		t.Fatal(err)
	}

	tracked, seen, prior := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	var last int64
	anchor := now / 86400
	daily := make([]map[int64]bool, 14)
	for i := range daily {
		daily[i] = map[int64]bool{}
	}
	for _, e := range evs {
		if e.s > now {
			continue
		}
		tracked[e.id] = true
		last = max(last, e.s)
		if !e.active {
			continue
		}
		if e.s > now-604800 {
			seen[e.id] = true
		} else if e.s > now-1209600 {
			prior[e.id] = true
		}
		if off := anchor - e.s/86400; off < 14 {
			daily[13-off][e.id] = true
		}
	}
	var gotTracked, gotSeen, gotPrior, gotLast int64
	var gotDaily []int64
	if err := d.Pool.QueryRow(ctx, `SELECT tracked, seen_7d, prior_7d, last_observed, daily FROM wc.home_activity_stats WHERE edition = 'classic'`).
		Scan(&gotTracked, &gotSeen, &gotPrior, &gotLast, &gotDaily); err != nil {
		t.Fatal(err)
	}
	if gotTracked != int64(len(tracked)) || gotSeen != int64(len(seen)) || gotPrior != int64(len(prior)) || gotLast != last {
		t.Errorf("tracked/seen/prior/last = %d/%d/%d/%d, want %d/%d/%d/%d",
			gotTracked, gotSeen, gotPrior, gotLast, len(tracked), len(seen), len(prior), last)
	}
	for i := range daily {
		if i >= len(gotDaily) || gotDaily[i] != int64(len(daily[i])) {
			t.Fatalf("daily = %v, day %d want %d", gotDaily, i, len(daily[i]))
		}
	}

	// A second run changes nothing; the census consumer records recent last-seen stamps.
	var n int64
	if err := d.Pool.QueryRow(ctx, `SELECT wc.home_activity_windows('classic')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rerun changed %d rows (%v)", n, err)
	}
	put(t, d, "realm:us:classic:Mankrik-Horde", "classic", "Mankrik", "Recent", 60, "Orc", "", now-2*86400)
	drain(t, d)
	var recent bool
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.activity_day a JOIN wc.census_member m
		ON m.identity = a.identity AND m.edition = a.edition WHERE a.edition = 'classic' AND a.max_stamp = $1)`, now-2*86400).Scan(&recent); err != nil || !recent {
		t.Fatalf("census sighting not recorded as activity (%v)", err)
	}
}
