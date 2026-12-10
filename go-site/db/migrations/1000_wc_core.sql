-- 1000_wc_core: shared Go-native infrastructure (owner: Claude).
-- Change feed with per-consumer acknowledgement, cache-invalidation outbox,
-- job scheduler state. Applied by `wcworker migrate`; runs in one transaction.

CREATE SCHEMA IF NOT EXISTS wc;

-- Consumers subscribe to entity kinds. Adding a consumer later backfills by
-- an explicit, bounded reconcile job, never by replaying history.
CREATE TABLE IF NOT EXISTS wc.feed_consumer (
    name    text PRIMARY KEY,
    owner   text NOT NULL CHECK (owner IN ('claude', 'codex', 'grok')),
    kinds   text[] NOT NULL,
    enabled boolean NOT NULL DEFAULT true
);

-- One row per (consumer, entity) that has unprocessed changes. Emitting the
-- same entity again bumps version instead of adding a row, so the table holds
-- at most one row per pending entity per consumer.
CREATE TABLE IF NOT EXISTS wc.feed_pending (
    consumer        text NOT NULL REFERENCES wc.feed_consumer(name),
    kind            text NOT NULL,
    edition         text NOT NULL,
    key             text NOT NULL,
    version         bigint NOT NULL DEFAULT 1,
    changed_at      timestamptz NOT NULL DEFAULT now(),
    lease_owner     text,
    lease_until     timestamptz,
    claimed_version bigint,
    attempts        int NOT NULL DEFAULT 0,
    last_error      text,
    PRIMARY KEY (consumer, kind, edition, key)
) WITH (fillfactor = 70);

CREATE INDEX IF NOT EXISTS feed_pending_ready ON wc.feed_pending (consumer, changed_at);

-- Emit changed entities to every enabled consumer subscribed to the kind.
-- Call it in the same transaction as the authoritative write (directly or from
-- a statement trigger), so a committed write always has its feed rows.
-- Rows are inserted in key order: concurrent emitters lock in the same order.
CREATE OR REPLACE FUNCTION wc.feed_emit(p_kind text, p_edition text, p_keys text[])
RETURNS void LANGUAGE sql AS $$
    INSERT INTO wc.feed_pending AS p (consumer, kind, edition, key)
    SELECT c.name, p_kind, p_edition, k
      FROM wc.feed_consumer c, (SELECT DISTINCT unnest(p_keys) AS k) keys
     WHERE c.enabled AND p_kind = ANY (c.kinds) AND k IS NOT NULL
     ORDER BY 1, 4
    ON CONFLICT (consumer, kind, edition, key)
    DO UPDATE SET version = p.version + 1, changed_at = now();
$$;

-- Claim up to p_limit ready entities for one consumer. The claim transaction is
-- tiny; processing happens in a separate transaction, so emitters never wait
-- on aggregation work.
CREATE OR REPLACE FUNCTION wc.feed_claim(p_consumer text, p_owner text, p_limit int, p_lease interval)
RETURNS TABLE (kind text, edition text, key text, version bigint)
LANGUAGE sql AS $$
    WITH ready AS (
        SELECT f.consumer, f.kind, f.edition, f.key
          FROM wc.feed_pending f
         WHERE f.consumer = p_consumer
           AND (f.lease_until IS NULL OR f.lease_until < now())
         ORDER BY f.changed_at
         LIMIT p_limit
           FOR UPDATE SKIP LOCKED
    )
    UPDATE wc.feed_pending p
       SET lease_owner = p_owner, lease_until = now() + p_lease,
           claimed_version = p.version, attempts = p.attempts + 1
      FROM ready r
     WHERE (p.consumer, p.kind, p.edition, p.key) = (r.consumer, r.kind, r.edition, r.key)
    RETURNING p.kind, p.edition, p.key, p.version;
$$;

