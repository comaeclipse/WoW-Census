<?php
// Census and inspect data for the pages (once a port of the retired Node generator's queries
// and the read side of site/src/inspects.mjs).
// The pages depend on groups arriving in binary key order, so grouped queries
// order explicitly with COLLATE "C"; name matching ignores ASCII case (ILIKE).

declare(strict_types=1);

const REGION = 'us';
const GAMES = [
  'forever' => 'WoW: Forever',
  'classic-progression' => 'TBC Anniversary',
  'classic' => 'Classic Era',
  'retail' => 'Retail',
  'classic-beta' => 'WoW: Forever (Beta)',
  'mop-classic' => 'Mists of Pandaria Classic',
  'sod' => 'Season of Discovery',
  'hardcore' => 'Classic Hardcore',
];
const ITEM_COLUMNS = ['id', 'name', 'slug', 'mv', 'asp', 'q', 'pq', 'sc', 'tc', 'cat', 'src', 'crafter'];
const ZONE_WINDOW_DAYS = 30;

// Old MarketLens collections ("realm:Thunderstrike-Horde") carry no region, but they
// hold the same realms as the region-labelled WoWCensus ones
// ("realm:eu:tbc-anniversary:Thunderstrike-Horde") and share many of their characters.
// The census pages count an old collection as the labelled collection of its region,
// each character there once. Its region is the one all its rows have
// (tools/collection-region-provenance.sql), or for rows of no region the one their
// characters' home realms point to (scan_region_map()). For a realm name in one region
// only, it is also the one region its scans or labelled twins show; a collection of no
// characters takes its realm's other collections' region. Old collections
// of names in two regions without that stay apart. old game => labelled game.
function collection_aliases(): array {
  static $aliases = null;
  if ($aliases !== null) return $aliases;
  $aliases = [];
  // build-census-cache.php stores this function's answer for the current import.
  if (census_cache_fresh()) {
    foreach (Db::all('SELECT old_game, alias FROM census_aliases ORDER BY seq') as $r) $aliases[$r['old_game']] = $r['alias'];
    return $aliases;
  }
  $rows = Db::all("WITH old AS (
      SELECT DISTINCT game, source_game, regexp_replace(substr(game, 7), '-(Alliance|Horde|Neutral)$', '') realm FROM datasets
      WHERE game LIKE 'realm:%' AND game !~ '^realm:(us|eu|kr|tw|cn):'),
    labelled AS (
      SELECT DISTINCT source_game, split_part(game, ':', 2) region, split_part(game, ':', 3) flavor,
        regexp_replace(regexp_replace(game, '^realm:[a-z]{2}:[^:]+:', ''), '-(Alliance|Horde|Neutral)$', '') realm
      FROM datasets d WHERE game ~ '^realm:(us|eu|kr|tw|cn):[^:]+:'
        -- Buckets of Armory-only characters (tools/armory-census-add-pg.sql) never resolve an old bucket's region.
        AND NOT EXISTS (SELECT 1 FROM armory_census_games a WHERE a.game = d.game)),
    flavors AS (SELECT source_game, MIN(flavor) flavor FROM labelled GROUP BY source_game HAVING COUNT(DISTINCT flavor) = 1),
    rows AS (SELECT o.game, o.source_game, o.realm, c.collection_region region
      FROM old o JOIN characters_with_region c ON c.game = o.game),
    -- Group the ~500k character rows once. Looking them up per collection
    -- rescanned all of them twice for each one (10 s instead of under 2 s).
    -- MATERIALIZED keeps PostgreSQL from folding these back into per-row lookups.
    by_game AS MATERIALIZED (SELECT game, string_agg(DISTINCT COALESCE(region, '?'), ',') regions FROM rows GROUP BY game),
    by_realm AS MATERIALIZED (SELECT source_game, realm, string_agg(DISTINCT region, ',') regions FROM rows GROUP BY source_game, realm)
    SELECT o.game, o.source_game, o.realm, f.flavor,
      (SELECT g.regions FROM by_game g WHERE g.game = o.game) game_regions,
      (SELECT b.regions FROM by_realm b WHERE b.source_game = o.source_game AND b.realm = o.realm) realm_regions,
      (SELECT string_agg(DISTINCT l.region, ',') FROM labelled l WHERE l.source_game = o.source_game AND l.realm = o.realm) twin_regions
    FROM old o JOIN flavors f ON f.source_game = o.source_game
    ORDER BY o.game COLLATE \"C\"");
  foreach ($rows as $r) {
    $own = array_filter(explode(',', (string)$r['game_regions']));
    $known = array_values(array_diff($own, ['?']));
    // Rows of no region: their characters' home realms can tell (Retail, MoP).
    $homes = in_array('?', $own, true) && count($known) <= 1 && ($groups = connected_realm_groups($r['source_game']))
      ? scan_region_map($r['source_game'], $groups)[$r['game']] ?? null : null;
    if (count($own) === 1 && $own[0] !== '?') $region = $own[0];
    elseif ($homes && (!$known || $known[0] === $homes)) $region = $homes;
    // A collection with no characters (Retail's cross-faction auction scans) goes
    // with the region of the realm's other old collections.
    elseif (!$own && count($sibling = array_filter(explode(',', (string)$r['realm_regions']))) === 1) $region = reset($sibling);
    elseif (!realm_region_shown($r['source_game'], $r['realm'])) {
      $seen = array_unique(array_filter(array_merge(explode(',', (string)$r['realm_regions']), explode(',', (string)$r['twin_regions']))));
      $region = count($seen) === 1 ? reset($seen) : null;
    } else $region = null;
    if ($region) $aliases[$r['game']] = "realm:$region:$r[flavor]:" . substr($r['game'], 6);
  }
  return $aliases;
}

function canonical_game(string $game): string { return collection_aliases()[$game] ?? $game; }

/** SQL for the canonical collection of a game column. */
function canonical_game_sql(string $column): string {
  $cases = '';
  foreach (collection_aliases() as $from => $to)
    $cases .= " WHEN '" . str_replace("'", "''", $from) . "' THEN '" . str_replace("'", "''", $to) . "'";
  return "CASE $column$cases ELSE $column END";
}

/**
 * Pre-computed census sets (laragon-php/build-census-cache.php): census_characters,
 * census_latest, census_sightings and census_seen hold exactly what the *_live_sql()
 * fragments below compute on every page, built once per import. Used only while
 * census_cache_meta.version names the latest import; otherwise (no tables, data
 * imported since, ML_NO_CENSUS_CACHE=1) pages run the live SQL, unchanged.
 *
 * With ML_CENSUS_PUBLISHED=1 (production) the tables are used whatever their
 * version: an upload changes nothing on the site until wowcensus-data-refresh has
 * rebuilt them, so pages never fall back to the slow live SQL in between.
 */
function census_cache_fresh(): bool {
  static $fresh = null;
  if ($fresh !== null) return $fresh;
  if (getenv('ML_NO_CENSUS_CACHE') === '1') return $fresh = false;
  if (getenv('ML_CENSUS_PUBLISHED') === '1') return $fresh = Db::publishedVersion() !== null;
  try {
    $row = Db::uncached("SELECT (SELECT split_part(version, '+', 1) FROM census_cache_meta) = (SELECT max(imported_at_utc) FROM local_imports) fresh")[0] ?? [];
    return $fresh = !empty($row['fresh']);
  } catch (Throwable $e) {
    return $fresh = false;  // No tables yet.
  }
}

/**
 * characters, one row per character and canonical collection (per character on
 * connected MoP realms), from its latest sighting: filter on rn = 1. Adds cgame.
 */
function census_characters_sql(string $sourceGame): string {
  if (census_cache_fresh())
    return "(SELECT * FROM census_characters WHERE source_game = '" . str_replace("'", "''", $sourceGame) . "')";
  return census_characters_live_sql($sourceGame);
}

/** The newest sighting per canonical collection. */
function census_latest_sql(): string {
  if (census_cache_fresh()) return '(SELECT game, latest FROM census_latest)';
  return '(SELECT ' . canonical_game_sql('game') . ' game, MAX(last_seen) latest FROM characters GROUP BY 1)';
}

/**
 * Editions whose census counts every character ever seen (/who and Armory), not only the last CENSUS_WINDOW_DAYS:
 * every edition since 2026-12-08 (before, only the Forever ones).
 */
const CENSUS_ALL_OBSERVED = ['forever', 'classic-progression', 'classic', 'retail', 'classic-beta', 'mop-classic', 'sod', 'hardcore'];

/** Count only census-sweep sightings for collections that have sweeps (before 2026-12-08); off: every character counts. */
const CENSUS_SWEEPS_ONLY = false;

/**
 * load_census()'s four aggregates over an edition's characters, for every edition
 * at once: table name => SELECT. build-census-cache.php stores each as a table, so a
 * page reads a few thousand rows instead of grouping every character (1.2 million
 * on WoW: Forever). $chars and $latest are the census_characters and census_latest
 * tables of the same build. The datasets join keeps out the other editions'
 * collections that connected MoP rows carry, as the live queries do.
 */
