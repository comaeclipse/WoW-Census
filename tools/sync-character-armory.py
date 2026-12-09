#!/usr/bin/env python3
"""Enrich already-known non-Forever WoWCensus characters with Blizzard profiles.

Public pages use a stable WoWCensus id and never expose the realm in their URL.
This discovers no characters: candidates always come from characters_with_region.
Afterwards tools/reconcile-armory-characters-pg.py applies newer Armory guilds, levels and logins to the
census rows of the same characters (skip with --no-reconcile).
"""
from __future__ import annotations

import argparse
import base64
import concurrent.futures
import hashlib
import importlib.util
import http.client
import json
import os
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone

import psycopg2
from psycopg2.extras import Json
from psycopg2.extras import execute_values

DSN = os.getenv("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
SOURCES = {
    "retail": ("retail", "profile-{region}"),
    "mop-classic": ("mop", "profile-classic-{region}"),
    "classic-progression": ("tbc", "profile-classicann-{region}"),
    "classic": ("classic", "profile-classic1x-{region}"),
    "sod": ("sod", "profile-classic1x-{region}"),
    "hardcore": ("hardcore", "profile-classic1x-{region}"),
}
ENDPOINTS = ("specializations", "equipment", "statistics", "professions", "achievements",
             "reputations", "pvp-summary", "appearance", "character-media")


def slugify(value: str) -> str:
    return "-".join(value.casefold().replace("'", "").split())


def public_id(source: str, region: str, realm: str, name: str) -> str:
    scope = f"{region}\n{realm}".lower()
    raw = hashlib.sha256(f"{source}\n{scope}\n{name.casefold()}".encode()).hexdigest()[:13]
    return str(100_000_000_000 + int(raw, 16) % 900_000_000_000)


def api_url(source: str, region: str, realm_slug: str, name_slug: str, endpoint: str = "") -> str:
    namespace = SOURCES[source][1].format(region=region)
    suffix = f"/{endpoint}" if endpoint else ""
    return (f"https://{region}.api.blizzard.com/profile/wow/character/"
            f"{urllib.parse.quote(realm_slug)}/{urllib.parse.quote(name_slug)}{suffix}"
            f"?namespace={namespace}&locale=en_US")


def _load_blizzard_keys():
    spec = importlib.util.spec_from_file_location("blizzard_keys", os.path.join(os.path.dirname(__file__), "blizzard_keys.py"))
    mod = importlib.util.module_from_spec(spec); spec.loader.exec_module(mod)
    return mod


class Blizzard:
    def __init__(self, rate: float):
        self.pool = _load_blizzard_keys().KeyPool(rate)

    @property
    def token(self) -> str:
        return self.pool.slots[0].token

    def refresh(self, stale: str | None = None) -> None:
        self.pool.slots[0].refresh(stale)

    def get(self, url: str) -> tuple[int, dict | None]:
        for attempt in range(5):
            slot, delay = self.pool.acquire(url)
            if delay > 0:
                time.sleep(delay)
            token = slot.token
            try:
                req = urllib.request.Request(url, headers={"Authorization": "Bearer " + token})
                with urllib.request.urlopen(req, timeout=30) as response:
                    return response.status, json.load(response)
            except urllib.error.HTTPError as error:
                if error.code == 401:
                    slot.refresh(token); continue
                if error.code == 429:
                    retry_after = error.headers.get("Retry-After") if error.headers else None
                    wait = float(retry_after) if (retry_after and retry_after.replace(".", "", 1).isdigit()) else min(16, 2 ** attempt)
                    self.pool.backoff(slot, wait)
                    if len(self.pool.slots) == 1:
                        time.sleep(wait)
                    continue
                if error.code >= 500:
                    time.sleep(min(16, 2 ** attempt)); continue
                return error.code, None
            except (TimeoutError, urllib.error.URLError, http.client.HTTPException, ConnectionError, json.JSONDecodeError):
                time.sleep(min(16, 2 ** attempt))
        return 599, None


def schema(cur) -> None:
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_profiles (
      source_game text NOT NULL, public_id char(12) NOT NULL, region text NOT NULL,
      character_id bigint NOT NULL, realm_id bigint, realm_name text NOT NULL, realm_slug text NOT NULL,
      name text NOT NULL, name_slug text NOT NULL, level integer, class_id integer, class_name text,
      race_id integer, race_name text, faction text, gender text, guild_name text,
      average_item_level integer, equipped_item_level integer, achievement_points integer,
      last_login_at timestamptz, fetched_at timestamptz NOT NULL, profile_json jsonb NOT NULL,
      PRIMARY KEY(source_game,region,character_id), UNIQUE(source_game,public_id))""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_snapshots (
      source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
      snapshot_at timestamptz NOT NULL, profile_json jsonb NOT NULL,
      specializations_json jsonb, equipment_json jsonb, statistics_json jsonb,
      professions_json jsonb, achievements_json jsonb, reputations_json jsonb,
      pvp_summary_json jsonb, appearance_json jsonb, character_media_json jsonb,
      endpoint_status_json jsonb NOT NULL,
      PRIMARY KEY(source_game,region,character_id,snapshot_at))""")
    cur.execute("CREATE INDEX IF NOT EXISTS character_armory_profiles_name ON marketlens_import.character_armory_profiles(source_game,region,lower(name))")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_items (
      source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
      snapshot_at timestamptz NOT NULL, item_id integer NOT NULL, item_json jsonb NOT NULL,
      PRIMARY KEY(source_game,region,character_id,snapshot_at,item_id))""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_misses (
      source_game text NOT NULL, region text NOT NULL, realm text NOT NULL, name text NOT NULL,
      status integer NOT NULL, checked_at timestamptz NOT NULL,
      PRIMARY KEY(source_game,region,realm,name))""")
    cur.execute("CREATE INDEX IF NOT EXISTS character_armory_items_lookup ON marketlens_import.character_armory_items(source_game,item_id,snapshot_at DESC)")


