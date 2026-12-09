#!/usr/bin/env python3
"""Copy one edition's recent Armory rows from local PostgreSQL to another database, then reconcile there.

    python -B tools/import-live.py armory-push --target live --skip-icons --source sod --since 2026-11-30 [--publish-now]

Reads local (MARKETLENS_PG_DSN or the Laragon default) and writes --dsn (set by import-live.py):
  character_armory_profiles   newest fetched_at wins (live's hourly Armory job may hold newer rows)
  character_armory_snapshots  missing keys only; live's triggers fill slim/equipped/professions
                              (Retail talents travel as armory_slim_expand() of the local slim row)
  character_armory_items      missing keys only
  character_armory_misses     newest checked_at wins
Then reconcile-armory-characters-pg.py runs against --dsn for that edition, which also records the
local_imports row the site's publish step watches. Ends with a CHANGED line for import-live.py.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path

import psycopg2
from psycopg2.extras import execute_values

LOCAL = os.environ.get("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
S = "marketlens_import."
PAGE = 500

PROFILE_COLS = ("source_game,public_id,region,character_id,realm_id,realm_name,realm_slug,name,name_slug,level,"
                "class_id,class_name,race_id,race_name,faction,gender,guild_name,average_item_level,"
                "equipped_item_level,achievement_points,last_login_at,fetched_at,profile_json")
SNAP_JSON = ("profile_json,specializations_json,equipment_json,statistics_json,professions_json,achievements_json,"
             "reputations_json,pvp_summary_json,appearance_json,character_media_json,endpoint_status_json")


def copy(src, dst, select, args, insert, template, label):
    total = 0
    with src.cursor(name=f"push_{label}") as read:
        read.itersize = PAGE
        read.execute(select, args)
        while rows := read.fetchmany(PAGE):
            with dst, dst.cursor() as cur:
                if label == "profiles":
                    # Same rule as sync-character-armory.save(): a public id belongs to one character.
                    execute_values(cur, f"""DELETE FROM {S}character_armory_profiles p USING (VALUES %s)
                        v(source_game,public_id,region,character_id,fetched_at)
                        WHERE p.source_game=v.source_game AND p.public_id=v.public_id
                          AND (p.region,p.character_id)<>(v.region,v.character_id) AND p.fetched_at<v.fetched_at""",
                                   [(r[0], r[1], r[2], r[3], r[21]) for r in rows],
                                   template="(%s,%s::char(12),%s,%s::bigint,%s::timestamptz)")
                execute_values(cur, insert, rows, template=template, page_size=PAGE)
            total += len(rows)
    print(f"{label}: {total} rows sent", flush=True)
    return total


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--source", required=True)
    ap.add_argument("--since", required=True, help="copy rows fetched/checked at or after this time")
    ap.add_argument("--dsn", required=True, help="target database (set by import-live.py)")
    ap.add_argument("--archive", help="ignored; import-live.py passes it to every importer")
    args = ap.parse_args()

    src = psycopg2.connect(LOCAL)
    src.set_session(readonly=True, isolation_level="REPEATABLE READ")
    dst = psycopg2.connect(args.dsn, application_name="wowcensus-armory-push")
    key = (args.source, args.since)

    # profile_json is typed columns on write (tools/armory-profile-typed-pg.sql): send it rebuilt from them,
    # so the target's trigger fills the same columns.
    copy(src, dst, f"""SELECT {PROFILE_COLS.replace('profile_json', S + 'armory_profile_json(p)::text')}
        FROM {S}character_armory_profiles p WHERE source_game=%s AND fetched_at>=%s""", key,
         f"""INSERT INTO {S}character_armory_profiles ({PROFILE_COLS}) VALUES %s
         ON CONFLICT (source_game,region,character_id) DO UPDATE SET public_id=excluded.public_id,
           realm_id=excluded.realm_id,realm_name=excluded.realm_name,realm_slug=excluded.realm_slug,
           name=excluded.name,name_slug=excluded.name_slug,level=excluded.level,class_id=excluded.class_id,
           class_name=excluded.class_name,race_id=excluded.race_id,race_name=excluded.race_name,
           faction=excluded.faction,gender=excluded.gender,guild_name=excluded.guild_name,
           average_item_level=excluded.average_item_level,equipped_item_level=excluded.equipped_item_level,
           achievement_points=excluded.achievement_points,last_login_at=excluded.last_login_at,
           fetched_at=excluded.fetched_at,profile_json=excluded.profile_json
         WHERE {S}character_armory_profiles.fetched_at<excluded.fetched_at""",
         "(" + ",".join(["%s"] * 22) + ",%s::jsonb)", "profiles")

    # Retail snapshots keep no raw specializations response (tools/armory-slim-pg.sql): send the slim copy
    # in the raw shape with its shared descriptions filled in, so the target's trigger rebuilds the same row.
    json_select = ",".join(f"s.{c}::text" for c in SNAP_JSON.split(",")).replace(
        "s.specializations_json::text", f"""COALESCE(s.specializations_json, (SELECT {S}armory_slim_expand(COALESCE(x.specializations,
                {S}armory_build_json(x.source_game,x.region,x.character_id,x.snapshot_at)))
            FROM {S}character_armory_slim x WHERE (x.source_game,x.region,x.character_id,x.snapshot_at)
              =(s.source_game,s.region,s.character_id,s.snapshot_at)))::text""")
    # Statistics, PvP, reputations, media and achievements are typed rows (tools/armory-details-pg.sql).
    for kind in ("statistics", "pvp_summary", "reputations", "character_media", "achievements"):
        json_select = json_select.replace(f"s.{kind}_json::text", f"COALESCE(s.{kind}_json, {S}armory_details_json(d,'{kind}'))::text")
    copy(src, dst, f"""SELECT s.source_game,s.region,s.character_id,s.snapshot_at,{json_select}
        FROM {S}character_armory_snapshots s LEFT JOIN {S}character_armory_details d USING (source_game,region,character_id,snapshot_at)
        WHERE s.source_game=%s AND s.snapshot_at>=%s""", key,
         f"""INSERT INTO {S}character_armory_snapshots (source_game,region,character_id,snapshot_at,{SNAP_JSON})
         VALUES %s ON CONFLICT DO NOTHING""",
         "(%s,%s,%s,%s," + ",".join(["%s::jsonb"] * 11) + ")", "snapshots")

    copy(src, dst, f"""SELECT source_game,region,character_id,snapshot_at,item_id,item_json::text
        FROM {S}character_armory_items WHERE source_game=%s AND snapshot_at>=%s""", key,
         f"""INSERT INTO {S}character_armory_items (source_game,region,character_id,snapshot_at,item_id,item_json)
         VALUES %s ON CONFLICT DO NOTHING""", "(%s,%s,%s,%s,%s,%s::jsonb)", "items")

    copy(src, dst, f"""SELECT source_game,region,realm,name,status,checked_at
        FROM {S}character_armory_misses WHERE source_game=%s AND checked_at>=%s""", key,
         f"""INSERT INTO {S}character_armory_misses (source_game,region,realm,name,status,checked_at) VALUES %s
         ON CONFLICT (source_game,region,realm,name) DO UPDATE SET status=excluded.status,checked_at=excluded.checked_at
         WHERE {S}character_armory_misses.checked_at<excluded.checked_at""", None, "misses")
    src.close()

    spec = importlib.util.spec_from_file_location("reconcile", Path(__file__).with_name("reconcile-armory-characters-pg.py"))
    rec = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(rec)
    with dst:
        result = rec.reconcile(dst, sources=(args.source,))
    print("RECONCILED", json.dumps(result, default=str), flush=True)
    dst.close()
    print(f"CHANGED sources={args.source}", flush=True)


if __name__ == "__main__":
    main()
