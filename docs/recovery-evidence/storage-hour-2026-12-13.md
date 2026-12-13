# Go storage attribution for the first hourly interval

13 December 2026, 15:00:03 to 16:00:00 UTC. The production PC backup,
bulk Armory imports and identity changes overlapped. These 3,597 seconds
are unsuitable for a steady daily projection. All sizes use binary units.

| Filesystem | Used bytes | Used GiB | Available bytes | Available GiB | Margin to start guard |
|---|---:|---:|---:|---:|---:|
| Root | 59,465,428,992 | 55.3815 | 22,604,505,088 | 21.0521 | 9.0521 GiB |
| vol_pgdata | 20,902,690,816 | 19.4671 | 29,471,391,744 | 27.4474 | 22.4474 GiB |

Root used 2,798,194,688 additional bytes. Retained WAL grew 2,332,033,024
and live temporary files fell 8,396,800. The remaining change was 474,558,464
bytes (0.442 GiB) on root and 372,416,512 bytes (0.347 GiB) on the volume.
Allocation outside the catalog includes 35,131,392 bytes of spool growth,
2,179,072 of logs and 85,426,176 in the recovery directory. Some files may
be reused or released. Cumulative generation was 8.584 GiB WAL and
11.856 GiB of PostgreSQL temporary writes. Never add these to persistent
consumption. The shared deployment log records max_wal_size moving from
1 to 4 GB and checkpoint_timeout from 5 to 10 minutes at 15:16. That
changed how much WAL could remain locally. The PC backup used a temporary
streaming slot, now removed. The 20.50 GiB generation is on the PC.

## Where PostgreSQL grew

Net tracked user relations grew 659,734,528 bytes. These ownership groups
describe where bytes landed. Shared tables cannot identify the writer.

| Ownership | Root MiB | Volume MiB | Net MiB |
|---|---:|---:|---:|
| operations | -4.617 | 275.430 | 270.813 |
| census | 238.758 | 1.398 | 240.156 |
| reconciliation/bootstrap | 0.016 | 60.523 | 60.539 |
| armory | 12.633 | 9.930 | 22.563 |
| identity/shared | 22.313 | 0.000 | 22.313 |
| other/shared | 4.906 | 7.883 | 12.789 |
| auction | 0.000 | 0.000 | 0.000 |
| rolling/mixed | 0.000 | 0.000 | 0.000 |

Top 20 positive allocation changes by physical object, including indexes
and TOAST. OIDs are compared across the same two complete snapshots.

| Object | Type | Filesystem | Bytes | MiB |
|---|---|---|---:|---:|
| marketlens_import.character_pull_receipts_pkey | index | volume | 246571008 | 235.148 |
| marketlens_import.character_observations_pkey | index | root | 38682624 | 36.891 |
| marketlens_import.character_pull_receipts | heap | volume | 35749888 | 34.094 |
| marketlens_import.characters_guild_activity_lookup | index | root | 32759808 | 31.242 |
| wc.binding_review_pkey | index | volume | 30359552 | 28.953 |
| wc.binding_review | heap | volume | 24633344 | 23.492 |
| wc.census_member_s | heap | root | 20963328 | 19.992 |
| marketlens_import.characters_character_key | index | root | 14704640 | 14.023 |
| wc.census_seen_pkey | index | root | 13484032 | 12.859 |
| marketlens_import.idx_characters_game_seen | index | root | 12845056 | 12.250 |
| marketlens_import.character_armory_profiles_freshness | index | root | 11591680 | 11.055 |
| wc.census_realm_member_s | heap | root | 11321344 | 10.797 |
| wc.census_member_s_game | index | root | 9437184 | 9.000 |
| wc.armory_spec_member | heap | root | 8429568 | 8.039 |
| wc.activity_day_pkey | index | root | 8060928 | 7.688 |
| marketlens_import.characters_source_name_lookup | index | root | 7995392 | 7.625 |
| marketlens_import.characters_pkey | index | root | 7503872 | 7.156 |
| pg_toast.pg_toast_5657685 | toast | volume | 7331840 | 6.992 |
| wc.census_member_s_pkey | index | root | 7323648 | 6.984 |
| wc.census_member_s_seen | index | root | 7258112 | 6.922 |

* Character pull receipts grew 288,022,528 bytes over 253,624 inserts.
  246,571,008 bytes were the primary key. This burst of index allocation
  cannot be equated to duplicates or reclaimable bloat. Track reuse across
  retention cycles. The TOAST entry above belongs to ingest_armory_documents.
* The historical cursor was unchanged. Change processing examined 268,290
  tickets and bound 7,757. Review storage grew 62,267,392 bytes. A backlog of
  7,333,915 planned historical examinations excludes held slices. No rolling
  bootstrap allocation occurred. The older total-based commissioning
  denominator at 15:00 was superseded. Do not difference the two estimates.
* The bulk character import also updated census data. Observations grew
  38,682,624 bytes with 131,735 inserts and 1,218 updates. The prior one-time
  count at 14:28:41 found 10,425,053 sightings in 9,247,097 character-days.
  The 3,474,399,232 bytes then allocated average 31.78 MiB per 100,000
  sightings including indexes, excluding downstream serving and identity
  storage. The sampler never scans sightings. No auction storage growth
  was observed. One hourly Armory job reported 732 rows.
* Six auction and 16 submission attempts deferred to feed guards. Both
  recovered. At 15:58 all 103 companion imports in the previous 24 hours
  had acknowledgments. No unsent acknowledgments remained. Three roster
  timeouts occurred in the preceding hour. The job subsequently succeeded.
* All four retention jobs had successful latest runs. The receipt retention
  horizon has not elapsed. A single burst cannot establish daily retention
  balance, bloat, duplicate bytes or sustainable runway. At the earlier
  quieter scenario of 2.86 and 0.48 GiB/day the margins would last about
  3.2 and 46.8 days respectively. This is a sensitivity check only.
  Recompute with the installed report after three complete settled days.
  The old 9 GiB/day projection included migration and transient allocation.
