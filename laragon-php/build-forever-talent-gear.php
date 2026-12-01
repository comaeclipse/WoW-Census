<?php
// Pre-compute the Forever talents and gear pages (talent_page_model(), talent_sample_summary() and
// gear_page_model() for 'forever') into typed tables, so a request reads them instead of merging ~10k
// inspects with ~20k Armory records and packing them (26-80 s and up to 370 MB on live).
//
//   forever_talent_gear_meta       per page ('talents', 'gear'): lastT, window, truncated, when it was built
//   forever_talent_gear_coverage   per page, the coverage counts (pos = their order)
//   forever_talent_gear_sources    per page, builds per provenance
//   forever_talent_page_values     packed talent record field values (TALENT_PACKED_FIELDS), by index
//   forever_talent_page_names      packed talent names, by index
//   forever_talent_page_rows       one row per record: field refs, level, hybrid, talent name refs
//   forever_gear_page_values       packed gear record field values (GEAR_PACKED_FIELDS), by index
//   forever_gear_page_items        packed items: id, name, quality (-1 unknown), icon
//   forever_gear_page_runes        packed rune names (none on Forever today)
//   forever_gear_page_rows         one row per record: field refs, level, and per worn item slot/item/enchant/rune (-1 none)
//
// The page functions read these when present and build live otherwise.
//
//   php laragon-php/build-forever-talent-gear.php
declare(strict_types=1);

require __DIR__ . '/src/bootstrap.php';

$pdo = Db::pdo();
if ($pdo->getAttribute(PDO::ATTR_DRIVER_NAME) !== 'pgsql') { fwrite(STDERR, "PostgreSQL only\n"); exit(2); }
$started = microtime(true);

foreach ([
  "forever_talent_gear_meta (page text PRIMARY KEY, last_t bigint NOT NULL, window_days integer NOT NULL,
    truncated boolean NOT NULL, built_at timestamptz NOT NULL)",
  "forever_talent_gear_coverage (page text NOT NULL, pos integer NOT NULL, key text NOT NULL, n bigint NOT NULL, PRIMARY KEY (page, pos))",
  "forever_talent_gear_sources (page text NOT NULL, pos integer NOT NULL, key text NOT NULL, n bigint NOT NULL, PRIMARY KEY (page, pos))",
  "forever_talent_page_values (field text NOT NULL, idx integer NOT NULL, val text NOT NULL, num boolean NOT NULL, PRIMARY KEY (field, idx))",
  "forever_talent_page_names (idx integer PRIMARY KEY, name text)",
  "forever_talent_page_rows (idx integer PRIMARY KEY, refs integer[] NOT NULL, level integer NOT NULL, hybrid boolean NOT NULL,
    talents integer[] NOT NULL)",
  "forever_gear_page_values (field text NOT NULL, idx integer NOT NULL, val text NOT NULL, num boolean NOT NULL, PRIMARY KEY (field, idx))",
  "forever_gear_page_items (idx integer PRIMARY KEY, item_id bigint, name text, quality integer NOT NULL, icon text NOT NULL)",
  "forever_gear_page_runes (idx integer PRIMARY KEY, name text NOT NULL)",
  "forever_gear_page_rows (idx integer PRIMARY KEY, refs integer[] NOT NULL, level integer NOT NULL, slots integer[] NOT NULL,
    items integer[] NOT NULL, enchants integer[] NOT NULL, runes integer[] NOT NULL)",
] as $ddl) $pdo->exec("CREATE TABLE IF NOT EXISTS $ddl");

/** Insert rows in batches of multi-row VALUES. */
function insert_rows(PDO $pdo, string $table, array $columns, iterable $rows): void {
  $batch = [];
  $flush = function () use ($pdo, $table, $columns, &$batch): void {
    if (!$batch) return;
    $tuple = '(' . implode(',', array_fill(0, count($columns), '?')) . ')';
    $pdo->prepare("INSERT INTO $table (" . implode(',', $columns) . ') VALUES ' . implode(',', array_fill(0, count($batch), $tuple)))
      ->execute(array_merge(...$batch));
    $batch = [];
  };
  foreach ($rows as $row) {
    $batch[] = array_map(fn($v) => is_bool($v) ? ($v ? 't' : 'f') : $v, $row);
    if (count($batch) >= 1000) $flush();
  }
  $flush();
}

/** A PHP list of ints (and nulls) as a PostgreSQL integer[] literal. */
function pg_int_literal(array $list): string {
  return '{' . implode(',', array_map(function ($v) {
    if ($v === null) return 'NULL';
    if (!is_int($v)) throw new RuntimeException('non-integer in an integer[]: ' . var_export($v, true));
    return (string)$v;
  }, $list)) . '}';
}

function packed_value_rows(array $values): Generator {
  foreach ($values as $field => $list)
    foreach ($list as $i => $v) {
      if (!is_string($v) && !is_int($v)) throw new RuntimeException("packed $field value is neither string nor int");
      yield [$field, $i, (string)$v, is_int($v)];
    }
}

