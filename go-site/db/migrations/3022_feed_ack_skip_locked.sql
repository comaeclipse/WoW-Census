-- Acknowledge without waiting on feed_pending rows.
--
-- Ingest re-emits keys from statement triggers, one statement at a time, so
-- one ingest transaction locks feed_pending rows in no global order. The old
-- acknowledgement waited on such a row while holding others and was chosen as
-- the deadlock victim, rolling back a whole applied batch.
--
-- Acknowledgement now first locks its own leased rows in key order, skipping
-- rows another transaction holds. Only an emitter holds such a row, and it is
-- bumping the version, so the row could not be deleted anyway. A skipped row
-- keeps its lease and is claimed again when the lease expires. The following
-- statements touch only locked rows, so they never wait: rows still at the
-- claimed version are deleted, rows whose version moved on are released.
CREATE OR REPLACE FUNCTION wc.feed_ack(p_consumer text, p_owner text, p_kinds text[], p_editions text[], p_keys text[], p_versions bigint[])
RETURNS int LANGUAGE plpgsql AS $$
DECLARE n int; lk text[]; le text[]; lkey text[];
BEGIN
    SELECT array_agg(l.kind), array_agg(l.edition), array_agg(l.key) INTO lk, le, lkey
      FROM (SELECT f.kind, f.edition, f.key
              FROM wc.feed_pending f
              JOIN unnest(p_kinds, p_editions, p_keys) AS d(kind, edition, key)
                ON (f.kind, f.edition, f.key) = (d.kind, d.edition, d.key)
             WHERE f.consumer = p_consumer AND f.lease_owner = p_owner
             ORDER BY f.kind, f.edition, f.key
               FOR UPDATE OF f SKIP LOCKED) l;
    IF lk IS NULL THEN
        RETURN 0;
    END IF;

    WITH done AS (
        SELECT * FROM unnest(p_kinds, p_editions, p_keys, p_versions) AS d(kind, edition, key, version)
    ), del AS (
        DELETE FROM wc.feed_pending f
         USING unnest(lk, le, lkey) AS l(kind, edition, key), done d
         WHERE f.consumer = p_consumer AND f.lease_owner = p_owner
           AND (f.kind, f.edition, f.key) = (l.kind, l.edition, l.key)
           AND (d.kind, d.edition, d.key) = (l.kind, l.edition, l.key)
           AND f.version = d.version
        RETURNING 1
    )
    SELECT count(*) INTO n FROM del;

    UPDATE wc.feed_pending f
       SET lease_owner = NULL, lease_until = NULL, claimed_version = NULL, attempts = 0
      FROM unnest(lk, le, lkey) AS l(kind, edition, key)
     WHERE f.consumer = p_consumer AND f.lease_owner = p_owner
       AND (f.kind, f.edition, f.key) = (l.kind, l.edition, l.key);
    RETURN n;
END $$;
