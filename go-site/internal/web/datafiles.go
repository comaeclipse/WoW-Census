package web

// Per-edition data files: data/talents.<hash>.json and data/gear.<hash>.json (Router.php,
// Edition.php render_edition_data(), Census.php filter_data()). The old-skin talents and gear pages
// load their packed records from them; the name carries the first 12 hex digits of the SHA-256 of
// the JSON, so the bytes have to be production's.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"regexp"
	"strconv"

	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/store"
)

var (
	reDataFile         = regexp.MustCompile(`^/(?:([a-z-]+)/)?data/(talents|gear)\.([0-9a-f]{12})\.json$`)
	talentPackedFields = []string{"classFile", "race", "realm", "faction", "classification", "provenance"}
	gearPackedFields   = []string{"classFile", "race", "realm", "faction"}
)

type dataFile struct {
	Name, JSON string // Name is "data/<page>.<hash>.json"; empty when the page has no file
}

func filterData(page string, packed any) dataFile {
	j := jsJSON(packed, "", "")
	sum := sha256.Sum256([]byte(j))
	return dataFile{Name: "data/" + page + "." + hex.EncodeToString(sum[:])[:12] + ".json", JSON: j}
}

// itemPageBase is ArmoryCharacters.php item_page_base(): where an edition's item links go, or "".
func itemPageBase(ed *store.Edition) string {
	switch {
	case ed.Key == professionSource:
		return "/forever/item/"
	case armorySources[ed.Key]:
		return "/" + ed.Dir + "/item/"
	}
	return ""
}

// packer is Talents.php pack_ref(): each field's distinct values, in first-seen order.
type packer struct {
	values map[string][]any
	index  map[string]map[string]int
}

func newPacker(fields []string) *packer {
	p := &packer{values: map[string][]any{}, index: map[string]map[string]int{}}
	for _, f := range fields {
		p.values[f] = []any{}
		p.index[f] = map[string]int{}
	}
	return p
}

func (p *packer) ref(f, v string) int {
	if v == "" {
		return -1
	}
	if i, ok := p.index[f]["s"+v]; ok {
		return i
	}
	i := len(p.values[f])
	p.index[f]["s"+v] = i
	p.values[f] = append(p.values[f], v)
	return i
}

func (p *packer) obj(fields []string) jobj {
	var o jobj
	for _, f := range fields {
		o = append(o, jkv{f, p.values[f]})
	}
	return o
}

func recordField(r *sampleRecord, f string) string {
	switch f {
	case "classFile":
		return r.ClassFile
	case "race":
		return r.Race
	case "realm":
		return r.Realm
	case "faction":
		return r.Faction
	case "classification":
		return r.Classification
	case "provenance":
		return r.Provenance
	}
	return ""
}

func fieldList(fields []string) []any {
	out := make([]any, len(fields))
	for i, f := range fields {
		out[i] = f
	}
	return out
}

func int32List(xs []int32) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// packTalentRecords is Talents.php pack_talent_records().
func packTalentRecords(records []sampleRecord) jobj {
	p := newPacker(talentPackedFields)
	names := []any{}
	nameIndex := map[string]int{}
	rows := []any{}
	for i := range records {
		r := &records[i]
		row := []any{}
		for _, f := range talentPackedFields {
			row = append(row, p.ref(f, recordField(r, f)))
		}
		row = append(row, r.Level, map[bool]int{true: 1, false: 0}[r.Hybrid])
		refs := []any{}
		for _, t := range r.Talents {
			k := r.ClassFile + "\t" + t.Node
			idx, ok := nameIndex[k]
			if !ok {
				idx = len(names)
				nameIndex[k] = idx
				names = append(names, t.Name)
			}
			refs = append(refs, idx)
		}
		rows = append(rows, append(row, refs))
	}
	return jobj{{"fields", fieldList(talentPackedFields)}, {"values", p.obj(talentPackedFields)}, {"names", names}, {"rows", rows}}
}

// packGearPage is Talents.php pack_gear_page(): pack_gear_records() plus the item link base.
func packGearPage(records []sampleRecord, ed *store.Edition) jobj {
	p := newPacker(gearPackedFields)
	icons := iconCache(map[bool]string{true: "retail", false: editionBranch[ed.Key]}[editionBranch[ed.Key] == ""])
	items, runes, rows := []any{}, []any{}, []any{}
	itemIndex, runeIndex := map[int64]int{}, map[string]int{}
	for i := range records {
		r := &records[i]
		if len(r.Gear) == 0 {
			continue
		}
		row := []any{}
		for _, f := range gearPackedFields {
			row = append(row, p.ref(f, recordField(r, f)))
		}
		row = append(row, r.Level)
		worn := []any{}
		for _, g := range r.Gear {
			idx, ok := itemIndex[g.ID]
			if !ok {
				idx = len(items)
				itemIndex[g.ID] = idx
				q := -1
				if g.Quality != nil {
					q = *g.Quality
				}
				icon := g.Icon
				if icon == "" {
					icon = icons[strconv.FormatInt(g.ID, 10)]
				}
				items = append(items, []any{g.ID, g.Name, q, icon})
			}
			w := []any{g.Slot, idx, map[bool]int{true: 1, false: 0}[g.Enchant]}
			if g.Rune != "" {
				ri, ok := runeIndex[g.Rune]
				if !ok {
					ri = len(runes)
					runeIndex[g.Rune] = ri
					runes = append(runes, g.Rune)
				}
				w = append(w, ri)
			}
			worn = append(worn, w)
		}
		rows = append(rows, append(row, worn))
	}
	out := jobj{{"fields", fieldList(gearPackedFields)}, {"values", p.obj(gearPackedFields)}, {"items", items}, {"rows", rows}}
	if len(runes) > 0 {
		out = append(out, jkv{"runes", runes})
	}
	return append(out, jkv{"itemBase", nullStr(itemPageBase(ed))})
}

