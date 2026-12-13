// Package companion imports validated WoWCensus source facts. Unsupported
// captured data fails closed so its remote receipt can never be acknowledged.
package companion

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"wowcensus.io/go-site/internal/ingest/savedlua"
)

const Kind = "wowcensus_save_v1"

type table = savedlua.Table

var t = savedlua.T
var s = savedlua.S
var n = savedlua.N

type Bucket struct {
	Key, Source, Game string
	Identity          table
	Characters        table
	Population        table
	RegionRealms      map[string]bool
	Raw               table
	// Blank marks a WoW: Forever bucket recorded without a realm name; the
	// import places it (recover.go) using Own, the save's own characters.
	Blank bool
	Own   []ownChar
}

func keys(m table) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func sequence(m table) []string {
	out := keys(m)
	sort.Slice(out, func(i, j int) bool { a, _ := strconv.Atoi(out[i]); b, _ := strconv.Atoi(out[j]); return a < b })
	return out
}

func Decode(payload []byte, edition string) ([]Bucket, error) {
	globals, err := savedlua.Parse(payload)
	if err != nil {
		return nil, err
	}
	raw, exists := globals["WoWCensusDB"]
	if !exists {
		raw = globals["MarketLensDB"]
	}
	db, ok := raw.(table)
	if !ok {
		return nil, fmt.Errorf("WoWCensusDB is required")
	}
	for name, value := range db {
		if name != "settings" && name != "minimap" && name != "realms" && name != "market" && name != "auctionLog" && name != "leveling" && len(t(value)) > 0 {
			return nil, fmt.Errorf("unimplemented source section %s", name)
		}
	}
	for name, v := range globals {
		if name != "WoWCensusDB" && name != "MarketLensDB" && name != "NameplateInspectDB" && len(t(v)) > 0 {
			return nil, fmt.Errorf("unimplemented additional save %s", name)
		}
	}
	// Settings, minimap and empty ancillary tables are not source facts.
	for _, name := range []string{"inspections", "inspect", "nameplateInspect", "professions", "dungeonRuns", "combatLogs"} {
		if len(t(db[name])) > 0 {
			return nil, fmt.Errorf("unimplemented source section %s", name)
		}
	}
	var out []Bucket
	for _, key := range keys(t(db["realms"])) {
		r := t(t(db["realms"])[key])
		identity := t(r["identity"])
		pop := t(r["population"])
		for name, value := range r {
			if !marketField(name) && name != "identity" && name != "population" && (len(t(value)) > 0 || s(value) != "") {
				return nil, fmt.Errorf("unimplemented collection section %s", name)
			}
		}
		for name, value := range pop {
			// Census.lua saves resumable query state here. WhoScan.lua writes
			// transport diagnostics. Neither is observation or region evidence.
			switch name {
			case "channelRoster":
				if s(identity["game"]) == "retail" && edition == "retail" {
					continue
				}
			case "census", "whoDiagnostic", "whoEvents", "censusLearned", "censusSeen", "censusRunTotals", "censusLast":
				delete(pop, name)
				continue
			}
			if name != "characters" && name != "charactersPacked" && name != "samples" && name != "sweeps" && len(t(value)) > 0 {
				return nil, fmt.Errorf("unimplemented population section %s", name)
			}
		}
		region, game, realm, faction := s(identity["region"]), s(identity["game"]), s(identity["realmName"]), s(identity["faction"])
		switch region {
		case "us", "eu", "kr", "tw", "cn":
		default:
			return nil, fmt.Errorf("unknown collection region in %s", key)
		}
		blank := realm == ""
		if blank && game != "forever" && game != "classic-beta" {
			return nil, fmt.Errorf("blank collection realm requires provenance recovery: %s", key)
		}
		if faction == "" {
			faction = "Neutral"
		}
		if key != region+":"+game+":"+realm+"-"+faction {
			return nil, fmt.Errorf("collection identity disagrees with bucket %s", key)
		}
		expected := map[string][]string{"retail": {"retail"}, "classic": {"mop-classic"}, "anniversary": {"tbc-anniversary"}, "classic_era": {"classic-era", "sod", "hardcore"}, "forever": {"forever", "classic-beta"}, "classic_beta": {"classic-beta"}}
		valid := false
		for _, g := range expected[edition] {
			if game == g {
				valid = true
			}
		}
		if !valid {
			return nil, fmt.Errorf("client edition %s disagrees with %s", edition, key)
		}
		if game == "retail" {
			reported := map[int64]string{1: "us", 3: "eu", 4: "tw", 5: "cn"}[n(identity["regionID"])]
			if reported != "" && reported != region {
				return nil, fmt.Errorf("retail region provenance conflict in %s", key)
			}
		}
		chars := t(pop["characters"])
		if len(t(pop["charactersPacked"])) > 0 {
			chars, err = unpack(t(pop["charactersPacked"]))
			if err != nil {
				return nil, err
			}
		}
		// ChannelRoster.lua mirrors channel members into characters with
		// seenCount=0 and can widen a real sighting's timestamps. Retain this
		// evidence in the source file. Only dated census facts enter identity.
		if roster := t(pop["channelRoster"]); len(roster) > 0 {
			listed := t(roster["characters"])
			for id, v := range chars {
				c := t(v)
				if n(c["seenCount"]) == 0 && len(t(c["days"])) == 0 {
					delete(chars, id)
					continue
				}
				if _, ok := listed[id]; !ok {
					continue
				}
				var first, last int64
				for _, d := range t(c["days"]) {
					_, lo, hi := dayValues(d)
					if lo > 0 && hi >= lo {
						if first == 0 || first > lo {
							first = lo
						}
						last = max(last, hi)
					}
				}
				if first == 0 {
					return nil, fmt.Errorf("channel overlap lacks dated census evidence")
				}
				c["firstSeen"], c["lastSeen"] = first, last
			}
		}
		source := map[string]string{"retail": "retail", "mop-classic": "mop-classic", "tbc-anniversary": "classic-progression", "classic-era": "classic", "sod": "sod", "hardcore": "hardcore", "forever": "forever", "classic-beta": "classic-beta"}[game]
		storedKey := key
		if game == "classic-beta" {
			if edition != "forever" {
				return nil, fmt.Errorf("beta collection is frozen")
			}
			var times []int64
			for _, v := range chars {
				c := t(v)
				for _, v := range t(c["days"]) {
					d := t(v)
					for _, field := range []string{"firstSeen", "lastSeen", "2", "3"} {
						if n(d[field]) > 0 {
							times = append(times, n(d[field]))
						}
					}
				}
			}
			for _, v := range t(pop["samples"]) {
				if n(t(v)["t"]) > 0 {
					times = append(times, n(t(v)["t"]))
				}
			}
			for _, v := range t(pop["sweeps"]) {
				sw := t(v)
				for _, field := range []string{"startedAt"} {
					if n(sw[field]) > 0 {
						times = append(times, n(sw[field]))
					}
				}
			}
			before, after := false, false
			for _, at := range times {
				if at < 1793833200 {
					before = true
				} else {
					after = true
				}
			} // 2026-11-04 23:00 UTC
			if before && after {
				return nil, fmt.Errorf("beta-labelled collection spans the Forever launch")
			}
			if after {
				source = "forever"
				storedKey = strings.Replace(key, ":classic-beta:", ":forever:", 1)
			}
		}
		if blank && source != "forever" {
			return nil, fmt.Errorf("blank collection realm requires provenance recovery: %s", key)
		}
		b := Bucket{Key: key, Source: source, Game: "realm:" + storedKey, Identity: identity, Characters: chars, Population: pop, Raw: r, Blank: blank}
		if blank {
			b.Own = ownCharacters(db)
		}
		out = append(out, b)
	}
	return out, nil
}

