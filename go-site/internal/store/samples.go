package store

import (
	"context"
	"time"
)

// Talent and gear samples for the editions whose pages are computed per build (everything but Forever):
// the newest in-game inspection per player in the last 14 days, and the newest 20,000 Armory logins.
// The same queries as Data.php load_inspects() and character_armory_records().

const inspectWindowDays = 14
const armoryAggregateLimit = 20000

type InspectRow struct {
	Name, RawName, ClassFile, Race, Guild, Realm, Faction, MatchStatus, Game, CharacterKey, Region, RawRole *string
	Level, SpecID                                                                                           *int64
	CapturedAt                                                                                              int64
	GearJSON, NodesJSON                                                                                     *string
}

type InspectSample struct {
	LastT     int64
	Truncated bool
	History   int64
	Rows      []InspectRow
}

func (s *Store) InspectSamples(ctx context.Context, source string) (*InspectSample, error) {
	out := &InspectSample{}
	var latest *int64
	if err := s.db.QueryRow(ctx, `SELECT MAX(captured_at), COUNT(*) FROM marketlens_import.character_inspects WHERE source_game=$1`, source).
		Scan(&latest, &out.History); err != nil {
		return nil, err
	}
	if latest != nil {
		out.LastT = *latest
	}
	rows, err := s.db.Query(ctx, `SELECT i.name, i.raw_name, i.class_file, i.race, i.guild, i.realm, i.faction, i.match_status, i.game,
			i.character_key, i.collection_region, i.level, i.raw_spec_id, i.captured_at, i.gear_json, i.nodes_json, i.raw_role
		FROM marketlens_import.character_inspects_with_region i
		JOIN (SELECT guid, MAX(captured_at) t FROM marketlens_import.character_inspects WHERE source_game=$1 GROUP BY guid) m
		  ON m.guid=i.guid AND m.t=i.captured_at
		WHERE i.source_game=$1 AND i.captured_at>=$2 ORDER BY i.captured_at DESC, i.guid COLLATE "C" LIMIT 10001`,
		source, out.LastT-inspectWindowDays*86400)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r InspectRow
		if err := rows.Scan(&r.Name, &r.RawName, &r.ClassFile, &r.Race, &r.Guild, &r.Realm, &r.Faction, &r.MatchStatus, &r.Game,
			&r.CharacterKey, &r.Region, &r.Level, &r.SpecID, &r.CapturedAt, &r.GearJSON, &r.NodesJSON, &r.RawRole); err != nil {
			return nil, err
		}
		out.Rows = append(out.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Rows) > 10000 {
		out.Truncated = true
		out.Rows = out.Rows[:10000]
	}
	return out, nil
}

// InspectCensus is the census page's inspect sample. It reads character_inspects
// directly: the with_region view calls collection_region_at per row, and the
// census page does not use gear or that region.
func (s *Store) InspectCensus(ctx context.Context, source string) (*InspectSample, error) {
	out := &InspectSample{}
	var latest *int64
	if err := s.db.QueryRow(ctx, `SELECT MAX(captured_at), COUNT(*) FROM marketlens_import.character_inspects WHERE source_game=$1`, source).
		Scan(&latest, &out.History); err != nil {
		return nil, err
	}
	if latest != nil {
		out.LastT = *latest
	}
	rows, err := s.db.Query(ctx, `SELECT i.class_file, i.game, i.character_key, i.raw_spec_id, i.nodes_json, i.raw_role
		FROM marketlens_import.character_inspects i
		JOIN (SELECT guid, MAX(captured_at) t FROM marketlens_import.character_inspects WHERE source_game=$1 GROUP BY guid) m
		  ON m.guid=i.guid AND m.t=i.captured_at
		WHERE i.source_game=$1 AND i.captured_at>=$2
		ORDER BY i.captured_at DESC, i.guid COLLATE "C" LIMIT 10001`,
		source, out.LastT-inspectWindowDays*86400)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r InspectRow
		if err := rows.Scan(&r.ClassFile, &r.Game, &r.CharacterKey, &r.SpecID, &r.NodesJSON, &r.RawRole); err != nil {
			return nil, err
		}
		out.Rows = append(out.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Rows) > 10000 {
		out.Truncated = true
		out.Rows = out.Rows[:10000]
	}
	return out, nil
}

