#!/usr/bin/env python3
"""Run locally on Windows: discover Retail guilds from Raider.IO, fetch Blizzard rosters,
queue characters in a local SQLite DB, and upsert profiles/last-seen to live PostgreSQL
via the wowcensus-mcp SSH tunnel without loading the droplet CPU/RAM.
"""
from __future__ import annotations

import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import importlib.util
import json
import os
from pathlib import Path
import re
import runpy
import sqlite3
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

import psycopg2
from psycopg2.extras import Json, execute_values

REPO = Path(__file__).resolve().parent.parent
TOOLS = REPO / "tools"
GUILD_MOD = runpy.run_path(str(TOOLS / "sync-guild-activity.py"))
STANDARD = runpy.run_path(str(TOOLS / "sync-character-armory.py"))

SOURCE = "retail"
REGIONS = ("us", "eu", "kr", "tw")
RAIDERIO_API = "https://raider.io/api/v1/"
DEFAULT_DB = REPO / "scratch" / "retail_mass_ingest.sqlite"


def load_live_pg_conn():
    spec = importlib.util.spec_from_file_location("import_live", TOOLS / "import-live.py")
    il = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(il)
    live = il.DaemonLive()
    dsn = f"host=127.0.0.1 port={live.port} dbname=marketlens user=wowcensus"
    return live, dsn, live.password


def connect_pg(dsn: str, password: str):
    return psycopg2.connect(dsn, password=password, connect_timeout=20, application_name="wowcensus-local-retail-mass")


def setup_idle_blizzard_keys() -> None:
    """Configure the 3 idle Blizzard API keys from local .env into BLIZZARD_CLIENT_ID[_N]."""
    env_map: dict[str, str] = {}
    env_path = REPO / ".env"
    if env_path.is_file():
        for raw in env_path.read_text(encoding="utf-8", errors="replace").splitlines():
            line = raw.strip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            k, v = line.split("=", 1)
            env_map[k.strip()] = v.strip().strip('"').strip("'")
    pairs = [
        ("WOWCENSUS_FOREVER_US_CLIENT_ID", "WOWCENSUS_FOREVER_US_CLIENT_SECRET"),
        ("WOWCENSUS_FOREVER_EU_CLIENT_ID", "WOWCENSUS_FOREVER_EU_CLIENT_SECRET"),
        ("WOWCENSUS_TBC_CLIENT_ID", "WOWCENSUS_TBC_CLIENT_SECRET"),
    ]
    loaded = []
    for cid_k, sec_k in pairs:
        cid = (os.environ.get(cid_k) or env_map.get(cid_k) or "").strip()
        sec = (os.environ.get(sec_k) or env_map.get(sec_k) or "").strip()
        if cid and sec:
            loaded.append((cid, sec))
    if not loaded:
        raise SystemExit("No idle Blizzard keys found in .env")
    for k in list(os.environ):
        if k.startswith("BLIZZARD_CLIENT_ID") or k.startswith("BLIZZARD_CLIENT_SECRET") or k == "BLIZZARD_API_KEYS":
            del os.environ[k]
    for idx, (cid, sec) in enumerate(loaded, 1):
        suffix = "" if idx == 1 else f"_{idx}"
        os.environ[f"BLIZZARD_CLIENT_ID{suffix}"] = cid
        os.environ[f"BLIZZARD_CLIENT_SECRET{suffix}"] = sec


def init_sqlite(db_path: Path) -> sqlite3.Connection:
    db_path.parent.mkdir(parents=True, exist_ok=True)
    sq = sqlite3.connect(str(db_path))
    sq.execute("PRAGMA journal_mode=WAL")
    sq.execute("PRAGMA synchronous=NORMAL")
    sq.execute("""
        CREATE TABLE IF NOT EXISTS guilds (
            region TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            guild_slug TEXT NOT NULL,
            realm_name TEXT NOT NULL,
            guild_name TEXT NOT NULL,
            status INTEGER,
            members_count INTEGER DEFAULT 0,
            PRIMARY KEY (region, realm_slug, guild_slug)
        )
    """)
    sq.execute("""
        CREATE TABLE IF NOT EXISTS characters (
            region TEXT NOT NULL,
            realm_key TEXT NOT NULL,
            name_key TEXT NOT NULL,
            realm TEXT NOT NULL,
            name TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            character_id INTEGER,
            status INTEGER,
            PRIMARY KEY (region, realm_key, name_key)
        )
    """)
    sq.execute("CREATE INDEX IF NOT EXISTS idx_chars_status ON characters(status, region)")
    sq.execute("CREATE INDEX IF NOT EXISTS idx_chars_cid ON characters(region, character_id)")
    sq.commit()
    return sq


