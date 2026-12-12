// Package store holds every SQL query the site runs. Handlers never build SQL themselves.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/telemetry"
)

var ErrNotFound = errors.New("not found")

// db reads the census data (on the Go server: the streaming replica of live's database, read-only);
// site holds what the Go site writes itself (sessions, shoutbox, comments, votes) and its own tables.
type Store struct{ db, site *pgxpool.Pool }

func (s *Store) PoolStats() any {
	return map[string]any{"data": telemetry.Pool(s.db), "site": telemetry.Pool(s.site)}
}

func Open(ctx context.Context, url, siteURL string) (*Store, error) {
	pool, err := openWebPool(ctx, url, 4, "wowcensus-data")
	if err != nil {
		return nil, err
	}
	st := &Store{db: pool, site: pool}
	if siteURL != "" && siteURL != url {
		if st.site, err = openWebPool(ctx, siteURL, 2, "wowcensus-site"); err != nil {
			pool.Close()
			return nil, err
		}
	}
	return st, nil
}

func openWebPool(ctx context.Context, url string, max int32, application string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if cfg.MaxConns > max {
		cfg.MaxConns = max
	}
	if cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = application
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "10s"
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = "500ms"
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "10s"
	return pgxpool.NewWithConfig(ctx, cfg)
}

func (s *Store) Close() {
	if s.site != s.db {
		s.site.Close()
	}
	s.db.Close()
}
func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

type Edition struct {
	Key, Dir, Label string
	Nav             string // short name: sidebar, edition picker, crumbs
	Characters      int64
	Alliance, Horde int64
	Realms          int64
	Newest          *time.Time
}

func (s *Store) Editions(ctx context.Context) ([]Edition, error) {
	rows, err := s.site.Query(ctx, `SELECT e.key, e.dir, e.label, coalesce(nullif(e.nav, ''), e.label), 0::bigint, 0::bigint, 0::bigint, 0::bigint, NULL::timestamptz
		FROM editions e ORDER BY e.sort`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Edition, error) {
		var e Edition
		err := r.Scan(&e.Key, &e.Dir, &e.Label, &e.Nav, &e.Characters, &e.Alliance, &e.Horde, &e.Realms, &e.Newest)
		return e, err
	})
}

type Count struct {
	Label, Key string // Key: class_file for classes (colours), empty otherwise
	N          int64
	Alliance   int64
	Horde      int64
}

type Census struct {
	Edition Edition
	Races   []Count
	Classes []Count
	Combos  []Count // "Race Class"
	Levels  []Count // level brackets
}

func (s *Store) Census(ctx context.Context, ed Edition) (Census, error) {
	c := Census{Edition: ed}
	var err error
	agg := func(expr, key string, limit int) ([]Count, error) {
		rows, err := s.site.Query(ctx, `SELECT `+expr+`, `+key+`, sum(n)::bigint,
				sum(n) FILTER (WHERE faction='Alliance')::bigint, sum(n) FILTER (WHERE faction='Horde')::bigint
			FROM edition_race_class WHERE source_game=$1 GROUP BY 1 ORDER BY 3 DESC LIMIT $2`, ed.Key, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, scanCount)
	}
	if c.Races, err = agg("race", "''", 50); err != nil {
		return c, err
	}
	if c.Classes, err = agg("class", "max(class_file)", 50); err != nil {
		return c, err
	}
	if c.Combos, err = agg("race || ' ' || class", "max(class_file)", 15); err != nil {
		return c, err
	}
	rows, err := s.site.Query(ctx, `SELECT b, '', count(*), count(*) FILTER (WHERE faction='Alliance'),
			count(*) FILTER (WHERE faction='Horde')
		FROM (SELECT faction, CASE WHEN level IS NULL OR level < 1 THEN 'unknown'
		             WHEN level >= 60 AND $2 THEN '60'
		             ELSE lpad(((level-1)/10*10+1)::text, 2, '0') || '-' || ((level-1)/10*10+10) END b
		      FROM characters WHERE source_game=$1) x GROUP BY b ORDER BY b`, ed.Key, ed.Key != "retail" && ed.Key != "mop-classic")
	if err != nil {
		return c, err
	}
	c.Levels, err = pgx.CollectRows(rows, scanCount)
	return c, err
}

func scanCount(r pgx.CollectableRow) (Count, error) {
	var c Count
	var a, h *int64
	err := r.Scan(&c.Label, &c.Key, &c.N, &a, &h)
	if a != nil {
		c.Alliance = *a
	}
	if h != nil {
		c.Horde = *h
	}
	return c, err
}

type Realm struct {
	Region, Realm                       string
	Characters, Alliance, Horde, Guilds int64
	AvgLevel                            float64
}

