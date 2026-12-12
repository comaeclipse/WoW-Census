-- Diagnostic sample only. Missing bindings are a stop signal. A clean
-- sample does not certify parity. Run on the Go cluster in read-only mode.
WITH sample AS (
 SELECT 'verified' src,identity_id,last_login_at stamp
 FROM marketlens_import.external_verified_characters TABLESAMPLE SYSTEM(0.5) REPEATABLE(42)
 UNION ALL SELECT 'forever_profile',identity_id,last_login_at
 FROM marketlens_import.forever_armory_profiles TABLESAMPLE SYSTEM(0.5) REPEATABLE(42)
 UNION ALL SELECT 'classicplus',identity_id,last_seen_day::timestamp AT TIME ZONE 'UTC'
 FROM marketlens_import.external_classicplus_characters TABLESAMPLE SYSTEM(0.5) REPEATABLE(42)
 UNION ALL SELECT 'armory_profile',identity_id,last_login_at
 FROM marketlens_import.character_armory_profiles TABLESAMPLE SYSTEM(0.5) REPEATABLE(42)
 UNION ALL SELECT 'who',s.identity_id,b.last_observed_at
 FROM marketlens_import.external_who_sightings s TABLESAMPLE SYSTEM(1) REPEATABLE(42)
 JOIN marketlens_import.external_who_batches b USING(scope_id,batch_id)
)
SELECT src,count(*) sampled,count(identity_id) bound,
 count(*) FILTER (WHERE identity_id IS NULL AND stamp IS NOT NULL) unbound_with_activity,
 count(*) FILTER (WHERE identity_id IS NULL AND (stamp AT TIME ZONE 'UTC')::date
 BETWEEN (now() AT TIME ZONE 'UTC')::date-59 AND (now() AT TIME ZONE 'UTC')::date) unbound_60d
FROM sample GROUP BY src ORDER BY src;
