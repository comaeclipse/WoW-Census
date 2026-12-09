<?php
// PostgreSQL regression fixtures. All tables are temporary and the transaction rolls back.
// php tools/test-guild-roster-queries.php (ML_DB_* overrides the local Laragon defaults).
declare(strict_types=1);

putenv('ML_APCU_CACHE=0');
require dirname(__DIR__) . '/laragon-php/src/bootstrap.php';

function same(mixed $expected, mixed $actual, string $label): void {
  if ($expected !== $actual) throw new RuntimeException($label . ': ' . json_encode(['expected' => $expected, 'actual' => $actual]));
  echo "PASS $label\n";
}

$db = Db::pdo();
$db->beginTransaction();
try {
  // PostgreSQL does not resolve functions in pg_temp. An isolated, rolled-back
  // schema holds the region helper; application schemas stay off the search path.
  $schema = 'guild_roster_test_' . bin2hex(random_bytes(6));
  $db->exec("CREATE SCHEMA $schema; SET LOCAL search_path TO $schema, pg_temp, public");
  $db->exec("CREATE TEMP TABLE character_armory_profiles (
    source_game text, region text, character_id bigint, public_id text, class_id int, last_login_at timestamptz);
    CREATE TEMP TABLE forever_armory_profiles (region text, character_id bigint, last_login_at timestamptz);
    CREATE TEMP TABLE guild_roster_activity (source_game text, region text, character_id bigint, last_login_at timestamptz);
    CREATE TEMP TABLE characters (source_game text, game text, name text, realm text, last_seen bigint);
    CREATE TEMP TABLE character_armory_slim (source_game text, region text, character_id bigint, snapshot_at timestamptz, specializations jsonb);
    CREATE TEMP TABLE character_armory_snapshots (source_game text, region text, character_id bigint, snapshot_at timestamptz, specializations_json jsonb);
    CREATE TEMP TABLE guild_roster_snapshots (source_game text, guild_id text, stored_at timestamptz, roster jsonb);
    CREATE TEMP TABLE census_cache_meta (version text);
    CREATE FUNCTION $schema.collection_region_at(game text, seen bigint) RETURNS text
      LANGUAGE sql IMMUTABLE AS 'SELECT split_part(game, '':'', 2)';");

  $cutoff = strtotime(GUILD_ACTIVITY_START);
  $profile = $db->prepare('INSERT INTO character_armory_profiles VALUES (?,?,?,?,?,to_timestamp(?))');
  $login = $db->prepare('INSERT INTO guild_roster_activity VALUES (?,?,?,to_timestamp(?))');
  $sighting = $db->prepare('INSERT INTO characters VALUES (?,?,?,?,?)');
  $members = [];
  foreach (range(1, 12) as $id) $members[] = ['region' => 'us', 'character_id' => $id, 'name_key' => "member$id", 'realm_key' => 'testrealm'];
  $profile->execute(['retail', 'us', 1, '1', 8, $cutoff + 10]); // profile only
  $login->execute(['retail', 'us', 2, $cutoff + 20]); // activity only
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member3', 'Test Realm', $cutoff + 30]); // census only
  $profile->execute(['retail', 'us', 4, '4', 8, $cutoff + 40]);
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member4', 'Test Realm', $cutoff + 41]); // census newer
  $profile->execute(['retail', 'us', 5, '5', 8, $cutoff + 50]);
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member5', 'Test Realm', $cutoff + 49]); // census older
  $sighting->execute(['retail', 'realm:eu:retail:test', 'Member6', 'Test Realm', $cutoff + 60]); // wrong region
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member7', 'Other Realm', $cutoff + 70]); // wrong realm
  $profile->execute(['retail', 'us', 8, '8', 8, $cutoff - 1]); // inactive
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member9', 'Test Realm', $cutoff]); // inclusive cutoff
  $profile->execute(['retail', 'us', 10, '10', 8, $cutoff + 100]);
  $login->execute(['retail', 'us', 10, $cutoff + 102]);
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member10', 'Test Realm', $cutoff + 101]); // activity beats both
  $profile->execute(['retail', 'us', 11, '11', 8, $cutoff + 110.6]);
  $sighting->execute(['retail', 'realm:us:retail:test', 'Member11', 'Test Realm', $cutoff + 110]); // fractional login rounding
  $profile->execute(['classic', 'us', 12, '12', 8, $cutoff + 120]); // wrong edition
  $sighting->execute(['classic', 'realm:us:classic:test', 'Member12', 'Test Realm', $cutoff + 120]);
  $expected = ['us:1' => $cutoff + 10, 'us:2' => $cutoff + 20, 'us:3' => $cutoff + 30,
    'us:4' => $cutoff + 41, 'us:5' => $cutoff + 50, 'us:9' => $cutoff, 'us:10' => $cutoff + 102, 'us:11' => $cutoff + 111];
  $actual = guild_roster_member_activity('retail', $members);
  ksort($expected); ksort($actual);
  same($expected, $actual, 'activity preserves census, login, cutoff, region, realm and edition rules');
  same([], guild_roster_member_activity('retail', []), 'empty activity request');
  $sighting->execute(['forever', 'realm:us:forever:test', 'Member3', 'Other Realm', $cutoff + 130]);
  same(['us:3' => $cutoff + 130], guild_roster_member_activity('forever', [$members[2]]), 'Forever census activity ignores realm');
  $db->exec('INSERT INTO forever_armory_profiles VALUES (\'us\',3,to_timestamp(' . ($cutoff + 140) . '))');
  same(['us:3' => $cutoff + 140], guild_roster_member_activity('forever', [$members[2]]), 'Forever profile wins over older sightings');

  $slim = $db->prepare('INSERT INTO character_armory_slim VALUES (?,?,?,CAST(? AS timestamptz),CAST(? AS jsonb))');
  $raw = $db->prepare('INSERT INTO character_armory_snapshots VALUES (?,?,?,CAST(? AS timestamptz),CAST(? AS jsonb))');
  $spec = fn(string $name) => json_encode(['active_specialization' => ['name' => $name]]);
  $slim->execute(['retail', 'us', 1, '2026-12-01', $spec('Fire')]);
  $slim->execute(['retail', 'us', 1, '2026-12-02', $spec('Frost')]);
  $slim->execute(['retail', 'us', 1, '2026-12-03', null]); // latest non-null, not latest snapshot
  $slim->execute(['retail', 'us', 4, '2026-12-02', $spec('Frost')]);
  $slim->execute(['retail', 'us', 5, '2026-12-01', $spec('Fire')]);
  $slim->execute(['retail', 'us', 5, '2026-12-02', '{}']); // missing name must not resurrect the older spec
  $slim->execute(['retail', 'eu', 1, '2026-12-04', $spec('Arcane')]); // wrong region
  $raw->execute(['retail', 'us', 1, '2026-12-05', $spec('Arcane')]); // Retail must use slim only
  $guild = ['officialRoster' => true, 'members' => [['one', 80, null, 'MAGE', null, $cutoff, '/retail/characters/1/'],
    ['four', 80, null, 'MAGE', null, $cutoff, '/retail/characters/4/'],
    ['five', 80, null, 'MAGE', null, $cutoff, '/retail/characters/5/'],
    ['duplicate link', 80, null, 'MAGE', null, $cutoff, '/retail/characters/1/']]];
  same([['MAGE', 'Frost', 2]], classic_guild_armory_specs('retail', $guild), 'Retail latest non-null slim spec, region isolation and deduplicated member links');
  $profile->execute(['mop-classic', 'us', 1, '1', 6, $cutoff]);
  $raw->execute(['mop-classic', 'us', 1, '2026-12-01', $spec('Blood')]);
  $raw->execute(['mop-classic', 'us', 1, '2026-12-02', $spec('Frost')]);
  same([['DEATHKNIGHT', 'Frost', 1]], classic_guild_armory_specs('mop-classic', $guild), 'MoP active spec uses raw snapshots');
  $profile->execute(['classic', 'us', 1, '1', 8, $cutoff]);
  $raw->execute(['classic', 'us', 1, '2026-12-01', json_encode(['specialization_groups' => [
    ['is_active' => false, 'specializations' => [['specialization_name' => 'Arcane', 'spent_points' => 60]]],
    ['is_active' => true, 'specializations' => [['specialization_name' => 'Fire', 'spent_points' => 10], ['specialization_name' => 'Frost', 'spent_points' => 41]]]
  ]])]);
  same([['MAGE', 'Frost', 1]], classic_guild_armory_specs('classic', $guild), 'Classic still selects highest-point tree in the active build');
  same(null, classic_guild_armory_specs('retail', ['officialRoster' => true, 'members' => []]), 'empty specialization request');

  $db->exec("INSERT INTO census_cache_meta VALUES ('2026-12-01T00:00:00Z+2026-12-02T00:00:00Z');
    INSERT INTO guild_roster_snapshots VALUES ('retail','test','2026-12-01T01:00:00Z','{\"armory_refresh_utc\":\"2026-12-01T01:00:00Z\"}')");
  same(true, guild_has_unpublished_armory_refresh('retail', 'test'), 'published revision suffix is excluded from refresh timestamp');
  same(false, guild_has_unpublished_armory_refresh('retail', 'missing'), 'missing guild refresh');

  // Exercise the actual roster entry point, including its catalog fallback.
  putenv('ML_CENSUS_PUBLISHED=1'); putenv('ML_PROFILE=1'); putenv('ML_APCU_CACHE=0');
  $db->exec("ALTER TABLE character_armory_profiles ADD name text, ADD realm_name text, ADD realm_slug text,
      ADD level int, ADD race_name text, ADD guild_name text, ADD faction text, ADD profile_json jsonb;
    CREATE TEMP TABLE datasets (game text, source_game text);
    CREATE TEMP TABLE census_guilds (source_game text, cgame text, guild text, id text, legacy_id text);
    CREATE TEMP TABLE census_characters (source_game text, cgame text, guild text, character_key text, name text,
      level int, race text, class_file text, zone text, realm text, first_seen bigint, last_seen bigint, rn bigint);
    CREATE TEMP TABLE blizzard_guild_rosters (source_game text, region text, realm_key text, name_key text,
      faction text, members jsonb, fetched_at timestamptz);
    CREATE TEMP TABLE armory_guild_catalog (source_game text, region text, realm_name text, guild_name text, faction text);
    INSERT INTO datasets VALUES ('realm:us:retail:Test Realm-Horde','retail');");
  $game = 'realm:us:retail:Test Realm-Horde';
  $id = guild_id('retail', $game, 'Query Test');
  $insertGuild = $db->prepare('INSERT INTO census_guilds VALUES (?,?,?,?,?)');
  $insertGuild->execute(['retail', $game, 'Query Test', $id, $id]);
  $insertMember = $db->prepare('INSERT INTO census_characters VALUES (?,?,?,NULL,?,80,\'Orc\',\'MAGE\',NULL,\'Test Realm\',?,?,1)');
  $insertMember->execute(['retail', $game, 'Query Test', 'FixtureMember', $cutoff, $cutoff + 200]);
  Db::$profile = [];
  $roster = guild_roster('retail', $id);
  same('Query Test', $roster['name'], 'indexed guild resolves');
  same(1, count($roster['members']), 'indexed guild retains census member');
  same([], array_values(array_filter(Db::$profile, fn($q) => str_contains($q[1], 'FROM armory_guild_catalog'))), 'resolved guild never loads edition-wide catalog');

  $db->exec("INSERT INTO armory_guild_catalog VALUES ('retail','us','Test Realm','Imported Only','Horde'),
    ('retail','us','Test Realm','Indexed Without Members','Horde')");
  $importedId = guild_id('retail', $game, 'Imported Only');
  same('Imported Only', guild_roster('retail', $importedId)['name'], 'imported-only guild remains available before census publication');
  $orphanId = guild_id('retail', $game, 'Indexed Without Members');
  $insertGuild->execute(['retail', $game, 'Indexed Without Members', $orphanId, $orphanId]);
  same('Indexed Without Members', guild_roster('retail', $orphanId)['name'], 'catalog fallback preserves indexed guild with no census members');
  same(null, guild_roster('retail', '000000000000'), 'unknown guild remains missing');
} finally {
  $db->rollBack();
}
