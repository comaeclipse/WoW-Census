#!/usr/bin/env python3
"""Fetch Blizzard guild rosters for guilds found by the Armory guild search.

Reads marketlens_import.armory_search_guilds, skips guilds the census already
indexes and guilds already checked, and fetches the rest slowly in batches.
Rosters go to blizzard_guild_rosters whole; unknown members at --min-level or
above go to the Armory queue, through discover-blizzard-characters.py's ingest.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import runpy
import time
import urllib.parse

import psycopg2

DISCOVER = runpy.run_path(str(Path(__file__).with_name("discover-blizzard-characters.py")))
ARMORY = DISCOVER["ARMORY"]
STANDARD = ARMORY["STANDARD"]
NAMESPACES = {"classic-progression": "classicann"}
EDITION_KEYS = {"classic-progression": "tbc-anniversary"}


def endpoint(region, path, kind, game):
    return (f"https://{region}.api.blizzard.com/{path}"
            f"?namespace={kind}-{game}-{region}&locale=en_US")


def pending(conn, source, region, include_known):
    with conn, conn.cursor() as cur:
        cur.execute("""SELECT realm_slug,slug,name,realm,faction,coalesce(member_count,0)
            FROM marketlens_import.armory_search_guilds s
            WHERE source_game=%s AND region=%s AND NOT EXISTS (
              SELECT 1 FROM marketlens_import.blizzard_discovery_guild_checks c
              WHERE (c.source,c.region,c.realm,c.slug)=(s.source_game,s.region,s.realm_slug,s.slug))""",
                    (source, region))
        rows = cur.fetchall()
        known = set()
        if not include_known:
            cur.execute("""SELECT lower(cgame),lower(trim(guild)) FROM marketlens_import.census_guilds
                WHERE source_game=%s AND cgame LIKE %s""", (source, f"realm:{region}:%"))
            known = set(cur.fetchall())
    prefix = f"realm:{region}:{EDITION_KEYS[source]}:"
    rows = [r for r in rows
            if (f"{prefix}{r[3]}-{r[4].title()}".lower(), r[2].strip().lower()) not in known]
    rows.sort(key=lambda r: -r[5])
    return rows


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", default="classic-progression", choices=sorted(NAMESPACES))
    parser.add_argument("--region", default="us")
    parser.add_argument("--rate", type=float, default=2.0, help="requests per second")
    parser.add_argument("--batch", type=int, default=2000, help="guilds per batch")
    parser.add_argument("--pause", type=int, default=600, help="seconds between batches")
    parser.add_argument("--batches", type=int, default=0, help="stop after N batches (0 = all)")
    parser.add_argument("--chunk", type=int, default=200, help="guilds per database write")
    parser.add_argument("--min-level", type=int, default=70, help="queue only members at or above this level")
    parser.add_argument("--include-known", action="store_true", help="also fetch guilds the census has")
    args = parser.parse_args()
    if not 0 < args.rate <= 10:
        parser.error("--rate must be in (0, 10]")

    source, region, game = args.source, args.region, NAMESPACES[args.source]
    api = STANDARD["Blizzard"](args.rate)
    conn = psycopg2.connect(STANDARD["DSN"], application_name="wowcensus-armory-search-rosters")
    with conn, conn.cursor() as cur:
        cur.execute(ARMORY["SCHEMA"])
        cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_discovery_guild_checks (
            source text NOT NULL,region text NOT NULL,realm text NOT NULL,slug text NOT NULL,
            status integer NOT NULL,checked_at timestamptz NOT NULL,
            PRIMARY KEY(source,region,realm,slug))""")
        cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_guild_rosters (
            source_game text NOT NULL, region text NOT NULL, realm_key text NOT NULL, name_key text NOT NULL,
            faction text NOT NULL, members jsonb NOT NULL, fetched_at timestamptz NOT NULL DEFAULT now(),
            PRIMARY KEY (source_game,region,realm_key,name_key,faction))""")
    status, body = api.get(endpoint(region, "data/wow/realm/index", "dynamic", game))
    if status != 200:
        raise SystemExit(f"realm index HTTP {status}")
    catalog = {realm["slug"]: realm["name"] for realm in body["realms"]}

    todo = pending(conn, source, region, args.include_known)
    print(f"{len(todo)} guilds to fetch at {args.rate}/s, {args.batch} per batch", flush=True)
    done_batches = 0
    with ThreadPoolExecutor(max_workers=4) as pool:
        for start in range(0, len(todo), args.batch):
            batch = todo[start:start + args.batch]
            began = time.time()
            totals = dict(ok=0, missing=0, other=0, members=0)
            for c0 in range(0, len(batch), args.chunk):
                chunk = batch[c0:c0 + args.chunk]
                urls = [endpoint(region, "data/wow/guild/" + urllib.parse.quote(realm, safe="") + "/"
                                 + urllib.parse.quote(slug, safe="") + "/roster", "profile", game)
                        for realm, slug, *_ in chunk]
                rows, checks, rosters = [], [], []
                for (realm, slug, *_), (status, body) in zip(chunk, pool.map(api.get, urls)):
                    if status in (200, 403, 404):
                        checks.append((source, region, realm, slug, status))
                    if status != 200:
                        totals["missing" if status in (403, 404) else "other"] += 1
                        continue
                    totals["ok"] += 1
                    record = DISCOVER["guild_roster_record"](source, region, body, catalog)
                    if record:
                        rosters.append(record)
                    for member in body.get("members", []):
                        totals["members"] += 1
                        # Low characters are almost never active and mostly 404 on profile fetches.
                        if (member["character"].get("level") or 0) < args.min_level:
                            continue
                        row = DISCOVER["character_row"](source, region, member["character"], catalog,
                                                        "Blizzard guild roster", f"{realm}:{slug}")
                        if row:
                            rows.append(row)
                DISCOVER["ingest"](conn, source, rows, checks, rosters)
            done_batches += 1
            print(f"batch {done_batches}: {start + len(batch)}/{len(todo)} guilds, {totals}, "
                  f"{(time.time() - began) / 60:.1f} min", flush=True)
            if args.batches and done_batches >= args.batches:
                break
            if start + args.batch < len(todo):
                time.sleep(args.pause)
    conn.close()


if __name__ == "__main__":
    main()
