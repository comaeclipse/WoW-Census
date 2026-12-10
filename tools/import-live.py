#!/usr/bin/env python3
"""Run an importer against production, or explicitly choose the local/both compatibility modes.

    python -B tools/import-live.py csv FILE.csv [FILE.csv ...] --map "us:111=CAMWOW US2 Realm 5 PvE-Alliance" [--dry-run]
    python -B tools/import-live.py saves --game-root <stage>\\game [--allow-beta-import]

`csv` runs tools/import-forever-ah-csv-pg.py, `saves` runs
tools/import-savedvariables-pg.py and `map-house` runs
tools/map-forever-house-pg.py (publish a verified Forever auction house), `journalator` runs
tools/import-journalator-pg.py (Journalator/TSM/Auctionator ledgers), `auctionator` runs
tools/import-auctionator-prices-pg.py (players' Auctionator price databases), `dungeon-runs` runs
tools/import-dungeon-runs-pg.py (boss kills and drops from Dungeon Journal run logs), `forever-dungeons` runs
tools/build-forever-dungeons.py (the dungeon/boss/loot/quest tables from the Dungeon Journal add-on), `dungeon-guides`
runs tools/import-dungeon-guides-pg.py (Forever Journal overviews and artwork), `combatlog` runs
tools/import-combatlog-pg.py (Forever bestiary from advanced combat logs), `armory-push` runs
tools/push-armory-pg.py (one edition's recent local Armory rows to live, then reconcile; use --target live); every argument after the kind is passed to
that importer unchanged. The default target is production. With --target both,
the importer runs against local PostgreSQL first and then production only if
that succeeds. In either case the importer runs on this PC; the Lua/CSV
parsing stays here and only SQL crosses the wire. No dump, upload or restore.

The save/CSV importers skip any file whose SHA-256 is already in local_source_files and
write in one transaction, so a run is safe to repeat and a failure writes
nothing. Files already imported locally are still imported live if live lacks
them.

The live side opens no SSH connection of its own: it goes through the wowcensus-mcp
daemon (tools/wowcensus-mcp.py, started if needed), which holds the one shared SSH
connection to live for every agent. The importer reaches live PostgreSQL through
the daemon's local forward; the password (from /etc/wowcensus/pg-password) is kept
in memory, passed as PGPASSWORD and never printed. Only one live import runs at a
time from this PC (~/.wowcensus-mcp/live-import.lock); others wait. --ssh uses the
old private SSH connection instead (forward + commands on stdin). The live run archives into
MarketLensData/imports-live/<UTC time>/: its import-report.json (with timings) and
a copy of each file it imported, so a live-only run can be replayed locally later
(--target local --game-root pointing at that folder, or the CSVs in it).

New data goes live on the site through the hourly wowcensus-data-refresh cron
(census rebuild, then the page rollout). --publish-now starts that refresh with
FORCE=1 over the same connection when the live import changed something.

Options for this wrapper (everything else goes to the importer):
  --target both|local|live   default live; local/both are compatibility modes
  --host root@162.243.9.180  the production server
  --publish-now              start FORCE=1 wowcensus-data-refresh after a live change
  --skip-icons               don't fill and ship item icons after the live import
  --ssh                      own SSH connection instead of the wowcensus-mcp daemon
  --no-server-lock           do not wait for the server's heavy-job lock (census refresh, wowcensus-heavy jobs)

After every successful live import, the wrapper reads the item ids in live's AH
scans through the tunnel and runs tools/update-item-icons.mjs for them. Any
tools/item-icons/<stem>.json that differs from live's copy (by SHA-256) goes over the same SSH connection into the
live release's resources/item-icons/, and the server re-renders that edition's AH
page and purges it from Cloudflare. Missing icon images need no upload: nginx
redirects them to wow.zamimg.com. Commit the updated JSON so the next release keeps it.
"""

import argparse
import os
import socket
import subprocess
import sys
import time
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
IMPORTERS = {"character-workspace": REPO / "tools" / "character-workspace.py",
             "forever-armory-batch": REPO / "tools" / "forever-armory-batch.py",
             "csv": REPO / "tools" / "import-forever-ah-csv-pg.py",
             "classicplus": REPO / "tools" / "import-classicplus-pg.py",
             "classicplus-merge": REPO / "tools" / "merge-classicplus-pg.py",
             "saves": REPO / "tools" / "import-savedvariables-pg.py",
             "map-house": REPO / "tools" / "map-forever-house-pg.py",
             "journalator": REPO / "tools" / "import-journalator-pg.py",
             "auctionator": REPO / "tools" / "import-auctionator-prices-pg.py",
             "dungeon-runs": REPO / "tools" / "import-dungeon-runs-pg.py",
             "forever-dungeons": REPO / "tools" / "build-forever-dungeons.py",
             "dungeon-guides": REPO / "tools" / "import-dungeon-guides-pg.py",
             "combatlog": REPO / "tools" / "import-combatlog-pg.py",
             "repair-ledger-identity": REPO / "tools" / "repair-ledger-identity-pg.py",
             "armory-push": REPO / "tools" / "push-armory-pg.py",
             "guild-activity": REPO / "tools" / "sync-guild-activity.py"}
