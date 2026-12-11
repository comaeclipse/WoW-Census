"""Stream a compressed pg_basebackup of live (wowcensus.io) to this PC.

pg_basebackup runs on live as postgres (peer auth), tar format to stdout, -X fetch, rate-capped and zstd
compressed on live, and streams over one OpenSSH connection with keepalives. A temporary physical slot
holds the WAL the backup needs; it is created and always dropped through the wowcensus-mcp daemon's held
connection, so cleanup works even if the stream breaks. Live hashes the compressed stream as it sends it; the PC compares that with what arrived.

    python tools/stream-live-backup.py OUTDIR [RATE]      RATE default 30M
"""
import hashlib, json, subprocess, sys, time
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
HOST = "root@162.243.9.180"


def daemon(command: str, timeout: int = 60, tries: int = 3) -> str:
    for attempt in range(tries):
        r = subprocess.run([sys.executable, str(ROOT / "tools/wowcensus-mcp.py"), "call", "run",
                            json.dumps({"command": command, "timeout_s": timeout})], capture_output=True, text=True)
        if r.returncode == 0:
            return r.stdout.strip()
        time.sleep(10)
    r = subprocess.run([sys.executable, str(ROOT / "tools/wowcensus-mcp.py"), "call", "run",
                        json.dumps({"command": command, "timeout_s": timeout})], capture_output=True, text=True)
    if r.returncode:
        raise RuntimeError(r.stdout + r.stderr)
    return r.stdout.strip()


out = Path(sys.argv[1]); rate = sys.argv[2] if len(sys.argv) > 2 else "30M"
out.mkdir(parents=True, exist_ok=True)
stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%MZ")
slot = "backup_" + stamp.lower()
path = out / f"live-base-{stamp}.tar.zst"
print(daemon(f"sudo -u postgres psql -XAt -c \"select pg_create_physical_replication_slot('{slot}', true)\""), flush=True)
rc, t0, n, h = 1, time.time(), 0, hashlib.sha256()
try:
    remote = (f"set -o pipefail; sudo -u postgres pg_basebackup -D - -Ft -X fetch -c fast -r {rate} "
              f"-l wowcensus-{stamp} | zstd -1 -T1 -q -c | tee >(sha256sum > /tmp/{slot}.sha256)")
    p = subprocess.Popen(["ssh", "-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=8",
                          "-o", "TCPKeepAlive=yes", HOST, remote], stdout=subprocess.PIPE)
    with open(path, "wb") as f:
        while True:
            b = p.stdout.read(1 << 20)
            if not b:
                break
            f.write(b); h.update(b); n += len(b)
            if n // (1 << 30) != (n - len(b)) // (1 << 30):
                print(f"{n >> 30} GB in {int(time.time() - t0)} s", flush=True)
    rc = p.wait()
finally:
    print(daemon(f"pkill -f 'pg_basebackup -D - -Ft -X fetch -c fast -r {rate} -l wowcensus-{stamp}' ; "
                 f"sudo -u postgres psql -XAt -c \"select pg_drop_replication_slot('{slot}') from pg_replication_slots "
                 f"where slot_name = '{slot}'\"; echo slot dropped"), flush=True)
print(f"exit {rc}; {n / 1e9:.2f} GB -> {path} in {int(time.time() - t0)} s; sha256 {h.hexdigest()}", flush=True)
if rc == 0:
    (path.parent / (path.name + ".sha256")).write_text(f"{h.hexdigest()}  {path.name}\n")
    time.sleep(2)
    remote_sum = daemon(f"cut -c1-64 /tmp/{slot}.sha256; rm -f /tmp/{slot}.sha256").split()[0]
    ok = remote_sum == h.hexdigest()
    print("sha256 on live:", remote_sum, "match" if ok else "MISMATCH", flush=True)
    rc = 0 if ok else 3
sys.exit(rc)
