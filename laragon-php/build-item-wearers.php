<?php
// Pre-compute every edition's item-page wearers (edition_item_wearers_live() for each worn item) into typed tables:
//
//   census_item_wearers        one row per edition and worn item: name, wearer count, slot share, level range
//   census_item_wearer_splits  its class, race and faction counts, in the page's order (pos)
//
// The live answer walks the edition's whole gear model on every uncached item page (Retail: ~30 s and 250 MB);
// pages read these rows instead while the census tables are current (edition_item_wearers()).
// build-census-cache.php runs this after it publishes; it can also run on its own. Each edition is built in a
// child process (php build-item-wearers.php --source=<edition>), as a process keeps every gear model it loads.
//
//   php laragon-php/build-item-wearers.php
declare(strict_types=1);

require __DIR__ . '/src/bootstrap.php';

$pdo = Db::pdo();
if ($pdo->getAttribute(PDO::ATTR_DRIVER_NAME) !== 'pgsql') { fwrite(STDERR, "PostgreSQL only\n"); exit(2); }

/** One COPY text-format line: tab-separated, \N for null. */
function copy_line(array $values): string {
  return implode("\t", array_map(fn($v) => $v === null ? '\N'
    : strtr(is_bool($v) ? ($v ? 't' : 'f') : (string)$v, ["\\" => "\\\\", "\t" => "\\t", "\n" => "\\n", "\r" => "\\r"]), $values)) . "\n";
}

$opt = getopt('', ['source:']);
if (isset($opt['source'])) {
  $source = (string)$opt['source'];
  $t = microtime(true);
  $items = []; $splits = [];
  foreach (array_keys(edition_wear_index($source)) as $id) {
    if (!is_int($id) || !($w = edition_item_wearers_live($source, $id))) continue;
    $items[] = copy_line([$source, $id, $w['name'], $w['quality'], $w['icon'], $w['players'], $w['inspected'], (int)$w['enchanted'],
      $w['slot'], $w['slotShare'], $w['levels']['min'] ?? null, $w['levels']['max'] ?? null, $w['levels']['avg'] ?? null]);
    foreach ($w['classes'] as $i => [$label, $color, $n]) $splits[] = copy_line([$source, $id, 'class', $i, $label, $color, $n]);
    foreach ($w['races'] as $i => [$race, $n]) $splits[] = copy_line([$source, $id, 'race', $i, $race, null, $n]);
    $i = 0;
    foreach ($w['factions'] as $faction => $n) $splits[] = copy_line([$source, $id, 'faction', $i++, $faction, null, $n]);
  }
  $pdo->pgsqlCopyFromArray('census_item_wearers_next', $items);
  $pdo->pgsqlCopyFromArray('census_item_wearer_splits_next', $splits);
  printf("  %-20s %7s items %8s splits %6.1fs %4d MB\n", $source, number_format(count($items)), number_format(count($splits)),
    microtime(true) - $t, memory_get_peak_usage() >> 20);
  exit(0);
}

$started = microtime(true);
$pdo->exec('DROP TABLE IF EXISTS census_item_wearers_next');
$pdo->exec('DROP TABLE IF EXISTS census_item_wearer_splits_next');
$pdo->exec('CREATE TABLE census_item_wearers_next (source_game text NOT NULL, item_id integer NOT NULL, name text NOT NULL,
  quality smallint NOT NULL, icon text, players integer NOT NULL, inspected integer NOT NULL, enchanted smallint NOT NULL,
  slot text NOT NULL, slot_share double precision, level_min integer, level_max integer, level_avg double precision)');
$pdo->exec('CREATE TABLE census_item_wearer_splits_next (source_game text NOT NULL, item_id integer NOT NULL, kind text NOT NULL,
  pos smallint NOT NULL, label text NOT NULL, color text, n integer NOT NULL)');
foreach (array_values(array_unique([PROFESSION_SOURCE, ...ARMORY_SOURCES])) as $source) {
  $proc = proc_open([PHP_BINARY, '-d', 'memory_limit=' . ini_get('memory_limit'), __FILE__, '--source=' . $source],
    [STDIN, STDOUT, STDERR], $pipes, null, getenv());
  if (!is_resource($proc) || proc_close($proc) !== 0) { fwrite(STDERR, "item wearers for $source failed; nothing replaced\n"); exit(1); }
}
$pdo->exec('ALTER TABLE census_item_wearers_next ADD PRIMARY KEY (source_game, item_id)');
$pdo->exec('CREATE INDEX census_item_wearer_splits_next_i0 ON census_item_wearer_splits_next (source_game, item_id)');
$pdo->beginTransaction();
foreach (['census_item_wearers', 'census_item_wearer_splits'] as $table) {
  $pdo->exec("DROP TABLE IF EXISTS $table");
  $pdo->exec("ALTER TABLE {$table}_next RENAME TO $table");
}
$pdo->exec('ALTER INDEX census_item_wearers_next_pkey RENAME TO census_item_wearers_pkey');
$pdo->exec('ALTER INDEX census_item_wearer_splits_next_i0 RENAME TO census_item_wearer_splits_i0');
// Forever's earlier one-JSON-row-per-item table.
$pdo->exec('DROP TABLE IF EXISTS census_item_wear');
$pdo->commit();
printf("item wearers built in %.1fs\n", microtime(true) - $started);
