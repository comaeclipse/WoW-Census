#!/usr/bin/env python3
"""Crawl Retail guilds from Blizzard web Armory search across all regions (US/EU/KR/TW),
fetch guild rosters via Blizzard API, check character activity (<= --active-days),
upsert active characters into live PostgreSQL, and add stale/missing characters to
a local SQLite ignore list (`stale_ignore`) so they are never re-queried or stored live.
"""
from __future__ import annotations

import argparse
from collections import Counter, deque
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, wait
from datetime import datetime, timedelta, timezone
import gzip
import importlib.util
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import sqlite3
import ssl
import string
import sys
import threading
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
DEFAULT_DB = REPO / "scratch" / "retail_armory_crawl.sqlite"
CAP = 1000

REGION_LOCALES = {
    "us": "en-us",
    "eu": "en-gb",
    "kr": "ko-kr",
    "tw": "zh-tw",
}

ASCII_LOWER = string.ascii_lowercase
CYRILLIC_TOP = "абвгдежзиклмнопрстуфхц"
HANGUL_TOP = "가나다라마바사아자차카타파하거고구그기대도동"
HANZI_TOP = "公聯部聖暗星王騎傳永天無自快夢夜月冰"

CURATED_KR = [
    "아즈", "하늘", "별빛", "전설", "영웅", "길드", "기사", "마법", "어둠", "신화",
    "태양", "달빛", "바람", "불꽃", "얼음", "그림", "왕국", "제국", "새벽", "황혼",
    "여명", "천국", "지옥", "유령", "검은", "붉은", "푸른", "하얀", "작은", "호드",
    "얼라", "레이드", "쐐기", "신규", "초보", "친목", "직장", "성인", "야간", "새벽",
    "은빛", "황금", "백호", "청룡", "주작", "현무", "드래", "판다", "사자", "늑대",
]

CURATED_TW = [
    "公會", "聯盟", "部落", "聖光", "暗影", "星辰", "王者", "騎士", "傳說", "永恆",
    "天涯", "無雙", "自由", "快樂", "夢想", "夜空", "月光", "冰風", "血色", "火焰",
    "風暴", "榮耀", "黎明", "黃昏", "晨曦", "黑龍", "銀翼", "狂戰", "法師", "獵人",
    "薩滿", "聖騎", "牧師", "術士", "盜賊", "德魯", "武僧", "惡魔", "死騎", "喚能",
    "休閒", "歡樂", "朋友", "家園", "冒險", "英雄", "神話", "奇蹟", "天下", "世界",
]


class RateLimiter:
    """Thread-safe token interval rate limiter with adaptive global backoff."""

    def __init__(self, rate: float):
        self.gap = 1.0 / max(0.2, rate)
        self.lock = threading.Lock()
        self.next_at = 0.0
        self.cooldown_until = 0.0

    def wait(self) -> None:
        with self.lock:
            now = time.monotonic()
            due = max(now, self.next_at, self.cooldown_until)
            self.next_at = due + self.gap
            delay = max(0.0, due - now)
        if delay > 0:
            time.sleep(delay)

    def backoff(self, seconds: float) -> None:
        with self.lock:
            until = time.monotonic() + max(0.0, seconds)
            if until > self.cooldown_until:
                self.cooldown_until = until


def init_sqlite(db_path: Path) -> sqlite3.Connection:
    db_path.parent.mkdir(parents=True, exist_ok=True)
    sq = sqlite3.connect(str(db_path))
    sq.execute("PRAGMA journal_mode=WAL")
    sq.execute("PRAGMA synchronous=NORMAL")
    sq.execute("""
        CREATE TABLE IF NOT EXISTS crawl_prefixes (
            region TEXT NOT NULL,
            prefix TEXT NOT NULL,
            status TEXT NOT NULL,
            total INTEGER DEFAULT 0,
            pages INTEGER DEFAULT 0,
            new_guilds INTEGER DEFAULT 0,
            crawled_at TEXT NOT NULL,
            PRIMARY KEY (region, prefix)
        )
    """)
    sq.execute("""
        CREATE TABLE IF NOT EXISTS guilds (
            region TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            guild_slug TEXT NOT NULL,
            realm_name TEXT NOT NULL,
            guild_name TEXT NOT NULL,
            faction TEXT,
            member_count INTEGER DEFAULT 0,
            created_ms INTEGER,
            roster_status INTEGER,
            members_queued INTEGER DEFAULT 0,
            PRIMARY KEY (region, realm_slug, guild_slug)
        )
    """)
    sq.execute("CREATE INDEX IF NOT EXISTS idx_guilds_todo ON guilds(roster_status, region, member_count)")
    sq.execute("""
        CREATE TABLE IF NOT EXISTS characters (
            region TEXT NOT NULL,
            realm_key TEXT NOT NULL,
            name_key TEXT NOT NULL,
            realm TEXT NOT NULL,
            name TEXT NOT NULL,
            realm_slug TEXT NOT NULL,
            character_id INTEGER,
            level INTEGER,
            status INTEGER,
            last_login_at TEXT,
            checked_at TEXT,
            PRIMARY KEY (region, realm_key, name_key)
        )
    """)
    cols = {r[1] for r in sq.execute("PRAGMA table_info(characters)").fetchall()}
    if "level" not in cols:
        sq.execute("ALTER TABLE characters ADD COLUMN level INTEGER")
    sq.execute("CREATE INDEX IF NOT EXISTS idx_chars_status ON characters(status, region)")
    sq.execute("CREATE INDEX IF NOT EXISTS idx_chars_status_lvl ON characters(status, level, region)")
    sq.execute("CREATE INDEX IF NOT EXISTS idx_chars_cid ON characters(region, character_id)")
    sq.execute("""
        CREATE TABLE IF NOT EXISTS stale_ignore (
            region TEXT NOT NULL,
            realm_key TEXT NOT NULL,
            name_key TEXT NOT NULL,
            character_id INTEGER,
            last_login_at TEXT,
            ignored_at TEXT NOT NULL,
            reason TEXT NOT NULL,
            PRIMARY KEY (region, realm_key, name_key)
        )
    """)
    sq.execute("CREATE INDEX IF NOT EXISTS idx_stale_cid ON stale_ignore(region, character_id)")
    sq.commit()
    return sq


