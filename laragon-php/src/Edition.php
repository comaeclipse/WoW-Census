<?php
// Port of site/src/edition.mjs: editions, navigation, data shaping per page,
// and the page dispatcher. Models are built on demand from PostgreSQL.

declare(strict_types=1);

const SITE_ORIGIN = 'https://wowcensus.io';
const PAGES = ['index', 'combos', 'auctionhouse', 'guilds', 'geography', 'talents', 'gear'];

const EDITIONS = [
  'forever' => ['dir' => 'forever', 'label' => 'WoW: Forever', 'nav' => 'Forever', 'flavor' => 'forever', 'branch' => 'forever', 'title' => 'WoW: Forever Population Census – WoWCensus', 'description' => 'WoW: Forever launch census, realms, auctions, and inspected talent builds.', 'comboBlurb' => 'Launch observations begin with the official release. Census counts are characters observed during scans.'],
  'classic-beta' => ['dir' => 'forever-beta', 'label' => 'WoW: Forever (Beta)', 'nav' => 'Forever (Beta)', 'flavor' => 'classic-beta', 'branch' => 'forever', 'title' => 'WoW: Forever (Beta) Census Archive – WoWCensus', 'description' => 'Archived WoW: Forever beta census, realms, auctions, and inspected talent builds.', 'comboBlurb' => 'This archive contains observations from the Forever beta.'],
  'classic-progression' => ['dir' => 'tbc', 'label' => 'TBC Anniversary', 'nav' => 'TBC Anniversary', 'flavor' => 'tbc-anniversary', 'branch' => 'tbc', 'comboBlurb' => 'TBC Anniversary’s smaller era roster makes race and class choices a direct view of the currently visible progression community.'],
  'classic' => ['dir' => 'classic', 'label' => 'Classic Era', 'nav' => 'Classic Era', 'flavor' => 'classic-era', 'branch' => 'classic', 'comboBlurb' => 'Classic Era keeps the original-era roster, so the mix reflects the characters currently active in its long-lived realms rather than modern class availability.'],
  'sod' => ['dir' => 'sod', 'label' => 'Season of Discovery', 'nav' => 'SoD', 'flavor' => 'sod', 'branch' => 'classic', 'comboBlurb' => 'Season of Discovery class balance and player activity can shift sharply between phases, so treat the mix as a current activity signal rather than a durable meta ranking.'],
  'hardcore' => ['dir' => 'hardcore', 'label' => 'Classic Hardcore', 'nav' => 'Hardcore', 'flavor' => 'hardcore', 'branch' => 'classic', 'comboBlurb' => "Hardcore's one-life rules shape who appears in each sample. These are observed characters from in-game scans, not a count of active accounts."],
  'mop-classic' => ['dir' => 'mop', 'label' => 'Mists of Pandaria Classic', 'nav' => 'MoP Classic', 'flavor' => 'mop-classic', 'branch' => 'mop-classic', 'connectedMarket' => true, 'comboAnalysisText' => "Human and Blood Elf Paladins remain the most common race/class combinations, while Hunters lead overall across both factions. Compared with TBC Anniversary, MoP's population is spread more evenly across character choices, with Monks adding variety without overtaking the established favorites.\n\nActivity spans both endgame and leveling content: Siege of Orgrimmar leads individual locations, but leveling areas collectively account for slightly more recent character sightings than endgame areas."],
  'retail' => ['dir' => 'retail', 'label' => 'Retail', 'nav' => 'Retail', 'flavor' => 'retail', 'branch' => '', 'factionlessMarket' => true, 'marketMetric' => 'quantity', 'comboBlurb' => 'Retail’s broad modern roster and cross-faction play make this a view of the current population mix.'],
];

function edition_path(string $source): string {
  $dir = EDITIONS[$source]['dir'];
  return $dir !== '' ? '/' . $dir . '/' : '/';
}

function source_for_path(string $dir): ?string {
  if ($dir === '/') return 'forever';
  foreach (EDITIONS as $source => $_) if (edition_path($source) === $dir) return $source;
  return null;
}

function page_path(string $source, string $page): string {
  $root = edition_path($source);
  return $page === 'index' ? $root : $root . $page;
}

function utc_timestamp(mixed $value): string {
  if (!$value) return 'unavailable';
  if (is_int($value) || is_float($value)) return str_replace('T', ' ', substr(js_iso($value), 0, 16)) . 'Z';
  try { $date = new DateTimeImmutable((string)$value); } catch (Exception) { return 'unavailable'; }
  return $date->setTimezone(new DateTimeZone('UTC'))->format('Y-m-d H:i') . 'Z';
}

function edition_nav(string $source, string $current): array {
  $edition = EDITIONS[$source];
  $currentPage = preg_replace('/\.html$/', '', $current);
  $pageLabels = ['index' => 'Census', 'combos' => 'Race + Class', 'realms' => 'Realms', 'auctionhouse' => 'Auction House', 'professions' => 'Professions', 'guilds' => 'Guilds', 'geography' => 'Geography', 'talents' => 'Talents', 'gear' => 'Gear', 'dungeons' => 'Dungeons', 'bestiary' => 'Bestiary', 'combat-logs' => 'Combat Logs'];
  $item = fn(string $href, string $label, ?bool $active = null) =>
    '<a class="game"' . (($active ?? ($href === $currentPage)) ? ' aria-current="true"' : '') . ' href="' . $href . '">' . $label . '</a>';
  $games = '<nav class="games game-nav" aria-label="Game edition">';
  foreach (EDITIONS as $s => $e) {
    $games .= $item($currentPage === 'professions' ? profession_path(null, $s) : page_path($s, in_array($currentPage, ['spells', 'combat-logs'], true) ? 'index' : $currentPage), $e['nav'], $s === $source);
  }
  $games .= '</nav>';
  $pages = '<nav class="games page-nav" aria-label="Site pages">' .
    $item(page_path($source, 'index'), 'Census', $currentPage === 'index' || $currentPage === 'combos') .
    $item(page_path($source, 'realms'), 'Realms', $currentPage === 'realms') .
    $item(page_path($source, 'auctionhouse'), 'Auction House', $currentPage === 'auctionhouse') .
    $item(profession_path(null, $source), 'Professions', $currentPage === 'professions') .
    $item(page_path($source, 'guilds'), 'Guilds', $currentPage === 'guilds') .
    $item(page_path($source, 'geography'), 'Geography', $currentPage === 'geography') .
    $item(page_path($source, 'talents'), 'Talents', $currentPage === 'talents') .
    $item(page_path($source, 'gear'), 'Gear', $currentPage === 'gear') .
    ($source === DUNGEON_SOURCE ? $item(forever_dungeon_path(), 'Dungeons', $currentPage === 'dungeons') .
      $item(forever_npc_path(), 'Bestiary', $currentPage === 'bestiary') .
      $item(forever_combat_logs_path(), 'Combat Logs', $currentPage === 'combat-logs') : '') . '</nav>';
  return [
    'games' => '<div class="site-nav-stack">' . $games . $pages . '</div>',
    'pages' => '',
    'breadcrumbs' => '<nav class="breadcrumbs" aria-label="Breadcrumb"><a href="/">WoWCensus</a><span aria-hidden="true">/</span><a href="' .
      page_path($source, 'index') . '">' . $edition['nav'] . '</a><span aria-hidden="true">/</span><span aria-current="page">' .
      ($currentPage === 'spells' ? 'Spells' : $pageLabels[$currentPage]) . '</span></nav>',
  ];
}

