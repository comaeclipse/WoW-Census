CREATE TABLE IF NOT EXISTS marketlens_import.armory_census_checked(
 source_game text NOT NULL,region text NOT NULL,character_id bigint NOT NULL,
 added boolean NOT NULL,checked_at timestamptz NOT NULL,PRIMARY KEY(source_game,region,character_id));
CREATE TABLE IF NOT EXISTS marketlens_import.armory_census_games(game text PRIMARY KEY);
CREATE TABLE IF NOT EXISTS marketlens_import.hourly_armory_cache(path text PRIMARY KEY,queued_at timestamptz NOT NULL DEFAULT now());
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_census_checked,marketlens_import.armory_census_games,marketlens_import.hourly_armory_cache TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_census_checked,marketlens_import.armory_census_games,marketlens_import.hourly_armory_cache TO wc_worker,wc_web;

-- The fresh function depends on characters, so fixture/source schema replacement
-- drops it with CASCADE as expected by the legacy writer.
-- Fresh native databases need the legacy provenance functions that the census
-- worker calls. A staging/live copy already has its richer definitions: retain it.
CREATE TABLE IF NOT EXISTS marketlens_import.collection_key_regions(
 game text NOT NULL,source_game text NOT NULL,region text NOT NULL,since bigint NOT NULL,
 region_id integer,realm_id integer,conflicts text,updated_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(game,source_game));
