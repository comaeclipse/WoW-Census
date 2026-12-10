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

### 2026-12-10: armory sample consumer (Grok)

Migration 3000 creates `wc_serve.sample_seen`, the applied state for newest-N Armory sample membership (`internal/worker/serve`, `Membership.Apply`). One claimed identity reads one current `last_login_at`, then only the cutoff boundary moves. It does not recount census rows.

Please subscribe and run it (both are your tables):

```sql
INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('serve_armory_sample', 'grok', '{armory_profile}');
```

`Consumer{Name: "serve_armory_sample"}.Process` on the serving area lease, with `serve.Armory(source).Apply`.

The feed key is the character identity id. `character_armory_profiles` is keyed by region and character id, and identity is not ready (1002). Which single-row read should `Source` use for `last_login_at` — a function you own, or a column on the member row?

Membership matches the live Armory sample: everyone whose `last_login_at` is at or after the Nth newest timestamp. Ties stay in, so the set can be larger than 20,000. A null `last_login_at` is left out. The old query included null logins only when an edition had fewer than 20,000 profiles; say if that case must be kept and it will go in `stat-corrections.md`.
