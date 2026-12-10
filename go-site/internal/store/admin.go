package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The admin portal: CollectionStats.php, CollectionWhoHeatmap.php and AdminShoutbox.php queries.

const labelledRegions = `labelled_regions AS (
  SELECT source_game,
    regexp_replace(regexp_replace(game, '^realm:[a-z]{2}:[^:]+:', ''), '-(Alliance|Horde|Neutral)$', '') AS realm,
    min(split_part(game, ':', 2)) AS region
  FROM marketlens_import.datasets
  WHERE game ~ '^realm:(us|eu|kr|tw|cn):[^:]+:'
  GROUP BY source_game, realm
  HAVING count(DISTINCT split_part(game, ':', 2)) = 1
)`

// auctionScans lists one row per AH scan (source_game, game, captured_at >= $1) by hopping through
// idx_local_auction_game_time: ~4k index probes instead of reading all 12M auction rows (0.7 s vs 10 s).
const auctionScans = `auction_games AS (
  (SELECT source_game, game FROM marketlens_import.local_auction_snapshots ORDER BY source_game, game LIMIT 1)
  UNION ALL
  SELECT n.source_game, n.game FROM auction_games g CROSS JOIN LATERAL (
    SELECT source_game, game FROM marketlens_import.local_auction_snapshots
    WHERE (source_game, game) > (g.source_game, g.game) ORDER BY source_game, game LIMIT 1) n
), scan_walk AS (
  SELECT g.source_game, g.game, (SELECT max(l.captured_at) FROM marketlens_import.local_auction_snapshots l
    WHERE l.source_game = g.source_game AND l.game = g.game AND l.captured_at >= $1) AS captured_at
  FROM auction_games g
  UNION ALL
  SELECT w.source_game, w.game, (SELECT max(l.captured_at) FROM marketlens_import.local_auction_snapshots l
    WHERE l.source_game = w.source_game AND l.game = w.game AND l.captured_at >= $1 AND l.captured_at < w.captured_at)
  FROM scan_walk w WHERE w.captured_at IS NOT NULL
), scans AS (
  SELECT source_game, game, captured_at FROM scan_walk WHERE captured_at IS NOT NULL
)`

type ActivityRow struct {
	SourceGame, Game, Region, Day, Kind string
	Total                               int64
}

type SweepPeak struct {
	SourceGame, Game, Region string
	Characters, Queries      int64
	StartedAt                int64
}

type WhoHourRow struct {
	SourceGame, Game, Region string
	LocalDay                 string
	LocalHour                int
	RealmDay                 string
	RealmHour                int
	Total                    int64
}

// CollectionActivity is collection_activity_query(): per realm, day and kind, AH scans and /who commands.
func (s *Store) CollectionActivity(ctx context.Context, cutoff int64, shared string) ([]ActivityRow, error) {
	rows, err := s.db.Query(ctx, `WITH RECURSIVE `+labelledRegions+`, `+auctionScans+`, activity AS (
  SELECT q.source_game, q.game,
    COALESCE(marketlens_import.collection_region_at(q.game, q.observed_at), lr.region, 'unknown') AS region,
    to_char(to_timestamp(q.observed_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
    CASE WHEN q.game LIKE '%-Alliance' THEN 'alliance'
         WHEN q.game LIKE '%-Horde' THEN 'horde'
         ELSE 'unknown' END AS kind, count(*) AS total
  FROM marketlens_import.population_sweep_queries q
  LEFT JOIN labelled_regions lr ON lr.source_game = q.source_game
    AND lr.realm = regexp_replace(substr(q.game, 7), '-(Alliance|Horde|Neutral)$', '')
    AND NOT (q.source_game = 'retail' AND lr.realm IN (SELECT jsonb_array_elements_text(CAST($2 AS jsonb))))
  WHERE q.observed_at >= $1
  GROUP BY 1, 2, 3, 4, 5
  UNION ALL
  SELECT a.source_game, a.game,
    COALESCE(marketlens_import.collection_region_at(a.game, a.captured_at), lr.region, 'unknown') AS region,
    to_char(to_timestamp(a.captured_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
    'ah' AS kind, count(*) AS total
  FROM scans a
  LEFT JOIN labelled_regions lr ON lr.source_game = a.source_game
    AND lr.realm = regexp_replace(substr(a.game, 7), '-(Alliance|Horde|Neutral)$', '')
    AND NOT (a.source_game = 'retail' AND lr.realm IN (SELECT jsonb_array_elements_text(CAST($2 AS jsonb))))
  WHERE a.captured_at >= $1
  GROUP BY 1, 2, 3, 4
)
SELECT source_game, game, region, day, kind, sum(total)::bigint AS total
FROM activity GROUP BY source_game, game, region, day, kind
ORDER BY source_game, region, game, day`, cutoff, shared)
	return collect(rows, err, func(r pgx.Rows) (ActivityRow, error) {
		var x ActivityRow
		return x, r.Scan(&x.SourceGame, &x.Game, &x.Region, &x.Day, &x.Kind, &x.Total)
	})
}

