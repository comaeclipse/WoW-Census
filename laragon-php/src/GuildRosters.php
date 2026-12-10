<?php
// Guild rosters: one page per realm guild at /guilds/<id>/ (/classic/guilds/<id>/, ...),
// listing every character whose latest recorded guild is that guild.
//
// A page reads only its own guild's members from PostgreSQL. Specs are counted
// from inspections but never tied to a name on the page.

declare(strict_types=1);

require_once __DIR__ . '/GuildMembership.php';

// Blizzard guild 22648067. The connected-realm /who tag names its home realm.
const TRUE_FREEDOM_ID = '576508665255';
const TRUE_FREEDOM_ALIAS_ID = '476173590530';
const TRUE_FREEDOM_HOME = ['realm:us:mop-classic:Pagle-Alliance', 'True Freedom'];
const TRUE_FREEDOM_ALIAS = ['realm:us:mop-classic:Nazgrim-Alliance', 'True Freedom-Pagle'];

function guild_canonical_identity(string $source, string $game, string $guild): array {
  return $source === 'mop-classic' && [$game, $guild] === TRUE_FREEDOM_ALIAS ? TRUE_FREEDOM_HOME : [$game, $guild];
}

/**
 * The collection a guild belongs to. Usually its realm and faction (the census game). Forever has no
 * player-facing realms: the game places players on hidden servers behind each ruleset, and Blizzard
 * keys guilds by region and name, so one Forever guild is seen on several collector realms. There
 * the scope is region, realm type and faction ("forever:us:RP PvP:Alliance").
 */
function guild_scope(string $source, string $game): string {
  if ($source !== 'forever') return $game;
  ['name' => $realm, 'fac' => $faction] = split_realm(str_starts_with($game, 'realm:') ? substr($game, 6) : $game);
  $group = forever_realm_group($realm);
  // Oceanic guilds keep their per-realm scope so their ids (and URLs) stay as they were.
  if ($group && str_starts_with($group['key'], 'au:')) $group = null;
  return $group ? "forever:{$group['key']}:$faction" : $game;
}

/** A stable twelve-digit id for a guild in its scope (see guild_scope()). */
function guild_id(string $source, string $game, string $guild): string {
  [$game, $guild] = guild_canonical_identity($source, $game, $guild);
  return guild_hash_id($source, guild_scope($source, $game), $guild);
}

/** The id a guild had before Forever guilds were merged across collector realms; old links still resolve. */
function guild_legacy_id(string $source, string $game, string $guild): string {
  return guild_hash_id($source, $game, $guild);
}

function guild_hash_id(string $source, string $scope, string $guild): string {
  return (string)(100000000000 + hexdec(substr(hash('sha256', "$source\n$scope\n$guild"), 0, 13)) % 900000000000);
}

function guild_path(string $source, string $id): string { return page_path($source, 'guilds') . '/' . $id . '/'; }

/** The realm-key edition of an edition's armory_guild_catalog rows; null for editions without one. */
function armory_guild_catalog_edition(string $source): ?string {
  return ['classic' => 'classic-era', 'classic-progression' => 'tbc-anniversary',
    'mop-classic' => 'mop-classic', 'sod' => 'sod', 'hardcore' => 'hardcore', 'retail' => 'retail'][$source] ?? null;
}

/** Imported guild identities are available immediately, without a census rebuild. */
function armory_guild_catalog(string $source): array {
  static $cache = [];
  if (isset($cache[$source])) return $cache[$source];
  $edition = armory_guild_catalog_edition($source);
  if ($edition === null) return $cache[$source] = [];
  try {
    $rows = Db::uncached('SELECT region,realm_name,guild_name,faction FROM armory_guild_catalog WHERE source_game=?', [$source]);
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    return $cache[$source] = [];
  }
  $guilds = [];
  foreach ($rows as $r) {
    $realm = "$r[region]:$edition:$r[realm_name]";
    $game = "realm:$realm-$r[faction]";
    $id = guild_id($source, $game, $r['guild_name']);
    $guilds[$id] = ['id' => $id, 'source' => $source, 'game' => $game, 'scope' => $game,
      'name' => $r['guild_name'], 'realm' => $realm, 'faction' => $r['faction'],
      'members' => [], 'specs' => [], 'firstT' => 0, 'lastT' => 0];
  }
  return $cache[$source] = $guilds;
}

