#!/usr/bin/env python3
"""Cache Blizzard's WoW: Forever Armory for already-known census characters.

This is enrichment, never census ingestion. It discovers no population on its
own and writes only ``forever_armory_*`` provenance tables. Profiles are public,
level 10+, and reflect the last logout rather than an in-game sighting.

Examples:
  python tools/sync-forever-armory.py --limit 100
  python tools/sync-forever-armory.py --region us --name "Baldur Asmonson"
  python tools/sync-forever-armory.py --limit 500 --include guilds

Requires BLIZZARD_CLIENT_ID and BLIZZARD_CLIENT_SECRET. The default source is
the API-verified character table, then recent canonical census characters.
Runs are resumable: successful snapshots are refreshed only after --max-age,
and misses back off for --miss-age. Endpoint failures are recorded separately.
"""
from __future__ import annotations

import argparse
import base64
import concurrent.futures
import importlib.util
import json
import os
import random
import re
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone

import psycopg2
from psycopg2.extras import Json, execute_values

DEFAULT_DSN = os.getenv("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
REGIONS = ("us", "eu", "kr", "tw")
ENDPOINTS = ("specializations", "equipment", "statistics", "professions", "achievements",
             "reputations", "pvp-summary", "appearance", "character-media", "titles", "mounts",
             "hunter-pets")
ENDPOINT_PATHS = {"mounts": "collections/mounts"}
HUNTER_ONLY = {"hunter-pets"}
# The site's realm-free page id (/forever/character/<id>/): guild_hash_id('forever', region, lowercase full
# name) in laragon-php/src/GuildRosters.php, computed the same way in SQL.
PUBLIC_ID_SQL = ("(100000000000 + (('x' || substr(encode(sha256(convert_to('forever' || E'\n' || region || E'\n' || "
                 "lower(full_name), 'UTF8')), 'hex'), 1, 13))::bit(52)::bigint % 900000000000))::text")
REGION_RE = re.compile(r"^CAMWOW (US|EU|KR|TW)", re.I)


def slugify(name: str) -> str:
    return "-".join(name.casefold().split())


def region_from_realm(realm: str | None) -> str | None:
    match = REGION_RE.match(realm or "")
    return match.group(1).lower() if match else None


def api_url(region: str, slug: str, endpoint: str = "") -> str:
    suffix = f"/{endpoint}" if endpoint else ""
    quoted = urllib.parse.quote(slug, safe="-")
    return (f"https://{region}.api.blizzard.com/profile/wow/character/{quoted}{suffix}"
            f"?namespace=profile-forever-{region}&locale=en_US")


def guild_url(region: str, slug: str) -> str:
    quoted = urllib.parse.quote(slug, safe="-")
    return (f"https://{region}.api.blizzard.com/data/wow/guild/{quoted}/roster"
            f"?namespace=profile-forever-{region}&locale=en_US")


def schema(cur) -> None:
    cur.execute("CREATE SCHEMA IF NOT EXISTS marketlens_import")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_candidates (
      region text NOT NULL CHECK (region IN ('us','eu','kr','tw')), name text NOT NULL,
      slug text NOT NULL, discovery_source text NOT NULL, source_identity text,
      first_queued_at timestamptz NOT NULL DEFAULT now(), last_attempt_at timestamptz,
      next_attempt_at timestamptz, status text NOT NULL DEFAULT 'queued',
      attempts integer NOT NULL DEFAULT 0, last_http_status integer, last_error text,
      PRIMARY KEY(region,name))""")
    # Older versions pre-seeded every known name here. The canonical and
    # verified tables are already the inventory; retain only real queue state.
    cur.execute("""DELETE FROM marketlens_import.forever_armory_candidates
      WHERE attempts=0 AND status='queued' AND discovery_source IN
        ('blizzard-verified-foreverpulse','wowcensus')""")
    cur.execute("""CREATE INDEX IF NOT EXISTS forever_armory_candidates_due
      ON marketlens_import.forever_armory_candidates(region,status,next_attempt_at,last_attempt_at)""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_runs (
      run_id bigserial PRIMARY KEY, started_at timestamptz NOT NULL DEFAULT now(),
      finished_at timestamptz, requested integer NOT NULL, fetched integer NOT NULL DEFAULT 0,
      not_found integer NOT NULL DEFAULT 0, failed integer NOT NULL DEFAULT 0,
      endpoint_failures integer NOT NULL DEFAULT 0, options jsonb NOT NULL)""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_state (
      key text PRIMARY KEY, value text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now())""")
    # Upgrade an already-seeded database without replaying millions of verified rows.
    cur.execute("""DO $$ BEGIN IF to_regclass('marketlens_import.external_verified_characters') IS NOT NULL
      AND EXISTS (SELECT 1 FROM marketlens_import.forever_armory_candidates LIMIT 1) THEN
      EXECUTE 'INSERT INTO marketlens_import.forever_armory_state(key,value)
        SELECT ''external_verified_through'',max(verified_at)::text
        FROM marketlens_import.external_verified_characters HAVING max(verified_at) IS NOT NULL
        ON CONFLICT(key) DO NOTHING'; END IF; END $$""")
    cur.execute("""INSERT INTO marketlens_import.forever_armory_state(key,value)
      SELECT 'canonical_last_seen',max(last_seen)::text FROM marketlens_import.characters
      WHERE source_game='forever' AND EXISTS
        (SELECT 1 FROM marketlens_import.forever_armory_candidates LIMIT 1)
      HAVING max(last_seen) IS NOT NULL ON CONFLICT(key) DO NOTHING""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_profiles (
      region text NOT NULL, character_id bigint NOT NULL, name text NOT NULL, surname text,
      full_name text NOT NULL, slug text NOT NULL, ruleset_id integer, ruleset_name text,
      level integer, class_id integer, class_name text, race_id integer, race_name text,
      faction text, gender text, guild_id bigint, guild_name text, guild_slug text,
      average_item_level integer, equipped_item_level integer, achievement_points integer,
      last_login_at timestamptz, fetched_at timestamptz NOT NULL, run_id bigint NOT NULL,
      profile_json jsonb NOT NULL,
      PRIMARY KEY(region,character_id))""")
    cur.execute("ALTER TABLE marketlens_import.forever_armory_profiles ADD COLUMN IF NOT EXISTS public_id text")
    cur.execute(f"UPDATE marketlens_import.forever_armory_profiles SET public_id={PUBLIC_ID_SQL} WHERE public_id IS DISTINCT FROM {PUBLIC_ID_SQL}")
    cur.execute("CREATE INDEX IF NOT EXISTS forever_armory_profiles_public_id ON marketlens_import.forever_armory_profiles(public_id)")
    cur.execute("""CREATE UNIQUE INDEX IF NOT EXISTS forever_armory_profiles_name
      ON marketlens_import.forever_armory_profiles(region,lower(full_name))""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_snapshots (
      region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
      last_login_at timestamptz, run_id bigint NOT NULL,
      profile_json jsonb NOT NULL, specializations_json jsonb, equipment_json jsonb,
      statistics_json jsonb, professions_json jsonb, achievements_json jsonb,
      reputations_json jsonb, pvp_summary_json jsonb, appearance_json jsonb,
      character_media_json jsonb, endpoint_status_json jsonb NOT NULL,
      PRIMARY KEY(region,character_id,snapshot_at))""")
    cur.execute("""ALTER TABLE marketlens_import.forever_armory_snapshots
      ADD COLUMN IF NOT EXISTS titles_json jsonb, ADD COLUMN IF NOT EXISTS mounts_json jsonb,
      ADD COLUMN IF NOT EXISTS hunter_pets_json jsonb""")
    cur.execute("""CREATE INDEX IF NOT EXISTS forever_armory_snapshots_login
      ON marketlens_import.forever_armory_snapshots(region,character_id,last_login_at DESC)""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_talents (
      region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
      group_index integer NOT NULL, specialization_index integer NOT NULL,
      is_active boolean NOT NULL, specialization_id integer, specialization_name text,
      spent_points integer, talent_index integer NOT NULL, talent_id integer, talent_name text,
      talent_rank integer, spell_id integer, talent_json jsonb NOT NULL,
      PRIMARY KEY(region,character_id,snapshot_at,group_index,specialization_index,talent_index))""")
    cur.execute("""ALTER TABLE marketlens_import.forever_armory_talents
      ADD COLUMN IF NOT EXISTS talent_id integer, ADD COLUMN IF NOT EXISTS talent_name text,
      ADD COLUMN IF NOT EXISTS talent_rank integer, ADD COLUMN IF NOT EXISTS spell_id integer""")
    cur.execute("""UPDATE marketlens_import.forever_armory_talents SET
      talent_id=NULLIF(talent_json#>>'{talent,id}','')::integer,
      talent_name=talent_json#>>'{talent,name}',
      talent_rank=NULLIF(talent_json->>'talent_rank','')::integer,
      spell_id=NULLIF(talent_json#>>'{spell_tooltip,spell,id}','')::integer
      WHERE talent_id IS NULL AND talent_json ? 'talent'""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_guild_rosters (
      region text NOT NULL, guild_id bigint NOT NULL, guild_slug text NOT NULL,
      fetched_at timestamptz NOT NULL, run_id bigint NOT NULL, roster_json jsonb NOT NULL,
      PRIMARY KEY(region,guild_id,fetched_at))""")
    # Newest Armory copy of every item seen equipped, so /forever/item/<id> pages exist for them.
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_items (
      item_id integer PRIMARY KEY, seen_at timestamptz NOT NULL, item_json jsonb NOT NULL)""")
    cur.execute("""INSERT INTO marketlens_import.forever_armory_items(item_id,seen_at,item_json)
      SELECT DISTINCT ON ((e->'item'->>'id')::int) (e->'item'->>'id')::int, s.snapshot_at, e
      FROM marketlens_import.forever_armory_snapshots s,
        jsonb_array_elements(s.equipment_json->'equipped_items') e
      WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_items LIMIT 1)
        AND jsonb_typeof(s.equipment_json->'equipped_items')='array' AND (e->'item'->>'id') ~ '^[0-9]+$'
      ORDER BY (e->'item'->>'id')::int, s.snapshot_at DESC""")
    cur.execute("""CREATE OR REPLACE VIEW marketlens_import.forever_armory_current_builds AS
      SELECT p.region,p.character_id,p.full_name,p.ruleset_name,p.class_name,p.level,
        p.last_login_at,p.fetched_at,t.group_index,t.specialization_index,t.is_active,
        t.specialization_id,t.specialization_name,t.spent_points,
        jsonb_agg(jsonb_build_object('id',t.talent_id,'name',t.talent_name,'rank',t.talent_rank,
          'spell_id',t.spell_id) ORDER BY t.talent_index)
          FILTER (WHERE t.talent_id IS NOT NULL) AS talents
      FROM marketlens_import.forever_armory_profiles p
      JOIN marketlens_import.forever_armory_talents t ON t.region=p.region
        AND t.character_id=p.character_id AND t.snapshot_at=(
          SELECT max(s.snapshot_at) FROM marketlens_import.forever_armory_snapshots s
          WHERE s.region=p.region AND s.character_id=p.character_id)
      GROUP BY p.region,p.character_id,p.full_name,p.ruleset_name,p.class_name,p.level,
        p.last_login_at,p.fetched_at,t.group_index,t.specialization_index,t.is_active,
        t.specialization_id,t.specialization_name,t.spent_points""")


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

    def get(self, url: str) -> tuple[int, dict | None, str | None]:
        for attempt in range(4):
            slot, delay = self.pool.acquire(url)
            if delay > 0:
                time.sleep(delay)
            token = slot.token
            try:
                req = urllib.request.Request(url, headers={"Authorization": "Bearer " + token})
                with urllib.request.urlopen(req, timeout=30) as response:
                    return response.status, json.load(response), None
            except urllib.error.HTTPError as error:
                if error.code == 404:
                    return 404, None, None
                if error.code == 401 and attempt < 3:
                    slot.refresh(token); continue
                if error.code == 429 and attempt < 3:
                    retry_after = error.headers.get("Retry-After") if error.headers else None
                    wait = float(retry_after) if (retry_after and retry_after.replace(".", "", 1).isdigit()) else min(2 ** (attempt + 1), 12)
                    self.pool.backoff(slot, wait)
                    if len(self.pool.slots) == 1:
                        time.sleep(wait)
                    continue
                if error.code in (500, 502, 503, 504) and attempt < 3:
                    time.sleep(min(2 ** (attempt + 1), 12)); continue
                return error.code, None, f"HTTP {error.code}"
            except (urllib.error.URLError, TimeoutError, ValueError) as error:
                if attempt < 3:
                    time.sleep(min(2 ** (attempt + 1), 12)); continue
                return 0, None, type(error).__name__
        return 0, None, "retry exhausted"


def select_guilded(cur, region: str, limit: int, max_age: int, min_level: int = 0):
    """Census characters whose newest sighting is in a guild, biggest guilds first, so whole rosters link."""
    realm_prefix = {"us": "CAMWOW US%", "eu": "CAMWOW EU%", "kr": "CAMWOW KR%", "tw": "CAMWOW TW%"}[region]
    cur.execute("""WITH latest AS (SELECT DISTINCT ON (lower(ch.name)) ch.name,ch.guild,ch.character_key
        FROM marketlens_import.characters ch
        WHERE ch.source_game='forever' AND ch.level>=%s AND ch.realm LIKE %s AND ch.name LIKE '%% %%'
        ORDER BY lower(ch.name),ch.last_seen DESC),
      sized AS (SELECT l.*,count(*) OVER (PARTITION BY lower(l.guild)) guild_size
        FROM latest l WHERE trim(coalesce(l.guild,''))<>'')
      SELECT %s,s.name,lower(replace(s.name,' ','-')),s.character_key FROM sized s
      WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles p
          WHERE p.region=%s AND lower(p.full_name)=lower(s.name)
            AND p.fetched_at>=now()-(%s||' hours')::interval)
        AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_candidates c
          WHERE c.region=%s AND lower(c.name)=lower(s.name) AND c.next_attempt_at>now())
      ORDER BY s.guild_size DESC,lower(s.guild),lower(s.name) LIMIT %s""",
                (max(10, min_level), realm_prefix, region, region, max_age, region, limit))
    rows = cur.fetchall()
    if rows:
        execute_values(cur, """INSERT INTO marketlens_import.forever_armory_candidates
          (region,name,slug,discovery_source,source_identity) VALUES %s ON CONFLICT(region,name) DO NOTHING""",
                       [(r, n, s, "wowcensus", identity) for r, n, s, identity in rows])
    return [row[:3] for row in rows]


def select_due(cur, region: str, limit: int, max_age: int, name: str | None = None, min_level: int = 0,
               guilded: bool = False):
    """Select a bounded batch without materializing the known-name inventory."""
    if limit <= 0:
        return []
    if guilded and not name:
        return select_guilded(cur, region, limit, max_age, min_level)
    name_sql, name_args = ("AND lower(c.name)=lower(%s)", [name]) if name else ("", [])
    if min_level > 0 and not name:
        name_sql += """ AND (p.level>=%s OR EXISTS (SELECT 1 FROM marketlens_import.external_verified_characters v
          WHERE v.region=c.region AND v.name=c.name AND v.level>=%s))"""
        name_args += [min_level, min_level]
    cur.execute(f"""SELECT c.region,c.name,c.slug FROM marketlens_import.forever_armory_candidates c
      LEFT JOIN marketlens_import.forever_armory_profiles p
        ON p.region=c.region AND lower(p.full_name)=lower(c.name)
      WHERE c.region=%s {name_sql} AND (c.next_attempt_at IS NULL OR c.next_attempt_at<=now())
        AND (p.fetched_at IS NULL OR p.fetched_at<now()-(%s||' hours')::interval)
      ORDER BY c.status='queued' DESC,c.last_attempt_at NULLS FIRST,c.first_queued_at LIMIT %s""",
                [region, *name_args, max_age, limit])
    selected = cur.fetchall()
    remaining = limit - len(selected)
    if remaining <= 0 or name:
        return selected

    cur.execute("SELECT to_regclass('marketlens_import.external_verified_characters')")
    if cur.fetchone()[0] is not None:
        cur.execute("""SELECT v.region,v.name,lower(replace(v.name,' ','-'))
          FROM marketlens_import.external_verified_characters v
          WHERE v.region=%s AND v.level>=%s
            AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles p
              WHERE p.region=v.region AND lower(p.full_name)=lower(v.name))
            AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_candidates c
              WHERE c.region=v.region AND c.name=v.name)
          ORDER BY v.name LIMIT %s""", (region, min_level, remaining))
        verified = cur.fetchall()
        if verified:
            execute_values(cur, """INSERT INTO marketlens_import.forever_armory_candidates
              (region,name,slug,discovery_source) VALUES %s ON CONFLICT(region,name) DO NOTHING""",
                           [(r, n, s, "blizzard-verified-foreverpulse") for r, n, s in verified])
            selected.extend(verified)
            remaining -= len(verified)
    if remaining <= 0:
        return selected

    realm_prefix = {"us": "CAMWOW US%", "eu": "CAMWOW EU%", "kr": "CAMWOW KR%", "tw": "CAMWOW TW%"}[region]
    cur.execute("""SELECT DISTINCT ON (lower(ch.name)) %s,ch.name,lower(replace(ch.name,' ','-')),ch.character_key
      FROM marketlens_import.characters ch
      WHERE ch.source_game='forever' AND ch.level>=%s AND ch.realm LIKE %s AND ch.name LIKE '%% %%'
        AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles p
          WHERE p.region=%s AND lower(p.full_name)=lower(ch.name))
        AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_candidates c
          WHERE c.region=%s AND lower(c.name)=lower(ch.name))
      ORDER BY lower(ch.name),ch.last_seen DESC LIMIT %s""", (region, max(10, min_level), realm_prefix, region, region, remaining))
    census = cur.fetchall()
    if census:
        execute_values(cur, """INSERT INTO marketlens_import.forever_armory_candidates
          (region,name,slug,discovery_source,source_identity) VALUES %s ON CONFLICT(region,name) DO NOTHING""",
                       [(r, n, s, "wowcensus", identity) for r, n, s, identity in census])
        selected.extend([row[:3] for row in census])
    return selected


def specialization_rows(body: dict | None):
    rows = []
    for gi, group in enumerate((body or {}).get("specialization_groups", [])):
        for si, spec in enumerate(group.get("specializations", [])):
            info = spec.get("specialization") or {}
            talents = spec.get("talents") or []
            if not talents:
                talents = [None]
            for ti, talent in enumerate(talents):
                talent = talent or {}
                talent_info, spell = talent.get("talent") or {}, (talent.get("spell_tooltip") or {}).get("spell") or {}
                rows.append((gi, si, bool(group.get("is_active")), info.get("id"),
                             spec.get("specialization_name") or info.get("name"), spec.get("spent_points"),
                             ti, talent_info.get("id"), talent_info.get("name"), talent.get("talent_rank"),
                             spell.get("id"), talent))
    return rows


def fetch_character(api: Blizzard, candidate: tuple, include: set[str]) -> dict:
    region, name, slug = candidate
    status, profile, error = api.get(api_url(region, slug))
    result = {"region": region, "name": name, "slug": slug, "status": status,
              "profile": profile, "error": error, "endpoints": {}, "endpoint_status": {},
              "fetched_at": datetime.now(timezone.utc).isoformat()}
    if status != 200:
        return result
    for endpoint in ENDPOINTS:
        if "all" not in include and endpoint not in include:
            continue
        if endpoint in HUNTER_ONLY and (profile.get("character_class") or {}).get("id") != 3:
            continue
        code, body, err = api.get(api_url(region, slug, ENDPOINT_PATHS.get(endpoint, endpoint)))
        key = endpoint.replace("-", "_")
        result["endpoint_status"][endpoint] = {"status": code, "error": err}
        if code == 200:
            result["endpoints"][key] = body
    return result


def dt_ms(value):
    return datetime.fromtimestamp(value / 1000, timezone.utc) if value else None


def store_result(cur, run_id: int, result: dict, miss_age: int, *, profile_only: bool = False) -> tuple[str, int]:
    now = datetime.fromisoformat(result["fetched_at"]) if result.get("fetched_at") else datetime.now(timezone.utc)
    region, name, slug = result["region"], result["name"], result["slug"]
    # All Forever writers share this transaction lock, including the hourly worker.
    cur.execute("SELECT pg_advisory_xact_lock(hashtext('forever-armory-write'))")
    if result["status"] != 200:
        state = "not_found" if result["status"] == 404 else "failed"
        cur.execute("""UPDATE marketlens_import.forever_armory_candidates SET
          status=%s,attempts=attempts+1,last_attempt_at=%s,next_attempt_at=%s::timestamptz+%s::interval,
          last_http_status=%s,last_error=%s WHERE region=%s AND name=%s
          AND (last_attempt_at IS NULL OR last_attempt_at<=%s)""",
                    (state, now, now, f"{miss_age if state == 'not_found' else 1} days", result["status"],
                     result["error"], region, name, now))
        return state, 0
    p, endpoints = result["profile"], result["endpoints"]
    character_id = int(p["id"]); full = " ".join(str(p.get("name_search") or f"{p.get('name','')} {p.get('surname','')}").split())
    # Names may be reassigned to a new Blizzard identity. Preserve historical snapshots,
    # but only the newest identity can own the unique current name.
    cur.execute("""SELECT character_id,fetched_at FROM marketlens_import.forever_armory_profiles
      WHERE region=%s AND lower(full_name)=lower(%s) AND character_id<>%s""", (region,full,character_id))
    previous = cur.fetchone()
    if previous:
        if previous[1] >= now:
            return "superseded", 0
        cur.execute("DELETE FROM marketlens_import.forever_armory_profiles WHERE region=%s AND character_id=%s",
                    (region,previous[0]))
    ruleset, cls, race, guild = p.get("ruleset") or {}, p.get("character_class") or {}, p.get("race") or {}, p.get("guild") or {}
    last_login = dt_ms(p.get("last_login_timestamp")); snapshot_at = now
    cur.execute("""INSERT INTO marketlens_import.forever_armory_profiles
      (region,character_id,name,surname,full_name,slug,ruleset_id,ruleset_name,level,class_id,class_name,
       race_id,race_name,faction,gender,guild_id,guild_name,guild_slug,average_item_level,equipped_item_level,
       achievement_points,last_login_at,fetched_at,run_id,profile_json)
      VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)
      ON CONFLICT(region,character_id) DO UPDATE SET name=excluded.name,surname=excluded.surname,
       full_name=excluded.full_name,slug=excluded.slug,ruleset_id=excluded.ruleset_id,ruleset_name=excluded.ruleset_name,
       level=excluded.level,class_id=excluded.class_id,class_name=excluded.class_name,race_id=excluded.race_id,
       race_name=excluded.race_name,faction=excluded.faction,gender=excluded.gender,guild_id=excluded.guild_id,
       guild_name=excluded.guild_name,guild_slug=excluded.guild_slug,average_item_level=excluded.average_item_level,
       equipped_item_level=excluded.equipped_item_level,achievement_points=excluded.achievement_points,
       last_login_at=excluded.last_login_at,fetched_at=excluded.fetched_at,run_id=excluded.run_id,
       profile_json=excluded.profile_json
       WHERE excluded.fetched_at > forever_armory_profiles.fetched_at""",
      (region, character_id, p.get("name"), p.get("surname"), full, p.get("slug") or slug,
       ruleset.get("id"), ruleset.get("name"), p.get("level"), cls.get("id"), cls.get("name"),
       race.get("id"), race.get("name"), (p.get("faction") or {}).get("name"), (p.get("gender") or {}).get("name"),
       guild.get("id"), guild.get("name"), guild.get("slug"), p.get("average_item_level"),
       p.get("equipped_item_level"), p.get("achievement_points"), last_login, now, run_id, Json(p)))
    cur.execute(f"""UPDATE marketlens_import.forever_armory_profiles SET public_id={PUBLIC_ID_SQL.replace('%', '%%')}
      WHERE region=%s AND character_id=%s AND public_id IS DISTINCT FROM {PUBLIC_ID_SQL.replace('%', '%%')}""", (region, character_id))
    has_snapshot = False
    if profile_only:
        cur.execute("SELECT EXISTS(SELECT 1 FROM marketlens_import.forever_armory_snapshots WHERE region=%s AND character_id=%s)",
                    (region,character_id))
        has_snapshot = cur.fetchone()[0]
    if not profile_only or not has_snapshot:
        values = {key: Json(endpoints[key]) if key in endpoints else None for key in
                  ("specializations", "equipment", "statistics", "professions", "achievements", "reputations",
                   "pvp_summary", "appearance", "character_media", "titles", "mounts", "hunter_pets")}
        cur.execute("""INSERT INTO marketlens_import.forever_armory_snapshots
          (region,character_id,snapshot_at,last_login_at,run_id,profile_json,specializations_json,equipment_json,
           statistics_json,professions_json,achievements_json,reputations_json,pvp_summary_json,appearance_json,
           character_media_json,titles_json,mounts_json,hunter_pets_json,endpoint_status_json) VALUES
          (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING""",
          (region, character_id, snapshot_at, last_login, run_id, Json(p), values["specializations"], values["equipment"],
           values["statistics"], values["professions"], values["achievements"], values["reputations"],
           values["pvp_summary"], values["appearance"], values["character_media"], values["titles"], values["mounts"],
           values["hunter_pets"], Json(result["endpoint_status"])))
        items = {int(it["item"]["id"]): it for it in (endpoints.get("equipment") or {}).get("equipped_items", [])
                 if str((it.get("item") or {}).get("id", "")).isdigit()}
        if items:
            execute_values(cur, """INSERT INTO marketlens_import.forever_armory_items(item_id,seen_at,item_json) VALUES %s
              ON CONFLICT(item_id) DO UPDATE SET seen_at=excluded.seen_at,item_json=excluded.item_json
              WHERE excluded.seen_at >= forever_armory_items.seen_at""",
              [(item_id, snapshot_at, Json(it)) for item_id, it in sorted(items.items())])
        talents = specialization_rows(endpoints.get("specializations"))
        if talents:
            execute_values(cur, """INSERT INTO marketlens_import.forever_armory_talents
              (region,character_id,snapshot_at,group_index,specialization_index,is_active,specialization_id,
               specialization_name,spent_points,talent_index,talent_id,talent_name,talent_rank,spell_id,talent_json) VALUES %s ON CONFLICT DO NOTHING""",
              [(region, character_id, snapshot_at, *row[:-1], Json(row[-1])) for row in talents])
    cur.execute("""UPDATE marketlens_import.forever_armory_candidates SET status='ok',attempts=attempts+1,
      last_attempt_at=%s,next_attempt_at=NULL,last_http_status=200,last_error=NULL,slug=%s
      WHERE region=%s AND name=%s AND (last_attempt_at IS NULL OR last_attempt_at<=%s)""",
                (now, p.get("slug") or slug, region, name, now))
    failures = sum(1 for x in result["endpoint_status"].values() if x["status"] != 200)
    return "ok", failures


def store_guild(cur, api: Blizzard, run_id: int, region: str, guild_id: int, slug: str) -> tuple[bool, int]:
    status, body, _ = api.get(guild_url(region, slug))
    if status != 200:
        return False, status
    now = datetime.now(timezone.utc)
    cur.execute("""INSERT INTO marketlens_import.forever_armory_guild_rosters
      (region,guild_id,guild_slug,fetched_at,run_id,roster_json) VALUES(%s,%s,%s,%s,%s,%s)""",
                (region, guild_id, slug, now, run_id, Json(body)))
    members = []
    for entry in body.get("members", []):
        character = entry.get("character") or {}
        name = " ".join(str(character.get("name_search") or
                            f"{character.get('name','')} {character.get('surname','')}").split())
        member_slug = character.get("slug") or slugify(name)
        if name and len(name.split()) >= 2:
            members.append((region, name, member_slug, "blizzard-guild-roster", f"{guild_id}:{entry.get('rank')}"))
    if members:
        execute_values(cur, """INSERT INTO marketlens_import.forever_armory_candidates
          (region,name,slug,discovery_source,source_identity) VALUES %s ON CONFLICT(region,name) DO NOTHING""",
                       members, page_size=1000)
    return True, len(members)


def transaction_retry(conn, dsn, operation, attempts=5, on_reconnect=None):
    """Retry a complete short transaction, reconnecting after server restarts."""
    for attempt in range(attempts):
        try:
            if conn.closed:
                conn = psycopg2.connect(dsn)
                if on_reconnect:
                    on_reconnect(conn)
            with conn, conn.cursor() as cur:
                cur.execute("SET LOCAL lock_timeout='10s'")
                return conn, operation(cur)
        except (psycopg2.OperationalError, psycopg2.InterfaceError) as error:
            if error.pgcode is None:
                conn.close()
            elif not conn.closed:
                conn.rollback()
            if error.pgcode not in (None, '40P01', '40001', '55P03') or attempt == attempts - 1:
                raise
            time.sleep(min(2 ** attempt, 10))
    raise RuntimeError("transaction retry exhausted")


def main() -> None:
    if hasattr(sys.stdout, "reconfigure"):
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    parser = argparse.ArgumentParser()
    parser.add_argument("--dsn", default=DEFAULT_DSN)
    parser.add_argument("--init-schema", action="store_true", help="run schema maintenance and exit; use before starting writers")
    parser.add_argument("--limit", type=int, default=100)
    parser.add_argument("--region", choices=REGIONS)
    parser.add_argument("--name", help="exact two-part name; requires --region")
    parser.add_argument("--include", nargs="+", default=["all"], choices=("all", "guilds", *ENDPOINTS))
    parser.add_argument("--rate", type=float, default=5.0, help="HTTP requests per second per Blizzard key")
    parser.add_argument("--min-level", type=int, default=0, help="only characters at or above this level")
    parser.add_argument("--guilded", action="store_true", help="only guild members, biggest guilds first")
    parser.add_argument("--no-reconcile", action="store_true", help="skip updating census rows afterwards")
    parser.add_argument("--workers", type=int, default=6)
    parser.add_argument("--max-age", type=int, default=24, help="hours before refreshing a success")
    parser.add_argument("--miss-age", type=int, default=7, help="days before retrying a 404")
    parser.add_argument("--recent-days", type=int, default=14, help="canonical characters to queue")
    parser.add_argument("--seed", type=int, default=1)
    args = parser.parse_args()
    if args.name and not args.region:
        parser.error("--name requires --region")
    conn = psycopg2.connect(args.dsn)
    if args.init_schema:
        with conn, conn.cursor() as cur:
            cur.execute("SET LOCAL lock_timeout='5s'")
            cur.execute("SELECT pg_advisory_xact_lock(hashtext('marketlens-forever-armory-schema'))")
            schema(cur)
        conn.close()
        return
    with conn, conn.cursor() as cur:
        if args.name:
            cur.execute("""INSERT INTO marketlens_import.forever_armory_candidates
              (region,name,slug,discovery_source) VALUES (%s,%s,%s,'explicit')
              ON CONFLICT(region,name) DO UPDATE SET slug=excluded.slug,discovery_source='explicit',next_attempt_at=NULL""",
                        (args.region, args.name, slugify(args.name)))
    with conn.cursor() as cur:
        if args.region:
            candidates = select_due(cur, args.region, args.limit, args.max_age, args.name, args.min_level,
                                    args.guilded)
        else:
            share = max(1, (args.limit + len(REGIONS) - 1) // len(REGIONS))
            candidates = [row for region in REGIONS
                          for row in select_due(cur, region, share, args.max_age, min_level=args.min_level,
                                                guilded=args.guilded)][:args.limit]
        random.Random(args.seed).shuffle(candidates)
        cur.execute("INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES(%s,%s) RETURNING run_id",
                    (len(candidates), Json(vars(args))))
        run_id = cur.fetchone()[0]
    conn.commit()
    api = Blizzard(args.rate); stats = {"ok": 0, "not_found": 0, "failed": 0, "superseded": 0, "endpoint_failures": 0}
    include = set(args.include)
    guilds = set()
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.workers) as pool:
        futures = [pool.submit(fetch_character, api, row, include) for row in candidates]
        for future in concurrent.futures.as_completed(futures):
            result = future.result()
            try:
                conn, (state, endpoint_failures) = transaction_retry(
                    conn, args.dsn, lambda cur: store_result(cur, run_id, result, args.miss_age))
                stats[state] += 1; stats["endpoint_failures"] += endpoint_failures
                profile = result.get("profile") or {}; guild = profile.get("guild") or {}
                if state == "ok" and guild.get("id") and guild.get("slug"):
                    guilds.add((result["region"], int(guild["id"]), guild["slug"]))
                print(f"{result['region']} {result['name']}: {state}", flush=True)
            except Exception:
                if not conn.closed:
                    conn.rollback()
                raise
    if "guilds" in include:
        for region, guild_id, slug in sorted(guilds):
            with conn, conn.cursor() as cur:
                ok, members = store_guild(cur, api, run_id, region, guild_id, slug)
            print(f"{region} guild {slug}: {'ok '+str(members)+' members' if ok else 'failed '+str(members)}", flush=True)
    with conn, conn.cursor() as cur:
        cur.execute("""UPDATE marketlens_import.forever_armory_runs SET finished_at=now(),fetched=%s,
          not_found=%s,failed=%s,endpoint_failures=%s WHERE run_id=%s""",
                    (stats["ok"], stats["not_found"], stats["failed"], stats["endpoint_failures"], run_id))
    if stats["ok"] and not args.no_reconcile:
        # Newer Armory guilds and levels update the census rows of the same characters.
        spec = importlib.util.spec_from_file_location("reconcile", os.path.join(os.path.dirname(__file__), "reconcile-forever-characters-pg.py"))
        rec = importlib.util.module_from_spec(spec); spec.loader.exec_module(rec)
        with conn:
            print("RECONCILED", rec.reconcile(conn), flush=True)
    conn.close()
    print(json.dumps({"run_id": run_id, "requested": len(candidates), **stats}))


if __name__ == "__main__":
    main()
