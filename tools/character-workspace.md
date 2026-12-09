# Local character workspace

Use this workspace for character discovery and Blizzard pulls. Production owns historical snapshots, guild/site data, auctions, sales, dungeons, rollups and page caches. `marketlens_local` remains a retained compatibility database; do not keep it synchronized with production or delete it as part of routine character work.

The default SQLite database is `C:/Users/skarz/Documents/MarketLensData/characters/characters.sqlite`. It contains normalized identities, latest level/guild/login/profile freshness, source links, resumable inventory checkpoints, and an acknowledged outbox. Edition, region and realm remain separate identity fields; Forever is realm-free within a region. Unknown regions are held in `unresolved` and never sent to a guessed API region. Archived beta identities remain separate and are not eligible for live Forever pulls.

Raw profile/endpoint JSON is retained only for pending pushes. After the data and SHA-256 receipt commit in production, the local payload is cleared; its compact acknowledgement remains. A lost connection after commit can be retried without duplicate snapshots. Profile-only pulls preserve existing production gear/spec history. Use `--full` only when endpoint refreshes are needed.

Successful pushes prune delivered local acknowledgements older than one day. Pending payloads are retained regardless of age; production keeps the full receipt history. The local database therefore does not accumulate a permanent response history.

## Initial inventory and ongoing freshness

These commands read their source database and write only the new SQLite workspace:

```powershell
python -B tools/character-workspace.py seed-census
python -B tools/character-workspace.py seed-census --remote
python -B tools/character-workspace.py sync-profiles
python -B tools/character-workspace.py optimize
python -B tools/character-workspace.py status
```

Both census scans resume from a primary-key checkpoint. They are initial inventory scans, not incremental change feeds. Use `--restart` for an occasional complete census inventory rescan, including newly imported historical sightings. Routine `sync-profiles` transfers only compact profile metadata newer than its saved watermark, with a five-minute overlap; it downloads no raw profile JSON or historical snapshots. These commands use the existing WoWCensus MCP daemon connection for production; they open no separate SSH session.

Freshness sync also follows production receipt timestamps, so responses collected offline and pushed later are not missed just because their original fetch timestamps precede the watermark. To retain profile metadata that existed only in the old local database during initial migration, use `sync-profiles --dsn 'host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz'` once. This uses a separate checkpoint and does not replace newer production metadata.

`optimize` builds local due-character and discovery lookup indexes after the initial scans. Census reads are bounded primary-key batches; production table locks are released between them. The scan and collector commands use OS file locks to prevent competing workers for the same checkpoint.

## Manual guild URLs: AOTC or Raider.IO

An AOTC link identifies a guild; it is not an automatic feed. The collector parses the URL and fetches the official Blizzard roster. The website itself is not scraped.

```powershell
python -B tools/character-workspace.py guild --url 'https://www.aotc.gg/forever/guild/us/roleplay-pvp/ironsworn%20regiment'
python -B tools/character-workspace.py fetch --source forever --url 'https://www.aotc.gg/forever/guild/us/roleplay-pvp/ironsworn%20regiment' --limit 100 --workers 6 --rate 5
```

`--url` on fetch limits the pull to that discovery's members. Standard Raider.IO guild links also work, for example `https://raider.io/guilds/us/stormrage/Example`. Roster discovery does not count as a census sighting or claim that roster members have logged in recently. Profiles provide Blizzard login timestamps separately.

## Raider.IO Mythic+ discovery

```powershell
python -B tools/character-workspace.py raiderio --pages 1
python -B tools/character-workspace.py fetch --source retail --limit 500 --workers 10 --rate 5
```

The collector uses the existing Raider.IO API implementation, validates region, saves a per-region/season page cursor and records discovery URLs. It writes locally throughout collection. No production connection is needed for guild discovery, Raider.IO discovery, or fetching.

Credentials come from the process environment or the repository's existing `.env`. Configure the existing `BLIZZARD_CLIENT_ID`/`BLIZZARD_CLIENT_SECRET` pairs, numbered multi-key pairs, or the edition's existing `WOWCENSUS_*` regional pairs. `--rate` is per client. Keys and OAuth tokens are never stored in the workspace or passed as command arguments. The existing clients honor HTTP 429 cooldowns. `RAIDERIO_API_KEY` is used where configured.

## Push once after collection

Provision `tools/character-workspace-pg.sql` once in production, separately from data imports. It adds only the small response receipt ledger. Normal pushes perform no schema DDL.

`tools/character-name-lookup-pg.sql` adds the concurrent `(source_game,name)` index used by exact-name character provenance lookups. It is separate from the lowercase-name index and must run outside a transaction.

```powershell
python -B tools/import-live.py character-workspace push --target live --skip-icons --publish-now
```

The wrapper uses the shared MCP forward and a dedicated character-push lock, so market/icon post-processing does not block it. PostgreSQL locks still coordinate character writers and final reconciliation with other imports. The push commits short transactions, verifies saved profile freshness, acknowledges each response locally, and reconciles once per affected edition at the end. Newer production profiles win. Reconciliation writes the existing publication ledger; `--publish-now` requests the site refresh once after the push. Omit that flag when publication should follow the regular production schedule.

If interrupted, rerun the same command. Responses acknowledged remotely are not duplicated. A pending reconciliation checkpoint remains even after all raw payloads have been acknowledged, so a failed final reconciliation is resumed. Do not run competing collectors against the same SQLite file. Existing small production refreshes can continue; use this workspace for bulk/manual collection.

The old `retail-guild-mass-ingest.py`, `sync-*-armory.py` CLI database collectors and `armory-push` remain compatibility tools for already-running jobs and historical workflows. New character discovery should use `character-workspace.py`; it does not require the old full database to be maintained.

## Verify

Forever cleanup evidence, candidate review, and the bounded low-level verification
lane are documented in [character-cleanup.md](character-cleanup.md). Cleanup
metadata uses this same inventory/outbox; it does not require another local copy
of production data.

```powershell
python -B tools/test-character-workspace.py
python -B tools/test-sync-character-armory.py
python -B tools/test-sync-forever-armory.py
python -B tools/test-sync-guild-activity.py
```

The workspace integration suite uses a disposable local PostgreSQL database. It checks profile freshness, preservation of gear history, transactional receipt/payload acknowledgement, and recovery after a remote commit followed by a lost local acknowledgement.