def load_pg_conn(target: str):
    if target == "local":
        dsn = os.getenv("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
        return None, dsn, None
    spec = importlib.util.spec_from_file_location("import_live", TOOLS / "import-live.py")
    il = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(il)
    live = il.DaemonLive()
    dsn = f"host=127.0.0.1 port={live.port} dbname=marketlens user=wowcensus"
    return live, dsn, live.password


def connect_pg(dsn: str, password: str | None):
    kwargs = {"connect_timeout": 20, "application_name": "wowcensus-retail-armory-crawl"}
    if password is not None:
        kwargs["password"] = password
    return psycopg2.connect(dsn, **kwargs)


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


def setup_blizzard_keys(use_all_keys: bool) -> None:
    """Configure Blizzard API keys from .env (default 3 idle keys; --all-keys loads all 8)."""
    env_map: dict[str, str] = {}
    env_path = REPO / ".env"
    if env_path.is_file():
        for raw in env_path.read_text(encoding="utf-8", errors="replace").splitlines():
            line = raw.strip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            k, v = line.split("=", 1)
            env_map[k.strip()] = v.strip().strip('"').strip("'")
    snap = {**env_map, **os.environ}
    pairs = [
        ("WOWCENSUS_FOREVER_US_CLIENT_ID", "WOWCENSUS_FOREVER_US_CLIENT_SECRET"),
        ("WOWCENSUS_FOREVER_EU_CLIENT_ID", "WOWCENSUS_FOREVER_EU_CLIENT_SECRET"),
        ("WOWCENSUS_TBC_CLIENT_ID", "WOWCENSUS_TBC_CLIENT_SECRET"),
    ]
    if use_all_keys:
        pairs.extend([
            ("WOWCENSUS_RETAIL_US_CLIENT_ID", "WOWCENSUS_RETAIL_US_CLIENT_SECRET"),
            ("WOWCENSUS_RETAIL_EU_CLIENT_ID", "WOWCENSUS_RETAIL_EU_CLIENT_SECRET"),
            ("BLIZZARD_CLIENT_ID", "BLIZZARD_CLIENT_SECRET"),
            ("BLIZZARD_CLIENT_ID_2", "BLIZZARD_CLIENT_SECRET_2"),
        ])
    loaded = []
    seen_cids = set()
    for cid_k, sec_k in pairs:
        cid = (snap.get(cid_k) or "").strip()
        sec = (snap.get(sec_k) or "").strip()
        if cid and sec and cid not in seen_cids:
            loaded.append((cid, sec))
            seen_cids.add(cid)
    eu_cid = (snap.get("BLIZZARD_CLIENT_ID_EU") or "").strip() if use_all_keys else ""
    eu_sec = (snap.get("BLIZZARD_CLIENT_SECRET_EU") or "").strip() if use_all_keys else ""
    if not loaded and not (eu_cid and eu_sec):
        raise SystemExit("No Blizzard keys found in .env")
    for k in list(os.environ):
        if k.startswith("BLIZZARD_CLIENT_ID") or k.startswith("BLIZZARD_CLIENT_SECRET") or k == "BLIZZARD_API_KEYS":
            del os.environ[k]
    for idx, (cid, sec) in enumerate(loaded, 1):
        suffix = "" if idx == 1 else f"_{idx}"
        os.environ[f"BLIZZARD_CLIENT_ID{suffix}"] = cid
        os.environ[f"BLIZZARD_CLIENT_SECRET{suffix}"] = sec
    if eu_cid and eu_sec and eu_cid not in seen_cids:
        os.environ["BLIZZARD_CLIENT_ID_EU"] = eu_cid
        os.environ["BLIZZARD_CLIENT_SECRET_EU"] = eu_sec


def seed_prefixes_for_region(region: str, include_non_latin: bool) -> list[str]:
    prefixes = [a + b for a in ASCII_LOWER for b in ASCII_LOWER]
    if include_non_latin:
        if region == "eu":
            prefixes.extend(a + b for a in CYRILLIC_TOP for b in CYRILLIC_TOP)
        elif region == "kr":
            prefixes.extend(CURATED_KR)
            prefixes.extend(a + b for a in HANGUL_TOP for b in HANGUL_TOP)
        elif region == "tw":
            prefixes.extend(CURATED_TW)
            prefixes.extend(a + b for a in HANZI_TOP for b in HANZI_TOP)
    return list(dict.fromkeys(prefixes))


def split_chars_for(prefix: str) -> str:
    last = prefix[-1]
    if "а" <= last <= "я" or "а" <= prefix[0] <= "я":
        return CYRILLIC_TOP + " "
    if any("\uac00" <= ch <= "\ud7a3" for ch in prefix):
        return HANGUL_TOP + " "
    if any("\u4e00" <= ch <= "\u9fff" for ch in prefix):
        return HANZI_TOP + " "
    return ASCII_LOWER + " "


def fetch_armory_search_page(limiter: RateLimiter, region: str, query: str, page: int) -> tuple[int, dict | None]:
    locale = REGION_LOCALES[region]
    url = f"https://worldofwarcraft.blizzard.com/{locale}/worldsoul/{region}/armory/guild?q={urllib.parse.quote(query)}&page={page}"
    unverified_ctx = ssl._create_unverified_context()
    for attempt in range(5):
        limiter.wait()
        req = urllib.request.Request(
            url,
            headers={
                "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
                "Accept-Language": "en-US,en;q=0.9",
                "Accept-Encoding": "gzip",
            },
        )
        try:
            try:
                resp = urllib.request.urlopen(req, timeout=25)
            except urllib.error.URLError as ue:
                if isinstance(ue.reason, ssl.SSLCertVerificationError):
                    resp = urllib.request.urlopen(req, timeout=25, context=unverified_ctx)
                else:
                    raise
            with resp:
                raw = resp.read()
                if (resp.headers.get("Content-Encoding") or "").lower() == "gzip":
                    raw = gzip.decompress(raw)
                text = raw.decode("utf8", errors="replace")
            idx = text.find("model = ")
            if idx == -1:
                return 502, None
            end = text.find(";</script>", idx)
            if end == -1:
                return 502, None
            return 200, json.loads(text[idx + 8 : end])
        except urllib.error.HTTPError as err:
            code = err.code
            retry_after = err.headers.get("Retry-After", "") if err.headers else ""
            err.close()
            if code == 404 or (code == 500 and len(query) <= 1):
                return code, None
            if code in (429, 500, 502, 503, 504) and attempt < 4:
                wait_s = int(retry_after) if retry_after.isdecimal() else (4 * (attempt + 1))
                limiter.backoff(min(60, wait_s))
                continue
            return code, None
        except (OSError, ValueError):
            if attempt == 4:
                return 599, None
            time.sleep(2 * (attempt + 1))
    return 599, None


def crawl_one_prefix(limiter: RateLimiter, region: str, prefix: str) -> dict:
    st, m = fetch_armory_search_page(limiter, region, prefix, 1)
    if st != 200 or not m:
        return {"region": region, "prefix": prefix, "status": f"http_{st}", "total": 0, "pages": 0, "guilds": []}
    total = int(m.get("total") or 0)
    pages = int((m.get("page") or {}).get("total") or 1)
    guilds = list(m.get("results") or [])
    for p in range(2, pages + 1):
        pst, mp = fetch_armory_search_page(limiter, region, prefix, p)
        if pst == 200 and mp and mp.get("results"):
            guilds.extend(mp["results"])
    return {"region": region, "prefix": prefix, "status": "ok", "total": total, "pages": pages, "guilds": guilds}


def run_crawl(sq: sqlite3.Connection, regions: list[str], crawl_rate: float, crawl_workers: int, max_depth: int, include_non_latin: bool) -> None:
    limiter = RateLimiter(crawl_rate)
    done_map: dict[str, set[str]] = {}
    for reg in regions:
        done_map[reg] = {r[0] for r in sq.execute("SELECT prefix FROM crawl_prefixes WHERE region = ?", (reg,)).fetchall()}

    queues: dict[str, deque[str]] = {}
    for reg in regions:
        seeds = [p for p in seed_prefixes_for_region(reg, include_non_latin) if p not in done_map[reg]]
        # Also resume any children of previously crawled >= CAP prefixes not yet completed
        capped = sq.execute(
            "SELECT prefix FROM crawl_prefixes WHERE region = ? AND total >= ? AND length(prefix) < ?",
            (reg, CAP, max_depth),
        ).fetchall()
        extra = []
        for (parent,) in capped:
            for ch in split_chars_for(parent):
                if ch == " " and (parent.endswith(" ") or " " in parent):
                    continue
                child = parent + ch
                if child not in done_map[reg]:
                    extra.append(child)
        queues[reg] = deque(dict.fromkeys(extra + seeds))

    total_known = sq.execute("SELECT region, count(*) FROM guilds GROUP BY 1").fetchall()
    print(f"Starting Retail web Armory crawl | regions={regions} | rate={crawl_rate}/s | workers={crawl_workers} | max_depth={max_depth}", flush=True)
    print(f"Existing guilds in SQLite: {dict(total_known)} | pending prefixes: { {r: len(q) for r, q in queues.items()} }", flush=True)

    t0 = time.perf_counter()
    processed = 0
    max_in_flight = max(4, crawl_workers * 2)

    def next_prefix() -> tuple[str, str] | None:
        for _ in range(len(regions)):
            for reg in regions:
                if queues[reg]:
                    p = queues[reg].popleft()
                    if p not in done_map[reg]:
                        done_map[reg].add(p)
                        return reg, p
        return None

    with ThreadPoolExecutor(max_workers=crawl_workers) as pool:
        in_flight: dict = {}
        while len(in_flight) < max_in_flight:
            item = next_prefix()
            if not item:
                break
            in_flight[pool.submit(crawl_one_prefix, limiter, item[0], item[1])] = item

        pending_guilds: list[tuple] = []
        pending_prefixes: list[tuple] = []
        new_splits = 0

        while in_flight:
            done_futs, _ = wait(in_flight.keys(), return_when=FIRST_COMPLETED)
            now_iso = datetime.now(timezone.utc).isoformat()
            for fut in done_futs:
                in_flight.pop(fut)
                res = fut.result()
                reg = res["region"]
                pref = res["prefix"]
                found_list = res["guilds"]
                for g in found_list:
                    rslug = ((g.get("realm") or {}).get("slug") or "").lower()
                    gslug = (g.get("slug") or "").lower()
                    rname = (g.get("realm") or {}).get("name") or ""
                    gname = (g.get("name") or "").strip()
                    faction = (g.get("faction") or {}).get("enum") or ""
                    mcount = int(g.get("memberCount") or 0)
                    created = g.get("created")
                    if not rslug or not gslug or not gname:
                        continue
                    pending_guilds.append((reg, rslug, gslug, rname, gname, faction, mcount, created))
                pending_prefixes.append((reg, pref, res["status"], res["total"], res["pages"], len(found_list), now_iso))
                processed += 1

                if res["total"] >= CAP and len(pref) < max_depth:
                    for ch in split_chars_for(pref):
                        if ch == " " and (pref.endswith(" ") or " " in pref):
                            continue
                        child = pref + ch
                        if child not in done_map[reg]:
                            queues[reg].append(child)
                            new_splits += 1

                while len(in_flight) < max_in_flight:
                    nxt = next_prefix()
                    if not nxt:
                        break
                    in_flight[pool.submit(crawl_one_prefix, limiter, nxt[0], nxt[1])] = nxt

            if len(pending_prefixes) >= 8 or not in_flight:
                with sq:
                    if pending_guilds:
                        sq.executemany(
                            """INSERT INTO guilds(region, realm_slug, guild_slug, realm_name, guild_name, faction, member_count, created_ms)
                               VALUES (?, ?, ?, ?, ?, ?, ?, ?)
                               ON CONFLICT(region, realm_slug, guild_slug) DO UPDATE SET
                                 member_count = MAX(guilds.member_count, excluded.member_count),
                                 realm_name = CASE WHEN excluded.realm_name <> '' THEN excluded.realm_name ELSE guilds.realm_name END,
                                 guild_name = CASE WHEN excluded.guild_name <> '' THEN excluded.guild_name ELSE guilds.guild_name END""",
                            pending_guilds,
                        )
                    sq.executemany(
                        """INSERT OR REPLACE INTO crawl_prefixes(region, prefix, status, total, pages, new_guilds, crawled_at)
                           VALUES (?, ?, ?, ?, ?, ?, ?)""",
                        pending_prefixes,
                    )
                pending_guilds.clear()
                pending_prefixes.clear()
                counts = dict(sq.execute("SELECT region, count(*) FROM guilds GROUP BY 1").fetchall())
                q_rem = {r: len(queues[r]) for r in regions}
                elapsed_m = (time.perf_counter() - t0) / 60.0
                print(
                    f"Crawl progress: prefixes_done={processed} elapsed={elapsed_m:.1f}m "
                    f"guilds={counts} total_guilds={sum(counts.values())} queued_prefixes={q_rem} (+{new_splits} splits)",
                    flush=True,
                )
                new_splits = 0


def mark_already_fetched_guilds(pg, sq: sqlite3.Connection) -> int:
    """Skip guilds already stored in live blizzard_guild_rosters or previous mass ingest SQLite."""
    done_keys: set[tuple[str, str, str]] = set()
    mass_db = REPO / "scratch" / "retail_mass_ingest.sqlite"
    if mass_db.is_file():
        msq = sqlite3.connect(str(mass_db))
        for reg, rslug, gslug, st in msq.execute("SELECT region, realm_slug, guild_slug, status FROM guilds WHERE status IS NOT NULL"):
            done_keys.add((reg, rslug, gslug))
        msq.close()

    with pg.cursor() as cur:
        cur.execute("SELECT region, realm_key, name_key FROM marketlens_import.blizzard_guild_rosters WHERE source_game = 'retail'")
        live_rosters = set(cur.fetchall())
    pg.commit()

    updates = []
    for reg, rslug, gslug, gname in sq.execute(
        "SELECT region, realm_slug, guild_slug, guild_name FROM guilds WHERE roster_status IS NULL"
    ).fetchall():
        rkey = GUILD_MOD["realm_alnum_key"](rslug)
        if (reg, rslug, gslug) in done_keys or (reg, rkey, gname.casefold()) in live_rosters:
            updates.append((200, reg, rslug, gslug))
    if updates:
        with sq:
            sq.executemany(
                "UPDATE guilds SET roster_status = ? WHERE region = ? AND realm_slug = ? AND guild_slug = ?",
                updates,
            )
    return len(updates)


def save_rosters_chunk(pg, sq: sqlite3.Connection, results: list[dict], slug_to_name: dict[str, dict[str, str]], min_level: int) -> dict:
    now = datetime.now(timezone.utc)
    roster_rows: dict[tuple[str, str, str, str, str], tuple] = {}
    candidates = []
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
        queued_here = 0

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
            candidates.append((reg, cr_name.lower(), cname.lower(), cr_name, cname, cr_slug, int(cid), lvl))
            queued_here += 1
        guild_updates.append((200, queued_here, reg, rslug, gslug))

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
            "UPDATE guilds SET roster_status = ?, members_queued = ? WHERE region = ? AND realm_slug = ? AND guild_slug = ?",
            guild_updates,
        )
        # Skip characters already in stale_ignore
        sq.executemany(
            """INSERT INTO characters(region, realm_key, name_key, realm, name, realm_slug, character_id, level)
               SELECT ?, ?, ?, ?, ?, ?, ?, ?
               WHERE NOT EXISTS (
                 SELECT 1 FROM stale_ignore s WHERE s.region = ? AND s.realm_key = ? AND s.name_key = ?
               )
               ON CONFLICT(region, realm_key, name_key) DO UPDATE SET
                 level = MAX(COALESCE(characters.level, 0), excluded.level)""",
            [(c[0], c[1], c[2], c[3], c[4], c[5], c[6], c[7], c[0], c[1], c[2]) for c in candidates],
        )

    return {"ok": ok_g, "miss": miss_g, "rosters": len(roster_rows), "members": total_m}


