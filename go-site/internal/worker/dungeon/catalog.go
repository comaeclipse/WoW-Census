package dungeon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

// Classic WoW shipped dungeons; every other dungeon in ForeverDungeonJournal is new in WoW: Forever.
var classicDungeons = map[string]bool{
	"Ragefire Chasm": true, "The Deadmines": true, "Wailing Caverns": true, "Shadowfang Keep": true,
	"Blackfathom Deeps": true, "The Stockade": true, "Gnomeregan": true, "Razorfen Kraul": true,
	"Scarlet Monastery: Graveyard": true, "Scarlet Monastery: Library": true,
	"Scarlet Monastery: Armory": true, "Scarlet Monastery: Cathedral": true,
	"Razorfen Downs": true, "Uldaman": true, "Zul'Farrak": true, "Maraudon": true,
	"Sunken Temple": true, "Blackrock Depths": true, "Lower Blackrock Spire": true,
	"Upper Blackrock Spire": true, "Dire Maul: East": true, "Dire Maul: West": true,
	"Dire Maul: North": true, "Stratholme: Living": true, "Stratholme: Undead": true,
	"Scholomance": true,
}

// ParsedDungeon is the structured representation of one WoW: Forever dungeon
// from ForeverDungeonJournal (Data/Dungeons.lua + Data/Bosses.lua).
type ParsedDungeon struct {
	Slug           string
	Name           string
	Order          int
	LevelRange     string
	Location       string
	Description    string
	Icon           *string
	IsNew          bool
	LootIncomplete bool
	Bosses         []ParsedBoss
	Trash          []ParsedLoot
	Quests         []ParsedQuest
}

type ParsedBoss struct {
	Order       int
	NpcID       *int
	Name        string
	Level       *string
	Rare        bool
	Description string
	KilledBy    int
	Loot        []ParsedLoot
}

type ParsedLoot struct {
	Order    int
	ItemID   int
	ItemName string
	Slot     string
	Quality  int
	DropFrom *string
}

type ParsedQuest struct {
	Order        int
	QuestID      *int
	Name         string
	Objective    string
	Pickup       *string
	Turnin       *string
	Faction      *string
	Requires     *int
	RewardChoice bool
	Rewards      []ParsedReward
	Bosses       []string
}

type ParsedReward struct {
	Order    int
	ItemID   int
	ItemName string
	Quality  int
}

// ApplyCatalog processes a claimed batch of 'dungeon_catalog' feed items
// (edition 'forever', key = scope in marketlens_import.ingest_dungeon_scopes).
//
// Supported scopes:
//   - "journal:<account>:<char>|<realm>": per-character DungeonJournal save
//     carrying rpgBosses kill checkboxes (strictly incremental delta on
//     forever_dungeon_bosses.killed_by and forever_dungeon_journal.uploaders).
//   - "catalog:forever-dungeon-journal" (JSON bundle of Dungeons.lua, Bosses.lua, version)
//     or split scopes "catalog:dungeons.lua", "catalog:bosses.lua", "catalog:toc":
//     diffs forever_dungeons and its child tables per dungeon, preserving killed_by
//     and uploaders, and refreshes affected Forever combatlog instance names.
//   - "guide:dungeons" / "guide:dungeons.json" and "guide:boss-portraits":
//     diffs forever_dungeon_guides, _guide_paragraphs and _boss_portraits.
func ApplyCatalog(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	scopes := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it.Kind != "dungeon_catalog" || it.Key == "" {
			continue
		}
		if _, ok := seen[it.Key]; !ok {
			seen[it.Key] = struct{}{}
			scopes = append(scopes, it.Key)
		}
	}
	if len(scopes) == 0 {
		return nil
	}
	sort.Strings(scopes)
	if err := lockCatalog(ctx, tx); err != nil {
		return err
	}

	var invalid []string
	for _, scope := range scopes {
		got, err := applyOneCatalogScope(ctx, tx, scope)
		if err != nil {
			return fmt.Errorf("dungeon_catalog %s: %w", scope, err)
		}
		invalid = append(invalid, got...)
	}
	return feed.Invalidate(ctx, tx, "page", dedupStrings(invalid))
}

func applyOneCatalogScope(ctx context.Context, tx pgx.Tx, scope string) ([]string, error) {
	var format, sha string
	var raw []byte
	err := tx.QueryRow(ctx, `
		SELECT s.format, s.content_sha256, d.source_bytes
		  FROM marketlens_import.ingest_dungeon_scopes s
		  JOIN marketlens_import.ingest_dungeon_documents d ON d.content_sha256 = s.content_sha256
		 WHERE s.edition = $1 AND s.scope = $2`, ForeverEdition, scope).
		Scan(&format, &sha, &raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	exists := err == nil

	if strings.HasPrefix(scope, "journal:") {
		return applyPlayerJournalScope(ctx, tx, scope, exists, sha, raw)
	}
	if strings.HasPrefix(scope, "guide:") {
		if !exists {
			return nil, nil
		}
		return applyGuideScope(ctx, tx, scope, format, sha, raw)
	}
	if !exists {
		return nil, nil
	}
	return applyAddonCatalogScope(ctx, tx, scope, format, sha, raw)
}

// ---------------------------------------------------------------------------
// Player DungeonJournal saves (scope = "journal:...") -> killed_by & uploaders
// ---------------------------------------------------------------------------

type bossKillKey struct {
	dungeon string
	bossKey string
}

// ExtractPlayerKills parses DungeonJournal.characterData.rpgBosses from a
// ForeverDungeonJournal.lua save, matching build-forever-dungeons.py read_kills().
func ExtractPlayerKills(raw []byte) (kills []bossKillKey, hasKills bool, err error) {
	assigns, err := luaAssignments(string(raw))
	if err != nil {
		return nil, false, err
	}
	seen := map[bossKillKey]struct{}{}
	for _, a := range assigns {
		if a.Target != "DungeonJournal" {
			continue
		}
		root, ok := a.Value.(map[any]any)
		if !ok {
			continue
		}
		if _, hasChar := root["character"]; !hasChar {
			continue
		}
		cd, ok := root["characterData"].(map[any]any)
		if !ok {
			continue
		}
		bt, ok := cd["rpgBosses"].(map[any]any)
		if !ok || len(bt) == 0 {
			continue
		}
		hasKills = true
		for dk, dv := range bt {
			dungeonName, ok := dk.(string)
			if !ok {
				continue
			}
			bossMap, ok := dv.(map[any]any)
			if !ok {
				continue
			}
			for bk, bv := range bossMap {
				if !luaTruthy(bv) {
					continue
				}
				seen[bossKillKey{
					dungeon: dungeonName,
					bossKey: strings.ToLower(fmt.Sprint(bk)),
				}] = struct{}{}
			}
		}
	}
	kills = make([]bossKillKey, 0, len(seen))
	for k := range seen {
		kills = append(kills, k)
	}
	sort.Slice(kills, func(i, j int) bool {
		if kills[i].dungeon != kills[j].dungeon {
			return kills[i].dungeon < kills[j].dungeon
		}
		return kills[i].bossKey < kills[j].bossKey
	})
	return kills, hasKills, nil
}

func luaTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[any]any:
		return len(x) > 0
	default:
		return true
	}
}