function write_summary(PDO $pdo, string $page, array $s): void {
  if (!is_int($s['lastT']) || !is_int($s['windowDays']) || !is_bool($s['truncated'])) throw new RuntimeException("$page summary has unexpected types");
  $pdo->prepare('INSERT INTO forever_talent_gear_meta (page,last_t,window_days,truncated,built_at) VALUES (?,?,?,?,now())')
    ->execute([$page, $s['lastT'], $s['windowDays'], $s['truncated'] ? 't' : 'f']);
  foreach (['coverage' => 'forever_talent_gear_coverage', 'sources' => 'forever_talent_gear_sources'] as $key => $table) {
    $rows = []; $pos = 0;
    foreach ($s[$key] as $k => $n) {
      if (!is_int($n)) throw new RuntimeException("$page $key.$k is not an integer");
      $rows[] = [$page, $pos++, (string)$k, $n];
    }
    insert_rows($pdo, $table, ['page', 'pos', 'key', 'n'], $rows);
  }
}

$mib = fn() => memory_get_usage(true) / 1048576;

// Talents first: the page reads Forever's Armory records without gear, as its live path does.
$talentSummary = talent_sample_summary_live('forever');
$talents = talent_page_model_live('forever');
printf("talents: %d records (%.1fs, %.0f MiB)\n", count($talents['rows']), microtime(true) - $started, $mib());
if (!$talents['rows']) throw new RuntimeException('No Forever talent records');
if ($talents['fields'] !== TALENT_PACKED_FIELDS) throw new RuntimeException('talent fields changed');

$pdo->beginTransaction();
if (!$pdo->query("SELECT pg_try_advisory_xact_lock(hashtext('forever-talent-gear'))")->fetchColumn()) {
  $pdo->rollBack();
  fwrite(STDERR, "another build-forever-talent-gear.php is writing; skipped\n");
  exit;
}
foreach (['talent_gear_meta', 'talent_gear_coverage', 'talent_gear_sources', 'talent_page_values', 'talent_page_names', 'talent_page_rows',
  'gear_page_values', 'gear_page_items', 'gear_page_runes', 'gear_page_rows'] as $t) $pdo->exec("DELETE FROM forever_$t");

write_summary($pdo, 'talents', $talentSummary);
insert_rows($pdo, 'forever_talent_page_values', ['field', 'idx', 'val', 'num'], packed_value_rows($talents['values']));
insert_rows($pdo, 'forever_talent_page_names', ['idx', 'name'], (function () use ($talents) {
  foreach ($talents['names'] as $i => $name) yield [$i, $name];
})());
$n = count(TALENT_PACKED_FIELDS);
insert_rows($pdo, 'forever_talent_page_rows', ['idx', 'refs', 'level', 'hybrid', 'talents'], (function () use ($talents, $n) {
  foreach ($talents['rows'] as $i => $row) {
    if (!is_int($row[$n])) throw new RuntimeException("talent row $i level is not an integer");
    yield [$i, pg_int_literal(array_slice($row, 0, $n)), $row[$n], $row[$n + 1] === 1, pg_int_literal($row[$n + 2])];
  }
})());
unset($talents, $talentSummary);

// Gear: the full live model, with item icons applied as the live page applies them.
$gear = gear_page_model_live('forever');
$packed = $gear['packed'];
printf("gear: %d records, %d items (%.1fs, %.0f MiB)\n", count($packed['rows']), count($packed['items']), microtime(true) - $started, $mib());
if ($packed['fields'] !== GEAR_PACKED_FIELDS) throw new RuntimeException('gear fields changed');
$samples = load_talent_samples('forever');
write_summary($pdo, 'gear', ['lastT' => $gear['lastT'], 'windowDays' => $samples['windowDays'], 'truncated' => $samples['truncated'],
  'coverage' => $gear['coverage'], 'sources' => $gear['sources']]);
unset($samples);
insert_rows($pdo, 'forever_gear_page_values', ['field', 'idx', 'val', 'num'], packed_value_rows($packed['values']));
insert_rows($pdo, 'forever_gear_page_items', ['idx', 'item_id', 'name', 'quality', 'icon'], (function () use ($packed) {
  foreach ($packed['items'] as $i => [$id, $name, $quality, $icon]) {
    if (($id !== null && !is_int($id)) || !is_int($quality) || !is_string($icon) || ($name !== null && !is_string($name)))
      throw new RuntimeException("gear item $i has unexpected types");
    yield [$i, $id, $name, $quality, $icon];
  }
})());
insert_rows($pdo, 'forever_gear_page_runes', ['idx', 'name'], (function () use ($packed) {
  foreach ($packed['runes'] ?? [] as $i => $name) yield [$i, $name];
})());
$n = count(GEAR_PACKED_FIELDS);
insert_rows($pdo, 'forever_gear_page_rows', ['idx', 'refs', 'level', 'slots', 'items', 'enchants', 'runes'], (function () use ($packed, $n) {
  foreach ($packed['rows'] as $i => $row) {
    if (!is_int($row[$n])) throw new RuntimeException("gear row $i level is not an integer");
    $worn = $row[$n + 1];
    yield [$i, pg_int_literal(array_slice($row, 0, $n)), $row[$n], pg_int_literal(array_map(fn($w) => $w[0], $worn)),
      pg_int_literal(array_map(fn($w) => $w[1], $worn)), pg_int_literal(array_map(fn($w) => $w[2], $worn)), pg_int_literal(array_map(fn($w) => $w[3] ?? -1, $worn))];
  }
})());
$pdo->commit();
printf("Forever talents + gear pages built in %.1fs, peak %.0f MiB\n", microtime(true) - $started, memory_get_peak_usage(true) / 1048576);
