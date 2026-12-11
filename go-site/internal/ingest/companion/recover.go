package companion

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// WoW: Forever realms have no name in the client, so WoWCensus records most
// Forever buckets as "<region>:forever:-<faction>". This places them the way
// tools/import-savedvariables-pg.py does (forever_own_realm,
// forever_own_realms, forever_seen_sessions, forever_seen_realm):
//  1. the save's own characters of that faction (leveling GUIDs and auction
//     log keys carry the server id) are on exactly one known realm: the whole
//     bucket goes there;
//  2. otherwise the bucket is cut into play sessions (15-minute gap, at most an
//     hour each) and each session goes to the realm most of the characters it
//     saw are already on (at least 3, 90% in one region and ruleset pool; a
//     realm of the save's own characters wins inside that pool). Sessions with
//     no such realm are left out.

var foreverRealm = regexp.MustCompile(`(?i)^CAMWOW\s+(US|EU|KR|TW)\d*\s+(?:Realm|서버)\s+\d+\s+(RP PvP|PvP|PvE|RP)$`)
var guidServer = regexp.MustCompile(`^Player-(\d+)-`)

const (
	sessionGap = 15 * 60
	sessionMax = 60 * 60
)

type ownChar struct{ guid, faction string }

type recovered struct {
	realmID         any
	realm           string
	realmNormalized any
}

// ownCharacters lists the save's own characters (leveling records and the
// add-on's auction log keys) with their faction.
func ownCharacters(db table) []ownChar {
	var out []ownChar
	for _, k := range keys(t(db["leveling"])) {
		e := t(t(db["leveling"])[k])
		if g := s(e["guid"]); g != "" {
			out = append(out, ownChar{g, s(t(e["identity"])["faction"])})
		}
	}
	for _, k := range keys(t(db["auctionLog"])) {
		parts := strings.Split(k, ":")
		out = append(out, ownChar{parts[len(parts)-1], s(t(t(db["auctionLog"])[k])["faction"])})
	}
	return out
}

func ownServers(b *Bucket) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, o := range b.Own {
		if o.faction != s(b.Identity["faction"]) {
			continue
		}
		if m := guidServer.FindStringSubmatch(o.guid); m != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

func ownRealm(ctx context.Context, tx pgx.Tx, b *Bucket) (*recovered, error) {
	servers := ownServers(b)
	if len(servers) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT realm_id, realm_name, realm_normalized FROM marketlens_import.census_collection_realms
		WHERE source_game='forever' AND region=$1 AND realm_id=ANY($2) AND coalesce(realm_name,'')<>''`, s(b.Identity["region"]), servers)
	if err != nil {
		return nil, err
	}
	var found []recovered
	for rows.Next() {
		var r recovered
		var id *int64
		var norm *string
		if err := rows.Scan(&id, &r.realm, &norm); err != nil {
			rows.Close()
			return nil, err
		}
		if id != nil {
			r.realmID = *id
		}
		if norm != nil {
			r.realmNormalized = *norm
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(found) != 1 {
		return nil, nil
	}
	return &found[0], nil
}

func ownRealmNames(ctx context.Context, tx pgx.Tx, b *Bucket) ([]string, error) {
	servers := ownServers(b)
	if len(servers) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT realm_name FROM marketlens_import.census_collection_realms
		WHERE source_game='forever' AND region=$1 AND realm_id=ANY($2) AND coalesce(realm_name,'')<>''`, s(b.Identity["region"]), servers)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return names, err
}

func pool(realm string) (string, bool) {
	m := foreverRealm.FindStringSubmatch(realm)
	if m == nil {
		return "", false
	}
	return strings.ToLower(m[1]) + "|" + strings.ToLower(m[2]), true
}

