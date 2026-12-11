// Package combatlog decodes per-file NPC evidence. Cross-file summaries belong to serving.
package combatlog

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type name struct {
	Name        string
	Deaths      int64
	First, Last time.Time
}
type level struct {
	N, Min, Max int64
	Armor       *int64
}
type ability struct {
	Name                       string
	School                     *int64
	Casts, Hits, Crits, Misses int64
	Min, Max                   *int64
	Total                      int64
}
type mechanic struct {
	Name                                                                                string
	Starts, Interrupted, Summons                                                        int64
	Summon                                                                              *string
	GapSum, GapN, Debuffs, MaxStack, DebuffSum, DebuffN, DebuffMax, Volleys, VolleyHits int64
}
type pair struct{ NPC, Value int64 }
type unitSpell struct {
	GUID  string
	Spell int64
}
type decoded struct {
	Names             map[int64]*name
	Levels            map[pair]*level
	Abilities         map[pair]*ability
	Places, Instances map[pair]int64
	Mechanics         map[pair]*mechanic
	MapNames          map[int64]string
	First, Last       *time.Time
	Events            int64
	Advanced          bool
}

func integer(s string) *int64 {
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil {
		return nil
	}
	return &n
}
func value(s string) int64 {
	v := integer(s)
	if v == nil {
		return 0
	}
	return *v
}
func npc(guid, flags string) int64 {
	if !strings.HasPrefix(guid, "Creature-") {
		return 0
	}
	n, _ := strconv.ParseUint(strings.TrimPrefix(flags, "0x"), 16, 64)
	if n&0x100 != 0 {
		return 0
	}
	parts := strings.Split(guid, "-")
	if len(parts) <= 6 {
		return 0
	}
	return value(parts[5])
}
func instance(guid string) int64 {
	parts := strings.Split(guid, "-")
	if len(parts) <= 6 {
		return -1
	}
	v := integer(parts[3])
	if v == nil {
		return -1
	}
	return *v
}
func timestamp(s string) (time.Time, error) {
	split := strings.IndexByte(s, ' ')
	if split < 0 {
		return time.Time{}, fmt.Errorf("invalid combat timestamp")
	}
	clock := s[split+1:]
	cut := strings.LastIndexAny(clock, "+-")
	offset := 0.
	if cut > 0 {
		f, e := strconv.ParseFloat(clock[cut:], 64)
		if e != nil || f < -24 || f > 24 {
			return time.Time{}, fmt.Errorf("invalid combat timezone")
		}
		offset = f
		clock = clock[:cut]
	}
	return time.ParseInLocation("1/2/2006 15:04:05.999999999", s[:split]+" "+clock, time.FixedZone("log", int(offset*3600)))
}
func parse(payload []byte) (decoded, error) {
	d := decoded{Names: map[int64]*name{}, Levels: map[pair]*level{}, Abilities: map[pair]*ability{}, Places: map[pair]int64{}, Instances: map[pair]int64{}, Mechanics: map[pair]*mechanic{}, MapNames: map[int64]string{}}
	lastCast, debuffOn, volleyAt := map[unitSpell]float64{}, map[unitSpell]float64{}, map[unitSpell]float64{}
	mech := func(k pair) *mechanic {
		m := d.Mechanics[k]
		if m == nil {
			m = &mechanic{}
			d.Mechanics[k] = m
		}
		return m
	}
	ab := func(k pair) *ability {
		a := d.Abilities[k]
		if a == nil {
			a = &ability{}
			d.Abilities[k] = a
		}
		return a
	}
	scan := bufio.NewScanner(bytes.NewReader(payload))
	scan.Buffer(make([]byte, 64<<10), 1<<20)
	for scan.Scan() {
		parts := strings.SplitN(scan.Text(), "  ", 2)
		if len(parts) != 2 {
			continue
		}
		f := pythonCSV(parts[1])
		if len(f) == 0 {
			continue
		}
		ev := f[0]
		if ev == "COMBAT_LOG_VERSION" {
			d.Advanced = d.Advanced || len(f) > 3 && f[2] == "ADVANCED_LOG_ENABLED" && f[3] == "1"
			continue
		}
		if ev == "MAP_CHANGE" && len(f) > 2 && value(f[1]) != 0 {
			d.MapNames[value(f[1])] = f[2]
			continue
		}
		if len(f) < 9 {
			continue
		}
		t, e := timestamp(parts[0])
		if e != nil {
			continue
		}
		t = t.UTC()
		d.Events++
		if d.First == nil {
			x := t
			d.First = &x
		}
		x := t
		d.Last = &x
		src, dst := npc(f[1], f[3]), npc(f[5], f[7])
		for _, v := range []struct {
			n          int64
			name, guid string
		}{{src, f[2], f[1]}, {dst, f[6], f[5]}} {
			if v.n != 0 && v.name != "" && v.name != "nil" {
				rec := d.Names[v.n]
				if rec == nil {
					rec = &name{Name: v.name, First: t}
					d.Names[v.n] = rec
				}
				rec.Name = v.name
				rec.Last = t
				if i := instance(v.guid); i >= 0 {
					d.Instances[pair{v.n, i}]++
				}
			}
		}
		if ev == "UNIT_DIED" && dst != 0 {
			if n := d.Names[dst]; n != nil {
				n.Deaths++
			}
			continue
		}
		if ev == "SPELL_INTERRUPT" && dst != 0 && len(f) > 13 && value(f[12]) != 0 {
			m := mech(pair{dst, value(f[12])})
			if m.Name == "" {
				m.Name = f[13]
			}
			m.Interrupted++
			continue
		}
		if src != 0 && !strings.HasPrefix(ev, "SWING_") && len(f) > 11 && value(f[9]) != 0 {
			k := unitSpell{f[1], value(f[9])}
			now := float64(t.Unix()) + float64(t.Nanosecond())/1e9
			m := mech(pair{src, k.Spell})
			switch {
			case ev == "SPELL_CAST_START":
				m.Name = f[10]
				m.Starts++
			case ev == "SPELL_CAST_SUCCESS":
				m.Name = f[10]
				if prev, ok := lastCast[k]; ok && now-prev > 0 && now-prev <= 60 {
					m.GapSum += int64((now - prev) * 1000)
					m.GapN++
				}
				lastCast[k] = now
			case ev == "SPELL_SUMMON":
				m.Name = f[10]
				m.Summons++
				if f[6] != "" && f[6] != "nil" {
					s := f[6]
					m.Summon = &s
				}
			case strings.HasPrefix(ev, "SPELL_AURA_") && strings.HasPrefix(f[5], "Player-") && len(f) > 12 && f[12] == "DEBUFF":
				m.Name = f[10]
				switch ev {
				case "SPELL_AURA_APPLIED":
					m.Debuffs++
					if m.MaxStack < 1 {
						m.MaxStack = 1
					}
					if _, ok := debuffOn[k]; !ok {
						debuffOn[k] = now
					}
				case "SPELL_AURA_APPLIED_DOSE":
					if len(f) > 13 && value(f[13]) > m.MaxStack {
						m.MaxStack = value(f[13])
					}
					if _, ok := debuffOn[k]; !ok {
						debuffOn[k] = now
					}
				case "SPELL_AURA_REMOVED":
					if prev, ok := debuffOn[k]; ok {
						ms := int64((now - prev) * 1000)
						delete(debuffOn, k)
						m.DebuffSum += ms
						m.DebuffN++
						if ms > m.DebuffMax {
							m.DebuffMax = ms
						}
					}
				}
			case (ev == "SPELL_DAMAGE" || ev == "RANGE_DAMAGE") && strings.HasPrefix(f[5], "Player-"):
				m.Name = f[10]
				if prev, ok := volleyAt[k]; !ok || now-prev > 0.05 {
					volleyAt[k] = now
					m.Volleys++
				}
				m.VolleyHits++
			}
		}
		swing := strings.HasPrefix(ev, "SWING_")
		adv := 12
		if swing {
			adv = 9
		}
		if len(f) >= adv+19 && strings.HasPrefix(f[adv], "Creature-") && (f[adv] == f[1] || f[adv] == f[5]) && f[adv+1] == "0000000000000000" {
			who := npc(f[adv], "0x0")
			lv, curHP, maxHP, armor, uiMap := value(f[adv+18]), integer(f[adv+2]), value(f[adv+3]), integer(f[adv+6]), value(f[adv+16])
			if d.Names[who] != nil && lv > 0 && lv <= 100 && maxHP > 0 && curHP != nil {
				k := pair{who, lv}
				row := d.Levels[k]
				if row == nil {
					row = &level{Min: maxHP, Max: maxHP}
					d.Levels[k] = row
				}
				row.N++
				if maxHP < row.Min {
					row.Min = maxHP
				}
				if maxHP > row.Max {
					row.Max = maxHP
				}
				if armor != nil && *armor >= 0 && (row.Armor == nil || *armor > *row.Armor) {
					row.Armor = armor
				}
				if uiMap != 0 {
					d.Places[pair{who, uiMap}]++
				}
			}
		}
		if src == 0 {
			continue
		}
		spell := int64(0)
		ability := "Melee"
		school := int64(1)
		if !swing {
			if len(f) <= 11 || integer(f[9]) == nil {
				continue
			}
			spell = value(f[9])
			ability = f[10]
			if strings.HasPrefix(f[11], "0x") {
				n, _ := strconv.ParseInt(f[11][2:], 16, 64)
				school = n
			} else {
				school = value(f[11])
			}
		}
		k := pair{src, spell}
		isPlayer := strings.HasPrefix(f[5], "Player-")
		switch {
		case ev == "SPELL_CAST_SUCCESS":
			a := ab(k)
			a.Name = ability
			a.School = &school
			a.Casts++
		case isPlayer && contains(ev, "SPELL_DAMAGE SPELL_PERIODIC_DAMAGE RANGE_DAMAGE SWING_DAMAGE DAMAGE_SHIELD SPELL_BUILDING_DAMAGE"):
			at := adv + 19
			if len(f) <= at || integer(f[at]) == nil {
				continue
			}
			hit := value(f[at])
			if len(f) > at+6 {
				hit += value(f[at+6])
			}
			a := ab(k)
			a.Name = ability
			a.School = &school
			a.Hits++
			if len(f) > at+7 && f[at+7] == "1" {
				a.Crits++
			}
			if a.Min == nil || hit < *a.Min {
				x := hit
				a.Min = &x
			}
			if a.Max == nil || hit > *a.Max {
				x := hit
				a.Max = &x
			}
			a.Total += hit
		case isPlayer && contains(ev, "SPELL_MISSED SPELL_PERIODIC_MISSED RANGE_MISSED SWING_MISSED DAMAGE_SHIELD_MISSED"):
			a := ab(k)
			a.Name = ability
			a.School = &school
			a.Misses++
		}
	}
	if e := scan.Err(); e != nil {
		return d, e
	}
	if d.Events == 0 {
		return d, fmt.Errorf("combat log has no parseable events")
	}
	if !d.Advanced {
		return d, fmt.Errorf("advanced combat-log header required")
	}
	if len(d.Names) > 100000 || len(d.Abilities) > 500000 || len(d.Mechanics) > 500000 {
		return d, fmt.Errorf("combat evidence budget exceeded")
	}
	return d, nil
}
func contains(v, set string) bool { return strings.Contains(" "+set+" ", " "+v+" ") }

// Match csv.reader(strict=False): after a closing quote followed by ordinary
// text, Python drops the quote and resumes an unquoted field. Go LazyQuotes
// preserves it, which changes names in real logs containing backslash quotes.
func pythonCSV(line string) []string {
	out := []string{}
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
