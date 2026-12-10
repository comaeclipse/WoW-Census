package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"wowcensus.io/go-site/internal/store"
)

// /retail/skin-colors[/<race>/] and /forever/skin-colors[/<race>/], ported from Wow2008.php skin_colors_page,
// SkinColors.php, ForeverSkinColors.php and wow2008/pages/skin-colors.php.

type skinFaction struct {
	Name  string
	Races []string
}

var retailSkinFactions = []skinFaction{
	{"Alliance", []string{"Human", "Dwarf", "Night Elf", "Gnome", "Draenei", "Worgen", "Void Elf", "Lightforged Draenei", "Dark Iron Dwarf", "Kul Tiran", "Mechagnome"}},
	{"Horde", []string{"Orc", "Undead", "Tauren", "Troll", "Blood Elf", "Goblin", "Nightborne", "Highmountain Tauren", "Mag'har Orc", "Zandalari Troll", "Vulpera"}},
	{"Either faction", []string{"Pandaren", "Dracthyr", "Earthen", "Haranir"}},
}

var foreverSkinFactions = []skinFaction{
	{"Alliance", []string{"Human", "Dwarf", "Night Elf", "Gnome", "High Order Skyborne"}},
	{"Horde", []string{"Orc", "Undead", "Tauren", "Troll", "Windshaper Skyborne"}},
}

var retailSkinOptions = map[string][]int{"Human": {9, 14}, "Dwarf": {30, 35}, "Night Elf": {40, 49}, "Gnome": {80, 85}, "Draenei": {128, 133}, "Worgen": {9, 14}, "Void Elf": {259, 264}, "Lightforged Draenei": {269, 276}, "Dark Iron Dwarf": {318, 325}, "Kul Tiran": {298, 303}, "Mechagnome": {360, 368}, "Orc": {19, 25}, "Undead": {58, 63}, "Tauren": {68, 74}, "Troll": {90, 95}, "Blood Elf": {110, 119}, "Goblin": {100, 105}, "Nightborne": {233, 239}, "Highmountain Tauren": {391, 395}, "Mag'har Orc": {347, 354}, "Zandalari Troll": {283, 290}, "Vulpera": {}, "Pandaren": {383, 387}, "Dracthyr": {1731, 1793}, "Earthen": {8764, 8765}, "Haranir": {8680, 8716}}

// skinBodyOptions is skin_color_body_options(): races whose two bodies have separate options.
var skinBodyOptions = map[string][][2]any{"Undead": {{58, "Body 1"}, {63, "Body 2"}}, "Goblin": {{100, "Body 1"}, {105, "Body 2"}}}

var (
	reSkinSlug = regexp.MustCompile(`[^a-z0-9]+`)
	reSkinHex  = regexp.MustCompile(`^#[0-9A-F]{6}$`)
)

func skinSlug(race string) string {
	return strings.Trim(reSkinSlug.ReplaceAllString(strings.ToLower(race), "-"), "-")
}

func skinOptionValid(race string, option int) bool {
	for _, o := range retailSkinOptions[race] {
		if o == option {
			return true
		}
	}
	return false
}

// skinLightness is skin_swatch_lightness(): CIE L* of a #rrggbb swatch.
func skinLightness(hex string) float64 {
	n, _ := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	ch := func(v uint64) float64 {
		u := float64(v) / 255
		if u <= .04045 {
			return u / 12.92
		}
		return math.Pow((u+.055)/1.055, 2.4)
	}
	y := .2126*ch(n>>16&255) + .7152*ch(n>>8&255) + .0722*ch(n&255)
	if y > .008856 {
		return 116*math.Pow(y, 1.0/3) - 16
	}
	return 903.3 * y
}

