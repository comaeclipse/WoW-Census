<?php
// WoW: Forever character pages: /forever/character/<12-digit id>/ (the other editions use the same form).
//
// Each page shows one character's Battle.net Armory snapshot (gear, talents, professions,
// PvP, stats, reputations) as stored by tools/sync-forever-armory.py in forever_armory_*.
// The Armory reflects the character's last logout, not an in-game sighting, and is never
// counted in the census.

declare(strict_types=1);

const FOREVER_CHARACTER_REGIONS = ['us', 'eu', 'kr'];
const FOREVER_CLASS_FILES = [1 => 'WARRIOR', 2 => 'PALADIN', 3 => 'HUNTER', 4 => 'ROGUE', 5 => 'PRIEST', 7 => 'SHAMAN', 8 => 'MAGE', 9 => 'WARLOCK', 11 => 'DRUID'];
const FOREVER_RULESET_TYPES = ['Normal' => 'PvE', 'PvP' => 'PvP', 'Roleplay' => 'RP', 'Roleplay PvP' => 'RP-PvP'];
const FOREVER_GEAR_SLOTS = ['HEAD', 'NECK', 'SHOULDER', 'BACK', 'CHEST', 'SHIRT', 'TABARD', 'WRIST', 'HANDS', 'WAIST', 'LEGS', 'FEET',
  'FINGER_1', 'FINGER_2', 'TRINKET_1', 'TRINKET_2', 'MAIN_HAND', 'OFF_HAND', 'RANGED'];
const FOREVER_QUALITY = ['POOR' => 0, 'COMMON' => 1, 'UNCOMMON' => 2, 'RARE' => 3, 'EPIC' => 4, 'LEGENDARY' => 5, 'ARTIFACT' => 6, 'HEIRLOOM' => 7];

/**
 * Game text from the Armory carries the client's inline escapes: colours (|cffRRGGBB…|r, |cnIQ4:…|r),
 * textures (|T…|t), atlases (|A…|a), hyperlinks (|H…|h…|h) and line breaks (|n).
 * Returns the readable text and the crafted-quality tier its atlas showed, if any.
 * Midnight's atlases (Quality-12-TierN) have two tiers; older ones are drawn as if they had three.
 * @return array{0: string, 1: ?array{0: int, 1: int}} [text, [tier, top tier] or null]
 */
function wow_markup_parts(string $s): array {
  $tier = null;
  $s = preg_replace_callback('/\|A:([^:|]+)[^|]*\|a/i', function ($m) use (&$tier) {
    if (preg_match('/Quality(?:-(\d+))?-Tier(\d)/i', $m[1], $q)) $tier = [(int)$q[2], $q[1] === '12' ? 2 : 3];
    return '';
  }, $s);
  $s = preg_replace(['/\|T[^|]*\|t/i', '/\|H[^|]*\|h/', '/\|h/', '/\|c(?:[0-9a-f]{8}|n[^:|]*:)/i', '/\|r/', '/\|n/'], ['', '', '', '', '', ' '], $s);
  return [trim(preg_replace('/\s{2,}/', ' ', str_replace('||', '|', $s))), $tier];
}

/** Game text with its escapes removed; a crafted-quality atlas becomes " (Tier N)". */
function wow_text(string $s): string {
  [$text, $tier] = wow_markup_parts($s);
  return $tier ? "$text (Tier {$tier[0]})" : $text;
}

/** Game text as HTML, with a crafted-quality atlas drawn as a small rank pip. */
function wow_text_html(string $s): string {
  [$text, $tier] = wow_markup_parts($s);
  if (!$tier) return esc($text);
  [$n, $of] = $tier;
  $rank = $n >= $of ? 'gold' : ($n === $of - 1 ? 'silver' : 'bronze');
  return esc($text) . ' <span class="wow-tier ' . $rank . '" title="Quality tier ' . $n . '">' . $n . '</span>';
}

function forever_character_path(string $id): string {
  return '/forever/character/' . $id . '/';
}

/**
 * The stored profile row and a snapshot assembled from each endpoint's newest successful response,
 * or null (unknown character, or no Armory tables here). Collector runs may intentionally refresh
 * only some endpoints, so treating the newest sparse row as a complete snapshot hides older data.
 * public_id is the realm-free page id of /<edition>/character/<id>/: guild_hash_id('forever', region,
 * lowercase full name), stored by tools/sync-forever-armory.py.
 */
