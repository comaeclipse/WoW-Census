package store

import (
	"context"
	"time"
)

// AuctionGame is one collection of Data.php api_games(): auction items and/or population samples.
type AuctionGame struct {
	Game       string
	SourceGame string // datasets.source_game for realm: collections, else the game itself
	UpdatedAt  string // newest items.updated_at, "" without items
	HasItems   bool
}

// AuctionGames lists collections as api_games() orders them: item collections by game (C collation), then population-only ones.
func (s *Store) AuctionGames(ctx context.Context) ([]AuctionGame, error) {
	source := map[string]string{}
	rows, err := s.db.Query(ctx, `SELECT game, coalesce(source_game,'') FROM marketlens_import.datasets`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var g, sg string
		if err := rows.Scan(&g, &sg); err != nil {
			rows.Close()
			return nil, err
		}
		source[g] = sg
	}
	rows.Close()
	var out []AuctionGame
	seen := map[string]bool{}
	rows, err = s.db.Query(ctx, `SELECT game, updated_at FROM wc.serve_item_game ORDER BY game COLLATE "C"`)
	if err != nil && !missingTable(err) {
		return nil, err
	}
	if err == nil {
		for rows.Next() {
			var a AuctionGame
			if err := rows.Scan(&a.Game, &a.UpdatedAt); err != nil {
				rows.Close()
				return nil, err
			}
			a.HasItems = true
			seen[a.Game] = true
			out = append(out, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		rows, err = s.db.Query(ctx, `WITH RECURSIVE g(game) AS (
			SELECT MIN(game) FROM marketlens_import.items
			UNION ALL SELECT (SELECT MIN(i.game) FROM marketlens_import.items i WHERE i.game > g.game) FROM g WHERE g.game IS NOT NULL)
		SELECT g.game, coalesce((SELECT MAX(i.updated_at) FROM marketlens_import.items i WHERE i.game = g.game), '')
		FROM g WHERE g.game IS NOT NULL ORDER BY g.game COLLATE "C"`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a AuctionGame
			if err := rows.Scan(&a.Game, &a.UpdatedAt); err != nil {
				rows.Close()
				return nil, err
			}
			a.HasItems = true
			seen[a.Game] = true
			out = append(out, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	rows, err = s.db.Query(ctx, `SELECT game FROM marketlens_import.pop_samples GROUP BY game ORDER BY game COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			rows.Close()
			return nil, err
		}
		if !seen[g] {
			out = append(out, AuctionGame{Game: g})
		}
	}
	rows.Close()
	for i := range out {
		if len(out[i].Game) > 6 && out[i].Game[:6] == "realm:" {
			out[i].SourceGame = source[out[i].Game]
		} else {
			out[i].SourceGame = out[i].Game
		}
	}
	return out, nil
}

// AuctionItem is one items row of a collection.
type AuctionItem struct {
	ID      int64
	Name    string
	Mv, Asp int64
	Q       int64
	Pq      *int64
	Cat     string
	Src     string
	Crafter string
}

// AuctionItems is api_items(): a collection's rows by quantity, then insertion order.
func (s *Store) AuctionItems(ctx context.Context, game string) ([]AuctionItem, error) {
	rows, err := s.db.Query(ctx, `SELECT id, coalesce(name,''), coalesce(mv,0), coalesce(asp,0), coalesce(q,0), pq, coalesce(cat,''), coalesce(src,''), coalesce(crafter,'')
		FROM marketlens_import.items WHERE game = $1 ORDER BY q DESC NULLS LAST, seq`, game)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuctionItem
	for rows.Next() {
		var it AuctionItem
		if err := rows.Scan(&it.ID, &it.Name, &it.Mv, &it.Asp, &it.Q, &it.Pq, &it.Cat, &it.Src, &it.Crafter); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// CollectionAliases is Data.php collection_aliases() from census_aliases.
func (s *Store) CollectionAliases(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.Query(ctx, `SELECT old_game, alias FROM wc.collection_alias ORDER BY old_game`)
	if err != nil {
		if missingTable(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out[a] = b
	}
	return out, rows.Err()
}

// SavedItemNames is one en_US name per item. Until wc.item_name_publish(),
// this is the existing snapshot query, so coverage does not change while the
// dictionary is incomplete. After publication it is wc_serve.item_name and
// does not read local_auction_snapshots.
func (s *Store) SavedItemNames(ctx context.Context, source string) (map[int64]string, error) {
	pub, err := s.itemNamesPublished(ctx)
	if err != nil {
		return nil, err
	}
	if !pub {
		return s.savedItemNamesFromSnapshots(ctx, source)
	}
	out := map[int64]string{}
	rows, err := s.db.Query(ctx, `SELECT item_id, name FROM wc_serve.item_name
		WHERE source_game = $1 AND locale = 'en_US'`, source)
	if err != nil {
		if missingTable(err) {
			return s.savedItemNamesFromSnapshots(ctx, source)
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n string
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// savedItemNamesFromSnapshots is the pre-publication page query.
func (s *Store) savedItemNamesFromSnapshots(ctx context.Context, source string) (map[int64]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (item_id) item_id, name FROM marketlens_import.local_auction_snapshots
		WHERE source_game = $1 AND name != '' AND name NOT ILIKE 'item:%' ORDER BY item_id, game COLLATE "C", captured_at DESC`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var n string
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// RegionRealmGames lists datasets of region-labelled collections (game, source_game), for Census.php shared_realm_names().
func (s *Store) RegionRealmGames(ctx context.Context) ([][2]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT game, coalesce(source_game,'') FROM marketlens_import.datasets WHERE game ~ '^realm:(us|eu|kr|tw|cn):'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out = append(out, [2]string{a, b})
	}
	return out, rows.Err()
}

// ForeverProfProfile and ForeverProfTrade are the rows Professions.php armory_profession_census() reads.
type ForeverProfProfile struct {
	Key        string // region:character_id
	ClassName  string
	Level      int
	SnapshotAt time.Time
}

type ForeverProfTrade struct {
	Key, Kind, Name string
	Skill, MaxSkill int
	Recipes         int
}

func (s *Store) ForeverProfessionRows(ctx context.Context) ([]ForeverProfProfile, []ForeverProfTrade, error) {
	var through *time.Time
	if err := s.db.QueryRow(ctx, `SELECT max(snapshot_at) FROM marketlens_import.forever_armory_snapshots WHERE professions_json IS NOT NULL`).Scan(&through); err != nil {
		return nil, nil, err
	}
	if through == nil {
		return nil, nil, nil
	}
	rows, err := s.db.Query(ctx, `WITH latest AS (
			SELECT DISTINCT ON (region,character_id) region,character_id,snapshot_at
			FROM marketlens_import.forever_armory_snapshots WHERE professions_json IS NOT NULL AND snapshot_at<=$1 ORDER BY region,character_id,snapshot_at DESC)
		SELECT p.region||':'||p.character_id, coalesce(p.class_name,''), coalesce(p.level,0)::int, l.snapshot_at
		FROM latest l JOIN marketlens_import.forever_armory_profiles p USING(region,character_id)`, *through)
	if err != nil {
		return nil, nil, err
	}
	var profiles []ForeverProfProfile
	for rows.Next() {
		var p ForeverProfProfile
		if err := rows.Scan(&p.Key, &p.ClassName, &p.Level, &p.SnapshotAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		profiles = append(profiles, p)
	}
	rows.Close()
	rows, err = s.db.Query(ctx, `WITH latest AS (
			SELECT DISTINCT ON (region,character_id) region,character_id,snapshot_at,professions_json
			FROM marketlens_import.forever_armory_snapshots WHERE professions_json IS NOT NULL AND snapshot_at<=$1 ORDER BY region,character_id,snapshot_at DESC), expanded AS (
			SELECT l.region,l.character_id,x.kind,x.prof
			FROM latest l CROSS JOIN LATERAL (
				SELECT 'primary' kind,j prof FROM jsonb_array_elements(COALESCE(l.professions_json->'primaries','[]'::jsonb)) j
				UNION ALL SELECT 'secondary',j FROM jsonb_array_elements(COALESCE(l.professions_json->'secondaries','[]'::jsonb)) j) x)
		SELECT region||':'||character_id,kind,
			COALESCE(prof->'profession'->>'name',prof->'tiers'->0->'tier'->>'name') name,
			COALESCE((prof->'tiers'->0->>'skill_points')::int,0) skill,
			COALESCE((prof->'tiers'->0->>'max_skill_points')::int,0) max_skill,
			jsonb_array_length(COALESCE(prof->'tiers'->0->'known_recipes','[]'::jsonb)) recipes
		FROM expanded WHERE COALESCE(prof->'profession'->>'name',prof->'tiers'->0->'tier'->>'name') IS NOT NULL`, *through)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var trades []ForeverProfTrade
	for rows.Next() {
		var t ForeverProfTrade
		if err := rows.Scan(&t.Key, &t.Kind, &t.Name, &t.Skill, &t.MaxSkill, &t.Recipes); err != nil {
			return nil, nil, err
		}
		trades = append(trades, t)
	}
	return profiles, trades, rows.Err()
}

// ArmoryProfCensus is what Professions.php retail_armory_profession_census() reads for one edition.
type ArmoryProfCensus struct {
	N             int
	ToAt          *time.Time
	PrimaryCounts map[int]int
	Trades        []ArmoryProfTrade
	Combos        []ArmoryProfCombo
	Classes       []ArmoryProfCombo // class name, count
	ClassTrades   []ArmoryProfClassTrade
}

type ArmoryProfTrade struct {
	Kind, Profession string
	N                int
	SkillSum         float64
	Median, Top      int
	Recipes, Maxed   int
}

type ArmoryProfCombo struct {
	Name string
	N    int
}

type ArmoryProfClassTrade struct {
	Class, Profession string
	N                 int
}

func (s *Store) ArmoryProfessionCensus(ctx context.Context, source string) (*ArmoryProfCensus, error) {
	chars := `marketlens_import.character_armory_profession_chars c JOIN marketlens_import.character_armory_profiles p
		ON p.source_game = c.source_game AND p.region = c.region AND p.character_id = c.character_id
		WHERE c.source_game = $1`
	trades := `marketlens_import.character_armory_professions t JOIN marketlens_import.character_armory_profession_chars c
		ON c.source_game = t.source_game AND c.region = t.region AND c.character_id = t.character_id
		JOIN marketlens_import.character_armory_profiles p ON p.source_game = c.source_game AND p.region = c.region AND p.character_id = c.character_id
		WHERE t.source_game = $1`
	out := &ArmoryProfCensus{PrimaryCounts: map[int]int{}}
	if err := s.db.QueryRow(ctx, `SELECT count(*), max(c.snapshot_at) FROM `+chars, source).Scan(&out.N, &out.ToAt); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT COALESCE(p.class_name, '') class_name, count(*) n FROM `+chars+` GROUP BY 1 ORDER BY 2 DESC, 1`, source)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c ArmoryProfCombo
		if err := rows.Scan(&c.Name, &c.N); err != nil {
			rows.Close()
			return nil, err
		}
		out.Classes = append(out.Classes, c)
	}
	rows.Close()
	rows, err = s.db.Query(ctx, `SELECT t.kind, t.profession, count(*) n, sum(t.skill)::float8 skill_sum,
			percentile_disc(0.5) WITHIN GROUP (ORDER BY t.skill)::int median, max(t.skill)::int top, sum(t.known_recipes)::int recipes,
			count(*) FILTER (WHERE t.max_skill > 0 AND t.skill >= t.max_skill) maxed
		FROM `+trades+` GROUP BY t.kind, t.profession ORDER BY 3 DESC, 2`, source)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t ArmoryProfTrade
		if err := rows.Scan(&t.Kind, &t.Profession, &t.N, &t.SkillSum, &t.Median, &t.Top, &t.Recipes, &t.Maxed); err != nil {
			rows.Close()
			return nil, err
		}
		out.Trades = append(out.Trades, t)
	}
	rows.Close()
	rows, err = s.db.Query(ctx, `SELECT least(k, 2)::int k, count(*) n FROM (
			SELECT c.character_id, (SELECT count(*) FROM marketlens_import.character_armory_professions t
				WHERE t.source_game = c.source_game AND t.region = c.region AND t.character_id = c.character_id AND t.kind = 'primary') k
			FROM `+chars+`) x GROUP BY 1`, source)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, err
		}
		out.PrimaryCounts[k] = n
	}
	rows.Close()
	rows, err = s.db.Query(ctx, `SELECT combo, count(*) n FROM (
			SELECT string_agg(t.profession, ' + ' ORDER BY t.profession COLLATE "C") combo
			FROM `+trades+` AND t.kind = 'primary' GROUP BY t.region, t.character_id) x
		GROUP BY combo ORDER BY 2 DESC, 1 LIMIT 10`, source)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c ArmoryProfCombo
		if err := rows.Scan(&c.Name, &c.N); err != nil {
			rows.Close()
			return nil, err
		}
		out.Combos = append(out.Combos, c)
	}
	rows.Close()
	rows, err = s.db.Query(ctx, `SELECT COALESCE(p.class_name, '') class_name, t.profession, count(*) n
		FROM `+trades+` AND t.kind = 'primary' GROUP BY 1, 2 ORDER BY 1, 3 DESC, 2`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ArmoryProfClassTrade
		if err := rows.Scan(&c.Class, &c.Profession, &c.N); err != nil {
			return nil, err
		}
		out.ClassTrades = append(out.ClassTrades, c)
	}
	return out, rows.Err()
}