// Chip labels for realms: drop the shared "Classic Beta" prefix, and the region
// of names in one region only, while the shortened labels stay distinct.
function realm_labels(array $names): array {
  $short = fn($n) => preg_match('/^(realm:)?[a-z]{2}:/', $n) ? realm_name($n, true)
    : (($s = trim(preg_replace('/^Classic Beta\s+/i', '', $n))) !== '' ? $s : $n);
  $distinct = count(array_unique(array_map('realm_name', $names))) === count($names);
  $out = [];
  foreach ($names as $n) $out[$n] = $distinct ? realm_name($n) : $short($n);
  return $out;
}

// Merge realm item snapshots into one market view.
function merge_items(array $perRealm): array {
  $byId = [];
  foreach ($perRealm as $snap) {
    $columns = $snap['columns'];
    $col = fn($name) => ($i = array_search($name, $columns, true)) === false ? -1 : $i;
    [$iId, $iName, $iMv, $iAsp, $iQ, $iPq, $iCat] = array_map($col, ['id', 'name', 'mv', 'asp', 'q', 'pq', 'cat']);
    foreach ($snap['items'] as $row) {
      $id = $row[$iId];
      $cur = $byId[$id] ?? ['id' => $id, 'name' => $row[$iName], 'cat' => $row[$iCat], 'q' => 0, 'pq' => 0,
        'hasPreviousQty' => false, 'mv' => 0, 'asp' => 0];
      $cur['q'] += $row[$iQ] ?: 0;
      // A realm with no earlier scan counts as unchanged, so one new realm doesn't blank the merged change.
      if ($iPq < 0 || $row[$iPq] === null) $cur['pq'] += $row[$iQ] ?: 0;
      else { $cur['pq'] += $row[$iPq] ?: 0; $cur['hasPreviousQty'] = true; }
      $cur['mv'] += $row[$iMv] ?: 0;
      if (preg_match('/^item:\d+$/', (string)$cur['name']) && !preg_match('/^item:\d+$/', (string)$row[$iName])) $cur['name'] = $row[$iName];
      if (!$cur['cat']) $cur['cat'] = $row[$iCat];
      $byId[$id] = $cur;
    }
  }
  $out = [];
  foreach ($byId as $it) {
    $it['asp'] = $it['q'] > 0 ? js_round($it['mv'] / $it['q']) : 0;
    if (!$it['hasPreviousQty']) $it['pq'] = null;
    unset($it['hasPreviousQty']);
    $out[] = $it;
  }
  return $out;
}

/** A Retail API market is a region + connected realm, never a faction. */
function retail_auction_group_label(string $realm): string {
  if (preg_match('/^([a-z]{2}):[^:]+:(.+)$/i', $realm, $m)) {
    $region = strtolower($m[1]); $name = $m[2];
  } else {
    $region = RETAIL_VERIFIED_COLLECTION_REGIONS['realm:' . $realm] ?? null;
    if ($region === null) return $realm;
    $name = $realm;
  }
  $name = preg_replace('/-(Alliance|Horde)$/', '', $name);
  $index = connected_realm_index(connected_realm_groups('retail') ?? []);
  $members = $index[$region][realm_match_slug($name)] ?? null;
  $names = $members ? array_column($members, 'name') : [$name];
  return strtoupper($region) . ' · ' . implode(' / ', $names);
}

function edition_snaps(string $source): array {
  static $cache = [];
  if (isset($cache[$source])) return $cache[$source];
  $snaps = [];
  foreach (api_games() as $g) {
    if ($g['sourceGame'] !== $source || !$g['realm'] || !$g['hasItems']) continue;
    $snap = api_items($g['game']);
    // An old collection's scans count as its labelled twin's (collection_aliases()):
    // keep the newer of the two, not their sum.
    $realm = preg_replace('/^realm:/', '', canonical_game($g['game']));
    if ($source === 'retail') $realm = retail_auction_group_label($realm);
    if (isset($snaps[$realm]) && strcmp((string)$snaps[$realm]['updatedAt'], (string)$snap['updatedAt']) >= 0) continue;
    $snaps[$realm] = ['realm' => $realm, 'faction' => preg_match('/-(Alliance|Horde)$/', $realm, $m) ? $m[1] : 'Neutral',
      'items' => $snap['items'] ?? [], 'columns' => $snap['columns'], 'updatedAt' => $snap['updatedAt'],
      'connectedApi' => $source === 'mop-classic' && ($snap['items'][0][10] ?? null) === 'Blizzard MoP connected-realm API'];
  }
  return $cache[$source] = array_values($snaps);
}

function edition_dims(string $source): array {
  $edition = EDITIONS[$source];
  $census = load_census($source);
  $betaRealms = [];
  foreach (api_games() as $g)
    if ($g['sourceGame'] === $source && $g['realm']) $betaRealms[] = preg_replace('/^realm:/', '', canonical_game($g['game']));
  $factions = [];
  foreach ($census['units'] as $u) if ($u['faction'] !== '' && $u['faction'] !== 'Unknown') $factions[$u['faction']] = true;
  $factions = array_map('strval', array_keys($factions)); sort($factions, SORT_STRING);
  $realmNames = [];
  $betaRealms = array_values(array_unique($betaRealms));
  foreach ($betaRealms as $r) $realmNames[preg_replace('/-(Alliance|Horde)$/', '', $r)] = true;
  $realmNames = array_map('strval', array_keys($realmNames)); sort($realmNames, SORT_STRING);
  $labels = realm_labels($realmNames);
  $connected = !empty($edition['connectedMarket']);
  $realmDim = [['key' => 'all', 'label' => !empty($edition['factionlessMarket']) ? 'Latest regional scan' : ($connected ? 'Connected group' : 'All realms')]];
  foreach ($realmNames as $r) $realmDim[] = ['key' => $r, 'label' => $labels[$r] . ($connected ? ' scan' : '')];
  $factionDim = [['key' => 'all', 'label' => 'Both']];
  foreach ($factions as $f) $factionDim[] = ['key' => $f, 'label' => $f];
  return ['dims' => ['realm' => $realmDim, 'faction' => $factionDim], 'betaRealms' => $betaRealms];
}

