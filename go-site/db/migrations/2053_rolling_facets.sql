-- Exact website facets on the same bounded key stream as rolling identities.
-- The home clock moves in seconds. Realm time is each raw game's own latest
-- observation, which can move backwards after a correction.
CREATE TABLE wc.rolling_home (
 edition text, identity bigint, recent boolean NOT NULL, prior boolean NOT NULL,
 days int[] NOT NULL, due bigint NOT NULL, PRIMARY KEY(edition,identity));
CREATE INDEX rolling_home_due ON wc.rolling_home(due,edition,identity);
CREATE TABLE wc.rolling_home_total (
 edition text,day int,n bigint NOT NULL,PRIMARY KEY(edition,day));
-- day -1 = current, -2 = prior. UTC day counts are independent of those spans.
CREATE VIEW wc.rolling_home_read AS
 SELECT t.edition,t.n tracked,coalesce(c.n,0) seen_7d,coalesce(p.n,0) prior_7d,
 ARRAY(SELECT coalesce(d.n,0) FROM generate_series(a.today-13,a.today) i
 LEFT JOIN wc.rolling_home_total d ON d.edition=t.edition AND d.day=i ORDER BY i) daily,t.last_observed
 FROM wc.activity_tracked t CROSS JOIN (SELECT (statement_timestamp() AT TIME ZONE 'UTC')::date-date '1970-01-01' today) a
 LEFT JOIN wc.rolling_home_total c ON c.edition=t.edition AND c.day=-1
 LEFT JOIN wc.rolling_home_total p ON p.edition=t.edition AND p.day=-2;

CREATE TABLE wc.rolling_realm (
 edition text,identity bigint,game int NOT NULL,realm int NOT NULL,region int,race int,cf int,
 stamp bigint NOT NULL,tier smallint NOT NULL,PRIMARY KEY(edition,identity));
CREATE INDEX rolling_realm_edges ON wc.rolling_realm(edition,game,tier,stamp,identity);
CREATE TABLE wc.rolling_games (edition text,game int,PRIMARY KEY(edition,game));
CREATE TABLE wc.rolling_realm_total (
 edition text,game int,realm int,region int,race int,cf int,week_count bigint NOT NULL,day_count bigint NOT NULL,
 UNIQUE NULLS NOT DISTINCT (edition,game,realm,region,race,cf));
CREATE VIEW wc.rolling_realm_read AS
 SELECT t.edition,g.w game,l.w realm,n.w region,r.w race,k.w cf,t.week_count,t.day_count
 FROM wc.rolling_realm_total t JOIN wc.word g ON g.id=t.game JOIN wc.word l ON l.id=t.realm
 LEFT JOIN wc.word n ON n.id=t.region LEFT JOIN wc.word r ON r.id=t.race LEFT JOIN wc.word k ON k.id=t.cf
 WHERE t.week_count>0;

CREATE FUNCTION wc.fold_facets(eds text[],ids bigint[],s bigint) RETURNS void
 LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE today int:=(s/86400)::int;
