<?php
// Pre-compute the census sets the pages otherwise rebuild on every request
// (see census_cache_fresh() in src/Data.php):
//
//   census_characters  census_characters_live_sql() for every edition: one row per
//                      character and collection, with its canonical collection
//                      (cgame) and latest-sighting rank (rn)
//   census_latest      newest sighting per canonical collection
//   census_combos, census_race_windows, census_guild_counts, census_zones
//                      load_census()'s aggregates per edition (census_rollup_selects())
//   census_sightings   census-sweep sightings, ranked per character
//   census_seen        every sighting day of every character (seen_activity())
//   census_seen_rows   seen_activity()'s two results per edition, from census_seen
//   census_aliases     collection_aliases()'s answer
//   census_realm_rows  realm_explorer_rows() per edition (the realm list)
//   census_guilds      public guild id to canonical collection and guild name
//
// Each table is built from the same SQL the pages run live, in one snapshot of
// the database, then published together with census_cache_meta.version = the
// latest import. Run it after every import and after any repair that changes
// characters or sightings without an import.
//
// Incremental pass (the default once tools/census-dirty-pg.sql is installed): triggers on
// characters, the observation tables and the sweep tables record every character any writer
// touched in census_dirty. This pass deletes and recomputes only those characters' rows of
// census_characters, census_guilds, census_sightings and census_seen in place, then rebuilds the
// small tables (latest, rollups; seen rows and realm rows every CENSUS_SLOW_HOURS) from them. That writes megabytes where a
// full build copies ~5 GB of tables and sorts every character (~12 GB of disk at its peak).
// A full build runs instead when the tables predate the tracking or their shape, the collection
// aliases or a collection's edition changed, a tracked table was truncated, more than
// CENSUS_INCREMENTAL_MAX characters changed, or CENSUS_FULL=1.
//
//   php laragon-php/build-census-cache.php            incremental when it can be exact, else full
//   CENSUS_FULL=1 php laragon-php/build-census-cache.php
//   CENSUS_DRY_RUN=1 ...                              build, print, roll back (nothing published)
declare(strict_types=1);

putenv('ML_NO_CENSUS_CACHE=1');  // Build from the live SQL, never from an older copy.
require __DIR__ . '/src/bootstrap.php';

/** Bump when the census tables change shape: the next pass is then a full build. */
const CENSUS_BUILD_SCHEMA = 2;
const CENSUS_INCREMENTAL_MAX = 1500000;

$pdo = Db::pdo();
if ($pdo->getAttribute(PDO::ATTR_DRIVER_NAME) !== 'pgsql') { fwrite(STDERR, "PostgreSQL only\n"); exit(2); }
$started = microtime(true);
$verify = getenv('CENSUS_VERIFY') === '1';
$dryRun = getenv('CENSUS_DRY_RUN') === '1' || $verify;
$pdo->exec("SET maintenance_work_mem = '256MB'");
// Take the snapshot between imports: imports and reconciles hold marketlens-import while they
// write, so the published tables never show half an import. Change tracking does not need
// this (a write after the snapshot stays in census_dirty for the next pass), so after
// 10 minutes the build goes ahead without it.
$importLock = false;
for ($waited = 0; $waited < 600 && !($importLock = (bool)$pdo->query("SELECT pg_try_advisory_lock(hashtext('marketlens-import'))")->fetchColumn()); $waited += 5) sleep(5);
if (!$importLock) echo "marketlens-import still held after 10 minutes; building from the current snapshot\n";
$pdo->beginTransaction();
// One snapshot: every table and the version describe the same data.
$pdo->exec('SET TRANSACTION ISOLATION LEVEL REPEATABLE READ');
$pdo->exec("SELECT pg_advisory_xact_lock(hashtext('marketlens-census-cache'))");
$version = $pdo->query('SELECT max(imported_at_utc) FROM local_imports')->fetchColumn();
if ($importLock) $pdo->query("SELECT pg_advisory_unlock(hashtext('marketlens-import'))");
if ($version === false || $version === null) { fwrite(STDERR, "No imports recorded\n"); exit(2); }
// A pass with no new upload (only Armory reconciles and other writers changed characters) gets a
// version of its own, '<newest import>+<time>', so caches keyed on the version turn over.
$previous = $pdo->query("SELECT CASE WHEN to_regclass('census_cache_meta') IS NOT NULL THEN (SELECT version FROM census_cache_meta LIMIT 1) END")->fetchColumn();
if (is_string($previous) && explode('+', $previous)[0] === $version) $version .= '+' . gmdate('Y-m-d\TH:i:s\Z');