// skinTreemap is skin_treemap(): squarified treemap boxes [x, y, w, h].
func skinTreemap(values []int, width, height float64) [][4]float64 {
	total := 0
	for _, v := range values {
		total += v
	}
	if total == 0 {
		return nil
	}
	areas := make([]float64, len(values))
	for i, v := range values {
		areas[i] = float64(v) / float64(total) * width * height
	}
	worst := func(row []float64, side float64) float64 {
		sum, mx, mn := 0.0, row[0], row[0]
		for _, a := range row {
			sum += a
			mx, mn = math.Max(mx, a), math.Min(mn, a)
		}
		return math.Max(side*side*mx/(sum*sum), sum*sum/(side*side*mn))
	}
	var cells [][4]float64
	x, y, w, h := 0.0, 0.0, width, height
	var row []float64
	flush := func() {
		sum := 0.0
		for _, a := range row {
			sum += a
		}
		if w >= h {
			thick, off := sum/h, y
			for _, a := range row {
				cells = append(cells, [4]float64{x, off, thick, a / thick})
				off += a / thick
			}
			x += thick
			w -= thick
		} else {
			thick, off := sum/w, x
			for _, a := range row {
				cells = append(cells, [4]float64{off, y, a / thick, thick})
				off += a / thick
			}
			y += thick
			h -= thick
		}
		row = nil
	}
	for _, a := range areas {
		side := math.Min(w, h)
		if len(row) > 0 && worst(append(append([]float64(nil), row...), a), side) > worst(row, side) {
			flush()
		}
		row = append(row, a)
	}
	if len(row) > 0 {
		flush()
	}
	return cells
}

type swatch struct {
	Hex string
	N   int
}

// skinSwatchRows is skin_swatch_rows(): rows merged by swatch, most common first.
func skinSwatchRows(rows []store.SkinRow) []swatch {
	var order []string
	count := map[string]int{}
	for _, r := range rows {
		hex := sv(r.Hex)
		if !reSkinHex.MatchString(hex) {
			hex = "#777777"
		}
		if _, ok := count[hex]; !ok {
			order = append(order, hex)
		}
		count[hex] += r.N
	}
	sort.SliceStable(order, func(i, j int) bool { return count[order[i]] > count[order[j]] })
	out := make([]swatch, len(order))
	for i, h := range order {
		out[i] = swatch{h, count[h]}
	}
	return out
}

// skinCells is Wow2008.php skin_cells(): [hex, count, x%, y%, w%, h%] on a 2:1 box.
func skinCells(rows []swatch) [][]any {
	vals := make([]int, len(rows))
	for i, r := range rows {
		vals[i] = r.N
	}
	boxes := skinTreemap(vals, 200, 100)
	out := make([][]any, 0, len(rows))
	for i, r := range rows {
		b := boxes[i]
		out = append(out, []any{r.Hex, r.N, phpRound(b[0]/2, 3), phpRound(b[1], 3), phpRound(b[2]/2, 3), phpRound(b[3], 3)})
	}
	return out
}

type skinPoint struct {
	Hex       string
	Lightness float64
	N         int
}

type skinPageModel struct {
	Data, Initial, Source string
	Details               map[string]string // race slug -> the detail.html fragment
}