func applyPlayerJournalScope(ctx context.Context, tx pgx.Tx, scope string, exists bool, sha string, raw []byte) ([]string, error) {
	var prevSHA string
	var prevHasKills bool
	err := tx.QueryRow(ctx, `SELECT content_sha256, has_kills FROM wc.dungeon_journal_scope WHERE scope = $1 FOR UPDATE`, scope).
		Scan(&prevSHA, &prevHasKills)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	hadApplied := err == nil

	if exists && hadApplied && prevSHA == sha {
		return nil, nil
	}
	if !exists && !hadApplied {
		return nil, nil
	}

	var newKills []bossKillKey
	var newHasKills bool
	if exists {
		var perr error
		newKills, newHasKills, perr = ExtractPlayerKills(raw)
		if perr != nil {
			return nil, perr
		}
	}

	// Read old kills for this scope.
	rows, err := tx.Query(ctx, `SELECT dungeon_name, boss_key FROM wc.dungeon_journal_scope_kills WHERE scope = $1`, scope)
	if err != nil {
		return nil, err
	}
	oldKills, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (bossKillKey, error) {
		var k bossKillKey
		return k, r.Scan(&k.dungeon, &k.bossKey)
	})
	if err != nil {
		return nil, err
	}

	deltas := map[bossKillKey]int{}
	for _, k := range oldKills {
		deltas[k]--
	}
	for _, k := range newKills {
		deltas[k]++
	}

	if !exists {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.dungeon_journal_scope WHERE scope = $1`, scope); err != nil {
			return nil, err
		}
	} else {
		if _, err := tx.Exec(ctx, `
			INSERT INTO wc.dungeon_journal_scope (scope, content_sha256, has_kills, applied_at)
			VALUES ($1, $2, $3, now())
			ON CONFLICT (scope) DO UPDATE
			   SET content_sha256 = EXCLUDED.content_sha256,
			       has_kills = EXCLUDED.has_kills,
			       applied_at = now()`, scope, sha, newHasKills); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.dungeon_journal_scope_kills WHERE scope = $1`, scope); err != nil {
			return nil, err
		}
		for _, k := range newKills {
			if _, err := tx.Exec(ctx, `
				INSERT INTO wc.dungeon_journal_scope_kills (scope, dungeon_name, boss_key)
				VALUES ($1, $2, $3)`, scope, k.dungeon, k.bossKey); err != nil {
				return nil, err
			}
		}
	}

	// Apply boss kill deltas and collect touched dungeons.
	changedKeys := make([]bossKillKey, 0, len(deltas))
	for k, d := range deltas {
		if d != 0 {
			changedKeys = append(changedKeys, k)
		}
	}
	sort.Slice(changedKeys, func(i, j int) bool {
		if changedKeys[i].dungeon != changedKeys[j].dungeon {
			return changedKeys[i].dungeon < changedKeys[j].dungeon
		}
		return changedKeys[i].bossKey < changedKeys[j].bossKey
	})

	touchedDungeons := map[string]struct{}{}
	for _, k := range changedKeys {
		d := deltas[k]
		touchedDungeons[k.dungeon] = struct{}{}
		if d > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO wc.dungeon_journal_boss_counts (dungeon_name, boss_key, kill_count)
				VALUES ($1, $2, $3)
				ON CONFLICT (dungeon_name, boss_key) DO UPDATE
				   SET kill_count = wc.dungeon_journal_boss_counts.kill_count + EXCLUDED.kill_count`,
				k.dungeon, k.bossKey, d); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(ctx, `
				UPDATE wc.dungeon_journal_boss_counts
				   SET kill_count = kill_count + $3
				 WHERE dungeon_name = $1 AND boss_key = $2`, k.dungeon, k.bossKey, d); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM wc.dungeon_journal_boss_counts
				 WHERE dungeon_name = $1 AND boss_key = $2 AND kill_count <= 0`, k.dungeon, k.bossKey); err != nil {
				return nil, err
			}
		}
	}

	// Update uploaders delta on forever_dungeon_journal (if row exists).
	uploadDelta := 0
	if newHasKills && !prevHasKills {
		uploadDelta = 1
	} else if !newHasKills && prevHasKills {
		uploadDelta = -1
	}
	if uploadDelta != 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE marketlens_import.forever_dungeon_journal
			   SET uploaders = greatest(0, uploaders + $1), built_at = now()
			 WHERE id = 1`, uploadDelta); err != nil {
			return nil, err
		}
	}

	// Recompute killed_by ONLY for bosses in touched dungeons.
	var invalid []string
	if uploadDelta != 0 {
		invalid = append(invalid, "skin:dungeon:")
	}
	if len(touchedDungeons) > 0 {
		dNames := make([]string, 0, len(touchedDungeons))
		for dn := range touchedDungeons {
			dNames = append(dNames, dn)
		}
		sort.Strings(dNames)

		rows, err := tx.Query(ctx, `
			UPDATE marketlens_import.forever_dungeon_bosses b
			   SET killed_by = greatest(
			       coalesce((SELECT c.kill_count FROM wc.dungeon_journal_boss_counts c
			                  WHERE c.dungeon_name = d.name AND b.npc_id IS NOT NULL AND c.boss_key = b.npc_id::text), 0),
			       coalesce((SELECT c.kill_count FROM wc.dungeon_journal_boss_counts c
			                  WHERE c.dungeon_name = d.name AND c.boss_key = lower(b.name)), 0)
			   )
			  FROM marketlens_import.forever_dungeons d
			 WHERE b.dungeon_slug = d.slug AND d.name = ANY($1)
			   AND b.killed_by IS DISTINCT FROM greatest(
			       coalesce((SELECT c.kill_count FROM wc.dungeon_journal_boss_counts c
			                  WHERE c.dungeon_name = d.name AND b.npc_id IS NOT NULL AND c.boss_key = b.npc_id::text), 0),
			       coalesce((SELECT c.kill_count FROM wc.dungeon_journal_boss_counts c
			                  WHERE c.dungeon_name = d.name AND c.boss_key = lower(b.name)), 0)
			   )
			RETURNING b.dungeon_slug, b.name`, dNames)
		if err != nil {
			return nil, err
		}
		type updatedBoss struct{ slug, name string }
		updated, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (updatedBoss, error) {
			var u updatedBoss
			return u, r.Scan(&u.slug, &u.name)
		})
		if err != nil {
			return nil, err
		}
		if len(updated) > 0 {
			invalid = append(invalid, "skin:dungeon:")
			for _, u := range updated {
				invalid = append(invalid, "skin:dungeon:"+u.slug)
				if ns := slugify(u.name); ns != "" {
					invalid = append(invalid, "skin:npc:"+ns)
				}
			}
		}
	}
	return invalid, nil
}

// ---------------------------------------------------------------------------
// Addon Dungeon Journal catalog (Data/Dungeons.lua + Data/Bosses.lua + .toc)
// ---------------------------------------------------------------------------

type catalogBundle struct {
	Version     *string         `json:"version"`
	DungeonsLua string          `json:"dungeons_lua"`
	BossesLua   string          `json:"bosses_lua"`
	TOC         string          `json:"toc"`
	Dungeons    []ParsedDungeon `json:"dungeons"`
}

var (
	reDBIndex  = regexp.MustCompile(`^(?:FDJ\.)?DB\[(".*")\]$`)
	reTOCVer   = regexp.MustCompile(`(?m)^## Version:\s*(\S+)`)
)