def check_local_free_gib(path: Path, min_free_gib: float) -> float:
    free_gib = shutil.disk_usage(path).free / (1024 ** 3)
    if min_free_gib > 0 and free_gib < min_free_gib:
        raise SystemExit(f"Stopping safely: local disk free {free_gib:.2f} GiB < --min-free-gib {min_free_gib:.2f}")
    return free_gib


def run_rosters(api, pg, pg_dsn: str, pg_pw: str | None, sq: sqlite3.Connection, slug_to_name: dict[str, dict[str, str]], regions: list[str], min_guild_members: int, min_level: int, guild_chunk: int, workers: int, min_free_gib: float, max_guilds: int = 0, deadline: float | None = None) -> None:
    skipped = mark_already_fetched_guilds(pg, sq)
    if skipped:
        print(f"Skipped {skipped} guilds already present in target rosters / prior ingest", flush=True)

    placeholders = ",".join("?" for _ in regions)
    limit_sql = f"LIMIT {int(max_guilds)}" if max_guilds > 0 else ""
    pending = sq.execute(
        f"""SELECT region, realm_slug, guild_slug, realm_name, guild_name
            FROM guilds
            WHERE roster_status IS NULL AND member_count >= ? AND region IN ({placeholders})
            ORDER BY member_count DESC, region, realm_slug, guild_slug
            {limit_sql}""",
        [min_guild_members, *regions],
    ).fetchall()
    print(f"Fetching {len(pending)} guild rosters (min_members={min_guild_members}, min_level={min_level})...", flush=True)
    if not pending:
        return

    t0 = time.perf_counter()
    agg = Counter()
    with ThreadPoolExecutor(max_workers=workers) as pool:
        for offset in range(0, len(pending), guild_chunk):
            if deadline is not None and time.monotonic() >= deadline:
                print("Time limit reached during roster fetch; stopping cleanly.", flush=True)
                break
            free_gib = check_local_free_gib(REPO, min_free_gib)
            batch = pending[offset : offset + guild_chunk]
            res_chunk = list(pool.map(lambda g: fetch_guild_roster(api, g), batch))
            for attempt in range(4):
                try:
                    if pg.closed:
                        pg = connect_pg(pg_dsn, pg_pw)
                    s = save_rosters_chunk(pg, sq, res_chunk, slug_to_name, min_level)
                    break
                except (psycopg2.InterfaceError, psycopg2.OperationalError):
                    if attempt == 3:
                        raise
                    pg.close()
                    time.sleep(3 * (attempt + 1))
            agg.update(s)
            done_g = min(offset + len(batch), len(pending))
            elapsed_m = (time.perf_counter() - t0) / 60.0
            print(
                f"Rosters {done_g}/{len(pending)} ({elapsed_m:.1f}m) ok={agg['ok']} miss={agg['miss']} "
                f"rosters_saved={agg['rosters']} members_seen={agg['members']}",
                flush=True,
            )


