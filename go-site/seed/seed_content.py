"""Copy the front page's news posts and poll from the PHP site into the demo database.

Usage: python seed/seed_content.py [--php C:/tools/php85/php.exe] [--dsn ...]
"""
import argparse, json, pathlib, subprocess
import psycopg2

ROOT = pathlib.Path(__file__).resolve().parents[2]
SRC = ROOT / 'laragon-php' / 'src'

ap = argparse.ArgumentParser()
ap.add_argument('--php', default='C:/tools/php85/php.exe')
ap.add_argument('--dsn', default='postgresql://postgres@127.0.0.1:5434/wowcensus_demo')
a = ap.parse_args()

def php_json(path):
    code = f"echo json_encode(require {json.dumps(str(path))}, JSON_UNESCAPED_UNICODE);"
    return json.loads(subprocess.check_output([a.php, '-r', code], text=True, encoding='utf-8'))

posts = php_json(SRC / 'blog-posts.php')
poll = php_json(SRC / 'poll-question.php')
db = psycopg2.connect(a.dsn)
with db, db.cursor() as cur:
    cur.execute('SET search_path = wowcensus')
    cur.execute((ROOT / 'go-site' / 'db' / 'schema.sql').read_text(encoding='utf-8'))
    cur.execute('TRUNCATE news_posts')
    cur.executemany('INSERT INTO news_posts (id, posted, title, body, thumb) VALUES (%s, %s, %s, %s, %s)',
                    [(int(i), p['date'], p['title'], p['body'], p.get('thumb')) for i, p in posts.items()])
    cur.execute('UPDATE polls SET current = false')
    cur.execute('INSERT INTO polls (id, question, current) VALUES (%s, %s, true) ON CONFLICT (id) DO UPDATE SET question = excluded.question, current = true',
               (poll['id'], poll['question']))
    cur.execute('DELETE FROM poll_options WHERE poll_id = %s', (poll['id'],))
    cur.executemany('INSERT INTO poll_options (poll_id, key, label, sort) VALUES (%s, %s, %s, %s)',
                    [(poll['id'], k, v, i) for i, (k, v) in enumerate(poll['options'].items())])
print(f"{len(posts)} news posts, poll {poll['id']} with {len(poll['options'])} options")
