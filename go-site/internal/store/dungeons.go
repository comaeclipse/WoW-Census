package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// DungeonItem is one journal loot or quest-reward row.
type DungeonItem struct {
	ID      int
	Name    string
	Slot    *string
	Quality *int
	From    *string
}

type DungeonBoss struct {
	Name        string
	NpcID       *int
	Level       *string
	Rare        bool
	Description string
	Loot        []DungeonItem
	KilledBy    int
	Portrait    *string
}

type DungeonQuest struct {
	Name         string
	ID           *int
	Objective    string
	Pickup       *string
	Turnin       *string
	Faction      string
	Requires     *int
	Rewards      []DungeonItem
	RewardChoice bool
	Bosses       []string
}

type DungeonGuide struct {
	Source   *string
	Card     *string
	Detail   *string
	Overview []string
}

type Dungeon struct {
	Name           string
	Slug           string
	Order          int
	Level          string
	Location       string
	Description    string
	Icon           string
	New            bool
	LootIncomplete bool
	Quests         []DungeonQuest
	Bosses         []DungeonBoss
	Trash          []DungeonItem
	Guide          *DungeonGuide
}

type DungeonJournal struct {
	Addon, Author string
	Version       *string
	Uploaders     int
	Dungeons      []Dungeon
}

func (s *Store) tableExists(ctx context.Context, name string) bool {
	var ok bool
	_ = s.db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok)
	return ok
}