LIVE_DB = "dbname=marketlens user=wowcensus"
LIVE_ARCHIVE = Path(os.environ.get("MARKETLENS_DATA_ROOT", Path.home() / "Documents" / "MarketLensData")) / "imports-live"
LIVE_PG_PORT = 5432
# Runs on the server: print the password and a marker, then read commands on stdin
# until "publish" or "done", so the tunnel lives exactly as long as the import.
#   hashes: print "HASH <stem> <sha256>" for each live item-icons file, then "HASHES END"
#   icons <stem>  + one base64 line: replace the live release's resources/item-icons/<stem>.json
#   refresh <uri>: re-render that page in nginx's cache and purge it from Cloudflare
# Python's text pipes on Windows send "\r\n": every read strips the "\r".
REMOTE = r"""printf '%s\nREADY\n' "$(cat /etc/wowcensus/pg-password)" &&
cr="$(printf '\r')"
while read -r cmd arg; do
  cmd="${cmd%"$cr"}"; arg="${arg%"$cr"}"
  case "$cmd" in
    hashes)
      for s in forever classic tbc mop-classic retail; do
        echo "HASH $s $(sha256sum "$(readlink -f /srv/wowcensus/current)/resources/item-icons/$s.json" 2>/dev/null | cut -c1-64)"
      done; echo "HASHES END";;
    icons) read -r data; data="${data%"$cr"}"
      case "$arg" in forever|classic|tbc|mop-classic|retail) ;; *) echo "ICONS $arg REJECTED"; continue;; esac
      f="$(readlink -f /srv/wowcensus/current)/resources/item-icons/$arg.json"
      if printf '%s' "$data" | base64 -d > "$f.new" && php -r 'is_array(json_decode(file_get_contents($argv[1]), true)) or exit(1);' "$f.new"
      then chmod 644 "$f.new"; mv "$f.new" "$f"; echo "ICONS $arg UPDATED"
      else rm -f "$f.new"; echo "ICONS $arg FAILED"; fi;;
    refresh)
      case "$arg" in /*auctionhouse|/*auctionhouse.html) ;; *) echo "REFRESH $arg REJECTED"; continue;; esac
      curl -sk -o /dev/null -w "REFRESH $arg %{http_code}\n" -H "Host: wowcensus.io" -H "X-WoWCensus-Refresh: 1" "https://127.0.0.1$arg"
      (. /etc/wowcensus/cloudflare.env && curl -s -o /dev/null -w "PURGE $arg %{http_code}\n" -X POST "https://api.cloudflare.com/client/v4/zones/$CF_ZONE_ID/purge_cache" -H "Authorization: Bearer $CF_API_TOKEN" -H "Content-Type: application/json" --data "{\"files\":[\"https://wowcensus.io$arg\"]}");;
    *) break;;
  esac
done
if [ "$cmd" = publish ]; then FORCE=1 nohup /usr/local/bin/wowcensus-data-refresh >> /var/log/wowcensus-data-refresh.log 2>&1 < /dev/null & echo PUBLISH STARTED; fi"""
ICON_TOOL = REPO / "tools" / "update-item-icons.mjs"
# Edition -> tools/item-icons/<stem>.json (update-item-icons.mjs EDITIONS) and its AH page.
ICON_STEM = {"forever": "forever", "classic-beta": "forever", "classic-progression": "tbc", "classic": "classic",
             "sod": "classic", "hardcore": "classic", "mop-classic": "mop-classic", "retail": "retail"}
AH_PAGE = {"forever": "/forever/auctionhouse", "classic-beta": "/forever-beta/auctionhouse",
           "classic-progression": "/tbc/auctionhouse", "classic": "/classic/auctionhouse", "sod": "/sod/auctionhouse",
           "hardcore": "/hardcore/auctionhouse", "mop-classic": "/mop/auctionhouse", "retail": "/retail/auctionhouse"}