BEGIN
 IF cardinality(ids)>512 OR cardinality(ids)<>cardinality(eds) THEN RAISE EXCEPTION 'invalid facet batch';END IF;
 WITH keys AS MATERIALIZED (SELECT DISTINCT * FROM unnest(eds,ids) k(edition,identity)),
 fresh AS MATERIALIZED (
 SELECT k.edition,k.identity,bool_or(a.max_stamp>s-604800) recent,
 bool_or(a.min_stamp<=s-604800 AND a.max_stamp>s-1209600) prior,
 array_agg(a.day ORDER BY a.day) days,
 min(least(CASE WHEN a.max_stamp+604800>s THEN a.max_stamp+604800 END,
           CASE WHEN a.min_stamp+604800>s THEN a.min_stamp+604800 END,
           CASE WHEN a.max_stamp+1209600>s THEN a.max_stamp+1209600 END,
           (a.day::bigint+15)*86400)) due
 FROM keys k CROSS JOIN generate_series(today-14,today) b
 JOIN wc.activity_day a ON (a.edition,a.day,a.identity)=(k.edition,b,k.identity)
 WHERE a.min_stamp<=s GROUP BY 1,2),
 old AS MATERIALIZED (SELECT h.* FROM keys JOIN wc.rolling_home h USING(edition,identity)),
 gone AS (DELETE FROM wc.rolling_home h USING old o WHERE (h.edition,h.identity)=(o.edition,o.identity)
 AND NOT EXISTS(SELECT FROM fresh f WHERE (f.edition,f.identity)=(o.edition,o.identity))),
 put AS (INSERT INTO wc.rolling_home AS h SELECT * FROM fresh ORDER BY 1,2
 ON CONFLICT(edition,identity) DO UPDATE SET recent=excluded.recent,prior=excluded.prior,days=excluded.days,due=excluded.due
 WHERE (h.recent,h.prior,h.days,h.due) IS DISTINCT FROM (excluded.recent,excluded.prior,excluded.days,excluded.due)),
 delta AS (SELECT edition,unnest(days||ARRAY[CASE WHEN recent THEN -1 END,CASE WHEN prior THEN -2 END]) AS day,sign
 FROM (SELECT *,1 sign FROM fresh UNION ALL SELECT *,-1 FROM old) u)
 INSERT INTO wc.rolling_home_total AS t
 SELECT edition,day,sum(sign) FROM delta WHERE day IS NOT NULL GROUP BY 1,2 HAVING sum(sign)<>0 ORDER BY 1,2
 ON CONFLICT(edition,day) DO UPDATE SET n=t.n+excluded.n;

 WITH keys AS MATERIALIZED (SELECT DISTINCT * FROM unnest(eds,ids) k(edition,identity)),
 fresh AS MATERIALIZED (
 SELECT a.edition,a.identity,a.game,a.realm,a.region,a.race,a.cf,a.last_seen stamp,
 (CASE WHEN a.last_seen>=g.latest-86400 THEN 2 WHEN a.last_seen>=g.latest-604800 THEN 1 ELSE 0 END)::smallint tier
 FROM keys JOIN wc.census_realm_member_s a USING(edition,identity)
 JOIN wc.word w ON w.id=a.game LEFT JOIN wc.census_game_latest g ON g.edition=a.edition AND g.game=w.w),
 games AS (INSERT INTO wc.rolling_games SELECT DISTINCT edition,game FROM fresh ORDER BY 1,2 ON CONFLICT DO NOTHING),
 old AS MATERIALIZED (SELECT r.* FROM keys JOIN wc.rolling_realm r USING(edition,identity)),
 gone AS (DELETE FROM wc.rolling_realm r USING old o WHERE (r.edition,r.identity)=(o.edition,o.identity)
 AND NOT EXISTS(SELECT FROM fresh f WHERE (f.edition,f.identity)=(o.edition,o.identity))),
 put AS (INSERT INTO wc.rolling_realm AS r SELECT * FROM fresh ORDER BY 1,2
 ON CONFLICT(edition,identity) DO UPDATE SET game=excluded.game,realm=excluded.realm,region=excluded.region,
 race=excluded.race,cf=excluded.cf,stamp=excluded.stamp,tier=excluded.tier WHERE r.* IS DISTINCT FROM excluded.*),
 delta AS (SELECT *,1 sign FROM fresh UNION ALL SELECT *,-1 FROM old)
 INSERT INTO wc.rolling_realm_total AS t
 SELECT edition,game,realm,region,race,cf,sum(sign),sum(CASE WHEN tier=2 THEN sign ELSE 0 END)
 FROM delta WHERE tier>0 GROUP BY 1,2,3,4,5,6 HAVING sum(sign)<>0 OR coalesce(sum(sign) FILTER(WHERE tier=2),0)<>0
 ORDER BY 1,2,3,4,5,6 ON CONFLICT(edition,game,realm,region,race,cf)
 DO UPDATE SET week_count=t.week_count+excluded.week_count,day_count=t.day_count+excluded.day_count;
