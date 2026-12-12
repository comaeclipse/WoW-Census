#!/usr/bin/env python3
"""Deploy (or roll back) the server-wide PostgreSQL budget (checklist item 4).

Deploy, under the data-refresh lock, from the directory holding this script,
manifest.json and every artifact it pins:

 1. verify artifact hashes and that the live wcworker/wcingest are the expected ones;
 2. record the before-state (role settings, limits, memberships, pg_hba/pg_ident,
    worker env files) and write rollback.sql, the exact inverse of the role changes;
 3. stop the worker (cancels its queries), check the 12 GiB start guard + 128 MiB,
    stop wcingest, release their leases;
 4. apply migration 1037 by version and checksum, then apply-pg-budget.sql, in one
    transaction (500 ms lock / 3.5 s statement timeouts);
 5. let wc_worker_su / wc_maint_su log in by peer map (pg_hba, pg_ident, reload) and
    check each logs in and becomes postgres;
 6. point the worker at them (DATABASE_URL, WC_MAINT_URL) and add the budget env;
 7. install both binaries (previous ones kept), start, check /metrics and that the
    worker's sessions are wc_worker_su/wc_maint_su and ingest's wc_ingest.
Any failure after step 3 restores everything and restarts the previous binaries.

--rollback restores binaries, env files, pg_hba/pg_ident and runs rollback.sql.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import time
import urllib.request

ROOT = Path(__file__).resolve().parent
PSQL = ['sudo', '-u', 'postgres', 'psql', '-XqAt', '-p', '5433', '-d', 'marketlens', '-v', 'ON_ERROR_STOP=1']
BINARIES = {'wcworker': ('/srv/wcstaging/wcworker', 'wcstaging-worker', 8094),
            'wcingest': ('/srv/wcstaging/wcingest', 'wcingest', 8093)}
START_FLOOR = 12 * 2**30
RESERVE = 128 * 2**20
MIGRATION = '1037_resource_budget.sql'
PG = Path('/etc/postgresql/16/replica')
FILES = {'pg_hba.conf': PG / 'pg_hba.conf', 'pg_ident.conf': PG / 'pg_ident.conf',
         'worker.env': Path('/srv/wcstaging/env'), 'worker-budget.env': Path('/etc/wowcensus/worker-budget.env')}
ROLES = ['wc_web', 'wc_ingest', 'wc_worker', 'wc_maint', 'go_replica', 'wowcensus', 'wc_worker_su', 'wc_maint_su']
NEW_ROLES = ['wc_worker_su', 'wc_maint_su']
HBA_LINE = 'local   all             wc_worker_su,wc_maint_su                peer map=wcworker\n'
IDENT_LINES = 'wcworker        postgres                wc_worker_su\nwcworker        postgres                wc_maint_su\n'
SOCKET = 'postgres:///marketlens?host=/var/run/postgresql&port=5433&user='
BUDGET_ENV = 'WC_POOL_MAX=4\nWC_MAINT_POOL_MAX=3\nWC_HEAVY_SLOTS=2\nWC_TEMP_BUDGET_GIB=4\n'


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def sql(body, db_args=None):
    return subprocess.run(db_args or PSQL, input=body, text=True, capture_output=True, check=True).stdout.strip()


def free():
    st = os.statvfs('/var/lib/postgresql')
    return st.f_bavail * st.f_frsize


def quote(v):
    return "'" + v.replace("'", "''") + "'"


def ident(v):
    return '"' + v.replace('"', '""') + '"'


def install(src, target):
    nxt = target + '.next'
    shutil.copy2(src, nxt)
    shutil.chown(nxt, 'postgres', 'postgres')
    os.chmod(nxt, 0o755)
    os.replace(nxt, target)


def ready(port):
    for _ in range(40):
        try:
            with urllib.request.urlopen(f'http://127.0.0.1:{port}/metrics', timeout=2) as r:
                if r.status == 200:
                    return True
        except OSError:
            time.sleep(.5)
    return False


def before_state():
    roles = json.loads(sql("""SELECT coalesce(json_agg(json_build_object('name', r.rolname, 'connlimit', r.rolconnlimit,
        'config', coalesce((SELECT s.setconfig FROM pg_db_role_setting s WHERE s.setrole = r.oid AND s.setdatabase = 0), '{}'),
        'db_config', (SELECT count(*) FROM pg_db_role_setting s WHERE s.setrole = r.oid AND s.setdatabase <> 0),
        'member_of', ARRAY(SELECT g.rolname FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid ORDER BY 1))), '[]')
        FROM pg_roles r WHERE r.rolname = ANY (ARRAY[%s])""" % ','.join(map(quote, ROLES))))
    return {'roles': {r['name']: r for r in roles},
            'migration_1037': sql('SELECT checksum FROM wc.schema_migrations WHERE version=1037'),
            'files': {k: sha(p) for k, p in FILES.items()}}


def rollback_sql(state):
    out = ['BEGIN;', "SET LOCAL lock_timeout = '2s';"]
    for name in ROLES:
        r = state['roles'].get(name)
        if r is None:
            if name in state['created']:
                out.append(f'DROP ROLE IF EXISTS {ident(name)};')
            continue
        if r['db_config']:
            raise SystemExit(f'{name} has per-database settings; rollback generator does not cover them')
        out.append(f'ALTER ROLE {ident(name)} CONNECTION LIMIT {int(r["connlimit"])};')
        out.append(f'ALTER ROLE {ident(name)} RESET ALL;')
        for item in r['config']:
            key, _, value = item.partition('=')
            rhs = value if key == 'search_path' else quote(value)
            out.append(f'ALTER ROLE {ident(name)} SET {key} = {rhs};')
        if name in ('wc_worker', 'wc_maint') and 'pg_monitor' not in r['member_of']:
            out.append(f'REVOKE pg_monitor FROM {ident(name)};')
    if not state['migration_1037']:
        out.append('DELETE FROM wc.schema_migrations WHERE version = 1037;')
    out.append('COMMIT;')
    return '\n'.join(out) + '\n'


def edit_files():
    hba = FILES['pg_hba.conf'].read_text()
    anchor = next(l for l in hba.splitlines(keepends=True) if l.split()[:4] == ['local', 'all', 'all', 'peer'])
    if HBA_LINE not in hba:
        FILES['pg_hba.conf'].write_text(hba.replace(anchor, HBA_LINE + anchor, 1))
    idt = FILES['pg_ident.conf'].read_text()
    if 'wc_worker_su' not in idt:
        FILES['pg_ident.conf'].write_text(idt.rstrip('\n') + '\n' + IDENT_LINES)
    sql('SELECT pg_reload_conf();')
    time.sleep(1)
    for role in NEW_ROLES:
        got = subprocess.run(['sudo', '-u', 'postgres', 'psql', '-XqAt', f'host=/var/run/postgresql port=5433 dbname=marketlens user={role}',
                              '-c', 'SELECT session_user || \'|\' || current_user'], text=True, capture_output=True, check=True).stdout.strip()
        if got != role + '|postgres':
            raise RuntimeError(f'{role} login check: {got!r}')
    env = FILES['worker.env'].read_text().splitlines()
    out = []
    for line in env:
        if line.startswith('DATABASE_URL='):
            line = 'DATABASE_URL=' + SOCKET + 'wc_worker_su'
        if line.startswith('WC_MAINT_URL='):
            continue
        out.append(line)
    out.append('WC_MAINT_URL=' + SOCKET + 'wc_maint_su')
    FILES['worker.env'].write_text('\n'.join(out) + '\n')
    budget = FILES['worker-budget.env'].read_text()
    if 'WC_HEAVY_SLOTS' not in budget:
        FILES['worker-budget.env'].write_text(budget.rstrip('\n') + '\n' + BUDGET_ENV)


def restore_files_and_roles():
    for k, p in FILES.items():
        shutil.copy2(ROOT / (k + '.before-budget'), p)
    sql('SELECT pg_reload_conf();')
    sql((ROOT / 'rollback.sql').read_text())


def sessions_ok():
    for _ in range(30):
        got = sql("SELECT string_agg(DISTINCT usename, ',' ORDER BY usename) FROM pg_stat_activity WHERE application_name = 'wcworker'")
        ing = sql("SELECT count(*) FROM pg_stat_activity WHERE usename = 'wc_ingest'")
        if got and set(got.split(',')) <= set(NEW_ROLES) and 'wc_worker_su' in got and int(ing) > 0:
            return True
        time.sleep(1)
    return False


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--rollback', action='store_true')
    args = ap.parse_args()
    m = json.loads((ROOT / 'manifest.json').read_text())
    for name, digest in m['files'].items():
        if sha(ROOT / name) != digest:
            raise SystemExit('artifact checksum mismatch: ' + name)
    for name, (target, _, _) in BINARIES.items():
        want = m['files'][name] if args.rollback else m['expected_live'][name]
        if sha(target) != want:
            raise SystemExit(f'{target} is not the expected binary; refusing')
        if args.rollback and sha(ROOT / (name + '.before')) != m['expected_live'][name]:
            raise SystemExit('verified rollback binary missing: ' + name)
    units = [u for _, u, _ in BINARIES.values()]
    active = {u: subprocess.run(['systemctl', 'is-active', '--quiet', u]).returncode == 0 for u in units}
    owners = [socket.gethostname() + ':' + subprocess.check_output(['systemctl', 'show', u, '-p', 'MainPID', '--value'], text=True).strip() for u in units]

    if not args.rollback:
        if (ROOT / 'before-state.json').exists():
            raise SystemExit('before-state.json exists: a deploy already ran here; roll back or inspect first')
        state = before_state()
        if state['migration_1037']:
            raise SystemExit('1037 already applied; refusing')
        state['created'] = [r for r in NEW_ROLES if r not in state['roles']]
        if len(state['created']) != len(NEW_ROLES):
            raise SystemExit('wc_worker_su/wc_maint_su already exist; refusing')
        for k, p in FILES.items():
            shutil.copy2(p, ROOT / (k + '.before-budget'))
        (ROOT / 'rollback.sql').write_text(rollback_sql(state))
        (ROOT / 'before-state.json').write_text(json.dumps(state, indent=2))

    changed = False
    replaced = []
    try:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        if not args.rollback and free() < START_FLOOR + RESERVE:
            raise SystemExit('start guard plus 128 MiB reserve unavailable')
        subprocess.run(['systemctl', 'stop', 'wcingest'], check=True)
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");COMMIT;")
        if args.rollback:
            restore_files_and_roles()
            for name, (target, _, _) in BINARIES.items():
                install(ROOT / (name + '.before'), target)
        else:
            version, label = MIGRATION[:-4].split('_', 1)
            changed = True
            sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
                "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));\n" + (ROOT / MIGRATION).read_text() +
                "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES(" + version + ',' + quote(label) + ',' + quote(m['files'][MIGRATION]) + ');\n' +
                (ROOT / 'apply-pg-budget.sql').read_text() + '\nCOMMIT;')
            edit_files()
            for name, (target, _, _) in BINARIES.items():
                backup = ROOT / (name + '.before')
                if not backup.exists():
                    shutil.copy2(target, backup)
                if sha(backup) != m['expected_live'][name]:
                    raise RuntimeError('backup differs: ' + name)
                install(ROOT / name, target)
                replaced.append(name)
    except BaseException:
        if not args.rollback and changed:
            for name in replaced:
                install(ROOT / (name + '.before'), BINARIES[name][0])
            restore_files_and_roles()
        raise
    finally:
        for u in reversed(units):
            if active[u]:
                subprocess.run(['systemctl', 'start', u], check=True)
    bad = [n for n, (_, u, port) in BINARIES.items() if active[u] and not ready(port)]
    if not args.rollback and not bad and not sessions_ok():
        bad = ['sessions']
    if bad and not args.rollback:
        subprocess.run(['systemctl', 'stop', *units], check=True)
        try:
            for name in BINARIES:
                install(ROOT / (name + '.before'), BINARIES[name][0])
            restore_files_and_roles()
        finally:
            for u in reversed(units):
                if active[u]:
                    subprocess.run(['systemctl', 'start', u], check=True)
        raise SystemExit('not ready: ' + ','.join(bad) + '; previous binaries, files and roles restored')
    print(json.dumps({'rollback': args.rollback, 'source_commit': m['source_commit'],
                      'live': {n: sha(t) for n, (t, _, _) in BINARIES.items()}, 'free_bytes': free(),
                      'roles': before_state()['roles'] if not args.rollback else None}))


if __name__ == '__main__':
    main()
