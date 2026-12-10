-- Homepage character observations. The census pages retain their own sampling metrics.
SET search_path TO marketlens_import, public;

CREATE TABLE IF NOT EXISTS homepage_observation_stats (
  source_game text PRIMARY KEY,
  tracked bigint NOT NULL,
  seen_7d bigint NOT NULL,
  prior_7d bigint NOT NULL,
  daily bigint[] NOT NULL,
  last_observed bigint NOT NULL,
  calculated_at timestamptz NOT NULL
);

CREATE UNLOGGED TABLE IF NOT EXISTS homepage_observation_base (
  source_game text NOT NULL,
  identity uuid NOT NULL,
  days bigint NOT NULL,
  activity bigint[] NOT NULL DEFAULT ARRAY[]::bigint[],
  last_observed bigint NOT NULL,
  PRIMARY KEY (source_game, identity)
);
ALTER TABLE homepage_observation_base ADD COLUMN IF NOT EXISTS activity bigint[] NOT NULL DEFAULT ARRAY[]::bigint[];

CREATE UNLOGGED TABLE IF NOT EXISTS homepage_observation_base_histogram (
  source_game text NOT NULL, days bigint NOT NULL, n bigint NOT NULL, last_observed bigint NOT NULL
);
CREATE UNLOGGED TABLE IF NOT EXISTS homepage_observation_base_version (
  day bigint NOT NULL, revision text NOT NULL
);
CREATE TABLE IF NOT EXISTS homepage_guild_observations (
  source_game text NOT NULL, identity uuid NOT NULL, day bigint NOT NULL, observed_at bigint NOT NULL,
  PRIMARY KEY (source_game, identity, day)
);

CREATE OR REPLACE FUNCTION home_observation_identity(edition text, region text, realm text, name text)
RETURNS uuid LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT CASE WHEN nullif(btrim(name),'') IS NOT NULL AND nullif(region,'') IS NOT NULL
    THEN md5(region || E'\t' || CASE WHEN edition='forever' THEN '' ELSE
      regexp_replace(lower(coalesce(realm,'')), '[^[:alnum:]]', '', 'g') END || E'\t' ||
      lower(regexp_replace(btrim(name),'[[:space:]]+',' ','g')))::uuid END
$$;

CREATE OR REPLACE FUNCTION home_observation_epoch(stamp timestamptz)
RETURNS bigint LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT floor(extract(epoch FROM stamp))::bigint
$$;

CREATE OR REPLACE FUNCTION home_observation_days(stamp bigint, anchor bigint)
RETURNS bigint LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT CASE WHEN stamp/86400 BETWEEN anchor-13 AND anchor THEN 1::bigint << (anchor-stamp/86400)::int ELSE 0::bigint END
$$;

-- Exact timestamps drive rolling windows; UTC-day masks only drive the chart.
-- Keep the extra boundary day so both rolling weeks can be evaluated from cache.
CREATE OR REPLACE FUNCTION home_observation_stamps(stamp bigint, anchor bigint)
RETURNS bigint[] LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT CASE WHEN stamp >= (anchor-14)*86400 AND stamp <= (anchor+1)*86400
    THEN ARRAY[stamp] ELSE ARRAY[]::bigint[] END
$$;

CREATE OR REPLACE FUNCTION home_observation_unique_stamps(stamps bigint[])
RETURNS bigint[] LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
BEGIN
  -- Most tracked identities have zero or one recent timestamp. Avoid a SQL
  -- aggregate execution for each of those millions of baseline identities.
  IF coalesce(cardinality(stamps),0)<2 THEN RETURN coalesce(stamps,ARRAY[]::bigint[]); END IF;
  IF cardinality(stamps)=2 THEN
    IF stamps[1]=stamps[2] THEN RETURN ARRAY[stamps[1]]; END IF;
    RETURN stamps;
  END IF;
  RETURN ARRAY(SELECT DISTINCT stamp FROM unnest(stamps) stamp);
END $$;

DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
      WHERE n.nspname='marketlens_import' AND p.proname='home_observation_stamps_agg') THEN
    CREATE AGGREGATE home_observation_stamps_agg(bigint[]) (
      SFUNC=array_cat, STYPE=bigint[], INITCOND='{}', COMBINEFUNC=array_cat,
      FINALFUNC=home_observation_unique_stamps, PARALLEL=SAFE
    );
  END IF;
END $$;