function census_rollup_selects(string $chars, string $latest): array {
  $from = "FROM $chars c JOIN datasets d ON d.game = c.game AND d.source_game = c.source_game";
  $all = "'" . implode("','", CENSUS_ALL_OBSERVED) . "'";
  $censusWindow = CENSUS_WINDOW_DAYS * 86400;
  $zoneWindow = ZONE_WINDOW_DAYS * 86400;
  $zone = "COALESCE(NULLIF(TRIM(c.zone), ''), 'Unknown')";
  return [
    'census_combos' =>
      "SELECT c.source_game, c.cgame, c.race, c.class_file cf, COUNT(*)::int n
       $from LEFT JOIN $latest m ON m.game = c.cgame
       WHERE c.rn = 1 AND (c.source_game IN ($all) OR c.last_seen >= m.latest - $censusWindow)
       GROUP BY c.source_game, c.cgame, c.race, c.class_file",
    'census_race_windows' =>
      "SELECT c.source_game, c.cgame, c.race, COUNT(*)::int all_count,
         SUM(CASE WHEN c.last_seen >= m.latest - 604800 THEN 1 ELSE 0 END)::int week_count,
         SUM(CASE WHEN c.last_seen >= m.latest - 86400 THEN 1 ELSE 0 END)::int day_count
       $from JOIN $latest m ON m.game = c.cgame
       WHERE c.rn = 1 AND c.race IS NOT NULL
       GROUP BY c.source_game, c.cgame, c.race",
    'census_guild_counts' =>
      "SELECT c.source_game, c.cgame, c.guild, COUNT(*)::int members
       $from
       WHERE c.rn = 1 AND TRIM(COALESCE(c.guild, '')) <> ''
       GROUP BY c.source_game, c.cgame, c.guild",
    'census_zones' =>
      "SELECT c.source_game, c.cgame, $zone zone, COUNT(*)::int characters,
         CAST(ROUND(AVG(c.level)) AS INT) avg_level, MAX(c.level) max_level
       $from JOIN $latest m ON m.game = c.cgame
       WHERE c.rn = 1 AND c.last_seen >= m.latest - $zoneWindow
       GROUP BY c.source_game, c.cgame, $zone",
  ];
}

/**
 * One edition's rows of a census_rollup_selects() table while the census tables
 * are in use, else (or when the tables were built before the rollups existed)
 * the same rows from $live.
 */
function census_rollup(string $sql, string $sourceGame, callable $live): array {
  if (census_cache_fresh()) {
    try {
      return Db::all($sql, [$sourceGame]);
    } catch (PDOException $e) {
      if ($e->getCode() !== '42P01') throw $e;  // undefined_table: older census build
    }
  }
  return $live();
}

function census_characters_live_sql(string $sourceGame): string {
  $cg = canonical_game_sql('c0.game');
  $partition = $sourceGame === 'mop-classic' ? 'c0.character_key' : "$cg, c0.character_key";
  // c0.game breaks last_seen ties, so build-census-cache.php's incremental pass ranks exactly as a full build.
  return "(SELECT c0.*, $cg cgame, ROW_NUMBER() OVER (PARTITION BY $partition ORDER BY c0.last_seen DESC, c0.game COLLATE \"C\") rn
     FROM characters c0 WHERE c0.source_game = '" . str_replace("'", "''", $sourceGame) . "')";
}
const INSPECT_WINDOW_DAYS = 14;

function api_items(string $game): array {
  if (!str_starts_with($game, 'realm:'))
    return ['game' => $game, 'sourceGame' => $game, 'region' => REGION, 'count' => 0, 'updatedAt' => null, 'days' => 0, 'columns' => ITEM_COLUMNS, 'items' => []];
  // Equal quantities stay in insertion order. items.seq keeps that order: it
  // was numbered when the data first moved to PostgreSQL, and new rows
  // take the next number while updated rows keep theirs.
  $results = Db::all('SELECT id,name,slug,mv,asp,q,pq,sc,tc,cat,src,crafter FROM items WHERE game=? ORDER BY q DESC NULLS LAST, seq', [$game]);
  $rows = array_map(fn($r) => [$r['id'], $r['name'], $r['slug'], $r['mv'], $r['asp'], $r['q'], $r['pq'], $r['sc'], $r['tc'], $r['cat'], $r['src'], $r['crafter']], $results);
  $meta = Db::first('SELECT MAX(updated_at) u FROM items WHERE game=?', [$game]);
  $dataset = Db::first('SELECT source_game FROM datasets WHERE game=?', [$game]);
  $hd = Db::first('SELECT COUNT(DISTINCT ts) d FROM history WHERE game=?', [$game]);
  return ['game' => $game, 'sourceGame' => ($dataset['source_game'] ?? null) ?: $game, 'region' => REGION, 'count' => count($rows),
    'updatedAt' => $meta['u'] ?? null, 'days' => ($hd['d'] ?? 0) ?: 0, 'columns' => ITEM_COLUMNS, 'items' => $rows];
}

function api_games(): array {
  static $games = null;
  if ($games !== null) return $games;
  // Each auction collection and its newest scan, by index probes (items_game_updated, tools/items-game-updated-index-pg.sql):
  // grouping every item row here took ~2.7 s on live. Row counts are left out ('count' => null);
  // api_item_counts() counts the few collections a page needs them for.
  $itemRows = Db::all('WITH RECURSIVE g(game) AS (
      SELECT MIN(game) FROM items
      UNION ALL SELECT (SELECT MIN(i.game) FROM items i WHERE i.game > g.game) FROM g WHERE g.game IS NOT NULL)
    SELECT g.game, NULL c, (SELECT MAX(i.updated_at) FROM items i WHERE i.game = g.game) u
    FROM g WHERE g.game IS NOT NULL ORDER BY g.game COLLATE "C"');
  $popRows = Db::all('SELECT game, COUNT(*) c FROM pop_samples GROUP BY game ORDER BY game COLLATE "C"');
  $source = [];
  foreach (Db::all('SELECT game, source_game FROM datasets') as $r) $source[$r['game']] = $r['source_game'];
  $map = [];
  foreach ($itemRows as $r) $map[$r['game']] = ['game' => $r['game'], 'count' => $r['c'], 'updatedAt' => $r['u'], 'hasItems' => true, 'hasPop' => false];
  foreach ($popRows as $r) {
    if (isset($map[$r['game']])) $map[$r['game']]['hasPop'] = true;
    else $map[$r['game']] = ['game' => $r['game'], 'count' => 0, 'updatedAt' => null, 'hasItems' => false, 'hasPop' => true];
  }
  $games = [];
  foreach ($map as $e) {
    $realm = str_starts_with($e['game'], 'realm:');
    $games[] = ['game' => $e['game'], 'count' => $e['count'], 'updatedAt' => $e['updatedAt'], 'realm' => $realm,
      'hasItems' => $e['hasItems'], 'hasPop' => $e['hasPop'],
      'sourceGame' => $realm ? ($source[$e['game']] ?? null) : $e['game'],
      'label' => $realm ? realm_name($e['game']) : (GAMES[$e['game']] ?? $e['game'])];
  }
  return $games;
}

/** Item rows of each of $games (auction collections): game => count. */
function api_item_counts(array $games): array {
  if (!$games) return [];
  $counts = array_fill_keys($games, 0);
  foreach (Db::all('SELECT game, COUNT(*) c FROM items WHERE game = ANY(CAST(? AS text[])) GROUP BY game',
      ['{' . implode(',', array_map(fn($g) => '"' . addcslashes($g, '"\\') . '"', $games)) . '}']) as $r)
    $counts[$r['game']] = (int)$r['c'];
  return $counts;
}

function split_realm(string $label): array {
  $cut = strrpos($label, '-');
  return $cut !== false && $cut > 0 ? ['name' => substr($label, 0, $cut), 'fac' => substr($label, $cut + 1)] : ['name' => $label, 'fac' => ''];
}

function merge_census_units(array $units): array {
  $byFaction = [];
  foreach ($units as $u) {
    $f = $u['faction'];
    $byFaction[$f] ??= ['faction' => $f, 'races' => [], 'raceWindows' => ['all' => [], 'week' => [], 'day' => []], 'classes' => [], 'combos' => [],
      'characters' => 0, 'samples' => 0, 'observed' => 0, 'games' => []];
    $g = &$byFaction[$f];
    $g['characters'] += $u['characters'];
    $g['samples'] += $u['samples'];
    $g['observed'] += $u['observed'];
    if (!in_array($u['game'], $g['games'], true)) $g['games'][] = $u['game'];
    foreach (js_keys($u['races']) as $k) $g['races'][$k] = ($g['races'][$k] ?? 0) + $u['races'][$k];
    foreach (['all', 'week', 'day'] as $window)
      foreach (js_keys($u['raceWindows'][$window] ?? []) as $k)
        $g['raceWindows'][$window][$k] = ($g['raceWindows'][$window][$k] ?? 0) + $u['raceWindows'][$window][$k];
    foreach (js_keys($u['classes']) as $k) $g['classes'][$k] = ($g['classes'][$k] ?? 0) + $u['classes'][$k];
    foreach (js_keys($u['combos'] ?? []) as $k) $g['combos'][$k] = ($g['combos'][$k] ?? 0) + $u['combos'][$k];
    unset($g);
  }
  $order = ['Alliance', 'Horde'];
  $rank = fn($f) => (($i = array_search($f, $order, true)) === false ? 0 : $i + 1) ?: 99;
  return js_sort(array_values($byFaction), fn($a, $b) => js_or($rank($a['faction']) - $rank($b['faction']), fn() => $b['characters'] - $a['characters']));
}

