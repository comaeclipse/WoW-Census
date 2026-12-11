package dungeon

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

// ClassSpellKey is the per-file primary key suffix of marketlens_import.combatlog_class_spells.
type ClassSpellKey struct {
	ClassFile string
	Level     int
	Mode      string
	SpellID   int
	Name      string
	Periodic  bool
}

// ClassSpellTotals holds the aggregate metrics for one ClassSpellKey inside a single combat log.
type ClassSpellTotals struct {
	Events   int
	Amount   int64
	Crits    int
	Low      int
	High     int
	Overheal int64
}

const (
	playerAdvLen  = 19
	controlPlayer = 0x100
	blankPlayer   = "Player-0-00000000"
)

type spellNameKey struct {
	spell int
	name  string
}

// Exact class-exclusive casts matching tools/combatlog-player-stats.py CLASS_CASTS.
var classCasts = map[spellNameKey]string{
	{78, "Heroic Strike"}: "WARRIOR", {100, "Charge"}: "WARRIOR", {284, "Heroic Strike"}: "WARRIOR",
	{20271, "Judgement"}: "PALADIN", {639, "Holy Light"}: "PALADIN",
	{1130, "Hunter's Mark"}: "HUNTER", {13549, "Serpent Sting"}: "HUNTER",
	{1752, "Sinister Strike"}: "ROGUE", {1757, "Sinister Strike"}: "ROGUE",
	{591, "Smite"}: "PRIEST", {8092, "Mind Blast"}: "PRIEST", {2052, "Lesser Heal"}: "PRIEST",
	{403, "Lightning Bolt"}: "SHAMAN", {529, "Lightning Bolt"}: "SHAMAN", {331, "Healing Wave"}: "SHAMAN",
	{332, "Healing Wave"}: "SHAMAN", {8050, "Flame Shock"}: "SHAMAN",
	{143, "Fireball"}: "MAGE", {2136, "Fire Blast"}: "MAGE",
	{172, "Corruption"}: "WARLOCK", {980, "Bane of Agony"}: "WARLOCK",
	{5176, "Wrath"}: "DRUID", {5178, "Wrath"}: "DRUID", {8924, "Moonfire"}: "DRUID",
}

