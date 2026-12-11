package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// GuildCount is one wc.census_cnt_guild row. Member counts are Claude's
// statistic; this read does not recompute them.
type GuildCount struct {
	CGame, Guild string
	Members      int
}

// GuildHeader is the census published header for the guilds page.
type GuildHeader struct {
	Guilds, Guilded, Surveyed, LastT int64
}

// GuildCollections is the distinct cgame values that have guild members.
// The realm index starts with (edition, cgame).
func (s *Store) GuildCollections(ctx context.Context, source string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT cgame FROM wc.census_cnt_guild
		WHERE edition = $1 AND n > 0 ORDER BY cgame`, source)
	return collect(rows, err, func(r pgx.Rows) (string, error) {
		var g string
		return g, r.Scan(&g)
	})
}

// TopGuildCounts is the first page of guilds in member order. after is the
// previous page's last row; nil after starts at the largest guild.
// The index is census_cnt_guild_members (edition, n DESC, cgame, guild).
func (s *Store) TopGuildCounts(ctx context.Context, source string, after *GuildCount, limit int) ([]GuildCount, error) {
	if limit < 1 {
		limit = 100
	}
	var rows pgx.Rows
	var err error
	if after == nil {
		rows, err = s.db.Query(ctx, `SELECT cgame, guild, n
			FROM wc.census_cnt_guild
			WHERE edition = $1 AND n > 0
			ORDER BY n DESC, cgame, guild
			LIMIT $2`, source, limit)
	} else {
		rows, err = s.db.Query(ctx, `SELECT cgame, guild, n
			FROM wc.census_cnt_guild
			WHERE edition = $1 AND n > 0
			  AND (n < $2 OR (n = $2 AND cgame > $3) OR (n = $2 AND cgame = $3 AND guild > $4))
			ORDER BY n DESC, cgame, guild
			LIMIT $5`, source, after.Members, after.CGame, after.Guild, limit)
	}
	return collectGuildCounts(rows, err)
}

// RealmGuildCountsFor reads the largest guilds of the named collections
// through census_cnt_guild_realm (edition, cgame, n DESC, guild).
func (s *Store) RealmGuildCountsFor(ctx context.Context, source string, cgames []string, limit int) ([]GuildCount, error) {
	if len(cgames) == 0 {
		return nil, nil
	}
	if limit < 1 {
		limit = 25
	}
	rows, err := s.db.Query(ctx, `SELECT g.cgame, x.guild, x.n
		FROM unnest($2::text[]) AS g(cgame)
		CROSS JOIN LATERAL (
			SELECT guild, n FROM wc.census_cnt_guild
			WHERE edition = $1 AND cgame = g.cgame AND n > 0
			ORDER BY n DESC, guild
			LIMIT $3
		) x`, source, cgames, limit)
	return collectGuildCounts(rows, err)
}

// RealmGuildCounts reads each collection's largest guilds through
// census_cnt_guild_realm. Collections are walked with a keyset.
func (s *Store) RealmGuildCounts(ctx context.Context, source string, limit int) ([]GuildCount, error) {
	if limit < 1 {
		limit = 25
	}
	rows, err := s.db.Query(ctx, `WITH RECURSIVE games AS (
		(SELECT cgame FROM wc.census_cnt_guild
			WHERE edition = $1 AND n > 0 ORDER BY cgame LIMIT 1)
		UNION ALL
		SELECT (SELECT c.cgame FROM wc.census_cnt_guild c
			WHERE c.edition = $1 AND c.n > 0 AND c.cgame > games.cgame
			ORDER BY c.cgame LIMIT 1)
		FROM games WHERE cgame IS NOT NULL
	)
	SELECT g.cgame, x.guild, x.n
	FROM games g
	CROSS JOIN LATERAL (
		SELECT guild, n FROM wc.census_cnt_guild
		WHERE edition = $1 AND cgame = g.cgame AND n > 0
		ORDER BY n DESC, guild
		LIMIT $2
	) x
	WHERE g.cgame IS NOT NULL`, source, limit)
	return collectGuildCounts(rows, err)
}

// GuildCensusHeader is one wc.census_edition_totals row. Row triggers keep
// guilds, guilded and surveyed exact; updated_at is the page's lastT.
func (s *Store) GuildCensusHeader(ctx context.Context, source string) (GuildHeader, error) {
	var h GuildHeader
	err := s.db.QueryRow(ctx, `SELECT guilds, guilded, surveyed, extract(epoch FROM updated_at)::bigint
		FROM wc.census_edition_totals WHERE edition = $1`, source).
		Scan(&h.Guilds, &h.Guilded, &h.Surveyed, &h.LastT)
	if err == pgx.ErrNoRows || missingTable(err) {
		return GuildHeader{}, nil
	}
	return h, err
}

func collectGuildCounts(rows pgx.Rows, err error) ([]GuildCount, error) {
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []GuildCount
	for rows.Next() {
		var g GuildCount
		if err := rows.Scan(&g.CGame, &g.Guild, &g.Members); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
