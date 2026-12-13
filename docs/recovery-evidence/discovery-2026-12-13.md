# Why the character totals differ

Direct origin checks on December 13, 2026 showed 25,245,935 on the former PHP homepage and 8,785,452 on Go. The old counter was calculated December 11 at 12:23 UTC. The current difference is 16,460,483. The remembered earlier figure of about 21 million was not independently verified.

| Edition | PHP tracked | PHP census baseline | Go tracked | Old roster entries | Go roster entries |
|---|---:|---:|---:|---:|---:|
| Retail | 17,076,059 | 2,184,408 | 2,184,683 | 16,976,379 | 16,976,379 |
| Classic progression | 1,417,804 | 158,897 | 157,312 | 1,274,704 | 1,274,704 |
| Forever | 5,973,704 | 5,698,593 | 5,764,811 | 531,214 | 548,913 |
| MoP Classic | 416,382 | 316,505 | 334,242 | 257,612 | 273,182 |
| Classic | 123,167 | 118,425 | 117,614 | 44,459 | 44,459 |
| Classic beta | 179,921 | 179,921 | 170,749 | 0 | 0 |
| Hardcore | 41,924 | 40,014 | 39,954 | 9,765 | 9,765 |
| Season of Discovery | 16,974 | 16,149 | 16,087 | 6,552 | 6,552 |
| Total | 25,245,935 | 8,712,912 | 8,785,452 | 19,100,685 | 19,133,954 |

## What the counters measure

The PHP stats all have timestamp 2026-12-11 12:23:00.822703 UTC. Preserve
the eight tracked values above as a dated **discovered character** series.
These are edition-scoped historical name keys, not verified unique people.
The counter included 16,533,023 net overlay keys above the base histogram.
Retail alone accounts for 14,891,376 of the PHP to Go difference. Identical
Retail and Classic progression roster lengths do not prove identical rows.

In tools/home-observations-pg.sql, group by source_game and UUID. The UUID
is the MD5 of region, a tab, normalized realm, a tab and normalized name.
Realm uses lowercase alphanumeric characters only, blank for Forever.
Names are trimmed, whitespace runs collapse to one space and case folds
to lowercase. Guild keys prefer realm slug to name, Forever prefers
name_search to the combined name and surname. Exclude empty region or
name and nonpositive or future evidence times. Group the overlay once,
subtract matching baseline entries and add the merged observation masks.
Repeated guild entries, discoveries and leaderboard days contribute once
per key. Mere listings set no activity bits. Transfers, renames and name
reuse make this distinct from a canonical identity across time.

On Go the legacy guild projection was empty for Retail and Classic progression.
Those two editions had 16,998,620 and 1,271,668 legacy guild observations
respectively on PHP. Native guild evidence covered only Forever and MoP
in this check. The legacy leaderboard relation on both hosts estimates
160,521 rows. Go also estimates 682,721 Blizzard and 1,083 Raider.IO
discovery rows. All overlap other sources. Go activity_identity and
activity_tracked agreed with home_activity_stats at inspection. These
include native API evidence. Do not relabel them as census-only.

Keep **census characters** as distinct canonical survivors with qualifying
census evidence per edition, independent of collection membership.
Raw characters were 11,312,705 on PHP and 11,421,585 on Go. Raw rows
do not establish a unique survivor count. Keep **recently observed**
as distinct qualifying identities in a named time interval with real
activity evidence. Exclude roster fetch and discovery times. Never sum
collection counts to produce an edition total.

## Costs before changing the homepage

* The frozen historical series requires eight integers, labels and a
  timestamp, under 1 KiB of payload, no new database writes or replay.
  Display it separately with the date. Adding new counts to the snapshot
  would double count returning characters. No live total change made.
* The former guild projection with indexes occupied 2,453,250,048 bytes
  for an estimated 19,037,860 rows. At that density 16,533,023 additional
  keys would cost about 1.98 GiB. The current Go activity relation with
  indexes uses 920,035,328 bytes for an estimated 8,615,891 rows, about
  1.64 GiB at that same additional key count. These are alternative
  sizing examples. Neither includes WAL, joins, spill or source history.
* A read-only former-host probe of 96 Retail guilds expanded 40,746
  member entries and sorted legacy keys in 488 ms with 22,120 KiB
  external sort space. Linear scaling to 19.13 million listings alone
  gives roughly four minutes and 9.9 GiB cumulative sort volume under
  those conditions. This is a sample, not a runtime or peak estimate
  for a full reconciliation. Avoid that sort in production.
* For a live discovered series, a scalar has no membership evidence.
  A stable version of the historical key set plus anti-joins on new
  keys would be required for exact legacy semantics. Reuse durable
  evidence on ordinary refresh, keep the dated series separate and
  avoid a global replay. Never treat missing historical rows as zero.