// skinHeatmap is SkinColors.php skin_heatmap().
func skinHeatmap(rows []swatch) string {
	matched := 0
	vals := make([]int, len(rows))
	for i, r := range rows {
		matched += r.N
		vals[i] = r.N
	}
	if matched == 0 {
		return ""
	}
	wide, narrow := skinTreemap(vals, 300, 100), skinTreemap(vals, 150, 100)
	var b strings.Builder
	for i, r := range rows {
		x, y, w, h := wide[i][0], wide[i][1], wide[i][2], wide[i][3]
		nx, ny, nw, nh := narrow[i][0], narrow[i][1], narrow[i][2], narrow[i][3]
		pct := strconv.Itoa(int(phpRound(float64(r.N)/float64(matched)*100, 0)))
		box := fmt.Sprintf("--x:%.3f%%;--y:%.3f%%;--w:%.3f%%;--h:%.3f%%;--nx:%.3f%%;--ny:%.3f%%;--nw:%.3f%%;--nh:%.3f%%", x/3, y, w/3, h, nx/1.5, ny, nw/1.5, nh)
		ink := ""
		if skinLightness(r.Hex) > 62 {
			ink = " dark"
		}
		label := ""
		if math.Min(w/3, nw/1.5) >= 6 && math.Min(h, nh) >= 10 {
			label = "<span>" + pct + "%</span>"
		}
		b.WriteString(`<div class="skin-heat-cell` + ink + `" role="listitem" style="` + box + `;--c:` + r.Hex + `" title="` + r.Hex + ` · ` + strconv.Itoa(r.N) +
			` sampled (` + pct + `%)" aria-label="Color ` + r.Hex[1:] + `: ` + strconv.Itoa(r.N) + ` sampled characters, ` + pct + ` percent">` + label + `</div>`)
	}
	return `<div class="skin-heatmap" role="list" aria-label="Observed skin color swatches, sorted by frequency; area is proportional to character count">` + b.String() + `</div>`
}

