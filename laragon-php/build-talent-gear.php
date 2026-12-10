<?php
// Pre-compute every edition's talents and gear pages (talent_page_model(), talent_sample_summary() and
// gear_page_model()) into typed tables keyed by edition, so a request reads them instead of merging
// up to 10k inspects with the newest 20k Armory records and packing them. On live those sweeps were
// 28% of all database time (production audit 2026-12-10).
//
//   talent_gear_meta       per edition and page ('talents', 'gear'): lastT, window, truncated, built_at,
//                          and the input fingerprint the build was made from
//   talent_gear_coverage   per edition and page, the coverage counts (pos = their order)
//   talent_gear_sources    per edition and page, builds per provenance
//   talent_page_values     packed talent record field values (TALENT_PACKED_FIELDS), by index
//   talent_page_names      packed talent names, by index
//   talent_page_rows       one row per record: field refs, level, hybrid, talent name refs
//   gear_page_values       packed gear record field values (GEAR_PACKED_FIELDS), by index
//   gear_page_items        packed items: id, name, quality (-1 unknown), icon
//   gear_page_runes        packed rune names
//   gear_page_rows         one row per record: field refs, level, and per worn item slot/item/enchant/rune (-1 none)
//
// An edition is rebuilt only when its inputs changed: newest Armory fetch, inspect count and newest
// inspect, item icon cache, and this builder's version. Each edition builds in its own process (the
// sample loaders cache per process). The page functions read these tables when present.
//
//   php laragon-php/build-talent-gear.php [edition ...]     changed editions (default: all)
//   TALENT_GEAR_FORCE=1 ...                                  rebuild even if unchanged
//   TALENT_GEAR_CHECK=1 ...                                  after building, compare stored with live models
declare(strict_types=1);

require __DIR__ . '/src/bootstrap.php';

/** Bump when the stored shape or the page models change: every edition rebuilds. */
const TALENT_GEAR_BUILD_VERSION = 1;

$pdo = Db::pdo();
if ($pdo->getAttribute(PDO::ATTR_DRIVER_NAME) !== 'pgsql') { fwrite(STDERR, "PostgreSQL only\n"); exit(2); }

foreach ([
  "talent_gear_meta (source_game text NOT NULL, page text NOT NULL, last_t bigint NOT NULL, window_days integer NOT NULL,
    truncated boolean NOT NULL, built_at timestamptz NOT NULL, fingerprint text NOT NULL, PRIMARY KEY (source_game, page))",
  "talent_gear_coverage (source_game text NOT NULL, page text NOT NULL, pos integer NOT NULL, key text NOT NULL, n bigint NOT NULL,
    PRIMARY KEY (source_game, page, pos))",
  "talent_gear_sources (source_game text NOT NULL, page text NOT NULL, pos integer NOT NULL, key text NOT NULL, n bigint NOT NULL,
    PRIMARY KEY (source_game, page, pos))",
  "talent_page_values (source_game text NOT NULL, field text NOT NULL, idx integer NOT NULL, val text NOT NULL, num boolean NOT NULL,
    PRIMARY KEY (source_game, field, idx))",
  "talent_page_names (source_game text NOT NULL, idx integer NOT NULL, name text, PRIMARY KEY (source_game, idx))",
  "talent_page_rows (source_game text NOT NULL, idx integer NOT NULL, refs integer[] NOT NULL, level integer NOT NULL,
    hybrid boolean NOT NULL, talents integer[] NOT NULL, PRIMARY KEY (source_game, idx))",
  "gear_page_values (source_game text NOT NULL, field text NOT NULL, idx integer NOT NULL, val text NOT NULL, num boolean NOT NULL,
    PRIMARY KEY (source_game, field, idx))",
  "gear_page_items (source_game text NOT NULL, idx integer NOT NULL, item_id bigint, name text, quality integer NOT NULL,
    icon text NOT NULL, PRIMARY KEY (source_game, idx))",
  "gear_page_runes (source_game text NOT NULL, idx integer NOT NULL, name text NOT NULL, PRIMARY KEY (source_game, idx))",
  "gear_page_rows (source_game text NOT NULL, idx integer NOT NULL, refs integer[] NOT NULL, level integer NOT NULL,
    slots integer[] NOT NULL, items integer[] NOT NULL, enchants integer[] NOT NULL, runes integer[] NOT NULL,
    PRIMARY KEY (source_game, idx))",
] as $ddl) {
  $name = strtok($ddl, ' ');
  // DDL only when missing: CREATE TABLE IF NOT EXISTS still takes a lock pages would queue behind.
  if (!$pdo->query("SELECT to_regclass('$name') IS NOT NULL")->fetchColumn()) $pdo->exec("CREATE TABLE $ddl");
}

