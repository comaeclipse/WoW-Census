-- 1037_resource_budget: server-wide PostgreSQL budget (owner: Claude, checklist item 4).
-- See docs/go-native/ARCHITECTURE.md section 6. Supersedes the 1001 values:
--
--   role        pool  limit  statement  lock   idle-in-tx  temp
--   wc_web        4     6    10s        500ms  10s         256MB   read-only (web data pool is 4)
--   wc_ingest     6     8    30s        5s     30s         1GB     wcingest 4 + wcspool 1 + batch endpoint 1
--   wc_worker     4     8    30s        2s     30s         1GB     + heavy-slot/bootstrap lock connections
--   wc_maint      3     5    30min      5s     60s         6GB
--
-- Rule 5 (ingest first): every background role's lock_timeout is at most
-- ingest's, so background work gives up a contended lock before ingest does.
-- wc_worker and wc_maint read pg_ls_tmpdir and other sessions' waits for the
-- budget's pressure probe (internal/worker/sched/budget.go): pg_monitor.

CREATE OR REPLACE FUNCTION pg_temp.role_exec(p_sql text) RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
    FOR attempt IN 1..20 LOOP
        BEGIN
            EXECUTE p_sql;
            RETURN;
        EXCEPTION
            WHEN duplicate_object OR unique_violation THEN RETURN;
            WHEN OTHERS THEN
                IF SQLSTATE <> 'XX000' OR attempt = 20 THEN RAISE; END IF;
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
        PERFORM pg_temp.role_exec(format('ALTER ROLE %I SET %s = %L', p_role, p_name, p_value));
    END IF;
END $f$;

DO $$
DECLARE
    r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('wc_web',    6, '10s',   '500ms', '10s', '256MB'),
        ('wc_ingest', 8, '30s',   '5s',    '30s', '1GB'),
        ('wc_worker', 8, '30s',   '2s',    '30s', '1GB'),
        ('wc_maint',  5, '30min', '5s',    '60s', '6GB')
    ) AS t(name, lim, stmt, lck, idle, temp)
    LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r.name AND rolconnlimit = r.lim) THEN
            PERFORM pg_temp.role_exec(format('ALTER ROLE %I CONNECTION LIMIT %s', r.name, r.lim));
        END IF;
        PERFORM pg_temp.role_set(r.name, 'statement_timeout', r.stmt);
        PERFORM pg_temp.role_set(r.name, 'lock_timeout', r.lck);
        PERFORM pg_temp.role_set(r.name, 'idle_in_transaction_session_timeout', r.idle);
        PERFORM pg_temp.role_set(r.name, 'temp_file_limit', r.temp);
    END LOOP;
    IF NOT pg_has_role('wc_worker', 'pg_monitor', 'MEMBER') THEN
        PERFORM pg_temp.role_exec('GRANT pg_monitor TO wc_worker');
    END IF;
    IF NOT pg_has_role('wc_maint', 'pg_monitor', 'MEMBER') THEN
        PERFORM pg_temp.role_exec('GRANT pg_monitor TO wc_maint');
    END IF;
END $$;