// Class-exclusive ability names matching tools/combatlog-player-stats.py CLASS_NAMES.
var nameClass = func() map[string]string {
	byClass := map[string][]string{
		"WARRIOR": {
			"Heroic Strike", "Charge", "Rend", "Thunder Clap", "Hamstring", "Shield Bash", "Revenge",
			"Overpower", "Sunder Armor", "Battle Shout", "Demoralizing Shout", "Execute", "Cleave",
			"Mortal Strike", "Bloodthirst", "Shield Slam", "Whirlwind", "Slam", "Intercept", "Pummel",
			"Mocking Blow", "Bloodrage", "Shield Block", "Intimidating Shout", "Piercing Howl",
			"Battle Stance", "Defensive Stance", "Berserker Stance", "Charge Stun", "Taunt",
		},
		"PALADIN": {
			"Judgement", "Holy Light", "Flash of Light", "Seal of Righteousness", "Seal of the Crusader",
			"Seal of Command", "Hammer of Justice", "Holy Strike", "Crusader Strike", "Consecration",
			"Exorcism", "Holy Shock", "Hammer of Wrath", "Devotion Aura", "Retribution Aura",
			"Blessing of Might", "Divine Protection", "Lay on Hands", "Holy Shield", "Seal of Fury",
			"Judgement of Righteousness", "Judgement of Fury", "Judgement of the Crusader",
			"Blessing of Kings", "Blessing of Wisdom", "Righteous Fury", "Summon Warhorse", "Redoubt",
			"Sense Undead", "Forbearance", "Concentration Aura", "Shadow Resistance Aura",
		},
		"HUNTER": {
			"Auto Shot", "Arcane Shot", "Serpent Sting", "Hunter's Mark", "Raptor Strike", "Multi-Shot",
			"Aimed Shot", "Concussive Shot", "Mongoose Bite", "Wing Clip", "Steady Shot",
			"Immolation Trap", "Explosive Trap", "Freezing Trap", "Aspect of the Hawk",
			"Aspect of the Monkey", "Mend Pet", "Aspect of the Cheetah", "Track Beasts", "Track Humanoids",
			"Track Undead", "Track Hidden", "Trueshot Aura", "Quick Shots", "Feed Pet", "Feed Pet Effect",
			"Call Pet", "Tame Beast", "Revive Pet",
		},
		"ROGUE": {
			"Sinister Strike", "Eviscerate", "Backstab", "Gouge", "Kick", "Slice and Dice", "Ambush",
			"Garrote", "Rupture", "Hemorrhage", "Ghostly Strike", "Riposte", "Kidney Shot", "Cheap Shot",
			"Sap", "Stealth", "Evasion", "Sprint", "Expose Armor", "Deadly Poison", "Instant Poison",
		},
		"PRIEST": {
			"Smite", "Mind Blast", "Shadow Word: Pain", "Lesser Heal", "Power Word: Shield", "Renew",
			"Holy Fire", "Mind Flay", "Flash Heal", "Heal", "Greater Heal", "Psychic Scream",
			"Power Word: Fortitude", "Inner Fire", "Devouring Plague", "Vampiric Embrace", "Divine Spirit",
			"Weakened Soul", "Shadowform", "Shadow Protection", "Spirit Tap", "Prayer of Fortitude",
		},
		"SHAMAN": {
			"Lightning Bolt", "Earth Shock", "Flame Shock", "Frost Shock", "Healing Wave",
			"Lesser Healing Wave", "Chain Lightning", "Lightning Shield", "Rockbiter Weapon",
			"Flametongue Weapon", "Flametongue Attack", "Stormstrike", "Searing Totem", "Magma Totem",
			"Stoneskin Totem", "Strength of Earth Totem", "Chain Heal", "Fire Nova", "Ghost Wolf",
			"Water Shield",
		},
		"MAGE": {
			"Fireball", "Frostbolt", "Fire Blast", "Arcane Missiles", "Arcane Missile", "Arcane Explosion",
			"Frost Nova", "Flamestrike", "Blizzard", "Cone of Cold", "Scorch", "Pyroblast",
			"Arcane Intellect", "Frost Armor", "Ice Armor", "Polymorph", "Blink", "Conjure Water",
			"Conjure Food", "Ice Barrier", "Mana Shield", "Mage Armor", "Dampen Magic", "Missile Barrage",
			"Arcane Blast",
		},
		"WARLOCK": {
			"Shadow Bolt", "Corruption", "Immolate", "Bane of Agony", "Curse of Agony", "Drain Life",
			"Drain Soul", "Life Tap", "Searing Pain", "Shadowburn", "Hellfire", "Rain of Fire",
			"Death Coil", "Fear", "Howl of Terror", "Siphon Life", "Demon Skin", "Demon Armor",
			"Summon Imp", "Summon Voidwalker", "Health Funnel", "Soul Fire", "Curse of Weakness",
			"Unending Breath", "Summon Felsteed", "Soulstone Resurrection", "Sense Demons",
			"Create Healthstone",
		},
		"DRUID": {
			"Wrath", "Moonfire", "Starfire", "Healing Touch", "Rejuvenation", "Regrowth",
			"Entangling Roots", "Thorns", "Mark of the Wild", "Insect Swarm", "Hurricane", "Maul", "Swipe",
			"Claw", "Rake", "Shred", "Ferocious Bite", "Rip", "Bear Form", "Cat Form", "Demoralizing Roar",
			"Bash", "Faerie Fire", "Enrage", "Travel Form", "Leader of the Pack", "Furor",
		},
	}
	out := make(map[string]string, 256)
	for cls, names := range byClass {
		for _, n := range names {
			out[n] = cls
		}
	}
	return out
}()

var sharedPlayerAbilities = map[string]bool{
	"Shoot": true, "Throw": true, "Shoot Bow": true, "Shoot Gun": true, "Shoot Crossbow": true, "Attack": true,
}