def reconcile_against_live_and_ignore(pg, sq: sqlite3.Connection, active_days: int, profile_min_level: int = 0) -> tuple[int, int]:
    """Skip characters already recently fetched in target DB (active -> 200, stale -> stale_ignore)."""
    lvl_sql = "AND level >= ?" if profile_min_level > 0 else ""
    params = (profile_min_level,) if profile_min_level > 0 else ()
    pending = sq.execute(
        f"SELECT region, character_id, realm_key, name_key FROM characters WHERE status IS NULL AND character_id IS NOT NULL {lvl_sql}",
        params,
    ).fetchall()
    if not pending:
        return 0, 0

    pending_by_key = {(reg, cid): (rkey, nkey) for reg, cid, rkey, nkey in pending}
    cutoff_login = datetime.now(timezone.utc) - timedelta(days=active_days)
    recent_fetch = datetime.now(timezone.utc) - timedelta(days=7)

    with pg.cursor() as cur:
        cur.execute(
            """SELECT region, character_id, last_login_at, fetched_at
               FROM marketlens_import.character_armory_profiles
               WHERE source_game = 'retail' AND fetched_at >= %s""",
            (recent_fetch,),
        )
        rows = cur.fetchall()
    pg.commit()

    active_updates = []
    stale_updates = []
    stale_rows = []
    now_iso = datetime.now(timezone.utc).isoformat()

    for reg, cid, last_login, _ in rows:
        if (reg, cid) not in pending_by_key:
            continue
        rkey, nkey = pending_by_key[(reg, cid)]
        ll_iso = last_login.isoformat() if last_login else None
        if last_login is not None and last_login >= cutoff_login:
            active_updates.append((200, ll_iso, now_iso, reg, rkey, nkey))
        else:
            stale_updates.append((-60, ll_iso, now_iso, reg, rkey, nkey))
            stale_rows.append((reg, rkey, nkey, cid, ll_iso, now_iso, "live_profile_stale"))

    with sq:
        if active_updates:
            sq.executemany(
                "UPDATE characters SET status = ?, last_login_at = ?, checked_at = ? WHERE region = ? AND realm_key = ? AND name_key = ?",
                active_updates,
            )
        if stale_updates:
            sq.executemany(
                "UPDATE characters SET status = ?, last_login_at = ?, checked_at = ? WHERE region = ? AND realm_key = ? AND name_key = ?",
                stale_updates,
            )
            sq.executemany(
                "INSERT OR IGNORE INTO stale_ignore(region, realm_key, name_key, character_id, last_login_at, ignored_at, reason) VALUES (?, ?, ?, ?, ?, ?, ?)",
                stale_rows,
            )
    return len(active_updates), len(stale_updates)


