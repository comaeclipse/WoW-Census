-- Shadow only. Install before enabling the consumer and freezing its cursor.
-- Statement transition tables retain both sides of moves, even after DELETE.
-- Use fixed projections only. Never interpolate source data or trigger arguments.
CREATE FUNCTION wc.rolling_capture() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE projection text; q text; changes text;
BEGIN
 IF NOT EXISTS (SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled)
 THEN RETURN NULL; END IF;
 CASE TG_TABLE_NAME
 WHEN 'character_identity' THEN
  projection:='SELECT edition,unnest(ARRAY[id,merged_into]) id FROM %s';
 WHEN 'legacy_identity' THEN
  projection:='SELECT source_game edition,id FROM %s';
 WHEN 'ingest_character_identity' THEN
  -- A new binding shadows a legacy owner. Deletion exposes it again.
  projection:='SELECT x.source_game edition,unnest(ARRAY[x.identity_id,l.id]) id
   FROM %s x LEFT JOIN wc.legacy_identity l USING(game,source_game,character_key)';
 WHEN 'characters','character_observations','character_location_observations' THEN
  projection:='SELECT x.source_game edition,coalesce(n.identity_id,l.id) id FROM %s x
   LEFT JOIN marketlens_import.ingest_character_identity n USING(game,source_game,character_key)
   LEFT JOIN wc.legacy_identity l USING(game,source_game,character_key)';
 WHEN 'character_armory_snapshots' THEN
  projection:='SELECT p.source_game edition,p.identity_id id FROM %s x
   JOIN marketlens_import.character_armory_profiles p USING(source_game,region,character_id)';
 WHEN 'forever_armory_snapshots' THEN
  projection:='SELECT ''forever'' edition,p.identity_id id FROM %s x
   JOIN marketlens_import.forever_armory_profiles p USING(region,character_id)';
 WHEN 'ingest_seller_history' THEN
  projection:='SELECT p.source_game edition,p.identity_id id FROM %s x
   JOIN marketlens_import.ingest_seller_observations p USING(source_game,game,owner,observed_at)';
 WHEN 'external_who_batches' THEN
  projection:='SELECT ''forever'' edition,p.identity_id id FROM %s x
   JOIN marketlens_import.external_who_sightings p USING(scope_id,batch_id)';
 WHEN 'forever_armory_profiles','external_classicplus_characters','external_tw_characters',
      'external_verified_characters','external_who_sightings' THEN
  projection:='SELECT ''forever'' edition,identity_id id FROM %s';
 WHEN 'character_armory_profiles','character_inspects','ingest_guild_member_observations',
      'ingest_seller_observations' THEN
  projection:='SELECT source_game edition,identity_id id FROM %s';
 ELSE RAISE EXCEPTION 'unknown rolling source %', TG_TABLE_NAME;
 END CASE;
 changes:=concat_ws(' UNION ALL ',
  CASE WHEN TG_OP<>'INSERT' THEN format(projection,'rolling_old') END,
  CASE WHEN TG_OP<>'DELETE' THEN format(projection,'rolling_new') END);
 q:='INSERT INTO wc.feed_pending AS f(consumer,kind,edition,key)
  SELECT DISTINCT ''rolling_activity'',''rolling_identity'',edition,id::text FROM ('||changes||') s
  WHERE id>0 ORDER BY 3,4 ON CONFLICT(consumer,kind,edition,key)
  DO UPDATE SET version=f.version+1,changed_at=now()';
 EXECUTE q;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.rolling_capture() FROM PUBLIC;

DO $$
DECLARE tbl regclass;
BEGIN
 FOREACH tbl IN ARRAY ARRAY[
  'wc.character_identity','wc.legacy_identity','marketlens_import.ingest_character_identity',
  'marketlens_import.characters','marketlens_import.character_observations',
  'marketlens_import.character_location_observations','marketlens_import.character_armory_profiles',
  'marketlens_import.character_armory_snapshots','marketlens_import.forever_armory_profiles',
  'marketlens_import.forever_armory_snapshots','marketlens_import.character_inspects',
  'marketlens_import.external_classicplus_characters','marketlens_import.external_tw_characters',
  'marketlens_import.external_verified_characters','marketlens_import.external_who_sightings',
  'marketlens_import.external_who_batches','marketlens_import.ingest_guild_member_observations',
  'marketlens_import.ingest_seller_observations','marketlens_import.ingest_seller_history'
 ]::regclass[] LOOP
  EXECUTE format('CREATE TRIGGER rolling_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS rolling_new
   FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_capture()',tbl);
  EXECUTE format('CREATE TRIGGER rolling_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS rolling_old NEW TABLE AS rolling_new
   FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_capture()',tbl);
  EXECUTE format('CREATE TRIGGER rolling_del AFTER DELETE ON %s REFERENCING OLD TABLE AS rolling_old
   FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_capture()',tbl);
 END LOOP;
END $$;