var classTagGUIDs = map[string]string{
	"Player-0-00000001": "WARRIOR",
	"Player-0-00000002": "PALADIN",
	"Player-0-00000003": "HUNTER",
	"Player-0-00000004": "ROGUE",
	"Player-0-00000005": "PRIEST",
	"Player-0-00000006": "DEATHKNIGHT",
	"Player-0-00000007": "SHAMAN",
	"Player-0-00000008": "MAGE",
	"Player-0-00000009": "WARLOCK",
	"Player-0-0000000A": "MONK",
	"Player-0-0000000B": "DRUID",
	"Player-0-0000000C": "DEMONHUNTER",
	"Player-0-0000000D": "EVOKER",
}

func isPlayerDamage(ev string) bool {
	switch ev {
	case "SWING_DAMAGE", "RANGE_DAMAGE", "SPELL_DAMAGE", "SPELL_PERIODIC_DAMAGE":
		return true
	}
	return false
}

func isPlayerHealing(ev string) bool {
	return ev == "SPELL_HEAL" || ev == "SPELL_PERIODIC_HEAL"
}

func parseIntOpt(s string) (int, bool) {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return v, true
}

func isNPCUnit(guid, flags string) bool {
	if !strings.HasPrefix(guid, "Creature-") {
		return false
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(flags, "0x"), 16, 64); err == nil {
		if n&controlPlayer != 0 {
			return false
		}
	}
	parts := strings.Split(guid, "-")
	if len(parts) <= 6 {
		return false
	}
	if parts[5] == "" {
		return false
	}
	for i := 0; i < len(parts[5]); i++ {
		if parts[5][i] < '0' || parts[5][i] > '9' {
			return false
		}
	}
	return true
}

// pythonCSV matches Python's csv.reader([line]) behavior (strict=False).
func pythonCSV(line string) []string {
	out := make([]string, 0, 32)
	var field strings.Builder
	state := 0
	for _, c := range line {
		switch state {
		case 0:
			if c == '"' {
				state = 2
			} else if c == ',' {
				out = append(out, "")
			} else if c == '\r' || c == '\n' {
				out = append(out, field.String())
				return out
			} else {
				field.WriteRune(c)
				state = 1
			}
		case 1:
			if c == ',' {
				out = append(out, field.String())
				field.Reset()
				state = 0
			} else if c == '\r' || c == '\n' {
				out = append(out, field.String())
				return out
			} else {
				field.WriteRune(c)
			}
		case 2:
			if c == '"' {
				state = 3
			} else {
				field.WriteRune(c)
			}
		case 3:
			if c == '"' {
				field.WriteRune(c)
				state = 2
			} else if c == ',' {
				out = append(out, field.String())
				field.Reset()
				state = 0
			} else if c == '\r' || c == '\n' {
				out = append(out, field.String())
				return out
			} else {
				field.WriteRune(c)
				state = 1
			}
		}
	}
	out = append(out, field.String())
	return out
}

func playerActorKey(f []string, adv int) (string, bool) {
	if f[1] != blankPlayer {
		return "g:" + f[1], true
	}
	if len(f) < adv+playerAdvLen || f[adv] != f[1] || f[5] == blankPlayer {
		return "", false
	}
	fl, err := strconv.ParseUint(strings.TrimPrefix(f[3], "0x"), 16, 64)
	if err != nil {
		return "", false
	}
	aff := fl & 0xF
	return fmt.Sprintf("p:%d|%s|%s|%s", aff, f[adv+3], f[adv+10], f[adv+12]), true
}

func singleClass(set map[string]struct{}) string {
	if len(set) != 1 {
		return ""
	}
	for cls := range set {
		return cls
	}
	return ""
}

