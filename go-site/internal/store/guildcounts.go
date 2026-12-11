package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// GuildCount is one census_guild_counts row. Member counts are Claude's
// statistic; this read does not recompute them.
type GuildCount struct {
	CGame, Guild string
	Members      int
}

// GuildHeader is the census published header for the guilds page.
type GuildHeader struct {
	Guilds, Guilded, Surveyed, LastT int64
}

// TopGuildCounts is the first page of guilds in member order. after is the
// previous page's last row; nil after starts at the largest guild.
// The index is (source_game, members DESC, cgame, guild).
func (s *Store) TopGuildCounts(ctx context.Context, source string, after *GuildCount, limit int) ([]GuildCount, error) {
	if limit < 1 {
		limit = 100
	}
	var rows pgx.Rows
	var err error
	if after == nil {
		rows, err = s.db.Query(ctx, `SELECT cgame, guild, members
			FROM marketlens_import.census_guild_counts
			WHERE source_game = $1
			ORDER BY members DESC, cgame, guild
			LIMIT $2`, source, limit)
	} else {
		rows, err = s.db.Query(ctx, `SELECT cgame, guild, members
			FROM marketlens_import.census_guild_counts
			WHERE source_game = $1
			  AND (members < $2 OR (members = $2 AND cgame > $3) OR (members = $2 AND cgame = $3 AND guild > $4))
			ORDER BY members DESC, cgame, guild
			LIMIT $5`, source, after.Members, after.CGame, after.Guild, limit)
	}
	return collectGuildCounts(rows, err)
}

// RealmGuildCountsFor reads the largest guilds of the named collections.
// Each collection is a LIMIT on (source_game, cgame, members DESC, guild).
func (s *Store) RealmGuildCountsFor(ctx context.Context, source string, cgames []string, limit int) ([]GuildCount, error) {
	if len(cgames) == 0 {
		return nil, nil
	}
	if limit < 1 {
		limit = 25
	}
	rows, err := s.db.Query(ctx, `SELECT g.cgame, x.guild, x.members
		FROM unnest($2::text[]) AS g(cgame)
		CROSS JOIN LATERAL (
			SELECT guild, members FROM marketlens_import.census_guild_counts
			WHERE source_game = $1 AND cgame = g.cgame
			ORDER BY members DESC, guild
			LIMIT $3
		) x`, source, cgames, limit)
	return collectGuildCounts(rows, err)
}

// RealmGuildCounts reads each collection's largest guilds by the
// (source_game, cgame, members DESC, guild) index. Collections are walked
// with a keyset, not a scan of every guild.
func (s *Store) RealmGuildCounts(ctx context.Context, source string, limit int) ([]GuildCount, error) {
	if limit < 1 {
		limit = 25
	}
	rows, err := s.db.Query(ctx, `WITH RECURSIVE games AS (
		(SELECT cgame FROM marketlens_import.census_guild_counts
			WHERE source_game = $1 ORDER BY cgame LIMIT 1)
		UNION ALL
		SELECT (SELECT c.cgame FROM marketlens_import.census_guild_counts c
			WHERE c.source_game = $1 AND c.cgame > games.cgame
			ORDER BY c.cgame LIMIT 1)
		FROM games WHERE cgame IS NOT NULL
	)
	SELECT g.cgame, x.guild, x.members
	FROM games g
	CROSS JOIN LATERAL (
		SELECT guild, members FROM marketlens_import.census_guild_counts
		WHERE source_game = $1 AND cgame = g.cgame
		ORDER BY members DESC, guild
		LIMIT $2
	) x
	WHERE g.cgame IS NOT NULL`, source, limit)
	return collectGuildCounts(rows, err)
}

// GuildCensusHeader reads the published guild-page totals from one
// census_guild_views row. The guild list itself comes from census_guild_counts.
// A document larger than guildHeaderBytes is the full guild list again; parsing
// it is slower than the page budget, so those totals stay zero and the
// "updated" time comes from census_cache_meta.
const guildHeaderBytes = 200000

func (s *Store) GuildCensusHeader(ctx context.Context, source string) (GuildHeader, error) {
	var h GuildHeader
	err := s.db.QueryRow(ctx, `SELECT
			CASE WHEN pg_column_size(v.data) <= $2 THEN coalesce((v.data::jsonb->>'guildCount')::bigint, 0) ELSE 0 END,
			CASE WHEN pg_column_size(v.data) <= $2 THEN coalesce((v.data::jsonb->>'guildedCharacters')::bigint, 0) ELSE 0 END,
			CASE WHEN pg_column_size(v.data) <= $2 THEN coalesce((v.data::jsonb->>'surveyedCharacters')::bigint, 0) ELSE 0 END,
			coalesce((SELECT extract(epoch FROM built_at)::bigint FROM marketlens_import.census_cache_meta WHERE version = v.version), 0)
		FROM marketlens_import.census_guild_views v
		WHERE v.source_game = $1 AND v.realm = 'all' AND v.faction = 'all'`, source, guildHeaderBytes).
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
