#!/usr/bin/env python3
"""Classic Era, Hardcore, and Season of Discovery guild discovery, Blizzard harvest,
and 60-day last-seen processing.

Discovery sources:
  1. Raider.IO Classic Era (`https://era.raider.io/api/search`) 2-char prefix sweep
  2. Local character workspace (`~/Documents/MarketLensData/characters/characters.sqlite`)
  3. Local PostgreSQL compatibility DB (`marketlens_local`) if reachable

Harvest (Blizzard `profile-classic1x-{region}`):
  - Guild rosters (`/data/wow/guild/{realm}/{guild}/roster`)
  - Character profiles (`/profile/wow/character/{realm}/{name}`) for `last_login_timestamp`

Processing:
  - Filters & aggregates characters and guilds active in the last 60 days
  - Writes summary JSON and CSV outputs under `scratch/classic_era_60d/`
"""
from __future__ import annotations

import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import csv
from datetime import datetime, timezone, timedelta
import json
import os
from pathlib import Path
import re
import runpy
import sqlite3
import ssl
import string
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

import psycopg2

REPO = Path(__file__).resolve().parent.parent
TOOLS = REPO / "tools"
GUILD_MOD = runpy.run_path(str(TOOLS / "sync-guild-activity.py"))
STANDARD = runpy.run_path(str(TOOLS / "sync-character-armory.py"))

