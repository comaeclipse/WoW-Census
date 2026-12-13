package binding

import (
	"context"
	"strings"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestSliceSeekRetainsEditionAndFullPointKeys(t *testing.T) {
	for src, s := range sources {
		sql := batchSQL(src, true)
		keys, offset := s.keys, 0
		if strings.HasPrefix(keys, "source_game,") {
			keys, offset = strings.TrimPrefix(keys, "source_game,"), 1
			if !strings.Contains(sql, "WHERE source_game=$1 AND ("+keys+")") {
				t.Fatal(src)
			}
		}
		for _, part := range []string{"(" + keys + ")<=" + s.tupleFrom("$2", offset), "(" + keys + ")>" + s.tupleFrom("$6", offset), "(" + s.keys + ")=" + s.tuple("k.pk")} {
			if !strings.Contains(sql, part) {
				t.Fatal(src, part)
			}
		}
	}
}

func TestAllSlicePlans(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	for src := range sources {
		for _, after := range []bool{false, true} {
			k := []string{"test", "1", "1"}
			args := []any{"forever", k, 32, src, false}
			if after {
				args = append(args, k)
			}
			rows, err := db.Pool.Query(ctx, "EXPLAIN "+batchSQL(src, after), args...)
			if err != nil {
				t.Fatal(src, err)
			}
			rows.Close()
			if rows.Err() != nil {
				t.Fatal(src, rows.Err())
			}
		}
	}
}

func TestRecentOnlyAndArrivals(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region,armory_id)
 SELECT 'retail','us',i FROM generate_series(1,1100) i;
 INSERT INTO marketlens_import.character_armory_profiles(source_game,region,public_id,character_id,name,name_slug,realm_name,realm_slug,level,fetched_at,last_login_at,profile_json,identity_id)
 SELECT 'retail','us',lpad(i::text,12,'0'),i,'Test','test','Realm','realm',50,now(),
 ((now() AT TIME ZONE 'UTC')::date - CASE WHEN i<1025 THEN 60 ELSE 59 END)::timestamp AT TIME ZONE 'UTC','{}',
 CASE WHEN i%2=0 THEN i END FROM generate_series(1,1100)i;
 DELETE FROM wc.binding_review;
 INSERT INTO wc.binding_slice(src,edition,asof,total,initial_bound,need7,need30,need60,enabled)
 VALUES('character_armory_profiles','retail',(now() AT TIME ZONE 'UTC')::date,1100,550,0,0,38,true);
 INSERT INTO wc.census_collection_cursor(edition,game) VALUES('forever','busy')`)
	var n, u int
	if err := db.Pool.QueryRow(ctx, "SELECT inserted,unbound FROM wc.binding_arrival WHERE edition='retail'").Scan(&n, &u); err != nil || n != 1100 || u != 550 {
		t.Fatal(n, u, err)
	}
	for _, want := range []int{0, 32, 6, 0} {
		r, err := Step(ctx, db.Pool, 32, true)
		if err != nil || r.Bound != want || r.Examined != want {
			t.Fatal(want, r, err)
		}
	}
	if err := db.Pool.QueryRow(ctx, "SELECT count(*),count(*) FILTER(WHERE k[3]::bigint<=1024) FROM wc.binding_applied").Scan(&n, &u); err != nil || n != 38 || u != 0 {
		t.Fatal(n, u, err)
	}
}
