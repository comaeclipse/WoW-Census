"""Independent verified edition checker for standard editions, never writes.
Fails closed on merge lineage, Forever, incomplete windows or drift. Does not
certify facets, current realm, regional, collection or overall coverage.
Run with the review-impact script beside this file on the PG16 host.
"""
import collections
import hashlib
import pathlib
import runpy
import sys
import time

helpers = runpy.run_path(str(pathlib.Path(__file__).with_name('rolling-review-impact.py')))
connect, admit = helpers['connect'], helpers['admit']

# Read the actual timestamps for a bounded page of identities. Compare direct
# Python sets with the worker's compressed bitmaps and contribution counters.
FACTS = """
WITH roots AS MATERIALIZED (
 SELECT id FROM wc.character_identity WHERE edition=%(ed)s AND id>%(after)s
 AND id<=%(high)s ORDER BY id LIMIT %(batch)s
), bindings AS MATERIALIZED (
 SELECT r.id,b.game,b.source_game,b.character_key FROM roots r
 JOIN ingest_character_identity b ON b.identity_id=r.id AND b.source_game=%(ed)s
 UNION ALL
 SELECT r.id,l.game,l.source_game,l.character_key FROM roots r
 JOIN wc.legacy_identity l ON l.id=r.id AND l.source_game=%(ed)s
 WHERE NOT EXISTS (SELECT FROM ingest_character_identity n
 WHERE (n.game,n.source_game,n.character_key)=(l.game,l.source_game,l.character_key))
), raw AS MATERIALIZED (
 SELECT b.* FROM bindings b JOIN datasets d USING(game,source_game)
), prof AS MATERIALIZED (
 SELECT p.identity_id id,p.source_game,p.region,p.character_id,p.last_login_at
 FROM roots r JOIN character_armory_profiles p ON p.identity_id=r.id AND p.source_game=%(ed)s
), sellers AS MATERIALIZED (
 SELECT s.* FROM roots r JOIN ingest_seller_observations s ON s.identity_id=r.id AND s.source_game=%(ed)s
), obs AS (
 SELECT id,unnest(array[c.first_seen,c.last_seen])/86400 d FROM raw
 JOIN characters c USING(game,source_game,character_key)
 UNION ALL SELECT id,o.day FROM raw JOIN character_observations o USING(game,source_game,character_key)
 UNION ALL SELECT id,l.observed_at/86400 FROM raw JOIN character_location_observations l USING(game,source_game,character_key)
 UNION ALL SELECT id,last_login_at::date-date '1970-01-01' FROM prof
 UNION ALL SELECT p.id,(s.profile_json->>'last_login_timestamp')::bigint/86400000
 FROM prof p JOIN character_armory_snapshots s USING(source_game,region,character_id)
 WHERE s.profile_json->>'last_login_timestamp' ~ '^[0-9]{1,16}$'
 UNION ALL SELECT r.id,i.captured_at/86400 FROM roots r JOIN character_inspects i
 ON i.identity_id=r.id AND i.source_game=%(ed)s
 UNION ALL SELECT r.id,g.last_login_at::date-date '1970-01-01' FROM roots r
 JOIN ingest_guild_member_observations g ON g.identity_id=r.id AND g.source_game=%(ed)s
 UNION ALL SELECT s.identity_id,unnest(array[s.first_seen,s.last_seen])/86400 FROM sellers s
 UNION ALL SELECT s.identity_id,h.stamp/86400 FROM sellers s JOIN ingest_seller_history h
 USING(source_game,game,owner,observed_at)
)
SELECT r.id,array_agg(DISTINCT o.d) FILTER(WHERE o.d>0 AND o.d<=%(today)s)
 FROM roots r LEFT JOIN obs o USING(id) GROUP BY r.id ORDER BY r.id
"""


def snapshot(cur, ed, review=False):
    cur.execute("""select current_date-date '1970-01-01',max(id),count(*),count(merged_into),
    (select done from wc.rolling_edition_bootstrap where edition=%s),
    (select count(*) from wc.rolling_gap where edition in ('*',%s)),
    (select count(*) from wc.feed_pending where edition=%s and consumer='rolling_activity'),
    (select count(*) from wc.rolling_member where edition=%s and next_day<=current_date-date '1970-01-01')
    from wc.character_identity where edition=%s""", (ed,)*5)
    state = cur.fetchone()
    print('day high roots merged done gaps pending due', state,flush=True)
    if not state[4] or state[3] or any(state[6:]) or (state[5] and not review):
        raise RuntimeError('uncertified state')
    cur.execute("""select writer from wc.rolling_gap where edition=%s and source='character_armory_snapshots'
      order by writer""",(ed,))
    tickets=tuple(r[0] for r in cur)
    if len(tickets)!=state[5]:
        raise RuntimeError('unrelated gap or concurrent change')
    state+= (tickets,)
    cur.execute("""select n7,p7,n30,p30,n60,nall,pall from wc.rolling_totals
    where kind='edition' and key=edition and edition=%s""",(ed,))
    totals = tuple(map(int,cur.fetchone()))
    cur.execute("""select span,day,sum(n) from wc.rolling_cohort c join wc.rolling_scope s on c.scope=s.id
    where s.kind='edition' and s.edition=%s and s.key=s.edition and
    (span<>'day' or day between %s-59 and %s) group by 1,2 having sum(n)<>0""",(ed,state[0],state[0]))
    return state,totals,{(k,d):int(n) for k,d,n in cur}


def verify(ed, review=False):
    if ed not in ('hardcore','sod','classic','classic-progression','classic-beta','mop-classic','retail'):
        raise ValueError('standard pilot only')
    db,cur=connect()
    state,actual,hist=snapshot(cur,ed,review)
    day,high=state[:2]
    after=examined=0
    batch=256
    sums=[0]*7
    bins=collections.Counter()
    while after<high:
        admit(cur)
        try:
            cur.execute(FACTS,dict(ed=ed,after=after,high=high,batch=batch,today=day))
            rows=cur.fetchall()
        finally:
            cur.execute("select pg_advisory_unlock_all()")
        if not rows:
            raise RuntimeError('identity range changed')
        for after,days in rows:
            examined+=1
            if not days:
                continue
            days=set(days)
            bins['all',min(days)]+=1
            for d in days:
                if d>=day-59:
                    bins['day',d]+=1
            for i,(lo,hi) in enumerate([(0,6),(7,13),(0,29),(30,59),(0,59),(0,day),(30,day)]):
                match=[d for d in days if lo<=day-d<=hi]
                if match:
                    sums[i]+=1
                    if i in (0,2):
                        bins[str(hi+1),min(match)]+=1
        time.sleep(.06)
    if examined!=state[2] or snapshot(cur,ed,review)!=(state,actual,hist):
        raise RuntimeError('source or result moved, defer certification')
    diff=sum(hist.get(k,0)!=bins[k] for k in hist.keys()|bins.keys())
    print(ed,examined,'reference',sums,'production',actual,'bins',len(bins),'diff',diff)
    if tuple(sums)!=actual or diff:
        raise RuntimeError('parity failed')
    digest=hashlib.sha256(repr((ed,state,sums,sorted(bins.items()))).encode()).hexdigest()
    print('verified edition only',digest)
    print('verified snapshot writers',','.join(map(str,state[-1])))
    db.close()
    return day,high,sums,digest,state[-1]


if __name__=='__main__':
    verify(sys.argv[1],sys.argv[2:]==['--review-snapshots'])