def candidates(cur, source: str, region: str | None, limit: int, min_level: int, name: str | None,
               realm: str | None = None, guild: str | None = None, guilded: bool = False,
               skip_fetched: bool = False, only_fetched: bool = False,
               fetched_before: str | None = None) -> list[dict]:
    where = ["c.source_game=%s", "c.collection_region IN ('us','eu','kr','tw')", "c.level >= %s"]
    args: list[object] = [source, min_level]
    if region: where.append("c.collection_region=%s"); args.append(region)
    if name: where.append("lower(c.name)=lower(%s)"); args.append(name)
    if realm: where.append("lower(c.realm)=lower(%s)"); args.append(realm)
    if guild: where.append("c.guild=%s"); args.append(guild)
    if guilded: where.append("TRIM(COALESCE(c.guild,'')) <> ''")
    skip = ""
    if skip_fetched:
        # Already enriched, or already answered 403/404 by Blizzard (renamed, transferred, deleted).
        skip = """WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_profiles p
            WHERE p.source_game=%s AND p.region=x.region AND lower(p.name)=lower(x.name)
              AND lower(p.realm_name)=lower(x.realm))
          AND NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_misses m
            WHERE m.source_game=%s AND m.region=x.region AND m.realm=x.realm AND m.name=x.name)"""
    elif only_fetched:
        skip = """WHERE EXISTS (SELECT 1 FROM marketlens_import.character_armory_profiles p
            WHERE p.source_game=%s AND p.region=x.region AND lower(p.name)=lower(x.name)
              AND lower(p.realm_name)=lower(x.realm) AND p.fetched_at < %s)"""
    # Newest sighting per character; with --guilded the biggest guilds come first, so whole rosters link.
    order = "guild_size DESC, region, guild, " if guilded else ""
    cur.execute(f"""WITH x AS (SELECT DISTINCT ON (c.collection_region,lower(c.realm),lower(c.name))
        c.collection_region region,c.realm,c.name,c.level,c.last_seen,c.guild
      FROM marketlens_import.characters_with_region c
      WHERE {' AND '.join(where)}
      ORDER BY c.collection_region,lower(c.realm),lower(c.name),c.last_seen DESC),
    sized AS (SELECT x.*, count(*) OVER (PARTITION BY x.region,x.guild) guild_size FROM x)
    SELECT region,realm,name,level,last_seen FROM sized x {skip}
    ORDER BY {order}region,lower(realm),lower(name) LIMIT %s""",
      args + ([source, source] if skip_fetched else [source, fetched_before or "infinity"] if only_fetched else []) + [limit])
    rows = []
    for region_value, realm, char_name, level, last_seen in cur.fetchall():
        rows.append({"source": source, "region": region_value, "realm": realm, "realm_slug": slugify(realm),
                     "name": char_name, "name_slug": slugify(char_name), "level": level, "last_seen": last_seen})
    return rows


def fetch_one(api: Blizzard, row: dict, endpoints: tuple[str, ...] | None = None) -> dict:
    status, profile = api.get(api_url(row["source"], row["region"], row["realm_slug"], row["name_slug"]))
    out = dict(row, status=status, profile=profile, endpoints={}, endpoint_status={})
    if status != 200 or not profile:
        return out
    for endpoint in ENDPOINTS if endpoints is None else endpoints:
        code, body = api.get(api_url(row["source"], row["region"], row["realm_slug"], row["name_slug"], endpoint))
        out["endpoint_status"][endpoint] = code
        if code == 200: out["endpoints"][endpoint] = body
    return out


