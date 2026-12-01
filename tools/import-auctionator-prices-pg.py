#!/usr/bin/env python3
"""Import players' Auctionator price databases (companion uploads) into PostgreSQL.

    python -B tools/import-auctionator-prices-pg.py [PATH ...] [--region us] [--dry-run]
    python -B tools/import-live.py auctionator [PATH ...]      # local, then live

PATH is an Auctionator upload (<receipt>.lua with its <receipt>.json manifest) or a folder searched
for them; the default is every addons-*/<edition>/auctionator folder under
MarketLensData/companion-uploads. The file is read as data (tools/savedvariables.js); nothing
in it is executed.

AuctionatorPrices holds one bucket per auction house ("PvE Alliance", "RP Horde", ...: Forever's
ruleset economies, with no region) and per item key (an item id, or "gr:<item>:<variant>" for
gear) the days it saw the item: h = the day's highest lowest-buyout, l = its lowest when the
scans of that day differed, a = units up. Days count from 2020-01-01. These are each player's
own scans, so they are kept as they are, per uploading install, in

  auctionator_price_days     edition, region, economy, faction, item_key, item_id, day,
                             low_unit, high_unit, available, install, source_sha256
  auctionator_price_sources  one row per imported file: receipt, install, region and how it was
                             decided, buckets, rows written

They are lowest prices, not the median and mean of a full scan, so they are not mixed into the
history and items tables that the price charts read.

The region is decided per install (the companion's accountId, stored only as a hash):
  1. --region, when given;
  2. the regions of that install's Journalator/TSM uploads already in addon_ledger_events, when
     they all agree;
  3. otherwise its lowest prices against this database's scans of the same economy and faction
     in each region (published markets and unpublished API houses alike): a region wins with at
     least MATCH_MIN exact matches and MATCH_RATIO times as many as any other region.
An install no step decides is held back: its files are reported and left unrecorded, so a later
run (or --region) picks them up.

A file whose SHA-256 is already in auctionator_price_sources is skipped. Files are applied oldest
upload first, so a day's row ends with the newest upload's numbers. One transaction; --dry-run
rolls it back after the report.
"""

import argparse
import hashlib
import json
import os
import subprocess
import sys
from collections import Counter, defaultdict
from datetime import date, datetime, timedelta, timezone
from pathlib import Path

import psycopg2
from psycopg2.extras import execute_values