GRANT SELECT ON marketlens_import.collection_key_regions TO wc_worker,wc_ingest,wc_maint,wc_web;
DO $setup$ BEGIN
 IF to_regprocedure('marketlens_import.collection_key_region(text,bigint)') IS NULL THEN
  EXECUTE $fn$CREATE FUNCTION marketlens_import.collection_key_region(collection_game text,observed_at bigint)
  RETURNS text LANGUAGE sql STABLE AS $body$SELECT region FROM marketlens_import.collection_key_regions WHERE game=collection_game AND since<=observed_at AND coalesce(conflicts,'')='' ORDER BY source_game LIMIT 1$body$$fn$;
 END IF;
 IF to_regprocedure('marketlens_import.collection_region_at(text,bigint)') IS NULL THEN
  EXECUTE $fn$CREATE OR REPLACE FUNCTION marketlens_import.collection_region_at(
  collection_game text, observed_at bigint
) RETURNS text LANGUAGE sql IMMUTABLE BEGIN ATOMIC
  SELECT CASE
    WHEN collection_game ~ '^realm:(us|eu|kr|tw|cn):'
      THEN split_part(collection_game, ':', 2)
    WHEN collection_game ~ '^house:(us|eu|kr|tw|cn):'
      THEN split_part(collection_game, ':', 2)
    WHEN collection_game = 'realm:Illidan-Alliance'
      AND observed_at BETWEEN 1793814297 AND 1793814552 THEN 'eu'
    WHEN collection_game = 'realm:Illidan-Horde'
      AND observed_at BETWEEN 1793813250 AND 1793814072 THEN 'eu'
    WHEN marketlens_import.collection_key_region(collection_game, observed_at) IS NOT NULL
      THEN marketlens_import.collection_key_region(collection_game, observed_at)
    -- User-confirmed US reporting convention includes Oceanic Frostmourne and Remulos.
    WHEN collection_game IN ('realm:Classic Beta PvP 2-Alliance', 'realm:Classic Beta PvP 2-Horde',
                             'realm:Westfall-Alliance', 'realm:Westfall-Horde',
                             'realm:Frostmourne-Alliance', 'realm:Frostmourne-Horde',
                             'realm:Zul''jin-Alliance', 'realm:Zul''jin-Horde',
                             'realm:Rattlegore-Alliance', 'realm:Rattlegore-Horde',
                             'realm:Nightslayer-Alliance', 'realm:Hellscream-Alliance', 'realm:Hellscream-Horde',
                             'realm:Dalaran-Alliance', 'realm:Dalaran-Horde',
                             'realm:Wildhammer-Alliance', 'realm:Wildhammer-Horde',
                             'realm:Nesingwary-Alliance', 'realm:Nesingwary-Horde',
                             'realm:Mal''Ganis-Alliance', 'realm:Remulos-Alliance', 'realm:Remulos-Horde',
                             -- Retail legacy keys whose observed home realms resolve to US.
                             'realm:Illidan-Horde', 'realm:Fizzcrank-Horde',
                             'realm:Tichondrius-Horde', 'realm:Drenden-Alliance',
                             'realm:Quel''Thalas-Horde', 'realm:Sargeras-Alliance', 'realm:Sargeras-Horde',
                             'realm:Dreamscythe-Alliance', 'realm:Dreamscythe-Horde',
                             'realm:Mankrik-Alliance', 'realm:Mankrik-Horde',
                             'realm:Doomhowl-Alliance', 'realm:Doomhowl-Horde',
                             'realm:Pagle-Alliance', 'realm:Pagle-Horde',
                             'realm:Illidan-Alliance',
                             'realm:Wild Growth-Alliance', 'realm:Wild Growth-Horde',
                             -- Retail 2026-10-31: cross-realm guilds are US (Zul'jin, Emerald Dream,
                             -- Tichondrius); Ragnaros is the Latin American realm (Quel'Thalas, Spanish guilds).
                             'realm:Thrall-Alliance', 'realm:Thrall-Horde', 'realm:Mal''Ganis-Horde',
                             'realm:Ragnaros-Alliance', 'realm:Ragnaros-Horde',
                             -- Retail 2026-11-02: Area 52 (Stormrage, Zul'jin guilds); Spinebreaker
                             -- is the US realm connected to Wildhammer (Wildhammer, Hellscream guilds).
                             'realm:Area 52-Alliance', 'realm:Area 52-Horde',
                             'realm:Spinebreaker-Alliance', 'realm:Spinebreaker-Horde',
                             'realm:Gorefiend-Alliance', 'realm:Gorefiend-Horde',
                             -- Not the German realm the eu:retail:Tichondrius keys name: these
                             -- guilds are Area 52, Stormrage, Illidan.
                             'realm:Tichondrius-Alliance',
                             -- 2026-11-02, from check-collection-regions.py. Retail: Stormrage, Skullcrusher
                             -- and Moon Guard characters are from US connected realms (Area 52, Eonar, Velen);
                             -- the Illidan AH key's scans fall inside the US Illidan-Horde sweeps.
                             'realm:Illidan', 'realm:Moon Guard-Alliance',
                             'realm:Stormrage-Alliance', 'realm:Stormrage-Horde',
                             'realm:Skullcrusher-Alliance', 'realm:Skullcrusher-Horde',
                             -- Classic Era Ashkandi (Mankrik, Westfall, Pagle guilds); MoP Classic
                             -- Immerseus and Nazgrim (Pagle, Galakras, Lei Shen guilds).
                             'realm:Ashkandi-Alliance', 'realm:Ashkandi-Horde',
                             'realm:Immerseus-Alliance', 'realm:Immerseus-Horde',
                             'realm:Nazgrim-Alliance', 'realm:Nazgrim-Horde',
                             -- CAMWOW realm labels identify their collection region.
                             'realm:CAMWOW US2 Realm 7 PvE-Horde',
                             'realm:CAMWOW US2 Realm 11 RP-Horde',
                             'realm:CAMWOW US2 Realm 3 PvE-Alliance')
      THEN 'us'
    WHEN collection_game IN ('realm:Draenor-Alliance', 'realm:Draenor-Horde',
                             'realm:Lordaeron-Alliance', 'realm:Kilrogg-Horde',
                             'realm:Chants éternels-Horde',
                             -- TBC Anniversary Thunderstrike is EU only; 8,040 of these
                             -- characters were also seen by the EU-labelled WoWCensus scans.
                             'realm:Thunderstrike-Alliance', 'realm:Thunderstrike-Horde',
                             -- Retail 2026-10-31: cross-realm guilds are EU (Silvermoon, Draenor, Doomhammer).
                             'realm:Kazzak-Alliance', 'realm:Kazzak-Horde',
                             'realm:Twisting Nether-Alliance', 'realm:Twisting Nether-Horde',
                             -- 2026-11-02: Classic Era Nethergarde Keep (Pyrewood Village, Mirage Raceway
                             -- guilds); EU-only TBC Anniversary Spineshatter and Hardcore Soulseeker.
                             'realm:Nethergarde Keep-Alliance', 'realm:Nethergarde Keep-Horde',
                             'realm:Spineshatter-Horde',
                             'realm:Soulseeker-Alliance', 'realm:Soulseeker-Horde',
                             'realm:CAMWOW EU4 Realm 3 PvE-Horde',
                             'realm:CAMWOW EU5 Realm 1 PvE-Alliance')
      THEN 'eu'
    WHEN collection_game = 'realm:語風-Horde' THEN 'tw'
    WHEN observed_at > 0 AND observed_at < 1792213200 THEN 'us'
    ELSE NULL
  END
FROM (SELECT 1 UNION ALL SELECT 1 FROM marketlens_import.characters WHERE false) native_source_dependency; END;$fn$;
 END IF;
END $setup$;
