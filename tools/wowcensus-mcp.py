"""WoWCensus server tools for AI agents, over ONE persistent SSH connection to live.

Nothing is installed on the server: every tool runs a command (or SFTP transfer) as a channel inside a
single SSH connection held by a local daemon. Claude Code, Codex and Antigravity each start their own MCP
process, so the agents never connect to the server themselves:

    agent --stdio--> proxy (this file, no args) --http 127.0.0.1--> daemon --one SSH connection--> live

The proxy starts the daemon on first use. The daemon connects lazily, keeps the connection alive, and
after a failed connect refuses to try again for COOLDOWN_S (the live sshd bans busy clients) unless
`ssh_connection(reconnect=true)` is called, which itself is limited to one attempt per MIN_RECONNECT_S.

    python tools/wowcensus-mcp.py            stdio MCP proxy (what agent configs run)
    python tools/wowcensus-mcp.py daemon     run the daemon in the foreground
    python tools/wowcensus-mcp.py status     is the daemon up, is SSH connected
    python tools/wowcensus-mcp.py stop       stop the daemon (closes the SSH connection)
    python tools/wowcensus-mcp.py call TOOL '{"server":"go",...}' [-]   one tool call (stdin = command/sql)

The daemon also forwards 127.0.0.1:47616 to live's PostgreSQL over the same connection and serves two
token-guarded plain HTTP endpoints for tools/import-live.py (/live/pg hands it the database password,
/live/run runs its icon/publish commands), so imports open no SSH connection of their own either.

Long work goes through job_start: setsid nohup on the server with an optional flock, so jobs from
different agents never run over each other. Job files live in /var/lib/wowcensus-mcp/jobs/<id>/.

Local state (token, pid, daemon log, audit log of every tool call): ~/.wowcensus-mcp/.
Settings via env: WOWCENSUS_SSH_HOST, WOWCENSUS_GO_HOST, WOWCENSUS_SSH_USER, WOWCENSUS_SSH_KEY,
WOWCENSUS_MCP_PORT.

Two servers, one SSH connection each: every tool takes `server` = "live" (default, the PHP site) or
"go" (the Go server 107.170.47.7: staging PostgreSQL 16 cluster 16/replica on port 5433, db
marketlens; services wowcensus, wcstaging-worker). Its sshd rate-limits too, so the same rules apply.
"""

from __future__ import annotations

import json
import os
import posixpath
import re
import secrets
import shlex
import socket
import subprocess
import sys
import threading
import time
from datetime import datetime, timezone
from pathlib import Path

HOST = os.environ.get("WOWCENSUS_SSH_HOST", "162.243.9.180")
USER = os.environ.get("WOWCENSUS_SSH_USER", "root")
KEY = os.environ.get("WOWCENSUS_SSH_KEY", str(Path.home() / ".ssh" / "id_ed25519"))
# The Go server (wowcensus-go): staging for the Go rewrite, production after cutover.
GO_HOST = os.environ.get("WOWCENSUS_GO_HOST", "107.170.47.7")
KNOWN_HOSTS = str(Path.home() / ".ssh" / "known_hosts")
PORT = int(os.environ.get("WOWCENSUS_MCP_PORT", "47615"))
PG_FWD_PORT = PORT + 1
LIVE_PG_PORT = 5432
if "--state" in sys.argv:
    STATE = Path(sys.argv[sys.argv.index("--state") + 1])
else:
    # Not under AppData: packaged (MSIX) agent apps get a private redirected copy of AppData, so the
    # daemon and the proxies would each see a different token.
    STATE = Path.home() / ".wowcensus-mcp"
TOKEN_FILE = STATE / "token"
PID_FILE = STATE / "daemon.pid"
DAEMON_LOG = STATE / "daemon.log"
AUDIT_LOG = STATE / "audit.log"

COOLDOWN_S = 600
MIN_RECONNECT_S = 120
MAX_CHANNELS = 4
MAX_OUTPUT = 60_000
JOBS = "/var/lib/wowcensus-mcp/jobs"
REFRESH_LOCK = "/run/wowcensus-data-refresh.lock"
PSQL = ('PGPASSWORD="$(cat /etc/wowcensus/pg-password)" psql -X -q -v ON_ERROR_STOP=1 '
        "-h 127.0.0.1 -U wowcensus -d marketlens")
SCHEMA = "marketlens_import"

LOGS = {
    "data-refresh": "/var/log/wowcensus-data-refresh.log",
    "nginx-error": "/var/log/nginx/error.log",
    "nginx-access": "/var/log/nginx/access.log",
    "php-fpm": "/var/log/php8.3-fpm.log",
    "postgres": "/var/log/postgresql/postgresql-16-main.log",
    "syslog": "/var/log/syslog",
    "auth": "/var/log/auth.log",
}

SECRET_PATHS = re.compile(
    r"^/etc/wowcensus/|^/root/\.ssh/|^/home/[^/]+/\.ssh/|^/etc/shadow|^/etc/gshadow|^/etc/ssh/ssh_host_"
    r"|/privkey[^/]*$|\.key$|\.env$|pg-password|/\.pgpass$"
)


def now_utc() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def safe_remote_path(path: str) -> str:
    if not path.startswith("/"):
        raise ValueError("remote path must be absolute")
    norm = posixpath.normpath(path)
    if SECRET_PATHS.search(norm):
        raise ValueError(f"{norm} holds secrets; read it with `run` only if you really must")
    return norm