// SweepPeaks is collection_sweep_peaks_query(): the largest sweep per realm faction in the window.
func (s *Store) SweepPeaks(ctx context.Context, cutoff int64, shared string) ([]SweepPeak, error) {
	rows, err := s.db.Query(ctx, `WITH `+labelledRegions+`, sweeps AS (
  SELECT s.source_game, s.game,
    COALESCE(marketlens_import.collection_region_at(s.game, s.started_at), lr.region, 'unknown') AS region,
    s.character_count, s.query_count, s.started_at
  FROM marketlens_import.population_sweeps s
  LEFT JOIN labelled_regions lr ON lr.source_game = s.source_game
    AND lr.realm = regexp_replace(substr(s.game, 7), '-(Alliance|Horde|Neutral)$', '')
    AND NOT (s.source_game = 'retail' AND lr.realm IN (SELECT jsonb_array_elements_text(CAST($2 AS jsonb))))
  WHERE s.started_at >= $1 AND s.status IN ('complete', 'partial', 'active') AND s.character_count > 0
)
SELECT DISTINCT ON (source_game, game, region) source_game, game, region,
  character_count::bigint, query_count::bigint, started_at::bigint
FROM sweeps
ORDER BY source_game, game, region, character_count DESC, started_at DESC`, cutoff, shared)
	return collect(rows, err, func(r pgx.Rows) (SweepPeak, error) {
		var x SweepPeak
		return x, r.Scan(&x.SourceGame, &x.Game, &x.Region, &x.Characters, &x.Queries, &x.StartedAt)
	})
}

// WhoHours is who_heatmap_query(): /who commands per hour in Pensacola and realm time.
func (s *Store) WhoHours(ctx context.Context, cutoff int64, shared string) ([]WhoHourRow, error) {
	rows, err := s.db.Query(ctx, `WITH `+labelledRegions+`, commands AS (
  SELECT q.source_game, q.game, q.observed_at,
    COALESCE(marketlens_import.collection_region_at(q.game, q.observed_at), lr.region, 'unknown') AS region
  FROM marketlens_import.population_sweep_queries q
  LEFT JOIN labelled_regions lr ON lr.source_game = q.source_game
    AND lr.realm = regexp_replace(substr(q.game, 7), '-(Alliance|Horde|Neutral)$', '')
    AND NOT (q.source_game = 'retail' AND lr.realm IN (SELECT jsonb_array_elements_text(CAST($2 AS jsonb))))
  WHERE q.observed_at >= $1
), bucketed AS (
  SELECT source_game, game, region,
    to_timestamp(observed_at) AT TIME ZONE 'America/Chicago' AS local_time,
    to_timestamp(observed_at) AT TIME ZONE
      CASE region WHEN 'us' THEN 'America/New_York' WHEN 'eu' THEN 'Europe/Paris' ELSE 'America/Chicago' END AS realm_time
  FROM commands
)
SELECT source_game, game, region,
  to_char(local_time, 'YYYY-MM-DD') AS local_day, EXTRACT(HOUR FROM local_time)::int AS local_hour,
  to_char(realm_time, 'YYYY-MM-DD') AS realm_day, EXTRACT(HOUR FROM realm_time)::int AS realm_hour,
  count(*)::bigint AS total
FROM bucketed
GROUP BY source_game, game, region, local_day, local_hour, realm_day, realm_hour
ORDER BY source_game, region, game, local_day, local_hour`, cutoff, shared)
	return collect(rows, err, func(r pgx.Rows) (WhoHourRow, error) {
		var x WhoHourRow
		return x, r.Scan(&x.SourceGame, &x.Game, &x.Region, &x.LocalDay, &x.LocalHour, &x.RealmDay, &x.RealmHour, &x.Total)
	})
}