var fields = []string{"fullName", "name", "firstName", "lastName", "realm", "guild", "level", "race", "class", "classFile", "zone", "firstSeen", "lastSeen", "seenCount"}

func unpack(chunks table) (table, error) {
	order := sequence(chunks)
	if len(order) == 0 || s(chunks[order[0]]) != "MLC1" {
		return nil, fmt.Errorf("unknown packed population format")
	}
	out := table{}
	for _, index := range order[1:] {
		b := []byte(s(chunks[index]))
		cursor := 0
		read := func() (string, error) {
			start := cursor
			for cursor < len(b) && b[cursor] >= '0' && b[cursor] <= '9' {
				cursor++
			}
			if cursor == start || cursor >= len(b) || b[cursor] != ':' {
				return "", fmt.Errorf("invalid packed field")
			}
			size, err := strconv.ParseUint(string(b[start:cursor]), 10, 32)
			cursor++
			if err != nil || size > uint64(len(b)-cursor) {
				return "", fmt.Errorf("truncated packed field")
			}
			value := string(b[cursor : cursor+int(size)])
			cursor += int(size)
			return value, nil
		}
		for cursor < len(b) {
			key, err := read()
			if err != nil {
				return nil, err
			}
			c := table{}
			for _, field := range fields {
				value, err := read()
				if err != nil {
					return nil, err
				}
				c[field] = value
			}
			days, err := read()
			if err != nil {
				return nil, err
			}
			d := table{}
			for _, part := range strings.Split(days, ";") {
				if part == "" {
					continue
				}
				f := strings.Split(part, ",")
				if len(f) != 4 {
					return nil, fmt.Errorf("invalid packed day")
				}
				for _, v := range f {
					if _, err = strconv.ParseInt(v, 10, 64); err != nil {
						return nil, fmt.Errorf("invalid packed day number")
					}
				}
				d[f[0]] = table{"1": f[1], "2": f[2], "3": f[3]}
			}
			c["days"] = d
			out[key] = c
		}
	}
	return out, nil
}

// Legacy storage key conversion is separate from identity. The original name
// and realm go unchanged to ResolveCharacters; only old table keys use this.
func legacyKey(key, source string) string {
	parts := strings.SplitN(key, ":", 2)
	if len(parts) == 2 {
		switch parts[0] {
		case "us", "eu", "kr", "tw", "cn":
			key = parts[1]
		}
	}
	parts = strings.SplitN(key, ":", 3)
	if len(parts) != 3 {
		return key
	}
	return source + ":" + strings.ReplaceAll(parts[1], "-", "") + ":" + parts[2]
}
func realmKey(v string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '\'' || r == '-' {
			return -1
		}
		return r
	}, v))
}
func displayRealm(value string, identity table) string {
	if value == "" || strings.Contains(value, " ") {
		return value
	}
	own := s(identity["realmName"])
	if realmKey(value) == realmKey(own) {
		return own
	}
	if realmKey(value) == "azjolnerub" {
		return "Azjol-Nerub"
	}
	r := []rune(value)
	var out strings.Builder
	for i, c := range r {
		if i > 0 && ((r[i-1] >= 'a' && r[i-1] <= 'z' && c >= 'A' && c <= 'Z') || ((r[i-1] >= 'a' && r[i-1] <= 'z' || r[i-1] >= 'A' && r[i-1] <= 'Z') && c >= '0' && c <= '9')) {
			out.WriteByte(' ')
		}
		out.WriteRune(c)
	}
	return out.String()
}