def clip(text: str, limit: int = MAX_OUTPUT) -> str:
    if len(text) <= limit:
        return text
    half = limit // 2
    return text[:half] + f"\n\n... [{len(text) - limit} characters cut] ...\n\n" + text[-half:]


# --------------------------------------------------------------------------------------------- daemon


class Remote:
    """The one SSH connection. Every command is a channel on it; it is never opened twice at once."""

    def __init__(self, name: str, host: str) -> None:
        self.name, self.host = name, host
        self.lock = threading.Lock()
        self.channels = threading.BoundedSemaphore(MAX_CHANNELS)
        self.client = None
        self.connected_at: float | None = None
        self.last_attempt = 0.0
        self.last_error: str | None = None
        self.failed_at: float | None = None

    def state(self) -> str:
        t = self.client.get_transport() if self.client else None
        if t and t.is_active():
            age = int(time.time() - (self.connected_at or time.time()))
            return f"{self.name}: connected to {USER}@{self.host} for {age // 60} min {age % 60} s"
        if self.failed_at:
            wait = max(0, int(COOLDOWN_S - (time.time() - self.failed_at)))
            return f"{self.name}: NOT connected; last attempt failed: {self.last_error}; automatic retry blocked for {wait} s"
        return f"{self.name}: not connected yet (connects on the first tool call)"

    def transport(self, force: bool = False):
        import paramiko

        with self.lock:
            t = self.client.get_transport() if self.client else None
            if t and t.is_active():
                return t
            since = time.time() - self.last_attempt
            if force:
                if since < MIN_RECONNECT_S:
                    raise RuntimeError(
                        f"last SSH attempt was {int(since)} s ago; wait {int(MIN_RECONNECT_S - since)} s more "
                        "(the live sshd bans clients that connect often)")
            elif self.failed_at and time.time() - self.failed_at < COOLDOWN_S:
                raise RuntimeError(
                    f"SSH is down ({self.last_error}). Not retrying automatically for "
                    f"{int(COOLDOWN_S - (time.time() - self.failed_at))} s because live bans clients that "
                    "reconnect often. Tell the user; ssh_connection(reconnect=true) forces one attempt.")
            if self.client:
                self.client.close()
                self.client = None
            self.last_attempt = time.time()
            client = paramiko.SSHClient()
            client.load_host_keys(KNOWN_HOSTS)
            client.set_missing_host_key_policy(paramiko.RejectPolicy())
            try:
                client.connect(self.host, username=USER, key_filename=KEY, timeout=20, banner_timeout=20,
                               auth_timeout=20, allow_agent=False, look_for_keys=False)
            except Exception as e:
                client.close()
                self.failed_at = time.time()
                self.last_error = f"{type(e).__name__}: {e}"
                log(f"{self.name}: connect failed: {self.last_error}")
                raise RuntimeError(f"SSH connect failed: {self.last_error}") from e
            t = client.get_transport()
            t.set_keepalive(30)
            self.client, self.connected_at, self.failed_at, self.last_error = client, time.time(), None, None
            log(f"connected to {USER}@{self.host}")
            return t

    def run(self, command: str, timeout_s: int = 120, stdin: str | None = None) -> tuple[int, str]:
        """Run one command in bash on the server; the server's `timeout` kills it after timeout_s."""
        wrapped = f"timeout -k 5 {int(timeout_s)} bash -c {shlex.quote(command)}"
        with self.channels:
            ch = self.transport().open_session(timeout=20)
            try:
                ch.set_combine_stderr(True)
                ch.settimeout(timeout_s + 30)
                ch.exec_command(wrapped)
                if stdin is not None:
                    ch.sendall(stdin.encode())
                ch.shutdown_write()
                chunks, size = [], 0
                while True:
                    data = ch.recv(65536)
                    if not data:
                        break
                    size += len(data)
                    if size <= MAX_OUTPUT * 4:
                        chunks.append(data)
                code = ch.recv_exit_status()
            finally:
                ch.close()
        out = b"".join(chunks).decode("utf-8", "replace")
        if code == 124:
            out += f"\n[timed out after {timeout_s} s and was killed]"
        return code, clip(out)

    def sftp(self):
        import paramiko

        return paramiko.SFTPClient.from_transport(self.transport())


REMOTE = Remote("live", HOST)
REMOTES = {"live": REMOTE, "go": Remote("go", GO_HOST)}
# psql as the database owner on each server: live through its wowcensus role, the Go server as postgres
# on the staging cluster.
PSQLS = {"live": PSQL, "go": "sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -p 5433 -d marketlens"}
SERVICES = {"live": "nginx php8.3-fpm postgresql",
            "go": "nginx wowcensus wcstaging-worker wcstaging-seed wcstaging-armory postgresql@16-replica redis-server"}
GO_LOGS = {
    "postgres": "/var/log/postgresql/postgresql-16-replica.log",
    "nginx-error": "/var/log/nginx/error.log",
    "nginx-access": "/var/log/nginx/access.log",
    "syslog": "/var/log/syslog",
    "auth": "/var/log/auth.log",
}


def remote(server: str) -> "Remote":
    if server not in REMOTES:
        raise ValueError('server must be "live" or "go"')
    return REMOTES[server]


def log(msg: str) -> None:
    print(f"{now_utc()} {msg}", file=sys.stderr, flush=True)


