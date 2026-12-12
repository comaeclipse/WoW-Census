-- Exact UTC calendar-day memberships. No source import writes these counters.
DO $$ BEGIN
 IF (pg_relation_size('wc.character_identity')>16*1024*1024 OR
     to_regclass('wc.character_identity_merge_parent') IS NOT NULL) AND NOT EXISTS(
  SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('wc.character_identity_merge_parent') AND indisvalid AND indisready
   AND pg_get_indexdef(indexrelid)='CREATE INDEX character_identity_merge_parent ON wc.character_identity USING btree (merged_into, id) WHERE (merged_into IS NOT NULL)'
 ) THEN RAISE EXCEPTION 'Prebuild and verify character_identity_merge_parent CONCURRENTLY under the maintenance/disk budget before migration 1032'; END IF;
END $$;
CREATE TABLE wc.rolling_scope (
 id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 edition text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('edition','region','realm','collection')),
 key text NOT NULL,
 UNIQUE(edition,kind,key)
);
CREATE TABLE wc.rolling_member (
 scope integer NOT NULL REFERENCES wc.rolling_scope,
 identity bigint NOT NULL,
 first_day integer NOT NULL,
 last_day integer NOT NULL,
 days bigint NOT NULL CHECK(days>=0),
 flags smallint NOT NULL,
 min7 integer,
 min30 integer,
 next_day integer,
 PRIMARY KEY(scope,identity)
) WITH(fillfactor=85);
CREATE INDEX rolling_member_identity ON wc.rolling_member(identity,scope);
CREATE INDEX rolling_member_due ON wc.rolling_member(next_day,scope,identity) WHERE next_day IS NOT NULL;
-- Identity shards are disjoint. Summing these counters cannot double-count
-- a character and never sums overlapping collection/daily unique totals.
CREATE TABLE wc.rolling_count (
 scope integer NOT NULL REFERENCES wc.rolling_scope,
 shard smallint NOT NULL CHECK(shard>=0 AND shard<64),
 n7 bigint NOT NULL DEFAULT 0, p7 bigint NOT NULL DEFAULT 0,
 n30 bigint NOT NULL DEFAULT 0, p30 bigint NOT NULL DEFAULT 0,
 n60 bigint NOT NULL DEFAULT 0, nall bigint NOT NULL DEFAULT 0,
 pall bigint NOT NULL DEFAULT 0,
 PRIMARY KEY(scope,shard),
 CHECK(least(n7,p7,n30,p30,n60,nall,pall)>=0)
) WITH(fillfactor=85);
CREATE TABLE wc.rolling_cohort (
 scope integer NOT NULL REFERENCES wc.rolling_scope,
 span text NOT NULL CHECK(span IN ('all','7','30','day')),
 day integer NOT NULL,
 shard smallint NOT NULL CHECK(shard>=0 AND shard<64),
 n bigint NOT NULL CHECK(n>=0),
 PRIMARY KEY(scope,span,day,shard)
) WITH(fillfactor=85);
CREATE TABLE wc.rolling_bootstrap (
 id boolean PRIMARY KEY DEFAULT true CHECK(id),
 after_identity bigint NOT NULL DEFAULT 0,
 through_identity bigint,
 done boolean NOT NULL DEFAULT false,
 published boolean NOT NULL DEFAULT false,
 started_at timestamptz NOT NULL DEFAULT now(),
 completed_at timestamptz
);
INSERT INTO wc.rolling_bootstrap(id) VALUES(true);
CREATE VIEW wc.rolling_totals AS
 SELECT s.edition,s.kind,s.key,s.id,
 coalesce(sum(c.n7),0)::bigint n7,coalesce(sum(c.p7),0)::bigint p7,
 coalesce(sum(c.n30),0)::bigint n30,coalesce(sum(c.p30),0)::bigint p30,
 coalesce(sum(c.n60),0)::bigint n60,coalesce(sum(c.nall),0)::bigint nall,
 coalesce(sum(c.pall),0)::bigint pall
 FROM wc.rolling_scope s LEFT JOIN wc.rolling_count c ON c.scope=s.id
 GROUP BY s.id;
CREATE INDEX IF NOT EXISTS character_identity_merge_parent ON wc.character_identity(merged_into,id) WHERE merged_into IS NOT NULL;
INSERT INTO wc.feed_consumer(name,owner,kinds,enabled)
 VALUES('rolling_activity','codex','{character,armory_profile,inspect,rolling_identity}',false);
INSERT INTO wc.job(name,area,owner,every) VALUES
 ('rolling_bootstrap','census','codex','1 second'),
 ('rolling_expire','census','codex','5 seconds');
GRANT SELECT ON wc.rolling_scope,wc.rolling_member,wc.rolling_count,wc.rolling_cohort,wc.rolling_bootstrap,wc.rolling_totals TO wc_web,wc_ingest;
GRANT SELECT,INSERT,UPDATE,DELETE ON wc.rolling_scope,wc.rolling_member,wc.rolling_count,wc.rolling_cohort,wc.rolling_bootstrap TO wc_worker,wc_maint;
GRANT USAGE,SELECT ON SEQUENCE wc.rolling_scope_id_seq TO wc_worker,wc_maint;
