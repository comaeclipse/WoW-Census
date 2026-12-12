#!/usr/bin/env python3
"""Small sequential origin probe; isolated process, Redis and page caches off."""
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import time
import urllib.request

env = os.environ.copy()
for name in ("/etc/wowcensus/site.env", "/etc/wowcensus/secrets.env"):
    path = Path(name)
    if path.exists():
        for line in path.read_text().splitlines():
            for entry in shlex.split(line, comments=True):
                key, sep, value = entry.partition("=")
                if sep:
                    env[key] = value
env.update(WC_ADDR="127.0.0.1:18090", WC_METRICS_ADDR="127.0.0.1:18092",
           WC_REDIS_URL="", WC_CACHE_TTL="0s", WC_CACHE_STALE="0s", WC_DB_LOADS="1")
log = open("/var/lib/wowcensus-maintenance/architecture-recovery/cold-origin.log", "w")
process = subprocess.Popen([sys.argv[1]], cwd="/srv/wowcensus/current", env=env,
                           stdout=log, stderr=subprocess.STDOUT, user="wowcensus", group="wowcensus")
try:
    for _ in range(60):
        try:
            with urllib.request.urlopen("http://127.0.0.1:18092/metrics", timeout=1) as response:
                json.load(response)
            break
        except OSError:
            if process.poll() is not None:
                raise RuntimeError("isolated origin failed to start; inspect cold-origin.log")
            time.sleep(0.25)
    else:
        raise RuntimeError("isolated origin readiness timeout")
    for route in ("/forever/item/13064", "/forever/item/270227", "/forever/item/24222",
                  "/retail/item/215174", "/retail/item/194399", "/forever/", "/retail/",
                  "/forever/gear", "/retail/gear", "/"):
        result = subprocess.run(["curl", "-sS", "--max-time", "20", "-o", "/dev/null",
                                 "-H", "Host: wowcensus.io", "-H", "X-Forwarded-Proto: https",
                                 "-A", "WoWCensus-controlled-origin-test", "-w",
                                 "%{http_code} %{time_total} %{size_download}",
                                 "http://127.0.0.1:18090" + route], capture_output=True, text=True)
        print(json.dumps({"route": route, "result": result.stdout, "exit_code": result.returncode}), flush=True)
    with urllib.request.urlopen("http://127.0.0.1:18092/metrics", timeout=2) as response:
        print(json.dumps({"runtime": json.load(response)}), flush=True)
finally:
    process.terminate()
    try:
        process.wait(timeout=10)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()
    log.close()
