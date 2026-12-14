"""Publish one PC-calculated daily discovery snapshot through the existing Go connection."""
import datetime as dt
import hashlib
import msvcrt
import os
import shutil
import time
import traceback

from backup import ID, checked_generation, verify_files, wsl
from capture import ROOT, GIB, SYSTEM, sql

# Alphabetical order is part of the 2068 publication contract.
REFERENCE = {
    'classic': 123167, 'classic-beta': 179921, 'classic-progression': 1417804,
    'forever': 5973704, 'hardcore': 41924, 'mop-classic': 416382,
    'retail': 17076059, 'sod': 16974,
}
BASELINE = int(dt.datetime(2026, 12, 11, 12, 23, tzinfo=dt.timezone.utc).timestamp())


def parse(lines, earliest, latest):
    rows = {'reference': {}, 'discovered': {}}
    stamps = set()
    for line in lines:
        kind, ed, value, stamp = line.split('|')
        if (kind not in rows or ed not in REFERENCE or ed in rows[kind]
                or not value.isdecimal() or not stamp.isdecimal() or not 0 < int(value) <= 2**63-1):
            raise ValueError('invalid discovery row')
        rows[kind][ed] = int(value)
        if kind == 'reference':
            if int(stamp) != BASELINE:
                raise ValueError('historical reference timestamp changed')
        else:
            stamps.add(int(stamp))
    if rows['reference'] != REFERENCE or sum(REFERENCE.values()) != 25245935:
        raise ValueError('unexpected PHP reference')
    data = rows['discovered']
    if data.keys() != REFERENCE.keys() or len(stamps) != 1:
        raise ValueError('incomplete snapshot')
    epoch, = stamps
    if not earliest <= epoch <= latest:
        raise ValueError('outside backup time bounds')
    return epoch, data


def receipt(stamp, digest):
    # Check system and verification receipt before any publication.
    if not ID.fullmatch(stamp):
        raise ValueError('invalid generation')
    result = sql(f"""SELECT system_identifier,digest,floor(extract(epoch FROM captured))::bigint,
      ceil(extract(epoch FROM verified))::bigint
      FROM pg_control_system(),wc_capacity.backup_status WHERE singleton
      AND generation='{stamp}' AND NOT pg_is_in_recovery()
      AND verified>=captured AND captured>now()-interval '36 hours';""")
    system, expected, start, end = result.split('|')
    if system != SYSTEM or expected != digest:
        raise RuntimeError('unverified backup or unexpected primary')
    return int(start), int(end)


def publish(stamp, digest):
    lo, hi = receipt(stamp, digest)
    path = ROOT / f'discovery-{stamp}.tsv'
    epoch, counts = parse(path.read_text(encoding='ascii').splitlines(), lo, hi)
    vals = ','.join(str(counts[k]) for k in sorted(REFERENCE))
    ack = sql(f"""BEGIN;
        SET LOCAL lock_timeout='250ms';
        SET LOCAL statement_timeout='3s';
        SELECT extract(epoch FROM wc.publish_home_discovery(to_timestamp({epoch}),ARRAY[{vals}]::bigint[]))::bigint
        FROM pg_control_system() WHERE system_identifier={SYSTEM} AND NOT pg_is_in_recovery();
        COMMIT;""")
    if ack != str(epoch):
        raise RuntimeError('publication not acknowledged')
    print('Published', stamp, epoch, sum(counts.values()), flush=True)
    for ed in sorted(REFERENCE):
        print(ed, counts[ed], 'change since Dec 11', counts[ed]-REFERENCE[ed])
    (ROOT/'discovery-latest.txt').write_text(f'{stamp} {epoch}\n')
    failure = ROOT/'discovery-failed.txt'
    if failure.exists():
        failure.replace(ROOT/'discovery-previous-failure.txt')


def calculate(stamp):
    dest = ROOT/stamp
    if not checked_generation(dest) or not (dest/'VERIFIED').stat().st_size:
        raise RuntimeError('incomplete generation')
    if shutil.disk_usage(ROOT).free < (dest/'pg/pg_wal.tar').stat().st_size + 12*GIB:
        raise RuntimeError('insufficient PC reserve for optional discovery')
    digest = verify_files(dest)
    receipt(stamp, digest)
    try:
        wsl('restore.sh', stamp, 'discovery', digest)
    finally:
        # release.sh refuses an active, unverified or mismatched workspace.
        wsl('release.sh', stamp, 'discovery')
    if digest != hashlib.sha256((dest/'SHA256SUMS').read_bytes()).hexdigest():
        raise RuntimeError('inventory changed during calculation')
    publish(stamp, digest)


def run():
    deadline = time.monotonic()+3*3600
    while True:
        with (ROOT/'scheduled.lock').open('a+b') as lock:
            try:
                msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
            except OSError:
                pass
            else:
                stamp = (ROOT/'LATEST').read_text().strip()
                if not ID.fullmatch(stamp):
                    raise RuntimeError('bad LATEST marker')
                when = dt.datetime.strptime(stamp,'%Y%m%dT%H%M%SZ').replace(tzinfo=dt.timezone.utc)
                age = (dt.datetime.now(dt.timezone.utc)-when).total_seconds()
                if 0 <= age <= 12*3600 and not (ROOT/'FAILED').exists():
                    done = ROOT/'discovery-latest.txt'
                    if done.exists() and done.read_text().startswith(stamp+' '):
                        print('Already published',stamp)
                        return
                    calculate(stamp)
                    return
        if time.monotonic() >= deadline:
            raise RuntimeError('no fresh verified daily backup available')
        time.sleep(60)


def alert():
    msg = 'Daily homepage discovery failed. Check PC discovery.log and verified backup. Last complete snapshot retained.'
    (ROOT/'discovery-failed.txt').write_text(dt.datetime.now(dt.timezone.utc).isoformat()+' '+msg)
    if sql('SELECT system_identifier FROM pg_control_system()') == SYSTEM:
        sql("INSERT INTO wc.alert_event(source,entity,summary) VALUES ('discovery','homepage','"+msg+"');")


if __name__ == '__main__':
    with (ROOT/'discovery.log').open('a', buffering=1) as log:
        os.dup2(log.fileno(), 1)
        os.dup2(log.fileno(), 2)
        print('started', dt.datetime.now(dt.timezone.utc), flush=True)
        try:
            run()
        except Exception:
            traceback.print_exc()
            alert()
            raise
