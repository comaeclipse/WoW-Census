-- One complete PC snapshot. One tuple makes a partial edition set impossible.
CREATE TABLE wc.home_discovery (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    as_of timestamptz NOT NULL CHECK (isfinite(as_of)),
    totals bigint[] NOT NULL CHECK (array_ndims(totals)=1 AND array_lower(totals,1)=1
        AND cardinality(totals)=8 AND array_position(totals,NULL) IS NULL
        AND 0 < ALL(totals))
);
CREATE VIEW wc.home_discovery_by_edition AS
 SELECT d.as_of, e.edition, d.totals[e.i] AS discovered
 FROM wc.home_discovery d
 CROSS JOIN unnest(ARRAY['classic','classic-beta','classic-progression','forever',
    'hardcore','mop-classic','retail','sod']) WITH ORDINALITY AS e(edition,i);
GRANT SELECT ON wc.home_discovery_by_edition TO wc_web;

-- Only the existing privileged backup operator publishes. No new login.
CREATE FUNCTION wc.publish_home_discovery(stamp timestamptz, counts bigint[])
RETURNS timestamptz LANGUAGE plpgsql SET search_path=pg_catalog,wc AS $$
BEGIN
 IF stamp IS NULL OR stamp>clock_timestamp() OR stamp<clock_timestamp()-interval '36 hours' THEN
    RAISE EXCEPTION 'invalid or stale discovery snapshot';
 END IF;
 INSERT INTO wc.home_discovery AS d(as_of,totals) VALUES(stamp,counts)
 ON CONFLICT(singleton) DO UPDATE SET as_of=excluded.as_of,totals=excluded.totals
 WHERE d.as_of<excluded.as_of;
 IF NOT FOUND THEN
    IF EXISTS(SELECT FROM wc.home_discovery WHERE as_of=stamp AND totals=counts) THEN
       RETURN stamp;
    END IF;
    RAISE EXCEPTION 'older or conflicting discovery snapshot';
 END IF;
 PERFORM wc.invalidate('census_publish',ARRAY['skin:home']);
 INSERT INTO marketlens_import.hourly_armory_cache AS q(path,queued_at)
    VALUES('/',statement_timestamp())
 ON CONFLICT(path) DO UPDATE SET queued_at=greatest(q.queued_at+interval '1 microsecond',excluded.queued_at);
 RETURN stamp;
END $$;
REVOKE ALL ON FUNCTION wc.publish_home_discovery(timestamptz,bigint[]) FROM PUBLIC;