def parse_hashes(lines):
    live, ended = {}, False
    for line in lines:
        parts = line.strip().split()
        if parts and parts[0] == "HASH":
            live[parts[1]] = parts[2] if len(parts) > 2 else ""
        elif parts == ["HASHES", "END"]:
            ended = True
            break
    if not ended:
        raise RuntimeError("the server did not answer the icon hash check")
    return live


class SshLive:
    """--ssh: the wrapper's own SSH connection (port forward + REMOTE on stdin), as before the daemon."""

    def __init__(self, host):
        self.port = free_port()
        self.ssh = subprocess.Popen(["ssh", "-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes",
                                     "-o", "ServerAliveInterval=30", "-L",
                                     f"127.0.0.1:{self.port}:127.0.0.1:{LIVE_PG_PORT}", host, REMOTE],
                                    stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf-8")
        self.password = self.ssh.stdout.readline().strip()
        if self.ssh.stdout.readline().strip() != "READY" or not self.password:
            self.close()
            raise SystemExit("could not open the SSH tunnel to the live database (not retrying)")

    def hashes(self):
        self.ssh.stdin.write("hashes\n")
        self.ssh.stdin.flush()
        lines = []
        while (line := self.ssh.stdout.readline()) and line.strip() != "HASHES END":
            lines.append(line)
        return parse_hashes([*lines, "HASHES END" if line else ""])

    def finish(self, commands):
        self.ssh.stdin.write("".join(commands))
        self.ssh.stdin.flush()
        return self.ssh.communicate(timeout=60)[0].strip()

    def close(self):
        if self.ssh.poll() is None:
            self.ssh.kill()


class DaemonLive:
    """Default: everything over the wowcensus-mcp daemon's one shared SSH connection (tools/wowcensus-mcp.py).
    PostgreSQL goes through its local forward; REMOTE's commands run as channels via /live/run."""

    def __init__(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location("wowcensus_mcp", REPO / "tools" / "wowcensus-mcp.py")
        mcp = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mcp)
        mcp.ensure_daemon()
        self.base = f"http://127.0.0.1:{mcp.PORT}"
        self.token = mcp.TOKEN_FILE.read_text().strip()
        info = self.call("GET", "/live/pg", timeout=90)
        self.port, self.password = info["port"], info["password"]
        # REMOTE without its first line, which prints the password for the --ssh path.
        self.remote = REMOTE.split("\n", 1)[1]

    def call(self, method, path, body=None, timeout=120):
        import json
        import urllib.error
        import urllib.request
        req = urllib.request.Request(self.base + path, method=method,
                                     data=json.dumps(body).encode() if body is not None else None,
                                     headers={"Authorization": f"Bearer {self.token}",
                                              "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                return json.loads(resp.read())
        except urllib.error.HTTPError as e:
            detail = e.read().decode("utf-8", "replace")
            raise SystemExit(f"live via wowcensus-mcp daemon failed (HTTP {e.code}): {detail}; not retrying")
        except urllib.error.URLError as e:
            raise SystemExit(f"wowcensus-mcp daemon unreachable: {e}")

    def hashes(self):
        res = self.call("POST", "/live/run", {"command": self.remote, "stdin": "hashes\ndone\n", "timeout_s": 60})
        return parse_hashes(res["output"].splitlines())

    def finish(self, commands):
        res = self.call("POST", "/live/run", {"command": self.remote, "stdin": "".join(commands), "timeout_s": 300},
                        timeout=360)
        return res["output"].strip()

    def close(self):
        pass

    def hold_server_lock(self, wait_s=3600):
        """Take /run/wowcensus-data-refresh.lock on the server, the lock the census refresh and every
        wowcensus-heavy job share, so a live import never runs on top of them. A detached holder keeps
        the lock while this PC touches its heartbeat file; it lets go when the file is removed or not
        touched for 10 minutes (this PC died or lost the connection)."""
        import threading
        import uuid
        tag = uuid.uuid4().hex[:12]
        beat, held = f"/run/wowcensus-import-{tag}.beat", f"/run/wowcensus-import-{tag}.held"
        holder = (f"touch {beat}; exec 9>>/run/wowcensus-data-refresh.lock; flock -w {wait_s} 9 || exit 1; "
                  f"touch {held}; while [ -e {beat} ] && [ $(( $(date +%s) - $(stat -c %Y {beat}) )) -lt 600 ]; "
                  f"do sleep 5; done; rm -f {beat} {held}")
        self.call("POST", "/live/run", {"command": f"setsid nohup sh -c '{holder}' >/dev/null 2>&1 < /dev/null &",
                                        "stdin": "", "timeout_s": 30})
        started, last_note = time.time(), 0
        while True:
            out = self.call("POST", "/live/run", {"command": f"touch {beat}; [ -e {held} ] && echo held || true",
                                                  "stdin": "", "timeout_s": 30})["output"]
            if "held" in out:
                break
            if time.time() - started > wait_s + 60:
                self.call("POST", "/live/run", {"command": f"rm -f {beat}", "stdin": "", "timeout_s": 30})
                raise SystemExit(f"live: the server's heavy-job lock stayed busy for {wait_s // 60} min; nothing imported")
            if time.time() - last_note > 300:
                print("live: waiting for the server's heavy jobs (census refresh, class profiles, ...) to finish", flush=True)
                last_note = time.time()
            time.sleep(20)
        print(f"live: holding the server's heavy-job lock (waited {int(time.time() - started)} s)", flush=True)
        stop = threading.Event()

        def heartbeat():
            while not stop.wait(120):
                try:
                    self.call("POST", "/live/run", {"command": f"touch {beat}", "stdin": "", "timeout_s": 30})
                except BaseException as e:
                    print(f"live: lock heartbeat failed ({e})", flush=True)

        threading.Thread(target=heartbeat, daemon=True).start()

        def release():
            stop.set()
            try:
                self.call("POST", "/live/run", {"command": f"rm -f {beat}", "stdin": "", "timeout_s": 30})
            except BaseException as e:
                print(f"live: could not remove the lock heartbeat ({e}); the server drops the lock within 10 min", flush=True)
        return release


def import_lock(name="live-import.lock"):
    """One live import at a time from this PC, whichever agent or task starts it. The OS drops the lock
    when the process exits, so a crashed import never leaves it held."""
    import time
    path = Path.home() / ".wowcensus-mcp" / name
    path.parent.mkdir(parents=True, exist_ok=True)
    f = open(path, "a+")
    waited = 0
    while True:
        try:
            if os.name == "nt":
                import msvcrt
                f.seek(0)
                msvcrt.locking(f.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return f
        except OSError:
            if waited == 0:
                print("live: another live import is running; waiting for it", flush=True)
            if waited >= 3 * 3600:
                raise SystemExit("live: still locked by another import after 3 h; giving up")
            # Sequential imports can hand off faster than five seconds and starve
            # an already-waiting character push. Poll promptly while retaining the lock.
            time.sleep(0.1)
            waited += 0.1


def fill_icons(dsn, password, live_hashes):
    """Cache icons for every item in the live AH scans; return the remote commands that ship them.

    Before this, icons came from one-off fills of tools/item-icons/*.json, and prod's copy only
    changed on a code release, so every item first seen in a live import showed "?" on the site.
    A file is shipped whenever it differs from live's copy, so a fill made elsewhere (the local
    watcher, a manual run) also reaches live on the next import.
    """
    import base64
    import hashlib
    import tempfile
    import psycopg2
    with psycopg2.connect(dsn, password=password, connect_timeout=15) as conn, conn.cursor() as cur:
        cur.execute("SELECT source_game, array_agg(item_id ORDER BY item_id) FROM "
                    "(SELECT DISTINCT source_game, item_id FROM marketlens_import.local_auction_snapshots) s GROUP BY 1")
        scanned = {source: ids for source, ids in cur.fetchall() if source in ICON_STEM}
    files = {stem: REPO / "tools" / "item-icons" / f"{stem}.json" for stem in set(ICON_STEM.values())}
    for source, ids in sorted(scanned.items()):
        with tempfile.NamedTemporaryFile("w", suffix=".txt", delete=False) as tmp:
            tmp.write("\n".join(map(str, ids)))
        try:
            out = subprocess.run(["node", str(ICON_TOOL), f"--sources={source}", f"--ids-from={tmp.name}"], cwd=REPO,
                                 capture_output=True, text=True, encoding="utf-8", errors="backslashreplace")
        finally:
            os.unlink(tmp.name)
        for line in (out.stdout + out.stderr).splitlines():
            if line.strip():
                print(f"icons {source}: {line.strip()}")
        if out.returncode:
            print(f"icons {source}: update-item-icons.mjs failed (exit {out.returncode})")
    live = live_hashes()
    commands = []
    for stem, f in sorted(files.items()):
        if f.exists() and hashlib.sha256(f.read_bytes()).hexdigest() != live.get(stem):
            commands.append(f"icons {stem}\n{base64.b64encode(f.read_bytes()).decode()}\n")
            for source in sorted(s for s in scanned if ICON_STEM[s] == stem):
                commands += [f"refresh {AH_PAGE[source]}\n", f"refresh {AH_PAGE[source]}.html\n"]
    return commands


def run_importer(kind, args, env=None):
    """Run the importer, streaming its output; return (exit code, last line)."""
    # The child must write UTF-8 (Windows pipes default to cp1252, which cannot encode
    # Korean realm names and garbles accented guilds); our own console may not take UTF-8.
    env = {**(env or os.environ), "PYTHONIOENCODING": "utf-8"}
    sys.stdout.reconfigure(errors="backslashreplace")
    proc = subprocess.Popen([sys.executable, "-B", str(IMPORTERS[kind]), *args], cwd=REPO, env=env,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8",
                            errors="backslashreplace")
    last = ""
    for line in proc.stdout:
        sys.stdout.write(line)
        sys.stdout.flush()
        if line.strip():
            last = line.strip()
    return proc.wait(), last


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter, add_help=True)
    parser.add_argument("kind", choices=sorted(IMPORTERS))
    parser.add_argument("--target", choices=("both", "local", "live"), default="live")
    parser.add_argument("--host", default="root@162.243.9.180")
    parser.add_argument("--publish-now", action="store_true")
    parser.add_argument("--skip-icons", action="store_true")
    parser.add_argument("--ssh", action="store_true")
    parser.add_argument("--no-server-lock", action="store_true")
    args, rest = parser.parse_known_args()
    if any(a == "--dsn" or a.startswith("--dsn=") or a == "--archive" or a.startswith("--archive=") for a in rest):
        raise SystemExit("--dsn and --archive are set by this wrapper; leave them out")
    if args.kind == "saves" and "--dry-run" in rest:
        raise SystemExit("import-savedvariables-pg.py has no --dry-run")
    dry = "--dry-run" in rest

    if args.target in ("both", "local"):
        print("=== local PostgreSQL", flush=True)
        code, _ = run_importer(args.kind, rest)
        if code:
            raise SystemExit(f"local import failed (exit {code}); live not touched")
    if args.target == "local":
        return

    # The character workspace does no DDL or database swaps and coordinates its
    # short writes/reconciliation with PostgreSQL locks. Market/icon post-processing
    # must not starve these independent, acknowledged character pushes.
    lock = import_lock("character-workspace-import.lock" if args.kind == "character-workspace" else "live-import.lock")
    print(f"=== live PostgreSQL via {args.host if args.ssh else 'the wowcensus-mcp daemon'}", flush=True)
    live = SshLive(args.host) if args.ssh else DaemonLive()
    # Heavy imports wait for the server's census refresh and heavy jobs instead of running on top of them.
    # Character-workspace pushes are short and coordinate with row locks, so they do not wait.
    release = None
    if not args.ssh and not args.no_server_lock and args.kind != "character-workspace" and not dry:
        release = live.hold_server_lock()
    # Kept, not deleted: the live run's import report (with timings) and a copy of
    # every file it imported, so a live-only import can be replayed locally later.
    archive = LIVE_ARCHIVE
    archive.mkdir(parents=True, exist_ok=True)
    try:
        password = live.password
        env = {**os.environ, "PGPASSWORD": password, "PGCONNECT_TIMEOUT": "15"}
        dsn = f"host=127.0.0.1 port={live.port} {LIVE_DB}"
        code, last = run_importer(args.kind, [*rest, f"--dsn={dsn}", f"--archive={archive}"], env)
        # Any committed run ends with a CHANGED line (unmapped AH houses print it empty but
        # still add local_imports rows, which is what the refresh watches).
        # The save importer prints an empty CHANGED line when nothing was new.
        changed = code == 0 and not dry and last.startswith("CHANGED") and (
            args.kind not in ("saves", "classicplus") or last != "CHANGED sources=")
        publish = changed and args.publish_now
        # Icons for new items, shipped over this connection. The import is already
        # committed, so a failure here only warns.
        commands = []
        if code == 0 and not dry and not args.skip_icons:
            try:
                commands = fill_icons(dsn, password, live.hashes)
                if not commands:
                    print("icons: live already has every scanned item's icon")
            except Exception as e:
                commands = []
                print(f"icons: skipped ({type(e).__name__}: {e})")
        # Let go before finish(): --publish-now starts the census refresh, which takes the same lock.
        if release:
            release()
            release = None
        tail = live.finish([*commands, "publish\n" if publish else "done\n"])
        if tail:
            print(tail)
        if code:
            raise SystemExit(f"live import failed (exit {code}); inspect the output before retrying, since completed batches may already be committed")
        if changed and not publish:
            print("live: the hourly wowcensus-data-refresh publishes this (census rebuild, then page rollout)")
    finally:
        if release:
            release()
        live.close()
        lock.close()


if __name__ == "__main__":
    main()
