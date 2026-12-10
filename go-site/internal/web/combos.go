package web

import (
	"context"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/store"
)

// The Race + Class page (Census.php render_combo_breakdown_html inside Wow2008.php framed_page).

var comboBlurbs = map[string]string{
	"forever":             "Launch observations begin with the official release. Census counts are characters observed during scans.",
	"classic-beta":        "This archive contains observations from the Forever beta.",
	"classic-progression": "TBC Anniversary’s smaller era roster makes race and class choices a direct view of the currently visible progression community.",
	"classic":             "Classic Era keeps the original-era roster, so the mix reflects the characters currently active in its long-lived realms rather than modern class availability.",
	"sod":                 "Season of Discovery class balance and player activity can shift sharply between phases, so treat the mix as a current activity signal rather than a durable meta ranking.",
	"hardcore":            "Hardcore's one-life rules shape who appears in each sample. These are observed characters from in-game scans, not a count of active accounts.",
	"retail":              "Retail’s broad modern roster and cross-faction play make this a view of the current population mix.",
}

const mopComboAnalysis = "Human and Blood Elf Paladins remain the most common race/class combinations, while Hunters lead overall across both factions. Compared with TBC Anniversary, MoP's population is spread more evenly across character choices, with Monks adding variety without overtaking the established favorites.\n\nActivity spans both endgame and leveling content: Siege of Orgrimmar leads individual locations, but leveling areas collectively account for slightly more recent character sightings than endgame areas."

var reCGameFaction = regexp.MustCompile(`-(Alliance|Horde)$`)

// fixedStr is js_fixed(x, 1) as text.
func fixedStr(x float64) string { return strconv.FormatFloat(fixed1(x), 'f', 1, 64) }

// compactCount is Census.php compact_count: 980, 1.4k, 46k.
func compactCount(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	k := float64(n) / 1000
	if k < 10 {
		s := strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", math.Round(k*10)/10), "0"), ".")
		return s + "k"
	}
	return strconv.FormatInt(int64(math.Round(k)), 10) + "k"
}

type combosBody struct {
	Subtitle string
	Body     template.HTML
}

func (s *Server) combos(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body, err := cached(s, w, r, "skin:combos:"+ed.Key, s.combosModel(ed))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	seo := seoLabel(ed.Label)
	s.render(w, r, view{tmpl: "combos", title: seo + " Race & Class Breakdown – WoWCensus", pageKey: "combos", ed: &ed, body: body,
		verify: true, canonical: "/" + ed.Dir + "/combos", markdown: "/" + ed.Dir + "/combos.md",
		desc: seo + " race and class combinations: how often each race plays each class and which pairings are most and least common in /who results."})
}

var reWoWPrefix = regexp.MustCompile(`(?i)^WoW\b`)

// seoLabel is Census.php seo_label: the edition label with a leading "WoW".
func seoLabel(label string) string {
	if reWoWPrefix.MatchString(label) {
		return label
	}
	return "WoW " + label
}

