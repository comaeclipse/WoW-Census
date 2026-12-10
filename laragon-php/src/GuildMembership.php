<?php
declare(strict_types=1);

// Midnight in America/Chicago. This date applies to every edition.
const GUILD_ACTIVITY_START = '2026-09-23T05:00:00Z';
const GUILD_ACTIVITY_LABEL = 'September 23, 2026';

function guild_roster_character_key(string $source, array $character): array {
  $forever = $source === 'forever';
  $name = $forever ? trim($character['name_search'] ?? (($character['name'] ?? '') . ' ' . ($character['surname'] ?? ''))) : ($character['name'] ?? '');
  $realm = $character['realm']['slug'] ?? $character['realm']['name'] ?? '';
  return [$name, $forever ? '' : guild_realm_key($realm)];
}

/** Resolve activity even when the roster member has no published Armory page. */
function guild_roster_member_activity(string $source, array $members): array {
  if (!$members) return [];
  $forever = $source === 'forever';
  $profile = $forever ? 'forever_armory_profiles' : 'character_armory_profiles';
  $profileSource = $forever ? '' : 'AND p.source_game=?';
  $censusRealm = $forever ? '' : "AND regexp_replace(lower(c.realm), '[^[:alnum:]]', '', 'g')=r.realm_key";
  $cutoff = strtotime(GUILD_ACTIVITY_START);
  $params = [json_encode(array_values($members), JSON_THROW_ON_ERROR)];
  if (!$forever) $params[] = $source;
  array_push($params, $source, $source, $cutoff, $cutoff);
  $rows = Db::uncached("WITH requested AS (
      SELECT * FROM jsonb_to_recordset(CAST(? AS jsonb)) r(region text, character_id bigint, name_key text, realm_key text)
    ), activity AS (
      SELECT r.region, r.character_id,
        greatest(extract(epoch FROM p.last_login_at), extract(epoch FROM v.last_login_at), sighting.last_seen)::bigint AS last_seen
      FROM requested r
      LEFT JOIN $profile p ON p.region=r.region AND p.character_id=r.character_id $profileSource
      LEFT JOIN guild_roster_activity v ON v.source_game=? AND v.region=r.region AND v.character_id=r.character_id
      LEFT JOIN LATERAL (
        SELECT c.last_seen FROM characters c
        WHERE c.source_game=? AND lower(c.name)=r.name_key AND c.last_seen>=?
          -- Only a newer sighting can change greatest() below. This bounds the
          -- existing name/last_seen index scan without changing last-seen dates.
          AND c.last_seen > greatest(extract(epoch FROM p.last_login_at),
            extract(epoch FROM v.last_login_at), '-infinity'::numeric)
          AND collection_region_at(c.game,c.last_seen)=r.region $censusRealm
        ORDER BY c.last_seen DESC LIMIT 1
      ) sighting ON true
    )
    SELECT region,character_id,last_seen FROM activity WHERE last_seen>=?", $params);
  $activity = [];
  foreach ($rows as $r) $activity[$r['region'] . ':' . $r['character_id']] = (int)$r['last_seen'];
  return $activity;
}

function guild_collect_roster_activity(string $source, string $region, array $roster, array &$requested): array {
  $keys = [];
  foreach ($roster as $member) {
    $character = $member['character'] ?? [];
    $id = (int)($character['id'] ?? 0);
    [$name, $realm] = guild_roster_character_key($source, $character);
    if (!$id || $name === '') continue;
    $key = "$region:$id";
    $keys[$key] = true;
    $requested[$key] ??= ['region' => $region, 'character_id' => $id, 'name_key' => mb_strtolower($name), 'realm_key' => $realm];
  }
  return $keys;
}

function guild_realm_key(string $realm): string {
  return preg_replace('/[^\p{L}\p{N}]/u', '', mb_strtolower($realm));
}

/** A stored Blizzard roster includes characters without a WoWCensus profile. */
function guild_blizzard_identity(string $source, array $guild): ?array {
  if (!preg_match('/^(?:forever:)?(us|eu|kr|tw):/i', (string)$guild['realm'], $match)
      && !preg_match('/^forever:(us|eu|kr|tw):/i', $guild['scope'] ?? '', $match)) return null;
  [$name, $home] = array_pad(explode('-', $guild['name'], 2), 2, null);
  return [strtolower($match[1]), $source === 'forever' ? '' : guild_realm_key($home ?? preg_replace('/ \([A-Z]{2}\)$/', '', realm_name($guild['realm']))),
    mb_strtolower($name), $guild['faction']];
}