/** Guilds per census unit (collection game => [name, members], largest first), for the Guilds page. */
function census_unit_guilds(string $sourceGame): array {
  static $cache = [];
  if (isset($cache[$sourceGame])) return $cache[$sourceGame];
  $chars = census_characters_sql($sourceGame);
  $rows = census_rollup(
    'SELECT cgame game, guild, members FROM census_guild_counts WHERE source_game = ?
     ORDER BY cgame COLLATE "C", guild COLLATE "C"', $sourceGame, fn() => Db::all(
    "SELECT c.cgame game, c.guild guild, COUNT(*) members
     FROM $chars c
     JOIN datasets d ON d.game = c.game
     WHERE d.source_game = ? AND c.rn=1 AND TRIM(COALESCE(c.guild, '')) <> ''
     GROUP BY c.cgame, c.guild
     ORDER BY c.cgame COLLATE \"C\", c.guild COLLATE \"C\"", [$sourceGame]));
  $byGame = [];
  foreach ($rows as $g) $byGame[$g['game']][] = ['name' => $g['guild'], 'members' => $g['members'] ?: 0];
  foreach ($byGame as &$list)
    $list = js_sort($list, fn($a, $b) => js_or($b['members'] - $a['members'], fn() => js_cmp($a['name'], $b['name'])));
  unset($list);
  return $cache[$sourceGame] = $byGame;
}

function load_census(string $sourceGame): array {
  static $cache = [];
  if (isset($cache[$sourceGame])) return $cache[$sourceGame];
  $allObserved = in_array($sourceGame, CENSUS_ALL_OBSERVED, true);
  $connected = $sourceGame === 'mop-classic';
  $og = canonical_game_sql('o.game');
  $partition = $connected ? 'o.character_key' : "$og, o.character_key";
  $chars = census_characters_sql($sourceGame);
  $latestByGame = census_latest_sql();
  $censusWindow = CENSUS_WINDOW_DAYS * 86400;
  // The census-sweep sightings, ranked per character (both queries below).
  $cached = census_cache_fresh();
  $sightings = "SELECT game, race, cf, t, rn FROM census_sightings WHERE source_game = ?";
  // Every edition counts all its characters (census_combos/census_race_windows): /who sightings and Armory
  // profiles (tools/armory-census-add-pg.sql) alike. Counting only census-sweep sightings for collections with
  // sweeps (CENSUS_SWEEPS_ONLY) left the Armory characters of those collections out of every census page.
  $sweepsOnly = CENSUS_SWEEPS_ONLY && !$allObserved;
  $censusRows = !$sweepsOnly ? [] : Db::all(
    "WITH obs AS (" . ($cached ? $sightings : "
       SELECT $og game, o.race race, o.class_file cf, o.observed_at t,
         ROW_NUMBER() OVER (PARTITION BY $partition ORDER BY o.observed_at DESC) rn
       FROM character_location_observations o
       JOIN population_sweeps s
         ON s.game = o.game AND s.source_game = o.source_game AND s.sweep_id = o.sweep_id
       JOIN population_sweep_queries q
         ON q.game = o.game AND q.source_game = o.source_game AND q.sweep_id = o.sweep_id
        AND q.query_index = o.query_index
       JOIN datasets d ON d.game = o.game
       WHERE d.source_game = ? AND s.label ILIKE 'census %' AND COALESCE(q.filter, '') NOT ILIKE '%z-%'
     ") . "), latest AS MATERIALIZED (SELECT game, MAX(t) t FROM obs GROUP BY game)
     SELECT obs.game game, obs.race race, obs.cf cf, COUNT(*) n
     FROM obs JOIN latest l ON l.game = obs.game
     WHERE obs.rn = 1 AND obs.t >= l.t - ?
     GROUP BY obs.game, obs.race, obs.cf
     ORDER BY obs.game COLLATE \"C\", obs.race COLLATE \"C\" NULLS FIRST, obs.cf COLLATE \"C\" NULLS FIRST", [$sourceGame, $censusWindow]);
  $censused = [];
  foreach ($censusRows as $r) $censused[$r['game']] = true;
  // The four aggregates over the edition's characters come from the census build's
  // rollup tables (census_rollup_selects()); the live SQL beside each is the fallback.
  $sightingRows = array_values(array_filter(census_rollup(
    'SELECT cgame game, race, cf, n FROM census_combos WHERE source_game = ?
     ORDER BY cgame COLLATE "C", race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST', $sourceGame, fn() => Db::all(
    "SELECT c.cgame game, c.race race, c.class_file cf, COUNT(*) n
     FROM $chars c JOIN datasets d ON d.game = c.game
     " . ($allObserved ? '' : "JOIN $latestByGame m ON m.game = c.cgame") . "
     WHERE d.source_game = ? AND c.rn = 1 " . ($allObserved ? '' : 'AND c.last_seen >= m.latest - ?') . "
     GROUP BY c.cgame, c.race, c.class_file
     ORDER BY c.cgame COLLATE \"C\", c.race COLLATE \"C\" NULLS FIRST, c.class_file COLLATE \"C\" NULLS FIRST",
    $allObserved ? [$sourceGame] : [$sourceGame, $censusWindow])), fn($r) => !isset($censused[$r['game']])));
  $rows = array_merge($censusRows, $sightingRows);
  $raceCensusRows = !$sweepsOnly ? [] : Db::all(
    "WITH obs AS (" . ($cached ? $sightings : "
       SELECT $og game, o.race, o.observed_at t,
         ROW_NUMBER() OVER (PARTITION BY $partition ORDER BY o.observed_at DESC) rn
       FROM character_location_observations o
       JOIN population_sweeps s ON s.game=o.game AND s.source_game=o.source_game AND s.sweep_id=o.sweep_id
       JOIN population_sweep_queries q ON q.game=o.game AND q.source_game=o.source_game AND q.sweep_id=o.sweep_id AND q.query_index=o.query_index
       JOIN datasets d ON d.game=o.game
       WHERE d.source_game=? AND s.label ILIKE 'census %' AND COALESCE(q.filter,'') NOT ILIKE '%z-%'
     ") . "), latest AS MATERIALIZED (SELECT game, MAX(t) t FROM obs GROUP BY game)
     SELECT o.game, o.race, COUNT(*) all_count,
       SUM(CASE WHEN o.t>=l.t-604800 THEN 1 ELSE 0 END) week_count,
       SUM(CASE WHEN o.t>=l.t-86400 THEN 1 ELSE 0 END) day_count
     FROM obs o JOIN latest l ON l.game=o.game
     WHERE o.rn=1 AND o.race IS NOT NULL
     GROUP BY o.game,o.race
     ORDER BY o.game COLLATE \"C\", o.race COLLATE \"C\"", [$sourceGame]);
  $raceSightingRows = array_values(array_filter(census_rollup(
    'SELECT cgame game, race, all_count, week_count, day_count FROM census_race_windows WHERE source_game = ?
     ORDER BY cgame COLLATE "C", race COLLATE "C"', $sourceGame, fn() => Db::all(
    "SELECT c.cgame game, c.race, COUNT(*) all_count,
       SUM(CASE WHEN c.last_seen>=m.latest-604800 THEN 1 ELSE 0 END) week_count,
       SUM(CASE WHEN c.last_seen>=m.latest-86400 THEN 1 ELSE 0 END) day_count
     FROM $chars c JOIN datasets d ON d.game=c.game
     JOIN $latestByGame m ON m.game=c.cgame
     WHERE d.source_game=? AND c.rn=1 AND c.race IS NOT NULL
     GROUP BY c.cgame,c.race
     ORDER BY c.cgame COLLATE \"C\", c.race COLLATE \"C\"", [$sourceGame])), fn($r) => !isset($censused[$r['game']])));
  $raceWindowRows = array_merge($raceCensusRows, $raceSightingRows);
  $scans = Db::all(
    'SELECT ' . canonical_game_sql('p.game') . ' game, COUNT(*) samples, SUM(p.observed) observed, MAX(p.t) "lastT"
     FROM pop_samples p JOIN datasets d ON d.game = p.game
     WHERE d.source_game = ? GROUP BY ' . canonical_game_sql('p.game') . ' ORDER BY ' . canonical_game_sql('p.game') . ' COLLATE "C"', [$sourceGame]);
  // Only the collections that have guilds: a collection seen only outside the census
  // window still gets a unit from its guilds. The guild lists themselves (~400k rows on
  // WoW: Forever) are loaded by census_unit_guilds() for the one page that shows them.
  $guildGames = census_rollup(
    'SELECT cgame game FROM census_guild_counts WHERE source_game = ? GROUP BY cgame ORDER BY cgame COLLATE "C"', $sourceGame,
    fn() => Db::all("SELECT c.cgame game FROM $chars c JOIN datasets d ON d.game = c.game
       WHERE d.source_game = ? AND c.rn=1 AND TRIM(COALESCE(c.guild, '')) <> '' GROUP BY c.cgame ORDER BY c.cgame COLLATE \"C\"", [$sourceGame]));
  $zones = census_rollup(
    'SELECT cgame game, zone, characters, avg_level "avgLevel", max_level "maxLevel" FROM census_zones WHERE source_game = ?
     ORDER BY cgame COLLATE "C", zone COLLATE "C"', $sourceGame, fn() => Db::all(
    "SELECT c.cgame game, COALESCE(NULLIF(TRIM(c.zone), ''), 'Unknown') zone,
       COUNT(*) characters, CAST(ROUND(AVG(c.level)) AS INT) \"avgLevel\", MAX(c.level) \"maxLevel\"
     FROM $chars c JOIN datasets d ON d.game = c.game
     JOIN $latestByGame m ON m.game = c.cgame
     WHERE d.source_game = ? AND c.rn=1 AND c.last_seen >= m.latest - ?
     GROUP BY c.cgame, COALESCE(NULLIF(TRIM(c.zone), ''), 'Unknown')
     ORDER BY c.cgame COLLATE \"C\", COALESCE(NULLIF(TRIM(c.zone), ''), 'Unknown') COLLATE \"C\"", [$sourceGame, ZONE_WINDOW_DAYS * 86400]));

  $units = [];
  $realms = [];
  $lastT = 0;
  $unit = function (string $game) use (&$units, &$realms): string {
    if (!isset($units[$game])) {
      $label = str_starts_with($game, 'realm:') ? substr($game, 6) : $game;
      ['name' => $name, 'fac' => $fac] = split_realm($label);
      $realms[$name] = true;
      $units[$game] = ['game' => $game, 'realm' => $name, 'faction' => $fac !== '' ? $fac : 'Unknown',
        'races' => [], 'raceWindows' => ['all' => [], 'week' => [], 'day' => []], 'classes' => [], 'combos' => [], 'zones' => [], 'zoneCharacters' => 0,
        'characters' => 0, 'samples' => 0, 'observed' => 0];
    }
    return $game;
  };
  foreach ($rows as $r) {
    $u = &$units[$unit($r['game'])];
    $u['basis'] = isset($censused[$r['game']]) ? 'census' : 'sightings';
    $u['characters'] += $r['n'];
    if ($r['race'] !== null && $r['race'] !== '') $u['races'][$r['race']] = ($u['races'][$r['race']] ?? 0) + $r['n'];
    if ($r['cf'] !== null && $r['cf'] !== '') $u['classes'][$r['cf']] = ($u['classes'][$r['cf']] ?? 0) + $r['n'];
    if ($r['race'] !== null && $r['race'] !== '' && $r['cf'] !== null && $r['cf'] !== '') {
      $key = $r['race'] . "\t" . $r['cf'];
      $u['combos'][$key] = ($u['combos'][$key] ?? 0) + $r['n'];
    }
    unset($u);
  }
  foreach ($raceWindowRows as $r) {
    $u = &$units[$unit($r['game'])];
    $u['raceWindows']['all'][$r['race']] = $r['all_count'] ?: 0;
    $u['raceWindows']['week'][$r['race']] = $r['week_count'] ?: 0;
    $u['raceWindows']['day'][$r['race']] = $r['day_count'] ?: 0;
    unset($u);
  }
  foreach ($scans as $sc) {
    $u = &$units[$unit($sc['game'])];
    $u['samples'] += $sc['samples'] ?: 0;
    $u['observed'] += $sc['observed'] ?: 0;
    if (($sc['lastT'] ?: 0) > $lastT) $lastT = $sc['lastT'];
    unset($u);
  }
  foreach ($guildGames as $g) $unit($g['game']);
  foreach ($zones as $z) {
    $game = $unit($z['game']);
    $units[$game]['zoneCharacters'] += $z['characters'] ?: 0;
    $units[$game]['zones'][] = ['name' => $z['zone'], 'characters' => $z['characters'] ?: 0,
      'avgLevel' => $z['avgLevel'] ?: 0, 'maxLevel' => $z['maxLevel'] ?: 0];
  }
  foreach ($units as &$u) {
    $u['zones'] = js_sort($u['zones'], fn($a, $b) => js_or($b['characters'] - $a['characters'], fn() => js_cmp($a['name'], $b['name'])));
  }
  unset($u);
  $realmList = array_map('strval', array_keys($realms));
  sort($realmList, SORT_STRING);
  return $cache[$sourceGame] = [
    'groups' => merge_census_units(array_values($units)),
    'units' => array_values($units),
    'realms' => $realmList,
    'lastT' => $lastT,
    'zoneWindowDays' => ZONE_WINDOW_DAYS,
  ];
}