-- Acknowledge processed entities. Call in the SAME transaction that applied
-- the work. Rows whose version moved on since the claim (a change arrived
-- mid-processing) are released for reprocessing instead of deleted.
-- Returns the number acknowledged.
CREATE OR REPLACE FUNCTION wc.feed_ack(p_consumer text, p_owner text, p_kinds text[], p_editions text[], p_keys text[], p_versions bigint[])
RETURNS int LANGUAGE plpgsql AS $$
DECLARE n int;
BEGIN
    WITH done AS (
        SELECT * FROM unnest(p_kinds, p_editions, p_keys, p_versions) AS d(kind, edition, key, version)
    ), del AS (
        DELETE FROM wc.feed_pending f USING done d
         WHERE f.consumer = p_consumer AND f.lease_owner = p_owner
           AND (f.kind, f.edition, f.key) = (d.kind, d.edition, d.key)
           AND f.version = d.version
        RETURNING 1
    )
    SELECT count(*) INTO n FROM del;

    UPDATE wc.feed_pending f
       SET lease_owner = NULL, lease_until = NULL, claimed_version = NULL, attempts = 0
      FROM unnest(p_kinds, p_editions, p_keys) AS d(kind, edition, key)
     WHERE f.consumer = p_consumer AND f.lease_owner = p_owner
       AND (f.kind, f.edition, f.key) = (d.kind, d.edition, d.key);
    RETURN n;
END $$;

-- Record a processing failure: release the lease with backoff.
CREATE OR REPLACE FUNCTION wc.feed_fail(p_consumer text, p_owner text, p_kind text, p_edition text, p_key text, p_error text)
RETURNS void LANGUAGE sql AS $$
    UPDATE wc.feed_pending
       SET lease_owner = NULL, claimed_version = NULL, last_error = left(p_error, 2000),
           lease_until = now() + least(interval '1 hour', interval '5 seconds' * power(2, least(attempts, 10)))
     WHERE consumer = p_consumer AND lease_owner = p_owner
       AND kind = p_kind AND edition = p_edition AND key = p_key;
$$;

-- Clock ticks for time-based expiration. The scheduler advances each consumer's
-- clock tick by tick (catching up after downtime) and emits kind 'clock' with
-- key = the tick ('2026-12-10T05' hourly, '2026-12-10' daily).
CREATE TABLE IF NOT EXISTS wc.feed_clock (
    consumer  text NOT NULL REFERENCES wc.feed_consumer(name),
    grain     text NOT NULL CHECK (grain IN ('hour', 'day')),
    last_tick timestamptz NOT NULL,
    PRIMARY KEY (consumer, grain)
);

-- Cache-invalidation outbox. Written in the same transaction as the serving
-- data it describes; NOTIFY is delivered only after commit, so the web tier
-- never purges before the new data is visible.
CREATE TABLE IF NOT EXISTS wc.page_invalidation (
    id         bigserial PRIMARY KEY,
    scope      text NOT NULL,
    key        text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE FUNCTION wc.invalidate(p_scope text, p_keys text[])
RETURNS void LANGUAGE sql AS $$
    INSERT INTO wc.page_invalidation (scope, key)
    SELECT p_scope, k FROM (SELECT DISTINCT unnest(p_keys) AS k) s WHERE k IS NOT NULL;
    SELECT pg_notify('wc_invalidate', p_scope);
$$;

-- Scheduler state: one row per job, one runner at a time per area.
CREATE TABLE IF NOT EXISTS wc.job (
    name        text PRIMARY KEY,
    area        text NOT NULL CHECK (area IN ('ingest', 'census', 'serving', 'maintenance')),
    owner       text NOT NULL CHECK (owner IN ('claude', 'codex', 'grok')),
    every       interval,
    next_run    timestamptz NOT NULL DEFAULT now(),
    enabled     boolean NOT NULL DEFAULT false,
    lease_owner text,
    lease_until timestamptz,
    last_start  timestamptz,
    last_ok     timestamptz,
    last_ms     bigint,
    last_error  text
);

-- Per-run resource measurements for the acceptance criteria (WAL, temp, time).
CREATE TABLE IF NOT EXISTS wc.job_run (
    job        text NOT NULL REFERENCES wc.job(name),
    started_at timestamptz NOT NULL,
    ms         bigint NOT NULL,
    rows_in    bigint,
    wal_bytes  bigint,
    temp_bytes bigint,
    ok         boolean NOT NULL,
    error      text,
    PRIMARY KEY (job, started_at)
);