// AggregateClassSpells computes anonymous per-file class/spell totals from raw
// WoWCombatLog text, matching tools/combatlog-player-stats.py aggregate().
// known maps spell_id -> class_file from earlier logs (melee 0 excluded).
func AggregateClassSpells(raw []byte, known map[int]string) (map[ClassSpellKey]ClassSpellTotals, error) {
	type castRec struct {
		who     string
		spell   int
		hasSp   bool
		name    string
	}
	actorClasses := map[string]map[string]struct{}{}
	var casts []castRec

	// Pass 1: SPELL_CAST_SUCCESS anchor discovery.
	if err := scanPlayerEvents(raw, func(f []string) {
		if f[0] != "SPELL_CAST_SUCCESS" {
			return
		}
		who, ok := playerActorKey(f, 12)
		sp, hasSp := parseIntOpt(f[9])
		var match string
		if hasSp {
			match = classCasts[spellNameKey{sp, f[10]}]
		}
		if match == "" {
			match = nameClass[f[10]]
		}
		if ok {
			if match != "" {
				s := actorClasses[who]
				if s == nil {
					s = map[string]struct{}{}
					actorClasses[who] = s
				}
				s[match] = struct{}{}
			}
			casts = append(casts, castRec{who: who, spell: sp, hasSp: hasSp, name: f[10]})
		}
	}); err != nil {
		return nil, err
	}

	spellClasses := map[int]map[string]struct{}{}
	addSpellClass := func(sp int, cls string) {
		s := spellClasses[sp]
		if s == nil {
			s = map[string]struct{}{}
			spellClasses[sp] = s
		}
		s[cls] = struct{}{}
	}
	for k, cls := range classCasts {
		addSpellClass(k.spell, cls)
	}
	casters := map[int]map[string]map[string]struct{}{}
	for _, c := range casts {
		if !c.hasSp || sharedPlayerAbilities[c.name] {
			continue
		}
		cls := singleClass(actorClasses[c.who])
		if cls == "" {
			continue
		}
		byCls := casters[c.spell]
		if byCls == nil {
			byCls = map[string]map[string]struct{}{}
			casters[c.spell] = byCls
		}
		whoSet := byCls[cls]
		if whoSet == nil {
			whoSet = map[string]struct{}{}
			byCls[cls] = whoSet
		}
		whoSet[c.who] = struct{}{}
	}
	for sp, byCls := range casters {
		if len(byCls) > 1 {
			for cls := range byCls {
				addSpellClass(sp, cls)
			}
		} else {
			for cls, whoSet := range byCls {
				if len(whoSet) >= 2 {
					addSpellClass(sp, cls)
				}
			}
		}
	}
	for sp, cls := range known {
		if sp != 0 && cls != "" {
			addSpellClass(sp, cls)
		}
	}

	resolveSpellClass := func(sp int, hasSp bool, name string) string {
		if sharedPlayerAbilities[name] {
			return ""
		}
		cand := map[string]struct{}{}
		if hasSp {
			for cls := range spellClasses[sp] {
				cand[cls] = struct{}{}
			}
		}
		if cls, ok := nameClass[name]; ok {
			cand[cls] = struct{}{}
		}
		return singleClass(cand)
	}

	// Pass 2: damage and healing totals.
	totals := map[ClassSpellKey]ClassSpellTotals{}
	if err := scanPlayerEvents(raw, func(f []string) {
		ev, target := f[0], f[5]
		healing := isPlayerHealing(ev)
		if !healing && !isPlayerDamage(ev) {
			return
		}
		swing := ev == "SWING_DAMAGE"
		var cls string
		if tagCls, ok := classTagGUIDs[f[1]]; ok {
			cls = tagCls
		} else if swing {
			if who, ok := playerActorKey(f, 9); ok {
				cls = singleClass(actorClasses[who])
			}
		} else {
			sp, hasSp := parseIntOpt(f[9])
			cls = resolveSpellClass(sp, hasSp, f[10])
			if f[1] != blankPlayer {
				own := singleClass(actorClasses["g:"+f[1]])
				if own != "" && (cls == "" || cls == own) {
					cls = own
				} else {
					cls = ""
				}
			}
		}
		if cls == "" {
			return
		}
		adv := 12
		if swing {
			adv = 9
		}
		offset := adv + playerAdvLen
		if healing && !strings.HasPrefix(target, "Player-") {
			return
		}
		mode := "PvE"
		if healing {
			mode = "Healing"
		} else if strings.HasPrefix(target, "Player-") {
			mode = "PvP"
		}
		if mode == "PvE" && !isNPCUnit(target, f[7]) {
			return
		}
		extra := 7
		if healing {
			extra = 4
		}
		if len(f) <= offset+extra {
			return
		}
		var spell int
		var name string
		if swing {
			spell = 0
			name = "Melee"
		} else {
			sp, ok := parseIntOpt(f[9])
			if !ok {
				return
			}
			spell = sp
			name = f[10]
		}
		amt, ok := parseIntOpt(f[offset])
		if !ok || amt < 0 {
			return
		}
		periodic := ev == "SPELL_PERIODIC_DAMAGE" || ev == "SPELL_PERIODIC_HEAL"
		k := ClassSpellKey{ClassFile: cls, Level: 0, Mode: mode, SpellID: spell, Name: name, Periodic: periodic}
		t, exists := totals[k]
		t.Events++
		t.Amount += int64(amt)
		if f[offset+extra] == "1" {
			t.Crits++
		}
		if !exists || amt < t.Low {
			t.Low = amt
		}
		if !exists || amt > t.High {
			t.High = amt
		}
		if healing {
			if oh, ok := parseIntOpt(f[offset+2]); ok && oh > 0 {
				t.Overheal += int64(oh)
			}
		}
		totals[k] = t
	}); err != nil {
		return nil, err
	}
	return totals, nil
}

