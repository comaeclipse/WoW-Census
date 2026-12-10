package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Facet is one (realm, faction, race, class) cell of an edition's census, with the characters
// seen in it overall, in the last 7 days and in the last 24 hours.
type Facet struct {
	Region, Realm, Faction, Race, Class string
	N, Week, Day                        int64
}

func (s *Store) Facets(ctx context.Context, edition string) ([]Facet, error) {
	rows, err := s.site.Query(ctx, `SELECT coalesce(region,''), coalesce(realm,''), coalesce(faction,''), coalesce(race,''),
			coalesce(class,''), count(*), count(*) FILTER (WHERE last_seen > now() - interval '7 days'),
			count(*) FILTER (WHERE last_seen > now() - interval '1 day')
		FROM characters WHERE source_game = $1 GROUP BY 1, 2, 3, 4, 5`, edition)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Facet, error) {
		var f Facet
		err := r.Scan(&f.Region, &f.Realm, &f.Faction, &f.Race, &f.Class, &f.N, &f.Week, &f.Day)
		return f, err
	})
}

// DayCount is one UTC day of an edition's activity: characters last seen that day and characters
// first seen that day.
type DayCount struct {
	Edition string
	Day     time.Time
	Seen    int64
	New     int64
}

// Days returns per-day activity for every edition (edition = "") or one, oldest first.
func (s *Store) Days(ctx context.Context, edition string) ([]DayCount, error) {
	rows, err := s.site.Query(ctx, `WITH seen AS (
			SELECT source_game, (last_seen AT TIME ZONE 'UTC')::date d, count(*) n FROM characters
			WHERE last_seen IS NOT NULL AND ($1 = '' OR source_game = $1) GROUP BY 1, 2),
		firsts AS (
			SELECT source_game, (first_seen AT TIME ZONE 'UTC')::date d, count(*) n FROM characters
			WHERE first_seen IS NOT NULL AND ($1 = '' OR source_game = $1) GROUP BY 1, 2)
		SELECT coalesce(s.source_game, f.source_game), coalesce(s.d, f.d), coalesce(s.n, 0), coalesce(f.n, 0)
		FROM seen s FULL JOIN firsts f ON f.source_game = s.source_game AND f.d = s.d ORDER BY 1, 2`, edition)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DayCount, error) {
		var d DayCount
		err := r.Scan(&d.Edition, &d.Day, &d.Seen, &d.New)
		return d, err
	})
}

type NewsPost struct {
	ID          int
	Posted      time.Time
	Title, Body string
	Thumb       *string
}

func (s *Store) News(ctx context.Context, limit int) ([]NewsPost, error) {
	rows, err := s.site.Query(ctx, `SELECT id, posted, title, body, thumb FROM news_posts ORDER BY posted DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (NewsPost, error) {
		var p NewsPost
		err := r.Scan(&p.ID, &p.Posted, &p.Title, &p.Body, &p.Thumb)
		return p, err
	})
}

type Poll struct {
	ID, Question string
	Options      [][2]string // key, label
}

func (s *Store) CurrentPoll(ctx context.Context) (Poll, error) {
	var p Poll
	err := s.site.QueryRow(ctx, `SELECT id, question FROM polls WHERE current LIMIT 1`).Scan(&p.ID, &p.Question)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	} else if err != nil {
		return p, err
	}
	rows, err := s.site.Query(ctx, `SELECT key, label FROM poll_options WHERE poll_id = $1 ORDER BY sort`, p.ID)
	if err != nil {
		return p, err
	}
	p.Options, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var o [2]string
		err := r.Scan(&o[0], &o[1])
		return o, err
	})
	return p, err
}

// HouseItem is an item's latest listing summary in one auction house, with the quantity of the
// scan before it (PrevQty nil when there is none).
type HouseItem struct {
	ItemID            int64
	Name, Category    string
	UnitPrice, Listed int64
	Quantity          int64
	PrevQty           *int64
	UpdatedAt         *time.Time
}

func (s *Store) HouseItems(ctx context.Context, house string) ([]HouseItem, error) {
	rows, err := s.site.Query(ctx, `SELECT i.item_id, coalesce(i.name, 'Item ' || i.item_id), coalesce(nullif(i.category, ''), 'uncategorized'),
			coalesce(i.unit_price, 0), coalesce(i.listed_value, 0), coalesce(i.quantity, 0),
			(SELECT h.quantity FROM price_history h WHERE h.game = i.game AND h.item_id = i.item_id
			   AND h.day < (i.updated_at AT TIME ZONE 'UTC')::date ORDER BY h.day DESC LIMIT 1),
			i.updated_at
		FROM items i WHERE i.game = $1 AND coalesce(i.quantity, 0) > 0`, house)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HouseItem, error) {
		var it HouseItem
		err := r.Scan(&it.ItemID, &it.Name, &it.Category, &it.UnitPrice, &it.Listed, &it.Quantity, &it.PrevQty, &it.UpdatedAt)
		return it, err
	})
}

// PollOption is one answer of the current poll with its vote count.
type PollOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Votes int64  `json:"votes"`
}

// PollTally is what /poll returns: the question, each answer's votes and this visitor's own vote.
type PollTally struct {
	ID       string       `json:"id"`
	Question string       `json:"question"`
	Options  []PollOption `json:"options"`
	Total    int64        `json:"total"`
	Voted    *string      `json:"voted"`
}

// ErrBadOption is returned by Vote for an answer the current poll does not have.
var ErrBadOption = errors.New("unknown poll option")

// Vote records voter's answer to the current poll (a repeat vote is ignored) when option is not
// empty, then returns the tally.
func (s *Store) Vote(ctx context.Context, voter, option string) (PollTally, error) {
	p, err := s.CurrentPoll(ctx)
	if err != nil || p.ID == "" {
		return PollTally{}, err
	}
	t := PollTally{ID: p.ID, Question: p.Question}
	if option != "" {
		ok := false
		for _, o := range p.Options {
			ok = ok || o[0] == option
		}
		if !ok {
			return t, ErrBadOption
		}
		if _, err := s.site.Exec(ctx, `INSERT INTO poll_votes (poll_id, option, voter_hash) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, p.ID, option, voter); err != nil {
			return t, err
		}
	}
	counts := map[string]int64{}
	rows, err := s.site.Query(ctx, `SELECT option, count(*) FROM poll_votes WHERE poll_id = $1 GROUP BY option`, p.ID)
	if err != nil {
		return t, err
	}
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return t, err
		}
		counts[k] = n
	}
	if err := rows.Err(); err != nil {
		return t, err
	}
	for _, o := range p.Options {
		t.Options = append(t.Options, PollOption{o[0], o[1], counts[o[0]]})
		t.Total += counts[o[0]]
	}
	var mine string
	err = s.site.QueryRow(ctx, `SELECT option FROM poll_votes WHERE poll_id = $1 AND voter_hash = $2`, p.ID, voter).Scan(&mine)
	if err == nil {
		t.Voted = &mine
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return t, err
	}
	return t, nil
}
