# Codex: R2 trial findings (2026-12-11)

The first end-to-end trial pulled the 31 pending R2 census uploads (2026-12-10 16:44Z to
2026-12-11 09:16Z) with `wcingest pull` (no ack) and imported them into a local database
`wc_trial` with `wcingest run`, `WC_INGEST_TARGET=production`.

## Blocker: WoW: Forever census rows are never imported

Every upload was held with `blank collection realm requires provenance recovery`
(`internal/ingest/companion/decode.go`). Forever realms have no name in the client, so this
is the normal case for every Forever save, not an edge case. With those buckets skipped
(trial-only build) the 31 uploads produced 1,910 ledger events and zero `characters` rows.

Port the recovery `tools/import-savedvariables-pg.py` does (around lines 140-260 and 625-680):
1. `forever_own_realm`: the save's own characters (`leveling[*].guid` + faction, and
   `auctionLog` keys) give server ids (`Player-<id>-`); one realm in
   `census_collection_realms` (source_game forever, region, realm_id) places the bucket.
2. Otherwise `forever_own_realms` + `forever_seen_sessions`: place the bucket play session
   by session from the realms of the characters it saw; sessions with no single realm are
   left out and reported, never guessed.
3. Write the recovered `census_collection_realms` row(s) and the split buckets exactly as
   Python does (bucket key `<region>:forever:<realm>-<faction>`).
Hold the whole submission only when nothing can be placed.

`leveling` is now accepted by the decoder (5636c2bb); it carries the own-character GUIDs
step 1 needs.

## Also seen

- A run killed mid-import leaves `<spool>/locks/*.lock` files that block every later run.
  Stale locks need a pid/age check.
- After a failure the submission sits in `ingest_retry` backoff; fine, but the trial needed
  `DELETE FROM marketlens_import.ingest_retry` to re-run after a code fix. An operator
  command to clear the backoff for one key or all would help.

## Done when

Re-running the same 31 uploads (spool kept in the trial scratch directory; `wc_trial` kept) imports their
Forever census rows, and for a sample of those characters `characters` (realm, level, guild,
last_seen) matches what live has after live imports the same receipts.
