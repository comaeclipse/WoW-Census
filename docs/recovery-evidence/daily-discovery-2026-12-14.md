# First PC discovery publication

The [daily procedure and definition](../../tools/go-recovery/DISCOVERY.md)
are independent of the live census, activity windows and identity review.
Go production received one tuple with the source timestamp and eight
counts. The PC read the December 11 PHP reference from the recovered
database and matched all eight [retained values](discovery-2026-12-13.md).
It then ran the source union on the December 13 backup. These are two
different source snapshots. This comparison cannot attribute every change
to a new character or reconstruct overwritten roster history.

| Edition | Dec 11 PHP | Dec 13 PC | Difference |
|---|---:|---:|---:|
| Retail | 17,076,059 | 17,077,464 | +1,405 |
| Classic progression | 1,417,804 | 1,417,804 | 0 |
| Forever | 5,973,704 | 6,040,151 | +66,447 |
| MoP Classic | 416,382 | 417,124 | +742 |
| Classic Era | 123,167 | 123,167 | 0 |
| Classic beta | 179,921 | 179,921 | 0 |
| Hardcore | 41,924 | 41,924 | 0 |
| Season of Discovery | 16,974 | 16,974 | 0 |
| **Total** | **25,245,935** | **25,314,529** | **+68,594** |

Generation 20261213T145717Z passed the six archive hashes, independent
receipt, PG16 manifest and WAL checks. Private recovery reached
23E/5650D670 at 05:01:23 UTC on December 14. The final transaction
before that WAL boundary committed December 13 at 15:51:22 UTC.
The PC query ran from 05:01:32 to about 05:12:30 UTC, with 1.61 GiB of
temporary files observed locally in one sample. The private cluster shut
down at 05:12:31 and the disposable copy was released. The original
generation was unchanged. This was a supervised commissioning run.
Windows scheduled execution remains to be observed.

Synthetic PG16 checks cover overlapping roster and non-roster evidence,
regional and realm splits, Forever surname normalization, distinct editions,
future evidence, invalid keys, atomicity, replay, rollback and invalidation.
Python checks include incomplete input, receipt mismatch and failed restore.
Web tests cover total, date, counts, incomplete edition sets and independent
live statistics. Web, store and database packages passed.

## Release and rollback

At 05:13 UTC, the PC published all eight values together through migration
2068. The wc_web view matched the aggregate. Both skin:home and the root
edge queue were observed and then drained. The existing capacity timer
successfully checked the discovery timestamp. Alert severity was zero.

Standby attempts at 05:13 returned an auction cold-cache 503 and then
an invalidation deadline respectively. Neither took traffic. Job
20261214-051504-daily-discovery-web waited for warmup, passed checks,
switched via standby and verified the new primary and original nginx
configuration. The public HTTP 200 MISS and HIT both included the source
date and total. The eight HIT rows summed to 25,314,529. The origin showed
8,839,049 tracked and 1,259,322 recently observed on separate live tiles.

Use the same guarded deployment procedure if rollback is necessary. Verify
the release has not advanced first. Rollback files are under
/var/lib/wowcensus-maintenance/architecture-recovery/discovery-20261214.
The prior web-before SHA-256 is
2b9dfcfc4198e99dbb8e59c38943f11eab67d79d4cc415be9e105be006333389.
Preserve the existing aggregate and migration ledger. The prior sampler
is sample.before. Keep disk, backup and ingestion guards in force.