type ArmorySampleRow struct {
	Region                            string
	CharacterID                       int64
	Name, Realm, Race, Faction, Guild *string
	ClassID, Level                    *int
	LastLogin, Fetched, SnapshotAt    *time.Time
	Specs, Equipment, ClassicTalents  *string
	ActiveSpecID                      *int
	ActiveSpecName, HeroTree          *string
	HasLoadout                        *bool
	BuildTalents, TypedGear           *string
}

const armoryClassicTalentsSQL = `COALESCE(
  (SELECT jsonb_agg(jsonb_build_object('n', t->'talent'->'id', 'r', COALESCE(t->'talent_rank', '1'::jsonb),
      's', t->'spell_tooltip'->'spell'->'id', 'nm', COALESCE(t->'talent'->'name', t->'spell_tooltip'->'spell'->'name'),
      'b', sp->'specialization_name'))
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(j.sj->'specialization_groups') = 'array' THEN j.sj->'specialization_groups' ELSE '[]'::jsonb END) g,
      jsonb_array_elements(CASE WHEN jsonb_typeof(g->'specializations') = 'array' THEN g->'specializations' ELSE '[]'::jsonb END) sp,
      jsonb_array_elements(CASE WHEN jsonb_typeof(sp->'talents') = 'array' THEN sp->'talents' ELSE '[]'::jsonb END) t
    WHERE COALESCE((g->>'is_active')::boolean, true)),
  (SELECT jsonb_agg(jsonb_build_object('n', t->'talent'->'id', 'r', COALESCE(t->'talent_rank', '1'::jsonb),
      's', t->'spell_tooltip'->'spell'->'id', 'nm', COALESCE(t->'talent'->'name', t->'spell_tooltip'->'spell'->'name')))
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(j.sj->'specializations') = 'array' THEN j.sj->'specializations' ELSE '[]'::jsonb END) sp,
      jsonb_array_elements(CASE WHEN jsonb_typeof(sp->'talents') = 'array' THEN sp->'talents' ELSE '[]'::jsonb END) t
    WHERE sp->'specialization'->>'id' = j.sj->'active_specialization'->>'id'))`