def save_active_or_ignore_batch(pg, sq: sqlite3.Connection, results: list[dict], active_days: int) -> Counter:
    now = datetime.now(timezone.utc)
    now_iso = now.isoformat()
    cutoff = now - timedelta(days=active_days)
    counts = Counter()

    ok_rows = []
    activity_rows = []
    sq_updates = []
    stale_rows = []

    for res in results:
        st = res["status"]
        reg, rkey, nkey, realm, name, realm_slug = res["row"]
        if st == 200:
            p = res["profile"]
            cid = int(p["id"])
            last_login = GUILD_MOD["dt_ms"](p.get("last_login_timestamp"))
            ll_iso = last_login.isoformat() if last_login else None
            if last_login is not None and last_login >= cutoff:
                counts["active"] += 1
                rm = p.get("realm") or {}
                cls = p.get("character_class") or {}
                race = p.get("race") or {}
                guild = p.get("guild") or {}
                realm_name = rm.get("name") or res["realm"]
                rslug = rm.get("slug") or res["realm_slug"]
                char_name = p.get("name") or res["name"]
                pid = STANDARD["public_id"](SOURCE, reg, res["realm"], res["name"])
                ok_rows.append((
                    SOURCE, pid, reg, cid, rm.get("id"), realm_name, rslug, char_name,
                    res["name_slug"], p.get("level"), cls.get("id"), cls.get("name"),
                    race.get("id"), race.get("name"), (p.get("faction") or {}).get("name"),
                    (p.get("gender") or {}).get("name"), guild.get("name"), p.get("average_item_level"),
                    p.get("equipped_item_level"), p.get("achievement_points"), last_login, now, Json(p),
                ))
                activity_rows.append((SOURCE, reg, cid, last_login))
                sq_updates.append((200, cid, ll_iso, now_iso, reg, rkey, nkey))
            else:
                counts["stale"] += 1
                reason = "no_last_login" if last_login is None else f"stale_gt_{active_days}d"
                stale_rows.append((reg, rkey, nkey, cid, ll_iso, now_iso, reason))
                sq_updates.append((-60, cid, ll_iso, now_iso, reg, rkey, nkey))
        else:
            counts[f"http_{st}"] += 1
            stale_rows.append((reg, rkey, nkey, None, None, now_iso, f"http_{st}"))
            sq_updates.append((st, None, None, now_iso, reg, rkey, nkey))

    if ok_rows:
        with pg, pg.cursor() as cur:
            dedup_pid = {(r[0], r[1]): r for r in ok_rows}
            dedup_cid = {(r[2], r[3]): r for r in dedup_pid.values()}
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

    with sq:
        sq.executemany(
            """UPDATE characters
               SET status = ?, character_id = COALESCE(?, character_id), last_login_at = ?, checked_at = ?
               WHERE region = ? AND realm_key = ? AND name_key = ?""",
            sq_updates,
        )
        if stale_rows:
            sq.executemany(
                """INSERT OR REPLACE INTO stale_ignore(region, realm_key, name_key, character_id, last_login_at, ignored_at, reason)
                   VALUES (?, ?, ?, ?, ?, ?, ?)""",
                stale_rows,
            )
    return counts