SOURCES = ("classic", "hardcore", "sod")
REGIONS = ("us", "eu", "kr", "tw")
DEFAULT_SQLITE = REPO / "scratch" / "classic_era_guild_harvest.sqlite"
DEFAULT_WORKSPACE_DB = Path.home() / "Documents" / "MarketLensData" / "characters" / "characters.sqlite"
DEFAULT_PG_DSN = os.getenv("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
DEFAULT_OUT_DIR = REPO / "scratch" / "classic_era_60d"

HARDCORE_SLUGS = {
    "doomhowl", "soulseeker", "defias-pillager", "skull-rock",
    "stitches", "nekrosh", "makgora", "voidwalker", "teremus",
}
SOD_SLUGS = {
    "wild-growth", "crusader-strike", "living-flame", "lone-wolf",
    "chaos-bolt", "lava-lash", "penance-au", "shadowstrike-au",
}


def setup_blizzard_keys() -> None:
    """Load Blizzard keys from .env, preferring dedicated + TBC keys to avoid colliding with Forever."""
    GUILD_MOD["load_dotenv"](REPO / ".env")
    pairs: list[tuple[str, str, str | None]] = []
    seen_ids: set[str] = set()
    candidates = [
        ("BLIZZARD_CLIENT_ID", "BLIZZARD_CLIENT_SECRET", None),
        ("BLIZZARD_CLIENT_ID_2", "BLIZZARD_CLIENT_SECRET_2", None),
        ("WOWCENSUS_TBC_CLIENT_ID", "WOWCENSUS_TBC_CLIENT_SECRET", None),
        ("BLIZZARD_CLIENT_ID_EU", "BLIZZARD_CLIENT_SECRET_EU", "EU"),
    ]
    for cid_k, sec_k, reg in candidates:
        cid = (os.environ.get(cid_k) or "").strip()
        sec = (os.environ.get(sec_k) or "").strip()
        if cid and sec and cid not in seen_ids:
            seen_ids.add(cid)
            pairs.append((cid, sec, reg))
    if not pairs:
        raise SystemExit("No Blizzard API keys configured in .env")
    for k in list(os.environ):
        if k.startswith(("BLIZZARD_CLIENT_ID", "BLIZZARD_CLIENT_SECRET")) or k == "BLIZZARD_API_KEYS":
            del os.environ[k]
    global_idx = 0
    eu_idx = 0
    for cid, sec, reg in pairs:
        if reg == "EU":
            suffix = "_EU" if eu_idx == 0 else f"_EU_{eu_idx + 1}"
            eu_idx += 1
        else:
            suffix = "" if global_idx == 0 else f"_{global_idx + 1}"
            global_idx += 1
        os.environ[f"BLIZZARD_CLIENT_ID{suffix}"] = cid
        os.environ[f"BLIZZARD_CLIENT_SECRET{suffix}"] = sec


def open_db(path: Path) -> sqlite3.Connection:
    path.parent.mkdir(parents=True, exist_ok=True)
    sq = sqlite3.connect(str(path), timeout=30)
    sq.execute("PRAGMA journal_mode=WAL")
    sq.execute("PRAGMA synchronous=NORMAL")
    sq.executescript(
        """
        CREATE TABLE IF NOT EXISTS realms (
            region TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            realm_name TEXT NOT NULL,
            source_game TEXT NOT NULL,
            blizzard_category TEXT,
            blizzard_type TEXT,
            PRIMARY KEY (region, realm_slug)
        );
        CREATE TABLE IF NOT EXISTS guilds (
            source_game TEXT NOT NULL,
            region TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            guild_slug TEXT NOT NULL,
            realm_name TEXT NOT NULL,
            guild_name TEXT NOT NULL,
            faction TEXT,
            discovered_via TEXT NOT NULL,
            roster_status INTEGER,
            members_total INTEGER DEFAULT 0,
            fetched_at TEXT,
            PRIMARY KEY (source_game, region, realm_slug, guild_slug)
        );
        CREATE TABLE IF NOT EXISTS guild_members (
            source_game TEXT NOT NULL,
            region TEXT NOT NULL,
            guild_realm_slug TEXT NOT NULL,
            guild_slug TEXT NOT NULL,
            char_realm_slug TEXT NOT NULL,
            name_key TEXT NOT NULL,
            char_name TEXT NOT NULL,
            character_id INTEGER,
            level INTEGER,
            rank INTEGER,
            PRIMARY KEY (source_game, region, guild_realm_slug, guild_slug, char_realm_slug, name_key)
        );
        CREATE TABLE IF NOT EXISTS characters (
            source_game TEXT NOT NULL,
            region TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            name_key TEXT NOT NULL,
            realm_name TEXT NOT NULL,
            name TEXT NOT NULL,
            character_id INTEGER,
            level INTEGER,
            guild_name TEXT,
            guild_realm_slug TEXT,
            faction TEXT,
            class_name TEXT,
            race_name TEXT,
            login_at INTEGER,
            census_at INTEGER,
            profile_at TEXT,
            profile_status INTEGER,
            discovered_via TEXT NOT NULL,
            PRIMARY KEY (source_game, region, realm_slug, name_key)
        );
        CREATE TABLE IF NOT EXISTS checkpoints (
            key TEXT PRIMARY KEY,
            value TEXT NOT NULL
        );
        CREATE INDEX IF NOT EXISTS idx_guilds_status ON guilds(roster_status, source_game, region);
        CREATE INDEX IF NOT EXISTS idx_chars_due ON characters(profile_status, source_game, region, level);
        CREATE INDEX IF NOT EXISTS idx_chars_seen ON characters(source_game, login_at, census_at);
        """
    )
    sq.commit()
    return sq


def slugify_request(value: str) -> str:
    return GUILD_MOD["slugify_request"](value)


def alt_guild_slug(name: str) -> str:
    cleaned = re.sub(r"[^\w\s-]", "", name.lower(), flags=re.UNICODE).replace("_", "")
    return "-".join(cleaned.split())


def classify_realm(slug: str, name: str, category: str | None) -> str | None:
    if any(tok in slug for tok in ("cwow", "-web", "gmss")) or "CWOW" in name.upper():
        return None
    if slug in HARDCORE_SLUGS or (category and "Hardcore" in category):
        return "hardcore"
    if slug in SOD_SLUGS or (category and "Seasonal" in category):
        return "sod"
    return "classic"


def sync_realm_catalog(api, sq: sqlite3.Connection) -> dict[tuple[str, str], tuple[str, str]]:
    """Fetch Classic1x realms from Blizzard and store classified realms in SQLite."""
    rows = []
    for reg in REGIONS:
        st, body = api.get(
            f"https://{reg}.api.blizzard.com/data/wow/search/realm?namespace=dynamic-classic1x-{reg}&_page=1"
        )
        if st != 200 or not body:
            raise RuntimeError(f"Blizzard classic1x realm search failed for {reg}: HTTP {st}")
        for entry in body.get("results", []):
            d = entry.get("data") or {}
            slug = (d.get("slug") or "").strip().lower()
            name = ((d.get("name") or {}).get("en_US") or "").strip()
            cat = ((d.get("category") or {}).get("en_US") or "").strip()
            typ = (((d.get("type") or {}).get("name") or {}).get("en_US") or "").strip()
            src = classify_realm(slug, name, cat)
            if not slug or not name or not src:
                continue
            rows.append((reg, slug, name, src, cat, typ))
    with sq:
        sq.executemany(
            """INSERT INTO realms(region, realm_slug, realm_name, source_game, blizzard_category, blizzard_type)
               VALUES (?, ?, ?, ?, ?, ?)
               ON CONFLICT(region, realm_slug) DO UPDATE SET
                 realm_name=excluded.realm_name,
                 source_game=excluded.source_game,
                 blizzard_category=excluded.blizzard_category,
                 blizzard_type=excluded.blizzard_type""",
            rows,
        )
    catalog = {
        (reg, slug): (src, name)
        for reg, slug, src, name in sq.execute("SELECT region, realm_slug, source_game, realm_name FROM realms")
    }
    counts = Counter(src for src, _ in catalog.values())
    print(f"Realms loaded from Blizzard classic1x: {dict(counts)}", flush=True)
    return catalog


def build_name_lookup(sq: sqlite3.Connection) -> dict[tuple[str, str], tuple[str, str, str]]:
    out: dict[tuple[str, str], tuple[str, str, str]] = {}
    for reg, slug, name, src in sq.execute("SELECT region, realm_slug, realm_name, source_game FROM realms"):
        out[(reg, name.casefold())] = (src, slug, name)
        out[(reg, slug)] = (src, slug, name)
        out[(reg, slugify_request(name))] = (src, slug, name)
    return out


def merge_guild_source(existing: str | None, new: str) -> str:
    if not existing:
        return new
    parts = set(existing.split("+"))
    parts.add(new)
    return "+".join(sorted(parts))


def seed_from_workspace(sq: sqlite3.Connection, workspace_db: Path, name_lookup: dict) -> None:
    if not workspace_db.is_file():
        print(f"Workspace DB not found: {workspace_db}", flush=True)
        return
    ws = sqlite3.connect(f"file:{workspace_db}?mode=ro", uri=True, timeout=15)
    guilds_map: dict[tuple[str, str, str, str], tuple[str, str]] = {}
    char_rows = []
    try:
        for src in SOURCES:
            rows = ws.execute(
                """SELECT region, realm, name, character_id, level, guild, census_at, login_at, profile_at, status
                   FROM characters WHERE source=?""",
                (src,),
            ).fetchall()
            for reg, realm, name, cid, lvl, guild, census_at, login_at, profile_at, status in rows:
                info = name_lookup.get((reg, (realm or "").casefold())) or name_lookup.get((reg, slugify_request(realm or "")))
                if not info:
                    continue
                actual_src, rslug, rname = info
                gname = (guild or "").strip()
                # Strip "-HomeRealm" suffix if census appended it
                if "-" in gname:
                    base_g, suffix_r = gname.rsplit("-", 1)
                    s_info = name_lookup.get((reg, suffix_r.strip().casefold()))
                    if s_info:
                        g_src, g_rslug, g_rname = s_info
                        gslug = slugify_request(base_g)
                        if gslug:
                            guilds_map[(g_src, reg, g_rslug, gslug)] = (g_rname, base_g.strip())
                        gname = base_g.strip()
                        g_rslug_for_char = g_rslug
                    else:
                        gslug = slugify_request(gname)
                        if gslug:
                            guilds_map[(actual_src, reg, rslug, gslug)] = (rname, gname)
                        g_rslug_for_char = rslug
                elif gname:
                    gslug = slugify_request(gname)
                    if gslug:
                        guilds_map[(actual_src, reg, rslug, gslug)] = (rname, gname)
                    g_rslug_for_char = rslug
                else:
                    g_rslug_for_char = None

                char_rows.append((
                    actual_src, reg, rslug, name.casefold(), rname, name, cid, lvl,
                    gname or None, g_rslug_for_char, None, None, None,
                    login_at, census_at, profile_at, status, "workspace",
                ))
    finally:
        ws.close()

    with sq:
        sq.executemany(
            """INSERT INTO guilds(source_game, region, realm_slug, guild_slug, realm_name, guild_name, discovered_via)
               VALUES (?, ?, ?, ?, ?, ?, 'workspace')
               ON CONFLICT(source_game, region, realm_slug, guild_slug) DO UPDATE SET
                 discovered_via=CASE
                   WHEN instr(guilds.discovered_via, 'workspace')>0 THEN guilds.discovered_via
                   ELSE guilds.discovered_via || '+workspace' END""",
            [(s, r, rs, gs, rn, gn) for (s, r, rs, gs), (rn, gn) in guilds_map.items()],
        )
        sq.executemany(
            """INSERT INTO characters(
                 source_game, region, realm_slug, name_key, realm_name, name,
                 character_id, level, guild_name, guild_realm_slug, faction, class_name, race_name,
                 login_at, census_at, profile_at, profile_status, discovered_via
               ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
               ON CONFLICT(source_game, region, realm_slug, name_key) DO UPDATE SET
                 character_id=coalesce(excluded.character_id, characters.character_id),
                 level=coalesce(excluded.level, characters.level),
                 guild_name=coalesce(characters.guild_name, excluded.guild_name),
                 guild_realm_slug=coalesce(characters.guild_realm_slug, excluded.guild_realm_slug),
                 login_at=max(coalesce(characters.login_at, 0), coalesce(excluded.login_at, 0)),
                 census_at=max(coalesce(characters.census_at, 0), coalesce(excluded.census_at, 0)),
                 profile_at=CASE
                   WHEN excluded.profile_at IS NOT NULL AND (characters.profile_at IS NULL OR excluded.profile_at > characters.profile_at)
                   THEN excluded.profile_at ELSE characters.profile_at END,
                 profile_status=CASE
                   WHEN excluded.profile_at IS NOT NULL AND (characters.profile_at IS NULL OR excluded.profile_at >= characters.profile_at)
                   THEN excluded.profile_status ELSE characters.profile_status END""",
            char_rows,
        )
    print(f"Seeded from workspace: {len(guilds_map)} guilds, {len(char_rows)} characters", flush=True)


def seed_from_pg(sq: sqlite3.Connection, dsn: str, name_lookup: dict) -> None:
    try:
        conn = psycopg2.connect(dsn, connect_timeout=5, application_name="classic-era-harvest-seed")
    except Exception as exc:
        print(f"Local PG unavailable ({exc}); skipping PG seed", flush=True)
        return
    guilds_map: dict[tuple[str, str, str, str], tuple[str, str]] = {}
    try:
        with conn.cursor() as cur:
            cur.execute(
                """SELECT source_game, marketlens_import.collection_region_at(cgame, 0) AS reg, cgame, guild
                   FROM marketlens_import.census_guild_counts
                   WHERE source_game = ANY(%s) AND trim(coalesce(guild, '')) <> ''""",
                (list(SOURCES),),
            )
            for src, reg, cgame, guild in cur.fetchall():
                if reg not in REGIONS:
                    continue
                tail = cgame.split(":", 3)[-1]
                realm_part = tail.rsplit("-", 1)[0]
                gname = guild.strip()
                if "-" in gname:
                    base_g, suffix_r = gname.rsplit("-", 1)
                    s_info = name_lookup.get((reg, suffix_r.strip().casefold()))
                    if s_info:
                        g_src, g_rslug, g_rname = s_info
                        gslug = slugify_request(base_g)
                        if gslug:
                            guilds_map[(g_src, reg, g_rslug, gslug)] = (g_rname, base_g.strip())
                        continue
                info = name_lookup.get((reg, realm_part.casefold())) or name_lookup.get((reg, slugify_request(realm_part)))
                if info:
                    g_src, g_rslug, g_rname = info
                    gslug = slugify_request(gname)
                    if gslug:
                        guilds_map[(g_src, reg, g_rslug, gslug)] = (g_rname, gname)
    finally:
        conn.close()

    with sq:
        sq.executemany(
            """INSERT INTO guilds(source_game, region, realm_slug, guild_slug, realm_name, guild_name, discovered_via)
               VALUES (?, ?, ?, ?, ?, ?, 'census-pg')
               ON CONFLICT(source_game, region, realm_slug, guild_slug) DO UPDATE SET
                 discovered_via=CASE
                   WHEN instr(guilds.discovered_via, 'census-pg')>0 THEN guilds.discovered_via
                   ELSE guilds.discovered_via || '+census-pg' END""",
            [(s, r, rs, gs, rn, gn) for (s, r, rs, gs), (rn, gn) in guilds_map.items()],
        )
    print(f"Seeded from local PG census_guild_counts: {len(guilds_map)} guilds", flush=True)


def rio_search_get(term: str, ctx: ssl.SSLContext) -> dict:
    url = "https://era.raider.io/api/search?" + urllib.parse.urlencode({"term": term})
    req = urllib.request.Request(
        url,
        headers={"User-Agent": "WoWCensus/1.0 classic-era-discovery", "Accept": "application/json"},
    )
    for attempt in range(4):
        try:
            with urllib.request.urlopen(req, timeout=15, context=ctx) as resp:
                return json.load(resp)
        except urllib.error.HTTPError as err:
            wait = err.headers.get("Retry-After", "") if err.headers else ""
            delay = int(wait) if wait.isdecimal() else min(30, 2 ** (attempt + 1))
            err.close()
            if err.code not in (429, 500, 502, 503, 504) or attempt == 3:
                return {}
            time.sleep(delay)
        except (OSError, ValueError):
            if attempt == 3:
                return {}
            time.sleep(2 ** attempt)
    return {}


def discover_raiderio(sq: sqlite3.Connection, catalog: dict, limit_terms: int = 0) -> None:
    """Sweep 2-character search prefixes on era.raider.io/api/search."""
    row = sq.execute("SELECT value FROM checkpoints WHERE key='rio_era_search_idx'").fetchone()
    start_idx = int(row[0]) if row else 0
    chars = string.ascii_lowercase
    terms = [a + b for a in chars for b in chars]
    if start_idx >= len(terms):
        print(f"Raider.IO era search already complete ({len(terms)} terms)", flush=True)
        return
    end_idx = len(terms) if limit_terms <= 0 else min(len(terms), start_idx + limit_terms)
    try:
        import certifi
        ctx = ssl.create_default_context(cafile=certifi.where())
    except ImportError:
        ctx = ssl._create_unverified_context()

    t0 = time.perf_counter()
    new_guilds = 0
    batch_guilds = []
    batch_chars = []
    for idx in range(start_idx, end_idx):
        term = terms[idx]
        data = rio_search_get(term, ctx)
        for m in data.get("matches", []):
            mtype = m.get("type")
            d = m.get("data") or {}
            reg = ((d.get("region") or {}).get("slug") or "").lower()
            rm = d.get("realm") or {}
            rslug = (rm.get("slug") or "").lower()
            info = catalog.get((reg, rslug))
            if not info:
                continue
            src, rname = info
            if mtype == "guild":
                gname = (d.get("name") or "").strip()
                gslug = slugify_request(gname)
                if gname and gslug:
                    batch_guilds.append((src, reg, rslug, gslug, rname, gname, (d.get("faction") or "").capitalize() or None))
            elif mtype == "character":
                cname = (d.get("name") or "").strip()
                if cname:
                    batch_chars.append((
                        src, reg, rslug, cname.casefold(), rname, cname,
                        ((d.get("faction") or "").capitalize() or None),
                        ((d.get("class") or {}).get("name") or None),
                    ))
        if (idx + 1) % 25 == 0 or idx == end_idx - 1:
            with sq:
                before = sq.execute("SELECT count(*) FROM guilds").fetchone()[0]
                sq.executemany(
                    """INSERT INTO guilds(source_game, region, realm_slug, guild_slug, realm_name, guild_name, faction, discovered_via)
                       VALUES (?, ?, ?, ?, ?, ?, ?, 'raiderio')
                       ON CONFLICT(source_game, region, realm_slug, guild_slug) DO UPDATE SET
                         faction=coalesce(guilds.faction, excluded.faction),
                         discovered_via=CASE
                           WHEN instr(guilds.discovered_via, 'raiderio')>0 THEN guilds.discovered_via
                           ELSE guilds.discovered_via || '+raiderio' END""",
                    batch_guilds,
                )
                after = sq.execute("SELECT count(*) FROM guilds").fetchone()[0]
                new_guilds += after - before
                sq.executemany(
                    """INSERT INTO characters(source_game, region, realm_slug, name_key, realm_name, name, faction, class_name, discovered_via)
                       VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'raiderio')
                       ON CONFLICT(source_game, region, realm_slug, name_key) DO NOTHING""",
                    batch_chars,
                )
                sq.execute(
                    "INSERT INTO checkpoints VALUES ('rio_era_search_idx', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
                    (str(idx + 1),),
                )
            batch_guilds.clear()
            batch_chars.clear()
            print(
                f"Raider.IO search {idx + 1}/{len(terms)} ({time.perf_counter() - t0:.1f}s) "
                f"new_guilds_total={new_guilds} total_guilds={after}",
                flush=True,
            )
        time.sleep(0.08)


def fetch_guild_rosters(api, sq: sqlite3.Connection, catalog: dict, workers: int, limit: int = 0) -> None:
    pending = sq.execute(
        """SELECT source_game, region, realm_slug, guild_slug, realm_name, guild_name
           FROM guilds WHERE roster_status IS NULL
           ORDER BY CASE region WHEN 'us' THEN 0 WHEN 'eu' THEN 1 ELSE 2 END, source_game, realm_slug, guild_slug"""
    ).fetchall()
    if limit > 0:
        pending = pending[:limit]
    if not pending:
        print("All discovered guilds already have roster_status", flush=True)
        return
    print(f"Fetching {len(pending)} Blizzard classic1x guild rosters...", flush=True)

    def get_one(row):
        src, reg, rslug, gslug, rname, gname = row
        url = GUILD_MOD["guild_roster_url"](src, reg, rslug, gslug)
        st, body = api.get(url)
        if st == 404:
            alt = alt_guild_slug(gname)
            if alt and alt != gslug:
                st, body = api.get(GUILD_MOD["guild_roster_url"](src, reg, rslug, alt))
        return row, st, body

    t0 = time.perf_counter()
    done = 0
    stats = Counter()
    chunk_size = 100
    with ThreadPoolExecutor(max_workers=workers) as pool:
        for offset in range(0, len(pending), chunk_size):
            batch = pending[offset : offset + chunk_size]
            results = list(pool.map(get_one, batch))
            now_iso = datetime.now(timezone.utc).isoformat()
            guild_updates = []
            member_rows = []
            char_rows = []
            for row, st, body in results:
                src, reg, rslug, gslug, rname, gname = row
                stats[st] += 1
                if st != 200 or not body:
                    guild_updates.append((gname, None, st, 0, now_iso, src, reg, rslug, gslug))
                    continue
                ginfo = body.get("guild") or {}
                faction = (ginfo.get("faction") or {}).get("name")
                actual_gname = ginfo.get("name") or gname
                members = body.get("members") or []
                guild_updates.append((actual_gname, faction, 200, len(members), now_iso, src, reg, rslug, gslug))
                for entry in members:
                    ch = entry.get("character") or {}
                    cid = ch.get("id")
                    cname = (ch.get("name") or "").strip()
                    lvl = int(ch.get("level") or 0)
                    cr_slug = ((ch.get("realm") or {}).get("slug") or rslug).lower()
                    c_info = catalog.get((reg, cr_slug))
                    c_src, cr_name = c_info if c_info else (src, rname)
                    if not cname:
                        continue
                    member_rows.append((
                        src, reg, rslug, gslug, cr_slug, cname.casefold(), cname, cid, lvl, entry.get("rank")
                    ))
                    char_rows.append((
                        c_src, reg, cr_slug, cname.casefold(), cr_name, cname, cid, lvl,
                        actual_gname, rslug, faction, None, None, "blizzard-roster",
                    ))
            with sq:
                sq.executemany(
                    """UPDATE guilds
                       SET guild_name=?, faction=coalesce(?, faction), roster_status=?, members_total=?, fetched_at=?
                       WHERE source_game=? AND region=? AND realm_slug=? AND guild_slug=?""",
                    guild_updates,
                )
                sq.executemany(
                    """INSERT INTO guild_members(
                         source_game, region, guild_realm_slug, guild_slug,
                         char_realm_slug, name_key, char_name, character_id, level, rank
                       ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                       ON CONFLICT(source_game, region, guild_realm_slug, guild_slug, char_realm_slug, name_key)
                       DO UPDATE SET character_id=coalesce(excluded.character_id, guild_members.character_id),
                                     level=excluded.level, rank=excluded.rank""",
                    member_rows,
                )
                sq.executemany(
                    """INSERT INTO characters(
                         source_game, region, realm_slug, name_key, realm_name, name,
                         character_id, level, guild_name, guild_realm_slug, faction, class_name, race_name,
                         discovered_via
                       ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                       ON CONFLICT(source_game, region, realm_slug, name_key) DO UPDATE SET
                         character_id=coalesce(excluded.character_id, characters.character_id),
                         level=max(coalesce(characters.level, 0), coalesce(excluded.level, 0)),
                         guild_name=coalesce(excluded.guild_name, characters.guild_name),
                         guild_realm_slug=coalesce(excluded.guild_realm_slug, characters.guild_realm_slug),
                         faction=coalesce(characters.faction, excluded.faction),
                         discovered_via=CASE
                           WHEN instr(characters.discovered_via, 'blizzard-roster')>0 THEN characters.discovered_via
                           ELSE characters.discovered_via || '+blizzard-roster' END""",
                    char_rows,
                )
            done += len(batch)
            elapsed = time.perf_counter() - t0
            print(
                f"Rosters {done}/{len(pending)} ({elapsed:.1f}s, {done / max(0.1, elapsed):.1f}/s) "
                f"ok={stats[200]} 404={stats[404]} members_queued={len(member_rows)}",
                flush=True,
            )


def fetch_character_profiles(
    api,
    sq: sqlite3.Connection,
    catalog: dict,
    workers: int,
    max_age_days: int,
    min_level: int,
    limit: int = 0,
    seconds: float = 0.0,
) -> None:
    cutoff_iso = (datetime.now(timezone.utc) - timedelta(days=max_age_days)).isoformat()
    query = """
        SELECT source_game, region, realm_slug, name_key, realm_name, name
        FROM characters
        WHERE (level IS NULL OR level >= ?)
          AND (profile_at IS NULL OR profile_at < ?)
          AND (profile_status IS NULL OR profile_status NOT IN (403, 404, 409))
        ORDER BY (profile_at IS NOT NULL),
                 coalesce(level, 0) DESC,
                 CASE region WHEN 'us' THEN 0 WHEN 'eu' THEN 1 ELSE 2 END,
                 source_game, realm_slug, name_key
    """
    rows = sq.execute(query, (min_level, cutoff_iso)).fetchall()
    if limit > 0:
        rows = rows[:limit]
    if not rows:
        print("No stale/unfetched character profiles due", flush=True)
        return
    print(f"Fetching {len(rows)} Blizzard classic1x character profiles (min_level={min_level}, max_age={max_age_days}d)...", flush=True)

    def get_one(row):
        src, reg, rslug, nkey, rname, cname = row
        nslug = slugify_request(cname)
        url = GUILD_MOD["character_profile_url"](src, reg, rslug, nslug)
        st, body = api.get(url)
        if st == 200 and body:
            actual_realm = (body.get("realm") or {}).get("slug")
            if not body.get("id") or (body.get("name") or "").casefold() != cname.casefold() or actual_realm != rslug:
                st = 409
                body = None
        return row, st, body

    t0 = time.perf_counter()
    deadline = (t0 + seconds) if seconds > 0 else None
    done = 0
    stats = Counter()
    chunk_size = 500
    with ThreadPoolExecutor(max_workers=workers) as pool:
        for offset in range(0, len(rows), chunk_size):
            if deadline is not None and time.perf_counter() >= deadline:
                print(f"Profile collection deadline reached ({seconds}s); saved {done} profiles", flush=True)
                break
            batch = rows[offset : offset + chunk_size]
            results = list(pool.map(get_one, batch))
            now_iso = datetime.now(timezone.utc).isoformat()
            updates = []
            new_guilds = []
            for row, st, body in results:
                src, reg, rslug, nkey, rname, cname = row
                stats[st] += 1
                if st == 200 and body:
                    cid = int(body["id"])
                    lvl = body.get("level")
                    g = body.get("guild") or {}
                    gname = (g.get("name") or "").strip() or None
                    g_rslug = ((g.get("realm") or {}).get("slug") or rslug).lower() if gname else None
                    faction = (body.get("faction") or {}).get("name")
                    cls_name = (body.get("character_class") or {}).get("name")
                    race_name = (body.get("race") or {}).get("name")
                    login_ms = body.get("last_login_timestamp")
                    login_at = int(login_ms // 1000) if login_ms else None
                    updates.append((
                        cid, lvl, gname, g_rslug, faction, cls_name, race_name,
                        login_at, now_iso, 200, src, reg, rslug, nkey,
                    ))
                    if gname and g_rslug:
                        g_info = catalog.get((reg, g_rslug))
                        g_src, g_rname = g_info if g_info else (src, rname)
                        gslug = slugify_request(gname)
                        if gslug:
                            new_guilds.append((g_src, reg, g_rslug, gslug, g_rname, gname, faction))
                else:
                    updates.append((
                        None, None, None, None, None, None, None,
                        None, now_iso, st, src, reg, rslug, nkey,
                    ))
            with sq:
                sq.executemany(
                    """UPDATE characters SET
                         character_id=coalesce(?, character_id),
                         level=coalesce(?, level),
                         guild_name=CASE WHEN ?=200 THEN ? ELSE guild_name END,
                         guild_realm_slug=CASE WHEN ?=200 THEN ? ELSE guild_realm_slug END,
                         faction=coalesce(?, faction),
                         class_name=coalesce(?, class_name),
                         race_name=coalesce(?, race_name),
                         login_at=max(coalesce(login_at, 0), coalesce(?, 0)),
                         profile_at=?,
                         profile_status=?
                       WHERE source_game=? AND region=? AND realm_slug=? AND name_key=?""",
                    [
                        (u[0], u[1], u[9], u[2], u[9], u[3], u[4], u[5], u[6], u[7], u[8], u[9], u[10], u[11], u[12], u[13])
                        for u in updates
                    ],
                )
                if new_guilds:
                    sq.executemany(
                        """INSERT INTO guilds(source_game, region, realm_slug, guild_slug, realm_name, guild_name, faction, discovered_via)
                           VALUES (?, ?, ?, ?, ?, ?, ?, 'blizzard-profile')
                           ON CONFLICT(source_game, region, realm_slug, guild_slug) DO NOTHING""",
                        new_guilds,
                    )
            done += len(batch)
            elapsed = time.perf_counter() - t0
            rate_actual = done / max(0.1, elapsed)
            eta_m = (len(rows) - done) / max(0.1, rate_actual) / 60.0
            print(
                f"Profiles {done}/{len(rows)} ({100.0 * done / len(rows):.1f}%) "
                f"ok={stats[200]} 404={stats[404]} 403={stats[403]} 409={stats[409]} "
                f"rate={rate_actual:.1f}/s eta={eta_m:.1f}m",
                flush=True,
            )


def generate_60d_report(sq: sqlite3.Connection, out_dir: Path, days: int = 60) -> dict:
    out_dir.mkdir(parents=True, exist_ok=True)
    now_ts = int(time.time())
    cutoff_ts = now_ts - days * 86400
    now_iso = datetime.fromtimestamp(now_ts, timezone.utc).isoformat()
    cutoff_iso = datetime.fromtimestamp(cutoff_ts, timezone.utc).isoformat()

    def ts_iso(ts: int | None) -> str:
        if not ts or ts <= 0:
            return ""
        return datetime.fromtimestamp(ts, timezone.utc).isoformat()

    summary: dict = {
        "generated_at_utc": now_iso,
        "window_days": days,
        "cutoff_utc": cutoff_iso,
        "editions": {},
        "guild_discovery_sources": {},
    }

    for src, via, cnt in sq.execute(
        "SELECT source_game, discovered_via, count(*) FROM guilds GROUP BY 1, 2 ORDER BY 1, 3 DESC"
    ):
        summary["guild_discovery_sources"].setdefault(src, {})[via] = cnt

    for src in SOURCES:
        g_row = sq.execute(
            """SELECT count(*),
                      sum(CASE WHEN roster_status=200 THEN 1 ELSE 0 END),
                      sum(CASE WHEN roster_status=404 THEN 1 ELSE 0 END),
                      coalesce(sum(members_total), 0)
               FROM guilds WHERE source_game=?""",
            (src,),
        ).fetchone()
        c_row = sq.execute(
            """SELECT count(*),
                      sum(CASE WHEN login_at >= ? THEN 1 ELSE 0 END),
                      sum(CASE WHEN census_at >= ? THEN 1 ELSE 0 END),
                      sum(CASE WHEN max(coalesce(login_at,0), coalesce(census_at,0)) >= ? THEN 1 ELSE 0 END),
                      sum(CASE WHEN profile_status=200 THEN 1 ELSE 0 END)
               FROM characters WHERE source_game=?""",
            (cutoff_ts, cutoff_ts, cutoff_ts, src),
        ).fetchone()
        by_region = {}
        for reg, tot, act_login, act_any in sq.execute(
            """SELECT region,
                      count(*),
                      sum(CASE WHEN login_at >= ? THEN 1 ELSE 0 END),
                      sum(CASE WHEN max(coalesce(login_at,0), coalesce(census_at,0)) >= ? THEN 1 ELSE 0 END)
               FROM characters WHERE source_game=? GROUP BY region ORDER BY 2 DESC""",
            (cutoff_ts, cutoff_ts, src),
        ):
            by_region[reg] = {
                "characters_total": tot,
                "active_login_60d": act_login or 0,
                "active_any_60d": act_any or 0,
            }
        summary["editions"][src] = {
            "guilds_discovered": g_row[0],
            "guilds_roster_ok": g_row[1] or 0,
            "guilds_roster_404": g_row[2] or 0,
            "roster_slots_total": g_row[3] or 0,
            "characters_total": c_row[0],
            "characters_with_blizzard_profile": c_row[4] or 0,
            "active_blizzard_login_60d": c_row[1] or 0,
            "active_census_60d": c_row[2] or 0,
            "active_combined_60d": c_row[3] or 0,
            "by_region": by_region,
        }

    # Export active characters last seen in last 60 days
    chars_csv = out_dir / "characters_active_60d.csv"
    active_chars_written = 0
    with chars_csv.open("w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow([
            "source_game", "region", "realm_name", "name", "level", "class_name",
            "race_name", "faction", "guild_name", "last_login_utc", "census_last_seen_utc",
            "effective_last_seen_utc", "days_since_seen", "discovered_via",
        ])
        for row in sq.execute(
            """SELECT source_game, region, realm_name, name, level, class_name, race_name,
                      faction, guild_name, login_at, census_at,
                      max(coalesce(login_at,0), coalesce(census_at,0)) AS eff, discovered_via
               FROM characters
               WHERE max(coalesce(login_at,0), coalesce(census_at,0)) >= ?
               ORDER BY source_game, eff DESC, region, realm_name, name""",
            (cutoff_ts,),
        ):
            eff = row[11]
            days_ago = round((now_ts - eff) / 86400.0, 2)
            w.writerow([
                row[0], row[1], row[2], row[3], row[4] or "", row[5] or "", row[6] or "",
                row[7] or "", row[8] or "", ts_iso(row[9]), ts_iso(row[10]),
                ts_iso(eff), days_ago, row[12],
            ])
            active_chars_written += 1

    # Export guild-level 60-day activity rollup (single-pass char aggregation avoids O(G*C) scan)
    guilds_csv = out_dir / "guilds_60d.csv"
    char_agg: dict[tuple[str, str, str, str], list[int]] = {}
    for src, reg, g_rslug, rslug, gname, cnt, act_login, act_any, newest in sq.execute(
        """SELECT source_game, region, coalesce(guild_realm_slug, ''), realm_slug, guild_name,
                  count(*),
                  sum(CASE WHEN login_at >= ? THEN 1 ELSE 0 END),
                  sum(CASE WHEN max(coalesce(login_at,0), coalesce(census_at,0)) >= ? THEN 1 ELSE 0 END),
                  max(max(coalesce(login_at,0), coalesce(census_at,0)))
           FROM characters
           WHERE guild_name IS NOT NULL AND guild_name <> ''
           GROUP BY source_game, region, coalesce(guild_realm_slug, ''), realm_slug, guild_name""",
        (cutoff_ts, cutoff_ts),
    ):
        target_rslug = g_rslug or rslug
        k = (src, reg, target_rslug, gname.casefold())
        cur = char_agg.get(k)
        if cur is None:
            char_agg[k] = [cnt, act_login or 0, act_any or 0, newest or 0]
        else:
            cur[0] += cnt
            cur[1] += act_login or 0
            cur[2] += act_any or 0
            if (newest or 0) > cur[3]:
                cur[3] = newest or 0

    guild_rows = []
    for src, reg, rname, gname, faction, via, rstatus, mtotal, rslug in sq.execute(
        """SELECT source_game, region, realm_name, guild_name, faction,
                  discovered_via, roster_status, members_total, realm_slug
           FROM guilds"""
    ):
        stats = char_agg.get((src, reg, rslug, gname.casefold()), [0, 0, 0, 0])
        guild_rows.append((
            src, reg, rname, gname, faction, via, rstatus, mtotal or 0,
            stats[0], stats[1], stats[2], stats[3],
        ))
    guild_rows.sort(key=lambda r: (-r[10], -r[7], r[0], r[1], r[3]))
    with guilds_csv.open("w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow([
            "source_game", "region", "realm_name", "guild_name", "faction",
            "discovered_via", "roster_status", "roster_members_total",
            "known_characters", "active_login_60d", "active_any_60d", "newest_seen_utc",
        ])
        for gr in guild_rows:
            w.writerow([
                gr[0], gr[1], gr[2], gr[3], gr[4] or "", gr[5], gr[6] or "",
                gr[7] or 0, gr[8] or 0, gr[9] or 0, gr[10] or 0, ts_iso(gr[11]),
            ])

    top_guilds: dict[str, list] = {}
    for src in SOURCES:
        top_guilds[src] = [
            {
                "region": r[1], "realm": r[2], "guild": r[3], "faction": r[4],
                "roster_total": r[7], "active_login_60d": r[9] or 0,
                "active_any_60d": r[10] or 0, "newest_seen_utc": ts_iso(r[11]),
            }
            for r in guild_rows if r[0] == src
        ][:15]
    summary["top_guilds_60d"] = top_guilds
    summary["exports"] = {
        "characters_active_60d_csv": str(chars_csv),
        "characters_active_60d_rows": active_chars_written,
        "guilds_60d_csv": str(guilds_csv),
        "guilds_60d_rows": len(guild_rows),
    }
    summary_path = out_dir / "summary.json"
    summary_path.write_text(json.dumps(summary, indent=2), encoding="utf-8")
    print(f"Wrote 60d report -> {summary_path}", flush=True)
    return summary