func (s *Server) skinColorsModel(ctx context.Context, source string) (*skinPageModel, error) {
	forever := source == "forever"
	factions := retailSkinFactions
	queried := map[string]int{}
	samples := map[string][]store.SkinRow{}
	var spectrumRows []store.SkinRow
	var info *store.ForeverSkinData
	if forever {
		factions = foreverSkinFactions
		d, err := s.store.ForeverSkin(ctx)
		if err != nil {
			return nil, err
		}
		info = d
		queried = d.Queried
		// forever_skin_race_sample(): one row per option, choice and swatch, counted in file order.
		at := map[string]int{}
		for _, r := range d.Rows {
			if r.Hex == nil {
				continue
			}
			k := r.Race + "\t" + strconv.Itoa(r.OptionID) + ":" + strconv.Itoa(r.ChoiceID) + ":" + *r.Hex
			if i, ok := at[k]; ok {
				samples[r.Race][i].N++
				continue
			}
			at[k] = len(samples[r.Race])
			samples[r.Race] = append(samples[r.Race], store.SkinRow{Race: r.Race, OptionID: r.OptionID, ChoiceID: r.ChoiceID, Hex: r.Hex, N: 1})
		}
		spectrumRows = d.Rows
	} else {
		var err error
		if queried, err = s.store.RetailSkinQueried(ctx); err != nil {
			return nil, err
		}
		rows, err := s.store.RetailSkinRows(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if skinOptionValid(r.Race, r.OptionID) {
				samples[r.Race] = append(samples[r.Race], r)
			}
		}
		if spectrumRows, err = s.store.RetailSkinSpectrum(ctx); err != nil {
			return nil, err
		}
	}
	fk := map[string]string{"Alliance": "A", "Horde": "H", "Either faction": "N"}
	details := map[string]string{}
	var races jobj
	var allRaces []string
	for _, f := range factions {
		for _, race := range f.Races {
			allRaces = append(allRaces, race)
			valid := samples[race]
			rows := skinSwatchRows(valid)
			matched := 0
			for _, r := range rows {
				matched += r.N
			}
			var bodies any
			if b, ok := skinBodyOptions[race]; ok && !forever {
				list := [][]any{}
				for _, opt := range b {
					var sub []store.SkinRow
					for _, r := range valid {
						if r.OptionID == opt[0].(int) {
							sub = append(sub, r)
						}
					}
					list = append(list, []any{opt[1], skinCells(skinSwatchRows(sub))})
				}
				bodies = list
			}
			note := ""
			if forever {
				if race == "High Order Skyborne" || race == "Windshaper Skyborne" {
					note = "Skyborne swatches come from the WoW: Forever 1.60.1.70790 customization catalog."
				}
			} else {
				note = map[string]string{"Worgen": "The sampled Skin Color options are for the Worgen human form.",
					"Dracthyr": "The sampled Skin Color options are for the Dracthyr Visage form.",
					"Vulpera":  "The sampled Skin Color options mapped to dragon mounts and were excluded."}[race]
			}
			// The detail.html fragment (*_skin_colors_page(detailOnly: true)).
			heatmap := skinHeatmap(rows)
			palette := "<strong>" + strconv.Itoa(len(rows)) + "</strong> distinct sampled swatches."
			matchDesc, emptyMsg := "have a Skin Color option matching this race or form", "No sampled Skin Color option could be verified for this playable race or form."
			if forever {
				matchDesc, emptyMsg = "have a Skin Color choice with a mapped UI swatch", "No mapped Skin Color swatch was available for this race in the current catalog."
			}
			if b, ok := skinBodyOptions[race]; ok && !forever {
				heatmap = ""
				byBody := 0
				for _, opt := range b {
					var sub []store.SkinRow
					for _, r := range valid {
						if r.OptionID == opt[0].(int) {
							sub = append(sub, r)
						}
					}
					bodyRows := skinSwatchRows(sub)
					n := 0
					for _, r := range bodyRows {
						n += r.N
					}
					byBody += len(bodyRows)
					heatmap += `<div class="skin-body-palette"><h3>` + opt[1].(string) + ` <small>` + strconv.Itoa(len(bodyRows)) + ` observed swatches · ` +
						strconv.Itoa(n) + ` characters</small></h3>` + skinHeatmap(bodyRows) + `</div>`
				}
				palette = "<strong>" + strconv.Itoa(len(rows)) + "</strong> distinct swatches across both body types"
				if byBody > len(rows) {
					palette += "; some are shared."
				} else {
					palette += "."
				}
				article := "a"
				if race == "Undead" {
					article = "an"
				}
				matchDesc = "have a skin color from " + article + " " + phpEsc(race) + " customization option"
			}
			empty := ""
			if matched == 0 {
				empty = "<p>" + emptyMsg + "</p>"
			}
			formNote := note
			if formNote != "" {
				formNote += " "
			}
			sample := "a small"
			if forever {
				sample = "a " + strconv.Itoa(info.OK) + "-character"
			}
			details[skinSlug(race)] = `<section class="panel skin-detail" aria-label="` + phpEsc(race) + ` popular skin colors"><div class="ptitle">` + phpEsc(race) +
				` · most observed skin colors</div><p class="summary"><strong>` + strconv.Itoa(matched) + `</strong> of <strong>` + strconv.Itoa(queried[race]) +
				`</strong> sampled characters ` + matchDesc + `. ` + palette + `</p>` + empty + heatmap + `<p class="note">` + formNote +
				`Repeated Blizzard choice IDs with the same UI swatch are combined. Each color’s area is proportional to its share of sampled characters. UI swatches do not measure rendered skin. This is ` +
				sample + ` API-visible sample, not a population estimate.</p></section>` + "\n"
			races = append(races, jkv{skinSlug(race), jobj{{"name", race}, {"faction", fk[f.Name]}, {"icon", nullStr(raceIcon[race])},
				{"queried", queried[race]}, {"matched", matched}, {"cells", skinCells(rows)}, {"bodies", bodies}, {"note", note}}})
		}
	}
	// *_skin_spectrum_data(): each race's swatches with lightness, ordered by median lightness.
	points := map[string][]*skinPoint{}
	at := map[string]map[string]*skinPoint{}
	for _, race := range allRaces {
		at[race] = map[string]*skinPoint{}
	}
	for _, r := range spectrumRows {
		if _, ok := at[r.Race]; !ok {
			continue
		}
		hex := sv(r.Hex)
		if forever {
			if hex == "" {
				continue
			}
		} else {
			if !skinOptionValid(r.Race, r.OptionID) {
				continue
			}
			if !reSkinHex.MatchString(hex) {
				hex = "#777777"
			}
		}
		p, ok := at[r.Race][hex]
		if !ok {
			p = &skinPoint{Hex: hex, Lightness: skinLightness(hex)}
			at[r.Race][hex] = p
			points[r.Race] = append(points[r.Race], p)
		}
		p.N += r.N
	}
	medians := map[string]float64{}
	for _, race := range allRaces {
		var vals []float64
		for _, p := range points[race] {
			for i := 0; i < p.N; i++ {
				vals = append(vals, p.Lightness)
			}
		}
		sort.Float64s(vals)
		if n := len(vals); n > 0 {
			medians[race] = (vals[(n-1)/2] + vals[n/2]) / 2
		}
	}
	order := append([]string(nil), allRaces...)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if medians[a] != medians[b] {
			return medians[a] > medians[b]
		}
		return a < b
	})
	maxShare := 0.0
	for _, race := range order {
		total := 0
		for _, p := range points[race] {
			total += p.N
		}
		if total == 0 {
			continue
		}
		for _, p := range points[race] {
			maxShare = math.Max(maxShare, float64(p.N)/float64(total))
		}
	}
	spectrum := [][]any{}
	for _, race := range order {
		ps := append([]*skinPoint(nil), points[race]...)
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].N > ps[j].N })
		list := [][]any{}
		for _, p := range ps {
			list = append(list, []any{p.Hex, phpRound(p.Lightness, 2), p.N})
		}
		spectrum = append(spectrum, []any{skinSlug(race), phpRound(medians[race], 2), list})
	}
	m := &skinPageModel{Data: jsData(jobj{{"races", races}, {"spectrum", spectrum}, {"maxShare", maxShare}}), Initial: skinSlug(allRaces[0]), Details: details}
	if info != nil {
		m.Source = " · " + strconv.Itoa(info.Requested) + " US names queried, including a Skyborne-focused follow-up; " +
			strconv.Itoa(info.OK) + " appearance responses; " + strconv.Itoa(info.NotFound) + " returned 404"
	}
	return m, nil
}

