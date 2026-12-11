package serve

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/web"
)

// classFile is the Armory class id used by character_armory_profiles.
var classFile = map[int]string{
	1: "WARRIOR", 2: "PALADIN", 3: "HUNTER", 4: "ROGUE", 5: "PRIEST", 6: "DEATHKNIGHT", 7: "SHAMAN",
	8: "MAGE", 9: "WARLOCK", 10: "MONK", 11: "DRUID", 12: "DEMONHUNTER", 13: "EVOKER",
}

// ArmoryLogin is Source for the newest-N sample. The feed key is the character
// identity id. ingest_armory_identity is (source_game, identity_id); a transfer
// can leave several rows, and (region, character_id) picks one.
func ArmoryLogin(ctx context.Context, tx pgx.Tx, edition, key string) (Login, error) {
	id, err := identityID(key)
	if err != nil {
		return Login{}, err
	}
	var at *time.Time
	err = tx.QueryRow(ctx, `SELECT last_login_at FROM marketlens_import.character_armory_profiles
		WHERE source_game = $1 AND identity_id = $2
		ORDER BY region COLLATE "C", character_id
		LIMIT 1`, edition, id).Scan(&at)
	if err == pgx.ErrNoRows {
		return Login{Gone: true}, nil
	}
	if err != nil {
		return Login{}, err
	}
	return Login{At: at}, nil
}

// ProfileRead is Read for the class and race pages. It takes the newest inspect
// and the newest Armory build of the profile row, fills catalog icons and the
// build name, and keeps the later of the two.
func ProfileRead(ctx context.Context, tx pgx.Tx, edition, key string) (*Contribution, error) {
	id, err := identityID(key)
	if err != nil {
		return nil, err
	}
	var region string
	var charID int64
	var classID *int
	var race *string
	var level *int
	var haveProfile bool
	err = tx.QueryRow(ctx, `SELECT region, character_id, class_id, race_name, level
		FROM marketlens_import.character_armory_profiles
		WHERE source_game = $1 AND identity_id = $2
		ORDER BY region COLLATE "C", character_id
		LIMIT 1`, edition, id).Scan(&region, &charID, &classID, &race, &level)
	if err == pgx.ErrNoRows {
		err = nil
	}
	if err != nil {
		return nil, err
	} else if region != "" {
		haveProfile = true
	}
	inspect, err := readInspect(ctx, tx, edition, id)
	if err != nil {
		return nil, err
	}
	var armory *Contribution
	var armoryAt time.Time
	if haveProfile {
		armory, armoryAt, err = readBuild(ctx, tx, edition, region, charID, classOf(classID), textOf(race), intOf(level))
		if err != nil {
			return nil, err
		}
	}
	switch {
	case inspect != nil && armory != nil:
		if armoryAt.After(inspect.at) {
			return armory, nil
		}
		return &inspect.c, nil
	case inspect != nil:
		return &inspect.c, nil
	default:
		return armory, nil
	}
}

type inspectHit struct {
	c  Contribution
	at time.Time
}