function forever_character_rows(string $id): ?array {
  try {
    $p = Db::first('SELECT * FROM forever_armory_profiles WHERE public_id=? ORDER BY fetched_at DESC LIMIT 1', [$id]);
    if (!$p) return null;
    $snapshots = Db::all('SELECT * FROM forever_armory_snapshots WHERE region=? AND character_id=? ORDER BY snapshot_at DESC',
      [$p['region'], $p['character_id']]);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return null;
    throw $e;
  }
  if (!$snapshots) return null;
  $s = $snapshots[0];
  $endpointColumns = ['specializations_json', 'equipment_json', 'statistics_json', 'professions_json', 'achievements_json',
    'reputations_json', 'pvp_summary_json', 'appearance_json', 'character_media_json', 'titles_json', 'mounts_json', 'hunter_pets_json'];
  foreach ($endpointColumns as $column) {
    if ($s[$column] !== null) continue;
    foreach (array_slice($snapshots, 1) as $older)
      if ($older[$column] !== null) { $s[$column] = $older[$column]; break; }
  }
  // Raw equipment and talents are dropped on write (tools/forever-armory-typed-pg.sql): rebuild their shapes.
  if ($s['equipment_json'] === null) $s['equipment_json'] = forever_typed_equipment_json($p['region'], (int)$p['character_id']);
  if ($s['specializations_json'] === null) $s['specializations_json'] = forever_typed_specializations_json($p['region'], (int)$p['character_id']);
  return ['profile' => $p, 'snapshot' => $s];
}