def save(cur, row: dict, *, preserve_missing: bool = False, profile_only: bool = False) -> bool:
    p = row["profile"]; now = datetime.fromisoformat(row["fetched_at"]) if row.get("fetched_at") else datetime.now(timezone.utc)
    source = row["source"]; region = row["region"]
    realm = p.get("realm", {}); guild = p.get("guild", {})
    pid = public_id(source, region, row["realm"], row["name"])
    cur.execute("""SELECT fetched_at FROM marketlens_import.character_armory_profiles
      WHERE source_game=%s AND public_id=%s AND (region,character_id)<>(%s,%s)""", (source,pid,region,p["id"]))
    previous = cur.fetchone()
    if previous and previous[0] >= now:
        return False
    cur.execute("""DELETE FROM marketlens_import.character_armory_profiles
      WHERE source_game=%s AND public_id=%s AND (region,character_id)<>(%s,%s) AND fetched_at<%s""",
                (source, pid, region, p["id"], now))
    cur.execute("""INSERT INTO marketlens_import.character_armory_profiles
      (source_game,public_id,region,character_id,realm_id,realm_name,realm_slug,name,name_slug,level,
       class_id,class_name,race_id,race_name,faction,gender,guild_name,average_item_level,
       equipped_item_level,achievement_points,last_login_at,fetched_at,profile_json)
      VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,to_timestamp(%s/1000.0),%s,%s)
      ON CONFLICT(source_game,region,character_id) DO UPDATE SET public_id=excluded.public_id,
       realm_id=excluded.realm_id,realm_name=excluded.realm_name,realm_slug=excluded.realm_slug,
       name=excluded.name,name_slug=excluded.name_slug,level=excluded.level,class_id=excluded.class_id,
       class_name=excluded.class_name,race_id=excluded.race_id,race_name=excluded.race_name,
       faction=excluded.faction,gender=excluded.gender,guild_name=excluded.guild_name,
       average_item_level=excluded.average_item_level,equipped_item_level=excluded.equipped_item_level,
       achievement_points=excluded.achievement_points,last_login_at=excluded.last_login_at,
       fetched_at=excluded.fetched_at,profile_json=excluded.profile_json
       WHERE excluded.fetched_at>character_armory_profiles.fetched_at""",
      (source,pid,region,p["id"],realm.get("id"),realm.get("name",row["realm"]),realm.get("slug",row["realm_slug"]),
       p.get("name",row["name"]),row["name_slug"],p.get("level"),p.get("character_class",{}).get("id"),
       p.get("character_class",{}).get("name"),p.get("race",{}).get("id"),p.get("race",{}).get("name"),
       p.get("faction",{}).get("name"),p.get("gender",{}).get("name"),guild.get("name"),p.get("average_item_level"),
       p.get("equipped_item_level"),p.get("achievement_points"),p.get("last_login_timestamp"),now,Json(p)))
    if profile_only:
        # A profile refresh must not replace an existing gear/spec snapshot with empty endpoints.
        cur.execute("""INSERT INTO marketlens_import.character_armory_snapshots
          (source_game,region,character_id,snapshot_at,profile_json,endpoint_status_json)
          SELECT %s,%s,%s,%s,%s,'{}'::jsonb WHERE NOT EXISTS (
            SELECT 1 FROM marketlens_import.character_armory_snapshots
            WHERE source_game=%s AND region=%s AND character_id=%s)
          ON CONFLICT DO NOTHING""", (source,region,p["id"],now,Json(p),source,region,p["id"]))
        return True
    e = dict(row["endpoints"])
    # The full achievement list is ~290 KB per Retail character; pages only show the totals.
    if "achievements" in e:
        e["achievements"] = {k: e["achievements"][k] for k in ("total_quantity", "total_points") if k in e["achievements"]}
    snapshot_endpoints = [Json(e[key]) if key in e else None for key in ENDPOINTS]
    if preserve_missing:
        for index, key in enumerate(ENDPOINTS):
            if key in e:
                continue
            column = key.replace("-", "_") + "_json"
            cur.execute(f"""SELECT {column} FROM marketlens_import.character_armory_snapshots
              WHERE (source_game,region,character_id)=(%s,%s,%s) AND {column} IS NOT NULL
                AND snapshot_at<%s ORDER BY snapshot_at DESC LIMIT 1""", (source, region, p["id"], now))
            previous = cur.fetchone()
            if previous:
                snapshot_endpoints[index] = Json(previous[0])
    cur.execute("""INSERT INTO marketlens_import.character_armory_snapshots
      (source_game,region,character_id,snapshot_at,profile_json,specializations_json,equipment_json,
       statistics_json,professions_json,achievements_json,reputations_json,pvp_summary_json,
       appearance_json,character_media_json,endpoint_status_json)
      VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING""",
      (source,region,p["id"],now,Json(p),*snapshot_endpoints,Json(row["endpoint_status"])))
    equipped = e.get("equipment", {}).get("equipped_items", [])
    item_rows = [(source, region, p["id"], now, int(it.get("item", {}).get("id", 0)), Json(it))
                 for it in equipped if int(it.get("item", {}).get("id", 0))]
    if item_rows:
        execute_values(cur, """INSERT INTO marketlens_import.character_armory_items
          (source_game,region,character_id,snapshot_at,item_id,item_json) VALUES %s
          ON CONFLICT DO NOTHING""", item_rows)

    return True


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--source", required=True, choices=SOURCES)
    ap.add_argument("--region", choices=("us","eu","kr","tw"))
    ap.add_argument("--limit", type=int, default=100)
    ap.add_argument("--min-level", type=int, default=10)
    ap.add_argument("--name")
    ap.add_argument("--realm")
    ap.add_argument("--guild")
    ap.add_argument("--guilded", action="store_true", help="only guild members, biggest guilds first")
    ap.add_argument("--skip-fetched", action="store_true", help="skip characters already enriched or known missing")
    ap.add_argument("--only-fetched", action="store_true", help="only characters already enriched")
    ap.add_argument("--fetched-before", help="with --only-fetched: only profiles fetched before this time")
    ap.add_argument("--endpoints", help="comma-separated subset of endpoints ('' = profile only); "
                    "skipped endpoints keep their previous snapshot values")
    ap.add_argument("--batch", type=int, default=50, help="commit every N results")
    ap.add_argument("--rate", type=float, default=5.0)
    ap.add_argument("--workers", type=int, default=4)
    ap.add_argument("--no-reconcile", action="store_true", help="skip updating census rows afterwards")
    args = ap.parse_args()
    if args.skip_fetched and args.only_fetched:
        ap.error("--skip-fetched and --only-fetched exclude each other")
    endpoints = None
    if args.endpoints is not None:
        endpoints = tuple(e for e in args.endpoints.split(",") if e)
        unknown = set(endpoints) - set(ENDPOINTS)
        if unknown:
            ap.error(f"unknown endpoints: {', '.join(sorted(unknown))}")
    conn = psycopg2.connect(DSN); conn.autocommit = False
    with conn:
        with conn.cursor() as cur:
            schema(cur)
            rows = candidates(cur,args.source,args.region,args.limit,args.min_level,args.name,args.realm,args.guild,
                              args.guilded,args.skip_fetched,args.only_fetched,args.fetched_before)
    print(json.dumps({"source":args.source,"candidates":len(rows)}),flush=True)
    api = Blizzard(args.rate); pending = []; saved = missed = 0

    def flush() -> None:
        with conn:
            with conn.cursor() as cur:
                for result in pending:
                    if result["status"] == 200:
                        save(cur,result,preserve_missing=endpoints is not None)
                    elif result["status"] in (403, 404):
                        cur.execute("""INSERT INTO marketlens_import.character_armory_misses
                          (source_game,region,realm,name,status,checked_at) VALUES (%s,%s,%s,%s,%s,now())
                          ON CONFLICT (source_game,region,realm,name) DO UPDATE SET status=excluded.status,checked_at=excluded.checked_at""",
                          (result["source"],result["region"],result["realm"],result["name"],result["status"]))
        pending.clear()

    with concurrent.futures.ThreadPoolExecutor(max_workers=args.workers) as pool:
        for i, result in enumerate(pool.map(lambda r: fetch_one(api,r,endpoints), rows), 1):
            pending.append(result); saved += result["status"] == 200; missed += result["status"] in (403, 404)
            print(result["status"],result["region"],result["realm"],result["name"],flush=True)
            if len(pending) >= args.batch:
                flush(); print(json.dumps({"done":i,"of":len(rows),"saved":saved,"missed":missed}),flush=True)
    flush()
    if saved and not args.no_reconcile:
        # Newer Armory guilds, levels and logins update the census rows of the same characters.
        spec = importlib.util.spec_from_file_location("reconcile", os.path.join(os.path.dirname(__file__), "reconcile-armory-characters-pg.py"))
        rec = importlib.util.module_from_spec(spec); spec.loader.exec_module(rec)
        with conn:
            print("RECONCILED", json.dumps(rec.reconcile(conn, sources=(args.source,)), default=str), flush=True)
    conn.close()
    print(json.dumps({"source":args.source,"requested":len(rows),"saved":saved,"missed":missed}))


if __name__ == "__main__": main()