// ---- shoutbox moderation

type AdminShout struct {
	ID                    int64
	Name, Message, Poster string
	CreatedAt             int64
	Censored              bool
	HiddenAt              *int64
	Banned                bool
	TimeoutUntil          int64
}

type ShoutStats struct{ Total, Hidden, Filtered, Day, Posters int64 }

type RestrictedPoster struct {
	Poster, Reason, LastName string
	BannedAt                 *int64
	Until                    int64
}

type PosterName struct {
	Name        string
	N           int64
	First, Last int64
}

// AdminShouts is one page of render_admin_shoutbox()'s list (limit+1 rows, newest first).
func (s *Store) AdminShouts(ctx context.Context, filter, poster string, before int64, limit int) ([]AdminShout, error) {
	var where []string
	var args []any
	switch filter {
	case "visible":
		where = append(where, "e.hidden_at IS NULL")
	case "hidden":
		where = append(where, "e.hidden_at IS NOT NULL")
	case "filtered":
		where = append(where, "e.censored")
	}
	if poster != "" {
		args = append(args, poster)
		where = append(where, fmt.Sprintf("e.poster_hash = $%d", len(args)))
	}
	if before > 0 {
		args = append(args, before)
		where = append(where, fmt.Sprintf("e.id < $%d", len(args)))
	}
	q := `SELECT e.id, e.name, e.message, e.poster_hash, e.created_at, e.censored, e.hidden_at,
		b.poster_hash IS NOT NULL AS banned, COALESCE(t.until, 0) AS timeout_until
	  FROM shoutbox_entries e
	  LEFT JOIN shoutbox_bans b ON b.poster_hash = e.poster_hash
	  LEFT JOIN shoutbox_timeouts t ON t.poster_hash = e.poster_hash`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += fmt.Sprintf(" ORDER BY e.id DESC LIMIT %d", limit)
	rows, err := s.site.Query(ctx, q, args...)
	return collect(rows, err, func(r pgx.Rows) (AdminShout, error) {
		var x AdminShout
		return x, r.Scan(&x.ID, &x.Name, &x.Message, &x.Poster, &x.CreatedAt, &x.Censored, &x.HiddenAt, &x.Banned, &x.TimeoutUntil)
	})
}

