package combatlog

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// ClassSpellKey is the per-generation key of marketlens_import.ingest_combatlog_class_spells.
// ClassFile == "" marks an unattributed non-swing spell from a blanked player GUID
// (Player-0-00000000) that did not conflict inside this file; dungeon_combatlog resolves
// it against wc.combatlog_known_spell.
type ClassSpellKey struct {
	ClassFile string
	Level     int64
	Mode      string
	SpellID   int64
	Name      string
	Periodic  bool
}

// ClassSpellTotals holds per-file damage/healing totals for one ClassSpellKey.
type ClassSpellTotals struct {
	Events   int64
	Amount   int64
	Crits    int64
	Low      int64
	High     int64
	Overheal int64
}

const (
	playerAdvLen = 19
	blankPlayer  = "Player-0-00000000"
)

type spellNameKey struct {
	spell int64
	name  string
}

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
	return ev == "SWING_DAMAGE" || ev == "RANGE_DAMAGE" || ev == "SPELL_DAMAGE" || ev == "SPELL_PERIODIC_DAMAGE"
}

func isPlayerHealing(ev string) bool {
	return ev == "SPELL_HEAL" || ev == "SPELL_PERIODIC_HEAL"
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
	return fmt.Sprintf("p:%d|%s|%s|%s", fl&0xF, f[adv+3], f[adv+10], f[adv+12]), true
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

func isNPCUnit(guid, flags string) bool {
	if !strings.HasPrefix(guid, "Creature-") {
		return false
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(flags, "0x"), 16, 64); err == nil && n&0x100 != 0 {
		return false
	}
	parts := strings.Split(guid, "-")
	if len(parts) <= 6 || parts[5] == "" {
		return false
	}
	for i := 0; i < len(parts[5]); i++ {
		if parts[5][i] < '0' || parts[5][i] > '9' {
			return false
		}
	}
	return true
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

// parseClassSpells extracts per-file anonymous player class/spell totals matching
// tools/combatlog-player-stats.py. Unattributed non-swing spells from blanked
// player GUIDs (Player-0-00000000) with zero per-file class conflicts are emitted
// with ClassFile = "" so dungeon_combatlog can resolve them against wc.combatlog_known_spell.
func parseClassSpells(raw []byte) (map[ClassSpellKey]ClassSpellTotals, error) {
	type castRec struct {
		who   string
		spell int64
		hasSp bool
		name  string
	}
	actorClasses := map[string]map[string]struct{}{}
	var casts []castRec

	if err := scanPlayerEvents(raw, func(f []string) {
		if f[0] != "SPELL_CAST_SUCCESS" {
			return
		}
		who, ok := playerActorKey(f, 12)
		spPtr := integer(f[9])
		var sp int64
		hasSp := spPtr != nil
		if hasSp {
			sp = *spPtr
		}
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

	spellClasses := map[int64]map[string]struct{}{}
	addSpellClass := func(sp int64, cls string) {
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
	casters := map[int64]map[string]map[string]struct{}{}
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

	// Returns (classFile, unattributedCandidate).
	resolveSpellClass := func(sp int64, hasSp bool, name string) (string, bool) {
		if sharedPlayerAbilities[name] {
			return "", false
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
		if len(cand) == 1 {
			return singleClass(cand), false
		}
		if len(cand) == 0 && hasSp && sp != 0 {
			return "", true
		}
		return "", false
	}

	totals := map[ClassSpellKey]ClassSpellTotals{}
	if err := scanPlayerEvents(raw, func(f []string) {
		ev, target := f[0], f[5]
		healing := isPlayerHealing(ev)
		if !healing && !isPlayerDamage(ev) {
			return
		}
		swing := ev == "SWING_DAMAGE"
		var cls string
		unattributed := false
		if tagCls, ok := classTagGUIDs[f[1]]; ok {
			cls = tagCls
		} else if swing {
			if who, ok := playerActorKey(f, 9); ok {
				cls = singleClass(actorClasses[who])
			}
		} else {
			spPtr := integer(f[9])
			var sp int64
			hasSp := spPtr != nil
			if hasSp {
				sp = *spPtr
			}
			sc, cand := resolveSpellClass(sp, hasSp, f[10])
			if f[1] != blankPlayer {
				own := singleClass(actorClasses["g:"+f[1]])
				if own != "" && (sc == "" || sc == own) {
					cls = own
				}
			} else {
				cls = sc
				unattributed = cand
			}
		}
		if cls == "" && !unattributed {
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
		var spell int64
		var name string
		if swing {
			spell = 0
			name = "Melee"
		} else {
			spPtr := integer(f[9])
			if spPtr == nil {
				return
			}
			spell = *spPtr
			name = f[10]
		}
		amtPtr := integer(f[offset])
		if amtPtr == nil || *amtPtr < 0 {
			return
		}
		amt := *amtPtr
		periodic := ev == "SPELL_PERIODIC_DAMAGE" || ev == "SPELL_PERIODIC_HEAL"
		k := ClassSpellKey{ClassFile: cls, Level: 0, Mode: mode, SpellID: spell, Name: name, Periodic: periodic}
		t, exists := totals[k]
		t.Events++
		t.Amount += amt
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
			if oh := integer(f[offset+2]); oh != nil && *oh > 0 {
				t.Overheal += *oh
			}
		}
		totals[k] = t
	}); err != nil {
		return nil, err
	}
	return totals, nil
}