// foreverPackedJSON is the stored Forever model in forever_talent_gear_stored()'s shape.
func foreverPackedJSON(f *store.ForeverPackedFile, page string, ed *store.Edition) jobj {
	fields := talentPackedFields
	if page == "gear" {
		fields = gearPackedFields
	}
	var values jobj
	for _, k := range fields {
		v := f.Values[k]
		if v == nil {
			v = []any{}
		}
		values = append(values, jkv{k, v})
	}
	rows := []any{}
	if page == "talents" {
		names := []any{}
		for _, n := range f.Names {
			if n == nil {
				names = append(names, nil)
			} else {
				names = append(names, *n)
			}
		}
		for _, r := range f.TalentRows {
			row := int32List(r.Refs)
			row = append(row, r.Level, map[bool]int{true: 1, false: 0}[r.Hybrid], int32List(r.Talents))
			rows = append(rows, row)
		}
		return jobj{{"fields", fieldList(fields)}, {"values", values}, {"names", names}, {"rows", rows}}
	}
	items := []any{}
	for _, it := range f.Items {
		var id, name any
		if it.ID != nil {
			id = *it.ID
		}
		if it.Name != nil {
			name = *it.Name
		}
		items = append(items, []any{id, name, it.Quality, it.Icon})
	}
	for _, r := range f.GearRows {
		worn := []any{}
		for i, slot := range r.Slots {
			w := []any{slot, r.Items[i], r.Enchants[i]}
			if r.Runes[i] >= 0 {
				w = append(w, r.Runes[i])
			}
			worn = append(worn, w)
		}
		row := int32List(r.Refs)
		rows = append(rows, append(row, r.Level, worn))
	}
	out := jobj{{"fields", fieldList(fields)}, {"values", values}, {"items", items}, {"rows", rows}}
	if len(f.Runes) > 0 {
		runes := make([]any, len(f.Runes))
		for i, r := range f.Runes {
			runes[i] = r
		}
		out = append(out, jkv{"runes", runes})
	}
	return append(out, jkv{"itemBase", nullStr(itemPageBase(ed))})
}

// editionData is render_edition_data(): the page's data file, or an empty one (gear with no records).
func (s *Server) editionData(ctx context.Context, ed *store.Edition, page string) (dataFile, error) {
	var out dataFile
	_, err := cache.Get(ctx, s.cache, "datafile:"+ed.Key+":"+page, &out, func(ctx context.Context) (dataFile, error) {
		if ed.Key == "forever" {
			f, err := s.store.ForeverPackedFile(ctx, page)
			if err == nil {
				packed := foreverPackedJSON(f, page, ed)
				if page == "gear" && len(f.GearRows) == 0 {
					return dataFile{}, nil
				}
				return filterData(page, packed), nil
			}
			if err != store.ErrNotFound {
				return dataFile{}, err
			}
		}
		set, err := s.samplesFor(ctx, ed.Key)
		if err != nil {
			return dataFile{}, err
		}
		if page == "talents" {
			return filterData(page, packTalentRecords(set.Records)), nil
		}
		packed := packGearPage(set.Records, ed)
		if len(packed[3].V.([]any)) == 0 {
			return dataFile{}, nil
		}
		return filterData(page, packed), nil
	})
	if err == nil && out.Name != "" {
		log.Printf("data file %s/%s (%d bytes)", ed.Dir, out.Name, len(out.JSON))
	}
	return out, err
}

func (s *Server) serveDataFile(w http.ResponseWriter, r *http.Request) bool {
	m := reDataFile.FindStringSubmatch(r.URL.Path)
	if m == nil {
		return false
	}
	dir := m[1]
	if dir == "" {
		dir = "forever"
	}
	eds, err := s.editions(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return true
	}
	for i := range eds {
		ed := &eds[i]
		if ed.Dir != dir || !talentPages[ed.Key] {
			continue
		}
		f, err := s.editionData(r.Context(), ed, m[2])
		if err != nil {
			s.fail(w, r, err)
			return true
		}
		if f.Name != "data/"+m[2]+"."+m[3]+".json" {
			break
		}
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Cache-Control", "public, max-age=60")
		h.Set("Cloudflare-CDN-Cache-Control", "public, max-age=300")
		if r.Method != http.MethodHead {
			w.Write([]byte(f.JSON + "\n"))
		}
		return true
	}
	s.notFound(w, r)
	return true
}
