<?php
// WoW: Forever professions: which auction-house items belong to each trade
// (the materials it uses or gathers, the goods it crafts, the recipes that
// teach it) and what is listed for them right now.
//
// Crafted goods come from the scans' own crafter field. Materials are picked by
// auction category plus a few named reagents. Recipes are sorted by their name
// prefix (Plans:, Formula:, ...); "Pattern:" and "Recipe:" are shared by two
// trades each, so those go to the trade that crafts the taught item, or by its
// wording when the item itself has not been seen.

declare(strict_types=1);

const PROFESSION_SOURCE = 'forever';

const PROFESSIONS = [
  'alchemy' => ['name' => 'Alchemy', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'trade_alchemy', 'crafter' => 'Alchemy',
    'blurb' => 'Brews potions, elixirs and transmutes from herbs gathered in the wild.',
    'cats' => ['Herbs'], 'names' => '/^(Empty|Leaded|Crystal|Imbued) Vial$/'],
  'blacksmithing' => ['name' => 'Blacksmithing', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_hammer_20', 'crafter' => 'Blacksmithing',
    'blurb' => 'Hammers bars and stone into mail, plate, weapons and sharpening stones.',
    'cats' => ['Ore & Bars'], 'names' => '/(Flux|^Elemental (Earth|Fire))$/'],
  'enchanting' => ['name' => 'Enchanting', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_enchant_dustarcane', 'crafter' => 'Enchanting',
    'blurb' => 'Disenchants magic gear into dust and essences, then binds them onto armor and weapons.',
    'cats' => ['Enchanting Mats'], 'names' => '/^(Simple Wood|Star Wood)$/'],
  'engineering' => ['name' => 'Engineering', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'trade_engineering', 'crafter' => 'Engineering',
    'blurb' => 'Builds bombs, scopes, gadgets and goggles out of metal parts and blasting powder.',
    'cats' => ['Engineering Supplies', 'Ore & Bars'], 'names' => null],
  'leatherworking' => ['name' => 'Leatherworking', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_misc_armorkit_17', 'crafter' => 'Leatherworking',
    'blurb' => 'Cures hides into leather and mail armor, armor kits and bags.',
    'cats' => ['Leather & Hides'], 'names' => '/(Thread|Dye|^Salt)$/'],
  'tailoring' => ['name' => 'Tailoring', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_fabric_silk_02', 'crafter' => 'Tailoring',
    'blurb' => 'Weaves cloth dropped by humanoids into robes, cloth armor, shirts and bags.',
    'cats' => ['Cloth'], 'names' => '/(Dye|^Bleach)$/'],
  'herbalism' => ['name' => 'Herbalism', 'kind' => 'primary', 'role' => 'Gathering', 'icon' => 'inv_misc_flower_02', 'crafter' => null,
    'blurb' => 'Picks herbs from the world for alchemists and scribes.',
    'cats' => ['Herbs'], 'names' => null],
  'mining' => ['name' => 'Mining', 'kind' => 'primary', 'role' => 'Gathering', 'icon' => 'inv_pick_02', 'crafter' => 'Mining',
    'blurb' => 'Digs ore and gems from mineral veins and smelts ore into bars.',
    'cats' => ['Ore & Bars'], 'names' => '/^(Aquamarine|Jade|Malachite|Moss Agate|Tigerseye|Shadowgem|Lesser Moonstone|Citrine|Star Ruby|Azerothian Diamond|Blue Sapphire|Large Opal|Huge Emerald|Arcane Crystal|Elemental Earth)$/'],
  'skinning' => ['name' => 'Skinning', 'kind' => 'primary', 'role' => 'Gathering', 'icon' => 'inv_misc_pelt_wolf_01', 'crafter' => null,
    'blurb' => 'Strips leather, hides and scales from slain beasts.',
    'cats' => ['Leather & Hides'], 'names' => null],
  'cooking' => ['name' => 'Cooking', 'kind' => 'secondary', 'role' => 'Secondary', 'icon' => 'inv_misc_food_14', 'crafter' => 'Cooking',
    'blurb' => 'Turns meat, fish and spices into food that restores health and grants buffs.',
    'cats' => ['Cooking Ingredients'], 'names' => '/(Spices|^Simple Flour|^Small Egg)$/'],
  'first-aid' => ['name' => 'First Aid', 'kind' => 'secondary', 'role' => 'Secondary', 'icon' => 'spell_holy_sealofsacrifice', 'crafter' => 'First Aid',
    'blurb' => 'Sews cloth into bandages and makes anti-venoms.',
    'cats' => [], 'names' => '/^(Linen Cloth|Wool Cloth|Silk Cloth|Mageweave Cloth|Runecloth|Felcloth|Small Venom Sac|Large Venom Sac)$/'],
  'fishing' => ['name' => 'Fishing', 'kind' => 'secondary', 'role' => 'Secondary', 'icon' => 'trade_fishing', 'crafter' => null,
    'blurb' => 'Reels in fish for cooks and alchemists, plus the odd clam and trophy catch.',
    'cats' => [], 'names' => '/^(Raw .+|Oily Blackmouth|Firefin Snapper|Stonescale Eel|Whimsyfin|Deviate Fish|Sickly Looking Fish|\d+ Pound .+)$/'],
];

