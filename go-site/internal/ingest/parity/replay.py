"""Local-only real-upload parity harness. Never connects to production.

Runs the actual legacy import-savedvariables-pg.py against a fresh schema-only
reference database, then native wcingest against wc_codex. Source uploads are
copied byte-for-byte and checked against their original receipt hashes.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

import psycopg2

REPO = Path(__file__).resolve().parents[4]
DEFAULT_IDS = [
    "8c1f604b-9842-44e9-b179-4438d8b35d6e",  # Retail EU; accents/cross-realm
    "1416cd05-e410-4755-b304-04b1dffa8e87",  # Forever EU, live identity
    "01824efa-6229-4693-8a67-9b2043211527",  # Classic Era EU
]
TABLES = [
    "characters", "character_observations", "pop_samples", "population_sweeps",
    "population_sweep_queries", "character_location_observations",
    "census_collection_realms", "datasets",
]


def command(args, *, env=None, log=None):
    result = subprocess.run(list(map(str, args)), cwd=REPO, env=env,
                            capture_output=True, text=True, encoding="utf-8")
    if log:
        log.write_text(result.stdout + result.stderr, encoding="utf-8")
    if result.returncode:
        raise RuntimeError(f"{Path(str(args[0])).name} failed: {(result.stderr or result.stdout)[-1800:]}")
    return result.stdout


def rows(database, table):
    with psycopg2.connect(host="127.0.0.1", port=5433, user="skarz", dbname=database,
                          options="-cdefault_transaction_read_only=on -cstatement_timeout=10000") as conn:
        with conn.cursor() as cur:
            cur.execute(f"SELECT * FROM marketlens_import.{table}")
            names = [c.name for c in cur.description]
            out = []
            for row in cur:
                value = dict(zip(names, row))
                # These legacy text columns contain JSON objects. Key order is
                # representation, not a difference in source facts or counters.
                if table == "pop_samples":
                    for field in ("classes", "races"):
                        if value[field] is not None:
                            value[field] = json.loads(value[field])
                out.append(json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":")))
            return sorted(out)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--native", type=Path, required=True)
    parser.add_argument("--stage", type=Path, required=True, help="retained companion stage holding receipts.json and game/")
    parser.add_argument("--run-dir", type=Path, required=True)
    parser.add_argument("--reference-db", default="wc_test_codex_python_parity")
    parser.add_argument("--native-db", default="wc_codex")
    parser.add_argument("--receipt", action="append", default=[])
    args = parser.parse_args()
    if args.native_db != "wc_codex" or not args.reference_db.startswith("wc_test_codex_"):
        raise ValueError("parity writes are restricted to Codex's local fixture databases")
    args.run_dir.mkdir(parents=True, exist_ok=True)
    manifest = json.loads((args.stage / "receipts.json").read_text(encoding="utf-8"))
    wanted = args.receipt or DEFAULT_IDS
    records = {r["receiptId"]: r for r in manifest if r["receiptId"] in wanted}
    if set(records) != set(wanted):
        raise ValueError("requested receipt is absent from the retained stage")
    samples = []
    source_rows = 0
    for rid in wanted:
        r = records[rid]
        relative = Path(f"_{r['edition']}_/WTF/Account/{rid}/SavedVariables/WoWCensus.lua")
        original = args.stage / "game" / relative
        body = original.read_bytes()
        digest = hashlib.sha256(body).hexdigest()
        if digest != r["sha256"] or len(body) != r["bytes"]:
            raise ValueError(f"original receipt hash/size mismatch: {rid}")
        buckets = json.loads(command(["node", "tools/export-realm-from-savedvariables.js", original, "--list-realms"]))
        for bucket in buckets:
            flavor = {"classic_era": "classic-era", "classic": "mop-classic", "anniversary": "tbc-anniversary"}.get(r["edition"], r["edition"])
            population = json.loads(command(["node", "tools/export-realm-from-savedvariables.js", original,
                                              f"--realm={bucket}", "--population", f"--flavor={flavor}"]))
            source_rows += sum(len(population.get(field, [])) for field in
                               ("characters", "observations", "samples", "sweeps", "sweepQueries", "locationObservations"))
        if source_rows > 10000:
            raise ValueError("parity fixture exceeds the 10,000 source-row budget")
        copied = args.run_dir / "game" / relative
        copied.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(original, copied)
        if hashlib.sha256(copied.read_bytes()).hexdigest() != digest:
            raise ValueError("staged copy hash mismatch")
        envelope = dict(source="companion", id=rid, edition=r["edition"], kind="wowcensus_save_v1",
                        payload=base64.b64encode(body).decode(), filename="WoWCensus.lua",
                        receipt=dict(id=rid, edition=r["edition"], kind="wowcensus", sha256=digest, zip_sha256=""))
        envelope_path = args.run_dir / f"{rid}.json"
        envelope_path.write_text(json.dumps(envelope), encoding="utf-8")
        samples.append(dict(receipt=rid, edition=r["edition"], sha256=digest, bytes=len(body),
                            original=str(original), envelope=str(envelope_path)))
    reference_dsn = f"host=127.0.0.1 port=5433 dbname={args.reference_db} user=skarz"
    command([sys.executable, "-B", "tools/import-savedvariables-pg.py", "--dsn", reference_dsn,
             "--game-root", args.run_dir / "game", "--archive", args.run_dir / "python-archive"],
            log=args.run_dir / "python-import.log")
    native_env = dict(os.environ, WC_INGEST_DATABASE_URL=f"postgres://wc_ingest@127.0.0.1:5433/{args.native_db}?sslmode=disable")
    with psycopg2.connect(host="127.0.0.1",port=5433,user="skarz",dbname=args.native_db) as c:
        with c.cursor() as q:
            q.execute("INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('codex_parity','codex','{character,guild}') ON CONFLICT(name) DO UPDATE SET enabled=true")
    for sample in samples:
        command([args.native, "validate", "-spool", args.run_dir / "spool", "-file", sample["envelope"]],
                env=native_env, log=args.run_dir / f"{sample['receipt']}-validate.log")
        command([args.native, "import", "-spool", args.run_dir / "spool", "-file", sample["envelope"]],
                env=native_env, log=args.run_dir / f"{sample['receipt']}-native.log")
    report = dict(samples=samples, source_rows_budgeted=source_rows, tables={}, differences={},
                  comparison="All legacy source columns; JSON object key order canonicalized in pop_samples classes/races.")
    for table in TABLES:
        old, new = rows(args.reference_db, table), rows(args.native_db, table)
        old_hash = hashlib.sha256("\n".join(old).encode()).hexdigest()
        new_hash = hashlib.sha256("\n".join(new).encode()).hexdigest()
        report["tables"][table] = dict(python_count=len(old), native_count=len(new), python_sha256=old_hash,
                                        native_sha256=new_hash, equal=old == new)
        if old != new:
            report["differences"][table] = dict(python_only=sorted(set(old) - set(new))[:5],
                                                native_only=sorted(set(new) - set(old))[:5])
    # A fresh spool represents a process/storage-stage replay, rather than an
    # in-memory duplicate. The database receipt must prevent every data rewrite
    # and feed version bump after the previous stage has completed.
    def state():
        with psycopg2.connect(host="127.0.0.1",port=5433,user="skarz",dbname=args.native_db,
                              options="-cdefault_transaction_read_only=on") as c:
            with c.cursor() as q:
                q.execute("SELECT consumer,kind,edition,key,version FROM wc.feed_pending ORDER BY 1,2,3,4")
                feed = q.fetchall()
                q.execute("SELECT source,source_receipt_id,content_sha256,rows_changed FROM marketlens_import.ingest_receipts ORDER BY 1,2")
                receipts = q.fetchall()
                q.execute("SELECT sha256,bytes FROM marketlens_import.local_source_files ORDER BY 1")
                ledger = q.fetchall()
                return feed,receipts,ledger
    before=state()
    for sample in samples:
        command([args.native,"import","-spool",args.run_dir/"duplicate-spool","-file",sample["envelope"]],env=native_env)
    report["duplicate_replay_unchanged"] = before == state()
    report["feed_keys_observed"] = len(before[0])
    with psycopg2.connect(reference_dsn) as c:
        with c.cursor() as q:
            q.execute("SELECT sha256,bytes FROM marketlens_import.local_source_files ORDER BY 1")
            report["source_hash_size_ledger_equal"] = q.fetchall() == before[2]
    report_path = args.run_dir / "parity-report.json"
    report_path.write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
    print(json.dumps(dict(report=str(report_path), tables=report["tables"], differences=list(report["differences"]))))
    if report["differences"] or not report["duplicate_replay_unchanged"] or not report["source_hash_size_ledger_equal"] or not report["feed_keys_observed"]:
        raise SystemExit(1)
    # Keep evidence rows, but do not leave a deliberately undrained fixture
    # consumer enabled: it would eventually trip the worker's age guard.
    with psycopg2.connect(host="127.0.0.1",port=5433,user="skarz",dbname=args.native_db) as c:
        with c.cursor() as q:
            q.execute("UPDATE wc.feed_consumer SET enabled=false WHERE name='codex_parity'")


if __name__ == "__main__":
    main()