// combosModel renders the combos page body (also read by its Markdown copy).
func (s *Server) combosModel(ed store.Edition) func(context.Context) (combosBody, error) {
	return func(ctx context.Context) (combosBody, error) {
		rows, err := s.store.CensusCombos(ctx, ed.Key)
		if err != nil {
			return combosBody{}, err
		}
		inspected, err := s.store.RecentInspectCount(ctx, ed.Key)
		if err != nil {
			return combosBody{}, err
		}
		type group struct {
			faction string
			chars   int64
			combos  map[string]int64
		}
		groups := []*group{{"Alliance", 0, map[string]int64{}}, {"Horde", 0, map[string]int64{}}}
		for _, c := range rows {
			m := reCGameFaction.FindStringSubmatch(c.CGame)
			if m == nil {
				continue
			}
			g := groups[0]
			if m[1] == "Horde" {
				g = groups[1]
			}
			g.chars += c.N
			if c.Race != "" && c.ClassFile != "" {
				g.combos[c.Race+"\t"+c.ClassFile] += c.N
			}
		}
		paths := map[string]string{}
		for _, d := range raceSets[ed.Key] {
			paths[d.Race] = "/" + ed.Dir + "/" + d.slug() + "/"
		}
		type entry struct {
			key string
			n   int64
		}
		sorted := func(m map[string]int64) []entry {
			var l []entry
			for k, n := range m {
				l = append(l, entry{k, n})
			}
			sort.Slice(l, func(i, j int) bool {
				if l[i].n != l[j].n {
					return l[i].n > l[j].n
				}
				return jsLess(l[i].key, l[j].key)
			})
			return l
		}
		share := func(n, of int64) string {
			if of == 0 {
				return "0.0"
			}
			return fixedStr(float64(n) / float64(of) * 100)
		}
		var b strings.Builder
		b.WriteString("<div class=\"wrap\">\n\n<div class=\"page-controls\"></div>\n<section class=\"panel\" style=\"margin-bottom:22px\">")
		if inspected > 0 {
			b.WriteString(`<div class="combo-bignum"><b>` + compactCount(inspected) + `</b><small>players inspected recently</small></div>`)
		}
		b.WriteString(`<div class="ptitle">What this sample shows</div>`)
		analysis := mopComboAnalysis
		if ed.Key != "mop-classic" {
			var leaders []string
			for _, g := range groups {
				l := sorted(g.combos)
				if len(l) == 0 {
					continue
				}
				race, cf, _ := strings.Cut(l[0].key, "\t")
				leaders = append(leaders, race+" "+className(cf)+" leads the observed "+g.faction+" sample ("+share(l[0].n, g.chars)+"% of its characters)")
			}
			analysis = comboBlurbs[ed.Key]
			if len(leaders) > 0 {
				if analysis != "" {
					analysis += " "
				}
				analysis += strings.Join(leaders, "; ") + "."
			}
		}
		for _, p := range regexp.MustCompile(`\n\s*\n`).Split(analysis, -1) {
			b.WriteString(`<p class="hint combo-analysis" style="margin:0 0 12px">` + esc(p) + `</p>`)
		}
		b.WriteString("</section>\n<div class=\"combo-breakdown\">")
		icon := func(n string) string { return "/assets/images/wow/icons/large/" + n + ".jpg" }
		for _, g := range groups {
			var rowsHTML strings.Builder
			for _, e := range sorted(g.combos) {
				race, cf, _ := strings.Cut(e.key, "\t")
				ri := raceIcon[race]
				if ri == "" {
					ri = "inv_misc_questionmark"
				}
				tok := cf
				if tok == "" {
					tok = "warrior"
				}
				name := esc(race)
				if p, ok := paths[race]; ok {
					name = `<a href="` + esc(p) + `">` + esc(race) + `</a>`
				}
				rowsHTML.WriteString(`<tr><td class="combo-name"><span class="combo-name-content"><img src="` + esc(icon(ri)) + `" alt="" loading="lazy">` +
					`<img src="` + esc(icon("classicon_"+strings.ToLower(tok))) + `" alt="" loading="lazy"><span class="combo-name-text">` + name + ` ` + esc(className(cf)) +
					`</span></span></td><td>` + commas(e.n) + `</td><td>` + share(e.n, g.chars) + `%</td></tr>`)
			}
			b.WriteString(`<section class="panel combo-panel"><div class="ptitle">` + g.faction + ` race + class</div>` +
				`<p class="hint" style="margin-top:0">` + commas(g.chars) + ` observed characters, most common first.</p>` +
				`<div class="tablewrap"><table class="combo-table"><thead><tr><th class="l">Combination</th><th>Characters</th><th>Share</th></tr></thead><tbody>`)
			if rowsHTML.Len() == 0 {
				b.WriteString(`<tr><td colspan="3" class="l">No race + class data yet.</td></tr>`)
			} else {
				b.WriteString(rowsHTML.String())
			}
			b.WriteString(`</tbody></table></div></section>`)
		}
		b.WriteString(`</div><div class="itag" style="margin-top:16px;line-height:1.6">Page generated: ` + utcStamp(time.Now()) + "</div>\n</div>")
		out := b.String()
		if ed.Key == "forever" || ed.Key == "classic-beta" {
			out = regexp.MustCompile(`>([^<]+)<`).ReplaceAllStringFunc(out, func(m string) string {
				return strings.NewReplacer("High Order Skyborne", "Skyborne", "Windshaper Skyborne", "Skyborne").Replace(m)
			})
		}
		return combosBody{Subtitle: editionSubtitle(&ed), Body: template.HTML(out)}, nil
	}
}