// ArmorySamples returns the newest armoryAggregateLimit logins' builds and gear, ordered by region and id.
func (s *Store) ArmorySamples(ctx context.Context, source string) ([]ArmorySampleRow, error) {
	switch source {
	case "retail", "mop-classic", "classic-progression", "classic", "sod", "hardcore":
	default:
		return nil, nil
	}
	retail := source == "retail"
	var cut *time.Time
	var found bool
	rows0, err := s.db.Query(ctx, `SELECT last_login_at FROM marketlens_import.character_armory_profiles WHERE source_game=$1
		ORDER BY last_login_at DESC NULLS LAST OFFSET $2 LIMIT 1`, source, armoryAggregateLimit-1)
	if err != nil {
		return nil, err
	}
	for rows0.Next() {
		found = true
		if err := rows0.Scan(&cut); err != nil {
			rows0.Close()
			return nil, err
		}
	}
	rows0.Close()
	cutSQL := ""
	args := []any{source}
	if found {
		if cut == nil {
			cutSQL = " AND p.last_login_at IS NOT NULL"
		} else {
			cutSQL = " AND p.last_login_at >= $2"
			args = append(args, *cut)
		}
	}
	talentSQL := "NULL::text"
	// Only Retail reads the loadouts; the other editions need just the active spec id. Serialising the
	// whole specializations JSON to text costs more than everything else in this query.
	specSQL := "s.specializations::text"
	if !retail {
		specSQL = "CASE WHEN s.specializations IS NOT NULL THEN jsonb_build_object('active_specialization', s.specializations->'active_specialization')::text END"
	}
	if !retail {
		talentSQL = `(SELECT ` + armoryClassicTalentsSQL + ` FROM (SELECT x.specializations_json sj
			FROM marketlens_import.character_armory_snapshots x WHERE x.source_game=p.source_game AND x.region=p.region AND x.character_id=p.character_id
			  AND x.specializations_json IS NOT NULL ORDER BY x.snapshot_at DESC LIMIT 1) j)::text`
	}
	n := len(args)
	q := `SELECT p.region, p.character_id, p.name, p.realm_name, p.race_name, p.faction, p.guild_name, p.class_id, p.level,
			p.last_login_at, p.fetched_at, s.snapshot_at, ` + specSQL + `,
			CASE WHEN NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_gear g WHERE (g.source_game,g.region,g.character_id)=(p.source_game,p.region,p.character_id))
			     THEN s.equipment::text END, ` + talentSQL + `,
			b.active_spec_id, b.active_spec_name, b.hero_tree, b.has_loadout,
			(SELECT json_agg(json_build_array(b.trees[i],b.entries[i],b.ranks[i],b.default_points[i],r.talent_id,r.talent_name,r.spell_id,r.spell_name) ORDER BY i)
			   FROM generate_subscripts(b.trees,1) i LEFT JOIN marketlens_import.armory_talent_refs r ON r.ref_id=b.refs[i])::text,
			(SELECT json_agg(json_build_object('slot',json_build_object('type',g.slot_type),'item',json_build_object('id',g.item_id),
			    'name',v.name,'quality',json_build_object('type',v.quality),'enchantments',cardinality(g.enchants)>0) ORDER BY g.ord)
			   FROM marketlens_import.character_armory_gear g JOIN marketlens_import.armory_item_variants v USING (variant_id)
			   WHERE (g.source_game,g.region,g.character_id)=(p.source_game,p.region,p.character_id))::text
		FROM marketlens_import.character_armory_profiles p JOIN LATERAL (
			SELECT snapshot_at, specializations, equipment FROM marketlens_import.character_armory_slim s
			WHERE s.source_game=p.source_game AND s.region=p.region AND s.character_id=p.character_id
			ORDER BY snapshot_at DESC LIMIT 1) s ON true
		LEFT JOIN marketlens_import.character_armory_builds b
		  ON (b.source_game,b.region,b.character_id,b.snapshot_at)=(p.source_game,p.region,p.character_id,s.snapshot_at)
		WHERE p.source_game=$1` + cutSQL + ` AND (p.region,p.character_id) > ($` + itoa(n+1) + `,$` + itoa(n+2) + `)
		ORDER BY p.region, p.character_id LIMIT 500`
	var out []ArmorySampleRow
	afterRegion, afterID := "", int64(-1)
	for {
		rows, err := s.db.Query(ctx, q, append(append([]any{}, args...), afterRegion, afterID)...)
		if err != nil {
			return nil, err
		}
		got := 0
		for rows.Next() {
			var r ArmorySampleRow
			if err := rows.Scan(&r.Region, &r.CharacterID, &r.Name, &r.Realm, &r.Race, &r.Faction, &r.Guild, &r.ClassID, &r.Level,
				&r.LastLogin, &r.Fetched, &r.SnapshotAt, &r.Specs, &r.Equipment, &r.ClassicTalents,
				&r.ActiveSpecID, &r.ActiveSpecName, &r.HeroTree, &r.HasLoadout, &r.BuildTalents, &r.TypedGear); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, r)
			got++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if got == 0 {
			break
		}
		afterRegion, afterID = out[len(out)-1].Region, out[len(out)-1].CharacterID
	}
	return out, nil
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}
