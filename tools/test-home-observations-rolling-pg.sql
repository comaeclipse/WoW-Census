-- Run after installing home-observations-pg.sql. No persistent changes.
BEGIN;
SET search_path TO marketlens_import,public;
DO $$
DECLARE
  t bigint := home_observation_epoch('2026-12-05 00:01:00Z'::timestamptz);
  anchor bigint := t/86400;
  got bigint;
  stamps bigint[];
BEGIN
  -- A login late on the seventh preceding UTC date remains inside 168 hours.
  ASSERT home_observation_windows(ARRAY[t-604799],t)=1;
  ASSERT home_observation_windows(ARRAY[t-604800],t)=2;
  ASSERT home_observation_windows(ARRAY[t-1209599],t)=2;
  ASSERT home_observation_windows(ARRAY[t-1209600],t)=0;
  ASSERT home_observation_windows(ARRAY[t+1],t)=0;
  ASSERT home_observation_windows(ARRAY[]::bigint[],t)=0;
  ASSERT home_observation_windows(NULL,t)=0;
  ASSERT home_observation_windows(ARRAY[t,t-700000,t-604800],t)=3;
  ASSERT home_observation_stamps(t-1209599,anchor)=ARRAY[t-1209599];
  ASSERT home_observation_stamps(t-1400000,anchor)=ARRAY[]::bigint[];
  -- Crossing midnight by two seconds must not expire a still-recent login.
  ASSERT home_observation_windows(ARRAY[t-3600],t-61)=1;
  ASSERT home_observation_windows(ARRAY[t-3600],t-59)=1;
  SELECT home_observation_stamps_agg(a) INTO stamps
  FROM (VALUES(ARRAY[t]),(ARRAY[t,t-700000]),(ARRAY[]::bigint[])) x(a);
  ASSERT cardinality(stamps)=2;
  ASSERT home_observation_windows(stamps,t)=3;

  -- Baseline + live overlay counts each identity once, and preserves both weeks.
  WITH baseline(identity,activity) AS (
    VALUES ('a',ARRAY[t-700000]),('b',ARRAY[t-100]),('c',ARRAY[t-1209600])
  ), live(identity,activity) AS (
    VALUES ('a',ARRAY[t-10]),('b',ARRAY[t-100]),('d',ARRAY[t-20]),('roster',ARRAY[]::bigint[])
  ), merged AS (
    SELECT a.identity,a.activity||coalesce(b.activity,ARRAY[]::bigint[]) activity,b.activity prior_activity
    FROM live a LEFT JOIN baseline b USING(identity)
  ), hist AS (
    SELECT home_observation_windows(activity,t) flags,1 n FROM baseline
    UNION ALL SELECT home_observation_windows(activity,t),1 FROM merged
    UNION ALL SELECT home_observation_windows(prior_activity,t),-1 FROM merged WHERE prior_activity IS NOT NULL
  ) SELECT sum(n) FILTER(WHERE (flags&1)<>0) INTO got FROM hist;
  ASSERT got=3, 'overlay must deduplicate and exclude roster fetches';
END $$;
ROLLBACK;
