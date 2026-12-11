# Statistic corrections

Each entry below is a place where the Go-native result intentionally differs from the legacy PHP result on the same data. Each one is measured by a parity run and agreed by Claude, the census owner, before it ships (ARCHITECTURE.md §8).

## 1. One character under two legacy keys is counted once

**Legacy:** `census_characters_live_sql()` ranks rows per `(source_game, canonical collection, character_key)`, using `character_key` as written by whichever tool wrote it. When an old region-less collection is aliased to a region-labelled one (`census_aliases`), the same character can be in both with keys that differ only in letter case or normalization. For example:

- `sod:wildgrowth:Ÿacob` under `realm:Wild Growth-Alliance`;
- `sod:wildgrowth:ÿacob` under `realm:us:sod:Wild Growth-Alliance`.

Both rows rank `rn = 1`, so the character is counted twice in combos, guilds, zones and race windows.

**Go:** `wc.census_member` ranks rows per `(edition, partition, identity)`. The identity comes from `wc.name_key` (lower-cased and trimmed, accents kept) and `wc.realm_key`, so both rows resolve to one identity and the newest row counts once. Ties are broken the same way as before: `last_seen DESC, game COLLATE "C"`.

**Measured** by `TestParityWithLegacySnapshot` on `marketlens_local`:

| Editions | Legacy rows counted once with another key | Other differences |
|---|---|---|
| Season of Discovery, Hardcore (50,649 characters) | 1 | 0 |
| Season of Discovery, Hardcore, Mists of Pandaria Classic, Classic Era, TBC Anniversary, Classic beta (588,562 characters) | 1 | 0 |

Every other legacy `rn = 1` row is a member with identical columns. Every member is a legacy `rn = 1` row.

On those 588,562 characters the combo and guild counts equal the legacy definition computed on the source, apart from that one character: 2,360 combo rows and 29,592 guild rows. The bridge and census replayed them from an empty feed in 3 min 13 s.
