package web

import (
	"context"
	"sort"

	"wowcensus.io/go-site/internal/store"
)

// storedProfiles reads the serve_class_race rows. Talent icons are the ones
// the consumer stored from the inspect and Armory catalogs.
func (s *Server) storedProfiles(ctx context.Context, source string) (map[string]classProfile, map[string]raceProfile, error) {
	ag, err := s.store.ProfileAggregates(ctx, source)
	if err != nil {
		return nil, nil, err
	}
	return classProfilesFrom(source, ag), raceProfilesFrom(ag), nil
}

func classProfilesFrom(source string, ag store.ProfileAggregates) map[string]classProfile {
	type bk struct{ class, tree, prov string }
	builds := map[bk]int{}
	classes := map[string]bool{}
	for _, b := range ag.Builds {
		builds[bk{b.ClassFile, b.Tree, b.Provenance}] += b.N
		classes[b.ClassFile] = true
	}
	out := map[string]classProfile{}
	for cf := range classes {
		var p classProfile
		trees := map[string]int{}
		for k, n := range builds {
			if k.class != cf {
				continue
			}
			p.N += n
			if k.prov == "armory" {
				p.Armory += n
			} else {
				p.Inspect += n
			}
			switch k.tree {
			case "hybrid":
				p.Hybrid += n
			case "unknown":
				p.Unknow += n
			default:
				trees[k.tree] += n
			}
		}
		known := knownProfileTrees(source, cf)
		seen := map[string]bool{}
		for _, tree := range known {
			seen[tree] = true
		}
		for tree := range trees {
			if !seen[tree] {
				known = append(known, tree)
			}
		}
		for _, tree := range known {
			type ts struct {
				name, icon  string
				max, n, sum int
			}
			byNode := map[string]*ts{}
			for _, t := range ag.Talents {
				if !t.SpecOnly || t.ClassFile != cf || t.Tree != tree || t.N <= 0 {
					continue
				}
				x := byNode[t.Node]
				if x == nil {
					x = &ts{name: t.Name, icon: t.Icon, max: t.Max}
					byNode[t.Node] = x
				}
				x.n += t.N
				x.sum += t.RankSum
				if t.Icon != "" {
					x.icon = t.Icon
				}
			}
			var tal []cpTalentStat
			for _, t := range byNode {
				icon := t.icon
				if icon == "" {
					icon = "inv_misc_questionmark"
				}
				tal = append(tal, cpTalentStat{Name: t.name, Icon: icon, Max: t.max, N: t.n, Pct: pctRound(t.n, trees[tree]), AvgRank: fixed1(float64(t.sum) / float64(t.n))})
			}
			sort.SliceStable(tal, func(i, j int) bool {
				if tal[i].N != tal[j].N {
					return tal[i].N > tal[j].N
				}
				return jsLess(tal[i].Name, tal[j].Name)
			})
			p.Trees = append(p.Trees, profTree{Tree: tree, N: trees[tree], MedLv: levelMedian(ag.Levels, "", cf, tree), Talents: tal})
		}
		out[cf] = p
	}
	return out
}

func knownProfileTrees(source, cf string) []string {
	switch {
	case (source == "retail" || source == "mop-classic") && source == "mop-classic" && cf == "ROGUE":
		return []string{"Assassination", "Combat", "Subtlety"}
	case (source == "retail" || source == "mop-classic") && cf == "DRUID":
		return []string{"Balance", "Feral", "Guardian", "Restoration"}
	case (source == "retail" || source == "mop-classic") && cf == "ROGUE":
		return []string{"Assassination", "Outlaw", "Subtlety"}
	default:
		return append([]string(nil), classTreeNames[cf]...)
	}
}