def audit(tool: str, args: dict, code, started: float) -> None:
    try:
        STATE.mkdir(parents=True, exist_ok=True)
        entry = {"t": now_utc(), "tool": tool, "ms": int((time.time() - started) * 1000), "exit": code,
                 "args": {k: (v[:500] if isinstance(v, str) else v) for k, v in args.items()}}
        with AUDIT_LOG.open("a", encoding="utf-8") as f:
            f.write(json.dumps(entry) + "\n")
    except OSError:
        pass


def build_daemon():
    import anyio
    from mcp.server.fastmcp import FastMCP
    from mcp.server.fastmcp.exceptions import ToolError
    from mcp.types import ToolAnnotations

    mcp = FastMCP("wowcensus", host="127.0.0.1", port=PORT, stateless_http=True, json_response=True,
                  log_level="WARNING",
                  instructions=(
                      "Tools for the live wowcensus.io server (162.243.9.180, Ubuntu, PostgreSQL 16 db "
                      "marketlens, schema marketlens_import, nginx + php8.3-fpm, releases in /srv/wowcensus/releases with "
                      "/srv/wowcensus/current). All calls share one SSH connection held locally; never use "
                      "a separate ssh/scp to this server. Anything over ~2 minutes must be a job_start job. "
                      "If SSH is down, stop and tell the user instead of retrying. Every tool also takes "
                      "server=\"go\": the Go server (107.170.47.7, wowcensus-go) with the Go rewrite's staging "
                      "PostgreSQL 16 (cluster 16/replica, port 5433, db marketlens, schemas marketlens_import, wc, "
                      "wc_serve), services wowcensus (web, 127.0.0.1:8090), wcstaging-worker, Redis; binaries in "
                      "/srv/wcstaging and /srv/wowcensus/current. It has its own single connection; never ssh/scp "
                      "to it separately either."))
    ro = ToolAnnotations(readOnlyHint=True, openWorldHint=False)
    rw = ToolAnnotations(readOnlyHint=False, destructiveHint=True, openWorldHint=False)

    async def call(tool: str, args: dict, fn):
        started = time.time()
        try:
            code, out = await anyio.to_thread.run_sync(fn)
        except Exception as e:
            audit(tool, args, "error", started)
            raise ToolError(f"{e}")
        audit(tool, args, code, started)
        if code != 0:
            raise ToolError(f"[exit {code}]\n{out}")
        return out

    def sh(command: str, timeout_s: int = 120, stdin: str | None = None, server: str = "live"):
        return lambda: remote(server).run(command, timeout_s, stdin)

    @mcp.tool(annotations=ro, structured_output=False)
    async def server_status(server: str = "live") -> str:
        """Load, memory, disk, service states, current release, held wowcensus locks, busy processes and
        running agent jobs on a server, in one call. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        services = SERVICES.get(server, "")
        script = f"""
echo "== host"; uptime; free -m | sed -n 1,3p; df -h / | tail -1
echo; echo "== services"; for s in {services}; do echo "$s $(systemctl is-active $s)"; done
echo; echo "== release"; readlink -f /srv/wowcensus/current
echo; echo "== held locks"; lslocks -n -o COMMAND,PID,PATH 2>/dev/null | grep -E 'wowcensus' || echo none
echo; echo "== wowcensus work"
pgrep -af 'wowcensus-|wcworker|wcingest|seed.sh|armory-seed|build-census|build-guild|build-forever|pg_dump|pg_restore|import-|rollout' \
  | grep -v -e pgrep -e 'bash -c' | cut -c1-200 | head -20 || true
