-- Production-only part of the server-wide PostgreSQL budget (checklist item 4).
-- Run by install-pg-budget.py as postgres, after migration 1037, in one
-- transaction. The exact rollback is generated from the recorded before-state.
--
-- Connection budget on the PG 16 cluster (max_connections 100, 3 superuser-reserved):
--
--   login role     service                         pool  CONNECTION LIMIT
--   go_replica     wowcensus web (data pool)         4     6   (+ 1 measurement probe)
--   wc_ingest      wcingest 4, wcspool 1, batch 1    6     8
--   wc_worker_su   wcworker main pool                4     8   (+ 2 heavy-slot + 1 bootstrap lock connections)
--   wc_maint_su    wcworker maintenance pool         3     5
--   wowcensus      operator MCP (read-only)          -     5
--   postgres       operators, wcalert                -     unlimited (superuser)
--   sum of limits                                          32  of 100
--
-- wc_worker_su / wc_maint_su: the worker's jobs still need the object owner's
-- rights (REINDEX, VACUUM, cancelling runaway queries, legacy DDL), so these
-- login roles take on postgres with SET ROLE at login (role setting). They are
-- not superusers themselves, so CONNECTION LIMIT binds them; their timeouts
-- come from their own role settings. Privileges are unchanged from today,
-- when the worker logs in as postgres.

CREATE ROLE wc_worker_su LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT 8;
CREATE ROLE wc_maint_su  LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT 5;
GRANT postgres TO wc_worker_su, wc_maint_su;
ALTER ROLE wc_worker_su SET role = 'postgres';
ALTER ROLE wc_maint_su  SET role = 'postgres';

-- Worker: longest legacy statement today is ~6 min (serve_pack_pages); rule 5:
-- lock_timeout 2 s < ingest 5 s. temp_file_limit unchanged from the cluster's 6GB.
ALTER ROLE wc_worker_su SET statement_timeout = '10min';
ALTER ROLE wc_worker_su SET lock_timeout = '2s';
ALTER ROLE wc_worker_su SET idle_in_transaction_session_timeout = '60s';
ALTER ROLE wc_worker_su SET temp_file_limit = '6GB';
ALTER ROLE wc_worker_su SET application_name = 'wcworker';

ALTER ROLE wc_maint_su SET statement_timeout = '30min';
ALTER ROLE wc_maint_su SET lock_timeout = '5s';
ALTER ROLE wc_maint_su SET idle_in_transaction_session_timeout = '60s';
ALTER ROLE wc_maint_su SET temp_file_limit = '6GB';
ALTER ROLE wc_maint_su SET application_name = 'wcworker';

-- Web: the code already sets 10 s / 500 ms / 10 s per connection; the role
-- makes them the floor for anything else logging in as go_replica. Temp is 1GB,
-- not 256MB: public pages spill up to ~800 MB per file today (item 5.1).
ALTER ROLE go_replica CONNECTION LIMIT 6;
ALTER ROLE go_replica SET statement_timeout = '10s';
ALTER ROLE go_replica SET lock_timeout = '500ms';
ALTER ROLE go_replica SET idle_in_transaction_session_timeout = '10s';
ALTER ROLE go_replica SET temp_file_limit = '1GB';

ALTER ROLE wowcensus CONNECTION LIMIT 5;
