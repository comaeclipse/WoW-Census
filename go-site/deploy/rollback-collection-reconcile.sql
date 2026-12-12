-- PRECONDITION: wcingest and wcstaging-worker stopped; source transactions
-- drained. The installer holds the server-wide data-refresh maintenance lock.
-- Retain schema and new applied metadata; restore the old queue subscription.
BEGIN;
SET LOCAL lock_timeout='500ms';
SET LOCAL statement_timeout='3500ms';
LOCK TABLE wc.feed_pending IN SHARE ROW EXCLUSIVE MODE NOWAIT;
UPDATE wc.feed_consumer SET enabled=false WHERE name='census_collections';
UPDATE wc.feed_consumer SET kinds=array_append(array_remove(kinds,'collection'),'collection') WHERE name='census';
INSERT INTO wc.feed_pending AS p(consumer,kind,edition,key,version,changed_at)
 SELECT 'census',kind,edition,key,version,changed_at FROM wc.feed_pending WHERE consumer='census_collections'
 ON CONFLICT(consumer,kind,edition,key) DO UPDATE
 SET version=greatest(p.version,excluded.version)+1,changed_at=least(p.changed_at,excluded.changed_at),
 lease_owner=NULL,lease_until=NULL,claimed_version=NULL;
DELETE FROM wc.feed_pending WHERE consumer='census_collections';
UPDATE wc.census_collection_cursor SET after=0;
COMMIT;