REPO = Path(__file__).resolve().parent.parent
DATA_ROOT = Path(os.environ.get("MARKETLENS_DATA_ROOT", Path.home() / "Documents" / "MarketLensData"))
DEFAULT_DSN = os.environ.get("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
S = "marketlens_import"
EPOCH = date(2020, 1, 1)
REGIONS = ("us", "eu", "kr", "tw")
MATCH_MIN = 50
MATCH_RATIO = 3
# Auctionator's bucket ruleset -> forever_auction_houses.ruleset of the same economy.
RULESETS = {"PvE": "Normal", "Normal": "Normal", "PvP": "PvP", "RP": "Roleplay", "RPPvP": "Roleplay PvP",
            "Hardcore": "Hardcore"}
FACTIONS = ("Alliance", "Horde", "Neutral")


def ensure(cur):
    cur.execute(f"""CREATE TABLE IF NOT EXISTS {S}.auctionator_price_days (
        edition text NOT NULL, region text NOT NULL, economy text NOT NULL, faction text NOT NULL,
        item_key text NOT NULL, item_id integer NOT NULL, day date NOT NULL,
        low_unit bigint NOT NULL, high_unit bigint NOT NULL, available integer,
        install text NOT NULL, source_sha256 text NOT NULL,
        PRIMARY KEY (edition, region, economy, faction, item_key, day, install))""")
    cur.execute(f"""CREATE INDEX IF NOT EXISTS auctionator_price_days_item
        ON {S}.auctionator_price_days (edition, item_id, day)""")
    cur.execute(f"""CREATE TABLE IF NOT EXISTS {S}.auctionator_price_sources (
        sha256 text PRIMARY KEY, receipt_id text, install text NOT NULL, edition text NOT NULL,
        region text NOT NULL, region_basis text NOT NULL, buckets text[] NOT NULL,
        item_days integer NOT NULL, rows_written integer NOT NULL,
        uploaded_at timestamptz, imported_at timestamptz NOT NULL DEFAULT now())""")


def install_hash(account_id):
    return hashlib.sha256(("auctionator-install:" + account_id).encode()).hexdigest()[:24]


def find_uploads(paths):
    roots = [Path(p) for p in paths] or sorted((DATA_ROOT / "companion-uploads").glob("addons-*/*/auctionator"))
    out = []
    for root in roots:
        files = [root] if root.is_file() else sorted(root.rglob("*.lua"))
        for lua in files:
            manifest = lua.with_suffix(".json")
            if not manifest.exists():
                print(f"{lua}: no manifest, skipped", file=sys.stderr)
                continue
            m = json.loads(manifest.read_text(encoding="utf-8"))
            if m.get("addon") != "auctionator" or not m.get("accountId"):
                continue
            out.append((lua, m))
    return out


def read_prices(lua):
    js = ("const {readSavedVariables}=require(process.argv[1]);"
          "process.stdout.write(JSON.stringify(readSavedVariables(process.argv[2],'AuctionatorPrices')));")
    out = subprocess.run(["node", "-e", js, str(REPO / "tools" / "savedvariables.js"), str(lua)],
                         capture_output=True, check=True, timeout=600)
    return json.loads(out.stdout)


def split_bucket(bucket):
    ruleset, _, faction = bucket.rpartition(" ")
    if faction not in FACTIONS or ruleset not in RULESETS:
        return None
    return ruleset, faction


def item_days(entries):
    """(item_key, item_id, day, low, high, available) for every priced day of a bucket."""
    for key, rec in entries.items():
        if not isinstance(rec, dict):
            continue
        parts = key.split(":")
        raw = parts[0] if len(parts) == 1 else parts[1] if parts[0] == "gr" else None
        if raw is None or not raw.isdigit():
            continue
        highs, lows, avail = rec.get("h") or {}, rec.get("l") or {}, rec.get("a") or {}
        for d, high in highs.items():
            if not str(d).isdigit() or not isinstance(high, (int, float)) or high <= 0:
                continue
            low = lows.get(d, high)
            low = low if isinstance(low, (int, float)) and 0 < low <= high else high
            qty = avail.get(d)
            yield (key, int(raw), EPOCH + timedelta(days=int(d)), int(low), int(high),
                   int(qty) if isinstance(qty, (int, float)) else None)


def ledger_regions(cur, uploads_root):
    """Install hash -> Counter of regions from its Journalator/TSM uploads already imported."""
    sha_install = {}
    for manifest in uploads_root.glob("addons-*/*/*/*.json"):
        try:
            m = json.loads(manifest.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        lua = manifest.with_suffix(".lua")
        if m.get("addon") in ("journalator", "tsm") and m.get("accountId") and lua.exists():
            sha_install[hashlib.sha256(lua.read_bytes()).hexdigest()] = install_hash(m["accountId"])
    out = defaultdict(Counter)
    if sha_install:
        cur.execute(f"""SELECT source_sha256, region, count(*) FROM {S}.addon_ledger_events
            WHERE source_sha256 = ANY(%s) AND region IS NOT NULL GROUP BY 1, 2""", (list(sha_install),))
        for sha, region, n in cur.fetchall():
            out[sha_install[sha]][region] += n
    return out


def economy_games(cur, ruleset, faction):
    """Region -> snapshot games holding scans of that economy and faction."""
    cur.execute(f"SELECT house_id FROM {S}.forever_auction_houses WHERE ruleset=%s AND faction=%s",
                (RULESETS[ruleset], faction))
    houses = [r[0] for r in cur.fetchall()]
    games = defaultdict(list)
    for region in REGIONS:
        for house in houses:
            games[region].append(f"house:{region}:{house}-{faction}")
    cur.execute(f"SELECT region, market FROM {S}.forever_auction_house_markets WHERE house_id = ANY(%s)", (houses,))
    for region, market in cur.fetchall():
        games[region].append("realm:" + market)
    return games


def price_matches(cur, days_by_bucket, cache):
    """Region -> exact matches of the install's daily lows/highs with that region's scan lows."""
    hits = Counter()
    for bucket, rows in days_by_bucket.items():
        split = split_bucket(bucket)
        if not split:
            continue
        wanted = {}
        for _, item, day, low, high, _ in rows:
            wanted[(item, day)] = (low, high)
        for region, games in economy_games(cur, *split).items():
            key = (region, bucket)
            if key not in cache:
                cur.execute(f"""SELECT item_id, (to_timestamp(captured_at) AT TIME ZONE 'UTC')::date, min(lowest)
                    FROM {S}.local_auction_snapshots WHERE game = ANY(%s) AND lowest > 0 GROUP BY 1, 2""", (games,))
                cache[key] = {(int(i), d): lo for i, d, lo in cur.fetchall()}
            ours = cache[key]
            hits[region] += sum(1 for k, v in wanted.items() if ours.get(k) in v)
    return hits


def decide(counter, minimum, ratio):
    if not counter:
        return None
    ranked = counter.most_common()
    best, n = ranked[0]
    second = ranked[1][1] if len(ranked) > 1 else 0
    return best if n >= minimum and n >= ratio * max(second, 1) else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("paths", nargs="*")
    ap.add_argument("--region", choices=REGIONS, help="region of every given file (skips detection)")
    ap.add_argument("--dsn", default=DEFAULT_DSN)
    ap.add_argument("--archive", type=Path, help="accepted for import-live.py; the stages are the archive")
    ap.add_argument("--dry-run", action="store_true")
    args = ap.parse_args()

    conn = psycopg2.connect(args.dsn)
    cur = conn.cursor()
    cur.execute("SELECT pg_advisory_xact_lock(hashtext('marketlens-import'))")
    ensure(cur)
    cur.execute(f"SELECT sha256 FROM {S}.auctionator_price_sources")
    done = {r[0] for r in cur.fetchall()}

    report = {"files": [], "installs": {}, "dryRun": args.dry_run}
    by_install = defaultdict(list)
    for lua, m in find_uploads(args.paths):
        data = lua.read_bytes()
        digest = hashlib.sha256(data).hexdigest()
        entry = {"file": lua.name, "receipt": m.get("receiptId"), "sha256": digest}
        report["files"].append(entry)
        if digest in done:
            entry["result"] = "already imported"
            continue
        done.add(digest)
        prices = read_prices(lua)
        rows = {b: list(item_days(e)) for b, e in prices.items() if isinstance(e, dict)}
        entry["buckets"] = {b: len(r) for b, r in rows.items()}
        by_install[install_hash(m["accountId"])].append((m, digest, rows, entry))

    ledger = ledger_regions(cur, DATA_ROOT / "companion-uploads") if not args.region else {}
    cache = {}
    written = 0
    for install, files in by_install.items():
        info = {"files": len(files)}
        report["installs"][install] = info
        if args.region:
            region, basis = args.region, "--region"
        elif len(ledger.get(install, {})) == 1:
            region, basis = next(iter(ledger[install])), "ledger uploads"
            info["ledgerRows"] = dict(ledger[install])
        else:
            if ledger.get(install):
                info["ledgerRows"] = dict(ledger[install])
            merged = defaultdict(list)
            for _, _, rows, _ in files:
                for b, r in rows.items():
                    merged[b] += r
            hits = price_matches(cur, merged, cache)
            info["priceMatches"] = dict(hits)
            region = decide(hits, MATCH_MIN, MATCH_RATIO) if len(ledger.get(install, {})) != 1 else None
            basis = "price matches"
        if not region:
            info["result"] = "held: region undecided"
            for *_, entry in files:
                entry["result"] = "held: region undecided"
            continue
        info.update(region=region, basis=basis)
        for m, digest, rows, entry in sorted(files, key=lambda f: f[0].get("createdAt") or ""):
            edition = m.get("edition") or "forever"
            values = []
            for bucket, items in rows.items():
                split = split_bucket(bucket) if edition == "forever" else None
                if edition == "classic_era":
                    realm, _, faction = bucket.rpartition(" ")
                    if realm and faction in FACTIONS:
                        cache_key = (edition, region, realm.lower())
                        if cache_key not in cache:
                            cur.execute(f"""SELECT DISTINCT realm_name FROM {S}.census_collection_realms
                                WHERE source_game='classic' AND region=%s AND lower(realm_name)=lower(%s)""",
                                        (region, realm))
                            names = [row[0] for row in cur.fetchall()]
                            cache[cache_key] = names[0] if len(names) == 1 else None
                        if cache[cache_key]:
                            split = cache[cache_key], faction
                if not split:
                    entry.setdefault("unknownBuckets", []).append(bucket)
                    continue
                ruleset, faction = split
                values += [(edition, region, ruleset, faction, key, item, day, low, high, qty, install, digest)
                           for key, item, day, low, high, qty in items]
            if values:
                execute_values(cur, f"""INSERT INTO {S}.auctionator_price_days
                    (edition, region, economy, faction, item_key, item_id, day, low_unit, high_unit, available,
                     install, source_sha256) VALUES %s
                    ON CONFLICT (edition, region, economy, faction, item_key, day, install) DO UPDATE SET
                    low_unit=excluded.low_unit, high_unit=excluded.high_unit, available=excluded.available,
                    source_sha256=excluded.source_sha256""", values, page_size=5000)
            if not values and entry.get("unknownBuckets"):
                entry["result"] = "held: unsupported bucket"
                continue
            cur.execute(f"""INSERT INTO {S}.auctionator_price_sources
                (sha256, receipt_id, install, edition, region, region_basis, buckets, item_days, rows_written, uploaded_at)
                VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)""",
                        (digest, m.get("receiptId"), install, edition, region, basis, sorted(rows),
                         sum(len(r) for r in rows.values()), len(values), m.get("createdAt")))
            written += len(values)
            entry.update(result="imported", region=region, rowsWritten=len(values))

    cur.execute(f"SELECT count(*), count(DISTINCT (edition, region, economy, faction, item_key)) FROM {S}.auctionator_price_days")
    report["rowsWritten"] = written
    report["daysTotal"], report["itemsTotal"] = cur.fetchone()
    print(json.dumps(report, indent=1, default=str))
    if args.dry_run or not written:
        conn.rollback()
        print("DRY RUN: rolled back" if args.dry_run else "Nothing new")
        return
    conn.commit()
    print("CHANGED sources=auctionator")


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print(f"IMPORT FAILED, nothing was written: {exc}", file=sys.stderr, flush=True)
        raise