func (s *Store) Realms(ctx context.Context, edition string, limit int) ([]Realm, error) {
	rows, err := s.site.Query(ctx, `SELECT region, realm, characters, alliance, horde, guilds, coalesce(avg_level,0)::float8
		FROM realm_totals WHERE source_game=$1 ORDER BY characters DESC LIMIT $2`, edition, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Realm, error) {
		var x Realm
		err := r.Scan(&x.Region, &x.Realm, &x.Characters, &x.Alliance, &x.Horde, &x.Guilds, &x.AvgLevel)
		return x, err
	})
}

type Guild struct {
	Region, Realm, Name, Faction string
	Members                      int64
	MaxLevel                     int
	AvgLevel                     float64
	LastSeen                     *time.Time
}

func (s *Store) Guilds(ctx context.Context, edition string, limit int) ([]Guild, error) {
	rows, err := s.site.Query(ctx, `SELECT region, realm, guild, coalesce(faction,''), members, coalesce(max_level,0),
			coalesce(avg_level,0)::float8, last_seen
		FROM guild_totals WHERE source_game=$1 ORDER BY members DESC, guild LIMIT $2`, edition, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanGuild)
}

func scanGuild(r pgx.CollectableRow) (Guild, error) {
	var g Guild
	err := r.Scan(&g.Region, &g.Realm, &g.Name, &g.Faction, &g.Members, &g.MaxLevel, &g.AvgLevel, &g.LastSeen)
	return g, err
}

type Character struct {
	ID                                    int64
	Edition, Name, Realm, Region, Faction string
	Guild, Race, Class, ClassFile         string
	Level, SeenCount                      int
	FirstSeen, LastSeen                   *time.Time
}

const charCols = `id, source_game, name, coalesce(realm,''), coalesce(region,''), coalesce(faction,''), coalesce(guild,''),
	coalesce(race,''), coalesce(class,''), coalesce(class_file,''), coalesce(level,0), coalesce(seen_count,0),
	first_seen, last_seen`

func scanChar(r pgx.CollectableRow) (Character, error) {
	var c Character
	err := r.Scan(&c.ID, &c.Edition, &c.Name, &c.Realm, &c.Region, &c.Faction, &c.Guild, &c.Race, &c.Class,
		&c.ClassFile, &c.Level, &c.SeenCount, &c.FirstSeen, &c.LastSeen)
	return c, err
}

// GuildRoster returns the guild's summary and members, highest level first.
func (s *Store) GuildRoster(ctx context.Context, edition, region, realm, guild string) (Guild, []Character, error) {
	rows, err := s.site.Query(ctx, `SELECT region, realm, guild, coalesce(faction,''), members, coalesce(max_level,0),
			coalesce(avg_level,0)::float8, last_seen
		FROM guild_totals WHERE source_game=$1 AND region=$2 AND realm=$3 AND guild=$4`, edition, region, realm, guild)
	if err != nil {
		return Guild{}, nil, err
	}
	g, err := pgx.CollectExactlyOneRow(rows, scanGuild)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, nil, ErrNotFound
	} else if err != nil {
		return g, nil, err
	}
	rows, err = s.site.Query(ctx, `SELECT `+charCols+` FROM characters
		WHERE source_game=$1 AND coalesce(region,'')=$2 AND coalesce(realm,'')=$3 AND guild=$4
		ORDER BY level DESC NULLS LAST, name LIMIT 500`, edition, region, realm, guild)
	if err != nil {
		return g, nil, err
	}
	members, err := pgx.CollectRows(rows, scanChar)
	return g, members, err
}

func (s *Store) SearchCharacters(ctx context.Context, edition, prefix string, limit int) ([]Character, error) {
	rows, err := s.site.Query(ctx, `SELECT `+charCols+` FROM characters
		WHERE source_game=$1 AND lower(name) LIKE lower($2) || '%' ESCAPE '\'
		ORDER BY lower(name), last_seen DESC NULLS LAST LIMIT $3`, edition, escapeLike(prefix), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanChar)
}