def rio_get(path: str, **params) -> dict:
    url = RAIDERIO_API + path + "?" + urllib.parse.urlencode(params)
    req = urllib.request.Request(url, headers={"User-Agent": "WoWCensus/1.0 guild-discovery", "Accept": "application/json"})
    unverified_ctx = ssl._create_unverified_context()
    for attempt in range(4):
        try:
            try:
                with urllib.request.urlopen(req, timeout=25) as resp:
                    data = json.load(resp)
            except urllib.error.URLError as ue:
                if isinstance(ue.reason, ssl.SSLCertVerificationError):
                    with urllib.request.urlopen(req, timeout=25, context=unverified_ctx) as resp:
                        data = json.load(resp)
                else:
                    raise
            time.sleep(0.2)
            return data
        except urllib.error.HTTPError as err:
            wait = err.headers.get("Retry-After", "") if err.headers else ""
            delay = int(wait) if wait.isdecimal() else 2 ** attempt
            if err.code not in (429, 500, 502, 503, 504) or attempt == 3:
                raise
            time.sleep(min(30, delay))
        except (OSError, ValueError):
            if attempt == 3:
                raise
            time.sleep(2 ** attempt)
    return {}


def discover_raiderio_guilds(sq: sqlite3.Connection, raids: list[str], difficulties: list[str], pages_major: int, pages_minor: int) -> int:
    rows = []
    for raid in raids:
        for diff in difficulties:
            for reg in REGIONS:
                max_pages = pages_major if reg in ("us", "eu") else pages_minor
                for page in range(max_pages):
                    data = rio_get("raiding/raid-rankings", raid=raid, difficulty=diff, region=reg, limit=100, page=page)
                    ranks = data.get("raidRankings") or []
                    if not ranks:
                        break
                    for entry in ranks:
                        g = entry.get("guild") or {}
                        g_reg = ((g.get("region") or {}).get("slug") or "").lower()
                        g_realm = ((g.get("realm") or {}).get("slug") or "").lower()
                        g_realm_name = (g.get("realm") or {}).get("name") or ""
                        g_name = (g.get("name") or "").strip()
                        if g_reg not in REGIONS or not g_realm or not g_name:
                            continue
                        g_slug = GUILD_MOD["slugify_request"](g_name)
                        rows.append((g_reg, g_realm, g_slug, g_realm_name, g_name))
                    if len(ranks) < 100:
                        break
                print(f"Raider.IO {raid}/{diff}/{reg}: total rows collected={len(rows)}", flush=True)
    with sq:
        sq.executemany(
            "INSERT OR IGNORE INTO guilds(region, realm_slug, guild_slug, realm_name, guild_name) VALUES (?, ?, ?, ?, ?)",
            rows,
        )
    return sq.execute("SELECT count(*) FROM guilds").fetchone()[0]


def load_realm_catalogs(api) -> tuple[dict[str, dict[str, str]], dict[str, dict[str, str]]]:
    slug_to_name: dict[str, dict[str, str]] = {}
    name_to_slug: dict[str, dict[str, str]] = {}
    for reg in REGIONS:
        st, body = api.get(f"https://{reg}.api.blizzard.com/data/wow/realm/index?namespace=dynamic-{reg}&locale=en_US")
        s2n: dict[str, str] = {}
        n2s: dict[str, str] = {}
        if st == 200 and body:
            for r in body.get("realms", []):
                s = r.get("slug") or ""
                n = r.get("name") or ""
                if s and n:
                    s2n[s] = n
                    n2s[n.lower()] = s
        slug_to_name[reg] = s2n
        name_to_slug[reg] = n2s
    return slug_to_name, name_to_slug


def alt_guild_slug(name: str) -> str:
    cleaned = re.sub(r"[^\w\s-]", "", name.lower(), flags=re.UNICODE).replace("_", "")
    return "-".join(cleaned.split())


