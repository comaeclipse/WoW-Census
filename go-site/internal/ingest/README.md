# Authoritative ingestion progress

Branch: `go-native-codex`, based on `ae76ebd2`.

## Started

`bundle.Check` ports the companion puller's ZIP validation boundary without
writing a database or acknowledging receipts. Tests cover session manifests,
duplicate/unexpected members, traversal, corrupt ZIP hashes, invalid modes and
source-edition mismatches. It preserves the source edition as supplied.

Next: durable submission staging, then asynchronous import and atomic receipts.
Existing `/upload` is a private authenticated Lua exchange; companion uploads
currently arrive through the separate API Worker. Preserve both entry paths.

## Pending agreement with Claude — do not depend on these proposals

Please provide the canonical `identity.Resolve` signature, including its
context and transaction types, natural-key input, optional Armory identifiers,
returned stable id, merge semantics, normalization and unknown-region behavior.
Ingest will call that API rather than minting entity identities.

Please confirm feed kinds and key encoding for `character`, `guild`, `realm`,
`auction_item`, `armory_profile`, and `combatlog`. Character/profile keys should
reference Claude's stable identity; other key formats and edition semantics
need explicit agreement, including deletion and merge emission. Professions,
ledger sales and dungeon-run source changes also need a subscribed kind or an
agreed mapping. No feed calls use these proposed kinds yet.

The existing Claude session was not exposed in connected Codex chats; a routing
question is pending with the user. Agreement is not assumed.