/** A character's newest equipment from forever_armory_gear, in the response shape forever_character_model() reads, or null. */
function forever_typed_equipment_json(string $region, int $characterId): ?string {
  try {
    $rows = Db::all('SELECT g.slot_type, g.slot_name, g.item_id, g.ilvl, array_to_json(g.enchants) enchants, v.name, v.quality, v.inventory_type, v.subclass,
        array_to_json(v.lines) lines
      FROM forever_armory_gear g JOIN forever_armory_item_variants v USING (variant_id)
      WHERE g.region=? AND g.character_id=? ORDER BY g.ord', [$region, $characterId]);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return null;
    throw $e;
  }
  if (!$rows) return null;
  $items = [];
  foreach ($rows as $r) {
    $it = ['slot' => ['type' => $r['slot_type'], 'name' => $r['slot_name']], 'item' => ['id' => (int)$r['item_id']], 'name' => $r['name'],
      'quality' => ['type' => $r['quality']], 'inventory_type' => ['name' => $r['inventory_type']],
      'stats' => array_map(fn($l) => ['display' => ['display_string' => $l]], forever_json($r['lines'])),
      'enchantments' => array_map(fn($e) => ['display_string' => $e], forever_json($r['enchants']))];
    if ($r['subclass'] !== null) $it['item_subclass'] = ['name' => $r['subclass']];
    if ($r['ilvl'] !== null) $it['level'] = ['value' => (int)$r['ilvl']];
    $items[] = $it;
  }
  return json_encode(['equipped_items' => $items]);
}

/** One talent in the specializations response shape, from the typed columns and its forever_talent_tooltips row. */
function forever_typed_talent(array $r): ?array {
  if ($r['talent_id'] === null && $r['spell_id'] === null) return null;
  $talent = ['talent' => ['id' => $r['talent_id'] === null ? null : (int)$r['talent_id'], 'name' => $r['talent_name']],
    'talent_rank' => $r['talent_rank'] === null ? null : (int)$r['talent_rank']];
  $tip = ['spell' => ['id' => $r['spell_id'] === null ? null : (int)$r['spell_id'], 'name' => $r['spell_name']]];
  foreach (['cast_time', 'power_cost', 'cooldown', 'range', 'description'] as $k) if ($r[$k] !== null) $tip[$k] = $r[$k];
  return $talent + ['spell_tooltip' => $tip];
}

/** A character's newest talents from forever_armory_talents, in the specializations response shape, or null. */
function forever_typed_specializations_json(string $region, int $characterId): ?string {
  try {
    // talent_json is NULL once tools/armory-json-slim-pg.sql has moved the tooltip to forever_talent_tooltips.
    $rows = Db::all('SELECT t.group_index, t.specialization_index, t.is_active, t.specialization_name, t.spent_points, t.talent_json,
        t.talent_id, t.talent_name, t.talent_rank, t.spell_id, x.spell_name, x.cast_time, x.power_cost, x.cooldown, x.range, x.description
      FROM forever_armory_talents t LEFT JOIN forever_talent_tooltips x ON x.tooltip_id = t.tooltip_id
      WHERE t.region=? AND t.character_id=?
        AND t.snapshot_at=(SELECT max(snapshot_at) FROM forever_armory_talents WHERE region=? AND character_id=?)
      ORDER BY t.group_index, t.specialization_index, t.talent_index', [$region, $characterId, $region, $characterId]);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return null;
    throw $e;
  }
  if (!$rows) return null;
  $groups = [];
  foreach ($rows as $r) {
    $g = (int)$r['group_index']; $sp = (int)$r['specialization_index'];
    $groups[$g]['is_active'] = $r['is_active'] === true || $r['is_active'] === 't';
    $groups[$g]['specializations'][$sp] ??= ['specialization_name' => $r['specialization_name'],
      'spent_points' => $r['spent_points'] === null ? null : (int)$r['spent_points'], 'talents' => []];
    if ($talent = forever_json($r['talent_json']) ?: forever_typed_talent($r)) $groups[$g]['specializations'][$sp]['talents'][] = $talent;
  }
  foreach ($groups as &$group) $group['specializations'] = array_values($group['specializations']);
  unset($group);
  return json_encode(['specialization_groups' => array_values($groups)]);
}

/** The page id of an old /forever/characters/<region>/<slug>/ link, for its redirect. */
function forever_character_id_for_slug(string $region, string $slug): ?string {
  try {
    $r = Db::first('SELECT public_id FROM forever_armory_profiles WHERE region=? AND lower(slug)=lower(?) ORDER BY fetched_at DESC LIMIT 1', [$region, $slug]);
  } catch (PDOException $e) {
    if (in_array($e->getCode(), ['42P01', '42703'], true)) return null;
    throw $e;
  }
  return $r['public_id'] ?? null;
}

/** Page ids of the characters with an Armory page, keyed by lowercase full name, for linking rosters. */
function forever_character_ids(string $region, array $names): array {
  $names = array_values(array_unique(array_filter(array_map(fn($n) => mb_strtolower((string)$n), $names))));
  if (!$names) return [];
  $out = [];
  try {
    foreach (array_chunk($names, 500) as $chunk) {
      $marks = implode(',', array_fill(0, count($chunk), '?'));
      foreach (Db::all("SELECT lower(full_name) n, public_id FROM forever_armory_profiles
          WHERE region=? AND public_id IS NOT NULL AND lower(full_name) IN ($marks)", [$region, ...$chunk]) as $r)
        $out[$r['n']] = $r['public_id'];
    }
  } catch (PDOException $e) {
    if (!in_array($e->getCode(), ['42P01', '42703'], true)) throw $e;
  }
  return $out;
}

/** Any edition's character page model by page id: WoW: Forever's own, or the other editions' (ArmoryCharacters.php). */
function edition_character_model(string $source, string $id): ?array {
  return $source === 'forever' ? forever_character_model($id) : armory_character_model($source, $id);
}

function edition_character_html(array $c): string {
  return ($c['source'] ?? 'forever') === 'forever' ? forever_character_html($c) : armory_character_html($c);
}

function forever_json(?string $raw): array {
  if ($raw === null || $raw === '') return [];
  $v = json_decode($raw, true);
  return is_array($v) ? $v : [];
}

/** The page model for one character, or null. */
/** The newest Armory copy of an item seen equipped on a Forever character (tools/sync-forever-armory.py), or null. */
function forever_armory_item(int $id): ?array {
  try {
    $row = Db::first('SELECT item_json FROM forever_armory_items WHERE item_id=?', [$id]);
  } catch (PDOException $e) {
    if ($e->getCode() === '42P01') return null;
    throw $e;
  }
  if (!$row) return null;
  $it = forever_json($row['item_json']);
  $media = (array)item_cache('item-icons', 'forever-media');
  $sub = $it['item_subclass']['name'] ?? '';
  $tip = ['ilvl' => ($it['level']['value'] ?? 0) > 1 ? (int)$it['level']['value'] : null,
    'binding' => $it['binding']['name'] ?? null, 'bop' => ($it['binding']['type'] ?? '') === 'ON_ACQUIRE',
    'unique' => $it['unique_equipped'] ?? null, 'slot' => $it['inventory_type']['name'] ?? null,
    'type' => $sub !== '' && empty($it['is_subclass_hidden']) && $sub !== 'Miscellaneous' ? $sub : null,
    'armor' => $it['armor']['display']['display_string'] ?? null,
    'weapon' => isset($it['weapon']['damage']['display_string']) ? [$it['weapon']['damage']['display_string'], $it['weapon']['attack_speed']['display_string'] ?? '', $it['weapon']['dps']['display_string'] ?? ''] : null,
    'stats' => [], 'spells' => [], 'requires' => $it['requirements']['level']['display_string'] ?? null,
    'classes' => $it['requirements']['playable_classes']['display_string'] ?? null,
    'sell' => ($it['sell_price']['value'] ?? 0) > 0 ? (int)$it['sell_price']['value'] : null];
  foreach ($it['stats'] ?? [] as $st) if (!empty($st['display']['display_string'])) $tip['stats'][] = [$st['display']['display_string'], !empty($st['is_equip_bonus'])];
  foreach ($it['spells'] ?? [] as $sp) if (!empty($sp['description'])) $tip['spells'][] = $sp['description'];
  return ['name' => $it['name'] ?? ('Item ' . $id), 'quality' => FOREVER_QUALITY[$it['quality']['type'] ?? ''] ?? 1,
    'cat' => $it['inventory_type']['name'] ?? ($it['item_subclass']['name'] ?? null), 'tip' => $tip,
    'iconUrl' => isset($media[(string)$id]) ? 'https://render.worldofwarcraft.com/forever-eu/icons/56/' . $media[(string)$id] . '.jpg' : null];
}

/**
 * Armory characters with stored equipment per faction and class (tools/forever-armory-equipment-pg.sql):
 * ['chars' => n, 'class' => [faction => [class_id => n]]], the pool an item's wearers are compared with.
 */
function forever_armory_wear_pool(): array {
  static $pool = null;
  if ($pool !== null) return $pool;
  try {
    $rows = Db::all('SELECT p.faction, p.class_id, count(*) AS n FROM forever_armory_equipment_chars c
      JOIN forever_armory_profiles p USING (region, character_id)
      WHERE EXISTS (SELECT 1 FROM forever_armory_equipped e WHERE e.region = c.region AND e.character_id = c.character_id) GROUP BY 1, 2');
  } catch (PDOException $e) {
    if ($e->getCode() === '42P01') return $pool = ['chars' => 0, 'class' => []];
    throw $e;
  }
  $pool = ['chars' => 0, 'class' => []];
  foreach ($rows as $r) {
    $pool['chars'] += (int)$r['n'];
    $pool['class'][$r['faction']][(int)$r['class_id']] = (int)$r['n'];
  }
  return $pool;
}

/**
 * Who wears one item on the Armory characters' newest equipment, or null: [characters, classes, races, factions,
 * regions, levels, item levels, slots, paired item ids (rings and trinkets)], each a value => count map.
 */
function forever_armory_wear(int $id): ?array {
  try {
    $rows = Db::all('SELECT e.region, e.character_id, e.slot, p.class_id, p.race_name, p.faction, p.level, p.equipped_item_level AS ilvl
      FROM forever_armory_equipped e JOIN forever_armory_profiles p USING (region, character_id) WHERE e.item_id = ?', [$id]);
  } catch (PDOException $e) {
    if ($e->getCode() === '42P01') return null;
    throw $e;
  }
  if (!$rows) return null;
  $e = [0, [], [], [], [], [], [], [], []];
  $seen = [];
  foreach ($rows as $r) {
    $e[7][$r['slot']] = ($e[7][$r['slot']] ?? 0) + 1;
    $ch = $r['region'] . ':' . $r['character_id'];
    if (isset($seen[$ch])) continue;
    $seen[$ch] = true;
    $e[0]++;
    foreach ([1 => (int)$r['class_id'], 2 => $r['race_name'], 3 => $r['faction'], 4 => $r['region'], 5 => (int)$r['level'], 6 => $r['ilvl'] === null ? null : (int)$r['ilvl']] as $k => $v)
      if ($v !== null && $v !== '') $e[$k][$v] = ($e[$k][$v] ?? 0) + 1;
  }
  // The other ring or trinket worn beside it.
  foreach (Db::all("SELECT o.item_id, count(*) AS n FROM forever_armory_equipped e
      JOIN forever_armory_equipped o ON o.region = e.region AND o.character_id = e.character_id AND o.item_id <> e.item_id
        AND o.slot = CASE e.slot WHEN 'FINGER_1' THEN 'FINGER_2' WHEN 'FINGER_2' THEN 'FINGER_1' WHEN 'TRINKET_1' THEN 'TRINKET_2' WHEN 'TRINKET_2' THEN 'TRINKET_1' END
      WHERE e.item_id = ? GROUP BY 1", [$id]) as $r) $e[8][(int)$r['item_id']] = (int)$r['n'];
  return $e;
}

/** One item's Armory wearers for its page (forever_armory_wear()), or null when no Armory character wears it. */
function forever_armory_wearers(int $id, ?int $itemLevel): ?array {
  $e = forever_armory_wear($id);
  if ($e === null) return null;
  $wearPool = forever_armory_wear_pool();
  [$n, $classes, $races, $factions, $regions, $levels, $ilvls, $slots, $pairs] = $e;
  arsort($classes); arsort($races); arsort($factions); arsort($regions); arsort($levels); arsort($pairs);
  // "Of class" compares with every Armory character of that class in the factions that wear it.
  $pool = [];
  foreach (array_keys($factions) as $f) foreach ($wearPool['class'][$f] ?? [] as $cid => $c) $pool[$cid] = ($pool[$cid] ?? 0) + $c;
  $classRows = [];
  foreach ($classes as $cid => $c) {
    $cf = FOREVER_CLASS_FILES[$cid] ?? null;
    $classRows[] = ['name' => CLASS_META[$cf][0] ?? ('Class ' . $cid), 'file' => strtolower((string)$cf), 'color' => '#' . (CLASS_META[$cf][1] ?? 'c8b898'),
      'n' => $c, 'of' => !empty($pool[$cid]) ? round(100 * $c / $pool[$cid]) : null, 'pool' => $pool[$cid] ?? 0];
  }
  $top = null;
  foreach ($classRows as $c) if ($c['of'] !== null && $c['n'] >= max(5, $n * .05) && (!$top || $c['of'] > $top['of'])) $top = $c;
  // Item-level histogram: up to 10 buckets over the wearers' equipped item levels.
  $hist = null;
  if ($ilvls) {
    $lo = min(array_keys($ilvls)); $hi = max(array_keys($ilvls));
    $w = max(1, (int)ceil(($hi - $lo + 1) / 10));
    $buckets = [];
    for ($b = $lo; $b <= $hi; $b += $w) $buckets[$b] = 0;
    $sum = 0;
    foreach ($ilvls as $lv => $c) { $buckets[$lo + intdiv($lv - $lo, $w) * $w] += $c; $sum += $lv * $c; }
    $hist = ['w' => $w, 'buckets' => $buckets, 'min' => $lo, 'max' => $hi, 'avg' => round($sum / array_sum($ilvls)), 'own' => $itemLevel,
      'above' => $itemLevel !== null ? array_sum(array_filter($ilvls, fn($lv) => $lv > $itemLevel, ARRAY_FILTER_USE_KEY)) : null];
  }
  $names = [];
  $pairs = array_slice($pairs, 0, 8, true);
  if ($pairs) {
    $marks = implode(',', array_fill(0, count($pairs), '?'));
    foreach (Db::all("SELECT item_id, item_json->>'name' n, item_json->'quality'->>'type' q FROM forever_armory_items WHERE item_id IN ($marks)", array_keys($pairs)) as $r)
      $names[(int)$r['item_id']] = [$r['n'], FOREVER_QUALITY[$r['q'] ?? ''] ?? 1];
  }
  $regionNames = ['eu' => 'Europe', 'us' => 'Americas', 'kr' => 'Korea', 'tw' => 'Taiwan'];
  $poolChars = 0;
  foreach (array_keys($factions) as $f) $poolChars += array_sum($wearPool['class'][$f] ?? []);
  return ['players' => $n, 'chars' => $wearPool['chars'], 'pool' => $poolChars, 'classes' => $classRows, 'top' => $top,
    'races' => array_map(null, array_keys($races), array_values($races)), 'factions' => $factions,
    'regions' => array_map(fn($r, $c) => [$regionNames[$r] ?? strtoupper((string)$r), $c], array_keys($regions), array_values($regions)),
    'levels' => array_slice($levels, 0, 3, true), 'hist' => $hist,
    'slots' => array_filter(['Top' => ($slots['TRINKET_1'] ?? 0) + ($slots['FINGER_1'] ?? 0), 'Bottom' => ($slots['TRINKET_2'] ?? 0) + ($slots['FINGER_2'] ?? 0)])
      ?: array_filter(['Main hand' => $slots['MAIN_HAND'] ?? 0, 'Off hand' => $slots['OFF_HAND'] ?? 0]),
    'pairs' => array_map(fn($id, $c) => ['id' => $id, 'name' => $names[$id][0] ?? ('Item ' . $id), 'quality' => $names[$id][1] ?? 1, 'n' => $c], array_keys($pairs), array_values($pairs))];
}

function forever_character_model(string $id): ?array {
  if (!preg_match('/^\d{12}$/', $id)) return null;
  $rows = forever_character_rows($id);
  if (!$rows) return null;
  ['profile' => $p, 'snapshot' => $s] = $rows;
  $region = $p['region'];
  $profile = forever_json($s['profile_json']);
  $cf = FOREVER_CLASS_FILES[(int)$p['class_id']] ?? null;

  $icons = (array)item_cache('item-icons', 'forever') + (array)item_cache('item-icons', 'classic');
  // Blizzard icon file ids for items Wowhead's lists lack (tools/fetch-forever-item-media.py).
  $media = (array)item_cache('item-icons', 'forever-media');
  $gear = [];
  foreach (forever_json($s['equipment_json'])['equipped_items'] ?? [] as $it) {
    $id = (int)($it['item']['id'] ?? 0);
    $lines = [];
    if (!empty($it['armor']['display']['display_string'])) $lines[] = $it['armor']['display']['display_string'];
    foreach ($it['stats'] ?? [] as $st) if (!empty($st['display']['display_string'])) $lines[] = $st['display']['display_string'];
    foreach ($it['spells'] ?? [] as $sp) if (!empty($sp['description'])) $lines[] = $sp['description'];
    $gear[$it['slot']['type'] ?? ''] = [
      'slot' => $it['slot']['name'] ?? '', 'id' => $id, 'name' => $it['name'] ?? ('Item ' . $id),
      'quality' => FOREVER_QUALITY[$it['quality']['type'] ?? ''] ?? 1, 'ilvl' => ($it['level']['value'] ?? 0) > 1 ? (int)$it['level']['value'] : null,
      'type' => trim(($it['inventory_type']['name'] ?? '') . (isset($it['item_subclass']['name']) && $it['item_subclass']['name'] !== 'Miscellaneous' ? ' · ' . $it['item_subclass']['name'] : '')),
      'icon' => $icon = $icons[$id] ?? $icons[(string)$id] ?? null, 'lines' => $lines,
      'iconUrl' => $icon !== null ? '/assets/images/wow/icons/large/' . $icon . '.jpg'
        : (isset($media[(string)$id]) ? 'https://render.worldofwarcraft.com/forever-eu/icons/56/' . $media[(string)$id] . '.jpg' : null),
      'enchants' => array_values(array_filter(array_map(fn($e) => $e['display_string'] ?? null, $it['enchantments'] ?? []))),
    ];
  }
  $ordered = [];
  foreach (FOREVER_GEAR_SLOTS as $slot) if (isset($gear[$slot])) $ordered[] = $gear[$slot];

  // Talents: the active specialization group's three trees.
  $groups = forever_json($s['specializations_json'])['specialization_groups'] ?? [];
  $active = null;
  foreach ($groups as $g) if (!empty($g['is_active'])) $active = $g;
  $active ??= $groups[0] ?? null;
  $trees = [];
  foreach ($active['specializations'] ?? [] as $spec) {
    $talents = [];
    foreach ($spec['talents'] ?? [] as $t)
      $talents[] = ['name' => $t['talent']['name'] ?? ($t['spell_tooltip']['spell']['name'] ?? ''), 'rank' => (int)($t['talent_rank'] ?? 0),
        'desc' => $t['spell_tooltip']['description'] ?? ''];
    $trees[] = ['name' => $spec['specialization_name'] ?? ($spec['specialization']['name'] ?? ''), 'points' => (int)($spec['spent_points'] ?? 0), 'talents' => $talents];
  }
  $mainTree = $trees ? array_reduce($trees, fn($a, $b) => $a === null || $b['points'] > $a['points'] ? $b : $a) : null;

  $prof = forever_json($s['professions_json']);
  $profs = [];
  foreach (['primaries' => 'Primary', 'secondaries' => 'Secondary'] as $key => $kind)
    foreach ($prof[$key] ?? [] as $pr) {
      $tier = $pr['tiers'][0] ?? [];
      $profs[] = ['name' => $pr['profession']['name'] ?? ($tier['tier']['name'] ?? ''), 'kind' => $kind,
        'skill' => (int)($tier['skill_points'] ?? 0), 'max' => (int)($tier['max_skill_points'] ?? 0),
        'recipes' => count($tier['known_recipes'] ?? [])];
    }

  $pvpRaw = forever_json($s['pvp_summary_json']);
  $pvp = ['rank' => (int)($pvpRaw['pvp_rank'] ?? 0), 'hks' => (int)($pvpRaw['honorable_kills'] ?? 0), 'maps' => []];
  foreach ($pvpRaw['pvp_map_statistics'] ?? [] as $m)
    $pvp['maps'][] = ['name' => $m['world_map']['name'] ?? '', 'played' => (int)($m['match_statistics']['played'] ?? 0),
      'won' => (int)($m['match_statistics']['won'] ?? 0), 'lost' => (int)($m['match_statistics']['lost'] ?? 0)];

  $st = forever_json($s['statistics_json']);
  $eff = fn($k) => isset($st[$k]['effective']) ? (int)$st[$k]['effective'] : null;
  $pctOf = fn($k) => isset($st[$k]['value']) ? round((float)$st[$k]['value'], 2) : null;
  $stats = [
    'Base' => array_filter(['Health' => isset($st['health']) ? (int)$st['health'] : null,
      ($st['power_type']['name'] ?? 'Power') => isset($st['power']) ? (int)$st['power'] : null,
      'Strength' => $eff('strength'), 'Agility' => $eff('agility'), 'Stamina' => $eff('stamina'),
      'Intellect' => $eff('intellect'), 'Spirit' => $eff('spirit'), 'Armor' => $eff('armor')], fn($v) => $v !== null),
    'Melee & Ranged' => array_filter(['Attack power' => isset($st['attack_power']) ? (int)$st['attack_power'] : null,
      'Melee crit' => ($v = $pctOf('melee_crit')) !== null ? $v . '%' : null, 'Ranged crit' => ($v = $pctOf('ranged_crit')) !== null ? $v . '%' : null,
      'Dodge' => ($v = $pctOf('dodge')) !== null ? $v . '%' : null, 'Parry' => ($v = $pctOf('parry')) !== null ? $v . '%' : null,
      'Block' => ($v = $pctOf('block')) !== null ? $v . '%' : null], fn($v) => $v !== null),
    'Spell' => array_filter(['Spell power' => isset($st['spell_power']) ? (int)$st['spell_power'] : null,
      'Healing' => isset($st['spell_healing']) ? (int)$st['spell_healing'] : null,
      'Spell crit' => ($v = $pctOf('spell_crit')) !== null ? $v . '%' : null,
      'Mana regen' => isset($st['mana_regen']) ? round((float)$st['mana_regen'], 1) : null], fn($v) => $v !== null),
    'Resistances' => array_filter(['Fire' => $eff('fire_resistance'), 'Nature' => $eff('nature_resistance'), 'Frost' => $eff('frost_resistance'),
      'Shadow' => $eff('shadow_resistance'), 'Arcane' => $eff('arcane_resistance')], fn($v) => $v !== null),
  ];

  $reps = [];
  foreach (forever_json($s['reputations_json'])['reputations'] ?? [] as $r)
    $reps[] = ['name' => $r['faction']['name'] ?? '', 'standing' => $r['standing']['name'] ?? '', 'tier' => (int)($r['standing']['tier'] ?? 0),
      'value' => (int)($r['standing']['value'] ?? 0), 'max' => (int)($r['standing']['max'] ?? 0), 'raw' => (int)($r['standing']['raw'] ?? 0)];
  usort($reps, fn($a, $b) => $b['raw'] <=> $a['raw'] ?: strcmp($a['name'], $b['name']));

  $media = [];
  foreach (forever_json($s['character_media_json'])['assets'] ?? [] as $a) $media[$a['key']] = $a['value'];
  $mounts = array_values(array_filter(array_map(fn($m) => $m['mount']['name'] ?? null, forever_json($s['mounts_json'])['mounts'] ?? [])));
  $titles = array_values(array_filter(array_map(fn($t) => $t['name'] ?? null, forever_json($s['titles_json'])['titles'] ?? [])));
  $pets = array_map(fn($pt) => ['name' => $pt['name'] ?? '', 'level' => $pt['level'] ?? null, 'creature' => $pt['creature']['name'] ?? '',
    'active' => !empty($pt['is_active'])], forever_json($s['hunter_pets_json'])['hunter_pets'] ?? []);

  // The census guild page, when the census has seen this guild in the same region, realm type and faction.
  $guildUrl = null;
  if ($p['guild_name'] && ($type = FOREVER_RULESET_TYPES[$p['ruleset_name'] ?? ''] ?? null) && in_array($p['faction'], ['Alliance', 'Horde'], true)) {
    $gid = guild_hash_id('forever', "forever:$region:$type:{$p['faction']}", $p['guild_name']);
    try {
      if (Db::first('SELECT 1 x FROM census_guilds WHERE source_game=? AND id=? LIMIT 1', ['forever', $gid])) $guildUrl = guild_path('forever', $gid);
    } catch (PDOException $e) {
      if (!in_array($e->getCode(), ['42P01', '42703'], true)) throw $e;
    }
  }

  $ilvls = array_filter(array_map(fn($g) => $g['ilvl'], array_filter($ordered, fn($g) => !in_array($g['slot'], ['Shirt', 'Tabard'], true))));
  return [
    'source' => 'forever', 'id' => $p['public_id'], 'region' => $region, 'slug' => $p['slug'], 'name' => $p['full_name'], 'first' => $p['name'], 'level' => $p['level'] !== null ? (int)$p['level'] : null,
    'race' => $p['race_name'], 'class' => $p['class_name'], 'cf' => $cf, 'faction' => $p['faction'], 'gender' => $p['gender'],
    'guild' => $p['guild_name'], 'guildUrl' => $guildUrl, 'ruleset' => FOREVER_RULESET_TYPES[$p['ruleset_name'] ?? ''] ?? $p['ruleset_name'],
    'ilvl' => $p['equipped_item_level'] !== null ? (int)$p['equipped_item_level'] : ($ilvls ? (int)round(array_sum($ilvls) / count($ilvls)) : null),
    'achievementPoints' => (int)($p['achievement_points'] ?? 0), 'achievements' => count(forever_json($s['achievements_json'])['achievements'] ?? []),
    'lastLogin' => $p['last_login_at'] ? strtotime((string)$p['last_login_at']) : null, 'fetched' => strtotime((string)$s['snapshot_at']),
    'title' => $profile['active_title']['display_string'] ?? null,
    'render' => $media['main-raw'] ?? null, 'avatar' => $media['avatar'] ?? null,
    'gear' => $ordered, 'trees' => $trees, 'build' => implode(' / ', array_map(fn($t) => $t['points'], $trees)), 'mainTree' => $mainTree['name'] ?? null,
    'professions' => $profs, 'pvp' => $pvp, 'stats' => array_filter(array_map(fn($g) => array_filter($g, fn($v) => $v !== 0 && $v !== 0.0 && $v !== '0%'), $stats)), 'reputations' => $reps,
    'mounts' => $mounts, 'titles' => $titles, 'pets' => $pets,
  ];
}

function forever_character_description(array $c): string {
  $bits = array_filter([$c['level'] ? 'Level ' . $c['level'] : null, $c['race'], $c['class']]);
  $d = $c['name'] . ' is a ' . implode(' ', $bits) . ' on WoW: Forever (' . strtoupper($c['region']) . ' ' . $c['ruleset'] . ')';
  if ($c['guild']) $d .= ' in <' . $c['guild'] . '>';
  return $d . '. Gear, talents, professions and PvP from the Battle.net Armory.';
}

/** The plain page (the current and other skins). The 2008 skin draws its own. */
function forever_character_html(array $c): string {
  $title = $c['name'] . ' – ' . implode(' ', array_filter([$c['level'] ? 'Level ' . $c['level'] : null, $c['race'], $c['class']])) . ' – WoW: Forever';
  $gear = '';
  foreach ($c['gear'] as $g)
    $gear .= '<tr><td>' . esc($g['slot']) . '</td><td><a href="' . esc(forever_item_path($g['id'])) . '">' . esc($g['name']) . '</a>' .
      ($g['enchants'] ? '<br><small>' . esc(implode('; ', array_map('wow_text', $g['enchants']))) . '</small>' : '') . '</td><td>' . esc($g['ilvl'] ?? '') . '</td></tr>';
  $trees = '';
  foreach ($c['trees'] as $t)
    $trees .= '<li>' . esc($t['name']) . ': ' . esc($t['points']) . ' points' . ($t['talents'] ? ' (' . esc(implode(', ', array_map(fn($x) => $x['name'] . ' ' . $x['rank'], $t['talents']))) . ')' : '') . '</li>';
  $profs = '';
  foreach ($c['professions'] as $p) $profs .= '<li>' . esc($p['name']) . ' ' . esc($p['skill']) . '/' . esc($p['max']) . '</li>';
  return localize_content('<!doctype html><html lang="en"><head><meta charset="utf-8">' .
    '<meta name="viewport" content="width=device-width,initial-scale=1">' .
    seo_head($title . ' – WoWCensus', forever_character_description($c), SITE_ORIGIN . forever_character_path($c['id'])) .
    '<link rel="stylesheet" href="/' . stylesheet()['name'] . '"></head><body><main class="wrap">' .
    '<h1 class="iname">' . esc($c['name']) . '</h1><p>' . esc(forever_character_description($c)) . '</p>' .
    '<h2>Gear</h2><table><thead><tr><th>Slot</th><th>Item</th><th>Item level</th></tr></thead><tbody>' . $gear . '</tbody></table>' .
    '<h2>Talents ' . esc($c['build']) . '</h2><ul>' . $trees . '</ul>' .
    '<h2>Professions</h2><ul>' . $profs . '</ul>' .
    '<h2>PvP</h2><p>' . esc(number_format($c['pvp']['hks'])) . ' honorable kills</p>' .
    '</main></body></html>' . "\n");
}
