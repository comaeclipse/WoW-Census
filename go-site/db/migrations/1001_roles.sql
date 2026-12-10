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

-- Roles are shared by every database in the cluster, so parallel test
-- databases migrate them at the same moment. Each statement runs only when
-- the role differs from the target, and retries on a concurrent catalog update.
CREATE OR REPLACE FUNCTION pg_temp.role_exec(p_sql text) RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
    FOR attempt IN 1..20 LOOP
        BEGIN
            EXECUTE p_sql;
            RETURN;
        EXCEPTION
            WHEN duplicate_object OR unique_violation THEN RETURN; -- created concurrently
            WHEN OTHERS THEN
                IF SQLSTATE <> 'XX000' OR attempt = 20 THEN RAISE; END IF; -- tuple concurrently updated
                PERFORM pg_sleep(0.02 * attempt);
        END;
    END LOOP;
END $f$;

CREATE OR REPLACE FUNCTION pg_temp.role_set(p_role text, p_name text, p_value text) RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
         WHERE r.rolname = p_role AND s.setdatabase = 0 AND (p_name || '=' || p_value) = ANY (s.setconfig)
    ) THEN
        -- search_path is a list: pass it unquoted, or it becomes one schema name.
        PERFORM pg_temp.role_exec(format('ALTER ROLE %I SET %s = ' || CASE WHEN p_name = 'search_path' THEN '%s' ELSE '%L' END, p_role, p_name, p_value));
    END IF;
END $f$;

DO $$
DECLARE
    r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('wc_web',    14, '3s',    '1s',  '10s', '256MB'),
        ('wc_ingest',  6, '30s',   '2s',  '30s', '1GB'),
        ('wc_worker',  6, '30s',   '5s',  '30s', '1GB'),
        ('wc_maint',   4, '30min', '10s', '60s', '6GB')
    ) AS t(name, lim, stmt, lck, idle, temp)
    LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r.name) THEN
            PERFORM pg_temp.role_exec(format('CREATE ROLE %I LOGIN', r.name));
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r.name AND rolcanlogin AND NOT rolsuper
                       AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND rolconnlimit = r.lim) THEN
            PERFORM pg_temp.role_exec(format('ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT %s', r.name, r.lim));
        END IF;
        PERFORM pg_temp.role_set(r.name, 'statement_timeout', r.stmt);
        PERFORM pg_temp.role_set(r.name, 'lock_timeout', r.lck);
        PERFORM pg_temp.role_set(r.name, 'idle_in_transaction_session_timeout', r.idle);
        -- Spill limit: a runaway query fails instead of filling the disk.
        PERFORM pg_temp.role_set(r.name, 'temp_file_limit', r.temp);
        PERFORM pg_temp.role_set(r.name, 'search_path', 'wc_serve, wc, marketlens_import, public');
    END LOOP;
    PERFORM pg_temp.role_set('wc_web', 'default_transaction_read_only', 'on');
    PERFORM pg_temp.role_set('wc_maint', 'maintenance_work_mem', '256MB');
END $$;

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
