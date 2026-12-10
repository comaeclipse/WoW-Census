"""Copy live's community SQLite stores (shoutbox.sqlite, poll.sqlite) into the Go site's PostgreSQL tables.

Usage: python import-community.py shoutbox.sqlite poll.sqlite > community.sql, then psql -d wcsite -f community.sql.
Rerunnable: rows are upserted by their live ids and keys, and the id sequences are moved past them.
"""
import sqlite3
import sys


def lit(v):
    if v is None:
        return 'NULL'
    if isinstance(v, int):
        return str(v)
    return "'" + str(v).replace("'", "''") + "'"


def rows(db, sql):
    try:
        return db.execute(sql).fetchall()
    except sqlite3.OperationalError:
        return []


shout = sqlite3.connect(sys.argv[1])
poll = sqlite3.connect(sys.argv[2])
out = ['BEGIN;', 'SET search_path = wowcensus;']
for r in rows(shout, 'SELECT id, name, message, poster_hash, created_at, coalesce(censored, 0), hidden_at FROM shoutbox_entries'):
    out.append('INSERT INTO shoutbox_entries (id, name, message, poster_hash, created_at, censored, hidden_at) VALUES (%s, %s, %s, %s, %s, %s, %s) '
               'ON CONFLICT (id) DO UPDATE SET censored = excluded.censored, hidden_at = excluded.hidden_at;'
               % (lit(r[0]), lit(r[1]), lit(r[2]), lit(r[3]), lit(r[4]), 'true' if r[5] else 'false', lit(r[6])))
for r in rows(shout, 'SELECT poster_hash, until, timeouts FROM shoutbox_timeouts'):
    out.append('INSERT INTO shoutbox_timeouts (poster_hash, until, timeouts) VALUES (%s, %s, %s) '
               'ON CONFLICT (poster_hash) DO UPDATE SET until = excluded.until, timeouts = excluded.timeouts;' % tuple(map(lit, r)))
for r in rows(shout, 'SELECT poster_hash, reason, created_at FROM shoutbox_bans'):
    out.append('INSERT INTO shoutbox_bans (poster_hash, reason, created_at) VALUES (%s, %s, %s) ON CONFLICT (poster_hash) DO NOTHING;' % tuple(map(lit, r)))
for r in rows(shout, 'SELECT id, post_id, name, message, poster_hash, created_at, hidden_at FROM blog_comments'):
    out.append('INSERT INTO blog_comments (id, post_id, name, message, poster_hash, created_at, hidden_at) VALUES (%s, %s, %s, %s, %s, %s, %s) '
               'ON CONFLICT (id) DO UPDATE SET hidden_at = excluded.hidden_at;' % tuple(map(lit, r)))
for r in rows(poll, 'SELECT poll_id, option, voter_hash, created_at FROM poll_votes'):
    out.append('INSERT INTO poll_votes (poll_id, option, voter_hash, created_at) SELECT %s, %s, %s, to_timestamp(%s) '
               'WHERE EXISTS (SELECT 1 FROM polls WHERE id = %s) ON CONFLICT DO NOTHING;' % (lit(r[0]), lit(r[1]), lit(r[2]), lit(r[3]), lit(r[0])))
for t in ('shoutbox_entries', 'blog_comments'):
    out.append("SELECT setval(pg_get_serial_sequence('wowcensus.%s', 'id'), greatest(coalesce((SELECT max(id) FROM %s), 0), 1));" % (t, t))
out.append('COMMIT;')
sys.stdout.reconfigure(encoding='utf-8', newline='\n')
print('\n'.join(out))
