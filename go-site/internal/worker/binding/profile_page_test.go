package binding

import (
	"context"
	"errors"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

func TestStandardProfileChangePage(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO wc.character_identity(edition,region,armory_id)
 SELECT 'retail','us',i FROM generate_series(1,10) i;
 INSERT INTO wc.identity_event(entity,id,kind) VALUES ('character',4,'name_moved');
 INSERT INTO marketlens_import.character_armory_profiles(source_game,region,public_id,character_id,name,name_slug,realm_name,realm_slug,level,fetched_at,last_login_at,profile_json,identity_id)
 SELECT 'retail','us',lpad(i::text,12,'0'),i,'Test','test','Realm','realm',50,now(),now(),'{}',CASE WHEN i=1 THEN 1 END FROM generate_series(1,11)i;
 INSERT INTO wc.feed_pending(consumer,kind,edition,key)
 SELECT 'census','character','test',i::text FROM generate_series(1,512) i`)
	if _, err := Step(ctx, d.Pool, 128, false); !errors.Is(err, sched.ErrDeferred) {
		t.Fatal(err)
	}
	d.Exec(t, "DELETE FROM wc.feed_pending WHERE consumer='census' AND edition='test'")
	for _, want := range []int{8, 2, 0} {
		r, err := Step(ctx, d.Pool, 128, false)
		if err != nil || r.Examined != want {
			t.Fatal(r, err)
		}
	}
	var ok bool
	err := d.Pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM wc.binding_applied WHERE src='character_armory_profiles' AND evidence='source_id')=8
 AND (SELECT count(*) FROM wc.binding_review WHERE reason='ambiguous' AND k[3]='4')=1
 AND (SELECT count(*) FROM wc.binding_review WHERE reason<>'pending' AND k[3]='11')=1
 AND NOT EXISTS(SELECT FROM marketlens_import.character_armory_profiles
 WHERE identity_id IS DISTINCT FROM CASE WHEN character_id IN (4,11) THEN NULL ELSE character_id END)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
}