def backfill_levels_from_pg(pg, sq: sqlite3.Connection, min_level: int, limit: int = 0) -> int:
    """Populate characters.level >= min_level from target blizzard_guild_rosters for pre-existing queued rows."""
    if min_level <= 0:
        return 0
    existing_cnt = sq.execute(
        "SELECT count(*) FROM characters WHERE status IS NULL AND level >= ?",
        (min_level,),
    ).fetchone()[0]
    if limit > 0 and existing_cnt >= limit:
        return 0
    has_null = sq.execute("SELECT 1 FROM characters WHERE status IS NULL AND level IS NULL LIMIT 1").fetchone()
    if not has_null:
        return 0
    roster_sub = (
        f"(SELECT region, members FROM marketlens_import.blizzard_guild_rosters WHERE source_game = 'retail' LIMIT {max(200, limit // 5)})"
        if limit > 0
        else "(SELECT region, members FROM marketlens_import.blizzard_guild_rosters WHERE source_game = 'retail')"
    )
    print(f"Backfilling level >= {min_level} from target blizzard_guild_rosters...", flush=True)
    with pg.cursor() as cur:
        cur.execute(
            f"""SELECT r.region,
                       (m->'character'->>'id')::bigint AS cid,
                       MAX((m->'character'->>'level')::int) AS lvl
                FROM {roster_sub} r,
                     jsonb_array_elements(r.members) m
                WHERE coalesce((m->'character'->>'level')::int, 0) >= %s
                  AND (m->'character'->>'id') IS NOT NULL
                GROUP BY 1, 2""",
            (min_level,),
        )
        rows = [(lvl, reg, cid) for reg, cid, lvl in cur.fetchall()]
    pg.commit()
    if rows:
        sq.execute("PRAGMA cache_size = -400000")
        sq.execute("PRAGMA temp_store = MEMORY")
        sq.execute("DROP INDEX IF EXISTS idx_chars_status_lvl")
        sq.execute("CREATE TEMP TABLE IF NOT EXISTS tmp_lvl (lvl INTEGER NOT NULL, reg TEXT NOT NULL, cid INTEGER NOT NULL)")
        sq.execute("DELETE FROM tmp_lvl")
        with sq:
            sq.executemany("INSERT INTO tmp_lvl(lvl, reg, cid) VALUES (?, ?, ?)", rows)
            sq.execute(
                """UPDATE characters
                   SET level = tmp_lvl.lvl
                   FROM tmp_lvl
                   WHERE characters.region = tmp_lvl.reg
                     AND characters.character_id = tmp_lvl.cid
                     AND (characters.level IS NULL OR characters.level < tmp_lvl.lvl)"""
            )
        sq.execute("DROP TABLE tmp_lvl")
        sq.execute("CREATE INDEX IF NOT EXISTS idx_chars_status_lvl ON characters(status, level, region)")
        sq.commit()
    print(f"Backfilled level >= {min_level} on {len(rows)} character IDs", flush=True)
    return len(rows)


