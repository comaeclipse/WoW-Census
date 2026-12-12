package sched

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// HealthSample is the wowcensus-health-sample timer as a job: one
// wc.server_health_sample row (free disk, statement time, temp, cache, WAL,
// feed backlog). diskPath is the PostgreSQL data volume.
func HealthSample(diskPath string, free func(string) (uint64, error)) Job {
	return HealthSampleVolume(diskPath, "", free)
}

// HealthSampleVolume also records free space on a tablespace volume
// (vol_free_mb, migration 1036) when volumePath is set.
func HealthSampleVolume(diskPath, volumePath string, free func(string) (uint64, error)) Job {
	if free == nil {
		free = diskFree
	}
	return Job{Name: "health_sample", Run: func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		n, err := free(diskPath)
		if err != nil {
			return 0, err
		}
		var vol *int64
		if volumePath != "" {
			v, err := free(volumePath)
			if err != nil {
				return 0, err
			}
			mb := int64(v >> 20)
			vol = &mb
		}
		// pg_stat_statements is optional: the extension must exist and its library be loaded.
		var pss bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('pg_stat_statements') IS NOT NULL
			AND current_setting('shared_preload_libraries') ~ 'pg_stat_statements'`).Scan(&pss); err != nil {
			return 0, err
		}
		execMS := "NULL::double precision"
		if pss {
			execMS = "(SELECT coalesce(sum(total_exec_time), 0) FROM pg_stat_statements)"
		}
		tag, err := pool.Exec(ctx, `
			INSERT INTO wc.server_health_sample (free_mb, exec_ms, temp_bytes, blks_read, blks_hit, wal_bytes,
			                                     feed_pending, feed_oldest_s, stats_reset, vol_free_mb)
			SELECT $1, `+execMS+`,
			       d.temp_bytes, d.blks_read, d.blks_hit, pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0'),
			       (SELECT count(*) FROM wc.feed_pending),
			       (SELECT extract(epoch FROM now() - min(changed_at)) FROM wc.feed_pending),
			       d.stats_reset, $2
			  FROM pg_stat_database d WHERE d.datname = current_database()
			ON CONFLICT DO NOTHING`, int64(n>>20), vol)
		return tag.RowsAffected(), err
	}}
}

// JobRunRetention deletes wc.job_run and wc.server_health_sample rows older
// than 90 days, at most 20,000 of each per run.
func JobRunRetention() Job {
	return Job{Name: "job_run_retention", Run: func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		var total int64
		for _, q := range []string{
			`DELETE FROM wc.job_run WHERE ctid = ANY (ARRAY(SELECT ctid FROM wc.job_run
			   WHERE started_at < now() - interval '90 days' ORDER BY started_at LIMIT 20000))`,
			`DELETE FROM wc.server_health_sample WHERE sampled_at IN (SELECT sampled_at FROM wc.server_health_sample
			   WHERE sampled_at < now() - interval '90 days' ORDER BY sampled_at LIMIT 20000)`,
		} {
			tag, err := pool.Exec(ctx, q)
			if err != nil {
				return total, err
			}
			total += tag.RowsAffected()
		}
		return total, nil
	}}
}