func (s *Store) Character(ctx context.Context, id int64) (Character, error) {
	rows, err := s.site.Query(ctx, `SELECT `+charCols+` FROM characters WHERE id=$1`, id)
	if err != nil {
		return Character{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanChar)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

type Sale struct {
	Edition, Region, Realm, Faction string
	ItemID                          int
	ItemName                        string
	Quantity                        int
	Total, UnitPrice                int64
	SoldAt                          time.Time
	PostedAt                        *time.Time
	SecondsToSell                   *int
	Origin                          string
}

func (s *Store) RecentSales(ctx context.Context, edition string, itemID int64, limit int) ([]Sale, error) {
	rows, err := s.site.Query(ctx, `SELECT source_game, region, coalesce(realm,''), coalesce(faction,''), coalesce(item_id,0),
			coalesce(item_name,''), quantity, total, unit_price, sold_at, posted_at, seconds_to_sell, origin
		FROM auction_sales WHERE ($1 = '' OR source_game=$1) AND ($2 = 0 OR item_id=$2)
		ORDER BY sold_at DESC LIMIT $3`, edition, itemID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Sale, error) {
		var x Sale
		err := r.Scan(&x.Edition, &x.Region, &x.Realm, &x.Faction, &x.ItemID, &x.ItemName, &x.Quantity, &x.Total,
			&x.UnitPrice, &x.SoldAt, &x.PostedAt, &x.SecondsToSell, &x.Origin)
		return x, err
	})
}

type SalesStats struct {
	Sales, Timed  int64
	MedianSeconds *float64
	Gold          int64
}

func (s *Store) SalesStats(ctx context.Context, edition string) (SalesStats, error) {
	var x SalesStats
	err := s.site.QueryRow(ctx, `SELECT count(*), count(seconds_to_sell),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY seconds_to_sell), coalesce(sum(total),0)::bigint
		FROM auction_sales WHERE ($1 = '' OR source_game=$1)`, edition).Scan(&x.Sales, &x.Timed, &x.MedianSeconds, &x.Gold)
	return x, err
}

type ItemPrice struct {
	ItemID      int64
	House       string
	Name        string
	UnitPrice   int64 // average unit price, copper
	ListedValue int64 // unit price x quantity, copper
	Quantity    int64
	Category    string
	UpdatedAt   *time.Time
	History     []PricePoint
}

type PricePoint struct {
	Day       time.Time
	UnitPrice int64
	Quantity  int64
}

// Item returns the item's current price on every tracked auction house, each with its last 60 days.
func (s *Store) Item(ctx context.Context, id int64) ([]ItemPrice, error) {
	rows, err := s.site.Query(ctx, `SELECT game, coalesce(name,''), coalesce(unit_price,0), coalesce(listed_value,0),
			coalesce(quantity,0), coalesce(category,''), updated_at
		FROM items WHERE item_id=$1 ORDER BY quantity DESC NULLS LAST`, id)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ItemPrice, error) {
		p := ItemPrice{ItemID: id}
		err := r.Scan(&p.House, &p.Name, &p.UnitPrice, &p.ListedValue, &p.Quantity, &p.Category, &p.UpdatedAt)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		rows, err := s.site.Query(ctx, `SELECT day, coalesce(unit_price,0), coalesce(quantity,0) FROM price_history
			WHERE game=$1 AND item_id=$2 AND day > (SELECT max(day) FROM price_history WHERE game=$1 AND item_id=$2) - 60
			ORDER BY day`, out[i].House, id)
		if err != nil {
			return nil, err
		}
		if out[i].History, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PricePoint, error) {
			var p PricePoint
			err := r.Scan(&p.Day, &p.UnitPrice, &p.Quantity)
			return p, err
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type ItemHit struct {
	ID        int64
	Name      string
	Houses    int
	UnitPrice int64
}

func (s *Store) SearchItems(ctx context.Context, q string, limit int) ([]ItemHit, error) {
	rows, err := s.site.Query(ctx, `SELECT item_id, max(name), count(*), min(unit_price) FILTER (WHERE unit_price > 0)
		FROM items WHERE lower(name) LIKE lower($1) || '%' ESCAPE '\' GROUP BY item_id
		ORDER BY max(quantity) DESC NULLS LAST LIMIT $2`, escapeLike(q), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ItemHit, error) {
		var h ItemHit
		var mv *int64
		err := r.Scan(&h.ID, &h.Name, &h.Houses, &mv)
		if mv != nil {
			h.UnitPrice = *mv
		}
		return h, err
	})
}

// TopItems lists one house's most-listed items.
func (s *Store) TopItems(ctx context.Context, house string, limit int) ([]ItemPrice, error) {
	rows, err := s.site.Query(ctx, `SELECT game, coalesce(name,''), coalesce(unit_price,0), coalesce(listed_value,0),
			coalesce(quantity,0), coalesce(category,''), updated_at, item_id
		FROM items WHERE game=$1 ORDER BY quantity DESC NULLS LAST LIMIT $2`, house, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ItemPrice, error) {
		var p ItemPrice
		err := r.Scan(&p.House, &p.Name, &p.UnitPrice, &p.ListedValue, &p.Quantity, &p.Category, &p.UpdatedAt, &p.ItemID)
		return p, err
	})
}

func (s *Store) Houses(ctx context.Context) ([]string, error) {
	rows, err := s.site.Query(ctx, `SELECT game FROM items GROUP BY game ORDER BY count(*) DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func escapeLike(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == '%' || r == '_' || r == '\\' {
			out = append(out, '\\')
		}
		out = append(out, r)
	}
	return string(out)
}