def next_profile_chunk(sq: sqlite3.Connection, regions: list[str], profile_min_level: int, want: int) -> list[tuple]:
    placeholders = ",".join("?" for _ in regions)
    if profile_min_level <= 0:
        return sq.execute(
            f"""SELECT region, realm_key, name_key, realm, name, realm_slug
                FROM characters
                WHERE status IS NULL AND region IN ({placeholders})
                LIMIT ?""",
            [*regions, want],
        ).fetchall()
    # Fetch highest levels first (90+ down to profile_min_level) using idx_chars_status_lvl
    chunk = sq.execute(
        f"""SELECT region, realm_key, name_key, realm, name, realm_slug
            FROM characters
            WHERE status IS NULL AND level >= 90 AND region IN ({placeholders})
            LIMIT ?""",
        [*regions, want],
    ).fetchall()
    for lvl in range(89, profile_min_level - 1, -1):
        if len(chunk) >= want:
            break
        chunk.extend(
            sq.execute(
                f"""SELECT region, realm_key, name_key, realm, name, realm_slug
                    FROM characters
                    WHERE status IS NULL AND level = ? AND region IN ({placeholders})
                    LIMIT ?""",
                [lvl, *regions, want - len(chunk)],
            ).fetchall()
        )
    return chunk


def run_profiles(api, pg, pg_dsn: str, pg_pw: str | None, sq: sqlite3.Connection, slug_to_name: dict[str, dict[str, str]], regions: list[str], active_days: int, profile_min_level: int, rate: float, workers: int, chunk_size: int, limit: int, min_free_gib: float, skip_backfill: bool = False, deadline: float | None = None) -> None:
    if not skip_backfill:
        backfill_levels_from_pg(pg, sq, profile_min_level, limit)
    act_skip, stale_skip = reconcile_against_live_and_ignore(pg, sq, active_days, profile_min_level)
    print(f"Reconciled against target DB: {act_skip} already active (skipped), {stale_skip} stale (added to stale_ignore)", flush=True)

    placeholders = ",".join("?" for _ in regions)
    lvl_filter = "AND level >= ?" if profile_min_level > 0 else ""
    base_params: list = [*regions] + ([profile_min_level] if profile_min_level > 0 else [])
    total = sq.execute(
        f"SELECT count(*) FROM characters WHERE status IS NULL AND region IN ({placeholders}) {lvl_filter}",
        base_params,
    ).fetchone()[0]
    if limit > 0:
        total = min(total, limit)
    n_keys = max(1, len(api.pool.slots))
    print(f"Queued {total} unfetched Retail characters (min_level={profile_min_level}, active_days<={active_days}, keys={n_keys}, est={total / max(0.1, rate * n_keys) / 3600:.2f}h)", flush=True)
    if total == 0:
        return

    totals = Counter()
    done = 0
    t0 = time.perf_counter()
    with ThreadPoolExecutor(max_workers=workers) as pool:
        while done < total:
            if deadline is not None and time.monotonic() >= deadline:
                print("Time limit reached during profile checks; stopping cleanly.", flush=True)
                break
            check_local_free_gib(REPO, min_free_gib)
            want = min(chunk_size, total - done)
            chunk = next_profile_chunk(sq, regions, profile_min_level, want)
            if not chunk:
                break
            results = list(pool.map(lambda r: fetch_profile(api, r, slug_to_name), chunk))
            for attempt in range(4):
                try:
                    if pg.closed:
                        pg = connect_pg(pg_dsn, pg_pw)
                    batch_counts = save_active_or_ignore_batch(pg, sq, results, active_days)
                    break
                except (psycopg2.InterfaceError, psycopg2.OperationalError):
                    if attempt == 3:
                        raise
                    pg.close()
                    time.sleep(3 * (attempt + 1))
            totals.update(batch_counts)
            done += len(chunk)
            elapsed = time.perf_counter() - t0
            rate_actual = done / max(0.1, elapsed)
            eta_h = (total - done) / max(0.1, rate_actual) / 3600.0
            print(
                f"Profiles {done}/{total} ({100.0 * done / total:.1f}%) "
                f"active={totals['active']} stale_ignored={totals['stale']} "
                f"404={totals['http_404']} 403={totals['http_403']} "
                f"rate={rate_actual:.2f}/s eta={eta_h:.2f}h",
                flush=True,
            )