function guild_official_roster(string $source, array $guild, string $region): ?array {
  try {
    $params = [$source, $guild['id']];
    $match = '';
    if ($source !== 'forever' && ($identity = guild_blizzard_identity($source, $guild))) {
      $match = " OR (substring(roster::jsonb #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/')=?
        AND regexp_replace(lower(roster::jsonb #>> '{guild,realm,slug}'), '[^[:alnum:]]', '', 'g')=?
        AND lower(roster::jsonb #>> '{guild,name}')=? AND roster::jsonb #>> '{guild,faction,name}'=?)";
      array_push($params, ...$identity);
    }
    $row = Db::first("SELECT roster::jsonb->'members' AS members, stored_at AS fetched_at FROM guild_roster_snapshots
      WHERE source_game=? AND (guild_id=?$match) AND roster::jsonb #>> '{guild,id}' IS NOT NULL
        AND jsonb_typeof(roster::jsonb->'members')='array'
      ORDER BY stored_at DESC LIMIT 1", $params);
    if (!$row && $source === 'forever') {
      $row = Db::first("SELECT roster_json->'members' AS members, fetched_at FROM forever_armory_guild_rosters
        WHERE region=? AND guild_slug=? AND roster_json #>> '{guild,faction,name}'=?
        ORDER BY fetched_at DESC LIMIT 1", [$region, mb_strtolower(str_replace(' ', '-', guild_display_name($guild['name']))), $guild['faction']]);
    }
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    return null;
  }
  try {
    $identity = guild_blizzard_identity($source, $guild);
    $automatic = $identity ? Db::first("SELECT members, fetched_at FROM blizzard_guild_rosters
      WHERE source_game=? AND region=? AND realm_key=? AND name_key=? AND faction=?", [$source, ...$identity]) : null;
    if ($automatic && (!$row || strtotime($automatic['fetched_at']) > strtotime($row['fetched_at']))) $row = $automatic;
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
  }
  return $row ? json_decode($row['members'], true, flags: JSON_THROW_ON_ERROR) : null;
}

/** Show roster members with recorded activity. Use recorded guild membership when a roster is unavailable. */
function guild_apply_membership(string $source, array $guild): array {
  $cutoff = strtotime(GUILD_ACTIVITY_START);
  $guild['members'] = array_values(array_filter($guild['members'], fn($member) => (int)($member[5] ?? 0) >= $cutoff));
  $guild['lastT'] = $guild['members'] ? max(array_column($guild['members'], 5)) : 0;
  $identity = guild_blizzard_identity($source, $guild);
  if (!$identity) return $guild;
  [$region, $home] = $identity;
  $official = guild_official_roster($source, $guild, $region);
  $forever = $source === 'forever';
  $classFiles = FOREVER_CLASS_FILES + [6 => 'DEATHKNIGHT', 10 => 'MONK', 12 => 'DEMONHUNTER', 13 => 'EVOKER'];
  $raceNames = [1 => 'Human', 2 => 'Orc', 3 => 'Dwarf', 4 => 'Night Elf', 5 => 'Undead', 6 => 'Tauren',
    7 => 'Gnome', 8 => 'Troll', 9 => 'Goblin', 10 => 'Blood Elf', 11 => 'Draenei', 22 => 'Worgen',
    24 => 'Pandaren', 25 => 'Pandaren', 26 => 'Pandaren'];
  $stored = [];
  foreach ($guild['members'] as $member) {
    $realm = guild_realm_key((string)($member[7] ?? ''));
    $stored[mb_strtolower($member[0]) . "\t" . ($forever ? '' : $realm)] = $member;
  }
  if ($official !== null) {
    $requested = [];
    guild_collect_roster_activity($source, $region, $official, $requested);
    $activity = guild_roster_member_activity($source, $requested);
    $ids = array_column(array_intersect_key($requested, $activity), 'character_id');
    $profiles = [];
    if ($ids) {
      $keys = '{' . implode(',', $ids) . '}';
      $rows = $forever
        ? Db::all("SELECT character_id, public_id, NULL AS realm_slug, NULL AS realm_name, level,
            race_name, class_id, EXTRACT(EPOCH FROM last_login_at) AS login
            FROM forever_armory_profiles WHERE region=? AND character_id=ANY(CAST(? AS bigint[]))", [$region, $keys])
        : Db::all("SELECT character_id, public_id, realm_slug, realm_name, level, race_name, class_id,
            EXTRACT(EPOCH FROM last_login_at) AS login FROM character_armory_profiles
            WHERE source_game=? AND region=? AND character_id=ANY(CAST(? AS bigint[]))", [$source, $region, $keys]);
      foreach ($rows as $row) $profiles[$row['character_id']] = $row;
    }
    $members = [];
    foreach ($official as $entry) {
      $c = $entry['character'] ?? [];
      $id = (int)($c['id'] ?? 0);
      [$name] = guild_roster_character_key($source, $c);
      $lastSeen = $activity["$region:$id"] ?? null;
      if ($name === '' || !$lastSeen || isset($members[$id])) continue;
      $p = $profiles[$id] ?? [];
      $realm = $p['realm_name'] ?? $c['realm']['name'] ?? $c['realm']['slug'] ?? null;
      $key = mb_strtolower($name) . "\t" . ($forever ? '' : guild_realm_key((string)$realm));
      $seen = $stored[$key] ?? [];
      $url = empty($p['public_id']) ? null : ($forever ? forever_character_path($p['public_id']) : armory_character_path($source, $p['public_id']));
      $members[$id] = [$name, $p['level'] ?? $c['level'] ?? $seen[1] ?? null,
        $p['race_name'] ?? $seen[2] ?? $raceNames[$c['playable_race']['id'] ?? 0] ?? null,
        $classFiles[$p['class_id'] ?? $c['playable_class']['id'] ?? 0] ?? $seen[3] ?? null,
        $seen[4] ?? null, max((int)($seen[5] ?? 0), $lastSeen), $url, $realm];
    }
    $guild['officialRoster'] = true;
  } elseif (!$forever && in_array($source, ARMORY_SOURCES, true)) {
    $name = guild_display_name($guild['name']);
    if ($home === '') return $guild;
    $profiles = Db::all("SELECT name, public_id, realm_name, realm_slug, level, race_name, class_id,
        EXTRACT(EPOCH FROM last_login_at) AS login
      FROM character_armory_profiles
      WHERE source_game=? AND region=? AND guild_name=? AND faction=?
        AND regexp_replace(lower(guild_realm_slug), '[^[:alnum:]]', '', 'g')=?",
      [$source, $region, $name, $guild['faction'], $home]);
    if (!$profiles) return $guild;
    $members = $stored;
    foreach ($profiles as $p) {
      $key = mb_strtolower($p['name']) . "\t" . guild_realm_key($p['realm_slug']);
      $seen = $members[$key] ?? [];
      if (max((int)($seen[5] ?? 0), (int)$p['login']) < $cutoff) continue;
      $members[$key] = [$p['name'], $p['level'] ?? $seen[1] ?? null, $p['race_name'] ?? $seen[2] ?? null,
        $classFiles[$p['class_id'] ?? 0] ?? $seen[3] ?? null, $seen[4] ?? null,
        max((int)($seen[5] ?? 0), (int)$p['login']) ?: null, armory_character_path($source, $p['public_id']), $p['realm_name']];
    }
  } else {
    return $guild;
  }
  $guild['members'] = array_values($members);
  $guild['lastT'] = $official === null ? $guild['lastT'] : 0;
  foreach ($guild['members'] as $member) $guild['lastT'] = max($guild['lastT'], (int)($member[5] ?? 0));
  usort($guild['members'], fn($a, $b) => ($b[1] ?? -1) <=> ($a[1] ?? -1) ?: strcmp($a[0], $b[0]) ?: strcmp($a[7] ?? '', $b[7] ?? ''));
  return $guild;
}

/**
 * Active members of every stored Blizzard roster of an edition, counted hourly by tools/guild-roster-active-pg.sql
 * (checking Retail's ~7M members per render took minutes) into guild_roster_active_counts. False when they were not
 * counted for this cutoff.
 */
function guild_roster_active_counted(string $source): bool {
  try {
    $meta = Db::first('SELECT cutoff FROM guild_roster_active_meta WHERE source_game=?', [$source]);
    return $meta && strtotime($meta['cutoff']) === strtotime(GUILD_ACTIVITY_START)
      && Db::first("SELECT to_regclass('guild_roster_active_counts') IS NOT NULL t")['t'];
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    return false;
  }
}

/**
 * guild_member_counts($source, GUILD_ACTIVITY_START) as build-guild-views.php stored it for the published census
 * tables (counting it during a render took ~5 s on Retail). Null when it was not stored for them.
 */
function guild_census_active_counts(string $source): ?array {
  if (!census_cache_fresh() || ($version = Db::publishedVersion()) === null) return null;
  try {
    $counts = Db::pairs('SELECT guild_id, members::int FROM census_guild_active WHERE version=? AND source_game=?', [$version, $source]);
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    return null;
  }
  if (!$counts && !Db::uncached('SELECT 1 FROM census_guild_active WHERE version=? LIMIT 1', [$version])) return null;
  return $counts;
}

/**
 * Armory profiles per guild identity (region, realm, name, faction) that logged in since GUILD_ACTIVITY_START,
 * counted hourly by tools/guild-roster-active-pg.sql (a ~3 s query over every profile per render). Null when not counted.
 */
function guild_profile_active_counts(string $source): ?array {
  try {
    $meta = Db::first('SELECT cutoff FROM guild_roster_active_meta WHERE source_game=?', [$source]);
    if (!$meta || strtotime($meta['cutoff']) !== strtotime(GUILD_ACTIVITY_START)) return null;
    // Keyed like implode("\t", guild_blizzard_identity()).
    return Db::pairs("SELECT concat_ws(E'\\t', region, realm_key, name_key, faction), members::int
      FROM guild_profile_active_counts WHERE source_game=?", [$source]);
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    return null;
  }
}

/** Count active roster members in bulk for the directory. */
function guild_directory_membership(string $source, array $guilds): array {
  // Retail has ~100k guilds here (census + Armory catalog). Every per-guild structure below is kept
  // small (strings and ints, rows streamed) so the page stays well inside PHP's 512 MB.
  $known = [];
  foreach ($guilds as $g) $known[guild_id($source, $g['game'], $g['name'])] = true;
  if (($edition = armory_guild_catalog_edition($source)) !== null) {
    try {
      Db::each('SELECT region,realm_name,guild_name,faction FROM armory_guild_catalog WHERE source_game=?', [$source],
        function ($r) use ($source, $edition, &$known, &$guilds) {
          $realm = "$r[region]:$edition:$r[realm_name]";
          $game = "realm:$realm-$r[faction]";
          $id = guild_id($source, $game, $r['guild_name']);
          if (isset($known[$id])) return;
          $known[$id] = true;
          $guilds[] = ['game' => $game, 'name' => $r['guild_name'], 'realm' => $realm, 'faction' => $r['faction'], 'members' => 0];
        });
    } catch (PDOException $e) {
      if ($e->getCode() !== '42P01') throw $e;
    }
  }
  $known = null;
  $byId = [];
  $byIdentity = [];
  $requested = [];
  // implode("\t", guild_blizzard_identity()) per guild ('' without one), and the set of them.
  $keys = [];
  $wanted = [];
  foreach ($guilds as $i => $guild) {
    $identity = guild_blizzard_identity($source, $guild + ['scope' => guild_scope($source, $guild['game'])]);
    $keys[$i] = $identity ? implode("\t", $identity) : '';
    if ($identity) $wanted[$keys[$i]] = true;
  }
  try {
    $rows = Db::uncached("SELECT DISTINCT ON (guild_id) guild_id, stored_at AS fetched_at,
        roster::jsonb->'members' AS roster,
        substring(roster::jsonb #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/') AS region,
        roster::jsonb #>> '{guild,realm,slug}' AS realm_slug, roster::jsonb #>> '{guild,name}' AS guild_name,
        roster::jsonb #>> '{guild,faction,name}' AS faction FROM guild_roster_snapshots
        WHERE source_game=? AND roster::jsonb #>> '{guild,id}' IS NOT NULL
          AND jsonb_typeof(roster::jsonb->'members')='array' ORDER BY guild_id, stored_at DESC", [$source]);
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    $rows = [];
  }
  foreach ($rows as &$row) {
    $row['activityKeys'] = $row['region']
      ? guild_collect_roster_activity($source, $row['region'], json_decode($row['roster'], true, flags: JSON_THROW_ON_ERROR), $requested)
      : null;
    unset($row['roster']);
  }
  unset($row);
  $activity = guild_roster_member_activity($source, $requested);
  foreach ($rows as $row) {
    $row['members'] = isset($row['activityKeys']) ? count(array_intersect_key($row['activityKeys'], $activity)) : null;
    unset($row['activityKeys']);
    $byId[$row['guild_id']] = $row;
    if ($source !== 'forever' && $row['region'] && $row['realm_slug'] && $row['guild_name'] && $row['faction']) {
      $key = implode("\t", [$row['region'], guild_realm_key($row['realm_slug']), mb_strtolower($row['guild_name']), $row['faction']]);
      if (!isset($byIdentity[$key]) || strtotime($row['fetched_at']) > strtotime($byIdentity[$key]['fetched_at'])) $byIdentity[$key] = $row;
    }
  }
  if (guild_roster_active_counted($source)) {
    // Streamed: only the two fields the directory reads are kept per guild.
    Db::each("SELECT concat_ws(E'\t', region, realm_key, name_key, faction) k, fetched_at, members
      FROM guild_roster_active_counts WHERE source_game=?", [$source], function ($row) use ($wanted, &$byIdentity) {
        $key = $row['k'];
        if (!isset($wanted[$key])) return;
        if (isset($byIdentity[$key]) && strtotime($row['fetched_at']) <= strtotime($byIdentity[$key]['fetched_at'])) return;
        $byIdentity[$key] = ['fetched_at' => $row['fetched_at'], 'members' => (int)$row['members']];
      });
    $wanted = [];
  }
  $wanted = array_map(fn($k) => array_combine(['region', 'realm_key', 'name_key', 'faction'], explode("\t", $k)), array_keys($wanted));
  try {
    foreach (array_chunk($wanted, 64) as $chunk) {
      $rows = Db::uncached("SELECT r.region,r.realm_key,r.name_key,r.faction,r.fetched_at,r.members AS roster
        FROM blizzard_guild_rosters r JOIN jsonb_to_recordset(CAST(? AS jsonb))
          AS w(region text,realm_key text,name_key text,faction text) USING (region,realm_key,name_key,faction)
        WHERE r.source_game=?", [json_encode($chunk, JSON_THROW_ON_ERROR), $source]);
      $requested = [];
      foreach ($rows as &$row) {
        $row['activityKeys'] = guild_collect_roster_activity($source, $row['region'], json_decode($row['roster'], true, flags: JSON_THROW_ON_ERROR), $requested);
        unset($row['roster']);
      }
      unset($row);
      $activity = guild_roster_member_activity($source, $requested);
      foreach ($rows as $row) {
        $key = implode("\t", [$row['region'], $row['realm_key'], $row['name_key'], $row['faction']]);
        if (isset($byIdentity[$key]) && strtotime($row['fetched_at']) <= strtotime($byIdentity[$key]['fetched_at'])) continue;
        $row['members'] = count(array_intersect_key($row['activityKeys'], $activity));
        unset($row['activityKeys']);
        $byIdentity[$key] = $row;
      }
    }
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
  }
  $censusCounts = guild_census_active_counts($source) ?? guild_member_counts($source, strtotime(GUILD_ACTIVITY_START));
  $profileCounts = $source === 'forever' ? [] : guild_profile_active_counts($source);
  if ($profileCounts === null) {
    $profileCounts = [];
    foreach (Db::uncached("SELECT region,
        regexp_replace(lower(coalesce(guild_realm_slug,realm_slug)), '[^[:alnum:]]', '', 'g') realm_key,
        lower(guild_name) name_key,faction,count(*) n FROM character_armory_profiles
      WHERE source_game=? AND last_login_at>=CAST(? AS timestamptz) AND coalesce(guild_name,'')<>''
      GROUP BY 1,2,3,4", [$source, GUILD_ACTIVITY_START]) as $p) {
      $profileCounts[implode("\t", [$p['region'], $p['realm_key'], $p['name_key'], $p['faction']])] = (int)$p['n'];
    }
  }
  $directory = [];
  $homeRows = [];
  foreach ($guilds as $i => $guild) {
    $id = guild_id($source, $guild['game'], $guild['name']);
    $row = $byId[$id] ?? null;
    $key = $keys[$i];
    $identity = $key === '' ? null : explode("\t", $key);
    $automatic = $byIdentity[$key] ?? null;
    if ($automatic && (!$row || strtotime($automatic['fetched_at']) > strtotime($row['fetched_at']))) $row = $automatic;
    $guild['members'] = $row['members'] ?? max($censusCounts[$id] ?? 0, $profileCounts[$key] ?? 0);
    if (!$guild['members']) continue;
    if ($source === 'forever' || $key === '') {
      $directory[$id] = $guild;
      continue;
    }
    // The same Blizzard guild can appear under several connected-realm census tags.
    $home = guild_realm_key(preg_replace('/ \([A-Z]{2}\)$/', '', realm_name($guild['realm']))) === $identity[1];
    $priority = [isset($byId[$id]) ? 1 : 0, $automatic ? (int)$home : 0, $guild['members'], (int)$home];
    if (isset($homeRows[$key]) && $homeRows[$key] >= $priority) continue;
    $directory[$key] = $guild;
    $homeRows[$key] = $priority;
  }
  $directory = array_values($directory);
  usort($directory, fn($a, $b) => $b['members'] <=> $a['members'] ?: strcmp($a['name'], $b['name']));
  return $directory;
}