function model_auctionhouse(string $source): array {
  $edition = EDITIONS[$source];
  ['dims' => $dims, 'betaRealms' => $betaRealms] = edition_dims($source);
  $snaps = edition_snaps($source);
  $newest = function (array $captures): array {
    $latest = $captures[0];
    foreach (array_slice($captures, 1) as $snap)
      if (strcmp((string)($snap['updatedAt'] ?? ''), (string)($latest['updatedAt'] ?? '')) > 0) $latest = $snap;
    return $latest;
  };
  $snapshotOf = function (array $from, array $fallbackRealms) use ($edition, $newest): array {
    if (!empty($edition['factionlessMarket']) && count($from) > 1) $selected = [$newest($from)];
    elseif (!empty($edition['connectedMarket']) && count($from) > 1) {
      $latest = $newest($from);
      if (!empty($latest['connectedApi'])) {
        $selected = [$latest];
      } else {
        $from = array_values(array_filter($from, fn($snap) => empty($snap['connectedApi'])));
        $selected = [];
        foreach (array_unique(array_map(fn($s) => $s['faction'], $from)) as $faction)
          $selected[] = $newest(array_values(array_filter($from, fn($s) => $s['faction'] === $faction)));
      }
    } else $selected = $from;
    $updated = array_values(array_filter(array_map(fn($s) => $s['updatedAt'], $selected)));
    sort($updated, SORT_STRING);
    return [
      'items' => merge_items($selected),
      'realms' => $selected ? array_map(fn($s) => $s['realm'], $selected) : $fallbackRealms,
      'updatedAt' => $updated ? end($updated) : null,
      'branch' => $edition['branch'], 'uploadFlavor' => $edition['flavor'],
      'aggregateOnly' => ($edition['marketMetric'] ?? null) === 'quantity',
    ];
  };
  $retailRealms = [];
  if ($source === 'retail') {
    foreach ($snaps as $snap) $retailRealms[$snap['realm']] = true;
    $retailRealms = array_keys($retailRealms); sort($retailRealms, SORT_STRING);
  }
  $marketDims = !empty($edition['factionlessMarket'])
    ? ['realm' => $source === 'retail'
        ? array_merge([['key' => 'all', 'label' => 'Latest connected realm']], array_map(fn($r) => ['key' => $r, 'label' => $r], $retailRealms))
        : $dims['realm'],
      'faction' => [['key' => 'all', 'label' => 'Cross-faction']]]
    : (!empty($edition['connectedMarket'])
      ? ['realm' => array_merge([['key' => $dims['realm'][0]['key'], 'label' => 'Latest connected scan']], array_slice($dims['realm'], 1)), 'faction' => $dims['faction']]
      : $dims);
  $names = item_cache('item-names', $edition['branch']);
  $savedNames = [];
  // The original query's bare `name` under GROUP BY item_id came from the first row in its
  // index order (game, newest capture first).
  foreach (Db::all("SELECT DISTINCT ON (item_id) item_id, name FROM local_auction_snapshots
      WHERE source_game=? AND name!='' AND name NOT ILIKE 'item:%' ORDER BY item_id, game COLLATE \"C\", captured_at DESC", [$source]) as $row)
    $savedNames[$row['item_id']] = $row['name'];
  $views = [];
  foreach ($marketDims['realm'] as $r) {
    foreach ($marketDims['faction'] as $f) {
      $from = array_values(array_filter($snaps, fn($s) =>
        ($r['key'] === 'all' || preg_replace('/-(Alliance|Horde)$/', '', $s['realm']) === $r['key']) &&
        ($f['key'] === 'all' || $s['faction'] === $f['key'])));
      $fallback = array_values(array_filter($betaRealms, fn($name) =>
        ($r['key'] === 'all' || preg_replace('/-(Alliance|Horde)$/', '', $name) === $r['key']) &&
        ($f['key'] === 'all' || str_ends_with($name, '-' . $f['key']))));
      $snapshot = $snapshotOf($from, $fallback);
      foreach ($snapshot['items'] as &$item)
        if (preg_match('/^item:\d+$/', (string)$item['name'])) $item['name'] = ($names[$item['id']] ?? null) ?: (($savedNames[$item['id']] ?? null) ?: $item['name']);
      unset($item);
      $views[] = ['realm' => $r['key'], 'faction' => $f['key'], 'snapshot' => $snapshot];
    }
  }
  return ['views' => $views, 'dims' => $marketDims];
}

function item_cache(string $kind, string $branch): array {
  // A branch without a cache file has nothing to fill in.
  try { $file = resource_path("$kind/" . ($branch !== '' ? $branch : 'retail') . '.json'); }
  catch (RuntimeException) { return []; }
  return json_decode(file_get_contents($file), true);
}

/** One realm x faction pane of the guilds or geography page (view_panes loads them lazily); null if unknown. */
function edition_pane_html(string $source, string $page, string $realm, string $faction, string $view): ?string {
  foreach (model_guilds_geography($source, $page, [$realm, $faction])['views'] as $v) {
    if (!$v || $v['realm'] !== $realm || $v['faction'] !== $faction) continue;
    if ($page === 'guilds') return render_guild_view($v['snapshot']);
    return $view === 'aero' ? render_geography_aero_view($v['snapshot']) : render_geography_view($v['snapshot']);
  }
  return null;
}

/** $only = [realm key, faction key] builds just that view (a lazily loaded pane). */
function model_guilds_geography(string $source, string $page, ?array $only = null): array {
  // Memoized: a page render and its skin (the 2008 skin rebuilds the first view) share one
  // build; Forever's full guilds model costs ~7 s of PHP.
  static $memo = [];
  $memoKey = $source . "
" . $page . "
" . ($only === null ? '*' : implode("
", $only));
  if (isset($memo[$memoKey])) return $memo[$memoKey];
  return $memo[$memoKey] = build_guilds_geography($source, $page, $only);
}

/**
 * The model a guilds or geography page renders. With lazy panes (view_panes) only the view on
 * show (first realm, first faction) is built; the others are stubs whose panes load on demand.
 */
function guilds_geography_page_model(string $source, string $page): array {
  ['dims' => $dims] = edition_dims($source);
  $realms = $dims['realm'] ?? []; $factions = $dims['faction'] ?? [];
  if (!$realms || !$factions || count($realms) * count($factions) < LAZY_PANES_FROM || pane_url($page) === null)
    return model_guilds_geography($source, $page);
  $first = [$realms[0]['key'], $factions[0]['key']];
  $model = model_guilds_geography($source, $page, $first);
  $built = $model['views'][0] ?? null;
  $views = [];
  foreach ($realms as $r) foreach ($factions as $f)
    $views[] = $built && [$r['key'], $f['key']] === $first ? $built : ['realm' => $r['key'], 'faction' => $f['key'], 'snapshot' => null];
  return ['views' => $views] + $model;
}

