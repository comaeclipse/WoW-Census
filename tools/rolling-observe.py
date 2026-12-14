"""Read-only first UTC boundary check. Uses the existing maintenance job log."""
import datetime
import re
import sys
import time
import urllib.request

import psycopg2

PATH = {'classic':'classic','sod':'sod','hardcore':'hardcore','classic-progression':'tbc',
        'classic-beta':'forever-beta','mop-classic':'mop','retail':'retail','forever':'forever'}


def read_page(host,ed):
    req = urllib.request.Request(host+'/'+PATH[ed]+'/',headers={
        'Host':'wowcensus.io','User-Agent':'WoWCensus-production-check'})
    with urllib.request.urlopen(req,timeout=6) as response:
        body=response.read(4*1024*1024).decode()
        values=re.findall('class="seen-v".*?class="n">([^<]+)',body,re.S)
        if len(values)<3 or response.status!=200:
            raise ValueError('incomplete response')
        return tuple(int(s.replace(',','')) for s in values[:3]),response.headers.get('CF-Cache-Status')


def inspect(cur,day,ed):
    cur.execute("""SELECT t.nall,t.n30,t.n7,v.status,v.sampled,v.checked_at,
      EXISTS(SELECT FROM wc.realm_ready WHERE edition=r.edition),
      EXISTS(SELECT FROM wc.home_ready WHERE edition=r.edition),
      (SELECT count(*) FROM wc.rolling_member WHERE edition=r.edition AND next_day<=%s),
      (SELECT count(*) FROM wc.feed_pending WHERE edition=r.edition AND consumer='rolling_activity')
      FROM wc.rolling_ready r JOIN wc.rolling_totals t ON t.edition=r.edition AND t.kind='edition' AND t.key=t.edition
      JOIN wc.rolling_validation v ON v.day=r.day AND v.edition=r.edition
      WHERE r.edition=%s AND r.day=%s AND r.published""",(day,ed,day))
    row=cur.fetchone()
    if not row or row[3]!='ok' or row[4]<1 or any(row[8:]):
        print(ed,'waiting for renewal or drainage',row)
        return False
    a,_=read_page('http://127.0.0.1',ed)
    b,cache=read_page('https://wowcensus.io',ed)
    print(ed,'expected, status, sampled, checked, realm, home, due, pending',row,
          'origin',a,'public',b,cache)
    return row[:3]==a==b and cache=='HIT' and row[6] and row[7]


def main():
    day=int(sys.argv[1])
    if day not in (int(time.time()/86400),int(time.time()/86400)+1):
        raise ValueError('expected today or next UTC day')
    print('Target UTC day',day,flush=True)
    time.sleep(max(0,day*86400-time.time()-90))
    db=psycopg2.connect('dbname=marketlens port=5433 application_name=rolling-boundary')
    db.autocommit=True
    cur=db.cursor()
    cur.execute("""SET default_transaction_read_only=on; SET statement_timeout='1500ms';
     SET lock_timeout='150ms'; SET timezone='UTC';SET max_parallel_workers_per_gather=0""")
    cur.execute("""SELECT edition,day FROM wc.rolling_release WHERE published AND verified_only ORDER BY edition""")
    required=dict(cur.fetchall())
    if not required:
        raise RuntimeError('no published routes')
    print('initial certificates',required,flush=True)
    if time.time()<day*86400:
        cur.execute("""SELECT edition,count(*) FROM wc.rolling_member
            WHERE next_day<=%s GROUP BY edition""",(day,))
        print('scheduled due',cur.fetchall(),flush=True)
        time.sleep(max(0,day*86400-time.time()+5))
    pending=set(required)
    for i in range(90):
        print(datetime.datetime.now(datetime.timezone.utc).isoformat())
        for ed in sorted(pending):
            try:
                if inspect(cur,day,ed):
                    pending.remove(ed)
            except (OSError,ValueError,psycopg2.Error) as exc:
                print(ed,'deferred',str(exc)[:100])
        print('remaining',sorted(pending),flush=True)
        if not pending or '--once' in sys.argv:
            break
        time.sleep(60)
    cur.execute("""SELECT job,count(*),sum(rows_in),sum(ms),sum(wal_bytes),sum(temp_bytes),
      count(*) FILTER(WHERE NOT ok AND error LIKE 'deferred by resource guard%%'),
      count(*) FILTER(WHERE NOT ok AND coalesce(error,'') NOT LIKE 'deferred by resource guard%%') FROM wc.job_run
      WHERE started_at>=to_timestamp(%s) AND job IN ('rolling_expire','census_seen_windows',
      'home_activity_windows','census_realm_windows','companion_pull') GROUP BY job""",(day*86400,))
    print('interval totals job, calls, rows, ms, WAL and temp bytes, deferrals, failures',cur.fetchall())
    db.close()
    if pending:
        raise SystemExit('unverified editions: '+','.join(sorted(pending)))


if __name__=='__main__':
    main()
