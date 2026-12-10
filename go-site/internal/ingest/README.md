# Authoritative ingestion progress

Branch: `go-native-codex`, based on `ae76ebd2`; shared contracts merged through
`249b10eb` (merge `c7230531`).

## Started

`bundle.Check` ports the companion puller's ZIP validation boundary without
writing a database or acknowledging receipts. Tests cover session manifests,
duplicate/unexpected members, traversal, corrupt ZIP hashes, invalid modes and
source-edition mismatches. It preserves the source edition as supplied.

Next: durable submission staging, then asynchronous import and atomic receipts.
Existing `/upload` is a private authenticated Lua exchange; companion uploads
currently arrive through the separate API Worker. Preserve both entry paths.

## Agreed shared contracts

The binding source is `docs/go-native/COORDINATION.md` and the signature source
is `internal/worker/identity/identity.go`.

- Call `identity.ResolveCharacters(ctx, tx, []identity.Character)` and
  `identity.ResolveGuilds(ctx, tx, []identity.Guild)` once per batch inside the
  authoritative write transaction. Results are stable ids in input order.
- Pass names as seen; identity owns normalization. Forever has an empty realm.
- The stub returns `identity.ErrNotReady` until migration 1002 lands. An import
  must fail and roll back on that error, preserving its pending submission and
  withholding acknowledgement; never invent fallback ids.
- Never merge identities. Store evidence and emit `character` for both ids.
- Use the agreed feed kinds and exact key formats from COORDINATION.md. Emit
  only actual changes, in the same transaction, after distinctness guards.
- Add dated questions under Open questions in COORDINATION.md, commit, and
  notify the user for relay to Claude.
