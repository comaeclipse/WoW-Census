package web

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The geography page (Wow2008.php geography_page over Edition.php build_guilds_geography, all realms and both factions).

var capitals = map[string]bool{"Darnassus": true, "Dornogal": true, "Exodar": true, "Ironforge": true, "Orgrimmar": true, "Shattrath City": true,
	"Silvermoon City": true, "Stormwind City": true, "The Exodar": true, "Thunder Bluff": true, "Undercity": true}

func mergePositions(maps ...map[string]mapPos) map[string]mapPos {
	out := map[string]mapPos{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func editionPositions(source string) map[string]mapPos {
	switch source {
	case "sod":
		return mergePositions(mapPositions, sodMapPositions)
	case "hardcore":
		return mergePositions(mapPositions, sodMapPositions, hardcoreMapPositions)
	case "classic-beta", "forever":
		return mergePositions(mapPositions, sodMapPositions, hardcoreMapPositions, foreverMapPositions)
	case "mop-classic":
		return mergePositions(mapPositions, sodMapPositions, hardcoreMapPositions, mopMapPositions)
	case "retail":
		return mergePositions(mapPositions, sodMapPositions, hardcoreMapPositions, mopMapPositions, retailMapPositions)
	}
	return mapPositions
}

type geoZone struct {
	Name       string
	Characters int64
	AvgLevel   int
	MaxLevel   float64
}

type geoBody struct {
	Subtitle, Generated, Updated, Window, WindowCap, MixNote, TopShare string
	Total, Count, Top5, Capital                                        int64
	Top                                                                *geoZone
	ShowMap                                                            bool
	CombatZones                                                        string
	Data                                                               map[string]string
}

func (s *Server) geography(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body, err := cached(s, w, r, "skin:geography:"+ed.Key, func(ctx context.Context) (geoBody, error) {
		rows, err := s.store.CensusZones(ctx, ed.Key)
		if err != nil {
			return geoBody{}, err
		}
		lastT, err := s.store.CensusLastT(ctx, ed.Key)
		if err != nil {
			return geoBody{}, err
		}
		type acc struct {
			chars    int64
			levelSum float64
			maxLevel float64
		}
		byZone := map[string]*acc{}
		var names []string
		var total int64
		for _, z := range rows {
			total += z.Characters
			a := byZone[z.Zone]
			if a == nil {
				a = &acc{}
				byZone[z.Zone] = a
				names = append(names, z.Zone)
			}
			a.chars += z.Characters
			a.levelSum += z.AvgLevel * float64(z.Characters)
			a.maxLevel = math.Max(a.maxLevel, z.MaxLevel)
		}
		var zones []geoZone
		for _, n := range names {
			if n == "Unknown" {
				continue
			}
			a := byZone[n]
			avg := 0
			if a.chars > 0 {
				avg = jsRound(a.levelSum / float64(a.chars))
			}
			zones = append(zones, geoZone{n, a.chars, avg, a.maxLevel})
		}
		sort.SliceStable(zones, func(i, j int) bool {
			if zones[i].Characters != zones[j].Characters {
				return zones[i].Characters > zones[j].Characters
			}
			return jsLess(zones[i].Name, zones[j].Name)
		})
		if total == 0 {
			for _, z := range zones {
				total += z.Characters
			}
		}
		observedMax := 0.0
		for _, z := range zones {
			observedMax = math.Max(observedMax, z.MaxLevel)
		}
		kind := func(z geoZone) string {
			switch {
			case capitals[z.Name]:
				return "Capital"
			case z.AvgLevel <= 10:
				return "Starting"
			case observedMax > 0 && float64(z.AvgLevel) >= observedMax*.88:
				return "End"
			}
			return "Leveling"
		}
		positions := editionPositions(ed.Key)
		classicLike := map[string]bool{"classic-beta": true, "forever": true, "classic": true, "sod": true, "hardcore": true}
		mixOrder := []string{"End", "Leveling", "Capital", "Starting"}
		mix := map[string]int64{}
		var placed, top50 int64
		locs := [][]any{}
		for i, z := range zones {
			t := kind(z)
			mix[t] += z.Characters
			var pos *mapPos
			if i < 50 {
				if p, ok := positions[z.Name]; ok {
					pos = &p
				}
				top50 += z.Characters
			}
			if pos != nil && classicLike[ed.Key] && pos.C == "O" {
				pos = nil
			}
			loc := []any{z.Name, z.Characters, t, z.AvgLevel, nil, nil, nil}
			if pos != nil {
				placed += z.Characters
				loc[4], loc[5], loc[6] = pos.C, pos.X, pos.Y
			}
			locs = append(locs, loc)
		}
		var located int64
		for _, k := range mixOrder {
			located += mix[k]
		}
		sorted := append([]string(nil), mixOrder...)
		sort.SliceStable(sorted, func(i, j int) bool { return mix[sorted[i]] > mix[sorted[j]] })
		mixRows := [][]any{}
		mixSum := 0
		for _, k := range sorted {
			if mix[k] > 0 {
				p := phpPct(int(mix[k]), int(located))
				mixRows = append(mixRows, []any{k, p})
				mixSum += p
			}
		}
		var top5 int64
		for i, z := range zones {
			if i < 5 {
				top5 += z.Characters
			}
		}
		b := geoBody{Subtitle: editionSubtitle(&ed), Generated: utcStamp(time.Now()), Total: total, Count: int64(len(zones)),
			Window: "last 30 days", WindowCap: "Last 30 days", Updated: "—", ShowMap: top50 > 0 && float64(placed)/float64(top50) >= .5}
		if total > 0 {
			b.Top5 = int64(phpPct(int(top5), int(total)))
		}
		if located > 0 {
			b.Capital = int64(phpPct(int(mix["Capital"]), int(located)))
		}
		if lastT > 0 {
			b.Updated = time.Unix(lastT, 0).UTC().Format("2006-01-02")
		}
		b.MixNote = "Shares are rounded."
		if mixSum != 100 {
			b.MixNote = "Shares are rounded, so they add up to " + strconv.Itoa(mixSum) + "%."
		}
		if len(zones) > 0 {
			b.Top = &zones[0]
			share := 0.0
			if total > 0 {
				share = math.Round(1000*float64(zones[0].Characters)/float64(total)) / 10
			}
			b.TopShare = strconv.FormatFloat(share, 'f', -1, 64)
		}
		classicMap := classicLike[ed.Key]
		tbcMap, mopMap, retailMap := ed.Key == "classic-progression", ed.Key == "mop-classic", ed.Key == "retail"
		art := func(n string) string { return jsData(asset(n)) }
		maps := []string{}
		if classicMap {
			maps = append(maps, "  K: ['Kalimdor', "+art("classic-map-kalimdor.webp")+"]", "  E: ['Eastern Kingdoms', "+art("classic-map-eastern-kingdoms.webp")+"]")
		} else {
			maps = append(maps, "  K: ['Kalimdor', "+art("tbc-map-kalimdor.webp")+"]", "  E: ['Eastern Kingdoms', "+art("tbc-map-eastern-kingdoms.webp")+"]")
		}
		if tbcMap || mopMap || retailMap {
			maps = append(maps, "  O: ['Outland', "+art("tbc-map-outland.webp")+"]")
		}
		if mopMap || retailMap {
			maps = append(maps, "  N: ['Northrend', "+art("mop-map-northrend.webp")+"]", "  P: ['Pandaria', "+art("mop-map-pandaria.webp")+"]")
		}
		if retailMap {
			maps = append(maps, `  D: ['Dragon Isles', `+art("retail-map-dragon-isles.webp")+"]", `  H: ["Khaz Algar", `+art("retail-map-khaz-algar.webp")+"]",
				`  M: ["Quel'Thalas", `+art("retail-map-quelthalas.webp")+"]")
		}
		retailActive, labelMin := "", "640"
		if retailMap {
			retailActive = "activeMap = 'M';"
		}
		if ed.Key == "forever" || ed.Key == "classic-beta" {
			labelMin = "3000"
			z, err := s.zoneLinks(ctx)
			if err != nil {
				return b, err
			}
			b.CombatZones = z
		}
		b.Data = map[string]string{"total": jsData(total), "locs": jsData(locs), "mix": jsData(mixRows), "maps": strings.Join(maps, ",\n"),
			"retailActive": retailActive, "labelMin": labelMin}
		return b, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "geography", title: seoLabel(ed.Label) + " Population by Zone – WoWCensus",
		desc: seoLabel(ed.Label) + " player activity by zone, realm and faction: where characters were last seen, from latest-known locations gathered by /who scans.", pageKey: "geography", ed: &ed, body: body,
		verify: true, canonical: "/" + ed.Dir + "/geography", markdown: "/" + ed.Dir + "/geography.md",
		script: "geography", vars: body.Data})
}