def main() -> None:
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--mode", choices=("all", "discover", "rosters", "profiles", "report"), default="all")
    ap.add_argument("--db", type=Path, default=DEFAULT_SQLITE)
    ap.add_argument("--workspace-db", type=Path, default=DEFAULT_WORKSPACE_DB)
    ap.add_argument("--pg-dsn", default=DEFAULT_PG_DSN)
    ap.add_argument("--out-dir", type=Path, default=DEFAULT_OUT_DIR)
    ap.add_argument("--rio-terms", type=int, default=0, help="Cap Raider.IO search terms this run (0 = full 676)")
    ap.add_argument("--roster-limit", type=int, default=0)
    ap.add_argument("--profile-limit", type=int, default=0)
    ap.add_argument("--seconds", type=float, default=0.0, help="Optional time cap for profile collection")
    ap.add_argument("--max-age-days", type=int, default=7)
    ap.add_argument("--min-level", type=int, default=10)
    ap.add_argument("--workers", type=int, default=24)
    ap.add_argument("--rate", type=float, default=15.0)
    ap.add_argument("--days", type=int, default=60)
    args = ap.parse_args()

    sq = open_db(args.db)
    try:
        setup_blizzard_keys()
        api = GUILD_MOD["KeepAliveBlizzard"](args.rate)
        catalog = sync_realm_catalog(api, sq)
        name_lookup = build_name_lookup(sq)

        if args.mode in ("all", "discover"):
            seed_from_workspace(sq, args.workspace_db, name_lookup)
            seed_from_pg(sq, args.pg_dsn, name_lookup)
            discover_raiderio(sq, catalog, limit_terms=args.rio_terms)

        if args.mode in ("all", "rosters"):
            fetch_guild_rosters(api, sq, catalog, workers=args.workers, limit=args.roster_limit)

        if args.mode in ("all", "profiles"):
            fetch_character_profiles(
                api, sq, catalog, workers=args.workers,
                max_age_days=args.max_age_days, min_level=args.min_level,
                limit=args.profile_limit, seconds=args.seconds,
            )

        if args.mode in ("all", "report"):
            summary = generate_60d_report(sq, args.out_dir, days=args.days)
            print(json.dumps(summary["editions"], indent=2), flush=True)
    finally:
        sq.close()


if __name__ == "__main__":
    main()
