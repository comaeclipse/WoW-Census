package store

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestForeverProfessionSnapshot(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `
INSERT INTO marketlens_import.forever_armory_profiles(region,character_id,name,full_name,slug,class_name,race_name,faction,fetched_at,run_id,profile_json,last_login_at)
 SELECT 'us',i,'Test'||i,'Test '||i,'test-'||i,'Warrior','Orc','Horde',now(),1,'{}',now() FROM generate_series(1,2051) i;
INSERT INTO marketlens_import.forever_armory_snapshots(region,character_id,snapshot_at,run_id,profile_json,endpoint_status_json,professions_json)
 SELECT 'us',i,to_timestamp(ts),1,'{}','{}',
 CASE WHEN ts=3 THEN NULL WHEN ts=1 OR i=2051 THEN '{}'::jsonb ELSE
 '{"primaries":[{"profession":{"name":"Alchemy"},"tiers":[{"skill_points":5,"max_skill_points":10,"known_recipes":[1,2]}]}],"secondaries":[{"tiers":[{"tier":{"name":"Fishing"}}]},{}]}'::jsonb END
 FROM generate_series(1,2052) i CROSS JOIN generate_series(1,3) ts;`)
	s := &Store{db: d.Pool, site: d.Pool}
	profiles, trades, err := s.ForeverProfessionRows(context.Background())
	if err != nil || len(profiles) != 2051 || len(trades) != 4100 {
		t.Fatalf("profiles=%d trades=%d err=%v", len(profiles), len(trades), err)
	}
	for _, p := range profiles {
		if p.SnapshotAt.Unix() != 2 {
			t.Fatal(p)
		}
	}
	for _, tr := range trades {
		if tr.Kind == "primary" {
			if tr.Name != "Alchemy" || tr.Skill != 5 || tr.MaxSkill != 10 || tr.Recipes != 2 {
				t.Fatal(tr)
			}
		} else if tr.Kind != "secondary" || tr.Name != "Fishing" {
			t.Fatal(tr)
		}
	}
}