END $$;

-- Seek across both edges in either direction. No scan of old members when
-- a collection is quiet. A removed game has no current membership.
CREATE VIEW wc.rolling_realm_due AS
 SELECT a.edition,x.identity FROM wc.rolling_games a
 JOIN wc.word w ON w.id=a.game LEFT JOIN wc.census_game_latest g ON g.edition=a.edition AND g.game=w.w
 CROSS JOIN LATERAL (
  (SELECT identity FROM wc.rolling_realm r WHERE (r.edition,r.game)=(a.edition,a.game)
    AND tier=2 AND stamp<coalesce(g.latest-86400,9223372036854775807) ORDER BY stamp,identity LIMIT 256)
  UNION ALL
  (SELECT identity FROM wc.rolling_realm r WHERE (r.edition,r.game)=(a.edition,a.game)
    AND tier=1 AND stamp<coalesce(g.latest-604800,9223372036854775807) ORDER BY stamp,identity LIMIT 256)
  UNION ALL
  (SELECT identity FROM wc.rolling_realm r WHERE (r.edition,r.game)=(a.edition,a.game)
    AND tier=1 AND stamp>=g.latest-86400 ORDER BY stamp,identity LIMIT 256)
  UNION ALL
  (SELECT identity FROM wc.rolling_realm r WHERE (r.edition,r.game)=(a.edition,a.game)
    AND tier=0 AND stamp>=g.latest-604800 ORDER BY stamp,identity LIMIT 256)
 ) x;

CREATE FUNCTION wc.facet_capture() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE changes text;
BEGIN
 IF NOT EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled) THEN RETURN NULL;END IF;
 IF TG_OP='TRUNCATE' THEN
  INSERT INTO wc.rolling_gap(edition,source) VALUES('*',TG_TABLE_NAME) ON CONFLICT DO NOTHING;
  RETURN NULL;
 END IF;
 -- Pruning deletes only days outside even the oldest possible edge.
 IF TG_TABLE_NAME='activity_day' AND TG_OP='DELETE' THEN
  IF NOT EXISTS(SELECT FROM prior_rows WHERE day>=(statement_timestamp() AT TIME ZONE 'UTC')::date-date '1970-01-01'-14) THEN RETURN NULL; END IF;
 END IF;
 changes:=concat_ws(' UNION ALL ',
 CASE WHEN TG_OP<>'INSERT' THEN 'SELECT edition,identity FROM prior_rows' END,
 CASE WHEN TG_OP<>'DELETE' THEN 'SELECT edition,identity FROM next_rows' END);
 EXECUTE 'INSERT INTO wc.feed_pending AS f(consumer,kind,edition,key)
 SELECT DISTINCT ''rolling_activity'',''rolling_identity'',edition,identity::text FROM ('||changes||') q
 ORDER BY 3,4 ON CONFLICT(consumer,kind,edition,key) DO UPDATE SET version=f.version+1,changed_at=now()';
 RETURN NULL;
END $$;
DO $$ DECLARE t regclass; BEGIN
 FOREACH t IN ARRAY ARRAY['wc.activity_day','wc.census_realm_member_s']::regclass[] LOOP
  EXECUTE format('CREATE TRIGGER facet_i AFTER INSERT ON %s REFERENCING NEW TABLE AS next_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.facet_capture()',t);
  EXECUTE format('CREATE TRIGGER facet_u AFTER UPDATE ON %s REFERENCING OLD TABLE AS prior_rows NEW TABLE AS next_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.facet_capture()',t);
  EXECUTE format('CREATE TRIGGER facet_d AFTER DELETE ON %s REFERENCING OLD TABLE AS prior_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.facet_capture()',t);
  EXECUTE format('CREATE TRIGGER facet_t AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION wc.facet_capture()',t);
 END LOOP;