/** What one edition's pages are built from; equal fingerprints mean equal pages. */
function talent_gear_fingerprint(string $source): string {
  $armory = $source === 'forever'
    ? Db::uncached('SELECT max(fetched_at)::text f FROM forever_armory_profiles')
    : Db::uncached('SELECT max(fetched_at)::text f FROM character_armory_profiles WHERE source_game=?', [$source]);
  $inspects = Db::uncached('SELECT count(*) n, max(captured_at) t FROM character_inspects WHERE source_game=?', [$source]);
  $icons = [];
  foreach (['item-icons', 'item-names'] as $kind) {
    $branch = EDITIONS[$source]['branch'];
    try { $file = resource_path("$kind/" . ($branch !== '' ? $branch : 'retail') . '.json'); } catch (RuntimeException) { $file = null; }
    $icons[] = $file !== null ? filemtime($file) . ':' . filesize($file) : '-';
  }
  return md5(json_encode([TALENT_GEAR_BUILD_VERSION, TALENT_PACKED_FIELDS, GEAR_PACKED_FIELDS, $armory[0]['f'] ?? null,
    $inspects[0]['n'] ?? 0, $inspects[0]['t'] ?? null, $icons], JSON_THROW_ON_ERROR));
}

/** Insert rows in batches of multi-row VALUES. */
function tg_insert(PDO $pdo, string $table, array $columns, iterable $rows): void {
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
function tg_int_literal(array $list): string {
  return '{' . implode(',', array_map(function ($v) {
    if ($v === null) return 'NULL';
    if (!is_int($v)) throw new RuntimeException('non-integer in an integer[]: ' . var_export($v, true));
    return (string)$v;
  }, $list)) . '}';
}

function tg_value_rows(string $source, array $values): Generator {
  foreach ($values as $field => $list)
    foreach ($list as $i => $v) {
      if (!is_string($v) && !is_int($v)) throw new RuntimeException("packed $field value is neither string nor int");
      yield [$source, $field, $i, (string)$v, is_int($v)];
    }
}

function tg_summary(PDO $pdo, string $source, string $page, array $s, string $fingerprint): void {
  if (!is_int($s['lastT']) || !is_int($s['windowDays']) || !is_bool($s['truncated'])) throw new RuntimeException("$source $page summary has unexpected types");
  $pdo->prepare('INSERT INTO talent_gear_meta (source_game,page,last_t,window_days,truncated,built_at,fingerprint) VALUES (?,?,?,?,?,now(),?)')
    ->execute([$source, $page, $s['lastT'], $s['windowDays'], $s['truncated'] ? 't' : 'f', $fingerprint]);
  foreach (['coverage' => 'talent_gear_coverage', 'sources' => 'talent_gear_sources'] as $key => $table) {
    $rows = []; $pos = 0;
    foreach ($s[$key] as $k => $n) {
      if (!is_int($n)) throw new RuntimeException("$source $page $key.$k is not an integer");
      $rows[] = [$source, $page, $pos++, (string)$k, $n];
    }
    tg_insert($pdo, $table, ['source_game', 'page', 'pos', 'key', 'n'], $rows);
  }
}

/** Build and store one edition (in this process). */
function build_edition(PDO $pdo, string $source, string $fingerprint): void {
  $started = microtime(true);
  $mib = fn() => memory_get_usage(true) / 1048576;
  // Talents first: Forever's page reads its Armory records without gear, as its live path does.
  $talentSummary = talent_sample_summary_live($source);
  $talents = talent_page_model_live($source);
  if ($talents['fields'] !== TALENT_PACKED_FIELDS) throw new RuntimeException('talent fields changed');
  $gear = gear_page_model_live($source);
  $packed = $gear['packed'];
  if ($packed['fields'] !== GEAR_PACKED_FIELDS) throw new RuntimeException('gear fields changed');
  $samples = load_talent_samples($source);
  $gearSummary = ['lastT' => $gear['lastT'], 'windowDays' => $samples['windowDays'], 'truncated' => $samples['truncated'],
    'coverage' => $gear['coverage'], 'sources' => $gear['sources']];
  unset($samples);
  printf("%-20s talents %6d, gear %6d records, %5d items  built %5.1fs %4.0f MiB", $source, count($talents['rows']),
    count($packed['rows']), count($packed['items']), microtime(true) - $started, $mib());

  $t = microtime(true);
  $pdo->beginTransaction();
  if (!$pdo->query("SELECT pg_try_advisory_xact_lock(hashtext('talent-gear:' || " . $pdo->quote($source) . '))')->fetchColumn()) {
    $pdo->rollBack();
    echo "  another build is writing; skipped\n";
    return;
  }
  foreach (['talent_gear_meta', 'talent_gear_coverage', 'talent_gear_sources', 'talent_page_values', 'talent_page_names',
    'talent_page_rows', 'gear_page_values', 'gear_page_items', 'gear_page_runes', 'gear_page_rows'] as $table)
    $pdo->prepare("DELETE FROM $table WHERE source_game=?")->execute([$source]);

  tg_summary($pdo, $source, 'talents', $talentSummary, $fingerprint);
  tg_insert($pdo, 'talent_page_values', ['source_game', 'field', 'idx', 'val', 'num'], tg_value_rows($source, $talents['values']));
  tg_insert($pdo, 'talent_page_names', ['source_game', 'idx', 'name'], (function () use ($source, $talents) {
    foreach ($talents['names'] as $i => $name) yield [$source, $i, $name];
  })());
  $n = count(TALENT_PACKED_FIELDS);
  tg_insert($pdo, 'talent_page_rows', ['source_game', 'idx', 'refs', 'level', 'hybrid', 'talents'], (function () use ($source, $talents, $n) {
    foreach ($talents['rows'] as $i => $row) {
      if (!is_int($row[$n])) throw new RuntimeException("talent row $i level is not an integer");
      yield [$source, $i, tg_int_literal(array_slice($row, 0, $n)), $row[$n], $row[$n + 1] === 1, tg_int_literal($row[$n + 2])];
    }
  })());

  tg_summary($pdo, $source, 'gear', $gearSummary, $fingerprint);
  tg_insert($pdo, 'gear_page_values', ['source_game', 'field', 'idx', 'val', 'num'], tg_value_rows($source, $packed['values']));
  tg_insert($pdo, 'gear_page_items', ['source_game', 'idx', 'item_id', 'name', 'quality', 'icon'], (function () use ($source, $packed) {
    foreach ($packed['items'] as $i => [$id, $name, $quality, $icon]) {
      if (($id !== null && !is_int($id)) || !is_int($quality) || !is_string($icon) || ($name !== null && !is_string($name)))
        throw new RuntimeException("gear item $i has unexpected types");
      yield [$source, $i, $id, $name, $quality, $icon];
    }
  })());
  tg_insert($pdo, 'gear_page_runes', ['source_game', 'idx', 'name'], (function () use ($source, $packed) {
    foreach ($packed['runes'] ?? [] as $i => $name) yield [$source, $i, $name];
  })());
  $n = count(GEAR_PACKED_FIELDS);
  tg_insert($pdo, 'gear_page_rows', ['source_game', 'idx', 'refs', 'level', 'slots', 'items', 'enchants', 'runes'], (function () use ($source, $packed, $n) {
    foreach ($packed['rows'] as $i => $row) {
      if (!is_int($row[$n])) throw new RuntimeException("gear row $i level is not an integer");
      $worn = $row[$n + 1];
      yield [$source, $i, tg_int_literal(array_slice($row, 0, $n)), $row[$n], tg_int_literal(array_map(fn($w) => $w[0], $worn)),
        tg_int_literal(array_map(fn($w) => $w[1], $worn)), tg_int_literal(array_map(fn($w) => $w[2], $worn)),
        tg_int_literal(array_map(fn($w) => $w[3] ?? -1, $worn))];
    }
  })());
  $pdo->commit();
  printf("  stored %4.1fs\n", microtime(true) - $t);

  if (getenv('TALENT_GEAR_CHECK') === '1') {
    $same = fn($a, $b) => json_encode($a, JSON_THROW_ON_ERROR) === json_encode($b, JSON_THROW_ON_ERROR);
    $checks = ['summary' => $same(talent_gear_stored($source, 'summary'), $talentSummary),
      'talents' => $same(talent_gear_stored($source, 'talents'), $talents),
      'gear' => $same(talent_gear_stored($source, 'gear'), $gear)];
    foreach ($checks as $part => $ok) printf("  check %-8s %s\n", $part, $ok ? 'identical' : 'DIFFERENT');
    if (in_array(false, $checks, true)) exit(1);
  }
}

$editions = array_slice($argv, 1) ?: array_keys(GAMES);
foreach ($editions as $source) if (!isset(GAMES[$source])) { fwrite(STDERR, "unknown edition $source\n"); exit(2); }

if (getenv('TALENT_GEAR_CHILD') === '1') {
  [$source] = $editions;
  build_edition($pdo, $source, talent_gear_fingerprint($source));
  exit;
}

$started = microtime(true);
$force = getenv('TALENT_GEAR_FORCE') === '1';
$failed = 0;
foreach ($editions as $source) {
  $fingerprint = talent_gear_fingerprint($source);
  $stored = Db::uncached("SELECT fingerprint FROM talent_gear_meta WHERE source_game=? AND page='gear'", [$source])[0]['fingerprint'] ?? null;
  if (!$force && $stored === $fingerprint) { printf("%-20s unchanged\n", $source); continue; }
  $env = getenv(); $env['TALENT_GEAR_CHILD'] = '1';
  $proc = proc_open([PHP_BINARY, '-d', 'memory_limit=' . ini_get('memory_limit'), __FILE__, $source], [STDIN, STDOUT, STDERR], $pipes, null, $env);
  if (!is_resource($proc) || proc_close($proc) !== 0) { fwrite(STDERR, "$source: build failed; its pages keep the last build\n"); $failed++; }
}
printf("talents + gear: %d edition(s) checked in %.1fs\n", count($editions), microtime(true) - $started);
exit($failed ? 1 : 0);