// Retail trades use the same market/census presentation, but not the retired
// First Aid trade or Forever's classic-only material rules.
const RETAIL_PROFESSIONS = [
  'alchemy' => ['name' => 'Alchemy', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'trade_alchemy', 'crafter' => 'Alchemy', 'blurb' => 'Creates potions, phials, cauldrons and transmuted materials.', 'cats' => ['Herbs'], 'names' => '/(Vial|Potion|Phial|Cauldron)/i'],
  'blacksmithing' => ['name' => 'Blacksmithing', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_hammer_20', 'crafter' => 'Blacksmithing', 'blurb' => 'Forges plate armor, weapons, tools and alloys.', 'cats' => ['Ore & Bars', 'Metal & Stone'], 'names' => '/(Flux|Alloy|Whetstone)/i'],
  'enchanting' => ['name' => 'Enchanting', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_enchant_dustarcane', 'crafter' => 'Enchanting', 'blurb' => 'Turns magical materials into equipment enchantments and finishing reagents.', 'cats' => ['Enchanting Mats', 'Enchanting'], 'names' => '/(Dust|Shard|Crystal|Enchant)/i'],
  'engineering' => ['name' => 'Engineering', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'trade_engineering', 'crafter' => 'Engineering', 'blurb' => 'Builds devices, scopes, explosives, toys and profession equipment.', 'cats' => ['Engineering Supplies'], 'names' => '/(Gear|Bolt|Widget|Blasting|Scope)/i'],
  'herbalism' => ['name' => 'Herbalism', 'kind' => 'primary', 'role' => 'Gathering', 'icon' => 'inv_misc_flower_02', 'crafter' => null, 'blurb' => 'Gathers herbs used by alchemists and scribes.', 'cats' => ['Herbs'], 'names' => null],
  'inscription' => ['name' => 'Inscription', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => '10prof_table_inscription01', 'crafter' => 'Inscription', 'blurb' => 'Mills herbs and creates inks, missives, contracts and glyphs.', 'cats' => ['Inscription'], 'names' => '/(Pigment|Ink|Missive|Glyph|Contract)/i'],
  'jewelcrafting' => ['name' => 'Jewelcrafting', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_misc_gem_01', 'crafter' => 'Jewelcrafting', 'blurb' => 'Cuts gems and crafts rings, necklaces and profession accessories.', 'cats' => ['Gems'], 'names' => '/(Gem|Setting|Clasp)/i'],
  'leatherworking' => ['name' => 'Leatherworking', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_misc_armorkit_17', 'crafter' => 'Leatherworking', 'blurb' => 'Crafts leather and mail armor, armor kits and profession equipment.', 'cats' => ['Leather & Hides'], 'names' => '/(Hide|Leather|Scale|Armor Kit)/i'],
  'mining' => ['name' => 'Mining', 'kind' => 'primary', 'role' => 'Gathering', 'icon' => 'inv_pick_02', 'crafter' => 'Mining', 'blurb' => 'Gathers ore, stone and gems from mineral deposits.', 'cats' => ['Ore & Bars', 'Metal & Stone'], 'names' => '/(Ore|Stone)/i'],
  'skinning' => ['name' => 'Skinning', 'kind' => 'primary', 'role' => 'Gathering', 'icon' => 'inv_misc_pelt_wolf_01', 'crafter' => null, 'blurb' => 'Collects leather, hides and scales from beasts.', 'cats' => ['Leather & Hides'], 'names' => '/(Hide|Leather|Scale)/i'],
  'tailoring' => ['name' => 'Tailoring', 'kind' => 'primary', 'role' => 'Crafting', 'icon' => 'inv_fabric_silk_02', 'crafter' => 'Tailoring', 'blurb' => 'Sews cloth armor, bags, bolts and profession equipment.', 'cats' => ['Cloth'], 'names' => '/(Cloth|Bolt|Thread)/i'],
  'cooking' => ['name' => 'Cooking', 'kind' => 'secondary', 'role' => 'Secondary', 'icon' => 'inv_misc_food_14', 'crafter' => 'Cooking', 'blurb' => 'Prepares food and feasts from gathered ingredients.', 'cats' => ['Cooking Ingredients'], 'names' => '/(Meat|Fish|Spice|Feast)/i'],
  'fishing' => ['name' => 'Fishing', 'kind' => 'secondary', 'role' => 'Secondary', 'icon' => 'trade_fishing', 'crafter' => null, 'blurb' => 'Catches fish and other aquatic materials.', 'cats' => ['Fish'], 'names' => '/(Fish|Minnow|Eel)/i'],
];

function profession_catalog(string $source): array {
  if ($source === 'retail') return RETAIL_PROFESSIONS;
  if ($source === 'classic-progression') return PROFESSIONS + ['jewelcrafting' => RETAIL_PROFESSIONS['jewelcrafting']];
  if ($source === 'mop-classic') return RETAIL_PROFESSIONS + ['first-aid' => PROFESSIONS['first-aid']];
  return PROFESSIONS;
}

// Recipe name prefixes that belong to one trade.
const PROFESSION_RECIPE_PREFIX = [
  'Plans' => 'blacksmithing', 'Formula' => 'enchanting', 'Schematic' => 'engineering', 'Manual' => 'first-aid',
  'Expert Cookbook' => 'cooking', 'Expert First Aid' => 'first-aid', 'Expert Fishing' => 'fishing',
];

/** Live profession census from every character's newest stored Forever Armory snapshot. */
function armory_profession_census(): array {
  return published_page_model('forever-armory-professions', function () {
    $fallback = fn() => json_decode(file_get_contents(__DIR__ . '/forever-profession-census.json'), true, 512, JSON_THROW_ON_ERROR);
    try {
      // Armory jobs write independently of the published census import version.
      $through = Db::uncached("SELECT max(snapshot_at) AS latest FROM forever_armory_snapshots WHERE professions_json IS NOT NULL")[0]['latest'] ?? null;
      if ($through === null) return $fallback();
      $profiles = Db::all("WITH latest AS (
          SELECT DISTINCT ON (region,character_id) region,character_id,snapshot_at,professions_json
          FROM forever_armory_snapshots WHERE professions_json IS NOT NULL AND snapshot_at<=? ORDER BY region,character_id,snapshot_at DESC)
        SELECT p.region,p.character_id,p.ruleset_name,p.class_name,p.level,l.snapshot_at
        FROM latest l JOIN forever_armory_profiles p USING(region,character_id)", [$through]);
      $trades = Db::all("WITH latest AS (
          SELECT DISTINCT ON (region,character_id) region,character_id,snapshot_at,professions_json
          FROM forever_armory_snapshots WHERE professions_json IS NOT NULL AND snapshot_at<=? ORDER BY region,character_id,snapshot_at DESC), expanded AS (
          SELECT l.region,l.character_id,x.kind,x.prof
          FROM latest l CROSS JOIN LATERAL (
            SELECT 'primary' kind,j prof FROM jsonb_array_elements(COALESCE(l.professions_json->'primaries','[]'::jsonb)) j
            UNION ALL SELECT 'secondary',j FROM jsonb_array_elements(COALESCE(l.professions_json->'secondaries','[]'::jsonb)) j) x)
        SELECT region,character_id,kind,
          COALESCE(prof->'profession'->>'name',prof->'tiers'->0->'tier'->>'name') name,
          COALESCE((prof->'tiers'->0->>'skill_points')::int,0) skill,
          COALESCE((prof->'tiers'->0->>'max_skill_points')::int,0) max_skill,
          jsonb_array_length(COALESCE(prof->'tiers'->0->'known_recipes','[]'::jsonb)) recipes
        FROM expanded WHERE COALESCE(prof->'profession'->>'name',prof->'tiers'->0->'tier'->>'name') IS NOT NULL", [$through]);
    } catch (PDOException $e) {
      if (in_array($e->getCode(), ['42P01', '42703'], true)) return $fallback();
      throw $e;
    }
    if (!$profiles) return $fallback();
    $meta = []; $regions = []; $rulesets = []; $classTotals = []; $levelTotals = []; $from = null; $to = null;
    foreach ($profiles as $p) {
      $key = $p['region'] . ':' . $p['character_id']; $meta[$key] = $p;
      $regions[strtoupper($p['region'])] = ($regions[strtoupper($p['region'])] ?? 0) + 1;
      $rulesets[$p['ruleset_name'] ?: 'Unknown'] = ($rulesets[$p['ruleset_name'] ?: 'Unknown'] ?? 0) + 1;
      $classTotals[$p['class_name']] = ($classTotals[$p['class_name']] ?? 0) + 1;
      $level = (int)$p['level']; $band = $level < 20 ? '10-19' : ($level < 30 ? '20-29' : ($level < 40 ? '30-39' : ($level < 50 ? '40-49' : '50-60')));
      $levelTotals[$band] = ($levelTotals[$band] ?? 0) + 1;
      $t = strtotime((string)$p['snapshot_at']); $from = $from === null ? $t : min($from, $t); $to = $to === null ? $t : max($to, $t);
    }
    $byChar = []; $stats = ['primary' => [], 'secondary' => []]; $classTrades = []; $levelSkills = [];
    foreach ($trades as $t) {
      $key = $t['region'] . ':' . $t['character_id']; if (!isset($meta[$key])) continue;
      $kind = $t['kind']; $name = $t['name']; $skill = (int)$t['skill']; $max = (int)$t['max_skill'];
      $byChar[$key][$kind][] = $name;
      $stats[$kind][$name] ??= ['skills' => [], 'recipes' => 0, 'maxed' => 0, 'top' => 0];
      $stats[$kind][$name]['skills'][] = $skill; $stats[$kind][$name]['recipes'] += (int)$t['recipes'];
      $stats[$kind][$name]['top'] = max($stats[$kind][$name]['top'], $skill);
      if ($max > 0 && $skill >= $max) $stats[$kind][$name]['maxed']++;
      if ($kind === 'primary') {
        $class = $meta[$key]['class_name']; $classTrades[$class][$name] = ($classTrades[$class][$name] ?? 0) + 1;
        $level = (int)$meta[$key]['level']; $band = $level < 20 ? '10-19' : ($level < 30 ? '20-29' : ($level < 40 ? '30-39' : ($level < 50 ? '40-49' : '50-60')));
        $levelSkills[$band][] = $skill;
      }
    }
    $n = count($profiles); $primaryCounts = ['0' => 0, '1' => 0, '2' => 0]; $combos = [];
    foreach (array_keys($meta) as $key) {
      $p = array_values(array_unique($byChar[$key]['primary'] ?? [])); sort($p, SORT_STRING);
      $primaryCounts[(string)min(2, count($p))]++;
      if ($p) { $combo = implode(' + ', $p); $combos[$combo] = ($combos[$combo] ?? 0) + 1; }
    }
    arsort($combos);
    $summaries = function (array $rows) use ($n): array {
      $out = [];
      foreach ($rows as $name => $s) {
        sort($s['skills']); $count = count($s['skills']);
        $out[] = ['name' => $name, 'count' => $count, 'pct' => round(100 * $count / $n, 1),
          'avg' => round(array_sum($s['skills']) / max(1, $count), 1), 'median' => $s['skills'][(int)floor(($count - 1) / 2)] ?? 0,
          'top' => $s['top'], 'recipes' => round($s['recipes'] / max(1, $count), 1), 'maxed' => round(100 * $s['maxed'] / max(1, $count), 1), 'brackets' => []];
      }
      usort($out, fn($a, $b) => $b['count'] <=> $a['count'] ?: strcmp($a['name'], $b['name']));
      return $out;
    };
    $classes = [];
    foreach ($classTotals as $class => $total) {
      $top = [];
      foreach ($classTrades[$class] ?? [] as $name => $count) $top[] = [$name, round(100 * $count / $total, 1)];
      usort($top, fn($a, $b) => $b[1] <=> $a[1]); $classes[] = ['class' => $class, 'count' => $total, 'top' => $top];
    }
    usort($classes, fn($a, $b) => $b['count'] <=> $a['count']);
    $levels = [];
    foreach (['10-19','20-29','30-39','40-49','50-60'] as $band) if (isset($levelTotals[$band]))
      $levels[] = [$band, $levelTotals[$band], round(array_sum($levelSkills[$band] ?? [0]) / max(1, count($levelSkills[$band] ?? [])), 1)];
    $comboRows = [];
    foreach (array_slice($combos, 0, 10, true) as $name => $count) $comboRows[] = [$name, $count, round(100 * $count / $n, 1)];
    return ['source' => 'forever_armory_snapshots', 'sampled' => $n, 'profiles' => $n, 'notFound' => 0,
      'fetchedFrom' => gmdate('c', $from), 'fetchedTo' => gmdate('c', $to), 'regions' => $regions, 'rulesets' => $rulesets,
      'primaryCounts' => $primaryCounts, 'primaries' => $summaries($stats['primary']), 'secondaries' => $summaries($stats['secondary']),
      'combos' => $comboRows, 'classes' => $classes, 'levels' => $levels,
      'learned' => count($trades), 'recipes' => array_sum(array_map(fn($x) => $x['recipes'], [...$stats['primary'], ...$stats['secondary']])),
      'capped' => array_sum(array_map(fn($x) => $x['maxed'], [...$stats['primary'], ...$stats['secondary']]))];
  });
}

/**
 * An edition's profession census (Retail by default) from each character's newest stored Armory snapshot,
 * aggregated in PostgreSQL from the typed tables tools/armory-professions-pg.sql keeps (never professions_json).
 */
function retail_armory_profession_census(string $source = 'retail'): array {
  return published_page_model('armory-professions:' . $source, function () use ($source) {
    $game = "'" . preg_replace('/[^a-z-]/', '', $source) . "'";
    $chars = "character_armory_profession_chars c JOIN character_armory_profiles p
      ON p.source_game = c.source_game AND p.region = c.region AND p.character_id = c.character_id
      WHERE c.source_game = $game";
    $trades = "character_armory_professions t JOIN character_armory_profession_chars c
      ON c.source_game = t.source_game AND c.region = t.region AND c.character_id = t.character_id
      JOIN character_armory_profiles p ON p.source_game = c.source_game AND p.region = c.region AND p.character_id = c.character_id
      WHERE t.source_game = $game";
    try {
      $totals = Db::all("SELECT count(*) n, min(c.snapshot_at) from_at, max(c.snapshot_at) to_at FROM $chars")[0];
      $regionRows = Db::all("SELECT upper(c.region) region, count(*) n FROM $chars GROUP BY 1 ORDER BY 2 DESC, 1");
      $classRows = Db::all("SELECT COALESCE(p.class_name, '') class_name, count(*) n FROM $chars GROUP BY 1 ORDER BY 2 DESC, 1");
      $tradeRows = Db::all("SELECT t.kind, t.profession, count(*) n, sum(t.skill) skill_sum,
          percentile_disc(0.5) WITHIN GROUP (ORDER BY t.skill) median, max(t.skill) top, sum(t.known_recipes) recipes,
          count(*) FILTER (WHERE t.max_skill > 0 AND t.skill >= t.max_skill) maxed
        FROM $trades GROUP BY t.kind, t.profession ORDER BY 3 DESC, 2");
      $primaryRows = Db::all("SELECT least(k, 2) k, count(*) n FROM (
          SELECT c.character_id, (SELECT count(*) FROM character_armory_professions t
            WHERE t.source_game = c.source_game AND t.region = c.region AND t.character_id = c.character_id AND t.kind = 'primary') k
          FROM $chars) x GROUP BY 1");
      $comboRows = Db::all("SELECT combo, count(*) n FROM (
          SELECT string_agg(t.profession, ' + ' ORDER BY t.profession COLLATE \"C\") combo
          FROM $trades AND t.kind = 'primary' GROUP BY t.region, t.character_id) x
        GROUP BY combo ORDER BY 2 DESC, 1 LIMIT 10");
      $classTradeRows = Db::all("SELECT COALESCE(p.class_name, '') class_name, t.profession, count(*) n
        FROM $trades AND t.kind = 'primary' GROUP BY 1, 2 ORDER BY 1, 3 DESC, 2");
    } catch (PDOException $e) {
      if (!in_array($e->getCode(), ['42P01', '42703'], true)) throw $e;
      $totals = ['n' => 0, 'from_at' => null, 'to_at' => null];
      $regionRows = $classRows = $tradeRows = $primaryRows = $comboRows = $classTradeRows = [];
    }
    $n = (int)$totals['n']; $pct = fn($count, $of) => $of ? round(100 * $count / $of, 1) : 0;
    $regions = []; foreach ($regionRows as $r) $regions[$r['region']] = (int)$r['n'];
    $primaryCounts = ['0' => 0, '1' => 0, '2' => 0]; foreach ($primaryRows as $r) $primaryCounts[(string)$r['k']] = (int)$r['n'];
    $stats = ['primary' => [], 'secondary' => []]; $learned = 0; $recipes = 0; $capped = 0;
    foreach ($tradeRows as $r) {
      $count = (int)$r['n']; $learned += $count; $recipes += (int)$r['recipes']; $capped += (int)$r['maxed'];
      $stats[$r['kind']][] = ['name' => $r['profession'], 'count' => $count, 'pct' => $pct($count, $n),
        'avg' => round($r['skill_sum'] / max(1, $count), 1), 'median' => (int)$r['median'], 'top' => (int)$r['top'],
        'recipes' => round($r['recipes'] / max(1, $count), 1), 'maxed' => $pct((int)$r['maxed'], $count), 'brackets' => []];
    }
    $combos = []; foreach ($comboRows as $r) $combos[] = [$r['combo'], (int)$r['n'], $pct((int)$r['n'], $n)];
    $classTotals = []; foreach ($classRows as $r) $classTotals[$r['class_name']] = (int)$r['n'];
    $classTop = []; foreach ($classTradeRows as $r) $classTop[$r['class_name']][] = [$r['profession'], $pct((int)$r['n'], $classTotals[$r['class_name']] ?? 0)];
    $classes = []; foreach ($classTotals as $class => $total) $classes[] = ['class' => $class, 'count' => $total, 'top' => $classTop[$class] ?? []];
    $at = fn($v) => $v === null ? null : gmdate('c', strtotime((string)$v));
    return ['source' => 'character_armory_professions', 'sampled' => $n, 'profiles' => $n, 'notFound' => 0,
      'fetchedFrom' => $at($totals['from_at']), 'fetchedTo' => $at($totals['to_at']), 'regions' => $regions, 'rulesets' => [],
      'primaryCounts' => $primaryCounts, 'primaries' => $stats['primary'], 'secondaries' => $stats['secondary'],
      'combos' => $combos, 'classes' => $classes, 'levels' => [], 'learned' => $learned, 'recipes' => $recipes, 'capped' => $capped];
  });
}

/** The trade a recipe teaches, or null. $craftedBy maps a crafted item's name to its trade slug. */
function profession_for_recipe(string $name, array $craftedBy): ?string {
  foreach (PROFESSION_RECIPE_PREFIX as $prefix => $slug) if (str_starts_with($name, $prefix)) return $slug;
  if (!preg_match('/^(Pattern|Recipe): (.+)$/', $name, $m)) return null;
  [$prefix, $taught] = [$m[1], $m[2]];
  $pair = $prefix === 'Pattern' ? ['tailoring', 'leatherworking'] : ['alchemy', 'cooking'];
  if (in_array($craftedBy[$taught] ?? null, $pair, true)) return $craftedBy[$taught];
  if ($prefix === 'Pattern')
    return preg_match('/Leather|Scorpid|Whelp|Suede|Hide|Armor Kit|Mail|Kilt|Barbaric|Voodoo|Overalls|Deviate|Chimeric|Dusky|Raptor|Harness|Murloc|Bandit|Living|Wildthorn|Swift Boots|Herbalist|Pilferer|Heavy Earthen|Shadowskin|Guardian|Gem-studded|Hillman|Moonglow|Ball|Quiver|Ammo Pouch/', $taught)
      ? 'leatherworking' : 'tailoring';
  return preg_match('/Potion|Elixir|Flask|Transmute|Philosopher|Gift of Arthas|Draught|Rocket Fuel|Oil\b|Elemental/', $taught) ? 'alchemy' : 'cooking';
}

/** Which lists of which trades an item appears in: [[slug, 'mats'|'crafted'|'recipes'], ...]. */
function profession_roles(array $it, ?string $crafter, array $craftedBy): array {
  $out = [];
  $name = (string)$it['name'];
  if (($it['cat'] ?? '') === 'Recipes') {
    if (($slug = profession_for_recipe($name, $craftedBy)) !== null) $out[] = [$slug, 'recipes'];
    return $out;
  }
  foreach (PROFESSIONS as $slug => $p) {
    if ($crafter !== null && $p['crafter'] === $crafter) $out[] = [$slug, 'crafted'];
    elseif (in_array($it['cat'] ?? '', $p['cats'], true) || ($p['names'] !== null && preg_match($p['names'], $name))) $out[] = [$slug, 'mats'];
  }
  return $out;
}

/** Source-aware profession membership for AH and item pages. */
function edition_profession_roles(string $source, array $it, ?string $crafter = null, array $craftedBy = []): array {
  if ($source === PROFESSION_SOURCE) return profession_roles($it, $crafter, $craftedBy);
  $out = []; $name = (string)($it['name'] ?? ''); $cat = (string)($it['cat'] ?? '');
  foreach (profession_catalog($source) as $slug => $p) {
    $role = null;
    if ($crafter !== null && strcasecmp((string)$p['crafter'], $crafter) === 0) $role = 'crafted';
    elseif (in_array($cat, $p['cats'], true) || ($p['names'] !== null && preg_match($p['names'], $name)))
      $role = $p['role'] === 'Gathering' ? 'mats' : (preg_match('/^(Recipe|Pattern|Plans|Formula|Schematic):/i', $name) ? 'recipes' : 'mats');
    if ($role !== null) $out[] = [$slug, $role];
  }
  return $out;
}

/**
 * Retail's auction views as model_auctionhouse() picks them (the newest market as "all", then each connected
 * realm's newest market), but each view carries a 'load' closure for its snapshot instead of its items,
 * and its row count for choosing the widest market.
 */
function retail_market_view_list(): array {
  $markets = [];
  foreach (api_games() as $g) {
    if ($g['sourceGame'] !== 'retail' || !$g['realm'] || !$g['hasItems']) continue;
    $realm = retail_auction_group_label(preg_replace('/^realm:/', '', canonical_game($g['game'])));
    if (isset($markets[$realm]) && strcmp((string)$markets[$realm]['updatedAt'], (string)$g['updatedAt']) >= 0) continue;
    $markets[$realm] = ['realm' => $realm, 'game' => $g['game'], 'updatedAt' => $g['updatedAt']];
  }
  $counts = api_item_counts(array_column($markets, 'game'));
  foreach ($markets as &$market) $market['count'] = $counts[$market['game']] ?? 0;
  unset($market);
  $markets = array_values($markets);
  $realms = array_values(array_unique(array_map(fn($m) => $m['realm'], $markets)));
  sort($realms, SORT_STRING);
  $load = function (array $selected): array {
    static $names = null, $savedNames = [];
    $names ??= item_cache('item-names', EDITIONS['retail']['branch']);
    $snaps = [];
    // api_items()' rows, read past the APCu query cache: the built model is cached whole, and 188 markets of
    // rows (~1.7 MB each) overflowed the 192 MB APCu, which then wipes every entry.
    foreach ($selected as $m)
      $snaps[] = ['columns' => ITEM_COLUMNS, 'items' => array_map(fn($r) => [$r['id'], $r['name'], $r['slug'], $r['mv'], $r['asp'], $r['q'], $r['pq'], $r['sc'], $r['tc'], $r['cat'], $r['src'], $r['crafter']],
        Db::uncached('SELECT id,name,slug,mv,asp,q,pq,sc,tc,cat,src,crafter FROM items WHERE game=? ORDER BY q DESC NULLS LAST, seq', [$m['game']]))];
    $items = merge_items($snaps);
    unset($snaps);
    // A saved scan's name for the items the name cache lacks, looked up only for those ids (reading every
    // Retail scan row for names took about a minute).
    $missing = [];
    foreach ($items as $item)
      if (preg_match('/^item:\d+$/', (string)$item['name']) && !($names[$item['id']] ?? null) && !array_key_exists($item['id'], $savedNames)) $missing[$item['id']] = true;
    foreach (array_chunk(array_keys($missing), 1000) as $ids) {
      foreach ($ids as $id) $savedNames[$id] = null;
      foreach (Db::uncached("SELECT DISTINCT ON (item_id) item_id, name FROM local_auction_snapshots
          WHERE source_game=? AND item_id = ANY(?::int[]) AND name!='' AND name NOT ILIKE 'item:%' ORDER BY item_id, game COLLATE \"C\", captured_at DESC",
          ['retail', '{' . implode(',', $ids) . '}']) as $row)
        $savedNames[$row['item_id']] = $row['name'];
    }
    foreach ($items as &$item)
      if (preg_match('/^item:\d+$/', (string)$item['name'])) $item['name'] = ($names[$item['id']] ?? null) ?: (($savedNames[$item['id']] ?? null) ?: $item['name']);
    unset($item);
    $updated = array_values(array_filter(array_map(fn($m) => $m['updatedAt'], $selected)));
    sort($updated, SORT_STRING);
    return ['items' => $items, 'updatedAt' => $updated ? end($updated) : null];
  };
  $view = function (string $key, array $from) use ($load): array {
    // Retail is a factionless market: of several captures only the newest counts.
    if (count($from) > 1) {
      $latest = $from[0];
      foreach (array_slice($from, 1) as $m) if (strcmp((string)($m['updatedAt'] ?? ''), (string)($latest['updatedAt'] ?? '')) > 0) $latest = $m;
      $from = [$latest];
    }
    return ['realm' => $key, 'faction' => 'all', 'count' => array_sum(array_map(fn($m) => $m['count'], $from)),
      'load' => fn() => $load($from)];
  };
  $views = [$view('all', $markets)];
  foreach ($realms as $r) $views[] = $view($r, array_values(array_filter($markets, fn($m) => preg_replace('/-(Alliance|Horde)$/', '', $m['realm']) === $r)));
  return ['views' => $views, 'games' => array_map(fn($m) => $m['game'], $markets), 'dims' => ['realm' => array_merge([['key' => 'all', 'label' => 'Latest connected realm']],
    array_map(fn($r) => ['key' => $r, 'label' => $r], $realms)), 'faction' => [['key' => 'all', 'label' => 'Cross-faction']]]];
}

/** Retail items' crafter field from the chosen realm markets, read in their order with the last one winning, as edition_snaps() reads them. */
function retail_market_crafters(array $games): array {
  if (!$games) return [];
  $byGame = [];
  foreach (array_chunk($games, 500) as $chunk)
    foreach (Db::all('SELECT game, id, crafter FROM items WHERE game IN (' . implode(',', array_fill(0, count($chunk), '?')) . ")
        AND crafter IS NOT NULL AND crafter <> '' ORDER BY game, q DESC NULLS LAST, seq", $chunk) as $r) $byGame[$r['game']][] = $r;
  $out = [];
  foreach ($games as $g) foreach ($byGame[$g] ?? [] as $r) $out[$r['id']] = $r['crafter'];
  return $out;
}

/**
 * Every view's listings per trade: views[] = {realm, faction, scanned, professions: {slug: {mats, crafted, recipes, units, value, items}}}.
 * Rows are [name, id, icon, qty, unit copper, listed value copper, change].
 */
function professions_page_model(string $source = PROFESSION_SOURCE): array {
  return published_page_model('professions:' . $source, fn() => professions_model_shared($source));
}

/**
 * The professions model is the same for the index and every trade page, and a cold build reads every realm market
 * (a minute or more on live), so it is kept in APCu. Past an hour or a data version change the kept copy is still
 * served while one worker rebuilds it after its response is sent; only an empty cache builds in the request
 * (one worker builds, the others wait for it).
 */
function professions_model_shared(string $source): array {
  $apcu = getenv('ML_APCU_CACHE') === '1' && function_exists('apcu_enabled') && apcu_enabled();
  if (!$apcu) return professions_model_build($source);
  $key = 'ml:professions-model:v1:' . $source;
  $version = Db::publishedVersion() ?? 'live';
  $store = function () use ($key, $version, $source): array {
    try {
      $model = professions_model_build($source);
      apcu_store($key, ['version' => $version, 'at' => time(), 'model' => $model], 7 * 86400);
      return $model;
    } finally {
      apcu_delete($key . ':lock');
    }
  };
  $hit = apcu_fetch($key, $ok);
  if ($ok && is_array($hit)) {
    if (($hit['version'] ?? null) !== $version || time() - (int)($hit['at'] ?? 0) > 3600) {
      if (function_exists('fastcgi_finish_request') && apcu_add($key . ':lock', 1, 900))
        register_shutdown_function(function () use ($store) {
          fastcgi_finish_request();
          ignore_user_abort(true);
          set_time_limit(0);
          $store();
        });
    }
    return $hit['model'];
  }
  if (!apcu_add($key . ':lock', 1, 900)) {
    for ($i = 0; $i < 360; $i++) {
      usleep(500000);
      $hit = apcu_fetch($key, $ok);
      if ($ok && is_array($hit)) return $hit['model'];
      if (!apcu_exists($key . ':lock')) break;
    }
    apcu_add($key . ':lock', 1, 900);
  }
  return $store();
}

function professions_model_build(string $source): array {
  return (function () use ($source) {
    $catalog = profession_catalog($source);
    // Retail has hundreds of connected-realm markets: each view's items are loaded when its lists are built and
    // released after, as every market held at once ran past the 512 MB web worker.
    $retail = $source === 'retail';
    $model = $retail ? retail_market_view_list() : model_auctionhouse($source);
    $snapshotOf = fn(array $v): array => $v['snapshot'] ?? ($v['load'])();
    // The crafter field rides on the realm snapshots; merge_items() leaves it out.
    $crafter = [];
    if ($retail) $crafter = retail_market_crafters($model['games']);
    else foreach (edition_snaps($source) as $snap) {
      $iId = array_search('id', $snap['columns'], true); $iCr = array_search('crafter', $snap['columns'], true);
      if ($iCr === false) continue;
      foreach ($snap['items'] as $row) if (($row[$iCr] ?? null) !== null && $row[$iCr] !== '') $crafter[$row[$iId]] = $row[$iCr];
    }
    $slugOf = [];
    foreach ($catalog as $slug => $p) if ($p['crafter'] !== null) $slugOf[$p['crafter']] = $slug;
    $widest = ['items' => []];
    if ($retail) {
      $top = null;
      foreach ($model['views'] as $v) if ($top === null || $v['count'] > $top['count']) $top = $v;
      if ($top !== null) $widest = $snapshotOf($top);
    } else foreach ($model['views'] as $v) if (count($v['snapshot']['items']) > count($widest['items'])) $widest = $v['snapshot'];
    $craftedBy = [];
    foreach ($widest['items'] as $it) if (isset($crafter[$it['id']], $slugOf[$crafter[$it['id']]])) $craftedBy[(string)$it['name']] = $slugOf[$crafter[$it['id']]];
    $joke = joke_price_threshold($widest['items']);
    $branch = EDITIONS[$source]['branch'];
    $icons = (array)item_cache('item-icons', $branch) + (array)item_cache('item-icons', 'classic');

    $views = []; $roleMemo = [];
    if ($retail) unset($widest);
    foreach ($model['views'] as $v) {
      $s = $snapshotOf($v);
      $lists = [];
      foreach ($catalog as $slug => $_) $lists[$slug] = ['mats' => [], 'crafted' => [], 'recipes' => []];
      foreach ($s['items'] as $it) {
        if (($it['q'] ?: 0) <= 0 || ($it['asp'] ?: 0) > $joke || preg_match('/^item:\d+$/', (string)$it['name'])) continue;
        // The same item turns up in most realm markets; its trades depend only on its id, name and category.
        $roleKey = $it['id'] . "\0" . $it['name'] . "\0" . ($it['cat'] ?? '');
        $roles = $roleMemo[$roleKey] ??= edition_profession_roles($source, $it, $crafter[$it['id']] ?? null, $craftedBy);
        if (!$roles) continue;
        $change = $it['pq'] === null ? null : ($it['pq'] === 0 ? 'NEW' : (int)js_round(($it['q'] - $it['pq']) / $it['pq'] * 100));
        $row = [(string)$it['name'], $it['id'], $icons[$it['id']] ?? null, (int)$it['q'], (int)js_round($it['asp'] ?: 0), (int)($it['mv'] ?: 0), $change];
        foreach ($roles as [$slug, $role]) $lists[$slug][$role][] = $row;
      }
      $profs = [];
      foreach ($lists as $slug => $roles) {
        $units = 0; $value = 0; $items = 0;
        foreach ($roles as $role => $rows) {
          usort($rows, fn($a, $b) => $b[3] <=> $a[3] ?: strcmp($a[0], $b[0]));
          foreach ($rows as $r) { $units += $r[3]; $value += $r[5]; }
          $items += count($rows);
          $roles[$role] = array_slice($rows, 0, 60);
          $roles[$role . 'Count'] = count($rows);
        }
        $profs[$slug] = $roles + ['units' => $units, 'value' => $value, 'items' => $items];
      }
      $views[] = ['realm' => $v['realm'], 'faction' => $v['faction'], 'scanned' => $s['updatedAt'] ? substr((string)$s['updatedAt'], 0, 10) : null,
        'empty' => !$s['items'], 'professions' => $profs];
      unset($s, $lists);
    }
    // Forever has its own Armory tables; every other edition shows its Armory profession census once it has one.
    $armory = $source === PROFESSION_SOURCE ? armory_profession_census() : retail_armory_profession_census($source);
    if ($source !== 'retail' && $source !== PROFESSION_SOURCE && !$armory['sampled']) $armory = null;
    return ['source' => $source, 'views' => $views, 'dims' => $model['dims'], 'armory' => $armory];
  })();
}

function profession_path(?string $slug = null, string $source = PROFESSION_SOURCE): string {
  return edition_path($source) . 'professions' . ($slug !== null ? '/' . $slug : '');
}

/**
 * The plain page every skin starts from (the 2008 skin rebuilds it from the model).
 * $slug null is the list of trades.
 */
function professions_html(?string $slug, string $stylesheet, string $source = PROFESSION_SOURCE): string {
  $model = professions_page_model($source); $catalog = profession_catalog($source);
  $all = $model['views'][0] ?? ['professions' => []];
  $label = EDITIONS[$source]['label'];
  $seoLabel = seo_label($label);
  $navigation = edition_nav($source, 'professions');
  if ($slug === null) {
    $title = $seoLabel . ' Professions';
    $desc = $seoLabel . ' professions: auction house supply and asking prices for each trade\'s materials, crafted goods and recipes.';
    $pc = $model['armory']; $pop = '';
    if ($pc) {
      $pop = '<div class="panel census"><div class="ptitle">Armory profession popularity</div><p class="hint" style="margin-top:0">Newest last-logout Armory profile for ' . js_locale($pc['profiles']) . ' sampled characters through ' . esc(substr($pc['fetchedTo'], 0, 10)) . '. This is profile coverage, not a population census.</p><table class="mkttable"><thead><tr><th class="l">Primary profession</th><th class="r">Characters</th><th class="r">Share</th><th class="r">Average skill</th></tr></thead><tbody>';
      foreach ($pc['primaries'] as $p) $pop .= '<tr><td class="l">' . esc($p['name']) . '</td><td class="r">' . js_locale($p['count']) . '</td><td class="r">' . esc($p['pct']) . '%</td><td class="r">' . esc($p['avg']) . '</td></tr>';
      $pop .= '</tbody></table></div>';
    }
    $body = $pop . '<div class="panel census"><div class="ptitle">Profession markets</div><p class="hint" style="margin-top:0">Pick a trade to see what its materials, crafted goods and recipes list for on the auction house.</p><table class="mkttable"><thead><tr><th class="l">Profession</th><th class="r">Items listed</th><th class="r">Units</th><th class="r">Listed value</th></tr></thead><tbody>';
    foreach ($catalog as $s => $p) {
      $d = $all['professions'][$s] ?? ['items' => 0, 'units' => 0, 'value' => 0];
      $body .= '<tr><td class="l"><a href="' . esc(profession_path($s, $source)) . '">' . esc($p['name']) . '</a> <span class="mu">' . esc($p['role']) . '</span></td><td class="r">' . js_locale($d['items']) . '</td><td class="r">' . js_locale($d['units']) . '</td><td class="r">' . esc(big_gold($d['value'])) . '</td></tr>';
    }
    $body .= '</tbody></table></div>';
  } else {
    $p = $catalog[$slug];
    $d = $all['professions'][$slug];
    $title = $seoLabel . ' ' . $p['name'] . ' Auction Prices';
    $desc = $seoLabel . ' ' . $p['name'] . ': auction house supply and asking prices for its materials, crafted goods and recipes.';
    $branch = EDITIONS[$source]['branch'];
    $row = fn($r) => ['id' => $r[1], 'name' => $r[0], 'q' => $r[3], 'asp' => $r[4], 'mv' => $r[5]];
    $cols = [
      ['label' => 'Item', 'left' => true, 'cell' => fn($it) => '<a href="' . esc(armory_item_path($source, $it['id'])) . '">' . esc(item_label($it)) . '</a>'],
      ['label' => 'Qty', 'cell' => fn($it) => js_locale($it['q'])],
      ['label' => 'Unit', 'cell' => fn($it) => esc(money($it['asp']))],
    ];
    $body = '<p class="hint"><a href="' . esc(profession_path(null, $source)) . '">&larr; All professions</a> &middot; ' . esc($p['blurb']) . '</p>';
    foreach (['mats' => $p['role'] === 'Gathering' ? 'Gathered goods' : 'Materials', 'crafted' => 'Crafted goods', 'recipes' => 'Recipes'] as $role => $heading)
      if ($d[$role]) $body .= top_table($heading, js_locale($d[$role . 'Count']) . ' items listed, by quantity.', array_map($row, $d[$role]), $branch, $cols);
  }
  $canonical = SITE_ORIGIN . profession_path($slug, $source);
  $seo = seo_head($title . ' – WoWCensus', $desc, $canonical);
  $heading = page_heading('WoWCensus', $navigation, $title);
  $style = js_template_const('market.mjs', 'MARKET_STYLE');
  $css = esc($stylesheet);
  $census_css = CENSUS_STYLESHEET;
  return <<<HTML
<!doctype html><html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
$seo
<link rel="icon" href="/favicon.ico" sizes="16x16 32x32 48x48 96x96">
<link rel="stylesheet" href="$css">
$census_css<style>
$style
</style>
</head><body>
<div class="crt" aria-hidden="true"></div>
<div class="wrap">
  <header class="ihead">
    <div class="page-heading">$heading{$navigation['games']}</div>
    {$navigation['breadcrumbs']}
  </header>
  <div class="page-controls"></div>
  $body
</div>
</body></html>
HTML;
}

// ---------------------------------------------------------------- item pages

function forever_item_path(int|string $id): string { return edition_path(PROFESSION_SOURCE) . 'item/' . $id; }

/**
 * Who wears each item, from the inspected gear behind the Gear page:
 * id => [name, quality, icon, players, enchanted, slots {slot: n}, classes {classFile: n}, races, factions, levels [min, max, sum, n]],
 * plus '_slots' => {slot: players with that slot filled}. Cached in APCu per data version when available.
 */
function edition_wear_index(string $source): array {
  static $indexes = [];
  if (isset($indexes[$source])) return $indexes[$source];
  $key = 'ml:edition-wear:' . $source . ':' . (Db::publishedVersion() ?? 'live');
  $apcu = getenv('ML_APCU_CACHE') === '1' && function_exists('apcu_enabled') && apcu_enabled();
  if ($apcu) { $hit = apcu_fetch($key, $ok); if ($ok) return $indexes[$source] = $hit; }
  $packed = gear_page_model($source)['packed'];
  $index = ['_slots' => [], '_players' => 0];
  foreach (unpack_gear_records($packed) as $r) {
    $index['_players']++;
    $seen = []; $filled = [];
    foreach ($r['gear'] as $w) {
      [$slot, $i, $ench] = $w;
      $filled[$slot] = true;
      if (isset($seen[$i])) continue;
      $seen[$i] = true;
      [$id, $name, $quality, $icon] = $packed['items'][$i];
      $e = &$index[$id];
      $e ??= [(string)$name, $quality < 0 ? 1 : $quality, $icon ?: null, 0, 0, [], [], [], [], [null, null, 0, 0]];
      $e[3]++;
      if ($ench === 1) $e[4]++;
      $e[5][$slot] = ($e[5][$slot] ?? 0) + 1;
      foreach ([6 => 'classFile', 7 => 'race', 8 => 'faction'] as $k => $f) if (($r[$f] ?? null) !== null) $e[$k][$r[$f]] = ($e[$k][$r[$f]] ?? 0) + 1;
      if (($lv = $r['level'] ?? null) !== null) { $e[9][0] = min($e[9][0] ?? $lv, $lv); $e[9][1] = max($e[9][1] ?? $lv, $lv); $e[9][2] += $lv; $e[9][3]++; }
      unset($e);
    }
    foreach ($filled as $slot => $_) $index['_slots'][$slot] = ($index['_slots'][$slot] ?? 0) + 1;
  }
  if ($apcu) apcu_store($key, $index, 12 * 3600);
  return $indexes[$source] = $index;
}

function forever_wear_index(): array { return edition_wear_index(PROFESSION_SOURCE); }

function forever_item_wearers(int $id): ?array { return edition_item_wearers(PROFESSION_SOURCE, $id); }

/**
 * One item's wearers for its page in any edition, or null when no inspected character wore it. Reads the rows
 * build-item-wearers.php precomputed (two indexed lookups); only while those tables are missing or the census
 * tables are behind does it walk the edition's whole gear model (Retail: ~30 s and 250 MB).
 */
function edition_item_wearers(string $source, int $id): ?array {
  if (census_cache_fresh()) {
    try {
      return item_wearers_stored($source, $id);
    } catch (PDOException $e) {
      // Published before census_item_wearers existed: build it live until build-item-wearers.php runs.
      if (!in_array($e->getCode(), ['42P01', '42703'], true)) throw $e;
    }
  }
  return edition_item_wearers_live($source, $id);
}

/** edition_item_wearers_live()'s answer from census_item_wearers and census_item_wearer_splits. */
function item_wearers_stored(string $source, int $id): ?array {
  $row = Db::uncached('SELECT name, quality, icon, players, inspected, enchanted, slot, slot_share, level_min, level_max, level_avg
    FROM census_item_wearers WHERE source_game = ? AND item_id = ?', [$source, $id])[0] ?? null;
  if ($row === null) return null;
  $out = ['name' => $row['name'], 'quality' => (int)$row['quality'], 'icon' => $row['icon'], 'players' => (int)$row['players'],
    'inspected' => (int)$row['inspected'], 'enchanted' => (float)$row['enchanted'], 'slot' => $row['slot'],
    'slotShare' => $row['slot_share'] === null ? null : (float)$row['slot_share'], 'classes' => [], 'races' => [], 'factions' => [],
    'levels' => $row['level_min'] === null ? null : ['min' => (int)$row['level_min'], 'max' => (int)$row['level_max'], 'avg' => (float)$row['level_avg']]];
  foreach (Db::uncached('SELECT kind, label, color, n FROM census_item_wearer_splits WHERE source_game = ? AND item_id = ? ORDER BY kind, pos',
      [$source, $id]) as $s) {
    if ($s['kind'] === 'class') $out['classes'][] = [$s['label'], $s['color'], (int)$s['n']];
    elseif ($s['kind'] === 'race') $out['races'][] = [$s['label'], (int)$s['n']];
    else $out['factions'][$s['label']] = (int)$s['n'];
  }
  return $out;
}

/** forever_item_wearers() from the inspections themselves. */
function forever_item_wearers_live(int $id): ?array {
  return edition_item_wearers_live(PROFESSION_SOURCE, $id);
}

function edition_item_wearers_live(string $source, int $id): ?array {
  $index = edition_wear_index($source);
  $e = $index[$id] ?? null;
  if ($e === null) return null;
  [$name, $quality, $icon, $players, $ench, $slots, $classes, $races, $factions, $lv] = $e;
  arsort($classes); arsort($races); arsort($factions); arsort($slots);
  $slotNames = [1 => 'Head', 2 => 'Neck', 3 => 'Shoulder', 4 => 'Shirt', 5 => 'Chest', 6 => 'Waist', 7 => 'Legs', 8 => 'Feet', 9 => 'Wrist', 10 => 'Hands',
    11 => 'Ring', 12 => 'Ring', 13 => 'Trinket', 14 => 'Trinket', 15 => 'Back', 16 => 'Main Hand', 17 => 'Off Hand', 18 => 'Ranged', 19 => 'Tabard'];
  $slot = array_key_first($slots);
  // Share of inspected characters with that slot filled who wore this item there.
  $filled = $index['_slots'][$slot] ?? 0;
  if (in_array($slot, [11, 12, 13, 14], true)) $filled = max($index['_slots'][$slot] ?? 0, $index['_slots'][$slot === 11 || $slot === 12 ? 23 - $slot : 27 - $slot] ?? 0);
  return ['name' => $name, 'quality' => $quality, 'icon' => $icon, 'players' => $players, 'inspected' => $index['_players'],
    'enchanted' => $players ? round(100 * $ench / $players) : 0, 'slot' => $slotNames[$slot] ?? 'Gear', 'slotShare' => $filled ? round(100 * $slots[$slot] / $filled, 1) : null,
    'classes' => array_map(fn($cf, $n) => [CLASS_META[$cf][0] ?? $cf, '#' . (CLASS_META[$cf][1] ?? 'c8b898'), $n], array_keys($classes), $classes),
    'races' => array_map(null, array_keys($races), array_values($races)), 'factions' => $factions,
    'levels' => $lv[3] ? ['min' => $lv[0], 'max' => $lv[1], 'avg' => round($lv[2] / $lv[3], 1)] : null];
}

/**
 * One WoW: Forever item's auction history, or null when no Forever scan has seen it.
 * scans[] = [realm key, faction, captured_at unix, qty, lowest cu, median cu, average cu], oldest first.
 */
function forever_item_model(int $id): ?array {
  // The plain page and the 2008 skin both ask for it in one request.
  static $memo = [];
  if (array_key_exists($id, $memo)) return $memo[$id];
  return $memo[$id] = forever_item_model_build($id);
}

function forever_item_model_build(int $id): ?array {
  $rows = Db::all("SELECT game, captured_at, name, category, crafter, quantity, lowest, median, weighted_average
    FROM local_auction_snapshots WHERE source_game=? AND item_id=? ORDER BY captured_at, game", [PROFESSION_SOURCE, $id]);
  // Gear seen on inspected characters has a page even if it was never listed.
  $wearers = forever_item_wearers($id);
  // Gear only seen on Armory characters still gets a page.
  $armory = forever_armory_item($id);
  $sales = edition_item_sales(PROFESSION_SOURCE, $id);
  $loot = item_loot_sources(PROFESSION_SOURCE, $id);
  $vendorLog = item_vendor_log(PROFESSION_SOURCE, $id);
  // Dungeon bosses that drop it, from the Dungeon Journal add-on's lists.
  $dungeon = forever_dungeon_item_sources($id);
  if (!$rows && !$wearers && !$armory && !($sales['count'] ?? 0) && !$loot && !$vendorLog && !$dungeon) return null;
  // Armory characters' gear: who wears it, when the inspections behind the Gear page don't.
  $armoryWearers = !$wearers && $armory ? forever_armory_wearers($id, $armory['tip']['ilvl'] ?? null) : null;
  $name = $armory['name'] ?? null; $cat = null; $crafter = null; $scans = []; $seen = [];
  foreach ($rows as $r) {
    if (($r['name'] ?? '') !== '' && !preg_match('/^item:\d+$/', (string)$r['name'])) $name = (string)$r['name'];
    if (($r['category'] ?? '') !== '') $cat = $r['category'];
    if (($r['crafter'] ?? '') !== '') $crafter = $r['crafter'];
    // An old collection's scans count as its labelled twin's: keep each capture once. Forever's twins
    // differ only by the "us:forever:" label, so stripping it matches canonical_game() without
    // building the alias map (a census-wide query whenever the census tables are behind).
    $game = preg_replace('/^realm:(?:(?:us|eu|kr|tw|cn):[a-z-]+:)?/', '', $r['game']);
    if (isset($seen[$game . '|' . $r['captured_at']])) continue;
    $seen[$game . '|' . $r['captured_at']] = true;
    $faction = preg_match('/-(Alliance|Horde)$/', $game, $m) ? $m[1] : 'Neutral';
    $scans[] = [preg_replace('/-(Alliance|Horde)$/', '', $game), $faction, (int)$r['captured_at'], (int)$r['quantity'],
      (int)$r['lowest'], (int)$r['median'], (int)$r['weighted_average']];
  }
  $branch = EDITIONS[PROFESSION_SOURCE]['branch'];
  $name ??= ($wearers['name'] ?? null) ?: ((item_cache('item-names', $branch)[$id] ?? null) ?: ((item_cache('item-names', 'classic')[$id] ?? null) ?: ($dungeon[0]['name'] ?? $sales['name'] ?? 'Item ' . $id)));
  $icon = ((array)item_cache('item-icons', $branch) + (array)item_cache('item-icons', 'classic'))[$id] ?? ($wearers['icon'] ?? null);
  if ($cat === null && $wearers) $cat = $wearers['slot'];
  if ($cat === null && $armory) $cat = $armory['cat'];

  // The trades it belongs to, and for a recipe the item it teaches.
  $taught = null; $craftedBy = [];
  if ($cat === 'Recipes' && preg_match('/^(?:Pattern|Recipe|Plans|Formula|Schematic|Manual): (.+)$/', $name, $m)) {
    $hit = Db::first('SELECT item_id, crafter FROM local_auction_snapshots WHERE source_game=? AND name=? ORDER BY captured_at DESC LIMIT 1', [PROFESSION_SOURCE, $m[1]]);
    if ($hit) {
      $taught = ['id' => (int)$hit['item_id'], 'name' => $m[1]];
      foreach (PROFESSIONS as $slug => $p) if ($p['crafter'] !== null && $p['crafter'] === $hit['crafter']) $craftedBy[$m[1]] = $slug;
    }
  }
  $roles = profession_roles(['name' => $name, 'cat' => $cat], $crafter, $craftedBy);
  return ['id' => $id, 'name' => $name, 'icon' => $icon, 'cat' => $cat, 'crafter' => $crafter, 'roles' => $roles, 'taught' => $taught, 'scans' => $scans,
    'wearers' => $wearers, 'quality' => $wearers['quality'] ?? ($armory['quality'] ?? ($dungeon[0]['quality'] ?? null)), 'dungeon' => $dungeon, 'iconUrl' => $icon === null ? ($armory['iconUrl'] ?? null) : null,
    'armoryOnly' => !$rows && !$wearers && $armory !== null, 'tip' => $armory['tip'] ?? null, 'armoryWearers' => $armoryWearers,
    'sales' => $sales, 'loot' => $loot,
    'vendor' => item_vendor_vs_ah($armory['tip']['sell'] ?? null, $vendorLog, $scans, $sales)];
}

/**
 * Completed auction sales of one item, newest first, from players' Journalator / TSM ledgers
 * (tools/import-journalator-pg.py). Nobody is named: not the seller who uploaded, not the buyer.
 * Returns null when this edition has no sales for the item or the ledger is unavailable.
 * rows[] = [sold unix, market label, faction, quantity, unit price cu, seconds to sell or null]
 */
function auction_sales_available(): bool {
  static $have = null;
  return $have ??= (bool)(Db::first("SELECT to_regclass('addon_auction_sales') IS NOT NULL AS ok")['ok'] ?? false);
}

function auction_sale_market(string $source, array $sale): array {
  $faction = in_array($sale['faction'], ['Alliance', 'Horde'], true) ? $sale['faction'] : 'Neutral';
  $realm = realm_name($sale['realm']);
  $group = $source === PROFESSION_SOURCE ? forever_realm_group($realm) : null;
  // TSM (and some Journalator rows) name a Forever realm by ruleset only: "Normal", "PvP", "Roleplay PvP".
  $ruleset = ['normal' => 'PvE', 'pve' => 'PvE', 'pvp' => 'PvP', 'rp' => 'RP', 'roleplay' => 'RP',
    'rp pvp' => 'RP PvP', 'roleplay pvp' => 'RP PvP', 'rppvp' => 'RP PvP'][strtolower(trim($realm))] ?? null;
  if ($source === PROFESSION_SOURCE && !$group && $ruleset && in_array(strtolower((string)$sale['region']), ['us', 'eu', 'kr'], true))
    $group = forever_realm_group('CAMWOW ' . strtoupper($sale['region']) . '1 Realm 1 ' . $ruleset);
  $label = $group['label'] ?? trim(strtoupper((string)$sale['region']) . ' ' . ($realm === '' ? '(realm unknown)' : $realm));
  if ($faction !== 'Neutral') $label .= ' · ' . $faction;
  return [$label, $faction];
}

/**
 * Classic Era connected realms share a single auction house per faction.
 * Older scans lack a region prefix, so resolve their known realm names here too.
 */
function classic_era_auction_market(string $realm, string $region): string {
  static $byRealm = [];
  if (!$byRealm) {
    $clusters = [
      'us' => [
        'Whitemane' => 'Anathema|Arcanite Reaper|Bigglesworth|Blaumeux|Fairbanks|Kurinnaxx|Rattlegore|Smolderweb|Thunderfury',
        'Mankrik' => 'Ashkandi|Pagle|Westfall|Windseeker',
        'Atiesh' => 'Azuresong|Myzrael|Old Blanchy',
        'Benediction' => 'Faerlina|Heartseeker|Incendius|Netherwind',
        'Earthfury' => 'Herod|Kirtonos|Kromcrush|Skeram|Stalagg|Sulfuras|Thalnos',
        'Arugal' => 'Felstriker|Yojamba',
      ],
      'eu' => [
        'Firemaw' => 'Ashbringer|Bloodfang|Dragonfang|Earthshaker|Gandling|Golemagg|Mograine|Noggenfogger|Skullflame',
        'Gehennas' => 'Dreadmist|Flamelash|Judgement|Razorgore|Shazzrah|Stonespine|Ten Storms',
        'Pyrewood Village' => 'Mirage Raceway|Nethergarde Keep',
        'Venoxis' => "Dragon's Call|Heartstriker",
        'Lucifron' => 'Patchwerk|Transcendence',
        'Everlook' => 'Lakeshire',
        'Sulfuron' => 'Amnennar|Finkle',
      ],
    ];
    foreach ($clusters as $clusterRegion => $groups) {
      foreach ($groups as $anchor => $members) {
        foreach (explode('|', $anchor . '|' . $members) as $member) {
          $byRealm[strtolower($member)] = [$clusterRegion, $anchor . ' Cluster'];
        }
      }
    }
  }
  $region = strtolower($region);
  $group = $byRealm[strtolower(str_replace('’', "'", trim($realm)))] ?? null;
  if ($group && ($region === '' || $region === $group[0])) return $group[1];
  return $realm . ($region === '' ? '' : ' (' . strtoupper($region) . ')');
}

function edition_item_sales(string $source, int $id): ?array {
  if (!auction_sales_available()) return null;
  $rows = Db::all('SELECT region, realm, faction, item_name, quantity, unit_price, sold_at, posted_at, seconds_to_sell
    FROM addon_auction_sales WHERE source_game=? AND item_id=? ORDER BY sold_at DESC, event_key LIMIT 25', [$source, $id]);
  if (!$rows) return null;
  $stats = Db::first('SELECT count(*) AS n, percentile_cont(0.5) WITHIN GROUP (ORDER BY unit_price) AS med,
      round(sum(total)::numeric / nullif(sum(quantity), 0)) AS avg_unit,
      percentile_cont(0.5) WITHIN GROUP (ORDER BY seconds_to_sell) AS secs, count(seconds_to_sell) AS timed, max(sold_at) AS last
    FROM addon_auction_sales WHERE source_game=? AND item_id=?', [$source, $id]);
  $out = [];
  $name = null;
  foreach ($rows as $r) {
    $name ??= trim((string)$r['item_name']) ?: null;
    [$label, $faction] = auction_sale_market($source, $r);
    if ($source === 'classic') $label = classic_era_auction_market($r['realm'], (string)$r['region']) . ' · ' . $faction;
    $out[] = [(int)$r['sold_at'], $label, $faction, (int)$r['quantity'], (int)$r['unit_price'],
      $r['seconds_to_sell'] === null ? null : (int)$r['seconds_to_sell'], $r['posted_at'] === null ? null : (int)$r['posted_at']];
  }
  return ['rows' => $out, 'name' => $name, 'count' => (int)$stats['n'], 'median' => (int)round((float)$stats['med']),
    'averageUnit' => $stats['avg_unit'] === null ? null : (int)$stats['avg_unit'],
    'medianSecs' => $stats['secs'] === null ? null : (int)round((float)$stats['secs']), 'timed' => (int)$stats['timed'], 'last' => (int)$stats['last']];
}

/** Plain-language interval around the median logged sale duration. */
function item_sale_market_interval(int $seconds): string {
  if ($seconds <= 5) return 'a few seconds';
  if ($seconds < 60) return ((int)round($seconds / 5) * 5) . ' seconds';
  if ($seconds < 3600) {
    $minutes = (int)round($seconds / 60);
    return $minutes === 1 ? 'a minute' : $minutes . ' minutes';
  }
  if ($seconds < 86400) {
    $hours = (int)round($seconds / 3600);
    return $hours === 1 ? 'an hour' : $hours . ' hours';
  }
  $days = (int)round($seconds / 86400);
  return $days === 1 ? 'a day' : $days . ' days';
}

// Reagents per elixir from the Forever client recipe data, with one elixir per craft.
// https://wowforever.ninja/professions/alchemy/
const FOREVER_MARKET_ELIXIR_REAGENTS = [
  2454 => [2449 => 1, 765 => 1, 3371 => 1],
  2458 => [2449 => 2, 2447 => 1, 3371 => 1],
  3382 => [2447 => 1, 2449 => 2, 3371 => 1],
  5997 => [765 => 1, 2447 => 1, 3371 => 1],
  247754 => [2447 => 1, 3371 => 1],
  247755 => [765 => 1, 3371 => 1],
];

/** Completed sale estimates and reagent quotes from one Forever ruleset and faction. */
function forever_elixir_market_report(int $id, array $reagents): ?array {
  $ids = [$id, ...array_keys($reagents)];
  $marks = implode(',', array_fill(0, count($ids), '?'));
  $sales = [];
  foreach (Db::all("SELECT item_id, region, realm, faction, quantity, total, sold_at, seconds_to_sell
    FROM addon_auction_sales WHERE source_game = ? AND item_id IN ($marks)", [PROFESSION_SOURCE, ...$ids]) as $row) {
    $key = auction_market_key(PROFESSION_SOURCE, $row['region'], $row['realm']);
    if ($key === null || !in_array($row['faction'], ['Alliance', 'Horde'], true) || $row['quantity'] <= 0) continue;
    $scope = $key . '|' . $row['faction'];
    $entry = &$sales[(int)$row['item_id']][$scope];
    $entry ??= ['count' => 0, 'units' => 0, 'total' => 0, 'last' => 0, 'times' => []];
    $entry['count']++;
    $entry['units'] += (int)$row['quantity'];
    $entry['total'] += (int)$row['total'];
    $entry['last'] = max($entry['last'], (int)$row['sold_at']);
    if ($row['seconds_to_sell'] !== null) $entry['times'][] = (int)$row['seconds_to_sell'];
    unset($entry);
  }
  $markets = $sales[$id] ?? [];
  if (!$markets) return null;
  uasort($markets, fn($a, $b) => [$b['count'], $b['last']] <=> [$a['count'], $a['last']]);
  $scope = array_key_first($markets);
  $marketSales = $markets[$scope];
  [$key, $faction] = explode('|', $scope);
  [$region, $ruleset] = explode(':', $key);
  $quotes = [];
  foreach (Db::all("SELECT DISTINCT ON (item_id, game) item_id, game, quantity, median, captured_at
      FROM local_auction_snapshots WHERE source_game = ? AND item_id IN ($marks)
      ORDER BY item_id, game, captured_at DESC", [PROFESSION_SOURCE, ...$ids]) as $row) {
    $group = forever_realm_group($row['game']);
    if (($group['key'] ?? null) !== $key || !str_ends_with($row['game'], '-' . $faction)) continue;
    $itemId = (int)$row['item_id'];
    if (($quotes[$itemId]['captured_at'] ?? 0) < $row['captured_at']) $quotes[$itemId] = $row;
  }
  $cost = 0;
  $herbs = 0.0;
  foreach ($reagents as $itemId => $quantity) {
    $quote = $quotes[$itemId] ?? null;
    $cost = $cost !== null && ($quote['median'] ?? 0) > 0 ? $cost + $quantity * (int)$quote['median'] : null;
    if ($itemId === 3371) continue;
    $material = $sales[$itemId][$scope] ?? null;
    $herbs = $herbs !== null && $material ? $herbs + $quantity * $material['total'] / $material['units'] : null;
  }
  return [
    'market' => strtoupper($region) . ' ' . $ruleset . ' · ' . $faction,
    'count' => $marketSales['count'],
    'averageUnit' => (int)round($marketSales['total'] / $marketSales['units']),
    'typicalSecs' => count($marketSales['times']) >= 3 ? (int)round(median($marketSales['times'])) : null,
    'listed' => isset($quotes[$id]) ? (int)$quotes[$id]['quantity'] : null,
    'ingredientCost' => $cost, 'herbValue' => $herbs === null ? null : (int)round($herbs),
  ];
}

/**
 * An item's scans as players see the market: Forever's collector realms are hidden servers behind a region and
 * ruleset, so scans group into markets like "US PvE · Alliance". Each scanned day gets one point per market: every
 * server's latest scan up to that day (carried forward), quantities summed, lowest the minimum and the median
 * weighted by quantity.
 * Returns markets (key => [label, faction]), points [key, day noon unix, qty, lowest, median] and log [key, unix, qty, lowest, median].
 */
function forever_item_markets(array $scans, bool $showNeutral = false): array {
  $markets = []; $byMarket = []; $log = [];
  foreach ($scans as [$realm, $faction, $t, $qty, $lo, $med]) {
    $group = forever_realm_group($realm) ?? ['key' => $realm, 'label' => realm_name($realm)];
    $key = $group['key'] . '|' . $faction;
    $markets[$key] = [$group['label'] . ($faction === 'Neutral' && !$showNeutral ? '' : ' · ' . $faction), $faction];
    $byMarket[$key][] = [$realm, $t, $qty, $lo, $med];
    $log[] = [$key, $t, $qty, $lo, $med];
  }
  $points = [];
  foreach ($byMarket as $key => $rows) {
    $days = array_values(array_unique(array_map(fn($r) => gmdate('Y-m-d', $r[1]), $rows)));
    sort($days);
    foreach ($days as $day) {
      $end = strtotime($day . ' 23:59:59 UTC');
      $latest = [];
      foreach ($rows as $r) if ($r[1] <= $end && (!isset($latest[$r[0]]) || $r[1] > $latest[$r[0]][1])) $latest[$r[0]] = $r;
      $qty = array_sum(array_column($latest, 2));
      $lo = min(array_column($latest, 3));
      usort($latest, fn($a, $b) => $a[4] <=> $b[4]);
      $med = end($latest)[4]; $acc = 0;
      foreach ($latest as $r) if (($acc += $r[2]) * 2 >= $qty) { $med = $r[4]; break; }
      $points[] = [$key, strtotime($day . ' 12:00:00 UTC'), $qty, $lo, $med];
    }
  }
  return ['markets' => $markets, 'points' => $points, 'log' => $log];
}

/** forever_item_markets() without the per-scan log: a scan count and each market's newest scan time. */
function forever_item_market_summary(array $m): array {
  $last = [];
  foreach ($m['log'] as [$key, $t]) $last[$key] = max($last[$key] ?? 0, $t);
  return ['markets' => $m['markets'], 'points' => $m['points'], 'scans' => count($m['log']), 'lastScan' => $last];
}

/**
 * A sale's time to sell as a table cell. Without an exact sale time but with the listing in the log,
 * the sale happened between the listing and the logged time (usually when the seller opened the mail),
 * so that gap is shown as an upper bound.
 */
function sale_duration_cell(?int $seconds, int $sold, ?int $posted): string {
  if ($seconds !== null) return esc(item_sale_duration($seconds));
  if ($posted !== null && $sold >= $posted)
    return '<span class="dim" title="Sold some time within this: the seller&#39;s log shows when the auction was listed and when the gold was collected, not the moment it sold">&le; '
      . esc(item_sale_duration($sold - $posted)) . '</span>';
  return '<span class="dim" title="This listing wasn&#39;t in the seller&#39;s log">—</span>';
}

function item_sale_duration(int $seconds): string {
  if ($seconds < 60) return $seconds . 's';
  if ($seconds < 3600) return intdiv($seconds, 60) . 'm';
  $hours = intdiv($seconds, 3600);
  $minutes = intdiv($seconds % 3600, 60);
  return $hours . 'h' . ($minutes ? ' ' . $minutes . 'm' : '');
}

function edition_recent_sales_table(string $source): string {
  static $tables = [];
  if (isset($tables[$source])) return $tables[$source];
  $sales = auction_sales_available() ? Db::all('SELECT region, realm, faction, item_id, item_name, quantity, unit_price, sold_at, posted_at, seconds_to_sell
    FROM addon_auction_sales WHERE source_game=? ORDER BY sold_at DESC, event_key LIMIT 25', [$source]) : [];
  if (!$sales) return $tables[$source] = '';
  $rows = '';
  foreach ($sales as $sale) {
    [$market] = auction_sale_market($source, $sale);
    $id = (int)$sale['item_id'];
    $name = esc(trim((string)$sale['item_name']) ?: ($id ? 'Item ' . $id : 'Unknown item'));
    $item = $id ? '<a href="' . esc(edition_path($source) . 'item/' . $id) . '">' . $name . '</a>' : $name;
    $duration = sale_duration_cell($sale['seconds_to_sell'] === null ? null : (int)$sale['seconds_to_sell'], (int)$sale['sold_at'],
      $sale['posted_at'] === null ? null : (int)$sale['posted_at']);
    $rows .= '<tr><td>' . $item . '</td><td>' . gmdate('Y-m-d H:i', (int)$sale['sold_at']) . '</td><td>' . esc($market)
      . '</td><td class="num r">' . js_locale((int)$sale['quantity']) . '</td><td class="num r">' . esc(money((int)$sale['unit_price']))
      . '</td><td class="num r">' . $duration . '</td></tr>';
  }
  return $tables[$source] = '<div style="overflow-x:auto"><table class="ahtable mkttable"><thead><tr><th>Item</th><th>Sold (UTC)</th><th>Market</th>'
    . '<th class="num r">Qty</th><th class="num r">Price each</th><th class="num r">Sold after</th></tr></thead><tbody>'
    . $rows . '</tbody></table></div>';
}

/**
 * The auction-house market a ledger row belongs to, as a key the AH page's realm filter maps onto:
 * Forever's ruleset economy ("us:PvE"), Retail's connected-realm label, otherwise "region:realm".
 */
function auction_market_key(string $source, ?string $region, ?string $realm): ?string {
  $region = strtolower(trim((string)$region));
  $realm = trim((string)$realm);
  if ($realm === '') return null;
  if ($source === PROFESSION_SOURCE) {
    $group = forever_realm_group($realm);
    $ruleset = ['normal' => 'PvE', 'pve' => 'PvE', 'pvp' => 'PvP', 'rp' => 'RP', 'roleplay' => 'RP',
      'rp pvp' => 'RP PvP', 'roleplay pvp' => 'RP PvP', 'rppvp' => 'RP PvP'][strtolower($realm)] ?? null;
    if (!$group && $ruleset && in_array($region, ['us', 'eu', 'kr'], true))
      $group = forever_realm_group('CAMWOW ' . strtoupper($region) . '1 Realm 1 ' . $ruleset);
    return $group['key'] ?? null;
  }
  if ($region === '') return null;
  if ($source === 'retail') return retail_auction_group_label($region . ':retail:' . $realm);
  return $region . ':' . js_lower($realm);
}

/** The market key of one realm option on the AH page ("us:forever:CAMWOW US2 Realm 5 PvE" -> "us:PvE"), or null. */
function auction_view_market_key(string $source, string $realmKey): ?string {
  if ($realmKey === 'all') return 'all';
  if ($source === 'retail') return preg_match('/^[a-z]{2}:[^:]*:/i', $realmKey) ? retail_auction_group_label($realmKey) : $realmKey;
  if (!preg_match('/^([a-z]{2}):[^:]*:(.*)$/i', $realmKey, $m)) return null;
  return auction_market_key($source, $m[1], preg_replace('/-(Alliance|Horde)$/', '', $m[2]));
}

/**
 * Fastest and slowest movers from players' add-on ledgers, per market and faction.
 * Fast: median time from listing to sale (WoWCensus / Journalator / TSM sales with a matched posting).
 * Slow: auctions that came back unsold (Journalator expired mail, TSM expired, the add-on's own
 * "has expired" message), then the slowest median sale time. Cancels are the seller's choice and not counted.
 * Returns scopes["<market key>|<faction>"] = ['fast' => [...], 'slow' => [...], 'sales' => n, 'expired' => n];
 * market key "all" and faction "all" cover everything.
 */
function auction_movers(string $source, int $limit = 10): array {
  static $memo = [];
  if (isset($memo[$source])) return $memo[$source];
  if (!auction_sales_available()) return $memo[$source] = [];
  $sales = Db::all('SELECT region, realm, faction, item_id, item_name, seconds_to_sell FROM addon_auction_sales
    WHERE source_game=? AND item_id IS NOT NULL', [$source]);
  // TSM leaves faction blank: take it from the same character's other rows on that realm.
  $expired = Db::all("WITH e AS (
      SELECT section, region, realm, faction, character, item_id, item_name, coalesce(quantity, 1) AS qty, t
      FROM addon_ledger_events
      WHERE source_game=? AND item_id IS NOT NULL AND section IN ('Failures', 'TSM:expired', 'WoWCensus:expired')
        AND (section <> 'Failures' OR coalesce(row->>'failedType', 'expired') = 'expired'))
    SELECT e.region, e.realm, coalesce(nullif(e.faction, ''), (SELECT f.faction FROM addon_ledger_events f
        WHERE f.source_game=? AND f.region=e.region AND f.realm=e.realm AND f.character=e.character AND coalesce(f.faction, '') <> ''
        LIMIT 1)) AS faction, e.item_id, e.item_name, e.qty
    FROM e
    WHERE e.section = 'Failures'
      OR (e.section = 'TSM:expired' AND NOT EXISTS (SELECT 1 FROM e j WHERE j.section = 'Failures'
        AND j.item_id = e.item_id AND j.character = e.character AND abs(j.t - e.t) <= 7200))
      OR (e.section = 'WoWCensus:expired' AND NOT EXISTS (SELECT 1 FROM e j WHERE j.section = 'Failures'
        AND j.item_id = e.item_id AND split_part(j.character, ' ', 1) = split_part(e.character, ' ', 1)
        AND j.t BETWEEN e.t - 60 AND e.t + 30 * 86400))", [$source, $source]);
  $buckets = [];
  $scopesOf = function (array $r) use ($source): array {
    $market = auction_market_key($source, $r['region'], $r['realm']);
    $faction = in_array($r['faction'], ['Alliance', 'Horde'], true) ? $r['faction'] : null;
    $keys = ['all|all'];
    if ($faction) $keys[] = 'all|' . $faction;
    if ($market !== null) { $keys[] = $market . '|all'; if ($faction) $keys[] = $market . '|' . $faction; }
    return $keys;
  };
  foreach ($sales as $r) {
    $id = (int)$r['item_id'];
    foreach ($scopesOf($r) as $k) {
      $it = &$buckets[$k]['items'][$id];
      $it ??= ['name' => null, 'secs' => [], 'sold' => 0, 'expired' => 0];
      $it['name'] ??= trim((string)$r['item_name']) ?: null;
      $it['sold']++;
      if ($r['seconds_to_sell'] !== null) $it['secs'][] = (int)$r['seconds_to_sell'];
      $buckets[$k]['sales'] = ($buckets[$k]['sales'] ?? 0) + 1;
      unset($it);
    }
  }
  foreach ($expired as $r) {
    $id = (int)$r['item_id'];
    foreach ($scopesOf($r) as $k) {
      $it = &$buckets[$k]['items'][$id];
      $it ??= ['name' => null, 'secs' => [], 'sold' => 0, 'expired' => 0];
      $it['name'] ??= trim((string)$r['item_name']) ?: null;
      $it['expired']++;
      $buckets[$k]['expired'] = ($buckets[$k]['expired'] ?? 0) + 1;
      unset($it);
    }
  }
  $median = function (array $v): ?int {
    if (!$v) return null;
    sort($v);
    $n = count($v);
    return (int)round($n % 2 ? $v[intdiv($n, 2)] : ($v[$n / 2 - 1] + $v[$n / 2]) / 2);
  };
  $out = [];
  foreach ($buckets as $k => $b) {
    $rows = [];
    foreach ($b['items'] as $id => $it)
      $rows[] = ['id' => $id, 'name' => $it['name'] ?? 'Item ' . $id, 'med' => $median($it['secs']),
        'timed' => count($it['secs']), 'sold' => $it['sold'], 'expired' => $it['expired']];
    // One quick sale is luck: items sold at least twice with a known listing time come first.
    $timed = array_values(array_filter($rows, fn($r) => $r['timed'] > 0 && $r['expired'] < $r['sold']));
    usort($timed, fn($a, $b) => (($b['timed'] >= 2) <=> ($a['timed'] >= 2)) ?: ($a['med'] <=> $b['med']) ?: ($b['timed'] <=> $a['timed']));
    $slow = array_values(array_filter($rows, fn($r) => $r['expired'] > 0 || ($r['timed'] > 0 && $r['med'] >= 86400)));
    usort($slow, fn($a, $b) => ($b['expired'] <=> $a['expired']) ?: (($b['med'] ?? 0) <=> ($a['med'] ?? 0)) ?: ($a['sold'] <=> $b['sold']));
    $out[$k] = ['fast' => array_slice($timed, 0, $limit), 'slow' => array_slice($slow, 0, $limit),
      'sales' => $b['sales'] ?? 0, 'expired' => $b['expired'] ?? 0];
  }
  return $memo[$source] = $out;
}

function item_recent_sales_html(?array $sales): string {
  if (!$sales) return '';
  $rows = '';
  foreach ($sales['rows'] as [$sold, $market, , $quantity, $price, $seconds, $posted]) {
    $duration = sale_duration_cell($seconds, $sold, $posted);
    $rows .= '<tr><td>' . gmdate('Y-m-d H:i', $sold) . '</td><td>' . esc($market)
      . '</td><td class="r">' . js_locale($quantity) . '</td><td class="r">' . esc(money($price))
      . '</td><td class="r">' . $duration . '</td></tr>';
  }
  $timing = $sales['medianSecs'] === null ? 'Listing time unavailable'
    : 'Median time to sell ' . item_sale_duration($sales['medianSecs']) . ' (' . js_locale($sales['timed']) . ' matched)';
  return '<section class="panel census mkt"><h2 class="ptitle">Recent Sales</h2><p class="hint">'
    . js_locale($sales['count']) . ' completed auctions · Median unit price ' . esc(money($sales['median']))
    . ' · ' . esc($timing) . '</p><table class="mkttable"><thead><tr><th>Sold (UTC)</th><th>Market</th>'
    . '<th class="r">Qty</th><th class="r">Price each</th><th class="r">Sold after</th></tr></thead><tbody>'
    . $rows . '</tbody></table></section>';
}

/** The plain page every skin starts from; the 2008 skin rebuilds it from the model. */
function forever_item_html(array $item, string $stylesheet): string {
  $label = seo_label(EDITIONS[PROFESSION_SOURCE]['label']);
  $navigation = edition_nav(PROFESSION_SOURCE, 'auctionhouse.html');
  $title = $item['name'] . ' – ' . $label . ($item['scans'] ? ' Auction Price History' : ' Item');
  $desc = $item['scans']
    ? $label . ' auction house prices for ' . $item['name'] . ': current listings per region and ruleset, price and supply history from in-game scans' . ($item['wearers'] ? ', and who wears it.' : '.')
    : $label . ' ' . $item['name'] . ': which classes, races and levels wear it, from inspected characters.';
  $seo = seo_head($title . ' – WoWCensus', $desc, SITE_ORIGIN . forever_item_path($item['id']));
  $m = forever_item_markets($item['scans']);
  $rows = '';
  // Newest scan per market only; the full scan log was too long to be useful.
  $newest = [];
  foreach ($m['log'] as $row) if (!isset($newest[$row[0]]) || $row[1] > $newest[$row[0]][1]) $newest[$row[0]] = $row;
  usort($newest, fn($a, $b) => $b[2] <=> $a[2]);
  foreach ($newest as [$key, $t, $qty, $lo, $med])
    $rows .= '<tr><td class="l">' . esc(gmdate('Y-m-d H:i', $t)) . '</td><td class="l">' . esc($m['markets'][$key][0]) . '</td><td class="r">' . js_locale($qty) . '</td><td class="r">' . esc(money($lo)) . '</td><td class="r">' . esc(money($med)) . '</td></tr>';
  $heading = page_heading('WoWCensus', $navigation, $item['name']);
  $style = js_template_const('market.mjs', 'MARKET_STYLE');
  $css = esc($stylesheet);
  $census_css = CENSUS_STYLESHEET;
  $name = esc($item['name']);
  $recentSales = item_recent_sales_html($item['sales']);
  return <<<HTML
<!doctype html><html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
$seo
<link rel="icon" href="/favicon.ico" sizes="16x16 32x32 48x48 96x96">
<link rel="stylesheet" href="$css">
$census_css<style>
$style
</style>
</head><body>
<div class="crt" aria-hidden="true"></div>
<div class="wrap">
  <header class="ihead">
    <div class="page-heading">$heading{$navigation['games']}</div>
    {$navigation['breadcrumbs']}
  </header>
  <div class="page-controls"></div>
  <div class="panel census mkt"><div class="ptitle">$name &mdash; current listings</div>
  <table class="mkttable"><thead><tr><th class="l">Scanned (UTC)</th><th class="l">Realm</th><th class="r">Qty</th><th class="r">Lowest</th><th class="r">Median</th></tr></thead><tbody>$rows</tbody></table></div>
  $recentSales
</div>
</body></html>
HTML;
}
