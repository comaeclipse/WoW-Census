"""Export the initial fixed Forever pilot cohort from MarketLens PostgreSQL."""
import argparse
import os

import psycopg2


REALM = "CAMWOW US2 Realm 5 PvE"
DEFAULT_DSN = "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--realm", default=REALM)
    args = parser.parse_args()
    with psycopg2.connect(os.getenv("MARKETLENS_PG_DSN", DEFAULT_DSN)) as connection:
        with connection.cursor() as cursor:
            cursor.execute("""
                SELECT lower(regexp_replace(trim(name), '[[:space:]]+', '-', 'g')) AS slug,
                       max(last_seen) * 1000
                FROM marketlens_import.characters
                WHERE source_game = 'forever' AND realm = %s AND level >= 10
                  AND trim(name) LIKE '%% %%' AND last_seen IS NOT NULL
                GROUP BY slug ORDER BY max(last_seen) DESC, slug LIMIT 200
            """, (args.realm,))
            for position, (slug, seen) in enumerate(cursor.fetchall()):
                quoted_slug = slug.replace("'", "''")
                print("INSERT OR IGNORE INTO cohort(slug,frequent,census_seen) "
                      f"VALUES ('{quoted_slug}',{int(position < 20)},{seen});")
    connection.close()


if __name__ == "__main__":
    main()
