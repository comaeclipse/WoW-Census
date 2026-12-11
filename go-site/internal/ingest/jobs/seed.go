package jobs

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/worker/sched"
)

func queueSeedJob() sched.Job {
	return sched.Job{Name: "seed_ingest_queues", Heavy: true, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
		var n int64
		e := pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
			if _, e := tx.Exec(ctx, `SELECT marketlens_import.ingest_assert_single_writer()`); e != nil {
				return e
			}
			for _, lane := range []string{"standard", "forever"} {
				var source, region string
				var id int64
				var done bool
				if e := tx.QueryRow(ctx, `SELECT source_game,region,character_id,done FROM marketlens_import.ingest_queue_seed WHERE lane=$1 FOR UPDATE`, lane).Scan(&source, &region, &id, &done); e != nil {
					return e
				}
				if done {
					continue
				}
				query := `SELECT source_game,region,character_id,realm_name,name,name_slug FROM marketlens_import.character_armory_profiles WHERE (source_game,region,character_id)>($1,$2,$3) ORDER BY source_game,region,character_id LIMIT 100`
				if lane == "forever" {
					query = `SELECT 'forever',region,character_id,''::text,full_name,slug FROM marketlens_import.forever_armory_profiles WHERE ('forever'::text,region,character_id)>($1,$2,$3) ORDER BY region,character_id LIMIT 100`
				}
				rows, e := tx.Query(ctx, query, source, region, id)
				if e != nil {
					return e
				}
				type row struct {
					s, r, realm, name, slug string
					id                      int64
				}
				batch := []row{}
				for rows.Next() {
					var v row
					if e = rows.Scan(&v.s, &v.r, &v.id, &v.realm, &v.name, &v.slug); e != nil {
						rows.Close()
						return e
					}
					batch = append(batch, v)
				}
				e = rows.Err()
				rows.Close()
				if e != nil {
					return e
				}
				for _, v := range batch {
					tag, e := tx.Exec(ctx, `INSERT INTO marketlens_import.hourly_armory_queue(source,region,realm,name,realm_key,name_key,due_at) VALUES($1,$2,$3,$4,lower($3),lower($4),'-infinity') ON CONFLICT DO NOTHING`, v.s, v.r, v.realm, v.name)
					if e != nil {
						return e
					}
					n += tag.RowsAffected()
					if lane == "forever" {
						tag, e = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_profession_queue(region,character_id,name,slug,due_at) SELECT $1,$2,$3,$4,COALESCE((SELECT checked_at+interval '23 hours' FROM marketlens_import.forever_profession_checks WHERE region=$1 AND character_id=$2),'-infinity') WHERE EXISTS(SELECT 1 FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND character_id=$2 AND level>=10 AND slug<>'') ON CONFLICT DO NOTHING`, v.r, v.id, v.name, v.slug)
						if e != nil {
							return e
						}
						n += tag.RowsAffected()
					}
					source, region, id = v.s, v.r, v.id
				}
				if _, e = tx.Exec(ctx, `UPDATE marketlens_import.ingest_queue_seed SET source_game=$2,region=$3,character_id=$4,done=$5 WHERE lane=$1`, lane, source, region, id, len(batch) < 100); e != nil {
					return e
				}
			}
			return nil
		})
		return n, e
	}}
}