func scanPlayerEvents(raw []byte, fn func([]string)) error {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	for sc.Scan() {
		line := sc.Text()
		idx := strings.Index(line, "  ")
		if idx < 0 {
			continue
		}
		f := pythonCSV(line[idx+2:])
		if len(f) >= 12 && strings.HasPrefix(f[1], "Player-") {
			fn(f)
		}
	}
	return sc.Err()
}

// ApplyClassSpellsFromRaw computes class/spell totals from raw combat log bytes
// using wc.combatlog_known_spell, updates marketlens_import.combatlog_class_spells
// for fileKey only, updates wc.combatlog_known_spell by delta, and emits page
// invalidations for affected classes/modes/spells.
func ApplyClassSpellsFromRaw(ctx context.Context, tx pgx.Tx, fileKey, sourceGame string, raw []byte) error {
	if err := lockCombatLogFile(ctx, tx, fileKey); err != nil {
		return err
	}
	oldKeys, err := collectCombatLogInvalidations(ctx, tx, fileKey, sourceGame)
	if err != nil {
		return err
	}
	known, err := allKnownSpells(ctx, tx, sourceGame)
	if err != nil {
		return err
	}
	totals, err := AggregateClassSpells(raw, known)
	if err != nil {
		return err
	}
	if err := storeFileClassSpells(ctx, tx, fileKey, sourceGame, totals); err != nil {
		return err
	}
	newKeys, err := collectCombatLogInvalidations(ctx, tx, fileKey, sourceGame)
	if err != nil {
		return err
	}
	return feed.Invalidate(ctx, tx, "page", dedupStrings(append(oldKeys, newKeys...)))
}

func allKnownSpells(ctx context.Context, tx pgx.Tx, sourceGame string) (map[int]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT spell_id, min(class_file)
		  FROM wc.combatlog_known_spell
		 WHERE source_game = $1 AND spell_id <> 0 AND file_count > 0
		 GROUP BY spell_id
		HAVING count(*) = 1`, sourceGame)
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	var sp int
	var cls string
	_, err = pgx.ForEachRow(rows, []any{&sp, &cls}, func() error {
		out[sp] = cls
		return nil
	})
	return out, err
}

func lookupKnownSpells(ctx context.Context, tx pgx.Tx, sourceGame string, spellIDs []int) (map[int]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT spell_id, min(class_file)
		  FROM wc.combatlog_known_spell
		 WHERE source_game = $1 AND spell_id = ANY($2) AND spell_id <> 0 AND file_count > 0
		 GROUP BY spell_id
		HAVING count(*) = 1`, sourceGame, spellIDs)
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	var sp int
	var cls string
	_, err = pgx.ForEachRow(rows, []any{&sp, &cls}, func() error {
		out[sp] = cls
		return nil
	})
	return out, err
}