/** The first view (first realm, first faction) only: what the 2008 skin shows. */
function guilds_geography_first_view(string $source, string $page): ?array {
  ['dims' => $dims] = edition_dims($source);
  $first = [($dims['realm'][0]['key'] ?? 'all'), ($dims['faction'][0]['key'] ?? 'all')];
  return model_guilds_geography($source, $page, $first)['views'][0] ?? null;
}

/**
 * A guilds view as stored by build-guild-views.php: the guilds either renderer can show (the
 * overall top 100, the Alliance/Horde top 100 the 2008 skin ranks, and every realm and faction's
 * top 25) in their order, plus guildCount, the length of the full list.
 */
function trim_guild_view(array $snapshot): array {
  $keep = []; $ranked = 0; $perRealm = [];
  foreach ($snapshot['guilds'] as $i => $g) {
    $sided = in_array($g['faction'], ['Alliance', 'Horde'], true);
    $n = $perRealm[$g['realm'] . '|' . $g['faction']] = ($perRealm[$g['realm'] . '|' . $g['faction']] ?? 0) + 1;
    // The 2008 skin numbers Alliance and Horde guilds by their place in the full list.
    if ($i < 100 || ($sided && $ranked < 100) || $n <= 25) $keep[] = $sided ? $g + ['rank' => $ranked + 1] : $g;
    if ($sided) $ranked++;
  }
  return ['guilds' => $keep, 'guildCount' => count($snapshot['guilds'])] + $snapshot;
}

