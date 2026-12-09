# Start the Go demo stack: PostgreSQL (5434), Redis (6380), then the site on http://127.0.0.1:8090/.
# Uses Laragon's PostgreSQL 18 and Redis binaries; data lives in Documents\MarketLensData\go-demo.
# First run only: python -B go-site\seed\seed_from_live.py  (reads a sample of production, read-only)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
$data = Join-Path $env:USERPROFILE 'Documents\MarketLensData\go-demo'
$pg = 'C:\laragon\bin\postgresql\postgresql\bin'
$redis = 'C:\laragon\bin\redis\redis-x64-5.0.14.1'

if (-not (Test-Path "$data\pgdata\PG_VERSION")) {
  New-Item -ItemType Directory -Force $data | Out-Null
  & "$pg\initdb.exe" -D "$data\pgdata" -U postgres --auth=trust -E UTF8 --locale=C | Out-Null
  $fresh = $true
}
& "$pg\pg_ctl.exe" -D "$data\pgdata" status *> $null
if ($LASTEXITCODE -ne 0) {
  & "$pg\pg_ctl.exe" -D "$data\pgdata" -o "-p 5434 -c listen_addresses=127.0.0.1" -l "$data\pg.log" start | Out-Null
}
if ($fresh) { & "$pg\psql.exe" -h 127.0.0.1 -p 5434 -U postgres -c 'CREATE DATABASE wowcensus_demo' | Out-Null }

$pong = & "$redis\redis-cli.exe" -p 6380 ping 2>$null
if ($pong -ne 'PONG') {
  New-Item -ItemType Directory -Force "$data\redis" | Out-Null
  Start-Process -WindowStyle Hidden -WorkingDirectory "$data\redis" "$redis\redis-server.exe" `
    -ArgumentList '--port 6380 --bind 127.0.0.1 --save "" --maxmemory 256mb --maxmemory-policy allkeys-lru'
}

Push-Location $root
try {
  go build -o bin\wowcensus.exe .\cmd\wowcensus
  if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
  & .\bin\wowcensus.exe
} finally { Pop-Location }