func readInspect(ctx context.Context, tx pgx.Tx, edition string, id int64) (*inspectHit, error) {
	var cf, race, nodes string
	var level *int64
	var spec *int64
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT class_file, coalesce(race, ''), level, raw_spec_id, nodes_json, inspected_at
		FROM marketlens_import.character_inspects
		WHERE source_game = $1 AND identity_id = $2
		ORDER BY inspected_at DESC
		LIMIT 1`, edition, id).Scan(&cf, &race, &level, &spec, &nodes, &at)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var specID *int
	if spec != nil {
		v := int(*spec)
		specID = &v
	}
	name, talents, points := web.ClassifyBuild(edition, cf, specID, web.TalentsFromNodes(nodes))
	c := Contribution{ClassFile: cf, Race: race, Classification: name, Provenance: "inspect", Level: intOf64(level),
		Talents: toTalents(talents), Points: toPoints(points)}
	if !c.kept(edition) {
		return nil, nil
	}
	return &inspectHit{c: c, at: at}, nil
}

func readBuild(ctx context.Context, tx pgx.Tx, edition, region string, charID int64, cf, race string, level int) (*Contribution, time.Time, error) {
	var at time.Time
	var active, spec *int
	var activeName, classTree, heroTree *string
	var trees []int16
	var entries, refs []int32
	var ranks []int16
	err := tx.QueryRow(ctx, `SELECT snapshot_at, active_spec_id, active_spec_name, spec_id, class_tree, hero_tree,
			trees, entries, refs, ranks
		FROM marketlens_import.character_armory_builds
		WHERE source_game = $1 AND region = $2 AND character_id = $3
		ORDER BY snapshot_at DESC
		LIMIT 1`, edition, region, charID).Scan(&at, &active, &activeName, &spec, &classTree, &heroTree, &trees, &entries, &refs, &ranks)
	if err == pgx.ErrNoRows {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	names, err := talentRefs(ctx, tx, refs)
	if err != nil {
		return nil, time.Time{}, err
	}
	specID := active
	if specID == nil {
		specID = spec
	}
	list := buildTalents(trees, entries, refs, ranks, names, textOf(activeName), textOf(classTree), textOf(heroTree))
	name, talents, points := web.ClassifyBuild(edition, cf, specID, list)
	c := &Contribution{ClassFile: cf, Race: race, Classification: name, Provenance: "armory", Level: level,
		Talents: toTalents(talents), Points: toPoints(points)}
	if !c.kept(edition) {
		return nil, at, nil
	}
	return c, at, nil
}

type refName struct {
	name  string
	spell *int
}

func talentRefs(ctx context.Context, tx pgx.Tx, ids []int32) (map[int32]refName, error) {
	out := map[int32]refName{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT ref_id, coalesce(talent_name, ''), spell_id, coalesce(spell_name, '')
		FROM marketlens_import.armory_talent_refs WHERE ref_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var talent, spellName string
		var spell *int
		if err := rows.Scan(&id, &talent, &spell, &spellName); err != nil {
			return nil, err
		}
		name := talent
		if name == "" {
			name = spellName
		}
		out[id] = refName{name: name, spell: spell}
	}
	return out, rows.Err()
}

func buildTalents(trees []int16, entries, refs []int32, ranks []int16, names map[int32]refName, specName, classTree, heroTree string) []web.SelectedTalent {
	n := len(entries)
	if len(refs) < n {
		n = len(refs)
	}
	if len(ranks) < n {
		n = len(ranks)
	}
	if len(trees) < n {
		n = len(trees)
	}
	var list []web.SelectedTalent
	for i := 0; i < n; i++ {
		ref := names[refs[i]]
		rank := int(ranks[i])
		if rank < 1 {
			rank = 1
		}
		branch, tree := "Class", "selected_class_talents"
		switch trees[i] {
		case 1:
			branch, tree = specName, "selected_spec_talents"
			if branch == "" {
				branch = "Specialization"
			}
		case 2:
			branch, tree = heroTree, "selected_hero_talents"
			if branch == "" {
				branch = "Hero"
			}
		default:
			if classTree != "" {
				branch = classTree
			}
		}
		name := ref.name
		if name == "" {
			name = "Unknown talent"
		}
		node := strconv.FormatInt(int64(entries[i]), 10)
		nodeN, _ := strconv.Atoi(node)
		list = append(list, web.SelectedTalent{Node: node, NodeN: nodeN, Tree: tree, Branch: branch, Name: name, Spell: ref.spell, Rank: rank, Max: rank})
	}
	return list
}

func toTalents(in []web.ClassifiedTalent) []Talent {
	out := make([]Talent, len(in))
	for i, t := range in {
		out[i] = Talent{Node: t.Node, Name: t.Name, Icon: t.Icon, Branch: t.Branch, Rank: t.Rank, Max: t.Max}
	}
	return out
}

func toPoints(in []web.ClassifiedPoints) []Points {
	out := make([]Points, len(in))
	for i, p := range in {
		out[i] = Points{Tree: p.Tree, Points: p.Points}
	}
	return out
}

func identityID(key string) (int64, error) {
	return strconv.ParseInt(key, 10, 64)
}

func classOf(id *int) string {
	if id == nil {
		return ""
	}
	return classFile[*id]
}

func textOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func intOf(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func intOf64(p *int64) int {
	if p == nil {
		return 0
	}
	return int(*p)
}