func (s *Server) skinColorsPage(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	source := ed.Key
	m, err := cached(s, w, r, "skin:skincolors:"+source, func(ctx context.Context) (*skinPageModel, error) {
		return s.skinColorsModel(ctx, source)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	factions := retailSkinFactions
	edName := "Retail"
	if source == "forever" {
		factions, edName = foreverSkinFactions, "WoW: Forever"
	}
	slug := r.PathValue("race")
	race := ""
	for _, f := range factions {
		for _, rc := range f.Races {
			if skinSlug(rc) == slug {
				race = rc
			}
		}
	}
	if slug != "" && race == "" {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/detail.html") {
		// The palette fragment the page fetches when a visitor picks a race; no skin around it.
		key := slug
		if key == "" {
			key = m.Initial
		}
		htmlHeaders(w)
		w.Write([]byte(m.Details[key]))
		return
	}
	initial, title := m.Initial, "All races"
	if race != "" {
		initial, title = slug, race
	}
	base := "/" + source + "/skin-colors/"
	crumb := `<div class="crumb"><a href="/">Home</a> » <a href="` + esc(edURL(&ed, "census")) + `">` + esc(ed.Nav) + `</a> » <a href="` +
		esc(edURL(&ed, "census")) + `">Realm Census</a> » <a href="` + base + `">Skin Colors</a> » <span id="crumbRace">Human</span></div>`
	s.render(w, r, view{tmpl: "skin_colors", title: edName + " skin colors · " + title + " · WoWCensus", pageKey: "skin-colors", ed: &ed,
		seo: seoPlain, canonical: base + map[bool]string{true: slug + "/", false: ""}[slug != ""],
		body:   map[string]any{"Crumb": crumb, "EdName": edName, "Source": m.Source},
		route:  map[string]any{"edition": source, "page": "skin-colors", "base": base, "initial": initial},
		script: "skincolors", vars: map[string]string{"data": m.Data}})
}

// htmlHeaders is index.php's headers for an HTML response: never browser-cached, 15 minutes at Cloudflare.
func htmlHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Cloudflare-CDN-Cache-Control", "public, max-age=900")
}
