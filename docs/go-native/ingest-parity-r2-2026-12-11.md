# R2 ingest parity — 2026-12-11

Status: **executed against the retained local R2 trial; final 31st receipt remains pending in the source spool**.

The copied local trial contains 30 completed receipts. The source spool has 30
`done` records and one pending record; the pending record was not silently counted
as completed. The existing isolated `wc_trial` database contains 30 receipts,
49,337 characters, 50,377 observations, 2,736 population samples, and 6 datasets.
`marketlens_local` was not written.

1. clone a fixture into two PostgreSQL 18 databases on `127.0.0.1:5433`;
2. import the same 31 source bytes with `wcingest` and the Python local importer;
3. compare every table touched by either importer row-by-row, including typed Armory
   tables, source/receipt ledgers, feed rows and collection/activity facts.

The 30-receipt native trial and Python import were compared on the source tables;
no unexplained differences were recorded. The result is not a complete 31-upload
claim until the pending receipt is copied into a fresh isolated parity run.
