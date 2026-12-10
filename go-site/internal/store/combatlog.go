package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Combat-log and dungeon-run queries, ported from laragon-php/src/Bestiary.php, Dungeons.php and CombatLogs.php.

type NpcName struct {
	ID   int
	Name string
}

type NpcTotals struct {
	ID, Logs, Deaths int
}

type NpcLevel struct {
	ID, Level, N, Lo, Hi int
	Armor                *int
}

type NpcAbility struct {
	ID, SpellID                int
	Ability                    string
	School                     *int
	Casts, Hits, Crits, Misses int
	Lo, Hi                     *int
	Total                      int64
}

type NpcPlace struct {
	ID    int
	Place string
	N     int
}

type BestiaryRows struct {
	Names     []NpcName
	Totals    []NpcTotals
	Levels    []NpcLevel
	Abilities []NpcAbility
	Places    []NpcPlace
}

func collect[T any](rows pgx.Rows, err error, scan func(pgx.Rows) (T, error)) ([]T, error) {
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// BestiaryRows is forever_bestiary()'s five queries.
func (s *Store) BestiaryRows(ctx context.Context, g string) (*BestiaryRows, error) {
	out := &BestiaryRows{}
	var err error
	rows, qerr := s.db.Query(ctx, `SELECT DISTINCT ON (npc_id) npc_id, name FROM combatlog_npc_names WHERE source_game = $1 ORDER BY npc_id, last_seen DESC`, g)
	if out.Names, err = collect(rows, qerr, func(r pgx.Rows) (NpcName, error) {
		var x NpcName
		return x, r.Scan(&x.ID, &x.Name)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT npc_id, count(DISTINCT file_key)::int, coalesce(sum(deaths), 0)::int FROM combatlog_npc_names WHERE source_game = $1 GROUP BY 1`, g)
	if out.Totals, err = collect(rows, qerr, func(r pgx.Rows) (NpcTotals, error) {
		var x NpcTotals
		return x, r.Scan(&x.ID, &x.Logs, &x.Deaths)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT npc_id, level, coalesce(sum(sightings), 0)::int, coalesce(min(min_hp), 0), coalesce(max(max_hp), 0), max(armor)
		FROM combatlog_npc_levels WHERE source_game = $1 GROUP BY 1, 2 ORDER BY 1, 2`, g)
	if out.Levels, err = collect(rows, qerr, func(r pgx.Rows) (NpcLevel, error) {
		var x NpcLevel
		return x, r.Scan(&x.ID, &x.Level, &x.N, &x.Lo, &x.Hi, &x.Armor)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT npc_id, spell_id, coalesce(max(ability), ''), max(school), coalesce(sum(casts), 0)::int, coalesce(sum(hits), 0)::int,
			coalesce(sum(crits), 0)::int, coalesce(sum(misses), 0)::int, min(min_dmg), max(max_dmg), coalesce(sum(total_dmg), 0)::bigint
		FROM combatlog_npc_abilities WHERE source_game = $1 GROUP BY 1, 2`, g)
	if out.Abilities, err = collect(rows, qerr, func(r pgx.Rows) (NpcAbility, error) {
		var x NpcAbility
		return x, r.Scan(&x.ID, &x.SpellID, &x.Ability, &x.School, &x.Casts, &x.Hits, &x.Crits, &x.Misses, &x.Lo, &x.Hi, &x.Total)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT npc_id, coalesce(max(map_name), 'Map ' || ui_map_id), coalesce(sum(sightings), 0)::int
		FROM combatlog_npc_places WHERE source_game = $1 GROUP BY npc_id, ui_map_id`, g)
	if out.Places, err = collect(rows, qerr, func(r pgx.Rows) (NpcPlace, error) {
		var x NpcPlace
		return x, r.Scan(&x.ID, &x.Place, &x.N)
	}); err != nil {
		return nil, err
	}
	return out, nil
}

type LogsSummary struct {
	Logs        int
	First, Last *time.Time
}

func (s *Store) CombatLogsSummary(ctx context.Context, g string) (LogsSummary, error) {
	var x LogsSummary
	err := s.db.QueryRow(ctx, `SELECT count(*)::int, min(first_event), max(last_event) FROM combatlog_files WHERE source_game = $1`, g).Scan(&x.Logs, &x.First, &x.Last)
	if missingTable(err) {
		return x, nil
	}
	return x, err
}

// SpellIcons is combatlog_spell_icons: spell id => icon.
func (s *Store) SpellIcons(ctx context.Context, g string) (map[int]string, error) {
	out := map[int]string{}
	rows, err := s.db.Query(ctx, `SELECT spell_id, icon FROM combatlog_spell_icons WHERE source_game = $1 AND icon IS NOT NULL`, g)
	if err != nil {
		if missingTable(err) {
			return out, nil
		}
		return nil, err
	}
	var id int
	var icon string
	_, err = pgx.ForEachRow(rows, []any{&id, &icon}, func() error { out[id] = icon; return nil })
	return out, err
}

type ZoneMobs struct {
	Name string
	Mobs int
}

// ZoneMobCounts is bestiary_zone_links()'s query.
func (s *Store) ZoneMobCounts(ctx context.Context, g string) ([]ZoneMobs, error) {
	rows, err := s.db.Query(ctx, `SELECT map_name, count(DISTINCT npc_id)::int AS mobs FROM combatlog_npc_places
		WHERE source_game = $1 AND map_name IS NOT NULL GROUP BY map_name ORDER BY mobs DESC, map_name`, g)
	return collect(rows, err, func(r pgx.Rows) (ZoneMobs, error) {
		var x ZoneMobs
		return x, r.Scan(&x.Name, &x.Mobs)
	})
}

type LootObserved struct {
	Windows int
	Items   map[int]int
	Order   []int
}

// DungeonObserved is forever_dungeon_observed().
func (s *Store) DungeonObserved(ctx context.Context, g string, npcIDs []int64) (map[int64]*LootObserved, error) {
	out := map[int64]*LootObserved{}
	if len(npcIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT source_id, count(*)::int FROM addon_loot_sources WHERE source_game = $1 AND kind = 'npc' AND source_id = ANY($2) GROUP BY 1`, g, npcIDs)
	if err != nil {
		if missingTable(err) {
			return out, nil
		}
		return nil, err
	}
	var id int64
	var n int
	if _, err = pgx.ForEachRow(rows, []any{&id, &n}, func() error { out[id] = &LootObserved{Windows: n, Items: map[int]int{}}; return nil }); err != nil || len(out) == 0 {
		return out, err
	}
	rows, err = s.db.Query(ctx, `SELECT s.source_id, i.item_id, count(*)::int FROM addon_loot_sources s JOIN addon_loot_items i ON i.event_key = s.event_key
		WHERE s.source_game = $1 AND s.kind = 'npc' AND s.source_id = ANY($2) GROUP BY 1, 2`, g, npcIDs)
	if err != nil {
		return nil, err
	}
	var item int
	_, err = pgx.ForEachRow(rows, []any{&id, &item, &n}, func() error {
		o := out[id]
		if _, ok := o.Items[item]; !ok {
			o.Order = append(o.Order, item)
		}
		o.Items[item] = n
		return nil
	})
	return out, err
}

type RunItem struct {
	Drops   int
	Name    *string
	Quality *int
}

type BossRuns struct {
	Kills int
	Items map[int]RunItem
	Order []int
}

// DungeonRuns is forever_dungeon_runs().
func (s *Store) DungeonRuns(ctx context.Context, g, dungeon string) (map[string]*BossRuns, error) {
	out := map[string]*BossRuns{}
	rows, err := s.db.Query(ctx, `SELECT coalesce(boss, ''), count(*)::int FROM dungeon_run_kills WHERE source_game = $1 AND dungeon = $2 GROUP BY 1`, g, dungeon)
	if err != nil {
		if missingTable(err) {
			return out, nil
		}
		return nil, err
	}
	var boss string
	var n int
	if _, err = pgx.ForEachRow(rows, []any{&boss, &n}, func() error { out[boss] = &BossRuns{Kills: n, Items: map[int]RunItem{}}; return nil }); err != nil || len(out) == 0 {
		return out, err
	}
	rows, err = s.db.Query(ctx, `SELECT coalesce(k.boss, ''), l.item_id, count(*)::int, max(l.item_name), max(l.quality)::int
		FROM dungeon_run_loot l JOIN dungeon_run_kills k ON k.kill_key = l.kill_key
		WHERE k.source_game = $1 AND k.dungeon = $2 GROUP BY 1, 2`, g, dungeon)
	if err != nil {
		return nil, err
	}
	var item int
	var it RunItem
	_, err = pgx.ForEachRow(rows, []any{&boss, &item, &it.Drops, &it.Name, &it.Quality}, func() error {
		b := out[boss]
		if b == nil {
			b = &BossRuns{Items: map[int]RunItem{}}
			out[boss] = b
		}
		if _, ok := b.Items[item]; !ok {
			b.Order = append(b.Order, item)
		}
		b.Items[item] = it
		return nil
	})
	return out, err
}

type DungeonRun struct {
	RunKey                  string
	StartedAt               int64
	FinalKill               *int64
	Completed               bool
	Deaths, Releases, Trash int
}

type RunKill struct {
	RunKey, Boss string
	T            int64
}

// DungeonRunRows is forever_dungeon_run_profile()'s two queries.
func (s *Store) DungeonRunRows(ctx context.Context, g, dungeon string) ([]DungeonRun, []RunKill, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (group_key) run_key, coalesce(started_at, 0), final_kill, coalesce(completed, false),
			coalesce(deaths, 0), coalesce(releases, 0), coalesce(trash_kills, 0)
		FROM dungeon_runs WHERE source_game = $1 AND dungeon = $2 AND boss_kills > 0
		ORDER BY group_key, boss_kills + trash_kills DESC, last_seen DESC NULLS LAST`, g, dungeon)
	runs, err := collect(rows, err, func(r pgx.Rows) (DungeonRun, error) {
		var x DungeonRun
		return x, r.Scan(&x.RunKey, &x.StartedAt, &x.FinalKill, &x.Completed, &x.Deaths, &x.Releases, &x.Trash)
	})
	if err != nil || len(runs) == 0 {
		return nil, nil, err
	}
	keys := make([]string, len(runs))
	for i, r := range runs {
		keys[i] = r.RunKey
	}
	rows, err = s.db.Query(ctx, `SELECT run_key, coalesce(boss, ''), min(killed_at) FROM dungeon_run_kills WHERE run_key = ANY($1) GROUP BY 1, 2`, keys)
	kills, err := collect(rows, err, func(r pgx.Rows) (RunKill, error) {
		var x RunKill
		return x, r.Scan(&x.RunKey, &x.Boss, &x.T)
	})
	return runs, kills, err
}

type Mechanic struct {
	NpcID, SpellID               int
	Ability                      string
	Starts, Interrupted, Summons int
	Summon                       *string
	GapMs                        int64
	Gaps                         int
	Debuffs, Stack               int
	DebuffMs                     int64
	DebuffN, Volleys, VolleyHits int
}

// DungeonMechanics is forever_dungeon_mechanics()'s query.
func (s *Store) DungeonMechanics(ctx context.Context, g string, npcIDs []int) ([]Mechanic, error) {
	if len(npcIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `SELECT npc_id, spell_id, coalesce(max(ability), ''), coalesce(sum(starts), 0)::int, coalesce(sum(interrupted), 0)::int,
			coalesce(sum(summons), 0)::int, max(summon_name), coalesce(sum(gap_sum_ms), 0)::bigint, coalesce(sum(gap_n), 0)::int, coalesce(sum(debuffs), 0)::int,
			coalesce(max(debuff_max_stack), 0), coalesce(sum(debuff_ms_sum), 0)::bigint, coalesce(sum(debuff_n), 0)::int, coalesce(sum(volleys), 0)::int, coalesce(sum(volley_hits), 0)::int
		FROM combatlog_npc_mechanics WHERE source_game = $1 AND npc_id = ANY($2) GROUP BY 1, 2`, g, npcIDs)
	return collect(rows, err, func(r pgx.Rows) (Mechanic, error) {
		var x Mechanic
		return x, r.Scan(&x.NpcID, &x.SpellID, &x.Ability, &x.Starts, &x.Interrupted, &x.Summons, &x.Summon, &x.GapMs, &x.Gaps, &x.Debuffs, &x.Stack,
			&x.DebuffMs, &x.DebuffN, &x.Volleys, &x.VolleyHits)
	})
}

// RoleGuide is one forever_dungeon_role_guides row (blog.sqlite's forever_dungeon_<type>_guides on the PHP site).
type RoleGuide struct {
	PublishedOn, Title, Excerpt, BodyHTML string
}

func (s *Store) DungeonRoleGuides(ctx context.Context) (map[string]map[string]RoleGuide, error) {
	out := map[string]map[string]RoleGuide{}
	rows, err := s.site.Query(ctx, `SELECT guide_type, dungeon_slug, published_on, title, excerpt, body_html FROM forever_dungeon_role_guides`)
	if err != nil {
		if missingTable(err) {
			return out, nil
		}
		return nil, err
	}
	var t, slug string
	var g RoleGuide
	_, err = pgx.ForEachRow(rows, []any{&t, &slug, &g.PublishedOn, &g.Title, &g.Excerpt, &g.BodyHTML}, func() error {
		if out[t] == nil {
			out[t] = map[string]RoleGuide{}
		}
		out[t][slug] = g
		return nil
	})
	return out, err
}

// ClassSpellRow is a combatlog_class_spells aggregate.
type ClassSpellRow struct {
	ClassFile, Mode string
	SpellID         int
	Name            string
	Periodic        bool
	Events          int64
	Amount          int64
	Crits           int64
	Low, High       int64
	Overheal        int64
	Logs            int
}

// ClassCombatLevels is forever_class_combat()'s available levels.
func (s *Store) ClassCombatLevels(ctx context.Context, g, classFile string) ([]int, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT level FROM combatlog_class_spells WHERE source_game = $1 AND class_file = $2 ORDER BY level`, g, classFile)
	return collect(rows, err, func(r pgx.Rows) (int, error) {
		var x *int
		err := r.Scan(&x)
		if x == nil {
			return 0, err
		}
		return *x, err
	})
}

func (s *Store) ClassCombatRows(ctx context.Context, g, classFile, mode string, level int) ([]ClassSpellRow, int, error) {
	rows, err := s.db.Query(ctx, `SELECT spell_id, coalesce(name, ''), coalesce(periodic, false), sum(events)::bigint, sum(amount)::bigint,
			sum(crits)::bigint, coalesce(min(low), 0)::bigint, coalesce(max(high), 0)::bigint, coalesce(sum(overheal), 0)::bigint
		FROM combatlog_class_spells WHERE source_game = $1 AND class_file = $2 AND mode = $3 AND ($4 = 0 OR level = $4)
		GROUP BY spell_id, name, periodic ORDER BY sum(amount) DESC, name, spell_id, periodic`, g, classFile, mode, level)
	out, err := collect(rows, err, func(r pgx.Rows) (ClassSpellRow, error) {
		var x ClassSpellRow
		return x, r.Scan(&x.SpellID, &x.Name, &x.Periodic, &x.Events, &x.Amount, &x.Crits, &x.Low, &x.High, &x.Overheal)
	})
	if err != nil {
		return nil, 0, err
	}
	var logs int
	err = s.db.QueryRow(ctx, `SELECT count(DISTINCT file_key)::int FROM combatlog_class_spells
		WHERE source_game = $1 AND class_file = $2 AND mode = $3 AND ($4 = 0 OR level = $4)`, g, classFile, mode, level).Scan(&logs)
	return out, logs, err
}

// SpellPlayerRows is forever_spell_html()'s player query.
func (s *Store) SpellPlayerRows(ctx context.Context, g string, id int64) ([]ClassSpellRow, error) {
	rows, err := s.db.Query(ctx, `SELECT class_file, mode, coalesce(max(name), ''), coalesce(periodic, false), sum(events)::bigint, sum(amount)::bigint,
			sum(crits)::bigint, coalesce(min(low), 0)::bigint, coalesce(max(high), 0)::bigint, coalesce(sum(overheal), 0)::bigint, count(DISTINCT file_key)::int
		FROM combatlog_class_spells WHERE source_game = $1 AND spell_id = $2
		GROUP BY class_file, mode, periodic ORDER BY mode, class_file, periodic`, g, id)
	return collect(rows, err, func(r pgx.Rows) (ClassSpellRow, error) {
		var x ClassSpellRow
		return x, r.Scan(&x.ClassFile, &x.Mode, &x.Name, &x.Periodic, &x.Events, &x.Amount, &x.Crits, &x.Low, &x.High, &x.Overheal, &x.Logs)
	})
}

type SpellNpcRow struct {
	NpcID                      *int
	Ability                    *string
	School                     *int
	Logs                       int
	Casts, Hits, Crits, Misses int
	Lo, Hi                     *int
	Total                      int64
	Name, Places               *string
	Measured                   bool
}

// SpellNpcRows is forever_spell_html()'s NPC query: the summary row (npc_id null) first.
func (s *Store) SpellNpcRows(ctx context.Context, g string, id int64) ([]SpellNpcRow, error) {
	rows, err := s.db.Query(ctx, `WITH observations AS (
			SELECT npc_id, max(ability) AS ability, bit_or(school) AS school, count(DISTINCT file_key) AS logs,
				sum(casts) AS casts, sum(hits) AS hits, sum(crits) AS crits, sum(misses) AS misses,
				min(min_dmg) AS lo, max(max_dmg) AS hi, sum(total_dmg)::bigint AS total
			FROM combatlog_npc_abilities WHERE source_game = $1 AND spell_id = $2
			GROUP BY GROUPING SETS ((), (npc_id)) HAVING count(*) > 0
		)
		SELECT o.npc_id, o.ability, o.school, o.logs::int, coalesce(o.casts, 0)::int, coalesce(o.hits, 0)::int, coalesce(o.crits, 0)::int, coalesce(o.misses, 0)::int,
			o.lo, o.hi, coalesce(o.total, 0), n.name, p.places, EXISTS (
			SELECT 1 FROM combatlog_npc_levels l WHERE l.source_game = $1 AND l.npc_id = o.npc_id
		) AS measured
		FROM observations o
		LEFT JOIN LATERAL (
			SELECT name FROM combatlog_npc_names
			WHERE source_game = $1 AND npc_id = o.npc_id ORDER BY last_seen DESC, file_key LIMIT 1
		) n ON true
		LEFT JOIN LATERAL (
			SELECT string_agg(DISTINCT map_name, ', ' ORDER BY map_name) AS places
			FROM combatlog_npc_places WHERE source_game = $1 AND npc_id = o.npc_id
		) p ON true
		ORDER BY o.npc_id IS NOT NULL, o.total DESC, o.casts DESC, n.name, o.npc_id`, g, id)
	return collect(rows, err, func(r pgx.Rows) (SpellNpcRow, error) {
		var x SpellNpcRow
		return x, r.Scan(&x.NpcID, &x.Ability, &x.School, &x.Logs, &x.Casts, &x.Hits, &x.Crits, &x.Misses, &x.Lo, &x.Hi, &x.Total, &x.Name, &x.Places, &x.Measured)
	})
}

// CombatLogsModel holds forever_combat_logs_model()'s query results.
type CLFile struct {
	First  string `json:"first"`
	Last   string `json:"last"`
	Events int64  `json:"events"`
	Npcs   int    `json:"npcs"`
}

type CLSpell struct {
	Class, Mode      string
	SpellID          int
	Name             string
	Events, Amount   int64
	Crits, Low, High int64
}

type CLKill struct {
	Name   string
	Deaths int64
	Level  *int
}

type CLHit struct {
	Mob, Ability string
	SpellID      int
	School       *int
	Hits, Max    int64
}

type CLZone struct {
	Name      string
	Npcs      int
	Sightings int64
}

type CLLevel struct{ Level, N int }

type CLTotals struct {
	Npcs, NpcSpells, WithHp, WithArmor, MobLevels, Attackers int
	Kills, MobHits, MobDamage                                int64
}

type CombatLogsData struct {
	Files  []CLFile
	Spells []CLSpell
	Kills  []CLKill
	Hits   []CLHit
	Zones  []CLZone
	Levels []CLLevel
	Totals CLTotals
}

func (s *Store) CombatLogs(ctx context.Context, g string) (*CombatLogsData, error) {
	out := &CombatLogsData{}
	var err error
	rows, qerr := s.db.Query(ctx, `SELECT (first_event AT TIME ZONE 'UTC')::text || '+00', (last_event AT TIME ZONE 'UTC')::text || '+00', coalesce(events, 0)::bigint, coalesce(npcs, 0)::int
		FROM combatlog_files WHERE source_game = $1 ORDER BY first_event`, g)
	if out.Files, err = collect(rows, qerr, func(r pgx.Rows) (CLFile, error) {
		var x CLFile
		return x, r.Scan(&x.First, &x.Last, &x.Events, &x.Npcs)
	}); err != nil || len(out.Files) == 0 {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT class_file, mode, spell_id, coalesce(name, ''), sum(events)::bigint, sum(amount)::bigint, sum(crits)::bigint,
			coalesce(min(low), 0)::bigint, coalesce(max(high), 0)::bigint FROM combatlog_class_spells WHERE source_game = $1
		GROUP BY class_file, mode, spell_id, name ORDER BY sum(amount) DESC, name`, g)
	if out.Spells, err = collect(rows, qerr, func(r pgx.Rows) (CLSpell, error) {
		var x CLSpell
		return x, r.Scan(&x.Class, &x.Mode, &x.SpellID, &x.Name, &x.Events, &x.Amount, &x.Crits, &x.Low, &x.High)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT max(n.name), sum(n.deaths)::bigint,
			(SELECT max(l.level) FROM combatlog_npc_levels l WHERE l.source_game = n.source_game AND l.npc_id = n.npc_id)::int
		FROM combatlog_npc_names n WHERE n.source_game = $1 GROUP BY n.source_game, n.npc_id HAVING sum(n.deaths) > 0
		ORDER BY sum(n.deaths) DESC, max(n.name) LIMIT 10`, g)
	if out.Kills, err = collect(rows, qerr, func(r pgx.Rows) (CLKill, error) {
		var x CLKill
		return x, r.Scan(&x.Name, &x.Deaths, &x.Level)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT n.name, coalesce(max(a.ability), ''), a.spell_id, bit_or(a.school), sum(a.hits)::bigint, coalesce(max(a.max_dmg), 0)::bigint
		FROM combatlog_npc_abilities a
		JOIN (SELECT DISTINCT ON (npc_id) npc_id, name FROM combatlog_npc_names WHERE source_game = $1 ORDER BY npc_id, last_seen DESC) n USING (npc_id)
		WHERE a.source_game = $1 AND a.hits > 0 GROUP BY n.name, a.spell_id ORDER BY max(a.max_dmg) DESC NULLS LAST, n.name LIMIT 10`, g)
	if out.Hits, err = collect(rows, qerr, func(r pgx.Rows) (CLHit, error) {
		var x CLHit
		return x, r.Scan(&x.Mob, &x.Ability, &x.SpellID, &x.School, &x.Hits, &x.Max)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT map_name, count(DISTINCT npc_id)::int, sum(sightings)::bigint FROM combatlog_npc_places
		WHERE source_game = $1 AND map_name IS NOT NULL GROUP BY map_name ORDER BY sum(sightings) DESC, map_name`, g)
	if out.Zones, err = collect(rows, qerr, func(r pgx.Rows) (CLZone, error) {
		var x CLZone
		return x, r.Scan(&x.Name, &x.Npcs, &x.Sightings)
	}); err != nil {
		return nil, err
	}
	rows, qerr = s.db.Query(ctx, `SELECT level, count(DISTINCT npc_id)::int FROM combatlog_npc_levels WHERE source_game = $1 GROUP BY level ORDER BY level`, g)
	if out.Levels, err = collect(rows, qerr, func(r pgx.Rows) (CLLevel, error) {
		var x CLLevel
		return x, r.Scan(&x.Level, &x.N)
	}); err != nil {
		return nil, err
	}
	t := &out.Totals
	err = s.db.QueryRow(ctx, `SELECT (SELECT count(DISTINCT npc_id) FROM combatlog_npc_names WHERE source_game = $1)::int,
		(SELECT coalesce(sum(deaths), 0) FROM combatlog_npc_names WHERE source_game = $1)::bigint,
		(SELECT count(DISTINCT spell_id) FROM combatlog_npc_abilities WHERE source_game = $1 AND spell_id <> 0)::int,
		(SELECT count(DISTINCT npc_id) FROM combatlog_npc_levels WHERE source_game = $1 AND max_hp > 0)::int,
		(SELECT count(DISTINCT npc_id) FROM combatlog_npc_levels WHERE source_game = $1 AND armor IS NOT NULL)::int,
		(SELECT count(DISTINCT (npc_id, level)) FROM combatlog_npc_levels WHERE source_game = $1)::int,
		(SELECT count(DISTINCT npc_id) FROM combatlog_npc_abilities WHERE source_game = $1 AND hits > 0)::int,
		(SELECT coalesce(sum(hits), 0) FROM combatlog_npc_abilities WHERE source_game = $1)::bigint,
		(SELECT coalesce(sum(total_dmg), 0) FROM combatlog_npc_abilities WHERE source_game = $1)::bigint`, g).
		Scan(&t.Npcs, &t.Kills, &t.NpcSpells, &t.WithHp, &t.WithArmor, &t.MobLevels, &t.Attackers, &t.MobHits, &t.MobDamage)
	return out, err
}