-- Current: (now-168h, now]. Previous: (now-336h, now-168h].
-- API fetch dates and roster discoveries are not evidence of player activity.
CREATE OR REPLACE FUNCTION home_observation_windows(stamps bigint[], as_of bigint)
RETURNS bigint LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
DECLARE stamp bigint; flags bigint := 0;
BEGIN
  FOREACH stamp IN ARRAY coalesce(stamps,ARRAY[]::bigint[]) LOOP
    IF stamp > as_of-604800 AND stamp <= as_of THEN flags := flags | 1;
    ELSIF stamp > as_of-1209600 AND stamp <= as_of-604800 THEN flags := flags | 2;
    END IF;
    EXIT WHEN flags=3;
  END LOOP;
  RETURN flags;
END $$;

CREATE OR REPLACE FUNCTION home_guild_member_keys(edition text, observed_region text, members jsonb)
RETURNS TABLE(identity uuid) LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT home_observation_identity(edition, observed_region, coalesce(c #>> '{realm,slug}', c #>> '{realm,name}'),
    CASE WHEN edition='forever' THEN coalesce(c->>'name_search',concat_ws(' ',c->>'name',c->>'surname'))
      ELSE c->>'name' END)
  FROM jsonb_array_elements(members) m CROSS JOIN LATERAL (SELECT m->'character' c) v
$$;

-- Keep repeat leaderboard observations as well as first discoveries.
CREATE TABLE IF NOT EXISTS homepage_leaderboard_observations (
  source_game text NOT NULL, identity uuid NOT NULL, day bigint NOT NULL, observed_at bigint NOT NULL,
  PRIMARY KEY (source_game, identity, day)
);

CREATE OR REPLACE FUNCTION record_home_leaderboard_observations(edition text, characters jsonb) RETURNS void
LANGUAGE sql SET search_path TO marketlens_import, public AS $$
  INSERT INTO homepage_leaderboard_observations (source_game,identity,day,observed_at)
  SELECT DISTINCT edition,k.identity,t.stamp/86400,t.stamp
  FROM jsonb_to_recordset(characters) c(region text,realm_slug text,name text)
  CROSS JOIN (SELECT home_observation_epoch(now()) stamp) t
  CROSS JOIN LATERAL (SELECT home_observation_identity(edition,c.region,c.realm_slug,c.name) identity) k
  WHERE k.identity IS NOT NULL
  ON CONFLICT (source_game,identity,day) DO UPDATE SET
    observed_at=greatest(homepage_leaderboard_observations.observed_at,excluded.observed_at);
$$;

CREATE OR REPLACE FUNCTION record_home_guild_observation() RETURNS trigger
LANGUAGE plpgsql SET search_path TO marketlens_import, public AS $$
DECLARE stamp bigint := home_observation_epoch(NEW.fetched_at);
BEGIN
  INSERT INTO homepage_guild_observations (source_game,identity,day,observed_at)
  SELECT DISTINCT NEW.source_game,k.identity,stamp/86400,stamp
  FROM home_guild_member_keys(NEW.source_game,NEW.region,NEW.members) k WHERE k.identity IS NOT NULL
  ON CONFLICT (source_game,identity,day) DO UPDATE SET
    observed_at=greatest(homepage_guild_observations.observed_at,excluded.observed_at);
  RETURN NEW;
END $$;

DO $$
BEGIN
  IF to_regclass('blizzard_guild_rosters') IS NOT NULL THEN
    -- CREATE OR REPLACE TRIGGER takes SHARE ROW EXCLUSIVE; DROP TRIGGER would block roster reads.
    CREATE OR REPLACE TRIGGER record_home_guild_observation AFTER INSERT OR UPDATE OF members,fetched_at ON blizzard_guild_rosters
      FOR EACH ROW EXECUTE FUNCTION record_home_guild_observation();
    -- Seed guilds that predate the trigger, once: a full pass expands every stored roster (~20 min).
    IF EXISTS (SELECT 1 FROM homepage_guild_observations) THEN RETURN; END IF;
    INSERT INTO homepage_guild_observations (source_game,identity,day,observed_at)
    SELECT r.source_game,k.identity,home_observation_epoch(r.fetched_at)/86400,max(home_observation_epoch(r.fetched_at))
    FROM blizzard_guild_rosters r CROSS JOIN LATERAL home_guild_member_keys(r.source_game,r.region,r.members) k
    WHERE k.identity IS NOT NULL GROUP BY 1,2,3
    ON CONFLICT (source_game,identity,day) DO UPDATE SET
      observed_at=greatest(homepage_guild_observations.observed_at,excluded.observed_at);
  END IF;
END $$;

-- The census and external observation inputs, inserted into the temp table `target`. since = 0 takes
-- every row (the daily baseline); a positive since takes only rows observed at or after it, so the
-- 6-hourly refresh can overlay what arrived after the day's baseline without rebuilding it.
CREATE OR REPLACE FUNCTION home_observation_add_census_rows(target text, anchor bigint, earliest bigint, since bigint)
RETURNS void LANGUAGE plpgsql SET search_path TO marketlens_import, public AS $$
BEGIN
    EXECUTE format($q$INSERT INTO %1$I
    SELECT c.source_game,home_observation_identity(c.source_game,
        coalesce(collection_region_at(c.game,c.last_seen),'unresolved:'||c.game),c.realm,c.name),
      home_observation_days(c.first_seen,$1) | home_observation_days(c.last_seen,$1),
      greatest(c.first_seen,c.last_seen), home_observation_stamps(c.first_seen,$1) || home_observation_stamps(c.last_seen,$1)
    FROM characters c WHERE $3=0 OR greatest(c.first_seen,c.last_seen)>=$3$q$, target) USING anchor, earliest, since;

    EXECUTE format($q$INSERT INTO %1$I
    SELECT o.source_game,home_observation_identity(o.source_game,
        coalesce(collection_region_at(o.game,o.last_seen),'unresolved:'||o.game),c.realm,c.name),
      home_observation_days(o.last_seen,$1),o.last_seen, home_observation_stamps(o.last_seen,$1)
    FROM character_observations o JOIN characters c USING (source_game,game,character_key)
    WHERE o.day>=$1-14 AND ($3=0 OR o.last_seen>=$3)$q$, target) USING anchor, earliest, since;

    EXECUTE format($q$INSERT INTO %1$I
    SELECT o.source_game,home_observation_identity(o.source_game,
        coalesce(collection_region_at(o.game,o.observed_at),'unresolved:'||o.game),c.realm,c.name),
      home_observation_days(o.observed_at,$1),o.observed_at, home_observation_stamps(o.observed_at,$1)
    FROM character_location_observations o JOIN characters c USING (source_game,game,character_key)
    WHERE o.observed_at>=$2 AND ($3=0 OR o.observed_at>=$3)$q$, target) USING anchor, earliest, since;

    IF to_regclass('character_inspects_with_region') IS NOT NULL THEN
      EXECUTE format($q$INSERT INTO %1$I
      SELECT i.source_game,home_observation_identity(i.source_game,
          coalesce(i.collection_region,collection_region_at(i.game,i.captured_at),'unresolved:'||i.game),
          coalesce(nullif(i.realm,''),c.realm),i.name),
        home_observation_days(i.captured_at,$1),i.captured_at, home_observation_stamps(i.captured_at,$1)
      FROM character_inspects_with_region i
      LEFT JOIN characters c ON (c.source_game,c.game,c.character_key)=(i.source_game,i.game,i.character_key)
      WHERE $3=0 OR i.captured_at>=$3$q$, target) USING anchor, earliest, since;
    END IF;

    IF to_regclass('external_verified_characters') IS NOT NULL THEN
      EXECUTE format($q$INSERT INTO %1$I
      SELECT 'forever',home_observation_identity('forever',v.region,'',v.name),
        home_observation_days(home_observation_epoch(v.last_login_at),$1),
        greatest(home_observation_epoch(v.verified_at),home_observation_epoch(v.last_login_at)), home_observation_stamps(home_observation_epoch(v.last_login_at),$1)
      FROM external_verified_characters v
      WHERE $3=0 OR greatest(home_observation_epoch(v.verified_at),home_observation_epoch(v.last_login_at))>=$3$q$, target) USING anchor, earliest, since;
    END IF;
    IF to_regclass('external_who_sightings') IS NOT NULL THEN
      EXECUTE format($q$INSERT INTO %1$I
      SELECT 'forever',home_observation_identity('forever',s.region,'',w.name),
        home_observation_days(home_observation_epoch(b.last_observed_at),$1),home_observation_epoch(b.last_observed_at), home_observation_stamps(home_observation_epoch(b.last_observed_at),$1)
      FROM external_who_sightings w JOIN external_who_sources s ON s.sha256=w.source_sha256
      JOIN external_who_batches b ON (b.source_sha256,b.scope_id,b.batch_id)=(w.source_sha256,w.scope_id,w.batch_id)
      WHERE $3=0 OR home_observation_epoch(b.last_observed_at)>=$3$q$, target) USING anchor, earliest, since;
    END IF;
    IF to_regclass('external_classicplus_characters') IS NOT NULL THEN
      EXECUTE format($q$INSERT INTO %1$I
      SELECT 'forever',home_observation_identity('forever',s.region,'',
          CASE WHEN position(' ' in c.name)>0 THEN c.name ELSE concat_ws(' ',c.name,nullif(c.surname,'')) END),
        home_observation_days((c.last_seen_day-date '1970-01-01')::bigint*86400,$1),
        (c.last_seen_day-date '1970-01-01')::bigint*86400, home_observation_stamps((c.last_seen_day-date '1970-01-01')::bigint*86400,$1)
      FROM external_classicplus_characters c JOIN external_classicplus_sources s ON s.sha256=c.source_sha256
      WHERE $3=0 OR (c.last_seen_day-date '1970-01-01')::bigint*86400>=$3$q$, target) USING anchor, earliest, since;
    END IF;
    IF to_regclass('external_tw_characters') IS NOT NULL THEN
      EXECUTE format($q$INSERT INTO %1$I
      SELECT 'forever',home_observation_identity('forever',region,'',name),
        home_observation_days(home_observation_epoch(first_seen),$1) |
        home_observation_days(home_observation_epoch(last_seen),$1),home_observation_epoch(last_seen), home_observation_stamps(home_observation_epoch(first_seen),$1) ||
        home_observation_stamps(home_observation_epoch(last_seen),$1)
      FROM external_tw_characters
      WHERE $3=0 OR home_observation_epoch(last_seen)>=$3$q$, target) USING anchor, earliest, since;
    END IF;
END $$;

CREATE OR REPLACE FUNCTION refresh_homepage_observations() RETURNS boolean
LANGUAGE plpgsql SET search_path TO marketlens_import, public SET work_mem TO '64MB' AS $$
DECLARE
  computed_at timestamptz := clock_timestamp();
  anchor bigint := home_observation_epoch(computed_at)/86400;
  base_since bigint;
  earliest bigint := (anchor-14)*86400;
BEGIN
  IF NOT pg_try_advisory_xact_lock(hashtext('homepage-observation-refresh')) THEN RETURN false; END IF;
  -- The baseline (every census and external observation, ~9M identities) is rebuilt once per UTC day.
  -- Census rows that arrive later that day reach the totals through the overlay below.
  SELECT substring(revision from '^daily-v2:([0-9]+)$')::bigint INTO base_since
    FROM homepage_observation_base_version WHERE day=anchor AND revision LIKE 'daily-v2:%';
  IF base_since IS NULL THEN
    base_since := home_observation_epoch(computed_at);
    TRUNCATE homepage_observation_base,homepage_observation_base_histogram,homepage_observation_base_version;
    CREATE TEMP TABLE home_observation_baseline_rows (
      source_game text, identity uuid, days bigint, last_observed bigint, activity bigint[]
    ) ON COMMIT DROP;

    PERFORM home_observation_add_census_rows('home_observation_baseline_rows',anchor,earliest,0);

    INSERT INTO homepage_observation_base (source_game,identity,days,last_observed,activity)
    SELECT source_game,identity,bit_or(days),max(last_observed),home_observation_stamps_agg(activity)
    FROM home_observation_baseline_rows WHERE identity IS NOT NULL AND last_observed>0 AND last_observed<=home_observation_epoch(computed_at)
    GROUP BY source_game,identity;
    INSERT INTO homepage_observation_base_histogram
    SELECT source_game,days,count(*),max(last_observed) FROM homepage_observation_base GROUP BY 1,2;
    INSERT INTO homepage_observation_base_version VALUES (anchor,'daily-v2:'||base_since);
    ANALYZE homepage_observation_base;
  END IF;

  CREATE TEMP TABLE home_observation_live_rows (
    source_game text, identity uuid, days bigint, last_observed bigint, activity bigint[]
  ) ON COMMIT DROP;
  -- Census and external observations since the baseline was built (none right after a rebuild).
  PERFORM home_observation_add_census_rows('home_observation_live_rows',anchor,earliest,base_since);
  IF to_regclass('character_armory_profiles') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT p.source_game,home_observation_identity(p.source_game,p.region,p.realm_slug,p.name),
      home_observation_days(home_observation_epoch(p.last_login_at),anchor),
      home_observation_epoch(greatest(p.fetched_at,p.last_login_at)), home_observation_stamps(home_observation_epoch(p.last_login_at),anchor)
    FROM character_armory_profiles p
    UNION ALL
    SELECT s.source_game,home_observation_identity(s.source_game,s.region,p.realm_slug,p.name),
      home_observation_days((s.profile_json->>'last_login_timestamp')::bigint/1000,anchor),
      home_observation_epoch(s.snapshot_at), home_observation_stamps((s.profile_json->>'last_login_timestamp')::bigint/1000,anchor)
    FROM character_armory_snapshots s JOIN character_armory_profiles p USING (source_game,region,character_id)
    WHERE s.snapshot_at>=to_timestamp(earliest);
  END IF;
  IF to_regclass('forever_armory_profiles') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT 'forever',home_observation_identity('forever',p.region,'',p.full_name),
      home_observation_days(home_observation_epoch(p.last_login_at),anchor),
      home_observation_epoch(greatest(p.fetched_at,p.last_login_at)), home_observation_stamps(home_observation_epoch(p.last_login_at),anchor)
    FROM forever_armory_profiles p
    UNION ALL
    SELECT 'forever',home_observation_identity('forever',s.region,'',p.full_name),
      home_observation_days(home_observation_epoch(s.last_login_at),anchor),home_observation_epoch(s.snapshot_at), home_observation_stamps(home_observation_epoch(s.last_login_at),anchor)
    FROM forever_armory_snapshots s JOIN forever_armory_profiles p USING (region,character_id)
    WHERE s.snapshot_at>=to_timestamp(earliest);
  END IF;
  IF to_regclass('guild_roster_activity') IS NOT NULL AND to_regclass('guild_roster_snapshots') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT a.source_game,home_observation_identity(a.source_game,a.region,c #>> '{realm,slug}',c->>'name'),
      home_observation_days(home_observation_epoch(a.last_login_at),anchor),home_observation_epoch(a.last_login_at), home_observation_stamps(home_observation_epoch(a.last_login_at),anchor)
    FROM guild_roster_snapshots r CROSS JOIN LATERAL jsonb_array_elements(r.roster::jsonb->'members') member
    CROSS JOIN LATERAL (SELECT member->'character' c) m
    JOIN guild_roster_activity a ON a.source_game=r.source_game AND a.character_id=(c->>'id')::bigint
      AND a.region=substring(r.roster::jsonb #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/')
    WHERE r.source_game<>'forever';
  END IF;

  -- Roster and leaderboard listings and discoveries track a character but are not
  -- sightings: the day we fetched a list says nothing about when the player played.
  INSERT INTO home_observation_live_rows
  SELECT source_game,identity,0::bigint,observed_at, ARRAY[]::bigint[]
    FROM homepage_guild_observations;
  IF to_regclass('guild_roster_snapshots') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT r.source_game,k.identity,0::bigint,home_observation_epoch(r.stored_at), ARRAY[]::bigint[]
    FROM guild_roster_snapshots r CROSS JOIN LATERAL home_guild_member_keys(r.source_game,
      coalesce(substring(r.roster::jsonb #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/'),
        lower(r.roster::jsonb->>'region')),r.roster::jsonb->'members') k
    WHERE r.roster::jsonb #>> '{guild,id}' IS NOT NULL;
  END IF;
  IF to_regclass('forever_armory_guild_rosters') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT 'forever',k.identity,0::bigint,home_observation_epoch(r.fetched_at), ARRAY[]::bigint[]
    FROM forever_armory_guild_rosters r CROSS JOIN LATERAL home_guild_member_keys('forever',r.region,r.roster_json->'members') k;
  END IF;
  IF to_regclass('blizzard_character_discoveries') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT source,home_observation_identity(source,region,realm_key,name_key),
      0::bigint,home_observation_epoch(discovered_at), ARRAY[]::bigint[]
    FROM blizzard_character_discoveries;
  END IF;
  IF to_regclass('raiderio_character_discoveries') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT 'retail',home_observation_identity('retail',region,realm_key,name_key),
      0::bigint,home_observation_epoch(discovered_at), ARRAY[]::bigint[]
    FROM raiderio_character_discoveries;
  END IF;

  INSERT INTO home_observation_live_rows
  SELECT source_game,identity,0::bigint,observed_at, ARRAY[]::bigint[]
    FROM homepage_leaderboard_observations;
  IF to_regclass('sellers') IS NOT NULL THEN
    INSERT INTO home_observation_live_rows
    SELECT d.source_game,home_observation_identity(d.source_game,collection_region_at(s.game,t.stamp),
        CASE WHEN strpos(s.owner,'-')>0 THEN substr(s.owner,strpos(s.owner,'-')+1) ELSE
          regexp_replace(regexp_replace(s.game,'^realm:((us|eu|kr|tw|cn):[^:]+:)?',''), '-(Alliance|Horde|Neutral)$','') END,
        split_part(s.owner,'-',1)),
      home_observation_days(t.stamp,anchor),t.stamp, home_observation_stamps(t.stamp,anchor)
    FROM sellers s JOIN datasets d USING (game) CROSS JOIN LATERAL (
      SELECT s.first_seen stamp UNION ALL SELECT s.last_seen
      UNION ALL SELECT (h->>0)::bigint FROM jsonb_array_elements(s.hist::jsonb) h
    ) t WHERE s.game LIKE 'realm:%' AND s.owner <> '';
  END IF;

  -- Overlay API activity on the census baseline. Remove the old histogram entry
  -- when a character is present in both, then add its union of observation days.
  WITH live AS (
    SELECT source_game,identity,bit_or(days) days,max(last_observed) last_observed,home_observation_stamps_agg(activity) activity
    FROM home_observation_live_rows WHERE identity IS NOT NULL AND last_observed>0 AND last_observed<=home_observation_epoch(computed_at)
    GROUP BY 1,2
  ), merged AS MATERIALIZED (
    SELECT a.source_game,a.days|coalesce(b.days,0) days,b.days prior_days,a.last_observed,
      a.activity || coalesce(b.activity,ARRAY[]::bigint[]) activity,b.activity prior_activity
    FROM live a LEFT JOIN homepage_observation_base b USING (source_game,identity)
  ), histogram AS (
    SELECT source_game,days,n,last_observed FROM homepage_observation_base_histogram
    UNION ALL SELECT source_game,days,count(*),max(last_observed) FROM merged GROUP BY 1,2
    UNION ALL SELECT source_game,prior_days,-count(*),NULL::bigint FROM merged WHERE prior_days IS NOT NULL GROUP BY 1,2
  ), reduced AS MATERIALIZED (
    SELECT source_game,days,sum(n)::bigint n,max(last_observed) last_observed FROM histogram GROUP BY 1,2
  ), spans AS (
    SELECT source_game,sum(n)::bigint tracked,max(last_observed) last_observed
    FROM reduced GROUP BY 1
  ), rolling_histogram AS (
    SELECT source_game,home_observation_windows(activity,home_observation_epoch(computed_at)) windows,count(*)::bigint n
    FROM homepage_observation_base WHERE cardinality(activity)>0 GROUP BY 1,2
    UNION ALL
    SELECT source_game,home_observation_windows(activity,home_observation_epoch(computed_at)),count(*)::bigint
    FROM merged GROUP BY 1,2
    UNION ALL
    SELECT source_game,home_observation_windows(prior_activity,home_observation_epoch(computed_at)),-count(*)::bigint
    FROM merged WHERE prior_activity IS NOT NULL AND cardinality(prior_activity)>0 GROUP BY 1,2
  ), rolling AS (
    SELECT source_game,coalesce(sum(n) FILTER (WHERE (windows&1)<>0),0)::bigint seen_7d,
      coalesce(sum(n) FILTER (WHERE (windows&2)<>0),0)::bigint prior_7d
    FROM rolling_histogram GROUP BY 1
  ), daily AS (
    SELECT source_game,array_agg(n ORDER BY offset_day DESC) daily
    FROM (SELECT source_game,offset_day,coalesce(sum(n) FILTER (WHERE (days & (1::bigint << offset_day))<>0),0)::bigint n
      FROM reduced CROSS JOIN generate_series(0,13) offset_day GROUP BY 1,2) counts GROUP BY 1
  )
  INSERT INTO homepage_observation_stats
  SELECT s.source_game,s.tracked,coalesce(r.seen_7d,0),coalesce(r.prior_7d,0),d.daily,s.last_observed,computed_at
  FROM spans s JOIN daily d USING (source_game) LEFT JOIN rolling r USING (source_game)
  ON CONFLICT (source_game) DO UPDATE SET tracked=excluded.tracked,seen_7d=excluded.seen_7d,
    prior_7d=excluded.prior_7d,daily=excluded.daily,last_observed=excluded.last_observed,calculated_at=excluded.calculated_at;
  RETURN true;
END $$;
