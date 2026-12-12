#!/usr/bin/env python3
"""Prove a committed duplicate metadata notification invokes no census apply.
Temporarily lease other collection keys; never disable change capture or discard
versions. Pause the source service briefly to isolate the function call count.
Run under data-refresh lock. This is not the full ingestion acceptance test.
"""
import argparse
import json
from pathlib import Path
import subprocess
import time

PSQL=['sudo','-u','postgres','psql','-XqAt','-p','5433','-d','marketlens','-v','ON_ERROR_STOP=1']
ROOT=Path('/var/lib/wowcensus-maintenance/architecture-recovery/production-integration')
parser=argparse.ArgumentParser();parser.add_argument('--populated',action='store_true');args=parser.parse_args()
EDITION='mop-classic' if args.populated else 'retail'
GAME='realm:eu:mop-classic:Everlook-Horde' if args.populated else 'realm:us:retail:Trollbane'
def sql(body):
    # Values come from the two fixed canary scopes, never arbitrary SQL input.
    body=body.replace('realm:us:retail:Trollbane',GAME).replace("'retail'","'"+EDITION+"'")
    return subprocess.check_output(PSQL+['-c',body],text=True).strip()
def snap():return json.loads(sql("""SELECT json_build_object(
 'calls',(SELECT coalesce(sum(calls),0) FROM pg_stat_statements WHERE query LIKE 'SELECT wc.census_apply(%'),
 'applied',(SELECT applied_at FROM wc.census_collection_applied WHERE edition='retail' AND game='realm:us:retail:Trollbane'),
 'pending',EXISTS(SELECT 1 FROM wc.feed_pending WHERE consumer='census_collections' AND edition='retail' AND key='realm:us:retail:Trollbane'),
 'cursor',EXISTS(SELECT 1 FROM wc.census_collection_cursor WHERE edition='retail' AND game='realm:us:retail:Trollbane'))"""))
subprocess.run(['systemctl','stop','wcingest'],check=True)
try:
 sql("SET lock_timeout='500ms';UPDATE wc.feed_pending SET lease_owner='collection-noop-canary',lease_until=now()+interval '45 seconds',claimed_version=NULL WHERE consumer='census_collections' AND key<>'realm:us:retail:Trollbane'")
 time.sleep(4.5) # let a previously claimed bounded page finish
 if sql("SELECT count(*) FROM wc.feed_pending WHERE consumer='census' AND kind='character'")!='0':raise RuntimeError('Foreground census work prevents isolated canary')
 before=snap()
 if before['applied'] is None or before['pending'] or before['cursor']:raise RuntimeError('Canary scope is not complete')
 members=int(sql("SELECT count(*) FROM (SELECT 1 FROM wc.census_member_s WHERE edition='retail' AND game=(SELECT id FROM wc.word WHERE w='realm:us:retail:Trollbane') LIMIT 201) q"))
 if args.populated and members==0:raise RuntimeError('Populated canary has no current members')
 started=time.monotonic()
 sql("SELECT wc.feed_emit('collection','retail',ARRAY['realm:us:retail:Trollbane'])")
 deadline=time.monotonic()+15
 while True:
  after=snap()
  if not after['pending']:break
  if time.monotonic()>deadline:raise RuntimeError('Canary not consumed within budget; check resource guards')
  time.sleep(.2)
 result={'scope':GAME,'empty_scope':not args.populated,'members_checked_lower_bound':members,'processing_ms':(time.monotonic()-started)*1000,
         'aggregate_apply_calls':after['calls']-before['calls'],'applied_at_unchanged':before['applied']==after['applied'],'cursor_created':after['cursor']}
 if result['aggregate_apply_calls']!=0 or not result['applied_at_unchanged'] or result['cursor_created']:raise RuntimeError('No-op canary recomputed or rewrote state')
 (ROOT/('collection-populated-noop-canary.json' if args.populated else 'collection-noop-canary.json')).write_text(json.dumps(result,indent=2));print(json.dumps(result))
finally:
 sql("UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE consumer='census_collections' AND lease_owner='collection-noop-canary'")
 subprocess.run(['systemctl','start','wcingest'],check=True)