def fetch_guild_roster(api, g: tuple[str, str, str, str, str]) -> dict:
    reg, rslug, gslug, rname, gname = g
    url = GUILD_MOD["guild_roster_url"](SOURCE, reg, rslug, gslug)
    st, body = api.get(url)
    if st == 404:
        alt = alt_guild_slug(gname)
        if alt and alt != gslug:
            st, body = api.get(GUILD_MOD["guild_roster_url"](SOURCE, reg, rslug, alt))
    return {"reg": reg, "rslug": rslug, "gslug": gslug, "rname": rname, "gname": gname, "status": st, "body": body}


def save_guild_rosters_chunk(pg, sq: sqlite3.Connection, results: list[dict], slug_to_name: dict[str, dict[str, str]], min_level: int) -> dict:
    now = datetime.now(timezone.utc)
    roster_rows: dict[tuple[str, str, str, str, str], tuple] = {}
    char_rows = []
    guild_updates = []
    ok_g = miss_g = total_m = 0

    for res in results:
        reg, rslug, gslug, rname, gname = res["reg"], res["rslug"], res["gslug"], res["rname"], res["gname"]
        st = res["status"]
        body = res.pop("body", None)
        if st != 200 or not body:
            miss_g += 1
            guild_updates.append((st, 0, reg, rslug, gslug))
            continue
        ok_g += 1
        ginfo = body.get("guild") or {}
        faction = (ginfo.get("faction") or {}).get("name")
        actual_gname = ginfo.get("name") or gname
        grealm = ginfo.get("realm") or {}
        grealm_slug = grealm.get("slug") or rslug
        grealm_name = grealm.get("name") or slug_to_name.get(reg, {}).get(grealm_slug) or rname or grealm_slug
        members = body.get("members") or []
        total_m += len(members)
        guild_updates.append((200, len(members), reg, rslug, gslug))

        if faction in ("Alliance", "Horde"):
            compact = GUILD_MOD["compact_roster_members"](SOURCE, members, grealm_slug, grealm_name)
            rkey = GUILD_MOD["realm_alnum_key"](grealm_slug)
            nkey = actual_gname.casefold()
            roster_rows[(SOURCE, reg, rkey, nkey, faction)] = (
                SOURCE, reg, rkey, nkey, faction, Json(compact), now
            )

        for entry in members:
            ch = entry.get("character") or {}
            cid = ch.get("id")
            cname = (ch.get("name") or "").strip()
            lvl = int(ch.get("level") or 0)
            crealm = ch.get("realm") or {}
            cr_slug = (crealm.get("slug") or grealm_slug).lower()
            cr_name = slug_to_name.get(reg, {}).get(cr_slug) or crealm.get("name") or grealm_name
            if not cid or not cname or not cr_name or lvl < min_level:
                continue
            char_rows.append((reg, cr_name.lower(), cname.lower(), cr_name, cname, cr_slug, int(cid)))

    if roster_rows:
        ordered = sorted(roster_rows.values(), key=lambda x: (x[1], x[2], x[3], x[4]))
        with pg, pg.cursor() as cur:
            execute_values(
                cur,
                """INSERT INTO marketlens_import.blizzard_guild_rosters
                   (source_game, region, realm_key, name_key, faction, members, fetched_at)
                   VALUES %s
                   ON CONFLICT (source_game, region, realm_key, name_key, faction) DO UPDATE SET
                     members = excluded.members,
                     fetched_at = excluded.fetched_at""",
                ordered,
                page_size=50,
            )

    with sq:
        sq.executemany(
            "UPDATE guilds SET status = ?, members_count = ? WHERE region = ? AND realm_slug = ? AND guild_slug = ?",
            guild_updates,
        )
        sq.executemany(
            """INSERT OR IGNORE INTO characters(region, realm_key, name_key, realm, name, realm_slug, character_id)
               VALUES (?, ?, ?, ?, ?, ?, ?)""",
            char_rows,
        )

    return {"ok": ok_g, "miss": miss_g, "rosters": len(roster_rows), "members": total_m}


def reconcile_against_live_profiles(pg, sq: sqlite3.Connection) -> int:
    """Mark local SQLite characters already present in live character_armory_profiles as done (200)."""
    pending = sq.execute("SELECT region, character_id FROM characters WHERE status IS NULL AND character_id IS NOT NULL").fetchall()
    if not pending:
        return 0
    pending_set = set(pending)
    with pg.cursor() as cur:
        cur.execute("SELECT region, character_id FROM marketlens_import.character_armory_profiles WHERE source_game = 'retail'")
        existing = cur.fetchall()
    pg.commit()
    already = [(200, reg, cid) for (reg, cid) in existing if (reg, cid) in pending_set]
    if already:
        with sq:
            sq.executemany("UPDATE characters SET status = ? WHERE region = ? AND character_id = ?", already)
    return len(already)


