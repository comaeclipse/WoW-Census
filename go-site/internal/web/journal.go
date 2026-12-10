package web

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// The Dungeon Journal (Dungeons.php forever_dungeon_data, forever_dungeons, forever_npcs, forever_dungeon_item_sources),
// shared by the dungeon, NPC and item pages. Rebuilt at most every 10 minutes.

const dungeonSource = "forever"

type npcEntry struct {
	boss    store.DungeonBoss
	dungeon *store.Dungeon
	n       int
}

type journalIndex struct {
	j           *store.DungeonJournal
	bySlug      map[string]*store.Dungeon
	npcs        map[string]npcEntry
	npcOrder    []string
	npcByID     map[int64]string
	itemSources map[int][]dungeonSrc
}

var journalMemo struct {
	sync.Mutex
	at time.Time
	ix *journalIndex
}

func (s *Server) journal(ctx context.Context) (*journalIndex, error) {
	journalMemo.Lock()
	defer journalMemo.Unlock()
	if journalMemo.ix != nil && time.Since(journalMemo.at) < 10*time.Minute {
		return journalMemo.ix, nil
	}
	j, err := s.store.ForeverDungeonJournal(ctx)
	if err != nil {
		return nil, err
	}
	ix := &journalIndex{j: j, bySlug: map[string]*store.Dungeon{}, npcs: map[string]npcEntry{}, npcByID: map[int64]string{}, itemSources: map[int][]dungeonSrc{}}
	for i := range j.Dungeons {
		d := &j.Dungeons[i]
		ix.bySlug[d.Slug] = d
		for bi, b := range d.Bosses {
			slug := npcSlug(b.Name)
			if _, ok := ix.npcs[slug]; !ok {
				ix.npcs[slug] = npcEntry{boss: b, dungeon: d, n: bi + 1}
				ix.npcOrder = append(ix.npcOrder, slug)
			}
		}
	}
	for _, slug := range ix.npcOrder {
		if id := ix.npcs[slug].boss.NpcID; id != nil && *id != 0 {
			ix.npcByID[int64(*id)] = slug
		}
	}
	for i := range j.Dungeons {
		d := &j.Dungeons[i]
		for _, b := range d.Bosses {
			for _, it := range b.Loot {
				ix.itemSources[it.ID] = append(ix.itemSources[it.ID], dungeonSrc{Dungeon: d.Name, Slug: d.Slug, Boss: b.Name, HasBoss: true, Name: it.Name, Quality: it.Quality})
			}
		}
		for _, it := range d.Trash {
			src := dungeonSrc{Dungeon: d.Name, Slug: d.Slug, Name: it.Name, Quality: it.Quality}
			if it.From != nil {
				src.From = *it.From
			}
			ix.itemSources[it.ID] = append(ix.itemSources[it.ID], src)
		}
		for _, q := range d.Quests {
			for _, it := range q.Rewards {
				ix.itemSources[it.ID] = append(ix.itemSources[it.ID], dungeonSrc{Dungeon: d.Name, Slug: d.Slug, Quest: q.Name, Name: it.Name, Quality: it.Quality})
			}
		}
	}
	journalMemo.ix, journalMemo.at = ix, time.Now()
	return ix, nil
}

var reNpcSlug = regexp.MustCompile(`[^a-z0-9]+`)

// npcSlug is forever_npc_slug().
func npcSlug(name string) string {
	return strings.Trim(reNpcSlug.ReplaceAllString(strings.ToLower(strings.ReplaceAll(name, "'", "")), "-"), "-")
}

func npcPath(slug string) string {
	if slug == "" {
		return "/forever/npc/"
	}
	return "/forever/npc/" + slug + "/"
}

func dungeonPath(slug string) string {
	if slug == "" {
		return "/forever/dungeons/"
	}
	return "/forever/dungeons/" + slug + "/"
}