/** Distinct members per guild id, counting a character seen on several of a merged guild's realms once. */
function guild_member_counts(string $source, int $since = 0): array {
  static $cache = [];
  $cacheKey = "$source:$since";
  if (isset($cache[$cacheKey])) return $cache[$cacheKey];
  $chars = census_characters_sql($source);
  // Counted in SQL, one row per (scope, guild): reading one row per character (528k for
  // Forever) ran PHP out of its 512 MB on the guilds page.
  $games = array_column(Db::all("SELECT DISTINCT c.cgame game FROM $chars c
    WHERE c.rn=1 AND TRIM(COALESCE(c.guild, '')) <> ''", []), 'game');
  if (!$games) return $cache[$cacheKey] = [];
  $values = []; $params = [];
  foreach ($games as $game) { $values[] = '(?, ?)'; $params[] = $game; $params[] = guild_scope($source, $game); }
  $rows = Db::all("SELECT m.scope scope, c.guild guild, COUNT(DISTINCT lower(c.name)) n FROM $chars c
    JOIN (VALUES " . implode(', ', $values) . ") m(game, scope) ON m.game = c.cgame
    WHERE c.rn=1 AND c.last_seen>=? AND TRIM(COALESCE(c.guild, '')) <> '' GROUP BY 1, 2", [...$params, $since]);
  $counts = [];
  foreach ($rows as $r) {
    $id = $source === 'mop-classic' ? guild_id($source, $r['scope'], $r['guild']) : guild_hash_id($source, $r['scope'], $r['guild']);
    $counts[$id] = ($counts[$id] ?? 0) + (int)$r['n'];
  }
  return $cache[$cacheKey] = $counts;
}

/**
 * One list entry per guild id: a Forever guild seen on several collector realms is one guild
 * (see guild_scope()). Other editions' guild ids are per realm, so their lists are unchanged.
 */
function merge_guild_list(string $source, array $guilds): array {
  if ($source !== 'forever' && $source !== 'mop-classic') return $guilds;
  $merged = [];
  foreach ($guilds as $g) {
    [$game, $name] = guild_canonical_identity($source, $g['game'], $g['name']);
    if ($game !== $g['game']) {
      $g['game'] = $game;
      $g['name'] = $name;
      $g['realm'] = 'us:mop-classic:Pagle';
    }
    $id = guild_id($source, $game, $name);
    if (!isset($merged[$id])) { $merged[$id] = $g; continue; }
    $merged[$id]['members'] += $g['members'];
    // MoP already keeps one latest row per character across the connected realms.
    if ($source === 'forever') $merged[$id]['realms'] = true;
  }
  $counts = null;
  foreach ($merged as $id => &$g) {
    if (empty($g['realms'])) continue;
    $counts ??= guild_member_counts($source);
    $g['members'] = $counts[$id] ?? $g['members'];
    unset($g['realms']);
  }
  unset($g);
  return array_values($merged);
}

/** "eu:sod:Wild Growth" -> "Wild Growth (EU)", "us:classic-era:Mankrik" -> "Mankrik" (see realm_name()). */
function guild_realm_label(string $realm): string { return realm_name($realm); }

/** "True Freedom-Pagle" -> "True Freedom": /who names a cross-realm guild with its realm, and guild names never contain "-". */
function guild_display_name(string $guild): string {
  $name = preg_replace('/-.*$/su', '', $guild);
  return $name !== '' ? $name : $guild;
}

/** Assemble rosters, keyed by guild id, from member rows and their specs (guild_member_specs()). */
function guild_rosters_from_rows(string $source, array $rows, bool $connected, array $specOf): array {
  $rosters = [];
  $memberAt = [];
  foreach ($rows as $c) {
    [$game, $guild] = guild_canonical_identity($source, $c['game'], $c['guild']);
    $id = guild_id($source, $game, $guild);
    $scope = guild_scope($source, $game);
    if (!isset($rosters[$id])) {
      ['name' => $realm, 'fac' => $faction] = split_realm(str_starts_with($game, 'realm:') ? substr($game, 6) : $game);
      // A merged Forever guild is labelled with its region and realm type ("US RP PvP").
      if ($scope !== $game && ($group = forever_realm_group($realm))) $realm = $group['label'];
      $rosters[$id] = ['source' => $source, 'id' => $id, 'game' => $game, 'scope' => $scope, 'name' => $guild, 'realm' => $realm,
        'faction' => $faction !== '' ? $faction : 'Unknown', 'firstT' => PHP_INT_MAX, 'lastT' => 0, 'members' => [], 'specs' => []];
    } elseif ($rosters[$id]['name'] !== $guild || $rosters[$id]['scope'] !== $scope) {
      throw new RuntimeException("Guild id $id is shared by two guilds");
    }
    $g = &$rosters[$id];
    $g['firstT'] = min($g['firstT'], $c['first_seen'] ?: PHP_INT_MAX);
    $g['lastT'] = max($g['lastT'], $c['last_seen'] ?: 0);
    // name, level, race, class file, zone, last seen. A character seen on two collector realms of a
    // merged guild is one member (names are unique per region): keep the newest sighting.
    $member = [$c['name'], $c['level'], $c['race'], $c['cf'], $c['zone'], $c['last_seen'], null, $c['character_realm'] ?? null];
    $nameKey = mb_strtolower((string)$c['name']);
    if ($source === 'mop-classic' && !empty($c['character_realm'])) {
      $nameKey .= "\t" . guild_realm_key($c['character_realm']);
    } elseif ($source === 'mop-classic' && $id === TRUE_FREEDOM_ID && !empty($c['ckey'])) {
      $nameKey = $c['ckey'];
    }
    if (isset($memberAt[$id][$nameKey])) {
      $at = $memberAt[$id][$nameKey];
      if (($c['last_seen'] ?? 0) > ($g['members'][$at][5] ?? 0)) $g['members'][$at] = $member;
      unset($g);
      continue;
    }
    $memberAt[$id][$nameKey] = count($g['members']);
    $g['members'][] = $member;
    $spec = $specOf[($connected ? '' : $c['game']) . "\t" . $c['ckey']] ?? null;
    if ($spec !== null && $c['cf'] !== null) {
      $k = $c['cf'] . "\t" . $spec;
      $g['specs'][$k] = ($g['specs'][$k] ?? 0) + 1;
    }
    unset($g);
  }
  foreach ($rosters as &$g) {
    if ($g['firstT'] === PHP_INT_MAX) $g['firstT'] = 0;
    // Merged rosters arrive realm by realm; keep the page order (level, then name).
    usort($g['members'], fn($a, $b) => ($b[1] ?? -1) <=> ($a[1] ?? -1) ?: strcmp((string)$a[0], (string)$b[0]));
    arsort($g['specs']);
    // class file, spec, characters
    $g['specs'] = array_map(fn($k, $n) => [...explode("\t", (string)$k), $n], array_keys($g['specs']), $g['specs']);
  }
  unset($g);

  return $rosters;
}

/** Character-page URLs for the members whose stored Armory identity matches this guild realm. */
function guild_member_character_urls(string $source, array $g): array {
  if ($g['officialRoster'] ?? false) return array_values(array_filter(array_column($g['members'], 6)));
  $names = array_column($g['members'], 0);
  if ($source === 'forever') {
    if (!preg_match('/CAMWOW\s+(US|EU|KR|AU)/i', (string)$g['game'], $match)) return [];
    $region = strtolower($match[1]) === 'au' ? 'us' : strtolower($match[1]);
    return array_map(fn($id) => forever_character_path($id), forever_character_ids($region, $names));
  }
  $region = preg_match('/^(us|eu|kr|tw):/i', (string)$g['realm'], $match) ? strtolower($match[1]) : null;
  $realm = preg_replace('/ \([A-Z]{2}\)$/', '', realm_name((string)$g['realm']));
  $ids = armory_character_ids($source, $realm, $names, $region, (string)$g['name']);
  return array_map(fn($id) => armory_character_path($source, $id), $ids);
}

/** Classify recent inspections only for members of the requested guild. */
function guild_member_specs(string $source, array $rows, bool $connected): array {
  $keys = array_values(array_unique(array_filter(array_column($rows, 'ckey'), fn($x) => $x !== null && $x !== '')));
  if (!$keys) return [];
  $latest = (int)(Db::first('SELECT MAX(captured_at) latest FROM character_inspects WHERE source_game=?', [$source])['latest'] ?? 0);
  $specOf = [];
  foreach (array_chunk($keys, 500) as $chunk) {
    $marks = implode(',', array_fill(0, count($chunk), '?'));
    $inspects = Db::all("SELECT DISTINCT ON (i.guid) i.game, i.character_key, i.class_file, i.raw_spec_id, i.nodes_json, i.captured_at
      FROM character_inspects i WHERE i.source_game=? AND i.character_key IN ($marks)
      ORDER BY i.guid, i.captured_at DESC", [$source, ...$chunk]);
    usort($inspects, fn($a, $b) => $b['captured_at'] <=> $a['captured_at']);
    foreach ($inspects as $r) {
      if ($r['captured_at'] < $latest - INSPECT_WINDOW_DAYS * 86400 || !$r['game'] || $r['character_key'] === null) continue;
      $build = describe_build(['class' => $r['class_file'], 'spec' => $r['raw_spec_id'], 'list' => json_decode($r['nodes_json'], true)], $source);
      if ($build['classification'] === 'Unknown build') continue;
      $key = ($connected ? '' : canonical_game($r['game'])) . "\t" . $r['character_key'];
      $specOf[$key] ??= $build['classification'] . ($build['hybrid'] ? ' Hybrid' : '');
    }
  }
  return $specOf;
}

/** Count the highest-point tree in each current Blizzard roster member's active build. */
function forever_guild_armory_specs(array $guild): ?array {
  if (!preg_match('/^forever:(us|eu|kr|tw):/i', $guild['scope'], $match)) return null;
  $region = strtolower($match[1]);
  $slug = preg_replace('/\s+/u', '-', mb_strtolower(trim($guild['name'])));
  try {
    $ids = array_values(array_unique(array_map(fn($url) => basename(rtrim($url, '/')), guild_member_character_urls('forever', $guild))));
    if (!$ids) return null;
    // Reads the members' newest talent rows directly: forever_armory_current_builds groups every
    // character of the region before the member filter applies (5-8 s per guild on live).
    $rows = Db::uncached("WITH members AS (
        SELECT p.region, p.character_id, p.class_name,
          (SELECT max(s.snapshot_at) FROM forever_armory_snapshots s
            WHERE s.region=p.region AND s.character_id=p.character_id) AS snap
        FROM forever_armory_profiles p WHERE p.region=? AND p.public_id=ANY(CAST(? AS text[]))
      ), trees AS (
        SELECT t.character_id, m.class_name, t.specialization_name,
          COALESCE(t.spent_points, SUM(t.talent_rank) FILTER (WHERE t.talent_id IS NOT NULL), 0) AS points
        FROM members m JOIN forever_armory_talents t
          ON t.region=m.region AND t.character_id=m.character_id AND t.snapshot_at=m.snap
        WHERE t.is_active AND t.specialization_name IS NOT NULL
        GROUP BY t.character_id, m.class_name, t.group_index, t.specialization_index,
          t.specialization_id, t.specialization_name, t.spent_points
      ), ranked AS (
        SELECT *, DENSE_RANK() OVER (PARTITION BY character_id ORDER BY points DESC) AS tree_rank
        FROM trees WHERE points > 0
      ), builds AS (
        SELECT class_name, string_agg(specialization_name, ' / ' ORDER BY specialization_name) AS spec
        FROM ranked WHERE tree_rank=1 GROUP BY character_id, class_name
      )
      SELECT class_name, spec, COUNT(*) AS n FROM builds GROUP BY class_name, spec
      ORDER BY n DESC, class_name, spec", [$region, '{' . implode(',', $ids) . '}']);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return null;
    throw $e;
  }
  $classFiles = [];
  foreach (CLASS_META as $file => $meta) $classFiles[mb_strtolower($meta[0])] = $file;
  $specs = [];
  foreach ($rows as $row) {
    $file = $classFiles[mb_strtolower((string)$row['class_name'])] ?? null;
    if ($file !== null) $specs[] = [$file, $row['spec'], (int)$row['n']];
  }
  return $specs;
}

/** Summarize the active Armory build of each linked roster member. */
function classic_guild_armory_specs(string $source, array $guild): ?array {
  $ids = array_values(array_unique(array_map(fn($url) => basename(rtrim($url, '/')), guild_member_character_urls($source, $guild))));
  if (!$ids) return null;
  $marks = implode(',', array_fill(0, count($ids), '?'));
  try {
    // Retail and MoP already name the active spec. Do not plan or evaluate the
    // Classic talent-tree JSON joins for these editions, or read raw Retail snapshots.
    if (in_array($source, ['retail', 'mop-classic'], true)) {
      // Retail talents are typed rows in character_armory_builds (tools/armory-builds-pg.sql); a slim
      // copy that did not rebuild exactly keeps its JSON.
      $latest = $source === 'retail'
        ? "SELECT COALESCE(s.specializations->'active_specialization'->>'name', b.active_spec_name) AS name
          FROM character_armory_slim s LEFT JOIN character_armory_builds b USING (source_game,region,character_id,snapshot_at)
          WHERE (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
            AND (s.specializations IS NOT NULL OR b.source_game IS NOT NULL) ORDER BY s.snapshot_at DESC LIMIT 1"
        : "SELECT s.specializations_json->'active_specialization'->>'name' AS name
          FROM character_armory_snapshots s
          WHERE (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
            AND s.specializations_json IS NOT NULL ORDER BY s.snapshot_at DESC LIMIT 1";
      $rows = Db::uncached("SELECT p.class_id, spec.name, COUNT(*) AS n
        FROM character_armory_profiles p
        CROSS JOIN LATERAL ($latest) spec
        WHERE p.source_game=? AND p.public_id IN ($marks) AND spec.name IS NOT NULL
        GROUP BY p.class_id,spec.name ORDER BY n DESC,p.class_id,spec.name", [$source, ...$ids]);
    } else {
      $rows = Db::uncached("SELECT p.class_id, tree.name, COUNT(*) AS n
      FROM character_armory_profiles p
      CROSS JOIN LATERAL (
        SELECT specializations_json FROM character_armory_snapshots s
        WHERE (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
          AND s.specializations_json IS NOT NULL ORDER BY s.snapshot_at DESC LIMIT 1
      ) snapshot
      LEFT JOIN LATERAL (
        SELECT value FROM jsonb_array_elements(snapshot.specializations_json->'specialization_groups')
          WITH ORDINALITY AS groups(value, position)
        ORDER BY (value->>'is_active'='true') DESC NULLS LAST, position LIMIT 1
      ) active_build ON true
      LEFT JOIN LATERAL (
        SELECT COALESCE(value->>'specialization_name',value->'specialization'->>'name') AS name
        FROM jsonb_array_elements(active_build.value->'specializations') WITH ORDINALITY AS trees(value, position)
        WHERE (value->>'spent_points')::int > 0
        ORDER BY (value->>'spent_points')::int DESC, position LIMIT 1
      ) tree ON true
      WHERE p.source_game=? AND p.public_id IN ($marks) AND tree.name IS NOT NULL
      GROUP BY p.class_id,tree.name ORDER BY n DESC,p.class_id,tree.name", [$source, ...$ids]);
    }
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return null;
    throw $e;
  }
  $classFiles = FOREVER_CLASS_FILES + [6 => 'DEATHKNIGHT', 10 => 'MONK', 12 => 'DEMONHUNTER', 13 => 'EVOKER'];
  $specs = [];
  foreach ($rows as $row) {
    $file = $classFiles[$row['class_id']] ?? null;
    if ($file !== null) $specs[] = [$file, $row['name'], (int)$row['n']];
  }
  return $specs ?: null;
}

function guild_has_unpublished_armory_refresh(string $source, string $id): bool {
  $published = Db::publishedVersion();
  // Census rebuilds append a revision to the import timestamp; it is not part of
  // the timestamp accepted by PostgreSQL (see census_cache_fresh()).
  return $published ? guild_has_armory_refresh($source, $id, explode('+', $published, 2)[0]) : false;
}

function guild_has_armory_refresh(string $source, string $id, ?string $after = null): bool {
  try {
    return (bool)Db::uncached("SELECT 1 FROM guild_roster_snapshots
      WHERE source_game=? AND guild_id=? AND stored_at>COALESCE(CAST(? AS timestamptz), '-infinity')
        AND roster->>'armory_refresh_utc' IS NOT NULL LIMIT 1", [$source, $id, $after]);
  } catch (PDOException $e) {
    if ($e->getCode() !== '42P01') throw $e;
    return false;
  }
}

/** One guild's roster, or null when the edition has no guild with this id. */
function guild_roster(string $source, string $id): ?array {
  static $cache = [];
  if (array_key_exists("$source-$id", $cache)) return $cache["$source-$id"];
  // Resolve the stable public id from distinct guild names, then fetch only
  // this guild's members. The old path loaded every member of the edition.
  // A guild can span several census games (a merged Forever guild), and an old
  // (pre-merge) id still resolves: find the current id, then every game it covers.
  // An explicit Armory refresh is already reconciled in the live census tables.
  // Let this guild show the refreshed roster while the shared census is republishing.
  $freshArmory = guild_has_unpublished_armory_refresh($source, $id);
  $chars = $freshArmory ? census_characters_live_sql($source) : census_characters_sql($source);
  $read = $freshArmory ? [Db::class, 'uncached'] : [Db::class, 'all'];
  $matches = null;
  if ($source === 'mop-classic' && in_array($id, [TRUE_FREEDOM_ID, TRUE_FREEDOM_ALIAS_ID], true)) {
    // Resolve both tuples even if the published guild index predates the merge.
    $matches = array_map(fn($g) => ['game' => $g[0], 'guild' => $g[1], 'id' => TRUE_FREEDOM_ID],
      [TRUE_FREEDOM_HOME, TRUE_FREEDOM_ALIAS]);
  } elseif (!$freshArmory && census_cache_fresh()) {
    try {
      $matches = Db::all("SELECT cgame game, guild, id FROM census_guilds WHERE source_game=? AND id =
          (SELECT id FROM census_guilds WHERE source_game=? AND (id=? OR legacy_id=?) ORDER BY (id=?) DESC LIMIT 1)",
        [$source, $source, $id, $id, $id]);
    } catch (PDOException $e) {
      // Older cache: no guild index (42P01) or no legacy_id column (42703). Use the scan below.
      if (!in_array($e->getCode(), ['42P01', '42703'], true)) throw $e;
    }
  }
  if ($matches === null) {
    $guilds = $read("SELECT DISTINCT c.cgame game, c.guild guild FROM $chars c
      WHERE c.rn=1 AND TRIM(COALESCE(c.guild, '')) <> ''", []);
    $current = null;
    foreach ($guilds as $g) {
      if (guild_id($source, $g['game'], $g['guild']) === $id) { $current = $id; break; }
      if (guild_legacy_id($source, $g['game'], $g['guild']) === $id) $current ??= guild_id($source, $g['game'], $g['guild']);
    }
    $matches = $current === null ? [] : array_values(array_map(fn($g) => $g + ['id' => $current],
      array_filter($guilds, fn($g) => guild_id($source, $g['game'], $g['guild']) === $current)));
  }
  // Most guilds already resolved through the indexed census identity. Loading
  // every imported guild here adds an edition-wide read and PHP hashing pass.
  $imported = !$matches ? (armory_guild_catalog($source)[$id] ?? null) : null;
  if (!$matches && $imported) $matches = [['game' => $imported['game'], 'guild' => $imported['name'], 'id' => $id]];
  if (!$matches) return $cache["$source-$id"] = null;
  $current = $matches[0]['id'];
  $guards = [];
  $params = [];
  foreach ($matches as $match) {
    [, $name] = guild_canonical_identity($source, $match['game'], $match['guild']);
    $guards[$name] = true;
    array_push($params, $match['game'], $match['guild']);
  }
  if (count($guards) > 1) throw new RuntimeException("Guild id $current is shared by two guilds");
  $marks = implode(',', array_fill(0, count($matches), '(?, ?)'));
  $rows = $read("SELECT c.cgame game, c.guild guild, c.character_key ckey, c.name name, c.level level,
      c.race race, c.class_file cf, c.zone zone, c.realm character_realm, c.first_seen first_seen, c.last_seen last_seen
    FROM $chars c WHERE c.rn=1 AND (c.cgame, c.guild) IN ($marks)
    ORDER BY c.level DESC NULLS LAST, c.name COLLATE \"C\"", $params);
  $connected = $source === 'mop-classic';
  $guild = guild_rosters_from_rows($source, $rows, $connected, [])[$current] ?? $imported;
  // An indexed identity can briefly outlive its census members during publishing.
  $guild ??= armory_guild_catalog($source)[$id] ?? null;
  if ($guild === null) return $cache["$source-$id"] = null;
  $guild = guild_apply_membership($source, $guild);
  $armorySpecs = match ($source) {
    'forever' => forever_guild_armory_specs($guild),
    'classic', 'sod', 'hardcore', 'mop-classic', 'retail' => classic_guild_armory_specs($source, $guild),
    'classic-progression' => ($freshArmory || guild_has_armory_refresh($source, $current))
      ? classic_guild_armory_specs($source, $guild) : null,
    default => null,
  };
  if ($armorySpecs !== null) {
    $guild['specs'] = $armorySpecs;
    $guild['armorySpecs'] = true;
  } elseif (empty($guild['officialRoster'])) {
    $activeRows = array_values(array_filter($rows, fn($row) => (int)$row['last_seen'] >= strtotime(GUILD_ACTIVITY_START)));
    $guild['specs'] = guild_rosters_from_rows($source, $activeRows, $connected, guild_member_specs($source, $activeRows, $connected))[$current]['specs'] ?? [];
  }
  return $cache["$source-$id"] = $guild;
}

/** The plain roster page. The 2008 skin draws its own; Retail and Pixel designs are still to come. */
function guild_page_html(string $source, array $g): string {
  $edition = seo_label(EDITIONS[$source]['label']);
  $guild = guild_display_name($g['name']);
  $title = $guild . ' – ' . $g['faction'] . ' Guild Roster';
  $rows = '';
  $characterUrls = empty($g['officialRoster']) ? guild_member_character_urls($source, $g) : [];
  foreach ($g['members'] as [$name, $level, $race, $cf, $zone, $seen, $memberUrl]) {
    $url = $memberUrl ?? $characterUrls[mb_strtolower((string)$name)] ?? null;
    $shownName = $url ? '<a href="' . esc($url) . '">' . esc($name) . '</a>' : esc($name);
    $rows .= '<tr><td>' . $shownName . '</td><td>' . esc($level ?? '') . '</td><td>' . esc($race ?? '') . '</td><td>' . esc(CLASS_META[$cf][0] ?? $cf ?? '') .
      '</td><td>' . esc($zone ?? '') . '</td><td>' . ($seen ? gmdate('Y-m-d', (int)$seen) : '') . '</td></tr>';
  }
  return localize_content('<!doctype html><html lang="en"><head><meta charset="utf-8">' .
    '<meta name="viewport" content="width=device-width,initial-scale=1">' .
    seo_head($title . ' – WoWCensus', "Characters seen in the $edition guild <" . $guild . '> and their class, race and spec mix.', SITE_ORIGIN . guild_path($source, $g['id'])) .
    '<link rel="stylesheet" href="/' . stylesheet()['name'] . '"></head><body><main class="wrap">' .
    '<h1 class="iname">&lt;' . esc($guild) . '&gt;</h1><p><a href="' . esc(page_path($source, 'guilds')) . '">' . esc($edition) . ' guilds</a></p><p>Active members since ' . esc(GUILD_ACTIVITY_LABEL) . ' · ' . count($g['members']) . '</p>' .
    '<table><thead><tr><th>Name</th><th>Level</th><th>Race</th><th>Class</th><th>Zone</th><th>Last seen</th></tr></thead><tbody>' . $rows .
    '</tbody></table></main></body></html>' . "\n");
}
