-- Run only in a disposable, empty PostgreSQL test database.
\set ON_ERROR_STOP on
BEGIN;
CREATE SCHEMA wc;
CREATE SCHEMA marketlens_import;
CREATE ROLE wc_web;
CREATE TABLE wc.events (scope text, keys text[]);
CREATE FUNCTION wc.invalidate(text,text[]) RETURNS void LANGUAGE sql AS 'INSERT INTO wc.events VALUES($1,$2)';
CREATE TABLE marketlens_import.hourly_armory_cache (path text PRIMARY KEY,queued_at timestamptz);
\ir ../../go-site/db/migrations/2068_home_discovery.sql
DO $$
DECLARE
 t timestamptz:=now()-interval '1 hour';
 a bigint[]:=ARRAY[123167,179921,1417804,5973704,41924,416382,17076059,16974];
BEGIN
 PERFORM wc.publish_home_discovery(t,a);
 PERFORM wc.publish_home_discovery(t,a);
 IF (SELECT count(*) FROM wc.events WHERE scope='census_publish' AND keys=ARRAY['skin:home'])<>1
    OR (SELECT count(*) FROM marketlens_import.hourly_armory_cache WHERE path='/')<>1
    OR (SELECT sum(discovered) FROM wc.home_discovery_by_edition)<>25245935
    OR (SELECT discovered FROM wc.home_discovery_by_edition WHERE edition='retail')<>17076059
    THEN RAISE EXCEPTION 'publication or idempotence failed'; END IF;
 BEGIN
   PERFORM wc.publish_home_discovery(t+interval '1 second',a[1:7]);
   RAISE EXCEPTION 'accepted incomplete edition set';
 EXCEPTION WHEN check_violation THEN NULL; END;
 BEGIN
   PERFORM wc.publish_home_discovery(t-interval '1 second',a);
   RAISE EXCEPTION 'accepted older snapshot';
 EXCEPTION WHEN raise_exception THEN
   IF SQLERRM<>'older or conflicting discovery snapshot' THEN RAISE; END IF;
 END;
 BEGIN
   PERFORM wc.publish_home_discovery(t+interval '1 second',array_replace(a,123167,0));
   RAISE EXCEPTION 'accepted zero count';
 EXCEPTION WHEN check_violation THEN NULL; END;
 IF (SELECT count(*) FROM wc.events)<>1 OR (SELECT totals FROM wc.home_discovery)<>a THEN
   RAISE EXCEPTION 'failed run affected serving state';
 END IF;
 PERFORM wc.publish_home_discovery(t+interval '1 second',a);
 IF (SELECT count(*) FROM wc.events)<>2 THEN RAISE EXCEPTION 'new date not published'; END IF;
END $$;
ROLLBACK;