// ForeverDungeonJournal is Dungeons.php forever_dungeon_data().
func (s *Store) ForeverDungeonJournal(ctx context.Context) (*DungeonJournal, error) {
	j := &DungeonJournal{Addon: "Dungeon Journal", Author: "Exehn"}
	if !s.tableExists(ctx, "forever_dungeon_journal") {
		return j, nil
	}
	err := s.db.QueryRow(ctx, `SELECT addon, author, version, uploaders FROM forever_dungeon_journal WHERE id = 1`).
		Scan(&j.Addon, &j.Author, &j.Version, &j.Uploaders)
	if err == pgx.ErrNoRows {
		return &DungeonJournal{Addon: "Dungeon Journal", Author: "Exehn"}, nil
	}
	if err != nil {
		return nil, err
	}
	type key struct {
		slug string
		n    int
	}
	bossLoot := map[key][]DungeonItem{}
	trash := map[string][]DungeonItem{}
	rewards := map[key][]DungeonItem{}
	qBosses := map[key][]string{}
	var slug string
	var n int
	rows, err := s.db.Query(ctx, `SELECT dungeon_slug, boss_order, item_id, item_name, slot, quality, drop_from
		FROM forever_dungeon_boss_loot ORDER BY dungeon_slug, boss_order, loot_order`)
	if err != nil {
		return nil, err
	}
	var it DungeonItem
	if _, err := pgx.ForEachRow(rows, []any{&slug, &n, &it.ID, &it.Name, &it.Slot, &it.Quality, &it.From}, func() error {
		bossLoot[key{slug, n}] = append(bossLoot[key{slug, n}], it)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `SELECT dungeon_slug, item_id, item_name, slot, quality, drop_from
		FROM forever_dungeon_trash_loot ORDER BY dungeon_slug, loot_order`)
	if err != nil {
		return nil, err
	}
	if _, err := pgx.ForEachRow(rows, []any{&slug, &it.ID, &it.Name, &it.Slot, &it.Quality, &it.From}, func() error {
		trash[slug] = append(trash[slug], it)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `SELECT dungeon_slug, quest_order, item_id, item_name, quality
		FROM forever_dungeon_quest_rewards ORDER BY dungeon_slug, quest_order, reward_order`)
	if err != nil {
		return nil, err
	}
	var rw DungeonItem
	if _, err := pgx.ForEachRow(rows, []any{&slug, &n, &rw.ID, &rw.Name, &rw.Quality}, func() error {
		rewards[key{slug, n}] = append(rewards[key{slug, n}], rw)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `SELECT dungeon_slug, quest_order, boss_name FROM forever_dungeon_quest_bosses
		ORDER BY dungeon_slug, quest_order, boss_order`)
	if err != nil {
		return nil, err
	}
	var bn string
	if _, err := pgx.ForEachRow(rows, []any{&slug, &n, &bn}, func() error {
		qBosses[key{slug, n}] = append(qBosses[key{slug, n}], bn)
		return nil
	}); err != nil {
		return nil, err
	}
	portraits := map[[2]string]string{}
	if s.tableExists(ctx, "forever_dungeon_boss_portraits") {
		rows, err = s.db.Query(ctx, `SELECT dungeon_slug, boss_name, portrait FROM forever_dungeon_boss_portraits`)
		if err != nil {
			return nil, err
		}
		var p string
		if _, err := pgx.ForEachRow(rows, []any{&slug, &bn, &p}, func() error {
			portraits[[2]string{slug, bn}] = p
			return nil
		}); err != nil {
			return nil, err
		}
	}
	bosses := map[string][]DungeonBoss{}
	rows, err = s.db.Query(ctx, `SELECT dungeon_slug, boss_order, npc_id, name, level, rare, coalesce(description, ''), killed_by
		FROM forever_dungeon_bosses ORDER BY dungeon_slug, boss_order`)
	if err != nil {
		return nil, err
	}
	var b DungeonBoss
	if _, err := pgx.ForEachRow(rows, []any{&slug, &n, &b.NpcID, &b.Name, &b.Level, &b.Rare, &b.Description, &b.KilledBy}, func() error {
		x := b
		x.Loot = bossLoot[key{slug, n}]
		if p, ok := portraits[[2]string{slug, x.Name}]; ok {
			x.Portrait = &p
		}
		bosses[slug] = append(bosses[slug], x)
		return nil
	}); err != nil {
		return nil, err
	}
	quests := map[string][]DungeonQuest{}
	rows, err = s.db.Query(ctx, `SELECT dungeon_slug, quest_order, quest_id, name, coalesce(objective, ''), pickup, turnin,
		coalesce(faction, ''), requires_level, reward_choice FROM forever_dungeon_quests ORDER BY dungeon_slug, quest_order`)
	if err != nil {
		return nil, err
	}
	var q DungeonQuest
	if _, err := pgx.ForEachRow(rows, []any{&slug, &n, &q.ID, &q.Name, &q.Objective, &q.Pickup, &q.Turnin, &q.Faction, &q.Requires, &q.RewardChoice}, func() error {
		x := q
		x.Rewards = rewards[key{slug, n}]
		x.Bosses = qBosses[key{slug, n}]
		quests[slug] = append(quests[slug], x)
		return nil
	}); err != nil {
		return nil, err
	}
	guides := map[string]*DungeonGuide{}
	if s.tableExists(ctx, "forever_dungeon_guides") {
		rows, err = s.db.Query(ctx, `SELECT dungeon_slug, source_url, card_art, detail_art FROM forever_dungeon_guides`)
		if err != nil {
			return nil, err
		}
		var g DungeonGuide
		if _, err := pgx.ForEachRow(rows, []any{&slug, &g.Source, &g.Card, &g.Detail}, func() error {
			x := g
			guides[slug] = &x
			return nil
		}); err != nil {
			return nil, err
		}
		rows, err = s.db.Query(ctx, `SELECT dungeon_slug, body FROM forever_dungeon_guide_paragraphs ORDER BY dungeon_slug, para_order`)
		if err != nil {
			return nil, err
		}
		var body string
		if _, err := pgx.ForEachRow(rows, []any{&slug, &body}, func() error {
			if g := guides[slug]; g != nil {
				g.Overview = append(g.Overview, body)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	rows, err = s.db.Query(ctx, `SELECT slug, name, sort_order, coalesce(level_range, ''), coalesce(location, ''), coalesce(description, ''),
		coalesce(icon, ''), is_new, loot_incomplete FROM forever_dungeons ORDER BY sort_order, slug`)
	if err != nil {
		return nil, err
	}
	var d Dungeon
	if _, err := pgx.ForEachRow(rows, []any{&d.Slug, &d.Name, &d.Order, &d.Level, &d.Location, &d.Description, &d.Icon, &d.New, &d.LootIncomplete}, func() error {
		x := d
		x.Quests = quests[x.Slug]
		x.Bosses = bosses[x.Slug]
		x.Trash = trash[x.Slug]
		x.Guide = guides[x.Slug]
		j.Dungeons = append(j.Dungeons, x)
		return nil
	}); err != nil {
		return nil, err
	}
	return j, nil
}
