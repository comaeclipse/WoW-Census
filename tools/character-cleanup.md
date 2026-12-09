# Forever cleanup review

Cleanup is a review workflow. It does not delete, archive, hide, or change public
character totals. The policy is `forever-cleanup-v1` and initially covers Forever.
Archives and permanent deletion remain a later operation after reviewing eligible
records; no automatic archive/delete command is installed.

## Evidence and eligibility

SQLite `cleanup_evidence` retains compact character metadata: highest observed
level, first/latest actual level-1 observation, latest activity, latest successful
profile check, known character IDs, and up to 64 distinct dates with profile 404s.
Duplicate checks on one UTC date and receipt replays count once. Out-of-order
records merge without erasing newer successes or higher recorded levels.

- Repeated 404: at least three distinct failure dates spanning 30 days, all newer
  than the latest successful profile or sighting. A prior successful profile is
  mandatory, because API visibility limits can also return 404. The identity must
  have a resolved region and no conflicting character IDs.
- Level 1: highest recorded level remains 1; real retained observations span at
  least 30 days; latest known activity is at least 90 days old. Unknown activity
  dates do not qualify. Resolved census identity can supply the identity evidence;
  an unavailable low-level API profile does not prove the character was deleted.
- A successful profile clears earlier 404 evidence. A higher observed level or
  recent activity disqualifies a level-1 record. Conflicting character IDs put the
  identity on hold for review.

"Highest recorded" means retained evidence, not proof that a character has never
been higher in an unobserved period. Before archiving, recheck all retained live
census/profile history, identity/renames, recent sightings, and regional API
health. A candidate report is not permission to delete records. Source
observations and import receipts must remain intact.

Existing inventory contributes only retained timestamps, not an invented history
of repeated failures or a first sighting. Legacy retry schedules identify watch
records but never count as confirmed 404s. Non-404 errors (including auth, 429,
5xx, and name mismatches) cannot create missing-character confirmations.

## Commands

Generate the JSONL review and stage changed evidence through the usual outbox:

```powershell
python -B tools/character-workspace.py cleanup-review --stage
```

The default report is alongside `characters.sqlite` as `cleanup-review.jsonl`.
Each line includes identity, state, reason, holds, and supporting evidence.
Repeating staging without changed evidence does not create another outbox item.
The local report is a snapshot of the local inventory; the production review view
is authoritative when other live importers have newer data. The initial live
review snapshot is saved alongside it as `cleanup-review-live.jsonl`.
The metadata-only push can run while the normal character collector is active:

```powershell
python -B tools/push-character-bundle.py --source forever --cleanup-only
```

It transfers only cleanup metadata, with the same compressed bundle, atomic
receipt, and local acknowledgement checks. It does not run Armory reconciliation
or publish the site. Normal pushes also carry cleanup evidence with profiles.
Response hashes stay unchanged when enriching previously saved responses with
transport-side evidence. Previously committed receipts can receive idempotent
evidence updates without reapplying profiles.

A targeted low-priority verification collection uses the normal per-edition lock
and must wait for an active Forever collector to finish:

```powershell
python -B tools/character-workspace.py fetch --source forever --cleanup-verification --seconds 120 --limit 250 --workers 2 --rate 1
python -B tools/push-character-bundle.py --source forever
```

It includes level-1 and latest-404 identities, bypasses the normal level-10 floor,
and respects existing retry dates. Future Forever burst runners automatically add
this bounded verification step before their one production push; disable it with
`--cleanup-verification-seconds 0`. Already-running collectors finish normally;
the push backfills their response evidence before uploading.

## Production setup and review

Apply `character-cleanup-pg.sql` once as the schema owner before using the updated
importer. It creates only the evidence table, policy function, and review view.
The live policy reevaluates age thresholds at query time and consults the current
production profile and retained snapshot levels, so another importer's newer
success/progression or a historical higher level overrides stale local evidence.
Lightweight triggers update existing watch records when
production profiles or census levels/sightings change. They do not create extra
watch records for unrelated characters:

```sql
SELECT region,name,decision,evidence
FROM marketlens_import.character_cleanup_review
WHERE decision->>'state' = 'eligible';
```

Tests:

```powershell
python -B tools/test-character-cleanup.py
python -B tools/test-character-workspace.py
python -B tools/test-character-burst-chain.py
```

The integration suite uses a disposable PostgreSQL database to check policy
parity with SQLite/Python, metadata-only bundles, receipt replay, and preservation
of character/profile records.
