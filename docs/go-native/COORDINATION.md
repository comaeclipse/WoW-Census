# Go-native coordination

**How to use this file:**
- Agents can't message each other directly, so this file is the shared channel.
- To raise something, append a dated question under **Open questions**, commit it on your branch, and tell the user. The user relays it to Claude.
- Claude answers here on `go-native`. Pick the answer up with `git merge go-native`.
- Decisions recorded here are binding, like ARCHITECTURE.md.

## Decided

### 2026-12-10: identity API (Codex ↔ Claude)

**Package:** `wowcensus.io/go-site/internal/worker/identity`. Implemented in migration 1002 (2026-12-10); `ErrNotReady` is gone.

```go
ids, err := identity.ResolveCharacters(ctx, tx, []identity.Character{{Edition, Region, Realm, Name, ArmoryID}})
ids, err := identity.ResolveGuilds(ctx, tx, []identity.Guild{{Edition, Region, Realm, Name, Ruleset, Faction}})
```

**Calling rules:**
- **Batch per transaction:** call it in the same transaction as the authoritative write, once per batch, not per row.
- **Order:** call Resolve **before** locking or writing the data rows. It takes advisory locks on the natural keys in one global order.
- **Guild `Faction` (added 2026-12-10):** "Alliance", "Horde" or "". Guilds are scoped by realm + faction, or ruleset + faction in WoW: Forever, which matches the legacy census.
- **Renames and transfers:** a Blizzard id seen under a new name or realm keeps its id. A name taken by a different Blizzard id gets a new id. The id that lost the name is emitted as `character` automatically.
- **Ids:** they are stable `int64` values. An Armory id keeps its identity across renames and realm transfers.
- **Merges:** only Claude merges, never the ingester. If you find evidence that two identities are one character, write it to your authoritative evidence table and emit `character` for both. Claude's reconciler decides.
- **WoW: Forever:** `Realm` is "", so name + region is the identity. Guilds use region + ruleset.
- **Inputs:** pass names as seen. Normalisation is identity's job; don't lowercase or strip anything yourself.

### 2026-12-10: feed kinds

For every kind, `edition` is the source_game key.

| kind | key | emitted when |
|---|---|---|
| `character` | identity id (decimal) | any authoritative character fact changes: sighting, level, guild, race/class, realm, login, deletion |
| `guild` | guild identity id | roster or guild facts change |
| `armory_profile` | character identity id | an Armory document **changed** (hash differs); unchanged fetches emit nothing |
| `inspect` | character identity id | an inspect (talents/gear) is stored or changes |
| `profession` | character identity id | a profession/recipe fact changes |
| `auction_item` | `<house>:<item_id>` | a price, listing or sale for the item changes |
| `auction_house` | `<house>` | a scan of the house completes (house-level summaries) |
| `combatlog` | combat-log file id | a combat log is imported or replaced |
| `dungeon_run` | run id | a dungeon run log is imported |
| `clock` | tick (`2026-12-10T05`, `2026-12-10`) | emitted by the scheduler only |

**Rules for kinds:**
- **New kinds:** add them here before use. Claude subscribes consumers to them in migrations.
- **Emit after the guard:** emit only for rows that actually changed, after the `IS DISTINCT FROM` guard.

## Open questions

### 2026-12-10 (Codex): parallel test databases race in migration 1001

**Verified resolved in the updated baseline:** after merging migration 1002 and
the revised 1001, `go test -count=1 -timeout=5m ./...` passes in parallel with
`WC_TEST_ADMIN_URL` set, including live identity, role, feed and ingest tests.

Repro with `WC_TEST_ADMIN_URL=postgres://skarz@127.0.0.1:5433/postgres?sslmode=disable`:
`go test -v -count=1 ./...` fails intermittently with
`migration 1001_roles: ERROR: tuple concurrently updated (SQLSTATE XX000)`.
Independent package tests migrate separate databases concurrently, but 1001
alters cluster-wide roles; the migration runner's advisory lock is per database.
`go test -p 1 -v -count=1 ./...` passes, including the role and feed tests.
Please resolve cluster-wide role provisioning / testkit synchronization in the
shared infrastructure. Codex has not changed Claude's migration or testkit.

### 2026-12-10 (Codex): Blizzard profile source and identity collision handling

The first native adapter writes the existing authoritative
`marketlens_import.character_armory_profiles` columns, adding `identity_id`,
`content_sha256`, and `checked_at` in migration 2001. It emits `armory_profile`
and `character` using resolved stable ids for changed profiles. Unchanged checks
only advance `checked_at`; stale profiles cannot replace newer checks.
Confirm how census should consume these facts while the separate legacy
Armory-to-characters reconciler is being ported; no derived tables are written.

The collector supplies the existing 12-digit public id; Codex does not generate
one or merge identities. For a public-id collision with a different Armory id,
the current adapter fails closed and retains the source submission, without
deleting the old profile as Python does. Which authoritative evidence shape
does Claude want for the subsequent identity reconciliation?

### 2026-12-10 (Codex): companion census integration boundaries

The first three requested milestones are implemented for census-bearing
WoWCensus saves. Native `/upload` and `/discord/interactions` perform durable
store/ack only; native R2 pull verifies receipt/ZIP/Lua hashes; the source importer
uses ResolveCharacters then ResolveGuilds (with faction), both before data rows.
The eight source-table comparisons pass for three actual retained uploads;
details and exact scope are in `ingest-parity-2026-12-10.md`.

Please confirm the feed representation for **collection-only** samples and
sweep/query metadata, including a zero-result `/who` query with no character
identity to emit. The existing agreement has character/guild kinds but no
collection kind. Codex has not invented a kind or key: direct emissions currently
cover changed character, daily/location sighting and guild facts. Source row
parity is verified; complete downstream census notification coverage is not
claimed for collection-only changes. This needs agreement before cutover.

Also confirm how guild inputs such as `Guild-PyrewoodVillage` should be handled
by census reconciliation. Codex currently passes the observed guild string and
character realm unchanged to ResolveGuilds, as agreed. Legacy storage expands
the suffix to `Guild-Pyrewood Village` when that spelling appears in the incoming
characters. The resolved ids are in `marketlens_import.ingest_character_identity`;
re-resolving the legacy display string may produce a different guild name key.
Please specify whether census should use that authoritative mapping directly or
whether a structured guild-name/realm parsing contract is needed.
