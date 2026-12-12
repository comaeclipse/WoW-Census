#!/usr/bin/env python3
"""Retire two nonunique prefix indexes only after exact catalog equivalence.
Retain wider indexes; save original DDL and bounded real-data plans. No rebuild.
Run under the data-refresh maintenance lock. No source/serving rows are removed.
"""
import json
from pathlib import Path
import subprocess

ROOT=Path('/var/lib/wowcensus-maintenance/architecture-recovery/production-integration')
PSQL=['sudo','-u','postgres','psql','-XqAt','-p','5433','-d','marketlens','-v','ON_ERROR_STOP=1']
def sql(body):return subprocess.check_output(PSQL+['-c',body],text=True).strip()
PAIRS=[('characters_source_game','characters_source_name_lookup'),('local_auction_snapshots_item','ingest_auction_item_name')]
catalog=json.loads(sql("""SELECT json_object_agg(c.relname,json_build_object('table',i.indrelid,'valid',i.indisvalid,'ready',i.indisready,'unique',i.indisunique,
 'keys',i.indkey::text,'classes',i.indclass::text,'collations',i.indcollation::text,'options',i.indoption::text,
 'predicate',pg_get_expr(i.indpred,i.indrelid),'expressions',pg_get_expr(i.indexprs,i.indrelid),'ddl',pg_get_indexdef(i.indexrelid),'bytes',pg_relation_size(i.indexrelid),
 'constraint',EXISTS(SELECT 1 FROM pg_constraint WHERE conindid=i.indexrelid))) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid
 WHERE i.indexrelid IN ('marketlens_import.characters_source_game'::regclass,'marketlens_import.characters_source_name_lookup'::regclass,
 'marketlens_import.local_auction_snapshots_item'::regclass,'marketlens_import.ingest_auction_item_name'::regclass)"""))
for old,new in PAIRS:
 a,b=catalog[old],catalog[new]
 if not a['valid'] or not a['ready'] or not b['valid'] or not b['ready'] or a['unique'] or a['constraint'] or a['table']!=b['table']:
  raise SystemExit('Index validity/constraint mismatch')
 if any(x['predicate'] or x['expressions'] for x in (a,b)):raise SystemExit('Partial/expression index refused')
 for key in ('keys','classes','collations','options'):
  prefix=a[key].split()
  if prefix!=b[key].split()[:len(prefix)]:raise SystemExit('Index semantic prefix differs: '+key)
QUERIES=[
 "SELECT source_game,name FROM marketlens_import.characters WHERE source_game='classic-beta' ORDER BY name LIMIT 200",
 "SELECT source_game FROM marketlens_import.characters WHERE source_game='classic-beta' LIMIT 200",
 "SELECT source_game,item_id,captured_at FROM marketlens_import.local_auction_snapshots WHERE source_game='forever' AND item_id=13064 ORDER BY captured_at DESC LIMIT 10",
 "SELECT count(*) FROM (SELECT 1 FROM marketlens_import.local_auction_snapshots WHERE source_game='forever' AND item_id=13064 LIMIT 200) q"]
def plans():return [json.loads(sql("SET statement_timeout='3500ms'; SET lock_timeout='500ms';EXPLAIN(ANALYZE,BUFFERS,FORMAT JSON) "+q))[0] for q in QUERIES]
result={'indexes':catalog,'queries':QUERIES,'before':plans()}
(ROOT/'covered-index-retirement.json').write_text(json.dumps(result,indent=2))
for old,_ in PAIRS:
 subprocess.run(PSQL+['-c',"SET lock_timeout='500ms'; SET statement_timeout='15s'",'-c',"DROP INDEX CONCURRENTLY marketlens_import."+old],check=True,capture_output=True,text=True)
result['after']=plans()
result['retired_bytes']=sum(catalog[old]['bytes'] for old,_ in PAIRS)
(ROOT/'covered-index-retirement.json').write_text(json.dumps(result,indent=2))
print(json.dumps({'retired_bytes':result['retired_bytes'],'before_ms':[p['Execution Time'] for p in result['before']],
 'after_ms':[p['Execution Time'] for p in result['after']]}))