$quote = fn(string $s): string => "'" . str_replace("'", "''", $s) . "'";
$sources = array_keys(GAMES);
$sourceList = implode(', ', array_map($quote, $sources));
$tableExists = fn(string $t): bool => (bool)$pdo->query("SELECT to_regclass({$quote($t)}) IS NOT NULL")->fetchColumn();
$columns = fn(string $t): array => $pdo->query("SELECT column_name FROM information_schema.columns
  WHERE table_schema = current_schema() AND table_name = {$quote($t)} ORDER BY ordinal_position")->fetchAll(PDO::FETCH_COLUMN);
$build = function (string $table, string $select, string $indexes) use ($pdo): void {
  $t = microtime(true);
  $pdo->exec("DROP TABLE IF EXISTS {$table}_next");
  $pdo->exec("CREATE TABLE {$table}_next AS $select");
  foreach (array_filter(explode(';', $indexes)) as $i => $columns)
    $pdo->exec("CREATE INDEX {$table}_next_i$i ON {$table}_next ($columns)");
  $n = $pdo->query("SELECT count(*) FROM {$table}_next")->fetchColumn();
  printf("%-18s %9s rows %6.1fs\n", $table, number_format((int)$n), microtime(true) - $t);
};
$step = function (string $label, string $sql) use ($pdo): int {
  $t = microtime(true);
  $n = $pdo->exec($sql);
  printf("%-34s %9s rows %6.1fs\n", $label, number_format((int)$n), microtime(true) - $t);
  return (int)$n;
};

// What an incremental pass needs to be exact: the same aliases, editions and table shapes as
// the tables it updates, and every change since they were built in census_dirty.
$aliases = collection_aliases();
$fingerprint = md5(json_encode([CENSUS_BUILD_SCHEMA, $sources, $aliases], JSON_THROW_ON_ERROR));
// DDL only when something is missing: even ADD COLUMN IF NOT EXISTS takes an ACCESS EXCLUSIVE lock,
// held until this transaction commits, and every page reads census_cache_meta.
if (!$tableExists('census_cache_meta'))
  $pdo->exec('CREATE TABLE census_cache_meta (version text NOT NULL, built_at timestamptz NOT NULL, fingerprint text)');
elseif (!in_array('fingerprint', $columns('census_cache_meta'), true))
  $pdo->exec('ALTER TABLE census_cache_meta ADD COLUMN fingerprint text');
$tracking = $tableExists('census_dirty');
$why = null;
if (getenv('CENSUS_FULL') === '1') $why = 'CENSUS_FULL=1';
elseif (getenv('CENSUS_INCREMENTAL') !== '1' && !$verify) $why = 'incremental passes are off (CENSUS_INCREMENTAL=1)';
elseif (!$tracking) $why = 'no change tracking (tools/census-dirty-pg.sql)';
elseif ($pdo->query('SELECT fingerprint FROM census_cache_meta LIMIT 1')->fetchColumn() !== $fingerprint)
  $why = 'collection aliases or table shapes changed since the last build';
elseif (!$tableExists('census_datasets') || !$tableExists('census_characters') || !$tableExists('census_sightings') || !$tableExists('census_seen'))
  $why = 'census tables missing';
elseif ($columns('census_characters') !== [...$columns('characters'), 'cgame', 'rn'])
  $why = 'characters columns changed';
elseif ((int)$pdo->query('SELECT count(*) FROM census_datasets x LEFT JOIN datasets d USING (game) WHERE d.source_game IS DISTINCT FROM x.source_game')->fetchColumn() > 0)
  $why = "a collection's edition changed";
elseif ($pdo->query("SELECT 1 FROM census_dirty WHERE game = '*' LIMIT 1")->fetchColumn())
  $why = 'a tracked table was truncated, or tracking was just installed';
$incremental = $why === null;
// Running counts for the four rollups (go-site wcworker install: census_cnt_* tables and functions).
// With them an incremental pass adds and subtracts its changed characters instead of regrouping
// every census character four times; a full build reseeds them from the tables it built.
$counters = getenv('CENSUS_COUNTERS') !== '0' && (bool)$pdo->query("SELECT to_regprocedure('census_cnt_apply(text,text)') IS NOT NULL
  AND to_regprocedure('census_cnt_build_rollups(text,text)') IS NOT NULL AND to_regclass('census_cnt_meta') IS NOT NULL
  AND to_regclass('census_characters_i4') IS NOT NULL")->fetchColumn();

$cg = fn(string $col): string => canonical_game_sql($col);
$latestSelect = 'WITH RECURSIVE g AS (SELECT min(game) game FROM characters
    UNION ALL SELECT (SELECT min(c.game) FROM characters c WHERE c.game > g.game) FROM g WHERE g.game IS NOT NULL)
  SELECT ' . $cg('g.game') . ' game, MAX((SELECT max(c.last_seen) FROM characters c WHERE c.game = g.game)) latest
  FROM g WHERE g.game IS NOT NULL GROUP BY 1';

if ($incremental) {
  // The characters every write since the last build touched, plus every character of a
  // collection that joined datasets since (their rows were outside the edition until now).
  $pdo->exec('CREATE TEMP TABLE cd ON COMMIT DROP AS SELECT DISTINCT game, source_game, character_key FROM census_dirty');
  $pdo->exec('WITH ng AS MATERIALIZED (SELECT d.game FROM datasets d LEFT JOIN census_datasets x ON x.game = d.game WHERE x.game IS NULL)
    INSERT INTO cd SELECT c.game, c.source_game, c.character_key FROM ng CROSS JOIN LATERAL
      (SELECT game, source_game, character_key FROM characters WHERE game = ng.game) c
    UNION SELECT o.game, o.source_game, o.character_key FROM ng CROSS JOIN LATERAL
      (SELECT game, source_game, character_key FROM character_location_observations WHERE game = ng.game) o');
  $changed = (int)$pdo->query('SELECT count(*) FROM (SELECT DISTINCT game, source_game, character_key FROM cd) x')->fetchColumn();
  if ($changed > CENSUS_INCREMENTAL_MAX) { $incremental = false; $why = number_format($changed) . ' changed characters'; }
}

if (!$incremental) {
  echo "full build: $why\n";
  $build('census_characters', implode("\nUNION ALL\n", array_map(
      fn($s) => 'SELECT * FROM ' . census_characters_live_sql($s) . ' x', $sources)),
    'source_game, rn; source_game, cgame; source_game, character_key');
  // Guild pages read one guild's members; without this a merged Forever guild scans every character of each realm it spans.
  $pdo->exec("CREATE INDEX census_characters_next_i3 ON census_characters_next (source_game, cgame, guild) WHERE rn = 1 AND guild <> ''");
  // The census counters' window edges read this one index-only (go-site internal/worker/census SeenIndexCols).
  if ($counters) $pdo->exec('CREATE INDEX census_characters_next_i4 ON census_characters_next (source_game, cgame, last_seen) INCLUDE (game, race, zone, level, rn) WHERE rn = 1');
  $t = microtime(true);
  $pdo->exec('DROP TABLE IF EXISTS census_guilds_next');
  // One row per census game and guild name. A merged Forever guild has a row per collector realm, all
  // with the same id; legacy_id is the pre-merge per-realm id, so old links still resolve.
  $pdo->exec('CREATE TABLE census_guilds_next (source_game text NOT NULL, id text NOT NULL, cgame text NOT NULL, guild text NOT NULL, legacy_id text NOT NULL)');
  $insertGuild = $pdo->prepare('INSERT INTO census_guilds_next VALUES (?, ?, ?, ?, ?)');
  $guildRows = $pdo->query("SELECT DISTINCT source_game, cgame, guild FROM census_characters_next WHERE rn=1 AND TRIM(COALESCE(guild, '')) <> ''");
  $guildCount = 0;
  while ($guild = $guildRows->fetch(PDO::FETCH_ASSOC)) {
    $insertGuild->execute([$guild['source_game'], guild_id($guild['source_game'], $guild['cgame'], $guild['guild']), $guild['cgame'], $guild['guild'],
      guild_legacy_id($guild['source_game'], $guild['cgame'], $guild['guild'])]);
    $guildCount++;
  }
  $pdo->exec('CREATE UNIQUE INDEX census_guilds_next_i0 ON census_guilds_next (source_game, cgame, guild)');
  $pdo->exec('CREATE INDEX census_guilds_next_i1 ON census_guilds_next (source_game, id)');
  $pdo->exec('CREATE INDEX census_guilds_next_i2 ON census_guilds_next (source_game, legacy_id)');
  printf("%-18s %9s rows %6.1fs\n", 'census_guilds', number_format($guildCount), microtime(true) - $t);
  $build('census_sightings', implode("\nUNION ALL\n", array_map(
      fn($s) => "SELECT {$quote($s)}::text source_game, x.* FROM (" . str_replace('d.source_game = ?', "d.source_game = {$quote($s)}",
        census_sightings_live_sql($s)) . ') x', $sources)),
    'source_game, game; source_game, k');
  $build('census_seen', implode("\nUNION ALL\n", array_map(
      fn($s) => "SELECT {$quote($s)}::text source_game, x.* FROM (" . str_replace('d.source_game = ?', "d.source_game = {$quote($s)}",
        seen_sightings_live_sql()) . ') x', $sources)),
    'source_game, k');
  // The incremental passes delete and reinsert rows of these in place; vacuum them sooner than the default 20%.
  foreach (['census_characters', 'census_guilds', 'census_sightings', 'census_seen'] as $table)
    $pdo->exec("ALTER TABLE {$table}_next SET (autovacuum_vacuum_scale_factor = 0.02, autovacuum_analyze_scale_factor = 0.02)");
  $chars = 'census_characters_next';
  $inPlace = ['census_characters', 'census_guilds', 'census_sightings', 'census_seen'];
} else {
  echo 'incremental build: ' . number_format($changed) . " changed characters\n";
  $chars = 'census_characters';
  $inPlace = [];
  $characterCols = $columns('characters');
  $colList = implode(', ', array_map(fn($c) => '"' . $c . '"', $characterCols));
  $xCols = implode(', ', array_map(fn($c) => 'x."' . $c . '"', $characterCols));
  // census_characters: every row of each changed character's partition (its collection, or on
  // connected MoP realms the character), ranked again exactly as census_characters_live_sql() does.
  $pdo->exec("CREATE TEMP TABLE cd_part ON COMMIT DROP AS SELECT DISTINCT source_game,
      CASE WHEN source_game = 'mop-classic' THEN '' ELSE {$cg('game')} END pg, character_key
    FROM cd WHERE source_game IN ($sourceList)");
  $pdo->exec('ANALYZE cd_part');
  // Counters that missed a publish (installed since, or a pass published without them) are
  // rebuilt from census_characters as it was published, before this pass changes it.
  if ($counters && $pdo->query('SELECT version FROM census_cnt_meta LIMIT 1')->fetchColumn() !== $previous) {
    $t = microtime(true);
    $pdo->query("SELECT census_cnt_seed('census_characters')");
    printf("%-34s %9s %6.1fs\n", 'census counters reseeded', '', microtime(true) - $t);
  }
  $step('census_characters deleted', "CREATE TEMP TABLE cd_old ON COMMIT DROP AS WITH del AS (
      DELETE FROM census_characters c USING cd_part p
      WHERE c.source_game = p.source_game AND c.character_key = p.character_key AND (p.pg = '' OR c.cgame = p.pg)
      RETURNING c.*) SELECT * FROM del");
  $pdo->exec("CREATE TEMP TABLE cd_members ON COMMIT DROP AS SELECT game, source_game, character_key FROM cd_old
    UNION SELECT game, source_game, character_key FROM cd WHERE source_game IN ($sourceList)");
  $pdo->exec('ANALYZE cd_members');
  // cd_new: the rows inserted, for the counters (cd_old holds the rows deleted).
  $step('census_characters inserted', "CREATE TEMP TABLE cd_new ON COMMIT DROP AS WITH ins AS (
    INSERT INTO census_characters ($colList, cgame, rn)
    SELECT $xCols, x.cgame, ROW_NUMBER() OVER (PARTITION BY x.source_game,
        CASE WHEN x.source_game = 'mop-classic' THEN '' ELSE x.cgame END, x.character_key
      ORDER BY x.last_seen DESC, x.game COLLATE \"C\")
    FROM (SELECT c0.*, {$cg('c0.game')} cgame FROM characters c0
      JOIN cd_members m ON m.game = c0.game AND m.source_game = c0.source_game AND m.character_key = c0.character_key) x
    RETURNING *) SELECT * FROM ins");
  if ($counters) {
    $t = microtime(true);
    $pdo->query("SELECT census_cnt_apply('cd_old', 'cd_new')");
    printf("%-34s %9s %6.1fs\n", 'census counters updated', '', microtime(true) - $t);
  }

  // census_guilds: the guilds those characters left or joined, kept while any current character has them.
  $t = microtime(true);
  $pdo->exec("CREATE TEMP TABLE cd_guilds ON COMMIT DROP AS
    SELECT source_game, cgame, guild FROM cd_old WHERE rn = 1 AND TRIM(COALESCE(guild, '')) <> ''
    UNION SELECT c.source_game, c.cgame, c.guild FROM census_characters c
      JOIN cd_members m ON m.game = c.game AND m.source_game = c.source_game AND m.character_key = c.character_key
      WHERE c.rn = 1 AND TRIM(COALESCE(c.guild, '')) <> ''");
  $pdo->exec("CREATE TEMP TABLE cd_guild_state ON COMMIT DROP AS SELECT g.source_game, g.cgame, g.guild,
      EXISTS (SELECT 1 FROM census_characters c WHERE c.source_game = g.source_game AND c.cgame = g.cgame
        AND c.guild = g.guild AND c.rn = 1 AND c.guild <> '') live,
      EXISTS (SELECT 1 FROM census_guilds x WHERE x.source_game = g.source_game AND x.cgame = g.cgame AND x.guild = g.guild) listed
    FROM cd_guilds g");
  $gone = $pdo->exec('DELETE FROM census_guilds x USING cd_guild_state s
    WHERE NOT s.live AND x.source_game = s.source_game AND x.cgame = s.cgame AND x.guild = s.guild');
  $insertGuild = $pdo->prepare('INSERT INTO census_guilds (source_game, id, cgame, guild, legacy_id) VALUES (?, ?, ?, ?, ?)');
  $added = 0;
  foreach ($pdo->query('SELECT source_game, cgame, guild FROM cd_guild_state WHERE live AND NOT listed')->fetchAll(PDO::FETCH_ASSOC) as $g) {
    $insertGuild->execute([$g['source_game'], guild_id($g['source_game'], $g['cgame'], $g['guild']), $g['cgame'], $g['guild'],
      guild_legacy_id($g['source_game'], $g['cgame'], $g['guild'])]);
    $added++;
  }
  printf("%-34s %9s rows %6.1fs\n", 'census_guilds -' . number_format($gone) . ' +', number_format($added), microtime(true) - $t);

  // census_sightings: each changed character's census-sweep sightings in its edition (by dataset),
  // ranked again as census_sightings_live_sql() does.
  $pdo->exec("CREATE TEMP TABLE cd_obs ON COMMIT DROP AS SELECT DISTINCT d.source_game s,
      CASE WHEN d.source_game = 'mop-classic' THEN '' ELSE {$cg('cd.game')} END pg, cd.character_key k
    FROM cd JOIN datasets d ON d.game = cd.game WHERE d.source_game IN ($sourceList)");
  $pdo->exec('ANALYZE cd_obs');
  $step('census_sightings deleted', "DELETE FROM census_sightings x USING cd_obs p
    WHERE x.source_game = p.s AND x.k = p.k AND (p.pg = '' OR x.game = p.pg)");
  $step('census_sightings inserted', "INSERT INTO census_sightings (source_game, game, race, cf, t, rn, k)
    SELECT y.s, y.game, y.race, y.cf, y.t, ROW_NUMBER() OVER (PARTITION BY y.s, y.pg, y.k
        ORDER BY y.t DESC, y.ogame COLLATE \"C\", y.sweep_id COLLATE \"C\"), y.k
    FROM (SELECT p.s, p.pg, {$cg('o.game')} game, o.race, o.class_file cf, o.observed_at t, o.game ogame, o.sweep_id, o.character_key k
      FROM cd_obs p
      JOIN character_location_observations o ON o.character_key = p.k
      JOIN datasets d ON d.game = o.game AND d.source_game = p.s
      JOIN population_sweeps s ON s.game = o.game AND s.source_game = o.source_game AND s.sweep_id = o.sweep_id
      JOIN population_sweep_queries q ON q.game = o.game AND q.source_game = o.source_game AND q.sweep_id = o.sweep_id
        AND q.query_index = o.query_index
      WHERE (p.pg = '' OR {$cg('o.game')} = p.pg) AND s.label ILIKE 'census %' AND COALESCE(q.filter, '') NOT ILIKE '%z-%') y");

  // census_seen: each changed character's sighting days in its collection, as seen_sightings_live_sql().
  $pdo->exec("CREATE TEMP TABLE cd_seen ON COMMIT DROP AS SELECT DISTINCT d.source_game s, {$cg('cd.game')} g, cd.character_key k
    FROM cd JOIN datasets d ON d.game = cd.game WHERE d.source_game IN ($sourceList)");
  $pdo->exec('ANALYZE cd_seen');
  $step('census_seen deleted', 'DELETE FROM census_seen x USING cd_seen p WHERE x.source_game = p.s AND x.k = p.k AND x.g = p.g');
  $step('census_seen inserted', "INSERT INTO census_seen (source_game, g, k, dy)
    SELECT p.s, p.g, p.k, x.dy FROM cd_seen p CROSS JOIN LATERAL (
      SELECT o.observed_at / 86400 dy FROM character_location_observations o JOIN datasets d ON d.game = o.game
        WHERE o.character_key = p.k AND d.source_game = p.s AND {$cg('o.game')} = p.g
      UNION SELECT c.first_seen / 86400 FROM characters c JOIN datasets d ON d.game = c.game
        WHERE c.character_key = p.k AND d.source_game = p.s AND {$cg('c.game')} = p.g
      UNION SELECT c.last_seen / 86400 FROM characters c JOIN datasets d ON d.game = c.game
        WHERE c.character_key = p.k AND d.source_game = p.s AND {$cg('c.game')} = p.g) x");
}
if ($verify) {
  // Compare the incrementally updated tables with what a full build computes from this same
  // snapshot, edition by edition, then roll everything back.
  if (!$incremental) { echo "verify: no incremental pass ran ($why)
"; $pdo->rollBack(); exit(1); }
  $bad = 0;
  $diff = function (string $label, string $a, string $b) use ($pdo, &$bad): void {
    $t = microtime(true);
    // Row count plus the sum of a 64-bit hash of every row: compares the two multisets in one
    // streaming pass each, with no sort or hash table (EXCEPT ALL spilled ~16 GB on Retail).
    $fp = fn (string $q): array => $pdo->query("SELECT count(*), coalesce(sum(hashtextextended(x::text, 0)::numeric), 0) FROM ($q) x")->fetch(PDO::FETCH_NUM);
    [$n, $hn] = $fp($a); [$m, $hm] = $fp($b);
    $same = (int) $n === (int) $m && (string) $hn === (string) $hm;
    printf("verify %-28s %10d incremental %10d full %s %6.1fs
", $label, $n, $m, $same ? 'same' : 'DIFFERENT', microtime(true) - $t);
    if (!$same) $bad += max(1, abs((int) $n - (int) $m));
  };
  if ($counters) {
    // The four rollups from the counters as this pass updated them, against a full regroup.
    $build('census_latest', $latestSelect, 'game');
    $pdo->query("SELECT census_cnt_build_rollups('census_latest_next')");
    foreach (census_rollup_selects('census_characters', 'census_latest_next') as $table => $select)
      $diff("rollup $table", "SELECT * FROM {$table}_next", $select);
  }
  foreach ($sources as $s) {
    $diff("characters $s", "SELECT * FROM census_characters WHERE source_game = {$quote($s)}", 'SELECT * FROM ' . census_characters_live_sql($s) . ' x');
    $diff("sightings $s", "SELECT * FROM census_sightings WHERE source_game = {$quote($s)}",
      "SELECT {$quote($s)}::text, x.* FROM (" . str_replace('d.source_game = ?', "d.source_game = {$quote($s)}", census_sightings_live_sql($s)) . ') x');
    $diff("seen $s", "SELECT * FROM census_seen WHERE source_game = {$quote($s)}",
      "SELECT {$quote($s)}::text, x.* FROM (" . str_replace('d.source_game = ?', "d.source_game = {$quote($s)}", seen_sightings_live_sql()) . ') x');
    $diff("guilds $s", "SELECT source_game, cgame, guild FROM census_guilds WHERE source_game = {$quote($s)}",
      "SELECT DISTINCT source_game, cgame, guild FROM census_characters WHERE source_game = {$quote($s)} AND rn = 1 AND TRIM(COALESCE(guild, '')) <> ''");
  }
  $pdo->rollBack();
  printf("verify: %s (%d differing rows), rolled back after %.1fs
", $bad ? 'MISMATCH' : 'identical', $bad, microtime(true) - $started);
  exit($bad ? 1 : 0);
}
// Rows this snapshot covers; later writes stay for the next pass.
if ($tracking) $pdo->exec('DELETE FROM census_dirty');

$build('census_latest', $latestSelect, 'game');
// load_census()'s aggregates, from the census characters just built or updated. The sorts are large
// (every current character); keep them in memory instead of temp files. New tables have no
// statistics yet, and without them the planner picks plans many times slower.
if (!$incremental) $pdo->exec('ANALYZE census_characters_next');
$pdo->exec('ANALYZE census_latest_next');
$pdo->exec("SET LOCAL work_mem = '32MB'");
$rollups = census_rollup_selects($chars, 'census_latest_next');
if ($incremental && $counters) {
  $t = microtime(true);
  $pdo->query("SELECT census_cnt_build_rollups('census_latest_next')");
  printf("%-18s %9s %6.1fs\n", 'rollups (counters)', '', microtime(true) - $t);
} else {
  foreach ($rollups as $table => $select) $build($table, $select, 'source_game');
  if ($counters) {
    $t = microtime(true);
    $pdo->query("SELECT census_cnt_seed('census_characters_next')");
    printf("%-18s %9s %6.1fs\n", 'census counters', 'seeded', microtime(true) - $t);
  }
}
$pdo->exec('RESET work_mem');
$seenTable = $incremental ? 'census_seen' : 'census_seen_next';

// census_seen_rows and census_realm_rows each scan a whole table (~7 minutes apiece on live, most of an
// incremental pass), and nothing on the pages needs them to the minute. Incremental passes keep their last
// build and rebuild them at most every CENSUS_SLOW_HOURS (default 3; 0 = every pass); full builds always do.
$slowHours = (float)(getenv('CENSUS_SLOW_HOURS') === false ? 3 : getenv('CENSUS_SLOW_HOURS'));
$slowStamp = getenv('CENSUS_SLOW_STAMP') ?: '/var/lib/wowcensus/census-slow-tables';
$slowDue = !$incremental || $slowHours <= 0 || !is_file($slowStamp) || time() - filemtime($slowStamp) >= $slowHours * 3600
  || !$tableExists('census_seen_rows') || !$tableExists('census_realm_rows');
$slowTables = $slowDue ? ['census_seen_rows', 'census_realm_rows'] : [];
if (!$slowDue) printf("census_seen_rows, census_realm_rows: built %.1f h ago, next after %g h\n", (time() - filemtime($slowStamp)) / 3600, $slowHours);

// seen_activity()'s two small results per edition, from census_seen.
if ($slowDue) {
$t = microtime(true);
$pdo->exec('DROP TABLE IF EXISTS census_seen_rows_next');
$pdo->exec('CREATE TABLE census_seen_rows_next (source_game text NOT NULL, firsts text NOT NULL, spans text NOT NULL)');
$st = $pdo->prepare('INSERT INTO census_seen_rows_next VALUES (?, ?, ?)');
foreach ($sources as $s) {
  [$firsts, $spans] = seen_activity_rows("SELECT g, k, dy FROM $seenTable WHERE source_game = ?", [$s]);
  $st->execute([$s, json_encode($firsts, JSON_THROW_ON_ERROR), json_encode($spans, JSON_THROW_ON_ERROR)]);
}
$pdo->exec('CREATE INDEX census_seen_rows_next_i0 ON census_seen_rows_next (source_game)');
printf("%-18s %9s rows %6.1fs\n", 'census_seen_rows', count($sources), microtime(true) - $t);
}

// collection_aliases()'s answer, in its own order (canonical_game_sql() builds its CASE from it).
$t = microtime(true);
$pdo->exec('DROP TABLE IF EXISTS census_aliases_next');
// Plain index, no constraints: their names would survive the rename and collide next build.
$pdo->exec('CREATE TABLE census_aliases_next (seq int NOT NULL, old_game text NOT NULL, alias text NOT NULL)');
$st = $pdo->prepare('INSERT INTO census_aliases_next VALUES (?, ?, ?)');
$seq = 0;
foreach ($aliases as $old => $alias) $st->execute([++$seq, $old, $alias]);
$pdo->exec('CREATE INDEX census_aliases_next_i0 ON census_aliases_next (seq)');
printf("%-18s %9s rows %6.1fs\n", 'census_aliases', number_format($seq), microtime(true) - $t);
// Each collection's edition as these tables saw it: an incremental pass needs them unchanged.
$build('census_datasets', 'SELECT game, source_game FROM datasets', 'game');

// realm_explorer_rows() per edition: the realm list groups every character of an edition by home
// realm and region (~50 s live on WoW: Forever, with a 1 GB sort), so pages read these rows instead.
if ($slowDue) {
$t = microtime(true);
$pdo->exec('DROP TABLE IF EXISTS census_realm_rows_next');
$pdo->exec('CREATE TABLE census_realm_rows_next (source_game text NOT NULL, game text NOT NULL, realm text, collection_region text,
  race text, cf text, n bigint NOT NULL, week_count bigint NOT NULL, day_count bigint NOT NULL)');
$pdo->exec("SET LOCAL work_mem = '64MB'");
foreach ($sources as $s) {
  [$sql, $params] = realm_explorer_rows_live_sql($s);
  $st = $pdo->prepare("INSERT INTO census_realm_rows_next SELECT ?::text, x.* FROM ($sql) x");
  $st->execute([$s, ...$params]);
}
$pdo->exec('RESET work_mem');
$pdo->exec('CREATE INDEX census_realm_rows_next_i0 ON census_realm_rows_next (source_game)');
printf("%-18s %9s rows %6.1fs\n", 'census_realm_rows', number_format((int)$pdo->query('SELECT count(*) FROM census_realm_rows_next')->fetchColumn()), microtime(true) - $t);
}

// Item pages look up one item's auction scans; the primary key leads with game, so it can't serve that.
$pdo->exec('CREATE INDEX IF NOT EXISTS local_auction_snapshots_item ON local_auction_snapshots (source_game, item_id)');

if ($dryRun) {
  $pdo->rollBack();
  printf("dry run: rolled back after %.1fs\n", microtime(true) - $started);
  exit(0);
}
foreach ([...$inPlace, 'census_latest', ...array_keys($rollups), ...$slowTables, 'census_aliases', 'census_datasets'] as $table) {
  $pdo->exec("DROP TABLE IF EXISTS $table");
  $pdo->exec("ALTER TABLE {$table}_next RENAME TO $table");
  foreach ($pdo->query("SELECT indexname FROM pg_indexes WHERE tablename = " . $quote($table) . " AND indexname LIKE " . $quote("{$table}_next_i%"))->fetchAll(PDO::FETCH_COLUMN) as $index)
    $pdo->exec("ALTER INDEX $index RENAME TO " . str_replace('_next_i', '_i', $index));
}
$pdo->exec('DELETE FROM census_cache_meta');
if ($counters) {
  $pdo->exec('DELETE FROM census_cnt_meta');
  $pdo->prepare('INSERT INTO census_cnt_meta (version) VALUES (?)')->execute([$version]);
}
$st = $pdo->prepare('INSERT INTO census_cache_meta (version, built_at, fingerprint) VALUES (?, now(), ?)');
$st->execute([$version, $fingerprint]);
$pdo->commit();
if ($slowDue && !@touch($slowStamp)) fwrite(STDERR, "warning: cannot write $slowStamp; census_seen_rows and census_realm_rows rebuild on every pass\n");
// Incremental passes leave the deleted rows behind; vacuum them now so the tables stay their size.
foreach ($incremental ? ['census_characters', 'census_guilds', 'census_sightings', 'census_seen'] : ['census_characters', 'census_latest', 'census_sightings', 'census_seen'] as $table)
  $pdo->exec($incremental ? "VACUUM (ANALYZE) $table" : "ANALYZE $table");
printf("census cache built (%s) for import %s in %.1fs\n", $incremental ? 'incremental' : 'full', $version, microtime(true) - $started);

// The guilds page views, from the tables just published (a fresh process: this one built live).
// ML_CENSUS_PUBLISHED: an import that lands meanwhile must not make the tables look stale.
$env = getenv(); unset($env['ML_NO_CENSUS_CACHE']); $env['ML_CENSUS_PUBLISHED'] = '1';
$proc = proc_open([PHP_BINARY, '-d', 'memory_limit=' . ini_get('memory_limit'), __DIR__ . '/build-guild-views.php'],
  [STDIN, STDOUT, STDERR], $pipes, null, $env);
if (!is_resource($proc) || proc_close($proc) !== 0) fwrite(STDERR, "warning: build-guild-views.php failed; the guilds page builds live\n");

// Every edition's talents and gear pages, packed (talent_page_*, gear_page_*): rebuilt only for
// editions whose Armory fetches, inspects or item caches changed, so most passes skip them all.
$proc = proc_open([PHP_BINARY, '-d', 'memory_limit=' . ini_get('memory_limit'), __DIR__ . '/build-talent-gear.php'],
  [STDIN, STDOUT, STDERR], $pipes, null, $env);
if (!is_resource($proc) || proc_close($proc) !== 0) fwrite(STDERR, "warning: build-talent-gear.php failed; talents and gear pages keep their last build\n");

// The slower extras below keep their last build between runs, so they run after every full build
// and otherwise at most once every CENSUS_EXTRAS_HOURS (default 6; 0 = every pass): with hourly
// passes for Armory changes they would keep the box busy ~35 minutes of every hour.
$extrasHours = (float)(getenv('CENSUS_EXTRAS_HOURS') === false ? 6 : getenv('CENSUS_EXTRAS_HOURS'));
$extrasStamp = getenv('CENSUS_EXTRAS_STAMP') ?: '/var/lib/wowcensus/census-extras';
$extrasDue = !$incremental || $extrasHours <= 0 || !is_file($extrasStamp) || time() - filemtime($extrasStamp) >= $extrasHours * 3600;
if (!$extrasDue) {
  printf("item wearers and Forever race profiles: built %.1f h ago, next after %g h\n", (time() - filemtime($extrasStamp)) / 3600, $extrasHours);
} else {
  // Item pages' wearers per edition (census_item_wearers), from the same published tables.
  $proc = proc_open([PHP_BINARY, '-d', 'memory_limit=' . ini_get('memory_limit'), __DIR__ . '/build-item-wearers.php'],
    [STDIN, STDOUT, STDERR], $pipes, null, $env);
  if (!is_resource($proc) || proc_close($proc) !== 0) fwrite(STDERR, "warning: build-item-wearers.php failed; item pages build their wearers live\n");

  // Forever race pages from every inspected and Armory build (forever_race_profile_*).
  $proc = proc_open([PHP_BINARY, '-d', 'memory_limit=' . ini_get('memory_limit'), __DIR__ . '/build-forever-race-profiles.php'],
    [STDIN, STDOUT, STDERR], $pipes, null, $env);
  if (!is_resource($proc) || proc_close($proc) !== 0) fwrite(STDERR, "warning: build-forever-race-profiles.php failed; Forever race pages keep their last build\n");

  if (!@touch($extrasStamp)) fwrite(STDERR, "warning: cannot write $extrasStamp; these extras run on every pass\n");
}