def fetch_profile(api, row, slug_to_name):
    reg, rkey, nkey, realm, name, realm_slug = row
    name_slug = "-".join(name.lower().replace("'", "").split())
    url = STANDARD["api_url"](SOURCE, reg, realm_slug, name_slug)
    status, profile = api.get(url)
    if status == 200 and profile:
        actual_realm = (profile.get("realm") or {}).get("slug")
        if not profile.get("id") or (profile.get("name") or "").lower() != name.lower() or actual_realm != realm_slug:
            status = 409
            profile = None
    return {
        "row": row,
        "region": reg,
        "realm": slug_to_name.get(reg, {}).get(realm_slug) or realm,
        "realm_slug": realm_slug,
        "name": name,
        "name_slug": name_slug,
        "status": status,
        "profile": profile,
    }


def save_profiles_batch(pg, sq: sqlite3.Connection, results: list[dict]) -> Counter:
    now = datetime.now(timezone.utc)
    counts = Counter()
    ok_rows = []
    activity_rows = []
    miss_rows = []
    sq_updates = []

    for res in results:
        st = res["status"]
        counts[st] += 1
        reg, rkey, nkey, realm, name, realm_slug = res["row"]
        if st == 200:
            p = res["profile"]
            cid = int(p["id"])
            rm = p.get("realm") or {}
            cls = p.get("character_class") or {}
            race = p.get("race") or {}
            guild = p.get("guild") or {}
            realm_name = rm.get("name") or res["realm"]
            rslug = rm.get("slug") or res["realm_slug"]
            char_name = p.get("name") or res["name"]
            pid = STANDARD["public_id"](SOURCE, reg, res["realm"], res["name"])
            last_login = GUILD_MOD["dt_ms"](p.get("last_login_timestamp"))
            ok_rows.append((
                SOURCE, pid, reg, cid, rm.get("id"), realm_name, rslug, char_name,
                res["name_slug"], p.get("level"), cls.get("id"), cls.get("name"),
                race.get("id"), race.get("name"), (p.get("faction") or {}).get("name"),
                (p.get("gender") or {}).get("name"), guild.get("name"), p.get("average_item_level"),
                p.get("equipped_item_level"), p.get("achievement_points"), last_login, now, Json(p),
            ))
            if last_login is not None:
                activity_rows.append((SOURCE, reg, cid, last_login))
        elif st in (403, 404):
            miss_rows.append((SOURCE, reg, res["realm"], res["name"], st, now))
        sq_updates.append((st, reg, rkey, nkey))

    with pg, pg.cursor() as cur:
        if ok_rows:
            dedup_pid = {(r[0], r[1]): r for r in ok_rows}
            dedup_cid = {(r[2], r[3]): r for r in dedup_pid.values()}
            # Sort by (region, character_id) to prevent lock-order deadlocks with droplet jobs.
            batch_profiles = sorted(dedup_cid.values(), key=lambda r: (r[2], r[3]))
            batch_pids = [(r[0], r[1], r[2], r[3]) for r in batch_profiles]

            execute_values(
                cur,
                """DELETE FROM marketlens_import.character_armory_profiles p
                   USING (VALUES %s) v(source_game, public_id, region, cid)
                   WHERE p.source_game = v.source_game AND p.public_id = v.public_id
                     AND (p.region, p.character_id) <> (v.region, v.cid)""",
                batch_pids,
                template="(%s, %s::char(12), %s, %s::bigint)",
                page_size=200,
            )
            execute_values(
                cur,
                """INSERT INTO marketlens_import.character_armory_profiles
                   (source_game, public_id, region, character_id, realm_id, realm_name, realm_slug, name,
                    name_slug, level, class_id, class_name, race_id, race_name, faction, gender, guild_name,
                    average_item_level, equipped_item_level, achievement_points, last_login_at, fetched_at, profile_json)
                   VALUES %s
                   ON CONFLICT (source_game, region, character_id) DO UPDATE SET
                     public_id = excluded.public_id, realm_id = excluded.realm_id, realm_name = excluded.realm_name,
                     realm_slug = excluded.realm_slug, name = excluded.name, name_slug = excluded.name_slug,
                     level = excluded.level, class_id = excluded.class_id, class_name = excluded.class_name,
                     race_id = excluded.race_id, race_name = excluded.race_name, faction = excluded.faction,
                     gender = excluded.gender, guild_name = excluded.guild_name,
                     average_item_level = excluded.average_item_level, equipped_item_level = excluded.equipped_item_level,
                     achievement_points = excluded.achievement_points,
                     last_login_at = COALESCE(GREATEST(character_armory_profiles.last_login_at, excluded.last_login_at),
                                              excluded.last_login_at, character_armory_profiles.last_login_at),
                     fetched_at = excluded.fetched_at, profile_json = excluded.profile_json""",
                batch_profiles,
                page_size=200,
            )
            execute_values(
                cur,
                """INSERT INTO marketlens_import.character_armory_snapshots
                   (source_game, region, character_id, snapshot_at, profile_json, endpoint_status_json)
                   SELECT v.source_game, v.region, v.cid, v.snapshot_at, v.profile_json, '{}'::jsonb
                   FROM (VALUES %s) v(source_game, region, cid, snapshot_at, profile_json)
                   WHERE NOT EXISTS (
                     SELECT 1 FROM marketlens_import.character_armory_snapshots s
                     WHERE s.source_game = v.source_game AND s.region = v.region AND s.character_id = v.cid
                   )""",
                [(r[0], r[2], r[3], r[21], r[22]) for r in batch_profiles],
                template="(%s, %s, %s::bigint, %s::timestamptz, %s::jsonb)",
                page_size=200,
            )

        if activity_rows:
            dedup_act = {(r[0], r[1], r[2]): r for r in activity_rows}
            ordered_act = sorted(dedup_act.values(), key=lambda r: (r[1], r[2]))
            execute_values(
                cur,
                """INSERT INTO marketlens_import.guild_roster_activity (source_game, region, character_id, last_login_at)
                   VALUES %s
                   ON CONFLICT (source_game, region, character_id) DO UPDATE SET
                     last_login_at = GREATEST(guild_roster_activity.last_login_at, excluded.last_login_at)""",
                ordered_act,
                page_size=500,
            )

        if miss_rows:
            dedup_miss = {(r[0], r[1], r[2], r[3]): r for r in miss_rows}
            ordered_miss = sorted(dedup_miss.values(), key=lambda r: (r[1], r[2], r[3]))
            execute_values(
                cur,
                """INSERT INTO marketlens_import.character_armory_misses
                   (source_game, region, realm, name, status, checked_at) VALUES %s
                   ON CONFLICT (source_game, region, realm, name) DO UPDATE SET
                     status = excluded.status, checked_at = excluded.checked_at""",
                ordered_miss,
                page_size=500,
            )

    with sq:
        sq.executemany(
            "UPDATE characters SET status = ? WHERE region = ? AND realm_key = ? AND name_key = ?",
            sq_updates,
        )
    return counts


