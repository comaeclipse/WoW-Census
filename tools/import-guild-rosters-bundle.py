#!/usr/bin/env python3
"""Merge locally exported blizzard_guild_rosters JSONL.gz next to live PostgreSQL."""
import argparse
from datetime import datetime, timezone
import gzip
import json
from pathlib import Path
import time

import psycopg2
from psycopg2.extras import Json, execute_values


UPSERT_SQL = """INSERT INTO marketlens_import.blizzard_guild_rosters
  (source_game, region, realm_key, name_key, faction, members, fetched_at)
VALUES %s
ON CONFLICT (source_game, region, realm_key, name_key, faction) DO UPDATE SET
  members = excluded.members,
  fetched_at = excluded.fetched_at
WHERE marketlens_import.blizzard_guild_rosters.fetched_at < excluded.fetched_at
RETURNING (xmax = 0)::int AS inserted"""


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("bundles", type=Path, nargs="+")
    p.add_argument("--state", type=Path, required=True)
    p.add_argument("--dsn", default="dbname=marketlens user=postgres")
    p.add_argument("--batch-size", type=int, default=100)
    p.add_argument("--cleanup-bundle", action="store_true")
    args = p.parse_args()

    conn = psycopg2.connect(args.dsn, application_name="wowcensus-guild-roster-sync")
    counts = {"processed": 0, "inserted": 0, "updated": 0, "skipped_older": 0}
    state = {"phase": "importing", **counts, "updated_at": datetime.now(timezone.utc).isoformat()}

    def save_state():
        state.update(counts, updated_at=datetime.now(timezone.utc).isoformat())
        tmp = args.state.with_suffix(".tmp")
        tmp.write_text(json.dumps(state, indent=2), encoding="utf-8")
        tmp.replace(args.state)

    try:
        with conn.cursor() as cur:
            cur.execute("SELECT pg_try_advisory_lock(hashtext('guild-roster-bundle-push'))")
            if not cur.fetchone()[0]:
                raise RuntimeError("Another guild roster bundle push holds the server lock")
        conn.commit()
        save_state()

        for bundle in args.bundles:
            print("BUNDLE", bundle.name, flush=True)
            with gzip.open(bundle, "rt", encoding="utf-8") as stream:
                while True:
                    batch = []
                    for _ in range(args.batch_size):
                        line = stream.readline()
                        if not line:
                            break
                        r = json.loads(line)
                        batch.append((
                            r["source_game"],
                            r["region"],
                            r["realm_key"],
                            r["name_key"],
                            r["faction"],
                            Json(r["members"]),
                            r["fetched_at"],
                        ))
                    if not batch:
                        break

                    for attempt in range(10):
                        try:
                            with conn, conn.cursor() as cur:
                                cur.execute("SET LOCAL lock_timeout='45s'")
                                rows = execute_values(cur, UPSERT_SQL, batch, template="(%s,%s,%s,%s,%s,%s,%s::timestamptz)", fetch=True)
                            break
                        except (psycopg2.errors.LockNotAvailable, psycopg2.errors.DeadlockDetected) as err:
                            if attempt == 9:
                                raise
                            wait_s = min(15, 2 * (attempt + 1))
                            print(f"LOCK_RETRY batch@{counts['processed']} attempt={attempt+1} wait={wait_s}s: {type(err).__name__}", flush=True)
                            time.sleep(wait_s)

                    ins = sum(row[0] for row in rows)
                    upd = len(rows) - ins
                    skip = len(batch) - len(rows)
                    counts["processed"] += len(batch)
                    counts["inserted"] += ins
                    counts["updated"] += upd
                    counts["skipped_older"] += skip
                    save_state()
                    if counts["processed"] % 2000 == 0:
                        print("COMMITTED", counts, flush=True)

            if args.cleanup_bundle:
                bundle.unlink(missing_ok=True)

        state["phase"] = "complete"
        save_state()
        print("COMPLETE", json.dumps(counts), flush=True)
    except Exception as err:
        if not conn.closed:
            conn.rollback()
        state.update(phase="failed", error=f"{type(err).__name__}: {err}")
        save_state()
        raise
    finally:
        conn.close()


if __name__ == "__main__":
    main()