func raceProfilesFrom(ag store.ProfileAggregates) map[string]raceProfile {
	races := map[string]bool{}
	for _, b := range ag.Builds {
		races[b.Race] = true
	}
	out := map[string]raceProfile{}
	for race := range races {
		var p raceProfile
		p.MedLv = levelMedian(ag.Levels, race, "", "")
		classN := map[string]int{}
		var order []string
		specs := map[string][]kn{}
		for _, b := range ag.Builds {
			if b.Race != race {
				continue
			}
			p.N += b.N
			if b.Provenance == "armory" {
				p.Armory += b.N
			} else {
				p.Inspect += b.N
			}
			if classN[b.ClassFile] == 0 {
				order = append(order, b.ClassFile)
			}
			classN[b.ClassFile] += b.N
			name := b.Tree
			if name == "hybrid" {
				name = "Hybrid"
			}
			if name == "unknown" {
				name = "Unknown build"
			}
			specs[b.ClassFile] = addCount(specs[b.ClassFile], name, b.N)
		}
		for _, cf := range order {
			c := rpClass{CF: cf, N: classN[cf], Spec: specs[cf], MedLv: levelMedian(ag.Levels, race, cf, "*")}
			type nt struct {
				name, icon, tree string
				n, ranks, max    int
				specs            map[string]int
			}
			nodes := map[string]*nt{}
			for _, t := range ag.Talents {
				if t.SpecOnly || t.Race != race || t.ClassFile != cf || t.N <= 0 {
					continue
				}
				if reNodeName.MatchString(t.Name) {
					continue
				}
				n := nodes[t.Node]
				if n == nil {
					icon := t.Icon
					if icon == "" {
						icon = "inv_misc_questionmark"
					}
					n = &nt{name: t.Name, icon: icon, max: t.Max, specs: map[string]int{}}
					nodes[t.Node] = n
				}
				n.n += t.N
				n.ranks += t.RankSum
				n.specs[t.Tree] += t.N
			}
			var list []*nt
			for _, n := range nodes {
				if len(n.specs) > 1 {
					n.tree = "Shared"
				} else {
					for tree := range n.specs {
						n.tree = tree
					}
				}
				list = append(list, n)
			}
			sort.SliceStable(list, func(i, j int) bool {
				if list[i].n != list[j].n {
					return list[i].n > list[j].n
				}
				return jsLess(list[i].name, list[j].name)
			})
			if len(list) > 6 {
				list = list[:6]
			}
			for _, t := range list {
				c.Tal = append(c.Tal, rpTalent{Name: t.name, Icon: t.icon, Tree: t.tree, Pct: pctRound(t.n, c.N), Max: t.max,
					AvgRank: fixed1(float64(t.ranks) / float64(t.n))})
			}
			var pts []kn
			for _, pt := range ag.Points {
				if pt.Race == race && pt.ClassFile == cf && c.N > 0 {
					pts = append(pts, kn{pt.Tree, pt.Points})
				}
			}
			sort.SliceStable(pts, func(i, j int) bool { return pts[i].N > pts[j].N })
			for _, pt := range pts {
				c.Trees = append(c.Trees, struct {
					Tree string
					Avg  float64
				}{pt.Key, fixed1(float64(pt.N) / float64(c.N))})
			}
			p.Classes = append(p.Classes, c)
		}
		out[race] = p
	}
	return out
}

// levelMedian is the lower median. tree "*" sums every tree of that class
// except the race-wide row (empty class file).
func levelMedian(levels []store.ProfileLevel, race, class, tree string) *int {
	sum, target := 0, 0
	var rows []store.ProfileLevel
	for _, l := range levels {
		if race != "" && l.Race != race {
			continue
		}
		if class == "" {
			if l.ClassFile != "" {
				continue
			}
		} else if l.ClassFile != class {
			continue
		}
		if tree == "*" {
			if l.Tree == "" && l.ClassFile == "" {
				continue
			}
		} else if l.Tree != tree {
			continue
		}
		rows = append(rows, l)
		sum += l.N
	}
	if sum == 0 {
		return nil
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Level < rows[j].Level })
	target = (sum - 1) / 2
	seen := 0
	for _, l := range rows {
		seen += l.N
		if seen > target {
			v := l.Level
			return &v
		}
	}
	return nil
}
