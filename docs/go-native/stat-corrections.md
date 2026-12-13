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

## 2. The realm list and seen activity count only the edition's own rows

**Legacy:** the census rollups count a row only when its collection is in `datasets` for the row's own edition (`d.game = c.game AND d.source_game = c.source_game`). Two other queries join on the collection alone (`d.game = c.game WHERE d.source_game = ?`):
- `realm_explorer_rows_live_sql()`, the realm list;
- `seen_sightings_live_sql()`, seen activity.

So rows of another edition that sit in a collection count there. On the local snapshot, 5,742 Mists of Pandaria Classic rows sit in Classic Era, Hardcore and Season of Discovery collections. The realm list and seen activity count them as characters of those editions; the census combos never did.

**Go:** every census statistic uses the census rule, a row of its own edition in a `datasets` collection of that edition. A Mists of Pandaria Classic character no longer appears in another edition's realm list or seen counts.

**Measured** (`TestParityWithLegacySnapshot`): with the legacy queries given the census rule, Season of Discovery and Hardcore match as follows; the remaining differences are correction 1's merged character.

| Output | Differences |
|---|---|
| Realm rows (characters, week, day) | 1 of 51,339 |
| Seen spans | 3 of 145,173 |
| Seen per day | 0 of 14,350 |

There, 2,649 rows are of another edition.

## 3. Realm-list regions in old collections

`realm_explorer_rows()` gives a row of an old region-less collection no region (NULL), then `realm_explorer_from_rows()` borrows the region of the collection's alias. The Go realm rows store the region directly: `collection_region_at(game, last_seen)`, else the character identity's region, which comes from the alias. The realm list shows the same region either way.

One limit: the Retail and Mists of Pandaria Classic fallbacks (verified collection regions and connected-realm home regions) are not ported. Those two editions need the comparison before cutover.

## 4. Homepage activity counts census identities

**Legacy:** `refresh_homepage_observations()` keyed a character by `md5(region, realm, name)`, with an `unresolved:<game>` region for unknown regions. It rebuilt a ~9M-row baseline every UTC day.

**Go:** activity is keyed by the census identity (`wc.character_identity`), and each source records its stamps when it arrives.

- Characters already merged as one identity (correction 1) count once.
- A row with no resolvable region is still counted, under its identity.
- The windows are unchanged and exact: (now−168h, now] and (now−336h, now−168h], plus 14 UTC days for the chart.
- `TestActivityWindowsMatchBruteForce` checks this against a brute-force count.

**Not yet comparable:** only the census sources are recorded so far. The Armory, roster, discovery, /who, ClassicPlus, TW and seller sources wait on Codex's importers (COORDINATION.md), so homepage numbers stay low until then.

## 5. Realm winner is the newest row with a realm

This is not a change from legacy. It is recorded because the first Go version differed.

- Census membership picks an identity's newest row, which can have an empty realm.
- The realm list ranks only rows that have a realm, so it can pick an older row with a realm.
- Go follows the realm list.
- Parity found 2 Mists of Pandaria Classic characters where the two rules disagree; the Go version now matches exactly.

## 6. Realm-list week and day windows

This is not a change from legacy, apart from correction 2. It is recorded because the first Go version differed.

**Legacy:** `realm_explorer_rows()` counts "last week" and "last day" back from the newest `last_seen` of any row in the raw collection.

**First Go version:** it took that newest stamp from census members only. That misses a collection whose newest row belongs to a character counted in another, aliased collection. On the local snapshot Westfall-Alliance read 45 hours early, and 403 of 602,224 realm-list numbers differed (Classic Era).

**Go now** (migration 1010):
- `wc.census_game_latest` keeps each collection's newest row, over the edition's own rows. Under correction 2, legacy also counted other editions' rows in that maximum.
- The census consumer keeps it up to date.
- When the newest row moves back, is deleted or leaves the edition, that one collection is recounted.

## 7. Auction gap-fill uses the page's item name

**Public pages** keep the previous name rule until publication. `wc_serve.item_name` stores the same winner the profession pages computed with `DISTINCT ON (item_id) ORDER BY game COLLATE "C", captured_at DESC`, ignoring empty names and names like `item:%`. When game and capture time still tie, the lower name, crafter, item source, then category wins, in byte order. The snapshot primary key already makes that tie impossible for two stored rows. The merge uses it so a batch does not depend on input order.

**Importer gap-fill** keeps its previous newest-`captured_at` lookup until the same publication. After publication it reads the dictionary, so a new snapshot with no name of its own copies the name the site shows. A name the API sent is still stored as sent. Unknown items stay `item:<id>`.

**A newer winning capture is stored immediately.** An earlier draft skipped dictionary writes when the name was unchanged and the capture was less than six hours newer. That dropped the timestamp. A later, older correction could then replace the newer observation. The six-hour skip is not in the migration. A duplicate snapshot still does not write, and a losing observation still does not write.

**Retention differs from a live re-read, on purpose.** The old page and importer queries read whatever snapshot rows still existed. Deleting or aging out the winning row made the name change to the next remaining row, or disappear. `wc_serve.item_name` keeps the winning name after those rows are deleted. Recomputing it would scan history again, which is the cost this dictionary removes. A later real observation still replaces the kept name when it wins precedence. Approved 2026-12-12. It takes effect only at publication. Until then the old queries still follow snapshot retention.
