-- Run ONLY in an empty disposable local/staging database, never production.
-- psql -v ON_ERROR_STOP=1 -f tools/measure-rolling-storage.sql <scratch DB>
-- Storage experiment, NOT a throughput or statistical acceptance test.
-- 200k identities, four independent scope memberships each, 20% active.
\set ON_ERROR_STOP on
SET statement_timeout='60s';
SET lock_timeout='1s';
CREATE TABLE member (
 scope integer NOT NULL, identity bigint NOT NULL,
 first_day integer NOT NULL, last_day integer NOT NULL,
 days bigint NOT NULL, flags smallint NOT NULL,
 min7 integer, min30 integer, next_day integer,
 PRIMARY KEY(scope,identity)
) WITH(fillfactor=85);
CREATE INDEX member_identity ON member(identity,scope);
CREATE INDEX member_due ON member(next_day,scope,identity) WHERE next_day IS NOT NULL;
INSERT INTO member
SELECT s, i, 19000+(i%1000), CASE WHEN i%5=0 THEN 20799 ELSE 20000 END,
 CASE WHEN i%5=0 THEN 1099511627775 ELSE 0 END,
 CASE WHEN i%5=0 THEN 127 ELSE 96 END,
 CASE WHEN i%5=0 THEN 20793 END, CASE WHEN i%5=0 THEN 20770 END,
 CASE WHEN i%5=0 THEN 20800 END
FROM generate_series(1,200000) i CROSS JOIN generate_series(1,4) s;
-- Illustrative packed row layouts; these have NO implemented codec/consumer.
-- 48 bytes: one common state plus four scope ids. 96: divergent states.
-- Payloads intentionally remain inline; this measures tuple/index overhead.
CREATE TABLE packed48 (
 identity bigint PRIMARY KEY, edition smallint NOT NULL,
 applied_day integer NOT NULL, next_day integer, payload bytea NOT NULL
) WITH(fillfactor=85);
CREATE INDEX packed48_due ON packed48(next_day,identity) WHERE next_day IS NOT NULL;
CREATE TABLE packed96 (LIKE packed48 INCLUDING ALL);
INSERT INTO packed48 SELECT i,1,20799,CASE WHEN i%5=0 THEN 20800 END,
 decode(repeat(md5(i::text),3),'hex') FROM generate_series(1,200000) i;
INSERT INTO packed96 SELECT i,1,20799,CASE WHEN i%5=0 THEN 20800 END,
 decode(repeat(md5(i::text),6),'hex') FROM generate_series(1,200000) i;
ANALYZE member;
ANALYZE packed48;
ANALYZE packed96;
SELECT version();
SELECT relname,pg_relation_size(oid) heap_bytes,
 pg_indexes_size(oid) index_bytes,pg_total_relation_size(oid) total_bytes,
 round(pg_total_relation_size(oid)/200000.0,2) bytes_per_identity,
 round(pg_total_relation_size(oid)*8700000.0/200000/1073741824,3) projected_gib_at_8_7m
FROM pg_class WHERE oid IN ('member'::regclass,'packed48'::regclass,'packed96'::regclass)
ORDER BY relname;