END $$;

-- Prune by edition and indexed day only after legacy pruning retires.
CREATE FUNCTION wc.prune_activity_page(ed text,anchor int) RETURNS int LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE n int;
BEGIN
 IF anchor<>(statement_timestamp() AT TIME ZONE 'UTC')::date-date '1970-01-01'
 OR EXISTS(SELECT FROM wc.job WHERE name='home_activity_windows' AND enabled) THEN RETURN 0;END IF;
 DELETE FROM wc.activity_day a USING (SELECT day,identity FROM wc.activity_day
 WHERE edition=ed AND day<anchor-16 ORDER BY day,identity LIMIT 1024) k
 WHERE (a.edition,a.day,a.identity)=(ed,k.day,k.identity);
 GET DIAGNOSTICS n=ROW_COUNT;
 RETURN n;
END $$;
REVOKE ALL ON FUNCTION wc.fold_facets(text[],bigint[],bigint),wc.facet_capture(),wc.prune_activity_page(text,int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.fold_facets(text[],bigint[],bigint),wc.prune_activity_page(text,int) TO wc_worker,wc_maint;
GRANT SELECT ON wc.rolling_home,wc.rolling_realm_due,wc.rolling_home_read,wc.rolling_realm_read TO wc_worker,wc_maint;

-- Separate parity signoff is required for the two exact-clock readers.
-- An empty release table preserves every legacy route.
CREATE TABLE wc.rolling_facet_release (
 edition text PRIMARY KEY REFERENCES wc.rolling_release(edition) ON DELETE CASCADE,
 evidence_sha256 text NOT NULL CHECK(evidence_sha256 ~ '^[0-9a-f]{64}$'),
 published boolean NOT NULL DEFAULT false);
CREATE INDEX rolling_home_edition_due ON wc.rolling_home(edition,due);
CREATE VIEW wc.facets_ready AS
 SELECT r.edition FROM wc.rolling_ready r JOIN wc.rolling_facet_release f USING(edition)
 WHERE r.published AND f.published
 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.facet_capture()'::regprocedure AND tgenabled IN ('O','A'))=8
 AND NOT EXISTS(SELECT FROM wc.rolling_home h WHERE h.edition=r.edition
   AND h.due<=floor(extract(epoch FROM statement_timestamp()))::bigint)
 AND NOT EXISTS(SELECT FROM wc.rolling_realm_due d WHERE d.edition=r.edition);
CREATE FUNCTION wc.read_home() RETURNS TABLE(edition text,tracked bigint,seen_7d bigint,prior_7d bigint,daily bigint[],last_observed bigint)
 LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
 WITH ready AS MATERIALIZED (SELECT edition FROM wc.facets_ready)
 SELECT h.edition,h.tracked,h.seen_7d,h.prior_7d,h.daily,h.last_observed FROM wc.home_activity_stats h
 WHERE NOT EXISTS(SELECT FROM ready r WHERE r.edition=h.edition)
 UNION ALL SELECT h.* FROM wc.rolling_home_read h JOIN ready USING(edition);
$$;
CREATE FUNCTION wc.read_realm(ed text) RETURNS SETOF wc.census_realm_recent
 LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF EXISTS(SELECT FROM wc.facets_ready WHERE edition=ed) THEN
  RETURN QUERY SELECT * FROM wc.rolling_realm_read WHERE edition=ed;
 ELSE
  RETURN QUERY SELECT * FROM wc.census_realm_recent WHERE edition=ed;
 END IF;
END $$;
CREATE TRIGGER facet_route_change AFTER INSERT OR UPDATE OR DELETE ON wc.rolling_facet_release FOR EACH ROW EXECUTE FUNCTION wc.route_changed();
REVOKE ALL ON FUNCTION wc.read_home(),wc.read_realm(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.read_home(),wc.read_realm(text) TO wc_web,wc_maint,wc_worker;
GRANT SELECT ON wc.facets_ready TO wc_maint,wc_worker;