// Season of Discovery rune on one inspected item. NameplateInspect keeps the
// item's green tooltip lines ("green"): the enchant and the rune, since the
// rune is not in the item link. Enchant text carries numbers ("+7 Agility",
// "130 Armor"); a rune is a bare ability name ("Divine Storm"), listed after
// the enchant. Weapons, shirts and tabards take no runes, so their lines are
// always enchants ("Grand Crusader").
function gear_rune(array $g): ?string {
  if (in_array($g['slot'] ?? null, [4, 16, 17, 18, 19], true)) return null;
  $rune = null;
  foreach ($g['green'] ?? [] as $line) {
    $line = trim((string)$line);
    if ($line === '' || preg_match('/[\d+<>]/', $line) || str_starts_with($line, 'Set:')) continue;
    $rune = mb_substr($line, 0, 60);
  }
  return $rune;
}

// Distinct players inspected in the inspect window, without load_inspects' record cap.
// Null when published query data predates this count, so the page just omits it.
function recent_inspect_count(string $source): ?int {
  try {
    $row = Db::first('SELECT COUNT(DISTINCT guid) n FROM character_inspects WHERE source_game=?
      AND captured_at>=(SELECT MAX(captured_at) FROM character_inspects WHERE source_game=?)-?',
      [$source, $source, INSPECT_WINDOW_DAYS * 86400]);
  } catch (RuntimeException $e) {
    return null;
  }
  return $row['n'] ?? null;
}

/** Every sighting day of every character of one edition (three ? = the edition). */
function seen_sightings_live_sql(): string {
  [$og, $cg] = [canonical_game_sql('o.game'), canonical_game_sql('c.game')];
  return "SELECT $og g, o.character_key k, o.observed_at / 86400 dy FROM character_location_observations o
       JOIN datasets d ON d.game = o.game WHERE d.source_game = ?
     UNION SELECT $cg, c.character_key, c.first_seen / 86400 FROM characters c JOIN datasets d ON d.game = c.game WHERE d.source_game = ?
     UNION SELECT $cg, c.character_key, c.last_seen / 86400 FROM characters c JOIN datasets d ON d.game = c.game WHERE d.source_game = ?";
}

/**
 * Census-sweep sightings of one edition, ranked per character (one ? = the edition), with the
 * character key (k) the census build's incremental pass replaces them by. Game and sweep break
 * observed_at ties, so an incremental pass ranks exactly as a full build.
 */
