#!/usr/bin/env python3
"""Install only the reviewed alert migrations; do not run unrelated migrations."""
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess

ROOT = Path(__file__).resolve().parent
PSQL = ['sudo', '-u', 'postgres', 'psql', '-X', '-p', '5433', '-d', 'marketlens', '-v', 'ON_ERROR_STOP=1']


def sql(statement):
    return subprocess.check_output(PSQL + ['-At'], input=statement.encode()).decode().strip()


manifest = json.loads((ROOT / 'manifest.json').read_text())
for filename, digest in manifest.items():
    if hashlib.sha256((ROOT / filename).read_bytes()).hexdigest() != digest:
        raise SystemExit('Checksum mismatch: ' + filename)
for filename in ['1033_alert_delivery.sql', '2038_ingest_alert_delivery.sql']:
    version, name = filename[:-4].split('_', 1)
    digest = manifest[filename]
    previous = sql(f'SELECT checksum FROM wc.schema_migrations WHERE version={int(version)};')
    if previous:
        if previous != digest:
            raise SystemExit('Existing migration differs: ' + filename)
        continue
    body = (ROOT / filename).read_text()
    sql("BEGIN; SET LOCAL lock_timeout='1000ms'; SET LOCAL statement_timeout='10s';"
        "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));" + body +
        f"\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES({int(version)},'{name}','{digest}'); COMMIT;")
    print('Applied', filename)

cfg = {}
for line in Path('/etc/wowcensus/secrets.env').read_text().splitlines():
    if '=' in line and not line.lstrip().startswith('#'):
        key, value = line.split('=', 1)
        parts = shlex.split(value)
        cfg[key.strip()] = parts[0] if parts else ''
if not cfg.get('RESEND_API_KEY') or not cfg.get('CONTACT_FROM'):
    raise SystemExit('Existing Resend key and sender required')
env = Path('/etc/wowcensus/alerts.env')
env.write_text('WC_ALERT_DATABASE_URL="postgresql:///marketlens?host=/var/run/postgresql&port=5433"\n'
               'WC_ALERT_TO="jordan.meeter@gmail.com"\n'
               'WC_ALERT_FROM=' + json.dumps(cfg['CONTACT_FROM']) + '\n')
os.chmod(env, 0o600)
shutil.copy2(ROOT / 'wcalert', '/srv/wcstaging/wcalert')
os.chmod('/srv/wcstaging/wcalert', 0o755)
for name in ['wcalert.service', 'wcalert.timer']:
    shutil.copy2(ROOT / name, '/etc/systemd/system/' + name)
    os.chmod('/etc/systemd/system/' + name, 0o644)
subprocess.run(['systemctl', 'daemon-reload'], check=True)

# Freeze a clearly labeled test payload in the same durable delivery table.
# Send-only Resend keys cannot query message delivery events: provider acceptance
# is recorded here; actual inbox receipt requires recipient confirmation.
if not sql("SELECT id FROM wc.alert_delivery WHERE payload->>'subject'='[TEST] WoWCensus production failure alerts' LIMIT 1;"):
    payload = json.dumps({'from': cfg['CONTACT_FROM'], 'to': ['jordan.meeter@gmail.com'],
                          'subject': '[TEST] WoWCensus production failure alerts',
                          'text': 'This is the authorized delivery test for WoWCensus production failure alerts. No failure is being reported by this test. Job failures and quarantined or repeatedly failing imports will arrive as bounded incident digests. Original ingestion receipts, queues and disk safeguards are preserved.'})
    sql("INSERT INTO wc.alert_delivery(payload) VALUES('" + payload.replace("'", "''") + "'::jsonb);")
subprocess.run(['systemctl', 'start', 'wcalert.service'], check=True)
print(sql("SELECT json_build_object('accepted_at',accepted_at,'provider_id',provider_id,'last_error',last_error) FROM wc.alert_delivery WHERE payload->>'subject'='[TEST] WoWCensus production failure alerts';"))

# Capture the existing incidents once, retaining their current diagnostic rows.
sql("""INSERT INTO wc.alert_event(source,entity,summary)
 SELECT 'job',job,'Existing incident at alert activation; inspect wc.job_alert.' FROM wc.job_alert a
 WHERE NOT EXISTS(SELECT 1 FROM wc.alert_event e WHERE e.source='job' AND e.entity=a.job)
 UNION ALL
 SELECT 'ingestion',submission_key,'Existing incident at alert activation; inspect marketlens_import.ingest_alert. Original bytes remain retained.' FROM marketlens_import.ingest_alert a
 WHERE NOT EXISTS(SELECT 1 FROM wc.alert_event e WHERE e.source='ingestion' AND e.entity=a.submission_key);""")
subprocess.run(['systemctl', 'enable', '--now', 'wcalert.timer'], check=True)
print('Enabled bounded production alert timer. Rollback: systemctl disable --now wcalert.timer; systemctl stop wcalert.service. Retain outbox tables.')