def main() -> None:
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--db", type=Path, default=DEFAULT_DB)
    ap.add_argument("--target", choices=["local", "live"], default="local")
    ap.add_argument("--phase", choices=["crawl", "rosters", "profiles", "all"], default="all")
    ap.add_argument("--regions", nargs="+", default=["us", "eu", "kr", "tw"], choices=["us", "eu", "kr", "tw"])
    ap.add_argument("--crawl-rate", type=float, default=3.0)
    ap.add_argument("--crawl-workers", type=int, default=4)
    ap.add_argument("--max-depth", type=int, default=4)
    ap.add_argument("--no-non-latin", action="store_true")
    ap.add_argument("--min-guild-members", type=int, default=20)
    ap.add_argument("--min-level", type=int, default=10)
    ap.add_argument("--profile-min-level", type=int, default=0)
    ap.add_argument("--active-days", type=int, default=60)
    ap.add_argument("--rate", type=float, default=8.0, help="Max requests/sec per Blizzard API key")
    ap.add_argument("--workers", type=int, default=20)
    ap.add_argument("--guild-chunk", type=int, default=100)
    ap.add_argument("--chunk", type=int, default=500)
    ap.add_argument("--limit", type=int, default=0)
    ap.add_argument("--max-guilds", type=int, default=0)
    ap.add_argument("--max-seconds", type=float, default=0.0)
    ap.add_argument("--min-free-gib", type=float, default=3.0)
    ap.add_argument("--skip-backfill", action="store_true")
    ap.add_argument("--all-keys", action="store_true")
    args = ap.parse_args()

    sq = init_sqlite(args.db)
    try:
        if args.phase in ("crawl", "all"):
            run_crawl(
                sq,
                args.regions,
                args.crawl_rate,
                args.crawl_workers,
                args.max_depth,
                include_non_latin=not args.no_non_latin,
            )

        if args.phase in ("rosters", "profiles", "all"):
            setup_blizzard_keys(args.all_keys)
            api = GUILD_MOD["KeepAliveBlizzard"](args.rate)
            print(f"Target DB: {args.target} | Blizzard API keys: {[s.client_id[:6] for s in api.pool.slots]} at rate={args.rate}/s per key", flush=True)
            slug_to_name, _ = load_realm_catalogs(api)
            live, pg_dsn, pg_pw = load_pg_conn(args.target)
            pg = connect_pg(pg_dsn, pg_pw)
            deadline = (time.monotonic() + args.max_seconds) if args.max_seconds > 0 else None
            try:
                if args.phase in ("rosters", "all"):
                    run_rosters(
                        api, pg, pg_dsn, pg_pw, sq, slug_to_name, args.regions,
                        args.min_guild_members, args.min_level, args.guild_chunk, args.workers, args.min_free_gib,
                        max_guilds=args.max_guilds, deadline=deadline,
                    )
                if args.phase in ("profiles", "all"):
                    run_profiles(
                        api, pg, pg_dsn, pg_pw, sq, slug_to_name, args.regions,
                        args.active_days, args.profile_min_level, args.rate, args.workers, args.chunk, args.limit, args.min_free_gib, args.skip_backfill,
                        deadline=deadline,
                    )
            finally:
                if not pg.closed:
                    pg.close()
                if live is not None:
                    live.close()
    finally:
        sq.close()


if __name__ == "__main__":
    main()
