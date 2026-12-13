package web

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"runtime"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// randomTalents builds a packed talent page with unknown refs, rows without
// talents, unknown factions and builds, and names shared across classes.
func randomTalents(rng *rand.Rand, rows, names, perRow int) *store.TalentPacked {
	p := &store.TalentPacked{Values: map[string][]string{
		"classFile":      {"WARRIOR", "PALADIN", "PRIEST", "DEATHKNIGHT", "EVOKER", "UNKNOWNCLASS"},
		"faction":        {"Alliance", "Horde", "Neutral", ""},
		"classification": {"Arms", "Fury", "Unknown build", "", "Holy", "Protection"},
	}}
	for i := 0; i < names; i++ {
		p.Names = append(p.Names, fmt.Sprintf("Talent %d", i%(names/2+1)))
	}
	ref := func(field string) int32 {
		if rng.Intn(25) == 0 {
			return -1
		}
		return int32(rng.Intn(len(p.Values[field])))
	}
	for r := 0; r < rows; r++ {
		row := store.TalentRow{Refs: []int32{ref("classFile"), -1, -1, ref("faction"), ref("classification"), -1}, Hybrid: rng.Intn(5) == 0}
		if rng.Intn(10) != 0 {
			for j := rng.Intn(perRow); j >= 0; j-- {
				row.Talents = append(row.Talents, int32(rng.Intn(names)))
			}
		}
		p.Rows = append(p.Rows, row)
	}
	return p
}

func TestTalentsDataPackedMatchesRecords(t *testing.T) {
	icons := map[string]map[string]string{"Warrior": {"Talent 3": "icon_a"}}
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		p := randomTalents(rng, 20+rng.Intn(3000), 1+rng.Intn(300), 1+rng.Intn(60))
		for _, src := range []string{"retail", "forever", "classic"} {
			for _, ic := range []map[string]map[string]string{nil, icons} {
				wd, wc := talentsData(foreverTalentRecords(p), src, ic)
				gd, gc := talentsDataPacked(p, src, ic)
				want, _ := json.Marshal([]any{wd, wc})
				got, _ := json.Marshal([]any{gd, gc})
				if string(got) != string(want) {
					t.Fatalf("seed %d %s:\nwant %s\n got %s", seed, src, want, got)
				}
			}
		}
	}
}

func TestTalentsDataPackedRetailScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale")
	}
	p := randomTalents(rand.New(rand.NewSource(3)), 71063, 2000, 80)
	measure := func(f func()) (time.Duration, uint64) {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		f()
		d := time.Since(start)
		runtime.ReadMemStats(&after)
		return d, after.TotalAlloc - before.TotalAlloc
	}
	d1, a1 := measure(func() { talentsDataPacked(p, "retail", nil) })
	d2, a2 := measure(func() { talentsData(foreverTalentRecords(p), "retail", nil) })
	t.Logf("71,063 rows: packed %s %d MB allocated, records %s %d MB allocated", d1, a1>>20, d2, a2>>20)
}