func (s *Store) AdminShoutStats(ctx context.Context, now int64) (ShoutStats, error) {
	var st ShoutStats
	err := s.site.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE hidden_at IS NOT NULL), count(*) FILTER (WHERE censored),
		count(*) FILTER (WHERE created_at > $1 - 86400), count(DISTINCT poster_hash) FROM shoutbox_entries`, now).
		Scan(&st.Total, &st.Hidden, &st.Filtered, &st.Day, &st.Posters)
	return st, err
}

func (s *Store) RestrictedPosters(ctx context.Context, now int64) ([]RestrictedPoster, error) {
	rows, err := s.site.Query(ctx, `SELECT p.poster_hash, coalesce(b.reason, ''), b.created_at, coalesce(t.until, 0),
		coalesce((SELECT name FROM shoutbox_entries e WHERE e.poster_hash = p.poster_hash ORDER BY e.id DESC LIMIT 1), '')
	  FROM (SELECT poster_hash FROM shoutbox_bans UNION SELECT poster_hash FROM shoutbox_timeouts WHERE until > $1) p
	  LEFT JOIN shoutbox_bans b ON b.poster_hash = p.poster_hash
	  LEFT JOIN shoutbox_timeouts t ON t.poster_hash = p.poster_hash
	  ORDER BY COALESCE(b.created_at, t.until) DESC`, now)
	return collect(rows, err, func(r pgx.Rows) (RestrictedPoster, error) {
		var x RestrictedPoster
		return x, r.Scan(&x.Poster, &x.Reason, &x.BannedAt, &x.Until, &x.LastName)
	})
}

func (s *Store) PosterNames(ctx context.Context, poster string) ([]PosterName, error) {
	rows, err := s.site.Query(ctx, `SELECT name, count(*), min(created_at), max(created_at) FROM shoutbox_entries
		WHERE poster_hash = $1 GROUP BY name ORDER BY max(created_at) DESC`, poster)
	return collect(rows, err, func(r pgx.Rows) (PosterName, error) {
		var x PosterName
		return x, r.Scan(&x.Name, &x.N, &x.First, &x.Last)
	})
}

// PosterBan is the ban row of a poster, if any, and its timeout end (0 when none).
func (s *Store) PosterBan(ctx context.Context, poster string) (banned bool, reason string, at int64, until int64, err error) {
	err = s.site.QueryRow(ctx, `SELECT reason, created_at FROM shoutbox_bans WHERE poster_hash = $1`, poster).Scan(&reason, &at)
	if err == pgx.ErrNoRows {
		err = nil
	} else if err == nil {
		banned = true
	} else {
		return
	}
	err = s.site.QueryRow(ctx, `SELECT until FROM shoutbox_timeouts WHERE poster_hash = $1`, poster).Scan(&until)
	if err == pgx.ErrNoRows {
		err = nil
	}
	return
}

// ShoutModerate runs one admin_shout_action() statement; it returns the rows changed.
func (s *Store) ShoutModerate(ctx context.Context, action string, id int64, poster string, now, until int64, reason string) (int64, error) {
	var sql string
	var args []any
	switch action {
	case "shout-hide":
		sql, args = `UPDATE shoutbox_entries SET hidden_at = $1 WHERE id = $2 AND hidden_at IS NULL`, []any{now, id}
	case "shout-restore":
		sql, args = `UPDATE shoutbox_entries SET hidden_at = NULL WHERE id = $1`, []any{id}
	case "poster-hide-all":
		sql, args = `UPDATE shoutbox_entries SET hidden_at = $1 WHERE poster_hash = $2 AND hidden_at IS NULL`, []any{now, poster}
	case "poster-timeout":
		sql, args = `INSERT INTO shoutbox_timeouts (poster_hash, until, timeouts) VALUES ($1, $2, 0)
			ON CONFLICT (poster_hash) DO UPDATE SET until = excluded.until`, []any{poster, until}
	case "poster-ban":
		sql, args = `INSERT INTO shoutbox_bans (poster_hash, reason, created_at) VALUES ($1, $2, $3)
			ON CONFLICT (poster_hash) DO UPDATE SET reason = excluded.reason`, []any{poster, reason, now}
	case "poster-lift":
		if _, err := s.site.Exec(ctx, `DELETE FROM shoutbox_bans WHERE poster_hash = $1`, poster); err != nil {
			return 0, err
		}
		sql, args = `UPDATE shoutbox_timeouts SET until = 0 WHERE poster_hash = $1`, []any{poster}
	default:
		return 0, fmt.Errorf("unknown action %q", action)
	}
	tag, err := s.site.Exec(ctx, sql, args...)
	return tag.RowsAffected(), err
}
