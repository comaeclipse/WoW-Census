"""Fill the Go demo database with a read-only sample of production.

usage: python -B go-site/seed/seed_from_live.py [--dsn DSN] [--big-pct 2] [--small-pct 25] [--all-houses]

Full copy: --big-pct 100 --small-pct 100 --all-houses (no hash filter, every auction house).

Production is reached through the wowcensus-mcp daemon (tools/import-live.py DaemonLive), in a
READ ONLY session. Census characters are a deterministic hash sample (Forever and Retail at
--big-pct percent, the smaller editions at --small-pct), so percentages stay representative.
The auction house keeps three houses with their daily history; add-on sales are copied whole.
Everything is streamed with COPY into staging tables, then typed into the demo schema.
"""
import argparse, runpy, sys, tempfile, time
from pathlib import Path

import psycopg2

REPO = Path(__file__).resolve().parents[2]
DEMO_DSN = "host=127.0.0.1 port=5434 dbname=wowcensus_demo user=postgres"
HOUSES = ("realm:us:retail:Illidan",
          "realm:us:forever:CAMWOW US1 Realm 2 PvP-Alliance",
          "realm:eu:forever:CAMWOW EU4 Realm 7 PvE-Horde")


def live():
    helper = runpy.run_path(str(REPO / "tools" / "import-live.py"))
    d = helper["DaemonLive"]()
    conn = psycopg2.connect(f"host=127.0.0.1 port={d.port} dbname=marketlens user=wowcensus", password=d.password,
                            connect_timeout=20, application_name="wowcensus-go-demo-seed")
    conn.set_session(readonly=True, autocommit=True)
    return conn


def pull(src, dst, sql, table, cols):
    t = time.time()
    buf = tempfile.TemporaryFile()
    with src.cursor() as c:
        c.execute("SET statement_timeout = '90min'")
        c.copy_expert(f"COPY ({sql}) TO STDOUT", buf)
    buf.seek(0)
    with dst.cursor() as c:
        c.execute(f"DROP TABLE IF EXISTS stage_{table}")
        c.execute(f"CREATE UNLOGGED TABLE stage_{table} ({cols})")
        c.copy_expert(f"COPY stage_{table} FROM STDIN", buf)
        c.execute(f"SELECT count(*) FROM stage_{table}")
        n = c.fetchone()[0]
    size = buf.seek(0, 2)
    buf.close()
    print(f"{table:14} {n:>9,} rows  {size / 1048576:8.1f} MB  {time.time() - t:6.1f} s", flush=True)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dsn", default=DEMO_DSN)
    ap.add_argument("--big-pct", type=float, default=2)
    ap.add_argument("--small-pct", type=float, default=25)
    ap.add_argument("--all-houses", action="store_true", help="copy every auction house, not the three demo houses")
    a = ap.parse_args()
    dst = psycopg2.connect(a.dsn)
    dst.autocommit = False
    with dst.cursor() as c:
        c.execute((REPO / "go-site" / "db" / "schema.sql").read_text(encoding="utf-8"))
        c.execute("SET search_path = wowcensus")
    src = live()
    big, small = int(a.big_pct * 100), int(a.small_pct * 100)
    houses = ",".join("'" + h.replace("'", "''") + "'" for h in HOUSES)
    house_filter = "true" if a.all_houses else f"game IN ({houses})"
    sample = ("true" if big >= 10000 and small >= 10000 else
              f"abs(hashtext(character_key)) % 10000 < CASE WHEN source_game IN ('forever','retail') THEN {big} ELSE {small} END")

    pull(src, dst, f"""SELECT source_game, game, character_key, name, realm, guild, level, race, class, class_file,
               first_seen, last_seen, seen_count FROM marketlens_import.census_characters
        WHERE source_game IN (SELECT key FROM (VALUES ('forever'),('retail'),('classic-progression'),('classic'),
                ('mop-classic'),('hardcore'),('sod'),('classic-beta')) v(key))
          AND {sample}""",
         "characters", "source_game text, game text, character_key text, name text, realm text, guild text, "
         "level bigint, race text, class text, class_file text, first_seen bigint, last_seen bigint, seen_count bigint")
    pull(src, dst, f"""SELECT game, id, name, mv, asp, q, cat, updated_at FROM marketlens_import.items
        WHERE {house_filter}""", "items",
         "game text, id bigint, name text, mv bigint, asp bigint, q bigint, cat text, updated_at text")
    pull(src, dst, f"""SELECT game, id, ts, mv, asp, q FROM marketlens_import.history WHERE {house_filter}""",
         "history", "game text, id bigint, ts bigint, mv bigint, asp bigint, q bigint")
    pull(src, dst, """SELECT event_key, source_game, region, realm, faction, item_id, item_name, quantity, total,
               unit_price, sold_at, posted_at, seconds_to_sell, origin FROM marketlens_import.addon_auction_sales""",
         "sales", "event_key text, source_game text, region text, realm text, faction text, item_id int, "
         "item_name text, quantity int, total bigint, unit_price bigint, sold_at bigint, posted_at bigint, "
         "seconds_to_sell int, origin text")
    src.close()

    with dst.cursor() as c:
        c.execute("TRUNCATE characters, items, price_history, auction_sales RESTART IDENTITY")
        c.execute(r"""INSERT INTO characters (source_game, game, character_key, name, realm, region, faction, guild,
                level, race, class, class_file, first_seen, last_seen, seen_count)
            SELECT source_game, game, character_key, name, nullif(realm, ''),
                   CASE WHEN game ~ '^realm:(us|eu|kr|tw|cn):' THEN split_part(game, ':', 2) END,
                   substring(game FROM '-(Alliance|Horde)$'),
                   nullif(guild, ''), level, race, class, class_file,
                   to_timestamp(nullif(first_seen, 0)), to_timestamp(nullif(last_seen, 0)), seen_count
            FROM stage_characters WHERE name <> ''
            ON CONFLICT DO NOTHING""")
        c.execute("""INSERT INTO items SELECT game, id, name, asp, mv, q, nullif(cat, ''), updated_at::timestamptz
            FROM stage_items""")
        c.execute("""INSERT INTO price_history SELECT game, id,
                CASE WHEN ts BETWEEN 20000101 AND 21000101 THEN to_date(ts::text, 'YYYYMMDD')
                     ELSE date '1970-01-01' + ts::int END, asp, mv, q
            FROM stage_history WHERE ts BETWEEN 20000101 AND 21000101 OR ts BETWEEN 10000 AND 99999
            ON CONFLICT DO NOTHING""")
        c.execute("""INSERT INTO auction_sales SELECT event_key, source_game, region, realm, faction, item_id,
                item_name, quantity, total, unit_price, to_timestamp(sold_at), to_timestamp(posted_at),
                seconds_to_sell, origin
            FROM stage_sales WHERE source_game IN (SELECT key FROM editions)""")
        for t in ("characters", "items", "history", "sales"):
            c.execute(f"DROP TABLE stage_{t}")
        for v in ("edition_totals", "edition_race_class", "realm_totals", "guild_totals"):
            c.execute(f"REFRESH MATERIALIZED VIEW {v}")
        c.execute("SELECT (SELECT count(*) FROM characters), (SELECT count(*) FROM items), "
                  "(SELECT count(*) FROM price_history), (SELECT count(*) FROM auction_sales)")
        print("demo database: characters=%s items=%s history=%s sales=%s" % c.fetchone())
    dst.commit()
    with dst.cursor() as c:
        dst.autocommit = True
        c.execute("VACUUM ANALYZE")


if __name__ == "__main__":
    sys.exit(main())