function census_sightings_live_sql(string $sourceGame): string {
  $og = canonical_game_sql('o.game');
  $partition = $sourceGame === 'mop-classic' ? 'o.character_key' : "$og, o.character_key";
  return "SELECT $og game, o.race race, o.class_file cf, o.observed_at t,
         ROW_NUMBER() OVER (PARTITION BY $partition ORDER BY o.observed_at DESC, o.game COLLATE \"C\", o.sweep_id COLLATE \"C\") rn,
         o.character_key k
       FROM character_location_observations o
       JOIN population_sweeps s
         ON s.game = o.game AND s.source_game = o.source_game AND s.sweep_id = o.sweep_id
       JOIN population_sweep_queries q
         ON q.game = o.game AND q.source_game = o.source_game AND q.sweep_id = o.sweep_id
        AND q.query_index = o.query_index
       JOIN datasets d ON d.game = o.game
       WHERE d.source_game = ? AND s.label ILIKE 'census %' AND COALESCE(q.filter, '') NOT ILIKE '%z-%'";
}

// Distinct characters seen in the last 7 and 30 days and overall, each as a
// running total by UTC day (the "all" chart), per-day distinct counts ('daily':
// the 7- and 30-day charts, and the last 14 days for the front page's trend), and with the
// count for the same span just before it, for a change figure. A sighting is a
// /who observation or a character's first or last sighting. Days count back
// from the newest sighting, not from today. Null when published query data
// predates this, so the banner just omits it.
function seen_activity(string $source): ?array {
  try {
    if (census_cache_fresh()) {
      // build-census-cache.php ran seen_activity_rows() for this import.
      $row = Db::first('SELECT firsts, spans FROM census_seen_rows WHERE source_game = ?', [$source]);
      $firsts = $row ? json_decode($row['firsts'], true, 512, JSON_THROW_ON_ERROR) : [];
      $spans = $row ? json_decode($row['spans'], true, 512, JSON_THROW_ON_ERROR) : null;
    } else {
      [$firsts, $spans] = seen_activity_rows(seen_sightings_live_sql(), [$source, $source, $source]);
    }
  } catch (RuntimeException $e) {
    return null;
  }
  if (!$firsts || !$spans) return null;
  $new = [];
  foreach ($firsts as $r) $new[$r['span']][$r['dy']] = $r['n'];
  $first = (int)array_key_first($new['all']);
  $last = (int)array_key_last($new['all']);
  $span = function (string $key, int $from, string $n, string $p) use ($new, $last, $spans): array {
    $total = 0;
    $running = [];
    foreach (range($from, $last) as $d) $running[] = $total += $new[$key][$d] ?? 0;
    // Distinct characters seen on each day of the span; null when the cache predates a 30-day 'day' span.
    $daily = isset($new['day']) && ($spans['day30'] ?? false)
      ? array_map(fn($d) => $new['day'][$d] ?? 0, range($from, $last)) : null;
    return ['n' => $spans[$n], 'prev' => $spans[$p], 'firstDay' => $from, 'running' => $running, 'daily' => $daily];
  };
  // Distinct characters seen on each of the last 14 days (the front page's trend line);
  // null when the cache predates the 'day' span.
  $daily = isset($new['day']) ? array_map(fn($d) => $new['day'][$d] ?? 0, range($last - 13, $last)) : null;
  return [
    'lastDay' => $last,
    'daily' => $daily,
    'all' => $span('all', $first, 'nall', 'pall'),
    '30' => $span('30', max($first, $last - 29), 'n30', 'p30'),
    '7' => $span('7', max($first, $last - 6), 'n7', 'p7'),
  ];
}

/**
 * seen_activity()'s two query results over a sightings query (columns g, k, dy):
 * [new characters per day per span, distinct-character counts per span].
 */
function seen_activity_rows(string $sightings, array $params): array {
    // New characters per day within each span: a character counts on its first sighting day in the span.
    $firsts = Db::all("WITH s AS ($sightings), l AS (SELECT MAX(dy) dy FROM s),
      f AS (SELECT MIN(s.dy) a, MIN(s.dy) FILTER (WHERE s.dy > l.dy - 30) m30, MIN(s.dy) FILTER (WHERE s.dy > l.dy - 7) m7
        FROM s, l GROUP BY s.g, s.k, l.dy)
      SELECT 'all' span, a dy, COUNT(*) n FROM f GROUP BY a
      UNION ALL SELECT '30', m30, COUNT(*) FROM f WHERE m30 IS NOT NULL GROUP BY m30
      UNION ALL SELECT '7', m7, COUNT(*) FROM f WHERE m7 IS NOT NULL GROUP BY m7
      UNION ALL SELECT 'day', s.dy, COUNT(DISTINCT (s.g, s.k)) FROM s, l WHERE s.dy > l.dy - 30 GROUP BY s.dy
      ORDER BY 1, 2", $params);
    $spans = Db::first("WITH s AS ($sightings), l AS (SELECT MAX(dy) dy FROM s)
      SELECT COUNT(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 7) n7,
        COUNT(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 14 AND s.dy <= l.dy - 7) p7,
        COUNT(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 30) n30,
        COUNT(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 60 AND s.dy <= l.dy - 30) p30,
        COUNT(DISTINCT (s.g, s.k)) nall,
        COUNT(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy <= l.dy - 30) pall,
        true day30
      FROM s, l", $params);
    return [$firsts, $spans];
}

function load_inspects(string $source): array {
  static $cache = [];
  if (isset($cache[$source])) return $cache[$source];
  $latest = Db::first('SELECT MAX(captured_at) latest FROM character_inspects WHERE source_game=?', [$source]);
  $end = $latest['latest'] ?? 0;
  $end = $end ?: 0;
  $rows = Db::all('SELECT i.name, i.raw_name, i.class_file, i.race, i.level, i.guild, i.captured_at, i.realm, i.faction, i.match_status,
      i.game, i.character_key, i.import_string, i.raw_spec_id, i.raw_role, i.gear_json, i.nodes_json, i.collection_region
    FROM character_inspects_with_region i
    JOIN (SELECT guid,MAX(captured_at) t FROM character_inspects WHERE source_game=? GROUP BY guid) m
      ON m.guid=i.guid AND m.t=i.captured_at
    WHERE i.source_game=? AND i.captured_at>=? ORDER BY i.captured_at DESC,i.guid COLLATE "C" LIMIT 10001',
    [$source, $source, $end - INSPECT_WINDOW_DAYS * 86400]);
  $truncated = count($rows) > 10000;
  if ($truncated) array_pop($rows);
  $records = normalize_inspect_rows($source, $rows);
  $linkedKeys = [];
  foreach ($records as $r) if (($r['game'] ?? '') !== '') $linkedKeys[$r['game'] . ':' . js_string($r['characterKey'])] = true;
  $history = Db::first('SELECT COUNT(*) n FROM character_inspects WHERE source_game=?', [$source])['n'] ?? 0;
  $count = fn(callable $f) => count(array_filter($records, $f));
  $model = ['source' => $source, 'lastT' => $end, 'windowDays' => INSPECT_WINDOW_DAYS, 'truncated' => $truncated, 'records' => $records,
    'coverage' => ['inspected' => count($records), 'withSelectedTalents' => $count(fn($r) => count($r['talents']) > 0),
      'withGear' => $count(fn($r) => count($r['gear']) > 0), 'linked' => count($linkedKeys), 'unmatched' => $count(fn($r) => ($r['game'] ?? '') === ''),
      'ambiguous' => $count(fn($r) => $r['matchStatus'] === 'ambiguous'), 'history' => $history ?: 0]];
  return $cache[$source] = $model;
}

function normalize_inspect_rows(string $source, array &$rows): array {
  $records = []; $shared = [];
  // Raw rows are let go as they are read, and equal gear items, builds and strings are kept once.
  for ($n = 0, $c = count($rows); $n < $c; $n++) {
    $r = $rows[$n]; $rows[$n] = null;
    $e = ['class' => $r['class_file'], 'spec' => $r['raw_spec_id'], 'list' => json_decode($r['nodes_json'], true)];
    $build = describe_build($e, $source);
    $game = $r['game'];
    $realm = ($r['realm'] ?? '') !== '' ? $r['realm']
      : (($game !== null && ($x = preg_replace('/-(Alliance|Horde)$/', '', preg_replace('/^realm:/', '', $game))) !== '') ? $x : null);
    $faction = ($r['faction'] ?? '') !== '' ? $r['faction']
      : (preg_match('/-(Alliance|Horde)$/', $game ?? '', $m) ? $m[1] : null);
    $gear = [];
    if (($r['gear_json'] ?? '') !== '')
      foreach (json_decode($r['gear_json'], true) as $g)
        $gear[] = ['slot' => $g['slot'] ?? null, 'id' => $g['id'] ?? null, 'name' => $g['name'] ?? null, 'quality' => $g['quality'] ?? null, 'enchant' => $g['enchant'] ?? null,
          'rune' => $source === 'sod' ? gear_rune($g) : null];
    foreach ($gear as $i => $g) $gear[$i] = $shared['g' . serialize($g)] ??= $g;
    foreach ($build['talents'] ?? [] as $i => $t) $build['talents'][$i] = $shared['t' . serialize($t)] ??= $t;
    foreach ($build as $k => $v) if (is_array($v)) $build[$k] = $shared['b' . $k . md5(serialize($v))] ??= $v;
    foreach (['guild', 'realm', 'faction', 'game', 'collection_region'] as $k) if (is_string($r[$k])) $r[$k] = $shared['s' . $r[$k]] ??= $r[$k];
    if (is_string($realm)) $realm = $shared['s' . $realm] ??= $realm;
    if (is_string($faction)) $faction = $shared['s' . $faction] ??= $faction;
    $records[] = ['name' => $r['name'], 'rawName' => $r['raw_name'], 'classFile' => $r['class_file'], 'race' => $r['race'], 'level' => $r['level'],
      'guild' => ($r['guild'] ?? '') !== '' ? $r['guild'] : null, 'time' => $r['captured_at'],
      'realm' => $realm, 'region' => $r['collection_region'], 'faction' => $faction,
      'matchStatus' => $r['match_status'], 'game' => $game, 'characterKey' => $r['character_key'],
      'importString' => $r['import_string'], 'rawSpecID' => $r['raw_spec_id'], 'rawRole' => $r['raw_role'],
      'gear' => $gear] + $build;
  }
  return $records;
}

/** All retained readable in-game inspections for a single Forever class. */
function forever_class_inspect_records(string $classFile): array {
  $rows = Db::uncached("SELECT DISTINCT ON (i.guid)
      i.name,i.raw_name,i.class_file,i.race,i.level,i.guild,i.captured_at,i.realm,i.faction,i.match_status,
      i.game,i.character_key,i.import_string,i.raw_spec_id,i.raw_role,'' AS gear_json,i.nodes_json,i.collection_region
    FROM character_inspects_with_region i
    WHERE i.source_game='forever' AND i.class_file=?
      AND jsonb_typeof(NULLIF(i.nodes_json,'')::jsonb)='array' AND NULLIF(i.nodes_json,'')::jsonb<>'[]'::jsonb
    ORDER BY i.guid,i.captured_at DESC", [$classFile]);
  return normalize_inspect_rows('forever', $rows);
}

/** Region/name identity shared by Forever inspections and realm-free Armory profiles. */
function forever_talent_identity(array $r): ?string {
  $name = trim((string)($r['name'] ?? ''));
  if ($name === '') return null;
  $rawName = trim((string)($r['rawName'] ?? ''));
  $surname = trim((string)($r['realm'] ?? ''));
  if ($rawName !== '' && $surname !== '' && js_lower($rawName) === js_lower($name . '-' . $surname))
    $name .= ' ' . $surname;
  $region = js_lower((string)($r['region'] ?? ''));
  if ($region === '' && preg_match('/^CAMWOW\s+(US|EU|KR|TW|AU)/i', (string)($r['realm'] ?? ''), $m)) $region = js_lower($m[1]) === 'au' ? 'us' : js_lower($m[1]);
  if ($region === '' && preg_match('/^realm:(us|eu|kr|tw):/i', (string)($r['game'] ?? ''), $m)) $region = js_lower($m[1]);
  return $region !== '' ? $region . '|' . js_lower($name) : null;
}

/** A Blizzard equipment list (equipped_items) as inspect gear rows; enchantments may be a list or a flag. */
function armory_gear(array $items): array {
  static $slots = ['HEAD'=>1,'NECK'=>2,'SHOULDER'=>3,'SHIRT'=>4,'CHEST'=>5,'WAIST'=>6,'LEGS'=>7,'FEET'=>8,'WRIST'=>9,
    'HANDS'=>10,'FINGER_1'=>11,'FINGER_2'=>12,'TRINKET_1'=>13,'TRINKET_2'=>14,'BACK'=>15,'MAIN_HAND'=>16,'OFF_HAND'=>17,
    'RANGED'=>18,'TABARD'=>19];
  static $qualities = ['POOR'=>0,'COMMON'=>1,'UNCOMMON'=>2,'RARE'=>3,'EPIC'=>4,'LEGENDARY'=>5,'ARTIFACT'=>6,'HEIRLOOM'=>7];
  $gear = [];
  foreach ($items as $it) {
    $slot = $slots[$it['slot']['type'] ?? ''] ?? null; $id = (int)($it['item']['id'] ?? 0);
    if ($slot === null || !$id) continue;
    $gear[] = ['slot' => $slot, 'id' => $id, 'name' => $it['name'] ?? "Item $id",
      'quality' => $qualities[$it['quality']['type'] ?? ''] ?? null, 'enchant' => !empty($it['enchantments']), 'rune' => null];
  }
  return $gear;
}

/**
 * Newest stored Forever Armory equipment of the characters that logged in at or after $since (every character
 * when null), keyed "region:character_id", read a page of characters at a time from the typed rows
 * (tools/forever-armory-equipment-pg.sql): the raw equipment JSON must never be loaded here.
 */
function forever_armory_gear(?string $since = null): array {
  $out = []; $shared = [];
  $afterRegion = ''; $afterId = -1;
  $cut = $since === null ? '' : ' AND p.last_login_at >= ?';
  while (true) {
    try {
      $chars = Db::uncached("SELECT c.region, c.character_id FROM forever_armory_equipment_chars c
        JOIN forever_armory_profiles p USING (region, character_id)
        WHERE (c.region, c.character_id) > (?, ?)$cut ORDER BY c.region, c.character_id LIMIT 2000",
        array_merge([$afterRegion, $afterId], $since === null ? [] : [$since]));
    } catch (PDOException $e) {
      if (in_array($e->getCode(), ['42P01', '42703'], true)) {
        return forever_armory_gear_from_snapshots($since);
      }
      throw $e;
    }
    if (!$chars) break;
    $last = $chars[count($chars) - 1];
    $afterRegion = (string)$last['region']; $afterId = (int)$last['character_id'];
    $rows = Db::uncached("SELECT e.region, e.character_id, e.slot, e.item_id, e.name, e.quality, e.enchanted
      FROM forever_armory_equipped e WHERE (e.region, e.character_id) >= (?, ?) AND (e.region, e.character_id) <= (?, ?)
        AND EXISTS (SELECT 1 FROM forever_armory_profiles p WHERE p.region = e.region AND p.character_id = e.character_id$cut)
      ORDER BY e.region, e.character_id", array_merge([(string)$chars[0]['region'], (int)$chars[0]['character_id'], $afterRegion, $afterId],
        $since === null ? [] : [$since]));
    unset($chars);
    $items = []; $cur = null;
    $flush = function () use (&$out, &$shared, &$items, &$cur): void {
      if ($cur === null) return;
      $gear = armory_gear($items);
      foreach ($gear as $i => $g) $gear[$i] = $shared[serialize($g)] ??= $g;
      $out[$cur] = $gear;
    };
    foreach ($rows as $r) {
      $id = $r['region'] . ':' . $r['character_id'];
      if ($id !== $cur) { $flush(); $cur = $id; $items = []; }
      $items[] = ['item' => ['id' => (int)$r['item_id']], 'name' => $r['name'], 'slot' => ['type' => $r['slot']],
        'quality' => ['type' => $r['quality']], 'enchantments' => $r['enchanted'] === true || $r['enchanted'] === 't'];
    }
    $flush();
    unset($rows);
  }
  return $out;
}

/** Transitional read for servers where the typed equipment tables are still unavailable. */
function forever_armory_gear_from_snapshots(?string $since): array {
  $cut = $since === null ? '' : ' AND p.last_login_at >= ?';
  $rows = Db::uncached("WITH latest AS (
      SELECT DISTINCT ON (s.region,s.character_id) s.region,s.character_id,s.equipment_json
      FROM forever_armory_snapshots s JOIN forever_armory_profiles p USING (region,character_id)
      WHERE s.equipment_json IS NOT NULL$cut ORDER BY s.region,s.character_id,s.snapshot_at DESC
    )
    SELECT region,character_id,
      (SELECT jsonb_agg(jsonb_build_object('item', jsonb_build_object('id', i->'item'->'id'), 'name', i->'name',
        'slot', jsonb_build_object('type', i->'slot'->'type'), 'quality', jsonb_build_object('type', i->'quality'->'type'),
        'enchantments', jsonb_typeof(i->'enchantments') = 'array' AND jsonb_array_length(i->'enchantments') > 0))
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(equipment_json->'equipped_items') = 'array'
          THEN equipment_json->'equipped_items' ELSE '[]'::jsonb END) i) items FROM latest",
    $since === null ? [] : [$since]);
  $gear = []; $shared = [];
  foreach ($rows as $i => $row) {
    $items = armory_gear(json_decode($row['items'] ?: '[]', true) ?: []);
    foreach ($items as &$item) $item = $shared[serialize($item)] ??= $item;
    unset($item);
    $gear[$row['region'] . ':' . $row['character_id']] = $items;
    unset($rows[$i]);
  }
  return $gear;
}

/** Latest active Armory talent build and equipment for each stored Forever character, normalized like character_inspects. */
function forever_armory_talent_records(?int $classId = null, bool $withGear = true): array {
  static $cached = [];
  if ($classId === null && ($hit = $cached[$withGear] ?? ($withGear ? null : $cached[true] ?? null)) !== null) return $hit;
  try {
    $since = null;
    if ($classId !== null) {
      // The class rollup needs talents only, so it can read every profile in the class.
      $where = ' WHERE p.class_id = ? AND lower(p.class_name) = ?';
      $params = [$classId, js_lower(CLASS_META[FOREVER_CLASS_FILES[$classId]][0])];
    } else {
      // Shared gear and talent pages retain their memory bound.
      $cut = Db::uncached('SELECT last_login_at FROM forever_armory_profiles
        ORDER BY last_login_at DESC NULLS LAST OFFSET ' . (ARMORY_AGGREGATE_LIMIT - 1) . ' LIMIT 1');
      $since = $cut ? $cut[0]['last_login_at'] : null;
      $where = !$cut ? '' : ($since === null ? ' WHERE p.last_login_at IS NOT NULL' : ' WHERE p.last_login_at >= ?');
      $params = $since === null ? [] : [$since];
    }
    // Reads the chosen characters' newest talent rows directly: forever_armory_current_builds groups every
    // talent row of every character before any filter applies (23 s average on live). Each selected character's
    // newest snapshot is read by primary key, and only the talent group the loop below keeps (the active one,
    // else the first) is returned. Profiles are sorted before the join so the result needs only an incremental sort.
    $rows = Db::uncached("SELECT p.region,p.character_id,p.full_name,p.ruleset_name,p.class_name,p.level,p.last_login_at,p.fetched_at,
        b.group_index,b.specialization_index,b.is_active,b.talents,p.race_name,p.faction,p.guild_name
      FROM (SELECT * FROM forever_armory_profiles p$where ORDER BY p.region,p.character_id) p
      CROSS JOIN LATERAL (SELECT max(s.snapshot_at) AS snap FROM forever_armory_snapshots s
        WHERE s.region=p.region AND s.character_id=p.character_id) l
      CROSS JOIN LATERAL (SELECT * FROM (
          SELECT t.group_index,t.specialization_index,t.is_active,
            jsonb_agg(jsonb_build_object('id',t.talent_id,'name',t.talent_name,'rank',t.talent_rank,'spell_id',t.spell_id)
              ORDER BY t.talent_index) FILTER (WHERE t.talent_id IS NOT NULL) AS talents,
            first_value(t.group_index) OVER (ORDER BY t.is_active DESC,t.group_index,t.specialization_index) AS chosen
          FROM forever_armory_talents t
          WHERE t.region=p.region AND t.character_id=p.character_id AND t.snapshot_at=l.snap
          GROUP BY t.group_index,t.specialization_index,t.is_active,t.specialization_id,t.specialization_name,t.spent_points
        ) g WHERE g.group_index=g.chosen) b
      ORDER BY p.region,p.character_id,b.is_active DESC,b.group_index,b.specialization_index", $params);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return [];
    throw $e;
  }
  $gearById = $classId === null && $withGear ? forever_armory_gear($since === null ? null : (string)$since) : [];
  $shared = [];
  $classFiles = [];
  foreach (CLASS_META as $file => $meta) $classFiles[js_lower($meta[0])] = $file;
  $catalog = talent_catalogs()['forever'];
  $definitions = []; $spells = [];
  foreach ($catalog as $node => $t) {
    if (isset($t['definition'])) $definitions[(string)$t['definition']] = $t;
    if (isset($t['spell'])) $spells[(string)$t['spell']] = $t;
  }
  // Rows come ordered by character, so each character's record is built as soon as its rows are read:
  // every decoded talent list held at once took ~150 MB of the 512 MB web worker.
  $records = [];
  $emit = function (string $id, array $g) use (&$records, &$shared, $classFiles, &$gearById): void {
    $r = $g['row']; $classFile = $classFiles[js_lower((string)$r['class_name'])] ?? null;
    if ($classFile === null) return;
    $build = describe_build(['class' => $classFile, 'list' => $g['list']], 'forever');
    $time = strtotime((string)($r['last_login_at'] ?: $r['fetched_at'])) ?: 0;
    $gear = $gearById[$id] ?? [];
    // Thousands of characters share the same talents, builds and items: keep one copy of each (as Retail's records).
    foreach ($gear as $i => $item) $gear[$i] = $shared['g' . serialize($item)] ??= $item;
    foreach ($build['talents'] as $i => $t) $build['talents'][$i] = $shared['t' . serialize($t)] ??= $t;
    foreach ($build as $k => $v) if (is_array($v)) $build[$k] = $shared['b' . $k . md5(serialize($v))] ??= $v;
    foreach (['race_name', 'ruleset_name', 'faction', 'guild_name', 'region'] as $k) if (is_string($r[$k])) $r[$k] = $shared['s' . $r[$k]] ??= $r[$k];
    $records[] = ['name' => $r['full_name'], 'classFile' => $classFile, 'race' => $r['race_name'], 'level' => (int)$r['level'],
      'guild' => $r['guild_name'] ?: null, 'time' => $time, 'region' => $r['region'], 'realm' => $r['ruleset_name'],
      'faction' => $r['faction'], 'matchStatus' => 'armory', 'game' => null,
      'characterKey' => 'armory:' . $r['region'] . ':' . $r['character_id'], 'importString' => null,
      'rawSpecID' => null, 'rawRole' => null, 'gear' => $gear, 'provenance' => 'armory'] + $build;
  };
  $id = null; $group = null; $chosen = null;
  for ($n = 0, $c = count($rows); $n < $c; $n++) {
    $r = $rows[$n]; $rows[$n] = null;
    $rid = $r['region'] . ':' . $r['character_id'];
    if ($rid !== $id) {
      if ($group !== null) $emit($id, $group);
      $id = $rid; $chosen = (int)$r['group_index']; $group = ['row' => $r, 'list' => []];
    }
    if ((int)$r['group_index'] !== $chosen) continue;
    foreach (json_decode($r['talents'] ?: '[]', true) ?: [] as $t) {
      $mapped = $definitions[(string)($t['id'] ?? '')] ?? $spells[(string)($t['spell_id'] ?? '')] ?? null;
      $group['list'][] = [
        'node' => $mapped['node'] ?? ('definition:' . js_string($t['id'] ?? 'unknown')),
        'rank' => (int)($t['rank'] ?? 0), 'max' => (int)($mapped['max'] ?? max(1, (int)($t['rank'] ?? 1))),
        'spell' => isset($t['spell_id']) ? (int)$t['spell_id'] : null,
        'name' => $t['name'] ?? ($mapped['name'] ?? 'Unknown talent'),
      ];
    }
  }
  if ($group !== null) $emit($id, $group);
  if ($classId === null) $cached[$withGear] = $records;
  return $records;
}

// Aggregate pages read at most this many Armory characters (most recently logged in), as inspects
// stop at 10,000: every record is held in the 512 MB web worker. Character pages use them all.
const ARMORY_AGGREGATE_LIMIT = 20000;

/**
 * Classic-tree Armory talents of the active build, compacted in PostgreSQL from the raw specializations
 * JSON (the slim copies keep only Retail's shape): [{n talent id, r rank, s spell, nm name, b tree name}].
 * Classic editions list each tree under specialization_groups; MoP Classic lists each spec's picks under
 * specializations, and the active one is chosen.
 */
const ARMORY_CLASSIC_TALENTS_SQL = "COALESCE(
  (SELECT jsonb_agg(jsonb_build_object('n', t->'talent'->'id', 'r', COALESCE(t->'talent_rank', '1'::jsonb),
      's', t->'spell_tooltip'->'spell'->'id', 'nm', COALESCE(t->'talent'->'name', t->'spell_tooltip'->'spell'->'name'),
      'b', sp->'specialization_name'))
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(j.sj->'specialization_groups') = 'array' THEN j.sj->'specialization_groups' ELSE '[]'::jsonb END) g,
      jsonb_array_elements(CASE WHEN jsonb_typeof(g->'specializations') = 'array' THEN g->'specializations' ELSE '[]'::jsonb END) sp,
      jsonb_array_elements(CASE WHEN jsonb_typeof(sp->'talents') = 'array' THEN sp->'talents' ELSE '[]'::jsonb END) t
    WHERE COALESCE((g->>'is_active')::boolean, true)),
  (SELECT jsonb_agg(jsonb_build_object('n', t->'talent'->'id', 'r', COALESCE(t->'talent_rank', '1'::jsonb),
      's', t->'spell_tooltip'->'spell'->'id', 'nm', COALESCE(t->'talent'->'name', t->'spell_tooltip'->'spell'->'name')))
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(j.sj->'specializations') = 'array' THEN j.sj->'specializations' ELSE '[]'::jsonb END) sp,
      jsonb_array_elements(CASE WHEN jsonb_typeof(sp->'talents') = 'array' THEN sp->'talents' ELSE '[]'::jsonb END) t
    WHERE sp->'specialization'->>'id' = j.sj->'active_specialization'->>'id'))";

