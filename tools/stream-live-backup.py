"""Stream a compressed pg_basebackup of live (wowcensus.io) to this PC.
Runs pg_basebackup on live as postgres (peer auth), -Ft to stdout, -X fetch with a temporary physical
slot holding WAL, rate-capped, zstd/gzip compressed on live. One SSH connection, dropped slot after.
Usage: python stream-backup.py OUTDIR"""
import hashlib, importlib.util, sys, time
from datetime import datetime, timezone
spec = importlib.util.spec_from_file_location("wm", r"C:/Users/skarz/Documents/Projects/MarketLens/tools/wowcensus-mcp.py")
m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
live = m.REMOTES["live"]
out = sys.argv[1]
stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%MZ")
code, comp = live.run("command -v zstd >/dev/null && echo zstd || echo gzip", 30)
comp = comp.strip()
ext = "zst" if comp == "zstd" else "gz"
cmd_c = "zstd -1 -T1 -q -c" if comp == "zstd" else "gzip -1 -c"
slot = "backup_" + stamp.lower()
print(live.run(f"sudo -u postgres psql -XAt -c \"select pg_create_physical_replication_slot('{slot}', true)\"", 30))
path = f"{out}/live-base-{stamp}.tar.{ext}"
h = hashlib.sha256(); n = 0; t0 = time.time()
try:
    t = live.transport()
    ch = t.open_session(timeout=30)
    ch.exec_command(f"set -o pipefail; sudo -u postgres pg_basebackup -D - -Ft -X fetch -c fast -r 30M -l wowcensus-{stamp} | {cmd_c}")
    with open(path, "wb") as f:
        while True:
            b = ch.recv(1 << 20)
            if not b:
                break
            f.write(b); h.update(b); n += len(b)
            if n // (1 << 30) != (n - len(b)) // (1 << 30):
                print(f"{n >> 30} GB in {int(time.time()-t0)} s", flush=True)
    err = ch.recv_stderr(65536).decode(errors="replace")
    rc = ch.recv_exit_status()
    ch.close()
finally:
    print(live.run(f"sudo -u postgres psql -XAt -c \"select pg_drop_replication_slot('{slot}')\"", 30))
print(f"exit {rc}; {n/1e9:.2f} GB -> {path} in {int(time.time()-t0)} s; sha256 {h.hexdigest()}")
if err.strip():
    print("stderr:", err[-2000:])
open(path + ".sha256", "w").write(f"{h.hexdigest()}  {path.split('/')[-1]}\n")
sys.exit(rc)
