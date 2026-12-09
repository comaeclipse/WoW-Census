#!/usr/bin/env python3
"""Fast Blizzard guild roster + character last-seen sync for all WoW editions.

Fetches a guild roster in one call and fans out profile-only requests in
parallel over keep-alive TLS connections to capture `last_login_timestamp`
(the exact timestamp exposed as `loggedOutAt` on Raider.IO Forever) and
upserts into PostgreSQL:

  - marketlens_import.blizzard_guild_rosters
  - marketlens_import.guild_roster_activity
  - marketlens_import.forever_armory_profiles (edition = forever)
  - marketlens_import.character_armory_profiles (all other live editions)

Examples:
  python -B tools/sync-guild-activity.py --url https://forever.raiderio.com/guilds/us/pvp/BL
  python -B tools/sync-guild-activity.py --source forever --region us --guild BL
  python -B tools/sync-guild-activity.py --source retail --region us --realm Stormrage --guild "The Old Gods"
  python -B tools/sync-guild-activity.py --source all --guilds-per-edition 1 --dry-run
  python -B tools/import-live.py guild-activity --target both --skip-icons --source forever --region us --guild BL
"""
from __future__ import annotations

import argparse
import base64
import concurrent.futures
import hashlib
import http.client
import importlib.util
import json
import os
import re
import threading
import time
import urllib.parse
from datetime import datetime, timezone
from pathlib import Path

import psycopg2
from psycopg2.extras import Json, execute_values