/** The guilds page model from census_guild_views when they were built for the published census; else null. */
function guild_views_precomputed(string $source, ?array $only): ?array {
  if (getenv('ML_NO_GUILD_VIEWS') === '1' || !census_cache_fresh()) return null;
  ['dims' => $dims] = edition_dims($source);
  $wanted = [];
  foreach ($dims['realm'] as $r) foreach ($dims['faction'] as $f)
    if ($only === null || [$r['key'], $f['key']] === $only) $wanted[] = [$r['key'], $f['key']];
  if (!$wanted) return null;
  try {
    $rows = Db::all('SELECT v.realm, v.faction, v.data FROM census_guild_views v JOIN census_cache_meta m ON m.version = v.version
      WHERE v.source_game = ?' . ($only !== null ? ' AND v.realm = ? AND v.faction = ?' : ''), $only !== null ? [$source, ...$only] : [$source]);
  } catch (PDOException $e) {
    if ($e->getCode() === '42P01') return null;  // No guild views built yet.
    throw $e;
  }
  $data = [];
  foreach ($rows as $row) $data[$row['realm'] . "\n" . $row['faction']] = $row['data'];
  $views = [];
  foreach ($wanted as [$realm, $faction]) {
    if (!isset($data["$realm\n$faction"])) return null;
    $snapshot = json_decode($data["$realm\n$faction"], true, 512, JSON_THROW_ON_ERROR);
    if ($source === 'mop-classic') {
      $guilds = merge_guild_list($source, $snapshot['guilds']);
      if (isset($snapshot['guildCount'])) $snapshot['guildCount'] -= count($snapshot['guilds']) - count($guilds);
      $snapshot['guilds'] = js_sort($guilds, fn($a, $b) => js_or($b['members'] - $a['members'], fn() => js_cmp($a['name'], $b['name'])));
    }
    $views[] = ['realm' => $realm, 'faction' => $faction, 'snapshot' => $snapshot];
  }
  return ['views' => $views, 'dims' => $dims, 'lastT' => load_census($source)['lastT']];
}

function build_guilds_geography(string $source, string $page, ?array $only): array {
  if ($page === 'guilds' && ($pre = guild_views_precomputed($source, $only)) !== null) return $pre;
  $census = load_census($source);
  ['dims' => $dims] = edition_dims($source);
  $views = [];
  foreach ($dims['realm'] as $r) {
    foreach ($dims['faction'] as $f) {
      if ($only !== null && [$r['key'], $f['key']] !== $only) continue;
      $from = array_values(array_filter($census['units'], fn($u) =>
        ($r['key'] === 'all' || $u['realm'] === $r['key']) && ($f['key'] === 'all' || $u['faction'] === $f['key'])));
      $realms = array_values(array_unique(array_map(fn($u) => $u['realm'], $from)));
      if ($page === 'guilds') {
        $guilds = [];
        $unitGuilds ??= census_unit_guilds($source);
        foreach ($from as $u) foreach ($unitGuilds[$u['game']] ?? [] as $g)
          $guilds[] = ['name' => $g['name'], 'members' => $g['members'], 'realm' => $u['realm'], 'faction' => $u['faction'], 'game' => $u['game']];
        $guilds = merge_guild_list($source, $guilds);
        $guilds = js_sort($guilds, fn($a, $b) => js_or($b['members'] - $a['members'], fn() => js_cmp($a['name'], $b['name'])));
        $views[] = ['realm' => $r['key'], 'faction' => $f['key'], 'snapshot' => [
          'guilds' => $guilds,
          'guildedCharacters' => array_sum(array_map(fn($g) => $g['members'], $guilds)),
          // Every character ever seen, like the guild member counts (the units' 'characters' only count the
          // census window, which made "in a guild" read over 100%).
          'surveyedCharacters' => array_sum(array_map(fn($u) => array_sum($u['raceWindows']['all'] ?? []) ?: ($u['characters'] ?: 0), $from)),
          'realms' => $realms,
          'lastT' => $census['lastT'] ?: 0,
        ]];
      } else {
        $byZone = [];
        foreach ($from as $u) foreach ($u['zones'] as $z) {
          $cur = $byZone[$z['name']] ?? ['name' => $z['name'], 'characters' => 0, 'levelSum' => 0, 'maxLevel' => 0];
          $cur['characters'] += $z['characters'] ?: 0;
          $cur['levelSum'] += ($z['avgLevel'] ?: 0) * ($z['characters'] ?: 0);
          $cur['maxLevel'] = max($cur['maxLevel'], $z['maxLevel'] ?: 0);
          $byZone[$z['name']] = $cur;
        }
        $zones = js_sort(array_map(fn($z) => ['name' => (string)$z['name'], 'characters' => $z['characters'],
          'avgLevel' => $z['characters'] ? js_round($z['levelSum'] / $z['characters']) : 0, 'maxLevel' => $z['maxLevel']], array_values($byZone)),
          fn($a, $b) => js_or($b['characters'] - $a['characters'], fn() => js_cmp($a['name'], $b['name'])));
        $views[] = ['realm' => $r['key'], 'faction' => $f['key'], 'snapshot' => [
          'zones' => $zones,
          'characters' => array_sum(array_map(fn($u) => $u['zoneCharacters'] ?: 0, $from)),
          'realms' => $realms, 'lastT' => $census['lastT'] ?: 0,
          'windowDays' => $census['zoneWindowDays'] ?: 0,
        ]];
      }
    }
  }
  return ['views' => $views, 'dims' => $dims, 'lastT' => $census['lastT']];
}

function census_views(string $source): array {
  $edition = EDITIONS[$source];
  $census = load_census($source);
  $units = $census['units'];
  $connected = !empty($edition['connectedMarket']);
  $realms = array_values(array_unique(array_map(fn($u) => $u['realm'], $units)));
  sort($realms, SORT_STRING);
  $view = function (string $key, string $label, array $units) use ($census): array {
    $realms = array_values(array_unique(array_map(fn($u) => $u['realm'], $units)));
    sort($realms, SORT_STRING);
    return ['key' => $key, 'label' => $label, 'census' => ['groups' => merge_census_units($units), 'realms' => $realms, 'lastT' => $census['lastT']]];
  };
  if (!$units) return [['key' => 'all', 'label' => $connected ? 'Connected group' : 'All realms', 'census' => $census]];
  $labels = realm_labels($realms);
  $views = [$view('all', $connected ? 'Connected group' : 'All realms', $units)];
  foreach ($realms as $r)
    $views[] = $view($r, $labels[$r] . ($connected ? ' scan' : ''), array_values(array_filter($units, fn($u) => $u['realm'] === $r)));
  return $views;
}

// Inspect records with gear icons from the local cache, as the static build applied them.
function inspects_with_icons(string $source): array {
  $inspects = load_talent_samples($source);
  $icons = item_cache('item-icons', EDITIONS[$source]['branch']);
  // Armory records share equal gear arrays; keep them shared once the icon is set.
  $shared = [];
  foreach ($inspects['records'] as &$record)
    foreach ($record['gear'] as &$item) {
      if (empty($item['icon'])) $item['icon'] = ($icons[$item['id']] ?? null) ?: null;
      $item = $shared[serialize($item)] ??= $item;
    }
  unset($record, $item, $shared);
  return $inspects;
}

// A page's share of the inspection or auction data, built once per request.
function published_page_model(string $key, callable $build): array {
  static $cache = [];
  return $cache[$key] ??= $build();
}

// Coverage, window and role split: everything but the records.
function inspect_summary(string $source): array {
  return published_page_model('inspect-summary:' . $source, function () use ($source) {
    $inspects = load_inspects($source);
    $database = $source === 'retail' ? retail_database_specs() : null;
    return ['lastT' => $inspects['lastT'], 'windowDays' => $inspects['windowDays'], 'truncated' => $inspects['truncated'],
      'coverage' => $inspects['coverage'], 'roleSplit' => $database['roleSplit'] ?? role_split($inspects), 'database' => $database];
  });
}

/** Role of every Retail specialization id that is not a damage spec. */
const RETAIL_SPEC_ROLES = [
  250 => 'TANK', 581 => 'TANK', 104 => 'TANK', 268 => 'TANK', 66 => 'TANK', 73 => 'TANK',
  105 => 'HEALER', 1468 => 'HEALER', 270 => 'HEALER', 65 => 'HEALER', 256 => 'HEALER', 257 => 'HEALER', 264 => 'HEALER',
];

/**
 * Specs and talents of every Retail character in the database: each Armory profile's active spec and newest
 * talent loadout, counted hourly by tools/armory-spec-counts-pg.sql. Null before that has run.
 */
function retail_database_specs(): ?array {
  try {
    $meta = Db::first("SELECT characters, with_spec, with_talents, fetched_at FROM armory_spec_meta WHERE source_game='retail'");
    $specs = Db::all("SELECT spec_id, characters FROM armory_spec_counts WHERE source_game='retail'");
  } catch (RuntimeException $e) {
    return null;
  }
  if (!$meta || !$specs) return null;
  $counts = ['TANK' => 0, 'HEALER' => 0, 'DAMAGER' => 0];
  foreach ($specs as $s) $counts[RETAIL_SPEC_ROLES[$s['spec_id']] ?? 'DAMAGER'] += $s['characters'];
  return ['roleSplit' => ['counts' => $counts, 'feral' => 0, 'label' => 'characters with a known spec'],
    'characters' => (int)$meta['characters'], 'withSpec' => (int)$meta['with_spec'], 'withSelectedTalents' => (int)$meta['with_talents'],
    'fetchedT' => strtotime((string)$meta['fetched_at']) ?: 0];
}

// Every edition reads its talents and gear pages from build-talent-gear.php's tables once they exist
// (Forever from build-forever-talent-gear.php's older ones until then).
function talent_sample_summary(string $source): array {
  return published_page_model('talent-summary:' . $source,
    fn() => talent_gear_stored($source, 'summary') ?? talent_sample_summary_live($source));
}

function talent_sample_summary_live(string $source): array {
  $samples = load_talent_samples($source, false);
  return ['lastT' => $samples['lastT'], 'windowDays' => $samples['windowDays'], 'truncated' => $samples['truncated'],
    'coverage' => $samples['coverage'], 'sources' => $samples['sources'] ?? ['inspect' => count($samples['records']), 'armory' => 0]];
}

function talent_page_model(string $source): array {
  return published_page_model('talents:' . $source,
    fn() => talent_gear_stored($source, 'talents') ?? talent_page_model_live($source));
}

function talent_page_model_live(string $source): array {
  return pack_talent_records(load_talent_samples($source, false)['records']);
}

// The gear page's packed records and inspection time.
function gear_page_model(string $source): array {
  return published_page_model('gear:' . $source,
    fn() => talent_gear_stored($source, 'gear') ?? gear_page_model_live($source));
}

function gear_page_model_live(string $source): array {
  $inspects = inspects_with_icons($source);
  return ['lastT' => $inspects['lastT'], 'packed' => pack_gear_page($inspects, $source),
    'coverage' => $inspects['coverage'], 'sources' => $inspects['sources'] ?? ['inspect' => count($inspects['records']), 'armory' => 0]];
}

/** A PostgreSQL integer[] as read back ('{1,NULL,3}'), as PHP ints and nulls. */
function pg_int_array(?string $v): array {
  if ($v === null || $v === '{}') return [];
  return array_map(fn($x) => $x === 'NULL' ? null : (int)$x, explode(',', substr($v, 1, -1)));
}

/**
 * From build-talent-gear.php's tables, or null before its first build of $source: the talents page's packed
 * records ('talents') and sample summary ('summary'), or the gear page's model ('gear'). Read in one
 * read-only snapshot, so a build committing meanwhile is never half read. Forever falls back to
 * build-forever-talent-gear.php's older tables.
 */
function talent_gear_stored(string $source, string $part): ?array {
  $pdo = Db::pdo();
  $own = !$pdo->inTransaction();
  try {
    if ($own) { $pdo->beginTransaction(); $pdo->exec('SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY'); }
    $page = $part === 'gear' ? 'gear' : 'talents';
    $meta = Db::uncached('SELECT last_t,window_days,truncated FROM talent_gear_meta WHERE source_game=? AND page=?', [$source, $page]);
    if (!$meta) {
      if ($own && $pdo->inTransaction()) $pdo->commit();
      return $source === 'forever' ? forever_talent_gear_stored($part) : null;
    }
    $keyed = fn(string $table) => array_column(Db::uncached("SELECT key,n FROM $table WHERE source_game=? AND page=? ORDER BY pos", [$source, $page]), 'n', 'key');
    $summary = ['lastT' => $meta[0]['last_t'], 'windowDays' => $meta[0]['window_days'], 'truncated' => $meta[0]['truncated'],
      'coverage' => $keyed('talent_gear_coverage'), 'sources' => $keyed('talent_gear_sources')];
    if ($part === 'summary') return $summary;
    $kind = $part === 'talents' ? 'talent' : 'gear';
    $fields = $part === 'talents' ? TALENT_PACKED_FIELDS : GEAR_PACKED_FIELDS;
    $values = array_fill_keys($fields, []);
    foreach (Db::uncached("SELECT field,val,num FROM {$kind}_page_values WHERE source_game=? ORDER BY field,idx", [$source]) as $r) {
      if (!isset($values[$r['field']])) return null;
      $values[$r['field']][] = $r['num'] ? (int)$r['val'] : $r['val'];
    }
    $rows = [];
    if ($part === 'talents') {
      $names = array_column(Db::uncached('SELECT name FROM talent_page_names WHERE source_game=? ORDER BY idx', [$source]), 'name');
      foreach (Db::uncached('SELECT refs,level,hybrid,talents FROM talent_page_rows WHERE source_game=? ORDER BY idx', [$source]) as $r)
        $rows[] = [...pg_int_array($r['refs']), $r['level'], $r['hybrid'] ? 1 : 0, pg_int_array($r['talents'])];
      return ['fields' => $fields, 'values' => $values, 'names' => $names, 'rows' => $rows];
    }
    $items = [];
    foreach (Db::uncached('SELECT item_id,name,quality,icon FROM gear_page_items WHERE source_game=? ORDER BY idx', [$source]) as $r)
      $items[] = [$r['item_id'], $r['name'], $r['quality'], $r['icon']];
    $runes = array_column(Db::uncached('SELECT name FROM gear_page_runes WHERE source_game=? ORDER BY idx', [$source]), 'name');
    foreach (Db::uncached('SELECT refs,level,slots,items,enchants,runes FROM gear_page_rows WHERE source_game=? ORDER BY idx', [$source]) as $r) {
      $slots = pg_int_array($r['slots']); $its = pg_int_array($r['items']); $ench = pg_int_array($r['enchants']); $rn = pg_int_array($r['runes']);
      $worn = [];
      foreach ($slots as $i => $slot) $worn[] = $rn[$i] < 0 ? [$slot, $its[$i], $ench[$i]] : [$slot, $its[$i], $ench[$i], $rn[$i]];
      $rows[] = [...pg_int_array($r['refs']), $r['level'], $worn];
    }
    $packed = ['fields' => $fields, 'values' => $values, 'items' => $items, 'rows' => $rows];
    if ($runes) $packed['runes'] = $runes;
    $packed['itemBase'] = item_page_base($source);
    return ['lastT' => $summary['lastT'], 'packed' => $packed, 'coverage' => $summary['coverage'], 'sources' => $summary['sources']];
  } catch (PDOException $e) {
    if ($own && $pdo->inTransaction()) $pdo->rollBack();
    if ($e->getCode() === '42P01') return $source === 'forever' ? forever_talent_gear_stored($part) : null;
    throw $e;
  } finally {
    if ($own && $pdo->inTransaction()) $pdo->commit();
  }
}

/**
 * From build-forever-talent-gear.php's tables, or null before its first build: the Forever talents page's
 * packed records ('talents') and sample summary ('summary'), or the gear page's model ('gear'). Read in one
 * read-only snapshot, so a build committing meanwhile is never half read.
 */
function forever_talent_gear_stored(string $part): ?array {
  $pdo = Db::pdo();
  $own = !$pdo->inTransaction();
  try {
    if ($own) { $pdo->beginTransaction(); $pdo->exec('SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY'); }
    $page = $part === 'gear' ? 'gear' : 'talents';
    $meta = Db::uncached('SELECT last_t,window_days,truncated FROM forever_talent_gear_meta WHERE page=?', [$page]);
    if (!$meta) return null;
    $keyed = fn(string $table) => array_column(Db::uncached("SELECT key,n FROM $table WHERE page=? ORDER BY pos", [$page]), 'n', 'key');
    $summary = ['lastT' => $meta[0]['last_t'], 'windowDays' => $meta[0]['window_days'], 'truncated' => $meta[0]['truncated'],
      'coverage' => $keyed('forever_talent_gear_coverage'), 'sources' => $keyed('forever_talent_gear_sources')];
    if ($part === 'summary') return $summary;
    $kind = $part === 'talents' ? 'talent' : 'gear';
    $fields = $part === 'talents' ? TALENT_PACKED_FIELDS : GEAR_PACKED_FIELDS;
    $values = array_fill_keys($fields, []);
    foreach (Db::uncached("SELECT field,val,num FROM forever_{$kind}_page_values ORDER BY field,idx") as $r) {
      if (!isset($values[$r['field']])) return null;
      $values[$r['field']][] = $r['num'] ? (int)$r['val'] : $r['val'];
    }
    $rows = [];
    if ($part === 'talents') {
      $names = array_column(Db::uncached('SELECT name FROM forever_talent_page_names ORDER BY idx'), 'name');
      foreach (Db::uncached('SELECT refs,level,hybrid,talents FROM forever_talent_page_rows ORDER BY idx') as $r)
        $rows[] = [...pg_int_array($r['refs']), $r['level'], $r['hybrid'] ? 1 : 0, pg_int_array($r['talents'])];
      return ['fields' => $fields, 'values' => $values, 'names' => $names, 'rows' => $rows];
    }
    $items = [];
    foreach (Db::uncached('SELECT item_id,name,quality,icon FROM forever_gear_page_items ORDER BY idx') as $r)
      $items[] = [$r['item_id'], $r['name'], $r['quality'], $r['icon']];
    $runes = array_column(Db::uncached('SELECT name FROM forever_gear_page_runes ORDER BY idx'), 'name');
    foreach (Db::uncached('SELECT refs,level,slots,items,enchants,runes FROM forever_gear_page_rows ORDER BY idx') as $r) {
      $slots = pg_int_array($r['slots']); $its = pg_int_array($r['items']); $ench = pg_int_array($r['enchants']); $rn = pg_int_array($r['runes']);
      $worn = [];
      foreach ($slots as $i => $slot) $worn[] = $rn[$i] < 0 ? [$slot, $its[$i], $ench[$i]] : [$slot, $its[$i], $ench[$i], $rn[$i]];
      $rows[] = [...pg_int_array($r['refs']), $r['level'], $worn];
    }
    $packed = ['fields' => $fields, 'values' => $values, 'items' => $items, 'rows' => $rows];
    if ($runes) $packed['runes'] = $runes;
    $packed['itemBase'] = item_page_base('forever');
    return ['lastT' => $summary['lastT'], 'packed' => $packed, 'coverage' => $summary['coverage'], 'sources' => $summary['sources']];
  } catch (PDOException $e) {
    if ($own && $pdo->inTransaction()) $pdo->rollBack();
    if ($e->getCode() === '42P01') return null;
    throw $e;
  } finally {
    if ($own && $pdo->inTransaction()) $pdo->commit();
  }
}

// Every class profile page's data for an edition, by class file.
function class_profiles_model(string $source): array {
  return published_page_model('class-profiles:' . $source, function () use ($source) {
    if ($source === 'forever') {
      try {
        $row = Db::uncached('SELECT profiles FROM forever_class_profile_rollup WHERE singleton');
        if ($row) return json_decode($row[0]['profiles'], true, flags: JSON_THROW_ON_ERROR);
      } catch (PDOException $e) {
        if ($e->getCode() !== '42P01') throw $e;
      }
    }
    $out = [];
    foreach (class_profiles()[$source]['classes'] ?? [] as $cf) $out[$cf] = class_profile(load_talent_samples($source), $cf, $source);
    return $out;
  });
}

// Every race profile page's data for an edition, by race.
function race_profiles_model(string $source): array {
  return published_page_model('race-profiles:' . $source, function () use ($source) {
    if ($source === 'forever' && ($stored = forever_race_profiles_stored()) !== null) return $stored;
    $out = [];
    foreach (array_keys(race_profiles()[$source] ?? []) as $race) $out[$race] = race_profile_data(load_talent_samples($source), (string)$race, $source);
    return $out;
  });
}

/** Forever race profiles from every inspected and Armory build (build-forever-race-profiles.php), or null before it has run. */
function forever_race_profiles_stored(): ?array {
  try {
    if (!Db::uncached('SELECT 1 FROM forever_race_profile_meta')) return null;
    $out = [];
    foreach (array_keys(race_profiles()['forever']) as $race)
      $out[$race] = ['n' => 0, 'classes' => [], 'medLv' => null, 'sources' => ['inspect' => 0, 'armory' => 0]];
    foreach (Db::uncached('SELECT race,class_file,n,inspect_n,armory_n,median_level FROM forever_race_profile_classes ORDER BY race,pos') as $r) {
      if (!isset($out[$r['race']])) continue;
      $D = &$out[$r['race']];
      $D['n'] += (int)$r['n'];
      $D['sources']['inspect'] += (int)$r['inspect_n']; $D['sources']['armory'] += (int)$r['armory_n'];
      $D['classes'][$r['class_file']] = ['n' => (int)$r['n'], 'spec' => [], 'tal' => [], 'trees' => [],
        'medLv' => $r['median_level'] === null ? null : (int)$r['median_level']];
      unset($D);
    }
    $has = fn($r) => isset($out[$r['race']]['classes'][$r['class_file']]);
    foreach (Db::uncached('SELECT race,class_file,spec,n FROM forever_race_profile_specs ORDER BY race,class_file,pos') as $r)
      if ($has($r)) $out[$r['race']]['classes'][$r['class_file']]['spec'][$r['spec']] = (int)$r['n'];
    foreach (Db::uncached('SELECT race,class_file,name,pct,avg_rank,max_rank,icon,tree FROM forever_race_profile_talents ORDER BY race,class_file,pos') as $r)
      if ($has($r)) $out[$r['race']]['classes'][$r['class_file']]['tal'][] = ['name' => $r['name'], 'pct' => (int)$r['pct'],
        'avgRank' => js_num((string)(float)$r['avg_rank']), 'max' => (int)$r['max_rank'], 'icon' => $r['icon'], 'tree' => $r['tree']];
    foreach (Db::uncached('SELECT race,class_file,tree,avg_points FROM forever_race_profile_trees ORDER BY race,class_file,pos') as $r)
      if ($has($r)) $out[$r['race']]['classes'][$r['class_file']]['trees'][$r['tree']] = js_num((string)(float)$r['avg_points']);
    // The race's lower median level, from its builds per level.
    $levels = [];
    foreach (Db::uncached('SELECT race,level,n FROM forever_race_profile_levels ORDER BY race,level') as $r) $levels[$r['race']][(int)$r['level']] = (int)$r['n'];
    foreach ($levels as $race => $byLevel) {
      if (!isset($out[$race])) continue;
      $target = intdiv(array_sum($byLevel) - 1, 2); $seen = 0;
      foreach ($byLevel as $level => $n) if (($seen += $n) > $target) { $out[$race]['medLv'] = $level; break; }
    }
    return $out;
  } catch (PDOException $e) {
    if ($e->getCode() === '42P01') return null;
    throw $e;
  }
}

// The auction house views, each reduced to what its page section shows.
function auctionhouse_page_model(string $source): array {
  return published_page_model('auctionhouse:' . $source, function () use ($source) {
    if ($source === 'retail') return retail_auctionhouse_page_model();
    $model = model_auctionhouse($source);
    return ['views' => market_view_summaries($model['views']), 'dims' => $model['dims']];
  });
}

/** Summarize one connected market at a time so raw item rows can be released. */
function retail_auctionhouse_page_model(): array {
  $markets = [];
  $games = Db::uncached("SELECT d.game, MAX(i.updated_at) AS updated
    FROM datasets d JOIN items i ON i.game=d.game
    WHERE d.source_game='retail' AND d.game LIKE 'realm:%'
    GROUP BY d.game ORDER BY d.game COLLATE \"C\"");
  foreach ($games as $game) {
    $realm = retail_auction_group_label(preg_replace('/^realm:/', '', canonical_game($game['game'])));
    if (!isset($markets[$realm]) || strcmp((string)$game['updated'], (string)$markets[$realm]['updated']) > 0) {
      $markets[$realm] = $game;
    }
  }

  $branch = EDITIONS['retail']['branch'];
  $names = item_cache('item-names', $branch);
  $savedNames = [];
  foreach (Db::uncached("SELECT DISTINCT ON (item_id) item_id, name FROM local_auction_snapshots
      WHERE source_game='retail' AND name!='' AND name NOT ILIKE 'item:%'
      ORDER BY item_id, game COLLATE \"C\", captured_at DESC") as $row) {
    $savedNames[$row['item_id']] = $row['name'];
  }

  $views = [];
  $latest = null;
  foreach ($markets as $realm => $game) {
    $rows = Db::uncached('SELECT id,name,mv,asp,q,pq,cat FROM items WHERE game=? ORDER BY q DESC NULLS LAST, seq', [$game['game']]);
    $items = merge_items([['columns' => ['id','name','mv','asp','q','pq','cat'], 'items' => array_map('array_values', $rows)]]);
    unset($rows);
    foreach ($items as &$item) {
      if (preg_match('/^item:\d+$/', (string)$item['name'])) {
        $item['name'] = ($names[$item['id']] ?? null) ?: (($savedNames[$item['id']] ?? null) ?: $item['name']);
      }
    }
    unset($item);
    $summary = market_view_summary([
      'items' => $items, 'realms' => [$realm], 'updatedAt' => $game['updated'], 'branch' => $branch, 'aggregateOnly' => true,
    ], INF);
    unset($items);
    $views[$realm] = ['realm' => $realm, 'faction' => 'all', 'summary' => $summary];
    if (!str_ends_with($game['game'], ':Region-wide commodities') &&
        ($latest === null || strcmp((string)$summary['updatedAt'], (string)$latest['updatedAt']) > 0)) {
      $latest = $summary;
    }
  }
  ksort($views, SORT_STRING);
  $realms = [['key' => 'all', 'label' => 'Latest connected realm']];
  foreach (array_keys($views) as $realm) $realms[] = ['key' => $realm, 'label' => $realm];
  $all = ['realm' => 'all', 'faction' => 'all', 'summary' => $latest ?? market_view_summary(['branch' => $branch, 'aggregateOnly' => true], INF)];
  return ['views' => [$all, ...array_values($views)], 'dims' => ['realm' => $realms, 'faction' => [['key' => 'all', 'label' => 'Cross-faction']]]];
}

// The filter data file a page fetches, or null.
function render_edition_data(string $source, string $page): ?array {
  if ($page === 'talents') return filter_data('talents', talent_page_model($source));
  if ($page === 'gear') {
    $packed = gear_page_model($source)['packed'];
    if ($packed['rows']) return filter_data('gear', $packed);
  }
  return null;
}

function render_edition_page(string $source, string $page, string $stylesheet, string $generatedAt): string {
  $edition = EDITIONS[$source];
  $generatedNote = 'Page generated: ' . utc_timestamp($generatedAt);
  $navigation = edition_nav($source, $page . '.html');
  if (!empty($edition['connectedMarket'])) $navigation['breadcrumbs'] .=
    '<p class="hint">Galakras and Nazgrim tabs show scan origins within the Pagle connected group. Shared character identities count once; the auction overview uses the newest scan per faction.</p>';
  $common = ['stylesheet' => $stylesheet, 'nav' => $navigation, 'generatedNote' => $generatedNote, 'gameLabel' => $edition['label'], 'source' => $source,
    'canonical' => SITE_ORIGIN . page_path($source, $page)];
  switch ($page) {
    case 'index':
      $census = load_census($source);
      $inspects = inspect_summary($source);
      return render_census_html(census_views($source), $common + [
        'mobileHome' => true,
        'comboHref' => page_path($source, 'combos'),
        'raceProfiles' => race_profiles()[$source] ?? null,
        'classProfiles' => class_profiles()[$source] ?? null,
        'classRoute' => fn($classFile) => class_route($source, $classFile),
        'roleSplit' => in_array($source, ['retail', 'classic-progression', 'mop-classic', 'classic'], true) ? $inspects['roleSplit'] : null,
        'inspectCoverage' => render_inspect_coverage(['coverage' => $inspects['coverage'], 'lastT' => $inspects['lastT']], page_path($source, 'talents')),
        'notes' => ['Latest census observation: ' . utc_timestamp($census['lastT'])],
        'uploadFlavor' => $edition['flavor'],
        'title' => $edition['title'] ?? null, 'description' => $edition['description'] ?? null,
        'headingTopic' => $source === 'mop-classic' ? 'MoP Classic' : null,
      ]);
    case 'combos':
      $census = load_census($source);
      return render_combo_breakdown_html(census_views($source)[0]['census'], $common + [
        'notes' => ['Latest census observation: ' . utc_timestamp($census['lastT'])], 'flavorNote' => $edition['comboBlurb'] ?? null,
        'analysisText' => $edition['comboAnalysisText'] ?? null, 'raceProfiles' => race_profiles()[$source] ?? null,
        'recentInspects' => recent_inspect_count($source),
      ]);
    case 'auctionhouse':
      $model = auctionhouse_page_model($source);
      $first = $model['views'][0] ?? null;
      return render_market_html($model['views'], $model['dims'], $common + [
        'notes' => ['Latest auction scan: ' . utc_timestamp($first ? $first['summary']['updatedAt'] : null)],
        'tbcAnalysis' => $source === 'classic-progression',
        'recentSales' => edition_recent_sales_table($source),
      ]);
    case 'guilds':
      $model = guilds_geography_page_model($source, 'guilds');
      return render_guild_html($model['views'], $model['dims'], $common + ['notes' => ['Latest census observation: ' . utc_timestamp($model['lastT'])]]);
    case 'geography':
      $model = guilds_geography_page_model($source, 'geography');
      return render_geography_html($model['views'], $model['dims'], $common + ['notes' => ['Latest location observation: ' . utc_timestamp($model['lastT'])]]);
    case 'talents':
      $packed = talent_page_model($source);
      $observed = array_fill_keys($packed['values']['classFile'], true);
      $profileClasses = class_profiles()[$source]['classes'] ?? null;
      $classicOrder = class_profiles()['classic-beta']['classes'];
      $classes = $profileClasses ?? array_values(array_filter(
        array_merge($classicOrder, array_values(array_filter(array_keys(CLASS_META), fn($cf) => !in_array($cf, $classicOrder, true)))),
        fn($cf) => isset($observed[$cf])));
      return render_talents_html(talent_sample_summary($source), $packed, $common + [
        'classTiles' => array_map(fn($cf) => ['classFile' => $cf, 'label' => CLASS_META[$cf][0] ?? $cf,
          'path' => $profileClasses ? class_route($source, $cf) : null,
          'color' => '#' . (CLASS_META[$cf][1] ?? 'ffce43'), 'icon' => 'classicon_' . js_lower($cf)], $classes)]);
    case 'gear':
      return render_gear_html(gear_page_model($source), $common);
  }
  throw new RuntimeException('unknown page: ' . $page);
}