echo; echo "== top cpu"; ps -eo pid,pcpu,pmem,etime,comm --sort=-pcpu | head -8
echo; echo "== running agent jobs"
n=0; for d in {JOBS}/*/; do [ -f "$d/exit" ] && continue; [ -f "$d/pid" ] || continue
  kill -0 "$(cat "$d/pid")" 2>/dev/null && {{ echo "$(basename "$d")  $(cat "$d/name")  since $(cat "$d/started")"; n=1; }}
done 2>/dev/null; [ $n = 1 ] || echo none
"""
        return await call("server_status", {"server": server}, sh(script, 60, server=server))

    @mcp.tool(annotations=ro, structured_output=False)
    async def read_log(log: str, lines: int = 100, grep: str = "", server: str = "live") -> str:
        """Tail a server log. `log` is one of: data-refresh, nginx-error, nginx-access, php-fpm, postgres,
        syslog, auth, `unit:<systemd unit>` (journalctl), or `job:<job id>`. `grep` filters with an extended
        regex before tailing. On server="go" the named logs are postgres, nginx-error, nginx-access, syslog,
        auth (use unit:wcstaging-worker, unit:wowcensus for the Go services). server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        logs = GO_LOGS if server == "go" else LOGS
        lines = max(1, min(int(lines), 2000))
        if log.startswith("unit:"):
            unit = log[5:]
            if not re.fullmatch(r"[\w@.-]+", unit):
                raise ToolError(f"bad unit name")
            src = f"journalctl -u {shlex.quote(unit)} --no-pager -n 20000"
        elif log.startswith("job:"):
            job = log[4:]
            if not re.fullmatch(r"[\w.-]+", job):
                raise ToolError(f"bad job id")
            src = f"cat {JOBS}/{job}/out.log"
        elif log in logs:
            src = f"tail -n 200000 {logs[log]}"
        else:
            raise ToolError("unknown log; choose one of: " + ", ".join([*logs, "unit:<name>", "job:<id>"]))
        filt = f" | grep -E -- {shlex.quote(grep)}" if grep else ""
        return await call("read_log", {"log": log, "lines": lines, "grep": grep, "server": server},
                          sh(f"set -o pipefail; {src}{filt} | tail -n {lines}", 60, server=server))

    @mcp.tool(annotations=ro, structured_output=False)
    async def read_file(path: str, start_line: int = 1, lines: int = 400, server: str = "live") -> str:
        """Read part of a text file on the server (absolute path). Secret files are refused. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        try:
            path = safe_remote_path(path)
        except ValueError as e:
            raise ToolError(f"{e}")
        a = max(1, int(start_line))
        b = a + max(1, min(int(lines), 5000)) - 1
        q = shlex.quote(path)
        cmd = f"test -f {q} || {{ echo 'no such file'; exit 2; }}; echo \"# $(wc -l < {q}) lines\"; sed -n '{a},{b}p' {q}"
        return await call("read_file", {"path": path, "start": a, "server": server}, sh(cmd, 30, server=server))

    @mcp.tool(annotations=ro, structured_output=False)
    async def query_db(sql: str, max_rows: int = 200, timeout_s: int = 60, server: str = "live") -> str:
        """Run ONE read-only SQL statement on the marketlens database (schema marketlens_import, already
        on the search_path) in a READ ONLY transaction (writes fail): live as role wowcensus, the Go server
        (server="go") on its staging cluster (port 5433), where wc.* and wc_serve.* hold the Go system's
        state. Returns CSV with a header row. Use LIMIT; output stops at max_rows."""
        stmt = sql.strip().rstrip(";").strip()
        if not stmt:
            raise ToolError(f"empty statement")
        if ";" in stmt:
            raise ToolError(f"one statement only (no ';' inside)")
        timeout_s = max(1, min(int(timeout_s), 600))
        max_rows = max(1, min(int(max_rows), 5000))
        script = (f"BEGIN TRANSACTION READ ONLY;\nSET LOCAL statement_timeout = '{timeout_s}s';\n"
                  f"SET LOCAL lock_timeout = '5s';\nSET LOCAL search_path = {SCHEMA}, public;\n"
                  f"{stmt};\nROLLBACK;\n")
        psql = PSQLS.get(server, PSQL)
        cmd = (f"set -o pipefail; {psql} --csv -P footer=off | head -n {max_rows + 1}; s=${{PIPESTATUS[0]}}; "
               f"[ $s = 141 ] && echo '[more rows not shown]' && exit 0; exit $s")
        return await call("query_db", {"sql": stmt, "server": server}, sh(cmd, timeout_s + 15, script, server))

    @mcp.tool(annotations=ro, structured_output=False)
    async def db_activity(server: str = "live") -> str:
        """PostgreSQL activity: every non-idle backend with its age and wait, plus which pids block
        which. Use this to see running imports, slow page queries and lock waits. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        script = """\\pset footer off
SELECT pid, usename, application_name AS app, state, wait_event_type || ':' || wait_event AS wait,
       date_trunc('second', now() - xact_start) AS xact_age,
       date_trunc('second', now() - query_start) AS query_age,
       pg_blocking_pids(pid) AS blocked_by, left(regexp_replace(query, '\\s+', ' ', 'g'), 240) AS query
FROM pg_stat_activity
WHERE state IS DISTINCT FROM 'idle' AND pid <> pg_backend_pid() AND backend_type = 'client backend'
ORDER BY xact_start NULLS LAST;
SELECT count(*) FILTER (WHERE state = 'idle') AS idle, count(*) AS total_backends FROM pg_stat_activity;
"""
        return await call("db_activity", {"server": server}, sh(f"{PSQLS.get(server, PSQL)} --csv", 60, script, server))

    @mcp.tool(annotations=rw, structured_output=False)
    async def run(command: str, timeout_s: int = 120, server: str = "live") -> str:
        """Run a bash command on a server as root and return its output (stdout+stderr) and exit code.
        Killed after timeout_s (max 600). Use job_start for anything longer or anything that must not be
        interrupted. Never ssh/scp to the server separately. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        timeout_s = max(1, min(int(timeout_s), 600))
        return await call("run", {"command": command, "timeout_s": timeout_s, "server": server},
                          sh(command, timeout_s, server=server))

    def start_job(name: str, command: str, lock: str, wait_for_lock_s: int, server: str = "live"):
        if not re.fullmatch(r"[\w.-]{1,40}", name):
            raise ValueError("name: letters, digits, . _ - only (max 40)")
        lock_path = ""
        if lock:
            if lock == "data-refresh":
                lock_path = REFRESH_LOCK
            elif re.fullmatch(r"[\w.-]{1,40}", lock):
                lock_path = f"/run/lock/wowcensus-mcp-{lock}.lock"
            else:
                raise ValueError("lock: letters, digits, . _ - only")
        job = datetime.now(timezone.utc).strftime("%Y%m%d-%H%M%S-") + name
        d = f"{JOBS}/{job}"
        wait = max(0, min(int(wait_for_lock_s), 6 * 3600))
        # -o: background processes the job starts must not inherit (and keep holding) the lock.
        flock = f"flock -o -E 75 {'-n' if wait == 0 else f'-w {wait}'} {lock_path} " if lock_path else ""
        inner = (f'echo $$ > "$0/pid"; {flock}bash "$0/cmd" > "$0/out.log" 2>&1; echo $? > "$0/exit"; '
                 f'date -u +%FT%TZ > "$0/ended"')
        script = f"""set -e
d={d}; mkdir -p "$d"
cat > "$d/cmd"
echo {shlex.quote(name)} > "$d/name"; echo {shlex.quote(lock_path or '-')} > "$d/lock"; date -u +%FT%TZ > "$d/started"
setsid nohup bash -c {shlex.quote(inner)} "$d" < /dev/null > /dev/null 2>&1 &
sleep 2
if [ -f "$d/exit" ]; then e=$(cat "$d/exit")
  if [ "$e" = 75 ]; then echo "job {job} NOT started: lock {lock_path} is held"; exit 75; fi
  echo "job {job} already finished, exit $e"; tail -n 40 "$d/out.log"; exit 0
fi
echo "job {job} running (pid $(cat "$d/pid"))"
"""
        return remote(server).run(script, 30, command + "\n")

    @mcp.tool(annotations=rw, structured_output=False)
    async def job_start(name: str, command: str, lock: str = "", wait_for_lock_s: int = 0,
                        server: str = "live") -> str:
        """Start a long bash job on the server detached (setsid nohup) and return at once with its id.
        `lock` makes jobs exclusive: jobs with the same lock name never overlap, from any agent. Use
        lock="data-refresh" for work that must not overlap the census refresh/rollout (DB swaps, census
        rebuilds). With wait_for_lock_s=0 a held lock refuses the job (exit 75); otherwise it waits.
        Follow with job_status / read_log("job:<id>") on the same server. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        args = {"name": name, "command": command, "lock": lock, "wait": wait_for_lock_s, "server": server}
        try:
            fn = lambda: start_job(name, command, lock, wait_for_lock_s, server)
            return await call("job_start", args, fn)
        except ValueError as e:
            raise ToolError(f"{e}")

    @mcp.tool(annotations=ro, structured_output=False)
    async def job_status(job_id: str = "", lines: int = 40, server: str = "live") -> str:
        """Without job_id: the 20 most recent agent jobs and their state. With job_id: its command, state,
        and the last `lines` of its output."""
        if job_id and not re.fullmatch(r"[\w.-]+", job_id):
            raise ToolError(f"bad job id")
        state = ('st() { if [ -f "$1/exit" ]; then e=$(cat "$1/exit"); [ "$e" = 75 ] && echo "lock busy, never ran" '
                 '|| echo "exit $e at $(cat "$1/ended" 2>/dev/null)"; elif kill -0 "$(cat "$1/pid" 2>/dev/null)" '
                 '2>/dev/null; then echo running; else echo "died (no exit code)"; fi; }; ')
        if job_id:
            n = max(1, min(int(lines), 2000))
            cmd = (state + f'd={JOBS}/{job_id}; [ -d "$d" ] || {{ echo "no such job"; exit 2; }}; '
                   'echo "name: $(cat $d/name)  lock: $(cat $d/lock)  started: $(cat $d/started)"; '
                   'echo "state: $(st $d)"; echo "--- command"; cat $d/cmd; echo "--- output (tail)"; '
                   f'tail -n {n} $d/out.log 2>/dev/null')
        else:
            cmd = (state + f'ls -1d {JOBS}/*/ 2>/dev/null | sort | tail -n 20 | while read d; do d=${{d%/}}; '
                   'printf "%s  %s\\n" "$(basename $d)" "$(st $d)"; done; true')
        return await call("job_status", {"job_id": job_id, "server": server}, sh(cmd, 30, server=server))

    @mcp.tool(annotations=rw, structured_output=False)
    async def job_stop(job_id: str, server: str = "live") -> str:
        """Stop a running agent job (SIGTERM to its whole process group, SIGKILL after 10 s)."""
        if not re.fullmatch(r"[\w.-]+", job_id):
            raise ToolError(f"bad job id")
        cmd = (f'd={JOBS}/{job_id}; p=$(cat "$d/pid" 2>/dev/null) || {{ echo "no such job"; exit 2; }}; '
               'kill -0 $p 2>/dev/null || { echo "not running"; exit 0; }; kill -TERM -- -$p; '
               'for i in $(seq 10); do sleep 1; kill -0 $p 2>/dev/null || { echo stopped; exit 0; }; done; '
               'kill -KILL -- -$p; echo killed')
        return await call("job_stop", {"job_id": job_id, "server": server}, sh(cmd, 30, server=server))

    @mcp.tool(annotations=rw, structured_output=False)
    async def release_rollout() -> str:
        """Start /usr/local/bin/wowcensus-release-rollout as a job (run after every code release; it waits
        120 s and for the data-refresh lock itself). Refused if a rollout is already running, so two agents
        can't start two. Output also goes to the data-refresh log."""
        check = "pgrep -f 'wowcensus-(release-)?rollout' > /dev/null && { pgrep -af 'wowcensus-(release-)?rollout'; exit 3; } || exit 0"
        cmd = "/usr/local/bin/wowcensus-release-rollout 2>&1 | tee -a /var/log/wowcensus-data-refresh.log"

        def fn():
            code, out = REMOTE.run(check, 20)
            if code == 3:
                return 3, "a rollout is already running; not starting another:\n" + out
            return start_job("release-rollout", cmd, "release-rollout", 0)

        return await call("release_rollout", {}, fn)

    @mcp.tool(annotations=rw, structured_output=False)
    async def upload_file(local_path: str, remote_path: str, server: str = "live") -> str:
        """Copy a local file to the server over the shared connection (SFTP). Parent dir must exist.
        Use this instead of scp. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        def fn():
            src = Path(local_path)
            if not src.is_file():
                return 2, f"no such local file: {src}"
            dst = posixpath.normpath(remote_path)
            if not dst.startswith("/"):
                return 2, "remote path must be absolute"
            r = remote(server)
            with r.channels:
                sftp = r.sftp()
                try:
                    sftp.put(str(src), dst)
                    size = sftp.stat(dst).st_size
                finally:
                    sftp.close()
            return 0, f"uploaded {src.stat().st_size} bytes -> {dst} ({size} bytes on server)"

        return await call("upload_file", {"local": local_path, "remote": remote_path, "server": server}, fn)

    @mcp.tool(annotations=ro, structured_output=False)
    async def download_file(remote_path: str, local_path: str, server: str = "live") -> str:
        """Copy a file from the server to this PC over the shared connection (SFTP). Secret files are
        refused. server: "live" (the PHP site, default) or "go" (the Go server 107.170.47.7)."""
        def fn():
            src = safe_remote_path(remote_path)
            dst = Path(local_path)
            dst.parent.mkdir(parents=True, exist_ok=True)
            r = remote(server)
            with r.channels:
                sftp = r.sftp()
                try:
                    sftp.get(src, str(dst))
                finally:
                    sftp.close()
            return 0, f"downloaded {src} -> {dst} ({dst.stat().st_size} bytes)"

        return await call("download_file", {"remote": remote_path, "local": local_path, "server": server}, fn)

    @mcp.tool(annotations=rw, structured_output=False)
    async def copy_between_servers(src_server: str, src_path: str, dst_path: str, mode: str = "0600") -> str:
        """Copy one file from one server to the other (live -> go or go -> live) over the two held
        connections, streamed through this PC's memory. The content is never returned (only size and
        sha256), so certificates and keys can move without being shown. The destination's parent dir
        must exist; the file is written root-owned with `mode`, via a temp file and rename."""
        import hashlib

        def fn():
            if src_server not in REMOTES:
                return 2, 'src_server must be "live" or "go"'
            dst_server = "go" if src_server == "live" else "live"
            if not re.fullmatch(r"0?[0-7]{3}", mode):
                return 2, "mode must be octal like 0600"
            src = posixpath.normpath(src_path)
            dst = posixpath.normpath(dst_path)
            if not (src.startswith("/") and dst.startswith("/")):
                return 2, "paths must be absolute"
            a, b = remote(src_server), remote(dst_server)
            with a.channels, b.channels:
                sa, sb = a.sftp(), b.sftp()
                try:
                    with sa.open(src, "rb") as f:
                        data = f.read()
                    tmp = dst + ".copying"
                    with sb.open(tmp, "wb") as f:
                        f.write(data)
                    sb.chmod(tmp, int(mode, 8))
                    sb.posix_rename(tmp, dst)
                finally:
                    sa.close()
                    sb.close()
            digest = hashlib.sha256(data).hexdigest()
            del data
            code, out = b.run(f"sha256sum {shlex.quote(dst)} | cut -c1-64", 30)
            ok = out.strip() == digest
            return (0 if ok else 1), (f"{src_server}:{src} -> {dst_server}:{dst} mode {mode}, sha256 {digest[:16]}..., "
                                      f"{'verified' if ok else 'MISMATCH on destination'}")

        return await call("copy_between_servers", {"src_server": src_server, "src": src_path, "dst": dst_path}, fn)

    @mcp.tool(annotations=ro, structured_output=False)
    async def ssh_connection(reconnect: bool = False, server: str = "") -> str:
        """State of the SSH connections (one to live, one to the Go server). reconnect=true forces a single
        new attempt for `server` ("live" or "go") after a failure (at most one per 2 minutes); only do that
        when the user says so or after waiting out a ban."""
        if not reconnect:
            return "\n".join(r.state() for r in REMOTES.values())
        target = server or "live"

        def fn():
            r = remote(target)
            r.transport(force=True)
            return 0, r.state()

        return await call("ssh_connection", {"reconnect": True, "server": target}, fn)

    return mcp


def bind_exclusive(port: int) -> socket.socket:
    """A listening socket on 127.0.0.1:port that no other process can share; raises OSError if taken."""
    srv = socket.socket()
    if os.name == "nt":
        srv.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
    try:
        srv.bind(("127.0.0.1", port))
        srv.listen(16)
    except OSError:
        srv.close()
        raise
    return srv


def start_pg_forward() -> bool:
    """127.0.0.1:PG_FWD_PORT -> live PostgreSQL, each connection a direct-tcpip channel on the one SSH link.
    Returns False if the port stays taken (a stray process from an earlier daemon), so the caller can refuse
    to run as a daemon that answers MCP calls but leaves every live import with "connection refused"."""
    for attempt in range(20):
        try:
            srv = bind_exclusive(PG_FWD_PORT)
            break
        except OSError as e:
            if attempt == 19:
                log(f"PostgreSQL forward not started: port {PG_FWD_PORT}: {e}")
                return False
            time.sleep(0.25)

    def pump(src_recv, dst_send, on_eof):
        try:
            while data := src_recv(65536):
                dst_send(data)
        except OSError:
            pass
        finally:
            try:
                on_eof()
            except OSError:
                pass

    def handle(sock: socket.socket) -> None:
        try:
            chan = REMOTE.transport().open_channel("direct-tcpip", ("127.0.0.1", LIVE_PG_PORT),
                                                   sock.getpeername(), timeout=20)
        except Exception as e:
            log(f"pg forward refused: {e}")
            sock.close()
            return
        up = threading.Thread(target=pump, args=(sock.recv, chan.sendall, chan.shutdown_write), daemon=True)
        up.start()
        pump(chan.recv, sock.sendall, lambda: sock.shutdown(socket.SHUT_WR))
        up.join()
        chan.close()
        sock.close()

    def accept() -> None:
        while True:
            sock, _ = srv.accept()
            threading.Thread(target=handle, args=(sock,), daemon=True).start()

    threading.Thread(target=accept, daemon=True).start()
    log(f"PostgreSQL forward on 127.0.0.1:{PG_FWD_PORT} -> live 127.0.0.1:{LIVE_PG_PORT}")
    return True


def live_app():
    """Plain HTTP endpoints for tools/import-live.py (not MCP tools, so the password never reaches an agent):
    GET /live/pg -> {port, password}; POST /live/run {command, stdin, timeout_s} -> {code, output}."""
    import anyio
    from starlette.applications import Starlette
    from starlette.responses import JSONResponse
    from starlette.routing import Route

    async def pg(request):
        started = time.time()
        try:
            code, out = await anyio.to_thread.run_sync(lambda: REMOTE.run("cat /etc/wowcensus/pg-password", 30))
        except Exception as e:
            audit("live/pg", {}, "error", started)
            return JSONResponse({"error": str(e)}, status_code=503)
        audit("live/pg", {}, code, started)
        if code != 0 or not out.strip():
            return JSONResponse({"error": f"could not read the password (exit {code})"}, status_code=500)
        return JSONResponse({"port": PG_FWD_PORT, "password": out.strip()})

    async def run(request):
        body = await request.json()
        command, stdin = body["command"], body.get("stdin")
        timeout_s = max(1, min(int(body.get("timeout_s", 120)), 3600))
        started = time.time()
        try:
            code, out = await anyio.to_thread.run_sync(lambda: REMOTE.run(command, timeout_s, stdin))
        except Exception as e:
            audit("live/run", {"command": command}, "error", started)
            return JSONResponse({"error": str(e)}, status_code=503)
        audit("live/run", {"command": command}, code, started)
        return JSONResponse({"code": code, "output": out})

    return Starlette(routes=[Route("/live/pg", pg, methods=["GET"]), Route("/live/run", run, methods=["POST"])])


def run_daemon() -> None:
    import uvicorn

    STATE.mkdir(parents=True, exist_ok=True)
    if not TOKEN_FILE.exists():
        TOKEN_FILE.write_text(secrets.token_urlsafe(32))
    token = TOKEN_FILE.read_text().strip()
    app = build_daemon().streamable_http_app()
    live = live_app()

    async def guarded(scope, receive, send):
        if scope["type"] == "http":
            headers = dict(scope.get("headers") or [])
            if headers.get(b"authorization", b"").decode() != f"Bearer {token}":
                await send({"type": "http.response.start", "status": 401, "headers": []})
                await send({"type": "http.response.body", "body": b"unauthorized"})
                return
            if scope["path"].startswith("/live/"):
                await live(scope, receive, send)
                return
        await app(scope, receive, send)

    # Keep the bound socket and hand it to uvicorn: a bind-then-close probe let two daemons started at the
    # same moment both pass, and the loser died after taking the PostgreSQL forward port and the pid file.
    try:
        sock = bind_exclusive(PORT)
    except OSError:
        log(f"port {PORT} is taken; another daemon is already running")
        return
    if not start_pg_forward():
        sock.close()
        log("daemon not started: without the PostgreSQL forward live imports cannot run; "
            f"`{Path(__file__).name} stop` clears stray daemons")
        return
    PID_FILE.write_text(str(os.getpid()))
    log(f"daemon listening on 127.0.0.1:{PORT} (pid {os.getpid()})")
    uvicorn.Server(uvicorn.Config(guarded, log_level="warning")).run(sockets=[sock])


# ---------------------------------------------------------------------------------------------- proxy


def daemon_up() -> bool:
    try:
        with socket.create_connection(("127.0.0.1", PORT), timeout=0.5):
            return True
    except OSError:
        return False


def ensure_daemon() -> None:
    if daemon_up():
        return
    STATE.mkdir(parents=True, exist_ok=True)
    args = [sys.executable, os.path.abspath(__file__), "daemon"]
    if os.name != "nt":
        with DAEMON_LOG.open("a", encoding="utf-8") as out:
            subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=out, stderr=out, start_new_session=True)
    else:
        # Agent clients run MCP servers inside a Windows job object that kills the whole tree when the
        # client exits; the daemon must outlive any one client, so it is started outside that job.
        flags = (subprocess.DETACHED_PROCESS | subprocess.CREATE_NEW_PROCESS_GROUP
                 | subprocess.CREATE_NO_WINDOW | 0x01000000)  # CREATE_BREAKAWAY_FROM_JOB
        try:
            with DAEMON_LOG.open("a", encoding="utf-8") as out:
                subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=out, stderr=out,
                                 creationflags=flags, close_fds=True)
        except OSError:
            cmdline = subprocess.list2cmdline(args + ["--log", "--state", str(STATE)])
            ps = ("Invoke-CimMethod -ClassName Win32_Process -MethodName Create "
                  f"-Arguments @{{CommandLine='{cmdline.replace(chr(39), chr(39) * 2)}'}} | Out-Null")
            subprocess.run(["powershell", "-NoProfile", "-NonInteractive", "-Command", ps],
                           stdin=subprocess.DEVNULL, capture_output=True, timeout=60,
                           creationflags=subprocess.CREATE_NO_WINDOW)
    for _ in range(100):
        if daemon_up():
            return
        time.sleep(0.1)
    raise RuntimeError(f"daemon did not start; see {DAEMON_LOG}")


def client_session():
    from contextlib import asynccontextmanager

    from mcp import ClientSession
    from mcp.client.streamable_http import streamablehttp_client

    @asynccontextmanager
    async def session():
        headers = {"Authorization": f"Bearer {TOKEN_FILE.read_text().strip()}"}
        async with streamablehttp_client(f"http://127.0.0.1:{PORT}/mcp", headers=headers,
                                         timeout=30, sse_read_timeout=900) as (r, w, _):
            async with ClientSession(r, w) as s:
                await s.initialize()
                yield s

    return session


async def proxy() -> None:
    import mcp.types as types
    from mcp.server.lowlevel import Server
    from mcp.server.stdio import stdio_server

    ensure_daemon()
    session = client_session()
    server = Server("wowcensus")

    @server.list_tools()
    async def list_tools() -> list[types.Tool]:
        ensure_daemon()
        async with session() as s:
            return (await s.list_tools()).tools

    @server.call_tool(validate_input=False)
    async def call_tool(name: str, arguments: dict):
        ensure_daemon()
        async with session() as s:
            return await s.call_tool(name, arguments or {})

    async with stdio_server() as (r, w):
        await server.run(r, w, server.create_initialization_options())


async def status() -> None:
    if not daemon_up():
        print("daemon not running")
        return
    async with client_session()() as s:
        res = await s.call_tool("ssh_connection", {})
        print("daemon running on 127.0.0.1:%d; ssh: %s" % (PORT, res.content[0].text))


def listening_pids(port: int) -> set[int]:
    """Pids of processes listening on 127.0.0.1:port, asked of the OS (the pid file can name a dead daemon)."""
    pids = set()
    if os.name == "nt":
        out = subprocess.run(["netstat", "-ano", "-p", "TCP"], capture_output=True, text=True).stdout
        for line in out.splitlines():
            parts = line.split()
            if len(parts) == 5 and parts[1] == f"127.0.0.1:{port}" and parts[3] == "LISTENING":
                pids.add(int(parts[4]))
    else:
        out = subprocess.run(["ss", "-Hltnp", f"sport = :{port}"], capture_output=True, text=True).stdout
        pids.update(int(p) for p in re.findall(r"pid=(\d+)", out))
    return pids


def pid_alive(pid: int) -> bool:
    if os.name == "nt":
        out = subprocess.run(["tasklist", "/FI", f"PID eq {pid}", "/NH", "/FO", "CSV"],
                             capture_output=True, text=True).stdout
        return f'"{pid}"' in out
    try:
        os.kill(pid, 0)
        return True
    except OSError:
        return False


def stop() -> None:
    pids = listening_pids(PORT) | listening_pids(PG_FWD_PORT)
    try:
        recorded = int(PID_FILE.read_text())
        if recorded not in pids and pid_alive(recorded):
            pids.add(recorded)
    except (OSError, ValueError):
        pass
    if not pids:
        PID_FILE.unlink(missing_ok=True)
        print("daemon not running")
        return
    for pid in sorted(pids):
        if os.name == "nt":
            subprocess.run(["taskkill", "/PID", str(pid), "/F"], capture_output=True)
        else:
            try:
                os.kill(pid, 15)
            except OSError:
                pass
    for _ in range(50):
        if not listening_pids(PORT) and not listening_pids(PG_FWD_PORT):
            break
        time.sleep(0.1)
    PID_FILE.unlink(missing_ok=True)
    left = listening_pids(PORT) | listening_pids(PG_FWD_PORT)
    print(f"stopped daemon pid(s) {', '.join(map(str, sorted(pids)))}"
          + (f"; still listening: {sorted(left)}" if left else ""))


async def call_cli(tool: str, args: str) -> None:
    """One tool call through the daemon's shared connections, for scripts. A bash command or SQL can be
    given on stdin as "-": call run '{"server":"go"}' - < script.sh"""
    ensure_daemon()
    arguments = json.loads(args) if args.strip() else {}
    if "-" in sys.argv[4:]:
        field = {"run": "command", "query_db": "sql", "job_start": "command"}.get(tool, "command")
        arguments[field] = sys.stdin.read()
    async with client_session()() as s:
        res = await s.call_tool(tool, arguments)
    for c in res.content:
        print(getattr(c, "text", c))
    if res.isError:
        sys.exit(1)


def main() -> None:
    import anyio

    cmd = sys.argv[1] if len(sys.argv) > 1 else "proxy"
    if cmd == "daemon":
        if "--log" in sys.argv:
            STATE.mkdir(parents=True, exist_ok=True)
            sys.stdout = sys.stderr = DAEMON_LOG.open("a", encoding="utf-8", buffering=1)
        run_daemon()
    elif cmd == "proxy":
        anyio.run(proxy)
    elif cmd == "status":
        anyio.run(status)
    elif cmd == "stop":
        stop()
    elif cmd == "call" and len(sys.argv) > 2:
        anyio.run(call_cli, sys.argv[2], sys.argv[3] if len(sys.argv) > 3 else "")
    else:
        print(__doc__)


if __name__ == "__main__":
    main()