/** Node facts (tree, position, max rank) seen in an edition's inspects, for Armory talents that lack them. */
function inspect_talent_nodes(string $source): array {
  static $cache = [];
  if (isset($cache[$source])) return $cache[$source];
  $nodes = [];
  foreach (load_inspects($source)['records'] as $r)
    foreach ($r['talents'] as $t)
      $nodes[$r['classFile'] . "\t" . js_string($t['node'])] ??= ['tree' => $t['tree'] ?? null, 'x' => $t['x'] ?? null,
        'y' => $t['y'] ?? null, 'max' => $t['max'] ?? null];
  return $cache[$source] = $nodes;
}

/**
 * The fields character_armory_records() reads from a slim specializations copy, rebuilt from the typed
 * character_armory_builds columns of one query row (tools/armory-builds-pg.sql); [] when there is none.
 */
function armory_build_specs(array $r): array {
  if ($r['active_spec_id'] === null && $r['active_spec_name'] === null && $r['build_talents'] === null && empty($r['has_loadout'])) return [];
  $loadout = ['selected_hero_talent_tree' => ['name' => $r['hero_tree']]];
  $keys = ['selected_class_talents', 'selected_spec_talents', 'selected_hero_talents'];
  foreach (json_decode($r['build_talents'] ?: '[]', true) ?: [] as [$tree, $entry, $rank, $points, $talentId, $talentName, $spellId, $spellName])
    $loadout[$keys[$tree]][] = ['id' => $entry, 'rank' => $rank, 'default_points' => $points, 'tooltip' => [
      'talent' => ['id' => $talentId, 'name' => $talentName], 'spell_tooltip' => ['spell' => ['id' => $spellId, 'name' => $spellName]]]];
  $hasLoadout = $r['has_loadout'] === true || $r['has_loadout'] === 't';
  return ['active_specialization' => ['id' => $r['active_spec_id'], 'name' => $r['active_spec_name']],
    'specializations' => $hasLoadout ? [['loadouts' => [$loadout]]] : []];
}

