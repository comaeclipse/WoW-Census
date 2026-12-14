-- Reviewed standard editions only, under data-refresh admission. A dry
-- run uses -v publish=false. Publication repeats all checks atomically.
\set ON_ERROR_STOP on
BEGIN ISOLATION LEVEL REPEATABLE READ;
SET LOCAL lock_timeout='200ms';
SET LOCAL statement_timeout='2500ms';
SET LOCAL temp_file_limit='32MB';
SET LOCAL max_parallel_workers_per_gather=0;
SET LOCAL search_path=pg_catalog,wc;
SELECT set_config('wc.target_edition',:'edition',true),set_config('wc.publish',:'publish',true);
DO $$
DECLARE ed text:=current_setting('wc.target_edition'); ts bigint:=floor(extract(epoch from statement_timestamp()));
 a int:=ts/86400; home record; rr record; digest text;
BEGIN
 IF ed NOT IN ('hardcore','sod','classic','classic-progression','classic-beta','mop-classic','retail') OR NOT EXISTS(SELECT FROM rolling_ready WHERE edition=ed AND published)
 OR EXISTS(SELECT FROM rolling_home WHERE edition=ed AND due<=ts)
 OR EXISTS(SELECT FROM rolling_realm_due WHERE edition=ed)
 OR NOT (pg_try_advisory_xact_lock(30563,1) OR pg_try_advisory_xact_lock(30563,2))
 THEN RAISE EXCEPTION 'not ready or no slot'; END IF;
 WITH days AS MATERIALIZED (SELECT * FROM activity_day WHERE edition=ed AND day BETWEEN a-14 AND a)
 SELECT t.edition,t.n tracked,
 count(DISTINCT identity) FILTER(WHERE max_stamp>ts-604800 AND min_stamp<=ts) seen_7d,
 count(DISTINCT identity) FILTER(WHERE max_stamp>ts-1209600 AND min_stamp<=ts-604800) prior_7d,
 ARRAY(SELECT (SELECT count(*) FROM days WHERE day=i) FROM generate_series(a-13,a) i) daily,
 t.last_observed INTO STRICT home
 FROM activity_tracked t LEFT JOIN days d ON true WHERE t.edition=ed GROUP BY t.edition,t.n,t.last_observed;
 IF NOT EXISTS(SELECT FROM rolling_home_read h WHERE h.edition=ed AND h IS NOT DISTINCT FROM home)
 THEN RAISE EXCEPTION 'home mismatch %',home; END IF;
 WITH expected AS MATERIALIZED (
 SELECT ed edition,g.game,l.w realm,n.w region,b.w race,c.w cf,count(*) week_count,
 count(*) FILTER(WHERE r.last_seen>=g.latest-86400) day_count
 FROM census_game_latest g JOIN word w ON w.w=g.game
 JOIN census_realm_member_s r ON r.edition=ed AND r.game=w.id AND r.last_seen>=g.latest-604800
 JOIN word l ON l.id=r.realm LEFT JOIN word n ON n.id=r.region
 LEFT JOIN word b ON b.id=r.race LEFT JOIN word c ON c.id=r.cf
 WHERE g.edition=ed GROUP BY 1,2,3,4,5,6),
 actual AS MATERIALIZED (SELECT * FROM rolling_realm_read WHERE edition=ed),
 diff AS ((TABLE expected EXCEPT ALL TABLE actual) UNION ALL (TABLE actual EXCEPT ALL TABLE expected))
 SELECT count(*) rows, sum(week_count) week_total,sum(day_count) day_total,
 (SELECT count(*) FROM diff) mismatch,
 encode(sha256(convert_to(string_agg(x::text,E'\n' ORDER BY x::text),'UTF8')),'hex') checksum INTO rr FROM expected x;
 IF rr.rows=0 OR rr.mismatch<>0 THEN RAISE EXCEPTION 'realm mismatch %',rr; END IF;
 digest:=encode(sha256(convert_to(concat_ws('|',ts,home,rr),'UTF8')),'hex');
 RAISE NOTICE 'epoch % home % realms % digest %',ts,home,rr,digest;
 IF current_setting('wc.publish')::boolean THEN
  INSERT INTO rolling_facet_release(edition,evidence_sha256,published) VALUES(ed,digest,true);
  IF NOT EXISTS(SELECT FROM facets_ready WHERE edition=ed)
  OR NOT EXISTS(SELECT FROM read_home() h WHERE h.edition=ed AND h IS NOT DISTINCT FROM home)
  OR (SELECT count(*) FROM read_realm(ed))<>rr.rows THEN RAISE EXCEPTION 'facet routing failed'; END IF;
 END IF;
END $$;
COMMIT;