func storeFileClassSpells(ctx context.Context, tx pgx.Tx, fileKey, sourceGame string, totals map[ClassSpellKey]ClassSpellTotals) error {
	if _, err := tx.Exec(ctx, `DELETE FROM marketlens_import.combatlog_class_spells WHERE file_key = $1 AND source_game = $2`,
		fileKey, sourceGame); err != nil {
		return err
	}

	keys := make([]ClassSpellKey, 0, len(totals))
	spellClasses := map[[2]string]struct{}{}
	for k := range totals {
		keys = append(keys, k)
		if k.SpellID != 0 {
			spellClasses[[2]string{strconv.Itoa(k.SpellID), k.ClassFile}] = struct{}{}
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.ClassFile != b.ClassFile {
			return a.ClassFile < b.ClassFile
		}
		if a.Level != b.Level {
			return a.Level < b.Level
		}
		if a.Mode != b.Mode {
			return a.Mode < b.Mode
		}
		if a.SpellID != b.SpellID {
			return a.SpellID < b.SpellID
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return !a.Periodic && b.Periodic
	})

	for _, k := range keys {
		v := totals[k]
		if _, err := tx.Exec(ctx, `
			INSERT INTO marketlens_import.combatlog_class_spells
				(file_key, source_game, class_file, level, mode, spell_id, name, periodic, events, amount, crits, low, high, overheal)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			fileKey, sourceGame, k.ClassFile, k.Level, k.Mode, k.SpellID, k.Name, k.Periodic,
			v.Events, v.Amount, v.Crits, v.Low, v.High, v.Overheal); err != nil {
			return err
		}
	}

	type sc struct {
		spellID   int
		classFile string
	}
	pairs := make([]sc, 0, len(spellClasses))
	for p := range spellClasses {
		sp, _ := strconv.Atoi(p[0])
		pairs = append(pairs, sc{spellID: sp, classFile: p[1]})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].spellID != pairs[j].spellID {
			return pairs[i].spellID < pairs[j].spellID
		}
		return pairs[i].classFile < pairs[j].classFile
	})

	newMap := make(map[int][]string)
	for _, p := range pairs {
		newMap[p.spellID] = append(newMap[p.spellID], p.classFile)
	}
	return updateFileSpellClasses(ctx, tx, fileKey, sourceGame, newMap)
}

func updateFileSpellClasses(ctx context.Context, tx pgx.Tx, fileKey, sourceGame string, newClasses map[int][]string) error {
	rows, err := tx.Query(ctx, `
		DELETE FROM wc.combatlog_file_spell_classes
		 WHERE file_key = $1 AND source_game = $2
		RETURNING spell_id, class_file`, fileKey, sourceGame)
	if err != nil {
		return err
	}
	type pair struct {
		sp  int
		cls string
	}
	oldPairs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		return p, r.Scan(&p.sp, &p.cls)
	})
	if err != nil {
		return err
	}
	deltas := map[pair]int{}
	for _, p := range oldPairs {
		deltas[p]--
	}
	var newPairs []pair
	for sp, classes := range newClasses {
		for _, cls := range classes {
			p := pair{sp: sp, cls: cls}
			deltas[p]++
			newPairs = append(newPairs, p)
		}
	}
	sort.Slice(newPairs, func(i, j int) bool {
		if newPairs[i].sp != newPairs[j].sp {
			return newPairs[i].sp < newPairs[j].sp
		}
		return newPairs[i].cls < newPairs[j].cls
	})
	for _, p := range newPairs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO wc.combatlog_file_spell_classes (file_key, source_game, spell_id, class_file)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, fileKey, sourceGame, p.sp, p.cls); err != nil {
			return err
		}
	}

	changed := make([]pair, 0, len(deltas))
	for p, d := range deltas {
		if d != 0 {
			changed = append(changed, p)
		}
	}
	sort.Slice(changed, func(i, j int) bool {
		if changed[i].sp != changed[j].sp {
			return changed[i].sp < changed[j].sp
		}
		return changed[i].cls < changed[j].cls
	})
	for _, p := range changed {
		d := deltas[p]
		if d > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO wc.combatlog_known_spell (source_game, spell_id, class_file, file_count)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (source_game, spell_id, class_file) DO UPDATE
				   SET file_count = wc.combatlog_known_spell.file_count + EXCLUDED.file_count`,
				sourceGame, p.sp, p.cls, d); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `
				UPDATE wc.combatlog_known_spell
				   SET file_count = file_count + $4
				 WHERE source_game = $1 AND spell_id = $2 AND class_file = $3`,
				sourceGame, p.sp, p.cls, d); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM wc.combatlog_known_spell
				 WHERE source_game = $1 AND spell_id = $2 AND class_file = $3 AND file_count <= 0`,
				sourceGame, p.sp, p.cls); err != nil {
				return err
			}
		}
	}
	return nil
}
