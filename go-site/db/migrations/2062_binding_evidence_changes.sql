-- An unchanged re-import cannot improve an unbound source decision.
-- Compare only the keys and resolver inputs. Never compare JSON payloads.
CREATE FUNCTION wc.binding_evidence_changed(src text,a anyelement,b anyelement)
RETURNS boolean LANGUAGE plpgsql IMMUTABLE SET search_path=pg_catalog,wc AS $$
BEGIN
 IF a.identity_id IS DISTINCT FROM b.identity_id THEN RETURN true; END IF;
 CASE src
 WHEN 'character_armory_profiles' THEN
  RETURN (a.source_game,a.region,a.character_id,a.name,a.realm_name,a.class_name,a.race_name,a.last_login_at)
      IS DISTINCT FROM (b.source_game,b.region,b.character_id,b.name,b.realm_name,b.class_name,b.race_name,b.last_login_at);
 WHEN 'character_inspects' THEN
  RETURN (a.source_game,a.guid,a.captured_at,a.name,a.realm,a.class_file,a.race,a.game,a.character_key)
      IS DISTINCT FROM (b.source_game,b.guid,b.captured_at,b.name,b.realm,b.class_file,b.race,b.game,b.character_key);
 WHEN 'forever_armory_profiles' THEN
  RETURN (a.region,a.character_id,a.full_name,a.class_name,a.race_name,a.faction,a.public_id,a.last_login_at)
      IS DISTINCT FROM (b.region,b.character_id,b.full_name,b.class_name,b.race_name,b.faction,b.public_id,b.last_login_at);
 WHEN 'external_verified_characters' THEN
  RETURN (a.region,a.name,a.blizzard_character_id,a.realm_id_observed,a.class,a.race,a.faction,a.last_login_at)
      IS DISTINCT FROM (b.region,b.name,b.blizzard_character_id,b.realm_id_observed,b.class,b.race,b.faction,b.last_login_at);
 WHEN 'external_classicplus_characters' THEN
  RETURN (a.source_sha256,a.name,a.class_raw,a.race_raw,a.last_seen_day)
      IS DISTINCT FROM (b.source_sha256,b.name,b.class_raw,b.race_raw,b.last_seen_day);
 WHEN 'external_who_sightings' THEN
  RETURN (a.source_sha256,a.scope_id,a.batch_id,a.name,a.class,a.race)
      IS DISTINCT FROM (b.source_sha256,b.scope_id,b.batch_id,b.name,b.class,b.race);
 WHEN 'external_tw_characters' THEN
  RETURN (a.region,a.slug,a.name,a.class,a.race,a.first_seen,a.last_seen)
      IS DISTINCT FROM (b.region,b.slug,b.name,b.class,b.race,b.first_seen,b.last_seen);
 ELSE RETURN true;
 END CASE;
END $$;
REVOKE ALL ON FUNCTION wc.binding_evidence_changed(text,anyelement,anyelement) FROM PUBLIC;

DO $ddl$
DECLARE f regprocedure; orig text; body text;
BEGIN
 FOREACH f IN ARRAY ARRAY['wc.binding_changed()'::regprocedure,'wc.binding_peer()'::regprocedure] LOOP
  orig:=pg_get_functiondef(f);
  body:=replace(orig,'BEGIN', $new$BEGIN
 IF TG_OP='UPDATE' THEN
  IF NOT wc.binding_evidence_changed(TG_TABLE_NAME,OLD,NEW) THEN RETURN NULL; END IF;
 END IF;$new$);
  IF body=orig OR (length(orig)-length(replace(orig,'BEGIN','')))<>5 THEN RAISE EXCEPTION 'trigger body drift';END IF;
  EXECUTE body;
 END LOOP;
END $ddl$;