/** Latest Armory build and equipment of every edition tools/sync-character-armory.py enriches, normalized like character_inspects. */
function character_armory_records(string $source): array {
  static $cache = [];
  if (isset($cache[$source])) return $cache[$source];
  if (!in_array($source, ['retail', 'mop-classic', 'classic-progression', 'classic', 'sod', 'hardcore'], true)) return $cache[$source] = [];
  $retail = $source === 'retail';
  $classFiles = FOREVER_CLASS_FILES + [6 => 'DEATHKNIGHT', 10 => 'MONK', 12 => 'DEMONHUNTER', 13 => 'EVOKER'];
  $catalog = $source === 'classic-progression' ? talent_catalogs()['tbc']
    : (in_array($source, ['classic', 'sod', 'hardcore'], true) ? talent_catalogs()['classic'] : []);
  $seenNodes = $retail ? [] : inspect_talent_nodes($source);
  $records = []; $shared = [];
  // Slim snapshot copies (tools/armory-slim-pg.sql), a page at a time: the raw
  // Blizzard JSON is ~350 KB per Retail character and must never be loaded here.
  // The other editions are a few thousand characters; their talents come compacted from the raw JSON.
  $talentSql = $retail ? 'NULL::jsonb' : '(SELECT ' . ARMORY_CLASSIC_TALENTS_SQL . ' FROM (SELECT x.specializations_json sj
      FROM character_armory_snapshots x WHERE x.source_game=p.source_game AND x.region=p.region AND x.character_id=p.character_id
        AND x.specializations_json IS NOT NULL ORDER BY x.snapshot_at DESC LIMIT 1) j)';
  $afterRegion = ''; $afterId = -1;
  try {
    // The newest ARMORY_AGGREGATE_LIMIT logins: the cut is the last login time they reach.
    $cut = Db::uncached('SELECT last_login_at FROM character_armory_profiles WHERE source_game=?
      ORDER BY last_login_at DESC NULLS LAST OFFSET ' . (ARMORY_AGGREGATE_LIMIT - 1) . ' LIMIT 1', [$source]);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return $cache[$source] = [];
    throw $e;
  }
  $cutSql = !$cut ? '' : ($cut[0]['last_login_at'] === null ? ' AND p.last_login_at IS NOT NULL' : ' AND p.last_login_at >= ?');
  $cutArgs = $cut && $cut[0]['last_login_at'] !== null ? [$cut[0]['last_login_at']] : [];
  while (true) {
  try {
    $rows = Db::uncached("SELECT p.region,p.character_id,p.name,p.realm_name,p.class_id,p.class_name,p.race_name,p.level,
        p.faction,p.guild_name,p.last_login_at,p.fetched_at,s.snapshot_at,
        s.specializations specializations_json,s.equipment equipment_json,$talentSql classic_talents,
        b.active_spec_id,b.active_spec_name,b.has_loadout,b.hero_tree,
        (SELECT json_agg(json_build_array(b.trees[i],b.entries[i],b.ranks[i],b.default_points[i],r.talent_id,r.talent_name,r.spell_id,r.spell_name) ORDER BY i)
          FROM generate_subscripts(b.trees,1) i LEFT JOIN armory_talent_refs r ON r.ref_id=b.refs[i]) build_talents,
        (SELECT json_agg(json_build_object('slot',json_build_object('type',g.slot_type),'item',json_build_object('id',g.item_id),
            'name',v.name,'quality',json_build_object('type',v.quality),'enchantments',cardinality(g.enchants)>0) ORDER BY g.ord)
          FROM character_armory_gear g JOIN armory_item_variants v USING (variant_id)
          WHERE (g.source_game,g.region,g.character_id)=(p.source_game,p.region,p.character_id)) typed_gear
      FROM character_armory_profiles p JOIN LATERAL (
        SELECT snapshot_at,specializations,equipment FROM character_armory_slim s
        WHERE s.source_game=p.source_game AND s.region=p.region AND s.character_id=p.character_id
        ORDER BY snapshot_at DESC LIMIT 1) s ON true
      LEFT JOIN character_armory_builds b ON (b.source_game,b.region,b.character_id,b.snapshot_at)=(p.source_game,p.region,p.character_id,s.snapshot_at)
      WHERE p.source_game=?$cutSql AND (p.region,p.character_id) > (?,?)
      ORDER BY p.region,p.character_id LIMIT 500", [$source, ...$cutArgs, $afterRegion, $afterId]);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return $cache[$source] = [];
    throw $e;
  }
  if (!$rows) break;
  $afterRegion = (string)$rows[count($rows) - 1]['region']; $afterId = (int)$rows[count($rows) - 1]['character_id'];
  foreach ($rows as $r) {
    $classFile = $classFiles[(int)$r['class_id']] ?? null;
    if ($classFile === null) continue;
    $specs = $r['specializations_json'] !== null ? (json_decode($r['specializations_json'], true) ?: []) : armory_build_specs($r);
    $activeID = (int)($specs['active_specialization']['id'] ?? 0);
    $list = [];
    if ($retail) {
      $loadout = retail_armory_loadout($specs);
      foreach ([['selected_class_talents','Class'], ['selected_spec_talents',$specs['active_specialization']['name'] ?? 'Specialization'],
        ['selected_hero_talents',$loadout['selected_hero_talent_tree']['name'] ?? 'Hero']] as [$key,$branch])
        foreach ($loadout[$key] ?? [] as $t) {
          $tip = $t['tooltip'] ?? []; $spell = $tip['spell_tooltip']['spell'] ?? []; $talent = $tip['talent'] ?? [];
          $rank = max(1, (int)($t['rank'] ?? $t['default_points'] ?? 1));
          $list[] = ['node' => (string)($t['id'] ?? $talent['id'] ?? ''), 'rank' => $rank, 'max' => $rank,
            'spell' => isset($spell['id']) ? (int)$spell['id'] : null, 'name' => $talent['name'] ?? ($spell['name'] ?? 'Unknown talent'),
            'branch' => $branch, 'tree' => $key];
        }
    } else {
      // Classic trees: the talent id is the inspect node; MoP Classic: the talent id with the tier inspects report.
      foreach (json_decode($r['classic_talents'] ?: '[]', true) ?: [] as $t) {
        if (!isset($t['n'])) continue;
        $node = (int)$t['n']; $rank = max(1, (int)($t['r'] ?? 1));
        $known = $seenNodes[$classFile . "\t" . $node] ?? []; $cat = $catalog[$node] ?? null;
        $cat = $cat && $cat['classFile'] === $classFile ? $cat : null;
        $list[] = ['node' => $node, 'tree' => $known['tree'] ?? null, 'spell' => $source === 'mop-classic' && isset($t['s']) ? (int)$t['s'] : 0,
          'branch' => (string)($t['b'] ?? ''), 'name' => $t['nm'] ?? 'Unknown talent', 'rank' => $rank,
          'max' => (int)($cat['max'] ?? $known['max'] ?? $rank), 'x' => $known['x'] ?? null, 'y' => $known['y'] ?? null,
          'entry' => null, 'definition' => null, 'groups' => []];
      }
    }
    $build = describe_build(['class' => $classFile, 'spec' => $activeID ?: null, 'list' => $list], $source);
    // Worn gear from the typed tables (tools/armory-typed-pg.sql); the slim JSON copy only for a character without them.
    $equipment = $r['typed_gear'] !== null ? ['equipped_items' => json_decode($r['typed_gear'], true) ?: []]
      : (json_decode($r['equipment_json'] ?: '{}', true) ?: []);
    $gear = armory_gear($equipment['equipped_items'] ?? []);
    $time = strtotime((string)($r['last_login_at'] ?: $r['snapshot_at'] ?: $r['fetched_at'])) ?: 0;
    // Tens of thousands of characters pick from the same few thousand talents and items: keep one
    // copy of each (PHP shares equal arrays copy-on-write), or this list needs gigabytes.
    foreach ($build['talents'] as $i => $t) $build['talents'][$i] = $shared['t' . serialize($t)] ??= $t;
    foreach ($gear as $i => $g) $gear[$i] = $shared['g' . serialize($g)] ??= $g;
    foreach ($build as $k => $v) if (is_array($v)) $build[$k] = $shared['b' . $k . md5(serialize($v))] ??= $v;
    foreach (['race_name', 'realm_name', 'faction', 'guild_name', 'region'] as $k) if (is_string($r[$k])) $r[$k] = $shared['s' . $r[$k]] ??= $r[$k];
    $records[] = ['name' => $r['name'], 'classFile' => $classFile, 'race' => $r['race_name'], 'level' => (int)$r['level'],
      'guild' => $r['guild_name'] ?: null, 'time' => $time, 'region' => $r['region'], 'realm' => $r['realm_name'],
      'faction' => $r['faction'], 'matchStatus' => 'armory', 'game' => null,
      'characterKey' => 'armory:' . $source . ':' . $r['region'] . ':' . $r['character_id'], 'importString' => null,
      'rawSpecID' => $activeID ?: null, 'rawRole' => null, 'gear' => $gear, 'provenance' => 'armory'] + $build;
  }
  }
  return $cache[$source] = $records;
}

function talent_sample_identity(string $source, array $r): ?string {
  if ($source === 'forever') return forever_talent_identity($r);
  $name = trim((string)($r['name'] ?? '')); $realm = trim((string)($r['realm'] ?? ''));
  $region = js_lower((string)($r['region'] ?? ''));
  return $name !== '' && $realm !== '' && $region !== '' ? $region . '|' . js_lower($realm) . '|' . js_lower($name) : null;
}

/** Choose one readable build per character, using the newer observation when both are readable. */
function merge_talent_records(string $source, array $inspects, array $armory): array {
  $combined = [];
  $add = function (array $r) use (&$combined, $source): void {
    $r['provenance'] ??= 'inspect';
    $identity = talent_sample_identity($source, $r) ?? ($r['provenance'] . ':' . js_string($r['characterKey'] ?? count($combined)));
    $valid = count($r['talents'] ?? []) > 0 && ($r['classification'] ?? '') !== 'Unknown build';
    if (!isset($combined[$identity])) { $combined[$identity] = ['record' => $r, 'valid' => $valid]; return; }
    $old = $combined[$identity];
    if (($valid && !$old['valid']) || ($valid === $old['valid'] && ($r['time'] ?? 0) > ($old['record']['time'] ?? 0))) {
      if (!$r['gear'] && $old['record']['gear']) $r['gear'] = $old['record']['gear'];
      $combined[$identity] = ['record' => $r, 'valid' => $valid];
    } elseif (!$old['record']['gear'] && $r['gear']) {
      $combined[$identity]['record']['gear'] = $r['gear'];
    }
  };
  foreach ($inspects as $r) $add($r);
  foreach ($armory as $r) $add($r);
  return array_values(array_map(fn($x) => $x['record'], $combined));
}

/**
 * Records used by the talent, gear, class and race pages: the newest valid record per character across
 * in-game inspects and the Armory, for every edition. When the chosen record has no gear, the other
 * source's gear for the same character is kept. Without $withGear, Forever's Armory records carry no gear
 * (the talents page never reads it, and loading it cost 11-28 s on live).
 */
function load_talent_samples(string $source, bool $withGear = true): array {
  static $cache = [];
  if (($hit = $cache[$source][$withGear] ?? ($withGear ? null : $cache[$source][true] ?? null)) !== null) return $hit;
  $inspects = load_inspects($source);
  $armory = $source === 'forever' ? forever_armory_talent_records(null, $withGear) : character_armory_records($source);
  $records = merge_talent_records($source, $inspects['records'], $armory);
  $sources = ['inspect' => 0, 'armory' => 0];
  foreach ($records as $r) $sources[$r['provenance']] = ($sources[$r['provenance']] ?? 0) + 1;
  $count = fn(callable $f) => count(array_filter($records, $f));
  $coverage = $inspects['coverage'] + ['armory' => 0, 'combined' => 0, 'inspectUsed' => 0, 'armoryUsed' => 0];
  $coverage['combined'] = count($records); $coverage['inspectUsed'] = $sources['inspect']; $coverage['armoryUsed'] = $sources['armory'];
  $coverage['armory'] = count($armory);
  $coverage['withSelectedTalents'] = $count(fn($r) => count($r['talents'] ?? []) > 0);
  $coverage['withGear'] = $count(fn($r) => count($r['gear'] ?? []) > 0);
  return $cache[$source][$withGear] = array_merge($inspects, ['records' => $records,
    'lastT' => max([$inspects['lastT'], ...array_map(fn($r) => $r['time'] ?? 0, $records)]),
    'coverage' => $coverage, 'sources' => $sources]);
}