// seenRealm is forever_seen_realm: the realm the census already places most of
// names on.
func seenRealm(ctx context.Context, tx pgx.Tx, region string, names []string, own []string) (*recovered, error) {
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT name, array_agg(DISTINCT realm) FROM marketlens_import.characters
		WHERE source_game='forever' AND realm LIKE 'CAMWOW%' AND name=ANY($2)
		  AND marketlens_import.collection_region_at(game, last_seen)=$1
		GROUP BY name`, region, names)
	if err != nil {
		return nil, err
	}
	votes := map[string]int{}
	for rows.Next() {
		var name string
		var realms []string
		if err := rows.Scan(&name, &realms); err != nil {
			rows.Close()
			return nil, err
		}
		if len(realms) == 1 && foreverRealm.MatchString(realms[0]) {
			votes[realms[0]]++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	total := 0
	groups := map[string]int{}
	for realm, n := range votes {
		total += n
		p, _ := pool(realm)
		groups[p] += n
	}
	if total < 3 || len(groups) == 0 {
		return nil, nil
	}
	best, bestN := "", -1
	for p, n := range groups {
		if n > bestN || (n == bestN && p > best) {
			best, bestN = p, n
		}
	}
	if float64(bestN) < 0.9*float64(total) {
		return nil, nil
	}
	pick, pickN := "", -1
	choose := func(realm string) {
		if n := votes[realm]; n > pickN || (n == pickN && realm > pick) {
			pick, pickN = realm, n
		}
	}
	for _, realm := range own {
		if p, ok := pool(realm); ok && p == best {
			choose(realm)
		}
	}
	if pick == "" {
		for realm := range votes {
			if p, _ := pool(realm); p == best {
				choose(realm)
			}
		}
	}
	r := recovered{realm: pick}
	var id *int64
	var norm *string
	err = tx.QueryRow(ctx, `SELECT realm_id, realm_normalized FROM marketlens_import.census_collection_realms
		WHERE source_game='forever' AND region=$1 AND realm_name=$2 AND realm_id IS NOT NULL LIMIT 1`, region, pick).Scan(&id, &norm)
	if err != nil && err != pgx.ErrNoRows {
		return nil, err
	}
	if id != nil {
		r.realmID = *id
	}
	if norm != nil {
		r.realmNormalized = *norm
	}
	return &r, nil
}

type event struct {
	at       int64
	kind     string // day, sample, query, loc
	key, sub string // character/sample/sweep key; day/query key
}

// part is the rows of one blank bucket that belong on one realm.
type part struct {
	r       recovered
	chars   map[string]map[string]bool // character -> days
	samples map[string]bool
	queries map[string]map[string]bool // sweep -> query keys
	locs    map[string]map[string]bool // sweep -> characters
}

// recoverForever returns the buckets a blank-realm Forever bucket becomes and
// the number of play sessions that could not be placed.
func recoverForever(ctx context.Context, tx pgx.Tx, b *Bucket) ([]Bucket, int, error) {
	region := s(b.Identity["region"])
	if r, err := ownRealm(ctx, tx, b); err != nil {
		return nil, 0, err
	} else if r != nil {
		return []Bucket{placed(b, *r, nil)}, 0, nil
	}
	own, err := ownRealmNames(ctx, tx, b)
	if err != nil {
		return nil, 0, err
	}
	var events []event
	for _, ck := range keys(b.Characters) {
		c := t(b.Characters[ck])
		for _, day := range keys(t(c["days"])) {
			_, first, last := dayValues(t(c["days"])[day])
			at := last
			if at == 0 {
				at = first
			}
			if at != 0 {
				events = append(events, event{at, "day", ck, day})
			}
		}
	}
	for _, k := range keys(t(b.Population["samples"])) {
		if at := n(t(t(b.Population["samples"])[k])["t"]); at != 0 {
			events = append(events, event{at, "sample", k, ""})
		}
	}
	for _, id := range keys(t(b.Population["sweeps"])) {
		sw := t(t(b.Population["sweeps"])[id])
		for _, qk := range keys(t(sw["queries"])) {
			if at := n(t(t(sw["queries"])[qk])["t"]); at != 0 {
				events = append(events, event{at, "query", id, qk})
			}
		}
		for _, ck := range keys(t(sw["observations"])) {
			o := t(t(sw["observations"])[ck])
			if at := n(or(o["observedAt"], o["2"])); at != 0 {
				if _, ok := b.Characters[ck]; ok {
					events = append(events, event{at, "loc", id, ck})
				}
			}
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at < events[j].at })
	var sessions [][]event
	var start, last int64
	for i, e := range events {
		if i == 0 || e.at-last > sessionGap || e.at-start > sessionMax {
			sessions = append(sessions, nil)
			start = e.at
		}
		sessions[len(sessions)-1] = append(sessions[len(sessions)-1], e)
		last = e.at
	}
	parts := map[string]*part{}
	var order []string
	unplaced := 0
	for _, session := range sessions {
		seen := map[string]bool{}
		for _, e := range session {
			switch e.kind {
			case "day":
				seen[e.key] = true
			case "loc":
				seen[e.sub] = true
			}
		}
		names := map[string]bool{}
		for ck := range seen {
			if name := s(t(b.Characters[ck])["name"]); name != "" {
				names[name] = true
			}
		}
		list := make([]string, 0, len(names))
		for name := range names {
			list = append(list, name)
		}
		sort.Strings(list)
		r, err := seenRealm(ctx, tx, region, list, own)
		if err != nil {
			return nil, 0, err
		}
		if r == nil {
			unplaced++
			continue
		}
		p := parts[r.realm]
		if p == nil {
			p = &part{r: *r, chars: map[string]map[string]bool{}, samples: map[string]bool{}, queries: map[string]map[string]bool{}, locs: map[string]map[string]bool{}}
			parts[r.realm] = p
			order = append(order, r.realm)
		}
		for ck := range seen {
			if p.chars[ck] == nil {
				p.chars[ck] = map[string]bool{}
			}
		}
		for _, e := range session {
			switch e.kind {
			case "day":
				p.chars[e.key][e.sub] = true
			case "sample":
				p.samples[e.key] = true
			case "query":
				if p.queries[e.key] == nil {
					p.queries[e.key] = map[string]bool{}
				}
				p.queries[e.key][e.sub] = true
			case "loc":
				if p.locs[e.key] == nil {
					p.locs[e.key] = map[string]bool{}
				}
				p.locs[e.key][e.sub] = true
			}
		}
	}
	sort.Strings(order)
	out := make([]Bucket, 0, len(order))
	for _, realm := range order {
		out = append(out, placed(b, parts[realm].r, parts[realm]))
	}
	return out, unplaced, nil
}

// placed is b on realm r: all of it (p nil) or only the rows of p.
func placed(b *Bucket, r recovered, p *part) Bucket {
	identity := table{}
	for k, v := range b.Identity {
		identity[k] = v
	}
	identity["realmName"] = r.realm
	identity["realmID"] = r.realmID
	identity["realmNormalized"] = r.realmNormalized
	faction := s(identity["faction"])
	if faction == "" {
		faction = "Neutral"
	}
	key := s(identity["region"]) + ":forever:" + r.realm + "-" + faction
	out := Bucket{Key: key, Source: b.Source, Game: "realm:" + key, Identity: identity, Characters: b.Characters, Population: b.Population, Raw: b.Raw}
	regionRealms := map[string]bool{realmKey(r.realm): true}
	for k := range b.RegionRealms {
		regionRealms[k] = true
	}
	out.RegionRealms = regionRealms
	if p == nil {
		return out
	}
	chars := table{}
	for ck, days := range p.chars {
		c := table{}
		for k, v := range t(b.Characters[ck]) {
			c[k] = v
		}
		kept := table{}
		for day := range days {
			kept[day] = t(t(b.Characters[ck])["days"])[day]
		}
		c["days"] = kept
		chars[ck] = c
	}
	pop := table{}
	for k, v := range b.Population {
		pop[k] = v
	}
	samples := table{}
	for k := range p.samples {
		samples[k] = t(b.Population["samples"])[k]
	}
	pop["samples"] = samples
	sweeps := table{}
	ids := map[string]bool{}
	for id := range p.queries {
		ids[id] = true
	}
	for id := range p.locs {
		ids[id] = true
	}
	for id := range ids {
		sw := t(t(b.Population["sweeps"])[id])
		c := table{}
		for k, v := range sw {
			c[k] = v
		}
		qs := table{}
		for qk := range p.queries[id] {
			qs[qk] = t(sw["queries"])[qk]
		}
		c["queries"] = qs
		obs := table{}
		for ck := range p.locs[id] {
			obs[ck] = t(sw["observations"])[ck]
		}
		c["observations"] = obs
		sweeps[id] = c
	}
	pop["sweeps"] = sweeps
	out.Characters = chars
	out.Population = pop
	return out
}