def main() -> None:
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--db", type=Path, default=DEFAULT_DB)
    ap.add_argument("--raids", nargs="+", default=["tier-mn-1"])
    ap.add_argument("--difficulties", nargs="+", default=["mythic", "heroic"])
    ap.add_argument("--pages-major", type=int, default=15)
    ap.add_argument("--pages-minor", type=int, default=5)
    ap.add_argument("--guild-chunk", type=int, default=100)
    ap.add_argument("--min-level", type=int, default=10)
    ap.add_argument("--rate", type=float, default=24.0)
    ap.add_argument("--workers", type=int, default=20)
    ap.add_argument("--chunk", type=int, default=500)
    ap.add_argument("--limit", type=int, default=0, help="Optional cap on characters to fetch (0 = all)")
    ap.add_argument("--skip-discovery", action="store_true")
    args = ap.parse_args()

    t0 = time.perf_counter()
    setup_idle_blizzard_keys()
    api = GUILD_MOD["KeepAliveBlizzard"](args.rate)
    print(f"Local PC ingest using Blizzard keys: {[s.client_id[:6] for s in api.pool.slots]} at rate={args.rate}/s", flush=True)

    slug_to_name, _ = load_realm_catalogs(api)
    print(f"Realm catalogs loaded: { {r: len(c) for r, c in slug_to_name.items()} }", flush=True)

    sq = init_sqlite(args.db)
    live, pg_dsn, pg_pw = load_live_pg_conn()
    pg = connect_pg(pg_dsn, pg_pw)

    try:
        if not args.skip_discovery:
            if sq.execute("SELECT count(*) FROM guilds").fetchone()[0] == 0:
                total_g = discover_raiderio_guilds(sq, args.raids, args.difficulties, args.pages_major, args.pages_minor)
                print(f"Discovered {total_g} unique Retail guilds from Raider.IO in {time.perf_counter() - t0:.1f}s", flush=True)

            pending_guilds = sq.execute(
                "SELECT region, realm_slug, guild_slug, realm_name, guild_name FROM guilds WHERE status IS NULL ORDER BY region, realm_slug, guild_slug"
            ).fetchall()
            print(f"Fetching {len(pending_guilds)} guild rosters from Blizzard...", flush=True)
            t_r0 = time.perf_counter()
            agg = Counter()
            with ThreadPoolExecutor(max_workers=args.workers) as pool:
                for offset in range(0, len(pending_guilds), args.guild_chunk):
                    batch = pending_guilds[offset : offset + args.guild_chunk]
                    res_chunk = list(pool.map(lambda g: fetch_guild_roster(api, g), batch))
                    for attempt in range(4):
                        try:
                            if pg.closed:
                                pg = connect_pg(pg_dsn, pg_pw)
                            s = save_guild_rosters_chunk(pg, sq, res_chunk, slug_to_name, args.min_level)
                            break
                        except (psycopg2.InterfaceError, psycopg2.OperationalError):
                            if attempt == 3:
                                raise
                            pg.close()
                            time.sleep(3 * (attempt + 1))
                    agg.update(s)
                    done_g = min(offset + len(batch), len(pending_guilds))
                    print(
                        f"Guilds {done_g}/{len(pending_guilds)} ({time.perf_counter() - t_r0:.1f}s) "
                        f"ok={agg['ok']} miss={agg['miss']} rosters_saved={agg['rosters']} members_seen={agg['members']}",
                        flush=True,
                    )

            skipped_existing = reconcile_against_live_profiles(pg, sq)
            print(f"Marked {skipped_existing} characters already in live character_armory_profiles as skipped", flush=True)

        total = sq.execute("SELECT count(*) FROM characters WHERE status IS NULL").fetchone()[0]
        if args.limit > 0:
            total = min(total, args.limit)
        print(f"Queued {total} unfetched Retail guild characters (est={total / args.rate / 3600:.2f}h)", flush=True)
        if total == 0:
            return

        totals = Counter()
        done = 0
        t_p0 = time.perf_counter()
        with ThreadPoolExecutor(max_workers=args.workers) as pool:
            while done < total:
                want = min(args.chunk, total - done)
                chunk = sq.execute(
                    "SELECT region, realm_key, name_key, realm, name, realm_slug FROM characters WHERE status IS NULL LIMIT ?",
                    (want,),
                ).fetchall()
                if not chunk:
                    break
                results = list(pool.map(lambda r: fetch_profile(api, r, slug_to_name), chunk))
                for attempt in range(4):
                    try:
                        if pg.closed:
                            pg = connect_pg(pg_dsn, pg_pw)
                        batch_counts = save_profiles_batch(pg, sq, results)
                        break
                    except (psycopg2.InterfaceError, psycopg2.OperationalError):
                        if attempt == 3:
                            raise
                        pg.close()
                        time.sleep(3 * (attempt + 1))
                totals.update(batch_counts)
                done += len(chunk)
                elapsed = time.perf_counter() - t_p0
                rate_actual = done / max(0.1, elapsed)
                eta_h = (total - done) / max(0.1, rate_actual) / 3600.0
                print(
                    f"Progress {done}/{total} ({100.0 * done / total:.1f}%) "
                    f"ok={totals[200]} 404={totals[404]} 403={totals[403]} 409={totals[409]} "
                    f"rate={rate_actual:.2f}/s eta={eta_h:.2f}h",
                    flush=True,
                )

        print(f"DONE elapsed_h={(time.perf_counter() - t0) / 3600:.2f} totals={dict(totals)}", flush=True)
    finally:
        if not pg.closed:
            pg.close()
        sq.close()
        live.close()


if __name__ == "__main__":
    main()
PY