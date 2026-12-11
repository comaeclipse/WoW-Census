# R2 ingest parity — 2026-12-11

Status: **not yet executed**.

The supplied spool is read-only and contains 31 completed uploads plus lock/pending
bookkeeping files. This branch has not written `marketlens_local`, and no parity
database has been created yet. The required comparison remains:

1. clone a fixture into two PostgreSQL 18 databases on `127.0.0.1:5433`;
2. import the same 31 source bytes with `wcingest` and the Python local importer;
3. compare every table touched by either importer row-by-row, including typed Armory
   tables, source/receipt ledgers, feed rows and collection/activity facts.

There are currently no claimed differences and no explained differences: the result
is pending execution rather than zero-difference parity.
