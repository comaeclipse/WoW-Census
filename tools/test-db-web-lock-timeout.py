#!/usr/bin/env python3
"""Verify web lock waits are bounded while CLI connections remain unlimited.

Requires php, php-cgi and psycopg2. Uses the local Laragon PostgreSQL defaults
unless MARKETLENS_PG_DSN is supplied. The isolated fixture schema is removed.
"""
from __future__ import annotations

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import uuid

import psycopg2
from psycopg2 import sql


def main() -> None:
    php = shutil.which("php")
    cgi = shutil.which("php-cgi")
    if not php or not cgi:
        raise SystemExit("php and php-cgi must be on PATH")
    root = Path(__file__).resolve().parents[1]
    dsn = os.getenv("MARKETLENS_PG_DSN", "host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz")
    conn = psycopg2.connect(dsn)
    conn.autocommit = True
    schema = "web_lock_test_" + uuid.uuid4().hex
    options = conn.get_dsn_parameters()
    env = dict(os.environ, ML_DB_SCHEMA=schema)
    for pg, ml in {"host": "HOST", "port": "PORT", "dbname": "NAME", "user": "USER", "password": "PASSWORD"}.items():
        env["ML_DB_" + ml] = options.get(pg, "")
    # get_dsn_parameters omits passwords; retain a supplied password without logging it.
    parsed = psycopg2.extensions.parse_dsn(dsn)
    env["ML_DB_PASSWORD"] = parsed.get("password", os.getenv("PGPASSWORD", ""))
    extensions = ["-d", "extension=pdo_pgsql"] if os.name == "nt" else []
    blocker = None
    try:
        with conn.cursor() as cur:
            cur.execute(sql.SQL("CREATE SCHEMA {};").format(sql.Identifier(schema)))
            cur.execute(sql.SQL("CREATE TABLE {}.lock_probe (v int)").format(sql.Identifier(schema)))
        blocker = psycopg2.connect(dsn)
        with blocker.cursor() as cur:
            cur.execute(sql.SQL("LOCK TABLE {}.lock_probe IN ACCESS EXCLUSIVE MODE").format(sql.Identifier(schema)))
        with tempfile.TemporaryDirectory(prefix="db-web-lock-") as tmp:
            probe = Path(tmp) / "probe.php"
            source = (root / "laragon-php/src").as_posix()
            probe.write_text("<?php require '" + source + "/config.php'; require '" + source + "/Db.php';\n"
                             "if (PHP_SAPI==='cli') { echo Db::pdo()->query('SHOW lock_timeout')->fetchColumn(); exit; }\n"
                             "try { Db::pdo()->query('SELECT v FROM lock_probe'); echo 'unexpected success'; }\n"
                             "catch (PDOException $e) { echo $e->getCode(); }\n", encoding="utf-8")
            cli = subprocess.run([php, *extensions, str(probe)], env=env, capture_output=True, text=True, check=True, timeout=10)
            assert cli.stdout == "0", cli.stdout + cli.stderr
            started = time.monotonic()
            web = subprocess.run([cgi, *extensions, "-d", "cgi.force_redirect=0", str(probe)],
                                 env=env, capture_output=True, text=True, check=True, timeout=10)
            elapsed = time.monotonic() - started
            assert web.stdout.rstrip().endswith("55P03"), web.stdout + web.stderr
            assert 2.5 <= elapsed < 8, elapsed
            print("PASS CLI connections retain unlimited lock waits")
            print(f"PASS web request releases an exclusive-lock wait after {elapsed:.2f}s (55P03)")
    finally:
        if blocker is not None:
            blocker.rollback()
            blocker.close()
        with conn.cursor() as cur:
            cur.execute(sql.SQL("DROP SCHEMA IF EXISTS {} CASCADE").format(sql.Identifier(schema)))
        conn.close()


if __name__ == "__main__":
    main()
