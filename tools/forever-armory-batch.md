# Bulk Forever Armory refreshes

For the maintained character-only local workspace, use [character-workspace.md](character-workspace.md). The workflow below remains available for standalone archived batches.

Fetch on the local machine, save each completed response in a SQLite archive, then run one coordinated production import. Fetching requires Blizzard credentials but no database connection. Keep the archive until production import and publication are verified. It contains character data, not API keys.

## Export eligible production targets

From the repository, use the shared WoWCensus MCP connection through the existing wrapper:

```powershell
python -B tools/import-live.py forever-armory-batch export C:/Users/skarz/Documents/MarketLensData/forever-refresh.sqlite --target live --skip-icons --limit 100000 --max-age 24
```

Export is read-only against production. It includes candidates, existing profiles, externally verified identities and Forever census identities, respects miss backoff, and balances regions when limited. Use a new archive for each refresh campaign; exporting into an existing archive adds targets while retaining completed responses.

## Collect locally

Configure credentials in the process environment using the existing `blizzard_keys.py` conventions: `BLIZZARD_CLIENT_ID` / `BLIZZARD_CLIENT_SECRET`, numbered pairs for multiple clients, or region-scoped pairs. Never put credentials in the archive or command arguments.

```powershell
python -B tools/forever-armory-batch.py fetch C:/Users/skarz/Documents/MarketLensData/forever-refresh.sqlite --hours 8 --workers 10 --rate 5
```

The rate is per client. HTTP 429 responses use the existing cooldown handling. The collector stops submitting requests at the deadline and finishes its in-flight characters. Each character response commits immediately; rerunning the command fetches only unfinished targets. Interrupted requests are fetched again. Avoid simultaneous collectors on the same archive. Shut down the collector before copying the archive; SQLite checkpoints its WAL on normal completion.

## Import and publish once

```powershell
python -B tools/import-live.py forever-armory-batch import C:/Users/skarz/Documents/MarketLensData/forever-refresh.sqlite --target live --skip-icons --publish-now
```

The import runs on this PC through the MCP database forward. Only database writes cross the connection. It commits one character at a time under a shared Forever writer lock, retries transient transaction failures, and reconnects after a database restart. A per-response hash receipt commits atomically with the data, so rerunning a partially imported archive skips committed responses. Original fetch timestamps are preserved; older responses cannot replace newer profiles or candidate status. Snapshots and talents are replay-safe. Items are written in ascending ID order. If Blizzard reassigns a name to a different character ID, only a newer response replaces the current identity; historical snapshots remain intact.

The import reconciles once at the end and `--publish-now` invokes the existing site refresh once. If reconciliation fails, rerun the same import: committed responses are skipped and reconciliation is attempted again. `--no-reconcile` is for diagnostics only; omit it for normal imports.

## Schema maintenance

Normal refresh and archive import perform no schema DDL. For a new database or explicit migration, run this once while Forever writers are stopped:

```powershell
python -B tools/sync-forever-armory.py --init-schema
```

Use the intended database DSN. Schema maintenance fails after five seconds waiting for a lock rather than blocking production traffic indefinitely. The existing production schema does not need migration for this change.

## Verification

```powershell
python -B tools/test-sync-forever-armory.py
python -B tools/test-forever-armory-batch.py
```

The latter uses a disposable local PostgreSQL database to check replay, freshness protection and deadlock retry, plus an offline fetch-resume check.
