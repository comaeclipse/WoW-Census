package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/inspects"
	"wowcensus.io/go-site/internal/ingest/ledger"
	"wowcensus.io/go-site/internal/ingest/savedlua"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

type operation struct {
	table     string
	cols      []string
	values    []any
	conflict  []string
	merge     map[string]string
	bucket    *Bucket
	character string
}

func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }
func nonzero(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}
func or(a, b any) any {
	if n(a) != 0 || s(a) != "" {
		return a
	}
	return b
}
func dayValues(v any) (int64, int64, int64) {
	d := t(v)
	return n(or(d["count"], d["1"])), n(or(d["firstSeen"], d["2"])), n(or(d["lastSeen"], d["3"]))
}
func iso(at int64) string { return time.Unix(at, 0).UTC().Format("2006-01-02T15:04:05Z") }

func Prepare(prepareCtx context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Receipt != nil && (in.Receipt.ID != in.ID || in.Receipt.Edition != in.Edition || in.Receipt.SHA256 != staging.Hash(in.Payload)) {
		return nil, fmt.Errorf("source receipt does not match save")
	}
	buckets, err := Decode(in.Payload, in.Edition)
	if err != nil {
		return nil, err
	}
	// Legacy's final repair expands guild realm suffixes using realm spellings
	// actually present in the imported character facts. Build that catalog from
	// this bounded input, rather than scanning/re-writing all stored characters.
	knownRealms := map[string]string{}
	regionRealms := map[string]map[string]bool{}
	for _, b := range buckets {
		region := s(b.Identity["region"])
		if regionRealms[region] == nil {
			regionRealms[region] = map[string]bool{}
		}
		regionRealms[region][realmKey(s(b.Identity["realmName"]))] = true
		for _, key := range keys(b.Characters) {
			realm := displayRealm(s(t(b.Characters[key])["realm"]), b.Identity)
			regionRealms[region][realmKey(realm)] = true
			if strings.Contains(realm, " ") {
				knownRealms[realmKey(realm)] = realm
			}
		}
	}
	for i := range buckets {
		buckets[i].RegionRealms = regionRealms[s(buckets[i].Identity["region"])]
	}
	var ops []operation
	add := func(b *Bucket, name, cols, conflict string, row []any, merge map[string]string, key string) {
		ops = append(ops, operation{name, strings.Split(cols, ","), row, strings.Split(conflict, ","), merge, b, key})
	}
	type addFunc = func(b *Bucket, name, cols, conflict string, row []any, merge map[string]string, key string)
	build := func(b *Bucket, add addFunc) error {
		p := b.Population
		add(b, "census_collection_realms", "game,source_game,region,region_id,realm_id,realm_name,realm_normalized,faction", "game", []any{b.Game, b.Source, s(b.Identity["region"]), nonzero(n(b.Identity["regionID"])), nonzero(n(b.Identity["realmID"])), s(b.Identity["realmName"]), b.Identity["realmNormalized"], b.Identity["faction"]}, map[string]string{"region_id": "excluded.region_id", "realm_id": "excluded.realm_id", "realm_normalized": "excluded.realm_normalized"}, "")
		var latest int64
		for _, key := range keys(b.Characters) {
			c := t(b.Characters[key])
			if n(c["lastSeen"]) > latest {
				latest = n(c["lastSeen"])
			}
			if key == "" || n(c["firstSeen"]) == 0 || n(c["lastSeen"]) == 0 {
				continue
			}
			if s(c["name"]) == "" {
				return fmt.Errorf("character has no observed name")
			}
			fn := s(c["fullName"])
			if fn == "" {
				fn = s(c["name"])
			}
			merge := map[string]string{"first_seen": "LEAST(characters.first_seen,excluded.first_seen)", "last_seen": "GREATEST(characters.last_seen,excluded.last_seen)", "seen_count": "GREATEST(characters.seen_count,excluded.seen_count)"}
			for _, col := range []string{"full_name", "name", "realm", "guild", "level", "race", "class", "class_file", "zone"} {
				merge[col] = "CASE WHEN excluded.last_seen>=characters.last_seen THEN excluded." + col + " ELSE characters." + col + " END"
			}
			guild := s(c["guild"])
			if at := strings.LastIndex(guild, "-"); at > 0 {
				if fixed := knownRealms[realmKey(guild[at+1:])]; fixed != "" && !strings.Contains(guild[at+1:], " ") {
					guild = guild[:at+1] + fixed
				}
			}
			add(b, "characters", "game,source_game,character_key,full_name,name,realm,guild,level,race,class,class_file,zone,first_seen,last_seen,seen_count", "game,source_game,character_key", []any{b.Game, b.Source, legacyKey(key, b.Source), fn, s(c["name"]), displayRealm(s(c["realm"]), b.Identity), guild, n(c["level"]), s(c["race"]), s(c["class"]), s(c["classFile"]), s(c["zone"]), n(c["firstSeen"]), n(c["lastSeen"]), n(c["seenCount"])}, merge, key)
			for _, day := range keys(t(c["days"])) {
				dayNumber, err := strconv.ParseInt(day, 10, 64)
				if err != nil {
					return err
				}
				if dayNumber == 0 {
					continue
				}
				count, first, last := dayValues(t(c["days"])[day])
				add(b, "character_observations", "game,source_game,character_key,day,sightings,first_seen,last_seen", "game,source_game,character_key,day", []any{b.Game, b.Source, legacyKey(key, b.Source), dayNumber, count, first, last}, map[string]string{"sightings": "GREATEST(character_observations.sightings,excluded.sightings)", "first_seen": "LEAST(character_observations.first_seen,excluded.first_seen)", "last_seen": "GREATEST(character_observations.last_seen,excluded.last_seen)"}, key)
			}
		}
		for _, key := range sequence(t(p["samples"])) {
			v := t(t(p["samples"])[key])
			if n(v["t"]) == 0 {
				continue
			}
			var faction any
			if s(v["faction"]) != "" {
				faction = s(v["faction"])
			}
			add(b, "pop_samples", "game,t,faction,observed,total,filter,classes,races", "game,t", []any{b.Game, n(v["t"]), faction, n(v["observed"]), n(or(v["total"], v["observed"])), s(v["filter"]), jsonText(t(v["classes"])), jsonText(t(v["races"]))}, nil, "")
		}
		for _, id := range keys(t(p["sweeps"])) {
			sw := t(t(p["sweeps"])[id])
			queries := t(sw["queries"])
			observed := t(sw["observations"])
			capped := int64(0)
			for index, key := range sequence(queries) {
				q := t(queries[key])
				if q["capped"] == true && q["split"] != true {
					capped++
				}
				qi := n(q["index"])
				if qi == 0 {
					qi = int64(index + 1)
				}
				at := n(q["t"])
				if at == 0 {
					continue
				}
				capFlag := int64(0)
				if q["capped"] == true {
					capFlag = 1
				}
				add(b, "population_sweep_queries", "game,source_game,sweep_id,query_index,observed_at,filter,observed,total,capped", "game,source_game,sweep_id,query_index", []any{b.Game, b.Source, id, qi, at, s(q["filter"]), n(q["observed"]), n(or(q["total"], q["observed"])), capFlag}, nil, "")
			}
			for _, key := range keys(observed) {
				o := t(observed[key])
				at := n(or(o["observedAt"], o["2"]))
				if at == 0 {
					continue
				}
				if _, ok := b.Characters[key]; !ok {
					return fmt.Errorf("location references absent character %s", key)
				}
				add(b, "character_location_observations", "game,source_game,sweep_id,character_key,query_index,observed_at,zone,level,class_file,race", "game,source_game,sweep_id,character_key", []any{b.Game, b.Source, id, legacyKey(key, b.Source), n(or(o["queryIndex"], o["1"])), at, s(or(o["zone"], o["3"])), n(or(o["level"], o["4"])), s(or(o["classFile"], o["5"])), s(or(o["race"], o["6"]))}, nil, key)
			}
			status := s(sw["status"])
			if status == "" {
				status = "partial"
			}
			if n(sw["startedAt"]) == 0 || (status != "active" && status != "partial" && status != "complete") {
				continue
			}
			add(b, "population_sweeps", "game,source_game,sweep_id,started_at,completed_at,status,label,faction,query_count,character_count,capped_count", "game,source_game,sweep_id", []any{b.Game, b.Source, id, n(sw["startedAt"]), nonzero(n(sw["completedAt"])), status, s(sw["label"]), s(sw["faction"]), int64(len(queries)), int64(len(observed)), capped}, map[string]string{"started_at": "LEAST(population_sweeps.started_at,excluded.started_at)", "completed_at": "NULLIF(GREATEST(COALESCE(population_sweeps.completed_at,0),COALESCE(excluded.completed_at,0)),0)", "status": "CASE WHEN population_sweeps.status IN ('complete','partial') THEN population_sweeps.status ELSE excluded.status END", "label": "excluded.label", "faction": "excluded.faction", "query_count": "GREATEST(population_sweeps.query_count,excluded.query_count)", "character_count": "GREATEST(population_sweeps.character_count,excluded.character_count)", "capped_count": "GREATEST(population_sweeps.capped_count,excluded.capped_count)"}, "")
		}
		var updated any
		if latest > 0 {
			updated = iso(latest)
		}
		add(b, "datasets", "game,source_game,updated_at", "game", []any{b.Game, b.Source, updated}, map[string]string{"source_game": "CASE WHEN datasets.updated_at IS NULL OR excluded.updated_at>datasets.updated_at THEN excluded.source_game ELSE datasets.source_game END", "updated_at": "GREATEST(datasets.updated_at,excluded.updated_at)"}, "")
		return nil
	}
	var blank []*Bucket
	for i := range buckets {
		if buckets[i].Blank {
			blank = append(blank, &buckets[i])
			continue
		}
		if err := build(&buckets[i], add); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(ops, func(i, j int) bool {
		a, b := ops[i], ops[j]
		if a.table != b.table {
			return a.table < b.table
		}
		return jsonText(a.values) < jsonText(b.values)
	})
	var plan []ingest.Apply
	for start := 0; start < len(ops); start += 100 {
		end := min(start+100, len(ops))
		batch := ops[start:end]
		plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) { return apply(ctx, tx, batch) })
	}
	// Blank-realm WoW: Forever buckets are placed inside the transaction,
	// from realms already in the database (recover.go).
	for _, bb := range blank {
		bb := bb
		plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			parts, _, err := recoverForever(ctx, tx, bb)
			if err != nil {
				return 0, err
			}
			var local []operation
			localAdd := func(b *Bucket, name, cols, conflict string, row []any, merge map[string]string, key string) {
				local = append(local, operation{name, strings.Split(cols, ","), row, strings.Split(conflict, ","), merge, b, key})
			}
			for i := range parts {
				if err := build(&parts[i], localAdd); err != nil {
					return 0, err
				}
			}
			sort.SliceStable(local, func(i, j int) bool {
				if local[i].table != local[j].table {
					return local[i].table < local[j].table
				}
				return jsonText(local[i].values) < jsonText(local[j].values)
			})
			var total int64
			for start := 0; start < len(local); start += 100 {
				changed, err := apply(ctx, tx, local[start:min(start+100, len(local))])
				if err != nil {
					return 0, err
				}
				total += changed
			}
			return total, nil
		})
	}
	ledgerPlans, err := ledger.Prepare(prepareCtx, in)
	if err != nil {
		return nil, err
	}
	plan = append(plan, ledgerPlans...)
	globals, err := savedlua.Parse(in.Payload)
	if err != nil {
		return nil, err
	}
	if len(savedlua.T(globals["NameplateInspectDB"])) > 0 {
		inspectPlans, err := inspects.PrepareClient(prepareCtx, in)
		if err != nil {
			return nil, err
		}
		plan = append(plan, inspectPlans...)
	}

	market, err := prepareMarket(in, buckets)
	if err != nil {
		return nil, err
	}
	plan = append(plan, market...)
	plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.local_source_files(sha256,relative_path,source_modified_utc,bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, staging.Hash(in.Payload), "companion/"+in.ID+"/WoWCensus.lua", iso(time.Now().Unix()), len(in.Payload))
		if err != nil {
			return 0, err
		}
		for _, b := range buckets {
			bucket := strings.TrimPrefix(b.Game, "realm:")
			if b.Key != bucket {
				bucket += " [recorded classic-beta]"
			}
			_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.local_imports VALUES($1,'population',$2,$3,$4,$5) ON CONFLICT DO NOTHING`, staging.Hash(in.Payload), bucket, b.Source, iso(time.Now().Unix()), jsonText(map[string]any{"game": b.Game}))
			if err != nil {
				return 0, err
			}
		}
		return 0, nil
	})
	return plan, nil
}

func upsert(ctx context.Context, tx pgx.Tx, op operation) (int64, error) {
	args := make([]string, len(op.values))
	for i := range args {
		args[i] = "$" + strconv.Itoa(i+1)
	}
	q := "INSERT INTO marketlens_import." + op.table + "(" + strings.Join(op.cols, ",") + ") VALUES(" + strings.Join(args, ",") + ") ON CONFLICT(" + strings.Join(op.conflict, ",") + ") "
	if len(op.merge) == 0 {
		q += "DO NOTHING"
	} else {
		cols := make([]string, 0, len(op.merge))
		for col := range op.merge {
			cols = append(cols, col)
		}
		sort.Strings(cols)
		var updates, left, right []string
		for _, col := range cols {
			updates = append(updates, col+"="+op.merge[col])
			left = append(left, op.table+"."+col)
			right = append(right, op.merge[col])
		}
		q += "DO UPDATE SET " + strings.Join(updates, ",") + " WHERE ROW(" + strings.Join(left, ",") + ") IS DISTINCT FROM ROW(" + strings.Join(right, ",") + ")"
	}
	tag, err := tx.Exec(ctx, q, op.values...)
	return tag.RowsAffected(), err
}

func apply(ctx context.Context, tx pgx.Tx, ops []operation) (int64, error) {
	type ref struct {
		b   *Bucket
		key string
		c   table
	}
	refs := map[string]ref{}
	for _, op := range ops {
		if op.character != "" {
			refs[op.bucket.Game+"\x00"+op.character] = ref{op.bucket, op.character, t(op.bucket.Characters[op.character])}
		}
	}
	order := make([]string, 0, len(refs))
	for k := range refs {
		order = append(order, k)
	}
	sort.Strings(order)
	var characters []identity.Character
	var guilds []identity.Guild
	guildIndex := map[string]int{}
	for _, key := range order {
		r := refs[key]
		realm := s(r.c["realm"])
		if r.b.Source == "forever" {
			realm = ""
		}
		characters = append(characters, identity.Character{Edition: r.b.Source, Region: s(r.b.Identity["region"]), Realm: realm, Name: s(r.c["name"])})
		if name := s(r.c["guild"]); name != "" {
			guildRealm := realm
			if at := strings.LastIndex(name, "-"); at > 0 {
				suffix := name[at+1:]
				known := r.b.RegionRealms[realmKey(suffix)]
				if !known {
					if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.census_collection_realms WHERE region=$1 AND wc.realm_key(realm_name)=wc.realm_key($2))`, s(r.b.Identity["region"]), suffix).Scan(&known); err != nil {
						return 0, err
					}
				}
				if known {
					name, guildRealm = name[:at], suffix
				}
			}
			ruleset := ""
			if r.b.Source == "forever" {
				label := s(r.b.Identity["realmName"])
				switch {
				case strings.HasSuffix(label, "RP PvP"):
					ruleset = "Roleplay PvP"
				case strings.HasSuffix(label, "RP"):
					ruleset = "Roleplay"
				case strings.HasSuffix(label, "PvP"):
					ruleset = "PvP"
				case strings.HasSuffix(label, "PvE"):
					ruleset = "Normal"
				default:
					return 0, fmt.Errorf("unknown Forever guild ruleset")
				}
			}
			guildIndex[key] = len(guilds)
			guilds = append(guilds, identity.Guild{Edition: r.b.Source, Region: s(r.b.Identity["region"]), Realm: guildRealm, Name: name, Ruleset: ruleset, Faction: s(r.b.Identity["faction"])})
		}
	}
	// Both resolver calls precede every data-row write/lock in this transaction.
	ids, err := identity.ResolveCharacters(ctx, tx, characters)
	if err != nil {
		return 0, err
	}
	gids, err := identity.ResolveGuilds(ctx, tx, guilds)
	if err != nil {
		return 0, err
	}
	byKey := map[string]int64{}
	guildByKey := map[string]int64{}
	for i, key := range order {
		byKey[key] = ids[i]
		if index, ok := guildIndex[key]; ok {
			guildByKey[key] = gids[index]
		}
	}
	changed := int64(0)
	events := map[string][]string{}
	guildEvents := map[string][]string{}
	collections := map[string][]string{}
	for _, op := range ops {
		var oldEdition string
		if op.table == "datasets" || op.table == "census_collection_realms" {
			err = tx.QueryRow(ctx, "SELECT source_game FROM marketlens_import."+op.table+" WHERE game=$1", op.bucket.Game).Scan(&oldEdition)
			if err != nil && err != pgx.ErrNoRows {
				return 0, err
			}
		}
		rows, err := upsert(ctx, tx, op)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", op.table, err)
		}
		changed += rows
		if rows > 0 {
			switch op.table {
			case "pop_samples", "population_sweeps", "population_sweep_queries", "datasets", "census_collection_realms":
				collections[op.bucket.Source] = append(collections[op.bucket.Source], op.bucket.Game)
				if oldEdition != "" && oldEdition != op.bucket.Source {
					collections[oldEdition] = append(collections[oldEdition], op.bucket.Game)
				}
			}
		}
		if op.character == "" {
			continue
		}
		key := op.bucket.Game + "\x00" + op.character
		id := byKey[key]
		if rows > 0 {
			events[op.bucket.Source] = append(events[op.bucket.Source], strconv.FormatInt(id, 10))
		}
		if op.table == "characters" {
			if rows > 0 {
				if err = ingest.EnqueueArmory(ctx, tx, op.bucket.Source, s(op.bucket.Identity["region"]), s(refs[key].c["realm"]), s(refs[key].c["name"])); err != nil {
					return 0, err
				}
			}
			var previous *int64
			var previousCharacter *int64
			if err = tx.QueryRow(ctx, `SELECT identity_id,guild_identity_id FROM marketlens_import.ingest_character_identity WHERE game=$1 AND source_game=$2 AND character_key=$3 FOR UPDATE`, op.bucket.Game, op.bucket.Source, legacyKey(op.character, op.bucket.Source)).Scan(&previousCharacter, &previous); err != nil && err != pgx.ErrNoRows {
				return 0, err
			}
			var guild any
			if guildByKey[key] > 0 {
				guild = guildByKey[key]
			}
			mappingTag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_character_identity VALUES($1,$2,$3,$4,$5)
			 ON CONFLICT(game,source_game,character_key) DO UPDATE SET identity_id=excluded.identity_id,
			 guild_identity_id=CASE WHEN $6 >= (SELECT last_seen FROM marketlens_import.characters WHERE game=$1 AND source_game=$2 AND character_key=$3)
			 THEN excluded.guild_identity_id ELSE ingest_character_identity.guild_identity_id END
			 WHERE (ingest_character_identity.identity_id,ingest_character_identity.guild_identity_id) IS DISTINCT FROM (excluded.identity_id,
			 CASE WHEN $6 >= (SELECT last_seen FROM marketlens_import.characters WHERE game=$1 AND source_game=$2 AND character_key=$3) THEN excluded.guild_identity_id ELSE ingest_character_identity.guild_identity_id END)`, op.bucket.Game, op.bucket.Source, legacyKey(op.character, op.bucket.Source), id, guild, n(refs[key].c["lastSeen"]))
			if err != nil {
				return 0, err
			}
			if mappingTag.RowsAffected() > 0 {
				events[op.bucket.Source] = append(events[op.bucket.Source], strconv.FormatInt(id, 10))
				if previousCharacter != nil && *previousCharacter != id {
					events[op.bucket.Source] = append(events[op.bucket.Source], strconv.FormatInt(*previousCharacter, 10))
				}
			}
			if rows > 0 || mappingTag.RowsAffected() > 0 {
				if previous != nil {
					guildEvents[op.bucket.Source] = append(guildEvents[op.bucket.Source], strconv.FormatInt(*previous, 10))
				}
				if guild != nil {
					guildEvents[op.bucket.Source] = append(guildEvents[op.bucket.Source], strconv.FormatInt(guildByKey[key], 10))
				}
			}
		}
	}
	editions := make([]string, 0, len(events))
	for edition := range events {
		editions = append(editions, edition)
	}
	for edition := range collections {
		if _, exists := events[edition]; !exists {
			editions = append(editions, edition)
		}
	}
	sort.Strings(editions)
	for _, edition := range editions {
		if err = feed.Emit(ctx, tx, "collection", edition, collections[edition]); err != nil {
			return 0, err
		}
		if err = feed.Emit(ctx, tx, "character", edition, events[edition]); err != nil {
			return 0, err
		}
		if err = feed.Emit(ctx, tx, "guild", edition, guildEvents[edition]); err != nil {
			return 0, err
		}
	}
	return changed, nil
}