TOOLS = Path(__file__).resolve().parent
REPO = TOOLS.parent
DEFAULT_DSN = os.getenv("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
REGIONS = ("us", "eu", "kr", "tw")

EDITIONS = {
    "forever": {"namespace": "profile-forever-{region}", "has_realm": False},
    "retail": {"namespace": "profile-{region}", "has_realm": True},
    "mop-classic": {"namespace": "profile-classic-{region}", "has_realm": True},
    "classic-progression": {"namespace": "profile-classicann-{region}", "has_realm": True},
    "classic": {"namespace": "profile-classic1x-{region}", "has_realm": True},
    "sod": {"namespace": "profile-classic1x-{region}", "has_realm": True},
    "hardcore": {"namespace": "profile-classic1x-{region}", "has_realm": True},
}

SOURCE_ALIASES = {
    "tbc": "classic-progression",
    "tbc-anniversary": "classic-progression",
    "mop": "mop-classic",
    "classic-era": "classic",
    "era": "classic",
}

RAIDERIO_HOST_EDITIONS = {
    "forever.raiderio.com": "forever",
    "forever.raider.io": "forever",
    "raider.io": "retail",
    "www.raider.io": "retail",
    "classic.raider.io": "classic",
    "tbc.raider.io": "classic-progression",
    "mop.raider.io": "mop-classic",
    "sod.raider.io": "sod",
    "hardcore.raider.io": "hardcore",
}

FOREVER_PUBLIC_ID_SQL = (
    "(100000000000 + (('x' || substr(encode(sha256(convert_to('forever' || E'\\n' || region || E'\\n' || "
    "lower(full_name), 'UTF8')), 'hex'), 1, 13))::bit(52)::bigint % 900000000000))::text"
)


def load_dotenv(path: Path) -> None:
    """Populate missing env vars from a local .env file without overriding process env."""
    if not path.is_file():
        return
    for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        key = key.strip()
        value = value.strip().strip('"').strip("'")
        if key and key not in os.environ:
            os.environ[key] = value


def normalize_source(value: str) -> str:
    key = value.strip().casefold()
    resolved = SOURCE_ALIASES.get(key, key)
    if resolved not in EDITIONS:
        raise ValueError(f"Unsupported edition: {value!r}")
    return resolved


def slugify_request(value: str) -> str:
    """Slugify for Blizzard API paths while preserving sharp-S (lower, not casefold)."""
    return "-".join(value.strip().lower().replace("'", "").split())


def slugify_forever(value: str) -> str:
    return "-".join(value.casefold().split())


def realm_alnum_key(value: str) -> str:
    return re.sub(r"[^\w]", "", value.casefold()).replace("_", "")


def standard_public_id(source: str, region: str, realm: str, name: str) -> str:
    scope = f"{region}\n{realm}".lower()
    raw = hashlib.sha256(f"{source}\n{scope}\n{name.casefold()}".encode()).hexdigest()[:13]
    return str(100_000_000_000 + int(raw, 16) % 900_000_000_000)


def forever_public_id(region: str, full_name: str) -> str:
    raw = hashlib.sha256(f"forever\n{region}\n{full_name.lower()}".encode()).hexdigest()[:13]
    return str(100_000_000_000 + int(raw, 16) % 900_000_000_000)


def dt_ms(value: int | float | None) -> datetime | None:
    return datetime.fromtimestamp(value / 1000.0, timezone.utc) if value else None


def parse_guild_url(url: str) -> tuple[str, str, str, str]:
    """Parse a Raider.IO guild URL into (source, region, realm, guild)."""
    parsed = urllib.parse.urlsplit(url.strip())
    host = parsed.netloc.lower()
    parts = [urllib.parse.unquote(p) for p in parsed.path.strip("/").split("/") if p]
    if host in ("aotc.gg", "www.aotc.gg"):
        if len(parts) != 5 or parts[1] != "guild" or parts[2].lower() not in REGIONS:
            raise ValueError("Expected /<edition>/guild/<region>/<realm>/<guild> in AOTC URL")
        source = normalize_source(parts[0])
        return source, parts[2].lower(), "" if source == "forever" else parts[3], parts[4]
    source = RAIDERIO_HOST_EDITIONS.get(host)
    if not source:
        raise ValueError(f"Unsupported guild URL host: {parsed.netloc!r}")
    if len(parts) < 4 or parts[0] != "guilds":
        raise ValueError(f"Expected /guilds/<region>/<realm>/<guild> in URL: {url!r}")
    region = parts[1].lower()
    if region not in REGIONS:
        raise ValueError(f"Unsupported region {region!r} in URL: {url!r}")
    realm = "" if source == "forever" else parts[2]
    guild = parts[3]
    return source, region, realm, guild


def guild_roster_url(source: str, region: str, realm_slug: str, guild_slug: str) -> str:
    ns = EDITIONS[source]["namespace"].format(region=region)
    if source == "forever":
        path = f"/data/wow/guild/{urllib.parse.quote(guild_slug, safe='-')}/roster"
    else:
        path = f"/data/wow/guild/{urllib.parse.quote(realm_slug, safe='-')}/{urllib.parse.quote(guild_slug, safe='-')}/roster"
    return f"https://{region}.api.blizzard.com{path}?namespace={ns}&locale=en_US"


def character_profile_url(source: str, region: str, realm_slug: str, char_slug: str) -> str:
    ns = EDITIONS[source]["namespace"].format(region=region)
    if source == "forever":
        path = f"/profile/wow/character/{urllib.parse.quote(char_slug, safe='-')}"
    else:
        path = f"/profile/wow/character/{urllib.parse.quote(realm_slug, safe='-')}/{urllib.parse.quote(char_slug, safe='-')}"
    return f"https://{region}.api.blizzard.com{path}?namespace={ns}&locale=en_US"


def load_helper(filename: str):
    path = TOOLS / filename
    spec = importlib.util.spec_from_file_location(path.stem.replace("-", "_"), path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class OAuthTemporaryError(RuntimeError):
    """Transient OAuth failure after bounded retries; callers may cool down the client."""


class KeepAliveBlizzard:
    """Thread-safe Blizzard OAuth client with multi-key rotation and keep-alive HTTPS."""

    def __init__(self, rate: float):
        self.keys_mod = load_helper("blizzard_keys.py")
        self.local = threading.local()
        self.pool = self.keys_mod.KeyPool(rate, fetch_token=self._fetch_token)

    @property
    def token(self) -> str:
        return self.pool.slots[0].token

    def _conn(self, host: str) -> http.client.HTTPSConnection:
        conns = getattr(self.local, "conns", None)
        if conns is None:
            conns = {}
            self.local.conns = conns
        conn = conns.get(host)
        if conn is None:
            conn = http.client.HTTPSConnection(host, timeout=20)
            conns[host] = conn
        return conn

    def _drop_conn(self, host: str) -> None:
        conns = getattr(self.local, "conns", None)
        if conns and host in conns:
            try:
                conns[host].close()
            except Exception:
                pass
            del conns[host]

    @staticmethod
    def _fetch_token(basic: str) -> str:
        last_status=None
        for attempt in range(5):
            conn = http.client.HTTPSConnection("us.battle.net", timeout=20)
            try:
                conn.request(
                "POST",
                "/oauth/token",
                body=b"grant_type=client_credentials",
                headers={
                    "Authorization": f"Basic {basic}",
                    "Content-Type": "application/x-www-form-urlencoded",
                },
            )
                resp = conn.getresponse()
                raw = resp.read()
                last_status=resp.status
                if resp.status==200:
                    return json.loads(raw)["access_token"]
                if resp.status!=429 and resp.status<500:
                    raise RuntimeError(f"Blizzard OAuth token failed: HTTP {resp.status}")
                retry=resp.getheader('Retry-After')
                delay=min(float(retry),30) if retry and retry.replace('.','',1).isdigit() else min(12,2**attempt)
            except (OSError,http.client.HTTPException,TimeoutError,ValueError,KeyError):
                delay=min(12,2**attempt)
            finally:
                conn.close()
            if attempt<4:time.sleep(delay)
        raise OAuthTemporaryError(f"Blizzard OAuth temporarily unavailable (HTTP {last_status})")

    def refresh(self, stale: str | None = None) -> None:
        self.pool.slots[0].refresh(stale)

    def get(self, url: str) -> tuple[int, dict | None]:
        parsed = urllib.parse.urlsplit(url)
        host = parsed.netloc
        path = f"{parsed.path}?{parsed.query}" if parsed.query else parsed.path
        for attempt in range(5):
            slot, delay = self.pool.acquire(url)
            if delay > 0:
                time.sleep(delay)
            token = slot.token
            try:
                conn = self._conn(host)
                conn.request(
                    "GET",
                    path,
                    headers={"Authorization": f"Bearer {token}", "Accept": "application/json"},
                )
                resp = conn.getresponse()
                raw = resp.read()
                status = resp.status
                retry_after = resp.getheader("Retry-After")
            except (OSError, http.client.HTTPException, TimeoutError):
                self._drop_conn(host)
                time.sleep(min(12.0, 0.5 * (2 ** attempt)))
                continue

            if status == 401:
                try:
                    slot.refresh(token)
                except OAuthTemporaryError:
                    self.pool.backoff(slot,30)
                continue
            if status == 429:
                wait = float(retry_after) if (retry_after and retry_after.replace(".", "", 1).isdigit()) else min(16.0, 2 ** attempt)
                self.pool.backoff(slot, wait)
                if len(self.pool.slots) == 1:
                    time.sleep(wait)
                continue
            if status >= 500:
                time.sleep(min(16.0, 2 ** attempt))
                continue
            if status == 200:
                try:
                    return 200, json.loads(raw)
                except ValueError:
                    return 599, None
            return status, None
        return 599, None


def ensure_schema(cur) -> None:
    cur.execute("CREATE SCHEMA IF NOT EXISTS marketlens_import")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.guild_roster_activity (
      source_game text NOT NULL,
      region text NOT NULL,
      character_id bigint NOT NULL,
      last_login_at timestamptz NOT NULL,
      PRIMARY KEY (source_game, region, character_id)
    )""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_guild_rosters (
      source_game text NOT NULL, region text NOT NULL, realm_key text NOT NULL, name_key text NOT NULL,
      faction text NOT NULL, members jsonb NOT NULL, fetched_at timestamptz NOT NULL DEFAULT now(),
      PRIMARY KEY (source_game, region, realm_key, name_key, faction)
    )""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_runs (
      run_id bigserial PRIMARY KEY, started_at timestamptz NOT NULL DEFAULT now(),
      finished_at timestamptz, requested integer NOT NULL, fetched integer NOT NULL DEFAULT 0,
      not_found integer NOT NULL DEFAULT 0, failed integer NOT NULL DEFAULT 0,
      endpoint_failures integer NOT NULL DEFAULT 0, options jsonb NOT NULL
    )""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_profiles (
      region text NOT NULL, character_id bigint NOT NULL, name text NOT NULL, surname text,
      full_name text NOT NULL, slug text NOT NULL, ruleset_id integer, ruleset_name text,
      level integer, class_id integer, class_name text, race_id integer, race_name text,
      faction text, gender text, guild_id bigint, guild_name text, guild_slug text,
      average_item_level integer, equipped_item_level integer, achievement_points integer,
      last_login_at timestamptz, fetched_at timestamptz NOT NULL, run_id bigint NOT NULL,
      public_id text, profile_json jsonb NOT NULL,
      PRIMARY KEY (region, character_id)
    )""")
    cur.execute("""CREATE UNIQUE INDEX IF NOT EXISTS forever_armory_profiles_name
      ON marketlens_import.forever_armory_profiles (region, lower(full_name))""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_profiles (
      source_game text NOT NULL, public_id char(12) NOT NULL, region text NOT NULL,
      character_id bigint NOT NULL, realm_id bigint, realm_name text NOT NULL, realm_slug text NOT NULL,
      name text NOT NULL, name_slug text NOT NULL, level integer, class_id integer, class_name text,
      race_id integer, race_name text, faction text, gender text, guild_name text,
      average_item_level integer, equipped_item_level integer, achievement_points integer,
      last_login_at timestamptz, fetched_at timestamptz NOT NULL, profile_json jsonb NOT NULL,
      PRIMARY KEY (source_game, region, character_id), UNIQUE (source_game, public_id)
    )""")


def compact_roster_members(source: str, members: list[dict], fallback_realm_slug: str, fallback_realm_name: str) -> list[dict]:
    """Match discover-blizzard-characters.py compact member JSON expected by GuildMembership.php."""
    compact = {}
    for entry in members:
        ch = entry.get("character") or {}
        cid = ch.get("id")
        if not cid or not ch.get("name"):
            continue
        item = {
            k: ch[k]
            for k in ("id", "name", "name_search", "surname", "slug", "level", "playable_class", "playable_race")
            if k in ch
        }
        if source != "forever":
            realm = ch.get("realm") or {}
            slug = realm.get("slug") or fallback_realm_slug
            name = realm.get("name") or fallback_realm_name or slug
            if slug:
                item["realm"] = {"slug": slug, "name": name}
        compact[cid] = {"character": item, "rank": entry.get("rank")}
    return list(compact.values())


def resolve_member_target(source: str, region: str, entry: dict, default_realm_slug: str) -> tuple[int, str, str, str, int]:
    ch = entry.get("character") or {}
    cid = int(ch.get("id") or 0)
    level = int(ch.get("level") or 0)
    if source == "forever":
        full_name = " ".join(str(ch.get("name_search") or f"{ch.get('name', '')} {ch.get('surname', '')}").split())
        char_slug = ch.get("slug") or slugify_forever(full_name)
        return cid, full_name, "", char_slug, level
    name = (ch.get("name") or "").strip()
    realm_slug = (ch.get("realm") or {}).get("slug") or default_realm_slug
    char_slug = slugify_request(name)
    return cid, name, realm_slug, char_slug, level


def fetch_guild_activity(
    api: KeepAliveBlizzard,
    source: str,
    region: str,
    realm: str,
    guild: str,
    min_level: int,
    workers: int,
) -> dict:
    t0 = time.perf_counter()
    realm_slug = "" if source == "forever" else slugify_request(realm)
    guild_slug = slugify_forever(guild) if source == "forever" else slugify_request(guild)
    r_url = guild_roster_url(source, region, realm_slug, guild_slug)
    roster_status, roster_body = api.get(r_url)
    t_roster = time.perf_counter()
    if roster_status != 200 or not roster_body:
        return {
            "source": source,
            "region": region,
            "realm": realm,
            "guild": guild,
            "roster_status": roster_status,
            "roster_seconds": t_roster - t0,
            "total_seconds": t_roster - t0,
            "members_total": 0,
            "members_queried": 0,
            "profiles": [],
            "statuses": {},
            "roster_body": None,
        }

    members = roster_body.get("members") or []
    targets = []
    skipped_low = 0
    for entry in members:
        cid, name, char_realm_slug, char_slug, level = resolve_member_target(source, region, entry, realm_slug)
        if not cid or not name or not char_slug:
            continue
        if source == "forever" and len(name.split()) < 2:
            continue
        if level < min_level:
            skipped_low += 1
            continue
        targets.append((cid, name, char_realm_slug, char_slug))

    def fetch_member(target: tuple[int, str, str, str]):
        cid, name, char_realm_slug, char_slug = target
        url = character_profile_url(source, region, char_realm_slug, char_slug)
        status, body = api.get(url)
        return status, cid, name, char_realm_slug, char_slug, body

    profiles = []
    statuses: dict[int, int] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as pool:
        for status, cid, name, char_realm_slug, char_slug, body in pool.map(fetch_member, targets):
            statuses[status] = statuses.get(status, 0) + 1
            if status == 200 and body and body.get("id"):
                profiles.append((body, char_realm_slug, char_slug))

    t_done = time.perf_counter()
    return {
        "source": source,
        "region": region,
        "realm": realm,
        "realm_slug": realm_slug,
        "guild": guild,
        "guild_slug": guild_slug,
        "roster_status": 200,
        "roster_seconds": t_roster - t0,
        "profiles_seconds": t_done - t_roster,
        "total_seconds": t_done - t0,
        "members_total": len(members),
        "members_queried": len(targets),
        "skipped_low_level": skipped_low,
        "statuses": statuses,
        "roster_body": roster_body,
        "profiles": profiles,
    }


def upsert_guild_result(cur, result: dict, forever_run_id: int | None = None) -> dict:
    source = result["source"]
    region = result["region"]
    now = datetime.now(timezone.utc)
    roster_body = result["roster_body"]
    ginfo = roster_body.get("guild") or {}
    g_faction = (ginfo.get("faction") or {}).get("name")
    g_name = ginfo.get("name") or result["guild"]
    g_realm = ginfo.get("realm") or {}
    g_realm_slug = "" if source == "forever" else (g_realm.get("slug") or result["realm_slug"])
    g_realm_name = "" if source == "forever" else (g_realm.get("name") or result["realm"])

    roster_saved = False
    if g_faction in ("Alliance", "Horde"):
        compact = compact_roster_members(source, roster_body.get("members") or [], g_realm_slug, g_realm_name)
        cur.execute(
            """INSERT INTO marketlens_import.blizzard_guild_rosters
               (source_game, region, realm_key, name_key, faction, members, fetched_at)
               VALUES (%s, %s, %s, %s, %s, %s, %s)
               ON CONFLICT (source_game, region, realm_key, name_key, faction) DO UPDATE SET
                 members = excluded.members,
                 fetched_at = excluded.fetched_at""",
            (
                source,
                region,
                "" if source == "forever" else realm_alnum_key(g_realm_slug),
                g_name.casefold(),
                g_faction,
                Json(compact),
                now,
            ),
        )
        roster_saved = True

    activity_rows = []
    forever_rows = []
    forever_names = []
    std_rows = []
    std_public_ids = []

    seen_ids = set()
    forever_by_name = {}
    std_by_pid = {}
    for p, req_realm_slug, req_char_slug in result["profiles"]:
        cid = int(p["id"])
        if cid in seen_ids:
            continue
        seen_ids.add(cid)
        last_login = dt_ms(p.get("last_login_timestamp"))
        if last_login is not None:
            activity_rows.append((source, region, cid, last_login))

        if source == "forever":
            full_name = " ".join(str(p.get("name_search") or f"{p.get('name', '')} {p.get('surname', '')}").split())
            if not full_name:
                continue
            ruleset = p.get("ruleset") or {}
            cls = p.get("character_class") or {}
            race = p.get("race") or {}
            guild = p.get("guild") or {}
            pid = forever_public_id(region, full_name)
            row = (
                region, cid, p.get("name"), p.get("surname"), full_name, p.get("slug") or req_char_slug,
                ruleset.get("id"), ruleset.get("name"), p.get("level"), cls.get("id"), cls.get("name"),
                race.get("id"), race.get("name"), (p.get("faction") or {}).get("name"), (p.get("gender") or {}).get("name"),
                guild.get("id"), guild.get("name"), guild.get("slug"), p.get("average_item_level"),
                p.get("equipped_item_level"), p.get("achievement_points"), last_login, now, forever_run_id, pid, Json(p),
            )
            forever_by_name[(region, full_name.lower())] = row
        else:
            realm = p.get("realm") or {}
            realm_name = realm.get("name") or g_realm_name or result["realm"]
            realm_slug = realm.get("slug") or req_realm_slug
            char_name = p.get("name") or ""
            if not char_name or not realm_name:
                continue
            cls = p.get("character_class") or {}
            race = p.get("race") or {}
            guild = p.get("guild") or {}
            pid = standard_public_id(source, region, realm_name, char_name)
            row = (
                source, pid, region, cid, realm.get("id"), realm_name, realm_slug, char_name,
                slugify_request(char_name), p.get("level"), cls.get("id"), cls.get("name"),
                race.get("id"), race.get("name"), (p.get("faction") or {}).get("name"),
                (p.get("gender") or {}).get("name"), guild.get("name"), p.get("average_item_level"),
                p.get("equipped_item_level"), p.get("achievement_points"), last_login, now, Json(p),
            )
            std_by_pid[(source, pid)] = row

    forever_rows = list(forever_by_name.values())
    forever_names = [(r[0], r[4].lower(), r[1]) for r in forever_rows]
    std_rows = list(std_by_pid.values())
    std_public_ids = [(r[0], r[1], r[2], r[3]) for r in std_rows]

    if activity_rows:
        execute_values(
            cur,
            """INSERT INTO marketlens_import.guild_roster_activity (source_game, region, character_id, last_login_at)
               VALUES %s
               ON CONFLICT (source_game, region, character_id) DO UPDATE SET
                 last_login_at = GREATEST(guild_roster_activity.last_login_at, excluded.last_login_at)""",
            activity_rows,
            page_size=500,
        )

    if forever_rows:
        execute_values(
            cur,
            """DELETE FROM marketlens_import.forever_armory_profiles p
               USING (VALUES %s) v(region, lname, cid)
               WHERE p.region = v.region AND lower(p.full_name) = v.lname AND p.character_id <> v.cid""",
            forever_names,
            template="(%s, %s, %s::bigint)",
            page_size=500,
        )
        execute_values(
            cur,
            """INSERT INTO marketlens_import.forever_armory_profiles
               (region, character_id, name, surname, full_name, slug, ruleset_id, ruleset_name, level,
                class_id, class_name, race_id, race_name, faction, gender, guild_id, guild_name, guild_slug,
                average_item_level, equipped_item_level, achievement_points, last_login_at, fetched_at, run_id,
                public_id, profile_json)
               VALUES %s
               ON CONFLICT (region, character_id) DO UPDATE SET
                 name = excluded.name, surname = excluded.surname, full_name = excluded.full_name,
                 slug = excluded.slug, ruleset_id = excluded.ruleset_id, ruleset_name = excluded.ruleset_name,
                 level = excluded.level, class_id = excluded.class_id, class_name = excluded.class_name,
                 race_id = excluded.race_id, race_name = excluded.race_name, faction = excluded.faction,
                 gender = excluded.gender, guild_id = excluded.guild_id, guild_name = excluded.guild_name,
                 guild_slug = excluded.guild_slug, average_item_level = excluded.average_item_level,
                 equipped_item_level = excluded.equipped_item_level, achievement_points = excluded.achievement_points,
                 last_login_at = COALESCE(GREATEST(forever_armory_profiles.last_login_at, excluded.last_login_at),
                                          excluded.last_login_at, forever_armory_profiles.last_login_at),
                 fetched_at = excluded.fetched_at, run_id = excluded.run_id, public_id = excluded.public_id,
                 profile_json = excluded.profile_json
               WHERE forever_armory_profiles.fetched_at <= excluded.fetched_at""",
            forever_rows,
            page_size=250,
        )

    if std_rows:
        # Enforce unique (source_game, public_id) before bulk upsert, same rule as sync-character-armory.py.
        execute_values(
            cur,
            """DELETE FROM marketlens_import.character_armory_profiles p
               USING (VALUES %s) v(source_game, public_id, region, cid)
               WHERE p.source_game = v.source_game AND p.public_id = v.public_id
                 AND (p.region, p.character_id) <> (v.region, v.cid)""",
            std_public_ids,
            template="(%s, %s::char(12), %s, %s::bigint)",
            page_size=500,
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
                 fetched_at = excluded.fetched_at, profile_json = excluded.profile_json
               WHERE character_armory_profiles.fetched_at <= excluded.fetched_at""",
            std_rows,
            page_size=250,
        )

    return {
        "roster_saved": roster_saved,
        "activity_upserted": len(activity_rows),
        "profiles_upserted": len(forever_rows) + len(std_rows),
    }


def select_guilds_from_db(conn, sources: list[str], region: str | None, limit_per_edition: int) -> list[tuple[str, str, str, str]]:
    """Select top guilds per edition from census_guild_counts."""
    jobs = []
    with conn.cursor() as cur:
        for source in sources:
            reg_filter = "AND marketlens_import.collection_region_at(cgame, 0) = %s" if region else ""
            params: list[object] = [source]
            if region:
                params.append(region)
            params.append(limit_per_edition * 5)
            cur.execute(
                f"""SELECT marketlens_import.collection_region_at(cgame, 0) AS reg, cgame, guild, members
                    FROM marketlens_import.census_guild_counts
                    WHERE source_game = %s AND trim(coalesce(guild, '')) <> '' {reg_filter}
                    ORDER BY members DESC LIMIT %s""",
                params,
            )
            seen_keys = set()
            for reg, cgame, guild, _ in cur.fetchall():
                if reg not in REGIONS:
                    continue
                if source == "forever":
                    realm = ""
                    guild_name = guild.strip()
                else:
                    # cgame format: realm:<region>:<edition_slug>:<Realm>-<Faction>
                    # Connected-realm census guilds carry "-HomeRealm" suffix.
                    if "-" in guild:
                        guild_name, realm = guild.rsplit("-", 1)
                    else:
                        guild_name = guild.strip()
                        tail = cgame.split(":", 3)[-1]
                        realm = tail.rsplit("-", 1)[0]
                key = (source, reg, realm.casefold(), guild_name.casefold())
                if key in seen_keys or not guild_name:
                    continue
                seen_keys.add(key)
                jobs.append((source, reg, realm, guild_name))
                if sum(1 for j in jobs if j[0] == source) >= limit_per_edition:
                    break
    return jobs


def parse_args() -> argparse.Namespace:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--url", action="append", default=[], help="Raider.IO guild URL (repeatable)")
    ap.add_argument("--source", nargs="+", default=[], help="Edition(s) or 'all' (" + ", ".join(EDITIONS) + ")")
    ap.add_argument("--region", choices=REGIONS)
    ap.add_argument("--realm", default="", help="Realm name (required for non-Forever single-guild queries)")
    ap.add_argument("--guild", help="Guild name")
    ap.add_argument("--guilds-file", help="JSON file of guild entries ({source, region, realm, guild} or [source, region, realm, guild])")
    ap.add_argument("--guilds-per-edition", type=int, default=0, help="Pick top N guilds per edition from census_guild_counts")
    ap.add_argument("--min-level", type=int, default=10, help="Skip roster members below this level (default 10)")
    ap.add_argument("--workers", type=int, default=20, help="Concurrent keep-alive HTTP workers (default 20)")
    ap.add_argument("--rate", type=float, default=50.0, help="Max Blizzard requests/sec (default 50)")
    ap.add_argument("--dsn", default=DEFAULT_DSN)
    ap.add_argument("--archive", help="Ignored (passed by tools/import-live.py)")
    ap.add_argument("--dry-run", action="store_true", help="Fetch and print timings without writing to DB")
    ap.add_argument("--no-reconcile", action="store_true", help="Skip updating characters.last_seen afterwards")
    return ap.parse_args()


def main() -> None:
    load_dotenv(REPO / ".env")
    args = parse_args()

    jobs: list[tuple[str, str, str, str]] = []
    for u in args.url:
        jobs.append(parse_guild_url(u))

    sources: list[str] = []
    if args.source:
        for s in args.source:
            if s.lower() == "all":
                sources.extend(EDITIONS.keys())
            else:
                sources.append(normalize_source(s))
        sources = list(dict.fromkeys(sources))

    if args.guild:
        if len(sources) != 1 or not args.region:
            raise SystemExit("--guild requires exactly one --source and --region")
        src = sources[0]
        if EDITIONS[src]["has_realm"] and not args.realm:
            raise SystemExit(f"--source {src} requires --realm with --guild")
        jobs.append((src, args.region, args.realm, args.guild))

    if args.guilds_file:
        entries = json.loads(Path(args.guilds_file).read_text(encoding="utf-8"))
        for entry in entries:
            if isinstance(entry, dict):
                src = normalize_source(entry["source"])
                reg = entry["region"].lower()
                realm = entry.get("realm") or ""
                guild = entry["guild"]
            else:
                src = normalize_source(entry[0])
                reg = entry[1].lower()
                realm = entry[2] or ""
                guild = entry[3]
            if reg not in REGIONS:
                raise SystemExit(f"Unsupported region {reg!r} in --guilds-file")
            if EDITIONS[src]["has_realm"] and not realm:
                raise SystemExit(f"--source {src} requires realm for {guild!r}")
            jobs.append((src, reg, realm, guild))

    if args.guilds_per_edition > 0:
        if not sources:
            sources = list(EDITIONS.keys())
        with psycopg2.connect(args.dsn, application_name="wowcensus-guild-activity-select") as conn:
            jobs.extend(select_guilds_from_db(conn, sources, args.region, args.guilds_per_edition))

    if not jobs:
        raise SystemExit("Supply --url, --guilds-file, (--source --region [--realm] --guild), or --guilds-per-edition")

    api = KeepAliveBlizzard(args.rate)
    results = []
    for source, region, realm, guild in jobs:
        res = fetch_guild_activity(api, source, region, realm, guild, args.min_level, args.workers)
        results.append(res)
        print(
            json.dumps({
                "source": source,
                "region": region,
                "realm": realm or None,
                "guild": guild,
                "roster_status": res["roster_status"],
                "members_total": res["members_total"],
                "members_queried": res["members_queried"],
                "statuses": res["statuses"],
                "fetch_seconds": round(res["total_seconds"], 3),
            }),
            flush=True,
        )

    if args.dry_run:
        print("DRY_RUN=1 (no database writes)", flush=True)
        return

    changed_sources = set()
    conn = psycopg2.connect(args.dsn, application_name="wowcensus-guild-activity")
    try:
        with conn, conn.cursor() as cur:
            ensure_schema(cur)

        forever_run_id = None
        if any(r["source"] == "forever" and r["roster_status"] == 200 and r["profiles"] for r in results):
            with conn, conn.cursor() as cur:
                cur.execute(
                    "INSERT INTO marketlens_import.forever_armory_runs(requested, options) VALUES (%s, %s) RETURNING run_id",
                    (sum(r["members_queried"] for r in results if r["source"] == "forever"), Json({"tool": "sync-guild-activity"})),
                )
                forever_run_id = cur.fetchone()[0]

        forever_ok = 0
        for res in results:
            if res["roster_status"] != 200:
                continue
            t_db0 = time.perf_counter()
            with conn, conn.cursor() as cur:
                counts = upsert_guild_result(cur, res, forever_run_id=forever_run_id)
            t_db1 = time.perf_counter()
            if counts["activity_upserted"] or counts["roster_saved"] or counts["profiles_upserted"]:
                changed_sources.add(res["source"])
            if res["source"] == "forever":
                forever_ok += counts["profiles_upserted"]
            print(
                json.dumps({
                    "upserted": res["guild"],
                    "source": res["source"],
                    **counts,
                    "db_seconds": round(t_db1 - t_db0, 3),
                }),
                flush=True,
            )

        if forever_run_id is not None:
            with conn, conn.cursor() as cur:
                cur.execute(
                    "UPDATE marketlens_import.forever_armory_runs SET finished_at = now(), fetched = %s WHERE run_id = %s",
                    (forever_ok, forever_run_id),
                )

        if not args.no_reconcile and changed_sources:
            if "forever" in changed_sources:
                rec_fv = load_helper("reconcile-forever-characters-pg.py")
                with conn:
                    print("RECONCILED forever", json.dumps(rec_fv.reconcile(conn), default=str), flush=True)
            std_changed = tuple(sorted(s for s in changed_sources if s != "forever"))
            if std_changed:
                rec_std = load_helper("reconcile-armory-characters-pg.py")
                with conn:
                    print("RECONCILED standard", json.dumps(rec_std.reconcile(conn, sources=std_changed), default=str), flush=True)
    finally:
        conn.close()

    print(f"CHANGED sources={','.join(sorted(changed_sources))}", flush=True)


if __name__ == "__main__":
    main()
