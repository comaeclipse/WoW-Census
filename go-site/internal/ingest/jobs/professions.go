package jobs

import (
	"context"
	"fmt"
)

// Each lane reads at most the job budget from its due index. Successful checks
// rotate sampled profiles four to one with first samples, as the legacy job does.
// Eligibility comes from the current authoritative profile, never serving rows.
const selectProfessions = `WITH lanes AS (
 SELECT q.*,sampled,row_number() OVER(PARTITION BY sampled ORDER BY due_at,region,character_id) lane_rank
 FROM (VALUES(true),(false)) l(sampled) CROSS JOIN LATERAL (
 SELECT * FROM marketlens_import.ingest_profession_queue q
 WHERE due_at<=now() AND (last_sample_at IS NOT NULL)=sampled
 ORDER BY due_at,region,character_id LIMIT $1) q
), mixed AS (
 SELECT q.*,p.full_name,p.slug AS current_slug,p.level FROM lanes q JOIN marketlens_import.forever_armory_profiles p USING(region,character_id)
 WHERE p.level>=10 AND p.slug<>''
)
SELECT region,full_name,current_slug,character_id FROM mixed
ORDER BY CASE WHEN sampled THEN lane_rank+(lane_rank-1)/4 ELSE lane_rank*5 END,due_at,region,character_id LIMIT $1`

func (r *Runner) Professions(ctx context.Context, limit int) error {
	if limit < 1 || limit > 1000 {
		return fmt.Errorf("professions limit must be 1..1000")
	}
	if err := r.wait(ctx); err != nil {
		return err
	}
	rows, err := r.Worker.Pool.Query(ctx, selectProfessions, limit)
	if err != nil {
		return err
	}
	var candidates []Candidate
	for rows.Next() {
		c := Candidate{Source: "forever"}
		if err = rows.Scan(&c.Region, &c.Name, &c.Slug, &c.CharacterID); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	return r.RefreshCandidates(ctx, candidates, "professions")
}