// ReadJournal parses ForeverDungeonJournal Data/Dungeons.lua, Data/Bosses.lua
// and ForeverDungeonJournal.toc into canonical ParsedDungeon rows matching
// tools/build-forever-dungeons.py read_journal().
func ReadJournal(dungeonsLua, bossesLua, tocText string, overrideVersion *string) ([]ParsedDungeon, *string, error) {
	db := map[string]any{}
	var order []string
	levels := map[string]map[string]any{}

	dAssigns, err := luaAssignments(dungeonsLua)
	if err != nil {
		return nil, nil, fmt.Errorf("Dungeons.lua: %w", err)
	}
	for _, a := range dAssigns {
		switch {
		case a.Target == "FDJ.DB":
			if m, ok := a.Value.(map[any]any); ok {
				for k, v := range m {
					if ks, ok := k.(string); ok {
						db[ks] = v
					}
				}
			}
		case a.Target == "FDJ.ORDER":
			if arr, ok := a.Value.([]any); ok {
				order = order[:0]
				for _, x := range arr {
					if s, ok := x.(string); ok {
						order = append(order, s)
					}
				}
			}
		default:
			if m := reDBIndex.FindStringSubmatch(a.Target); m != nil {
				var k string
				if err := json.Unmarshal([]byte(m[1]), &k); err == nil {
					db[k] = a.Value
				}
			}
		}
	}

	if strings.TrimSpace(bossesLua) != "" {
		bAssigns, err := luaAssignments(bossesLua)
		if err != nil {
			return nil, nil, fmt.Errorf("Bosses.lua: %w", err)
		}
		for _, a := range bAssigns {
			if a.Target == "FDJ.BOSS_LEVELS" {
				if m, ok := a.Value.(map[any]any); ok {
					for dk, dv := range m {
						ds, ok := dk.(string)
						if !ok {
							continue
						}
						if bm, ok := dv.(map[any]any); ok {
							inner := map[string]any{}
							for bk, bv := range bm {
								if bs, ok := bk.(string); ok {
									inner[bs] = bv
								}
							}
							levels[ds] = inner
						}
					}
				}
			}
		}
	}

	version := overrideVersion
	if version == nil && tocText != "" {
		if m := reTOCVer.FindStringSubmatch(tocText); m != nil {
			v := m[1]
			version = &v
		}
	}

	inOrder := map[string]bool{}
	for _, n := range order {
		inOrder[n] = true
	}
	var rest []string
	for n := range db {
		if !inOrder[n] {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	names := append(append([]string{}, order...), rest...)

	out := make([]ParsedDungeon, 0, len(names))
	for pos, name := range names {
		d, ok := db[name].(map[any]any)
		if !ok {
			continue
		}
		var bosses []ParsedBoss
		var trash []ParsedLoot
		for _, rawBoss := range luaList(d["bosses"]) {
			bm, ok := rawBoss.(map[any]any)
			if !ok {
				continue
			}
			loot := parseLootRows(bm["loot"])
			if luaTruthy(bm["trash"]) {
				trash = append(trash, loot...)
				continue
			}
			bName, _ := bm["name"].(string)
			var npcID *int
			if v, ok := bm["npcID"].(int64); ok {
				x := int(v)
				npcID = &x
			}
			var lvlStr *string
			if lvlVal := levels[name][bName]; luaTruthy(lvlVal) {
				s := fmt.Sprint(lvlVal)
				lvlStr = &s
			}
			desc, _ := bm["description"].(string)
			bosses = append(bosses, ParsedBoss{
				Order:       len(bosses),
				NpcID:       npcID,
				Name:        bName,
				Level:       lvlStr,
				Rare:        luaTruthy(bm["rare"]),
				Description: desc,
				Loot:        loot,
			})
		}
		for i := range trash {
			trash[i].Order = i
		}
		out = append(out, ParsedDungeon{
			Slug:           slugify(name),
			Name:           name,
			Order:          pos,
			LevelRange:     luaStr(d["level"]),
			Location:       luaStr(d["location"]),
			Description:    luaStr(d["description"]),
			Icon:           iconName(luaStr(d["icon"])),
			IsNew:          !classicDungeons[name],
			LootIncomplete: luaTruthy(d["fullItemsTBD"]),
			Bosses:         bosses,
			Trash:          trash,
			Quests:         parseQuestDetails(d["quests"], bosses),
		})
	}
	return out, version, nil
}

func luaList(v any) []any {
	if arr, ok := v.([]any); ok {
		return arr
	}
	return nil
}

func luaStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func iconName(p string) *string {
	if p == "" {
		return nil
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if idx := strings.LastIndexByte(p, '/'); idx >= 0 {
		p = p[idx+1:]
	}
	p = strings.ToLower(p)
	if p == "" {
		return nil
	}
	return &p
}

func parseLootRows(v any) []ParsedLoot {
	var out []ParsedLoot
	for _, raw := range luaList(v) {
		row, ok := raw.([]any)
		if !ok || len(row) < 2 {
			continue
		}
		id, ok := row[0].(int64)
		if !ok {
			continue
		}
		name, _ := row[1].(string)
		slot := ""
		if len(row) > 2 {
			if s, ok := row[2].(string); ok {
				slot = s
			}
		}
		quality := 1
		if len(row) > 3 {
			if q, ok := row[3].(int64); ok {
				quality = int(q)
			}
		}
		var from *string
		if len(row) > 4 {
			if s, ok := row[4].(string); ok {
				x := s
				from = &x
			}
		}
		out = append(out, ParsedLoot{
			Order:    len(out),
			ItemID:   int(id),
			ItemName: name,
			Slot:     slot,
			Quality:  quality,
			DropFrom: from,
		})
	}
	return out
}

func parseQuestDetails(v any, bosses []ParsedBoss) []ParsedQuest {
	var out []ParsedQuest
	for _, raw := range luaList(v) {
		row, ok := raw.(map[any]any)
		if !ok {
			continue
		}
		name, ok := row["name"].(string)
		if !ok {
			continue
		}
		obj := luaStr(row["objective"])
		var rewards []ParsedReward
		for _, rr := range luaList(row["rewardItems"]) {
			rArr, ok := rr.([]any)
			if !ok || len(rArr) < 3 {
				continue
			}
			id, ok1 := rArr[0].(int64)
			rn, ok2 := rArr[1].(string)
			q, ok3 := rArr[2].(int64)
			if !ok1 || !ok2 || !ok3 {
				continue
			}
			rewards = append(rewards, ParsedReward{
				Order:    len(rewards),
				ItemID:   int(id),
				ItemName: rn,
				Quality:  int(q),
			})
		}
		var qid *int
		if id, ok := row["id"].(int64); ok {
			x := int(id)
			qid = &x
		}
		var req *int
		if r, ok := row["requires"].(int64); ok {
			x := int(r)
			req = &x
		}
		optStr := func(key string) *string {
			if s, ok := row[key].(string); ok && strings.TrimSpace(s) != "" {
				x := s
				return &x
			}
			return nil
		}
		rc, _ := row["rewardChoice"].(bool)
		var qBosses []string
		for _, b := range bosses {
			if b.Name != "" && containsWordInsensitive(obj, b.Name) {
				qBosses = append(qBosses, b.Name)
			}
		}
		out = append(out, ParsedQuest{
			Order:        len(out),
			QuestID:      qid,
			Name:         name,
			Objective:    obj,
			Pickup:       optStr("pickup"),
			Turnin:       optStr("turnin"),
			Faction:      optStr("faction"),
			Requires:     req,
			RewardChoice: rc,
			Rewards:      rewards,
			Bosses:       qBosses,
		})
	}
	return out
}

// containsWordInsensitive matches Python's re.search(rf"(?<!\w){re.escape(needle)}(?!\w)", haystack, re.I).
func containsWordInsensitive(haystack, needle string) bool {
	if needle == "" || haystack == "" {
		return false
	}
	hr := []rune(strings.ToLower(haystack))
	nr := []rune(strings.ToLower(needle))
	if len(nr) > len(hr) {
		return false
	}
	isWord := func(r rune) bool {
		return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	limit := len(hr) - len(nr)
	for i := 0; i <= limit; i++ {
		if i > 0 && isWord(hr[i-1]) {
			continue
		}
		match := true
		for j := 0; j < len(nr); j++ {
			if hr[i+j] != nr[j] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if i+len(nr) < len(hr) && isWord(hr[i+len(nr)]) {
			continue
		}
		return true
	}
	return false
}

func applyAddonCatalogScope(ctx context.Context, tx pgx.Tx, scope, format, sha string, raw []byte) ([]string, error) {
	var prevSHA string
	err := tx.QueryRow(ctx, `SELECT content_sha256 FROM wc.dungeon_catalog_applied WHERE scope = $1 FOR UPDATE`, scope).Scan(&prevSHA)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil && prevSHA == sha {
		return nil, nil
	}

	var dungeons []ParsedDungeon
	var version *string
	switch {
	case format == "json":
		var b catalogBundle
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("catalog json %s: %w", scope, err)
		}
		if len(b.Dungeons) > 0 {
			dungeons = b.Dungeons
			version = b.Version
		} else if b.DungeonsLua != "" {
			dungeons, version, err = ReadJournal(b.DungeonsLua, b.BossesLua, b.TOC, b.Version)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, nil
		}
	case scope == "catalog:dungeons.lua" || scope == "catalog:bosses.lua" || scope == "catalog:toc":
		// Read sibling scopes so all three files combine cleanly.
		dLua, err := readCatalogScopeBytes(ctx, tx, "catalog:dungeons.lua")
		if err != nil || len(dLua) == 0 {
			return nil, err
		}
		bLua, err := readCatalogScopeBytes(ctx, tx, "catalog:bosses.lua")
		if err != nil {
			return nil, err
		}
		toc, err := readCatalogScopeBytes(ctx, tx, "catalog:toc")
		if err != nil {
			return nil, err
		}
		dungeons, version, err = ReadJournal(string(dLua), string(bLua), string(toc), nil)
		if err != nil {
			return nil, err
		}
	default:
		// Raw Dungeons.lua capture in a single scope.
		dungeons, version, err = ReadJournal(string(raw), "", "", nil)
		if err != nil {
			return nil, err
		}
		if len(dungeons) == 0 {
			return nil, nil
		}
	}

	invalid, err := syncForeverDungeons(ctx, tx, dungeons, version)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO wc.dungeon_catalog_applied (scope, format, content_sha256, applied_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (scope) DO UPDATE
		   SET format = EXCLUDED.format,
		       content_sha256 = EXCLUDED.content_sha256,
		       applied_at = now()`, scope, format, sha); err != nil {
		return nil, err
	}
	return invalid, nil
}

func readCatalogScopeBytes(ctx context.Context, tx pgx.Tx, scope string) ([]byte, error) {
	var b []byte
	err := tx.QueryRow(ctx, `
		SELECT d.source_bytes
		  FROM marketlens_import.ingest_dungeon_scopes s
		  JOIN marketlens_import.ingest_dungeon_documents d ON d.content_sha256 = s.content_sha256
		 WHERE s.edition = $1 AND s.scope = $2`, ForeverEdition, scope).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// syncForeverDungeons diffs incoming ParsedDungeon definitions against the
// stored forever_dungeon* tables per dungeon, preserving player killed_by
// counts and uploaders, and refreshing only affected combatlog boss instances.
func syncForeverDungeons(ctx context.Context, tx pgx.Tx, dungeons []ParsedDungeon, version *string) ([]string, error) {
	// Load current uploaders and boss kill counts from wc.dungeon_journal_*.
	var uploaders int
	if err := tx.QueryRow(ctx, `SELECT count(*)::int FROM wc.dungeon_journal_scope WHERE has_kills`).Scan(&uploaders); err != nil {
		return nil, err
	}
	killCounts := map[bossKillKey]int{}
	rows, err := tx.Query(ctx, `SELECT dungeon_name, boss_key, kill_count FROM wc.dungeon_journal_boss_counts WHERE kill_count > 0`)
	if err != nil {
		return nil, err
	}
	var dk, bk string
	var kc int
	if _, err := pgx.ForEachRow(rows, []any{&dk, &bk, &kc}, func() error {
		killCounts[bossKillKey{dungeon: dk, bossKey: bk}] = kc
		return nil
	}); err != nil {
		return nil, err
	}

	// Populate killed_by on incoming bosses from wc.dungeon_journal_boss_counts.
	for di := range dungeons {
		d := &dungeons[di]
		for bi := range d.Bosses {
			b := &d.Bosses[bi]
			n := killCounts[bossKillKey{dungeon: d.Name, bossKey: strings.ToLower(b.Name)}]
			if b.NpcID != nil && *b.NpcID != 0 {
				if byID := killCounts[bossKillKey{dungeon: d.Name, bossKey: strconv.Itoa(*b.NpcID)}]; byID > n {
					n = byID
				}
			}
			b.KilledBy = n
		}
	}

	// Compute canonical content_sha256 for forever_dungeon_journal.
	digest := journalDigest(version, uploaders, dungeons)
	var curDigest string
	err = tx.QueryRow(ctx, `SELECT content_sha256 FROM marketlens_import.forever_dungeon_journal WHERE id = 1`).Scan(&curDigest)
	if err == nil && curDigest == digest {
		return nil, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	// Snapshot existing dungeon slugs and boss npc_ids for diffing.
	oldSlugs := map[string]string{} // slug -> name
	rows, err = tx.Query(ctx, `SELECT slug, name FROM marketlens_import.forever_dungeons`)
	if err != nil {
		return nil, err
	}
	var sl, nm string
	if _, err := pgx.ForEachRow(rows, []any{&sl, &nm}, func() error {
		oldSlugs[sl] = nm
		return nil
	}); err != nil {
		return nil, err
	}

	oldBossNPCs := map[string]map[int]struct{}{}
	rows, err = tx.Query(ctx, `SELECT dungeon_slug, npc_id FROM marketlens_import.forever_dungeon_bosses WHERE npc_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	var nid int
	if _, err := pgx.ForEachRow(rows, []any{&sl, &nid}, func() error {
		if oldBossNPCs[sl] == nil {
			oldBossNPCs[sl] = map[int]struct{}{}
		}
		oldBossNPCs[sl][nid] = struct{}{}
		return nil
	}); err != nil {
		return nil, err
	}

	newSlugs := map[string]struct{}{}
	var invalid []string
	changedBossNPCs := map[int]struct{}{}

	// Remove dungeons no longer present in the catalog.
	for _, d := range dungeons {
		newSlugs[d.Slug] = struct{}{}
	}
	for oldSlug := range oldSlugs {
		if _, keep := newSlugs[oldSlug]; !keep {
			if _, err := tx.Exec(ctx, `DELETE FROM marketlens_import.forever_dungeons WHERE slug = $1`, oldSlug); err != nil {
				return nil, err
			}
			invalid = append(invalid, "skin:dungeon:", "skin:dungeon:"+oldSlug)
			for id := range oldBossNPCs[oldSlug] {
				changedBossNPCs[id] = struct{}{}
			}
		}
	}

	// Upsert each dungeon; only rewrite child tables of a dungeon when its snapshot differs.
	for _, d := range dungeons {
		changed, bossSlugs, itemIDs, err := upsertOneDungeon(ctx, tx, d)
		if err != nil {
			return nil, err
		}
		if !changed {
			continue
		}
		invalid = append(invalid, "skin:dungeon:", "skin:dungeon:"+d.Slug)
		for _, bs := range bossSlugs {
			invalid = append(invalid, "skin:npc:"+bs)
		}
		for _, id := range itemIDs {
			invalid = append(invalid, fmt.Sprintf("skin:itempage:forever:%d", id))
		}
		// Track any boss NPC IDs added/removed/renamed for combatlog instance places.
		newSet := map[int]struct{}{}
		for _, b := range d.Bosses {
			if b.NpcID != nil {
				newSet[*b.NpcID] = struct{}{}
			}
		}
		if oldSlugs[d.Slug] != d.Name {
			for id := range oldBossNPCs[d.Slug] {
				changedBossNPCs[id] = struct{}{}
			}
			for id := range newSet {
				changedBossNPCs[id] = struct{}{}
			}
		} else {
			for id := range oldBossNPCs[d.Slug] {
				if _, ok := newSet[id]; !ok {
					changedBossNPCs[id] = struct{}{}
				}
			}
			for id := range newSet {
				if _, ok := oldBossNPCs[d.Slug][id]; !ok {
					changedBossNPCs[id] = struct{}{}
				}
			}
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO marketlens_import.forever_dungeon_journal (id, addon, author, version, uploaders, content_sha256, built_at)
		VALUES (1, 'Dungeon Journal', 'Exehn', $1, $2, $3, now())
		ON CONFLICT (id) DO UPDATE
		   SET version = EXCLUDED.version,
		       uploaders = EXCLUDED.uploaders,
		       content_sha256 = EXCLUDED.content_sha256,
		       built_at = EXCLUDED.built_at`, version, uploaders, digest); err != nil {
		return nil, err
	}

	// If any boss npc_id or dungeon name changed, recompute ONLY the combatlog
	// files that saw those boss NPCs.
	if len(changedBossNPCs) > 0 {
		ids := make([]int, 0, len(changedBossNPCs))
		for id := range changedBossNPCs {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		instInvalid, err := recomputeBossNPCInstances(ctx, tx, ids)
		if err != nil {
			return nil, err
		}
		invalid = append(invalid, instInvalid...)
	}
	return invalid, nil
}

func upsertOneDungeon(ctx context.Context, tx pgx.Tx, d ParsedDungeon) (changed bool, bossSlugs []string, itemIDs []int, err error) {
	// Compare current stored state for this single dungeon so unchanged dungeons make zero writes.
	cur, exists, err := loadStoredDungeon(ctx, tx, d.Slug)
	if err != nil {
		return false, nil, nil, err
	}
	if exists && dungeonEqual(cur, d) {
		return false, nil, nil, nil
	}

	// Collect old + new boss slugs and item IDs for targeted invalidation.
	seenBoss := map[string]struct{}{}
	seenItem := map[int]struct{}{}
	collect := func(x ParsedDungeon) {
		for _, b := range x.Bosses {
			if s := slugify(b.Name); s != "" {
				seenBoss[s] = struct{}{}
			}
			for _, it := range b.Loot {
				seenItem[it.ItemID] = struct{}{}
			}
		}
		for _, it := range x.Trash {
			seenItem[it.ItemID] = struct{}{}
		}
		for _, q := range x.Quests {
			for _, rw := range q.Rewards {
				seenItem[rw.ItemID] = struct{}{}
			}
		}
	}
	if exists {
		collect(cur)
	}
	collect(d)

	if _, err := tx.Exec(ctx, `
		INSERT INTO marketlens_import.forever_dungeons
			(slug, name, sort_order, level_range, location, description, icon, is_new, loot_incomplete)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (slug) DO UPDATE
		   SET name = EXCLUDED.name, sort_order = EXCLUDED.sort_order,
		       level_range = EXCLUDED.level_range, location = EXCLUDED.location,
		       description = EXCLUDED.description, icon = EXCLUDED.icon,
		       is_new = EXCLUDED.is_new, loot_incomplete = EXCLUDED.loot_incomplete`,
		d.Slug, d.Name, d.Order, d.LevelRange, d.Location, d.Description, d.Icon, d.IsNew, d.LootIncomplete); err != nil {
		return false, nil, nil, err
	}

	// Replace only this dungeon's child rows (bosses cascade to boss_loot; quests cascade to rewards/bosses).
	for _, tbl := range []string{"forever_dungeon_bosses", "forever_dungeon_trash_loot", "forever_dungeon_quests"} {
		if _, err := tx.Exec(ctx, `DELETE FROM marketlens_import.`+tbl+` WHERE dungeon_slug = $1`, d.Slug); err != nil {
			return false, nil, nil, err
		}
	}

	for _, b := range d.Bosses {
		if _, err := tx.Exec(ctx, `
			INSERT INTO marketlens_import.forever_dungeon_bosses
				(dungeon_slug, boss_order, npc_id, name, level, rare, description, killed_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			d.Slug, b.Order, b.NpcID, b.Name, b.Level, b.Rare, b.Description, b.KilledBy); err != nil {
			return false, nil, nil, err
		}
		for _, it := range b.Loot {
			if _, err := tx.Exec(ctx, `
				INSERT INTO marketlens_import.forever_dungeon_boss_loot
					(dungeon_slug, boss_order, loot_order, item_id, item_name, slot, quality, drop_from)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
				d.Slug, b.Order, it.Order, it.ItemID, it.ItemName, it.Slot, it.Quality, it.DropFrom); err != nil {
				return false, nil, nil, err
			}
		}
	}
	for _, it := range d.Trash {
		if _, err := tx.Exec(ctx, `
			INSERT INTO marketlens_import.forever_dungeon_trash_loot
				(dungeon_slug, loot_order, item_id, item_name, slot, quality, drop_from)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			d.Slug, it.Order, it.ItemID, it.ItemName, it.Slot, it.Quality, it.DropFrom); err != nil {
			return false, nil, nil, err
		}
	}
	for _, q := range d.Quests {
		if _, err := tx.Exec(ctx, `
			INSERT INTO marketlens_import.forever_dungeon_quests
				(dungeon_slug, quest_order, quest_id, name, objective, pickup, turnin, faction, requires_level, reward_choice)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			d.Slug, q.Order, q.QuestID, q.Name, q.Objective, q.Pickup, q.Turnin, q.Faction, q.Requires, q.RewardChoice); err != nil {
			return false, nil, nil, err
		}
		for _, rw := range q.Rewards {
			if _, err := tx.Exec(ctx, `
				INSERT INTO marketlens_import.forever_dungeon_quest_rewards
					(dungeon_slug, quest_order, reward_order, item_id, item_name, quality)
				VALUES ($1,$2,$3,$4,$5,$6)`,
				d.Slug, q.Order, rw.Order, rw.ItemID, rw.ItemName, rw.Quality); err != nil {
				return false, nil, nil, err
			}
		}
		for oi, bn := range q.Bosses {
			if _, err := tx.Exec(ctx, `
				INSERT INTO marketlens_import.forever_dungeon_quest_bosses
					(dungeon_slug, quest_order, boss_order, boss_name)
				VALUES ($1,$2,$3,$4)`,
				d.Slug, q.Order, oi, bn); err != nil {
				return false, nil, nil, err
			}
		}
	}

	for bs := range seenBoss {
		bossSlugs = append(bossSlugs, bs)
	}
	for id := range seenItem {
		itemIDs = append(itemIDs, id)
	}
	return true, bossSlugs, itemIDs, nil
}

func loadStoredDungeon(ctx context.Context, tx pgx.Tx, slug string) (ParsedDungeon, bool, error) {
	var d ParsedDungeon
	err := tx.QueryRow(ctx, `
		SELECT slug, name, sort_order, coalesce(level_range, ''), coalesce(location, ''),
		       coalesce(description, ''), icon, is_new, loot_incomplete
		  FROM marketlens_import.forever_dungeons WHERE slug = $1`, slug).
		Scan(&d.Slug, &d.Name, &d.Order, &d.LevelRange, &d.Location, &d.Description, &d.Icon, &d.IsNew, &d.LootIncomplete)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}

	bLoot := map[int][]ParsedLoot{}
	rows, err := tx.Query(ctx, `
		SELECT boss_order, loot_order, item_id, coalesce(item_name, ''), coalesce(slot, ''), coalesce(quality, 1)::int, drop_from
		  FROM marketlens_import.forever_dungeon_boss_loot WHERE dungeon_slug = $1 ORDER BY boss_order, loot_order`, slug)
	if err != nil {
		return d, false, err
	}
	var bo int
	var it ParsedLoot
	if _, err := pgx.ForEachRow(rows, []any{&bo, &it.Order, &it.ItemID, &it.ItemName, &it.Slot, &it.Quality, &it.DropFrom}, func() error {
		bLoot[bo] = append(bLoot[bo], it)
		return nil
	}); err != nil {
		return d, false, err
	}

	rows, err = tx.Query(ctx, `
		SELECT boss_order, npc_id, name, level, rare, coalesce(description, ''), killed_by
		  FROM marketlens_import.forever_dungeon_bosses WHERE dungeon_slug = $1 ORDER BY boss_order`, slug)
	if err != nil {
		return d, false, err
	}
	var b ParsedBoss
	if _, err := pgx.ForEachRow(rows, []any{&b.Order, &b.NpcID, &b.Name, &b.Level, &b.Rare, &b.Description, &b.KilledBy}, func() error {
		x := b
		x.Loot = bLoot[x.Order]
		d.Bosses = append(d.Bosses, x)
		return nil
	}); err != nil {
		return d, false, err
	}

	rows, err = tx.Query(ctx, `
		SELECT loot_order, item_id, coalesce(item_name, ''), coalesce(slot, ''), coalesce(quality, 1)::int, drop_from
		  FROM marketlens_import.forever_dungeon_trash_loot WHERE dungeon_slug = $1 ORDER BY loot_order`, slug)
	if err != nil {
		return d, false, err
	}
	if _, err := pgx.ForEachRow(rows, []any{&it.Order, &it.ItemID, &it.ItemName, &it.Slot, &it.Quality, &it.DropFrom}, func() error {
		d.Trash = append(d.Trash, it)
		return nil
	}); err != nil {
		return d, false, err
	}

	qRewards := map[int][]ParsedReward{}
	rows, err = tx.Query(ctx, `
		SELECT quest_order, reward_order, item_id, coalesce(item_name, ''), coalesce(quality, 1)::int
		  FROM marketlens_import.forever_dungeon_quest_rewards WHERE dungeon_slug = $1 ORDER BY quest_order, reward_order`, slug)
	if err != nil {
		return d, false, err
	}
	var qo int
	var rw ParsedReward
	if _, err := pgx.ForEachRow(rows, []any{&qo, &rw.Order, &rw.ItemID, &rw.ItemName, &rw.Quality}, func() error {
		qRewards[qo] = append(qRewards[qo], rw)
		return nil
	}); err != nil {
		return d, false, err
	}

	qBosses := map[int][]string{}
	rows, err = tx.Query(ctx, `
		SELECT quest_order, boss_name
		  FROM marketlens_import.forever_dungeon_quest_bosses WHERE dungeon_slug = $1 ORDER BY quest_order, boss_order`, slug)
	if err != nil {
		return d, false, err
	}
	var bn string
	if _, err := pgx.ForEachRow(rows, []any{&qo, &bn}, func() error {
		qBosses[qo] = append(qBosses[qo], bn)
		return nil
	}); err != nil {
		return d, false, err
	}

	rows, err = tx.Query(ctx, `
		SELECT quest_order, quest_id, name, coalesce(objective, ''), pickup, turnin, faction, requires_level, reward_choice
		  FROM marketlens_import.forever_dungeon_quests WHERE dungeon_slug = $1 ORDER BY quest_order`, slug)
	if err != nil {
		return d, false, err
	}
	var q ParsedQuest
	if _, err := pgx.ForEachRow(rows, []any{&q.Order, &q.QuestID, &q.Name, &q.Objective, &q.Pickup, &q.Turnin, &q.Faction, &q.Requires, &q.RewardChoice}, func() error {
		x := q
		x.Rewards = qRewards[x.Order]
		x.Bosses = qBosses[x.Order]
		d.Quests = append(d.Quests, x)
		return nil
	}); err != nil {
		return d, false, err
	}
	return d, true, nil
}

func dungeonEqual(a, b ParsedDungeon) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return string(aj) == string(bj)
}

func journalDigest(version *string, uploaders int, dungeons []ParsedDungeon) string {
	b, _ := json.Marshal(struct {
		Version   *string         `json:"v"`
		Uploaders int             `json:"u"`
		Dungeons  []ParsedDungeon `json:"d"`
	}{version, uploaders, dungeons})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// recomputeBossNPCInstances updates boss instance contributions ONLY for the
// Forever combat log files that observed one of the changed boss npc_ids.
func recomputeBossNPCInstances(ctx context.Context, tx pgx.Tx, npcIDs []int) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT file_key
		  FROM marketlens_import.combatlog_npc_instances
		 WHERE source_game = $1 AND npc_id = ANY($2) AND instance_id > 1
		 ORDER BY file_key`, ForeverEdition, npcIDs)
	if err != nil {
		return nil, err
	}
	files, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(files) == 0 {
		return nil, err
	}
	var touchedInst []int
	for _, fk := range files {
		if err := lockCombatLogFile(ctx, tx, fk); err != nil {
			return nil, err
		}
		oldInst, err := subtractFileBossContrib(ctx, tx, fk)
		if err != nil {
			return nil, err
		}
		newInst, err := addFileBossContrib(ctx, tx, fk)
		if err != nil {
			return nil, err
		}
		touchedInst = append(touchedInst, oldInst...)
		touchedInst = append(touchedInst, newInst...)
	}
	return refreshInstances(ctx, tx, touchedInst)
}

// ---------------------------------------------------------------------------
// Guides and boss portraits (scope = "guide:...")
// ---------------------------------------------------------------------------

type guideEntry struct {
	Name      string   `json:"name"`
	SourceURL string   `json:"source_url"`
	CardArt   *string  `json:"card_art"`
	DetailArt *string  `json:"detail_art"`
	Overview  []string `json:"overview"`
}

type portraitEntry struct {
	Dungeon string `json:"dungeon"`
	Bosses  []struct {
		Name     string `json:"name"`
		Portrait string `json:"portrait"`
		ImageURL string `json:"image_url"`
		File     string `json:"file"`
	} `json:"bosses"`
}

func applyGuideScope(ctx context.Context, tx pgx.Tx, scope, format, sha string, raw []byte) ([]string, error) {
	var prevSHA string
	err := tx.QueryRow(ctx, `SELECT content_sha256 FROM wc.dungeon_catalog_applied WHERE scope = $1 FOR UPDATE`, scope).Scan(&prevSHA)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil && prevSHA == sha {
		return nil, nil
	}

	var invalid []string
	switch {
	case strings.Contains(scope, "portrait"):
		var entries []portraitEntry
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("guide portraits %s: %w", scope, err)
		}
		// Load known (dungeon name, boss name) -> slug.
		rows, err := tx.Query(ctx, `
			SELECT d.name, b.name, d.slug
			  FROM marketlens_import.forever_dungeon_bosses b
			  JOIN marketlens_import.forever_dungeons d ON d.slug = b.dungeon_slug`)
		if err != nil {
			return nil, err
		}
		bossSlug := map[[2]string]string{}
		var dn, bn, sl string
		if _, err := pgx.ForEachRow(rows, []any{&dn, &bn, &sl}, func() error {
			bossSlug[[2]string{dn, bn}] = sl
			return nil
		}); err != nil {
			return nil, err
		}
		for _, d := range entries {
			for _, b := range d.Bosses {
				slug, ok := bossSlug[[2]string{d.Dungeon, b.Name}]
				if !ok {
					continue
				}
				portrait := b.Portrait
				if portrait == "" && b.ImageURL != "" {
					stem := b.ImageURL
					stem = strings.TrimRight(stem, "/")
					if i := strings.LastIndexByte(stem, '/'); i >= 0 {
						stem = stem[i+1:]
					}
					if i := strings.LastIndexByte(stem, '.'); i >= 0 {
						stem = stem[:i]
					}
					if stem != "" {
						portrait = "portraits/" + stem + ".webp"
					}
				}
				if portrait == "" {
					continue
				}
				tag, err := tx.Exec(ctx, `
					INSERT INTO marketlens_import.forever_dungeon_boss_portraits (dungeon_slug, boss_name, portrait)
					VALUES ($1, $2, $3)
					ON CONFLICT (dungeon_slug, boss_name) DO UPDATE
					   SET portrait = EXCLUDED.portrait
					 WHERE forever_dungeon_boss_portraits.portrait IS DISTINCT FROM EXCLUDED.portrait`,
					slug, b.Name, portrait)
				if err != nil {
					return nil, err
				}
				if tag.RowsAffected() > 0 {
					invalid = append(invalid, "skin:dungeon:"+slug, "skin:npc:"+slugify(b.Name))
				}
			}
		}
	default:
		var entries []guideEntry
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("guide dungeons %s: %w", scope, err)
		}
		rows, err := tx.Query(ctx, `SELECT slug FROM marketlens_import.forever_dungeons`)
		if err != nil {
			return nil, err
		}
		knownSlugs := map[string]bool{}
		var sl string
		if _, err := pgx.ForEachRow(rows, []any{&sl}, func() error {
			knownSlugs[sl] = true
			return nil
		}); err != nil {
			return nil, err
		}
		for _, g := range entries {
			slug := strings.TrimRight(g.SourceURL, "/")
			if i := strings.LastIndexByte(slug, '/'); i >= 0 {
				slug = slug[i+1:]
			}
			if !knownSlugs[slug] {
				continue
			}
			tag, err := tx.Exec(ctx, `
				INSERT INTO marketlens_import.forever_dungeon_guides (dungeon_slug, source_url, card_art, detail_art)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (dungeon_slug) DO UPDATE
				   SET source_url = EXCLUDED.source_url,
				       card_art = coalesce(EXCLUDED.card_art, forever_dungeon_guides.card_art),
				       detail_art = coalesce(EXCLUDED.detail_art, forever_dungeon_guides.detail_art)
				 WHERE (forever_dungeon_guides.source_url, forever_dungeon_guides.card_art, forever_dungeon_guides.detail_art)
				       IS DISTINCT FROM (EXCLUDED.source_url, coalesce(EXCLUDED.card_art, forever_dungeon_guides.card_art), coalesce(EXCLUDED.detail_art, forever_dungeon_guides.detail_art))`,
				slug, g.SourceURL, g.CardArt, g.DetailArt)
			if err != nil {
				return nil, err
			}
			changed := tag.RowsAffected() > 0

			// Diff overview paragraphs for this dungeon only.
			var want []string
			for _, p := range g.Overview {
				if s := strings.TrimSpace(p); s != "" {
					want = append(want, s)
				}
			}
			prows, err := tx.Query(ctx, `
				SELECT body FROM marketlens_import.forever_dungeon_guide_paragraphs
				 WHERE dungeon_slug = $1 ORDER BY para_order`, slug)
			if err != nil {
				return nil, err
			}
			have, err := pgx.CollectRows(prows, pgx.RowTo[string])
			if err != nil {
				return nil, err
			}
			samePara := len(have) == len(want)
			for i := 0; samePara && i < len(want); i++ {
				if have[i] != want[i] {
					samePara = false
				}
			}
			if !samePara {
				changed = true
				if _, err := tx.Exec(ctx, `DELETE FROM marketlens_import.forever_dungeon_guide_paragraphs WHERE dungeon_slug = $1`, slug); err != nil {
					return nil, err
				}
				for i, body := range want {
					if _, err := tx.Exec(ctx, `
						INSERT INTO marketlens_import.forever_dungeon_guide_paragraphs (dungeon_slug, para_order, body)
						VALUES ($1, $2, $3)`, slug, i, body); err != nil {
						return nil, err
					}
				}
			}
			if changed {
				invalid = append(invalid, "skin:dungeon:", "skin:dungeon:"+slug)
			}
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO wc.dungeon_catalog_applied (scope, format, content_sha256, applied_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (scope) DO UPDATE
		   SET format = EXCLUDED.format,
		       content_sha256 = EXCLUDED.content_sha256,
		       applied_at = now()`, scope, format, sha); err != nil {
		return nil, err
	}
	return invalid, nil
}
