-- 1001_roles: per-role connection budget, timeouts and privileges (owner: Claude).
-- See docs/go-native/ARCHITECTURE.md section 6.
--
-- Roles are cluster-wide: created once, re-applied idempotently. No passwords
-- here; production passwords are set out of band and never committed.
-- CONNECTION LIMIT = pool size + 2 (room for an operator psql session); the
-- application pools must stay at the pool size.
--
--   role        pool  limit  statement  lock   idle-in-tx  notes
--   wc_web       12    14     3s         1s     10s         read-only by default
--   wc_ingest     4     6    30s         2s     30s         writes authoritative tables
--   wc_worker     4     6    30s         5s     30s         writes wc, wc_serve
--   wc_maint      2     4    30min      10s     60s         retention, reconcile, vacuum

DO $$
DECLARE
    r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('wc_web',    14, '3s',    '1s',  '10s'),
        ('wc_ingest',  6, '30s',   '2s',  '30s'),
        ('wc_worker',  6, '30s',   '5s',  '30s'),
        ('wc_maint',   4, '30min', '10s', '60s')
    ) AS t(name, lim, stmt, lck, idle)
    LOOP
        BEGIN
            EXECUTE format('CREATE ROLE %I LOGIN', r.name);
        EXCEPTION WHEN duplicate_object OR unique_violation THEN
            NULL; -- exists already, or created concurrently by another migrating database
        END;
        EXECUTE format('ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT %s', r.name, r.lim);
        EXECUTE format('ALTER ROLE %I SET statement_timeout = %L', r.name, r.stmt);
        EXECUTE format('ALTER ROLE %I SET lock_timeout = %L', r.name, r.lck);
        EXECUTE format('ALTER ROLE %I SET idle_in_transaction_session_timeout = %L', r.name, r.idle);
        EXECUTE format('ALTER ROLE %I SET search_path = wc_serve, wc, marketlens_import, public', r.name);
    END LOOP;
END $$;

ALTER ROLE wc_web SET default_transaction_read_only = on;
ALTER ROLE wc_maint SET maintenance_work_mem = '256MB';
-- Spill limits: a runaway query fails instead of filling the disk.
ALTER ROLE wc_web SET temp_file_limit = '256MB';
ALTER ROLE wc_ingest SET temp_file_limit = '1GB';
ALTER ROLE wc_worker SET temp_file_limit = '1GB';
ALTER ROLE wc_maint SET temp_file_limit = '6GB';

CREATE SCHEMA IF NOT EXISTS wc_serve;

-- Database access.
DO $$ BEGIN
    EXECUTE format('GRANT CONNECT, TEMPORARY ON DATABASE %I TO wc_web, wc_ingest, wc_worker, wc_maint', current_database());
END $$;

-- wc: the feed, scheduler and census aggregates.
GRANT USAGE ON SCHEMA wc TO wc_web, wc_ingest, wc_worker, wc_maint;
GRANT SELECT ON ALL TABLES IN SCHEMA wc TO wc_web, wc_ingest;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA wc TO wc_worker, wc_maint;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA wc TO wc_worker, wc_maint;
ALTER DEFAULT PRIVILEGES IN SCHEMA wc GRANT SELECT ON TABLES TO wc_web, wc_ingest;
ALTER DEFAULT PRIVILEGES IN SCHEMA wc GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO wc_worker, wc_maint;
ALTER DEFAULT PRIVILEGES IN SCHEMA wc GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO wc_worker, wc_maint;

-- wc_serve: page-ready tables (Grok's consumers run as wc_worker).
GRANT USAGE ON SCHEMA wc_serve TO wc_web, wc_worker, wc_maint;
GRANT SELECT ON ALL TABLES IN SCHEMA wc_serve TO wc_web;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA wc_serve TO wc_worker, wc_maint;
ALTER DEFAULT PRIVILEGES IN SCHEMA wc_serve GRANT SELECT ON TABLES TO wc_web;
ALTER DEFAULT PRIVILEGES IN SCHEMA wc_serve GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO wc_worker, wc_maint;
ALTER DEFAULT PRIVILEGES IN SCHEMA wc_serve GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO wc_worker, wc_maint;

-- Ingest emits to the feed only through wc.feed_emit, never by writing
-- wc.feed_pending directly; it runs with the owner's rights.
ALTER FUNCTION wc.feed_emit(text, text, text[]) SECURITY DEFINER SET search_path = pg_catalog, wc;
REVOKE ALL ON FUNCTION wc.feed_emit(text, text, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.feed_emit(text, text, text[]) TO wc_ingest, wc_worker, wc_maint;
-- Workers write serving rows and queue invalidations in one transaction.
REVOKE ALL ON FUNCTION wc.invalidate(text, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.invalidate(text, text[]) TO wc_worker, wc_maint;
-- The web tier drains the invalidation outbox.
GRANT DELETE ON wc.page_invalidation TO wc_web;

-- marketlens_import: authoritative and legacy tables (absent in fresh test
-- databases; Codex's migrations create what ingest needs there).
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'marketlens_import') THEN
        GRANT USAGE ON SCHEMA marketlens_import TO wc_web, wc_ingest, wc_worker, wc_maint;
        GRANT SELECT ON ALL TABLES IN SCHEMA marketlens_import TO wc_web, wc_worker;
        GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA marketlens_import TO wc_ingest, wc_maint;
        GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA marketlens_import TO wc_ingest, wc_maint;
        ALTER DEFAULT PRIVILEGES IN SCHEMA marketlens_import GRANT SELECT ON TABLES TO wc_web, wc_worker;
        ALTER DEFAULT PRIVILEGES IN SCHEMA marketlens_import GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO wc_ingest, wc_maint;
        ALTER DEFAULT PRIVILEGES IN SCHEMA marketlens_import GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO wc_ingest, wc_maint;
    END IF;
END $$;
