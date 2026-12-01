<?php
// Pre-compute the Forever race profile pages (race_profile_data() for each race) from every inspected and every
// Armory build, into typed tables. The live model can only hold the 10,000 newest inspections and the 20,000 most
// recent Armory logins in a web worker; this reads one class at a time, as build-forever-class-profiles.php does.
//
//   forever_race_profile_classes  one row per race and class: builds, inspect/Armory split, median level
//   forever_race_profile_specs    its spec counts (pos = the page's order)
//   forever_race_profile_talents  its six most-picked talents
//   forever_race_profile_trees    its average points per tree
//   forever_race_profile_levels   per race, builds per level (the race's overall median)
//   forever_race_profile_meta     when it was built
//
// race_profiles_model('forever') reads these when present.
//
//   php laragon-php/build-forever-race-profiles.php
declare(strict_types=1);

require __DIR__ . '/src/bootstrap.php';

$pdo = Db::pdo();
if ($pdo->getAttribute(PDO::ATTR_DRIVER_NAME) !== 'pgsql') { fwrite(STDERR, "PostgreSQL only\n"); exit(2); }
$started = microtime(true);

$pdo->exec("CREATE TABLE IF NOT EXISTS forever_race_profile_classes (
  race text NOT NULL, class_file text NOT NULL, pos integer NOT NULL, n integer NOT NULL,
  inspect_n integer NOT NULL, armory_n integer NOT NULL, median_level integer,
  PRIMARY KEY (race, class_file))");
$pdo->exec("CREATE TABLE IF NOT EXISTS forever_race_profile_specs (
  race text NOT NULL, class_file text NOT NULL, pos integer NOT NULL, spec text NOT NULL, n integer NOT NULL,
  PRIMARY KEY (race, class_file, pos))");
$pdo->exec("CREATE TABLE IF NOT EXISTS forever_race_profile_talents (
  race text NOT NULL, class_file text NOT NULL, pos integer NOT NULL, name text NOT NULL, pct integer NOT NULL,
  avg_rank numeric(6,1) NOT NULL, max_rank integer NOT NULL, icon text NOT NULL, tree text NOT NULL,
  PRIMARY KEY (race, class_file, pos))");
$pdo->exec("CREATE TABLE IF NOT EXISTS forever_race_profile_trees (
  race text NOT NULL, class_file text NOT NULL, pos integer NOT NULL, tree text NOT NULL, avg_points numeric(6,1) NOT NULL,
  PRIMARY KEY (race, class_file, pos))");
$pdo->exec("CREATE TABLE IF NOT EXISTS forever_race_profile_levels (
  race text NOT NULL, level integer NOT NULL, n integer NOT NULL, PRIMARY KEY (race, level))");
$pdo->exec("CREATE TABLE IF NOT EXISTS forever_race_profile_meta (built_at timestamptz NOT NULL)");

$races = array_map('strval', array_keys(race_profiles()['forever']));
$classes = []; $specs = []; $talents = []; $trees = []; $levels = [];
foreach (FOREVER_CLASS_FILES as $classId => $classFile) {
  $records = merge_talent_records('forever', forever_class_inspect_records($classFile), forever_armory_talent_records($classId));
  foreach ($races as $race) {
    $D = race_profile_data(['records' => $records], $race, 'forever');
    foreach ($D['classes'] as $cf => $c) {
      $classes[] = [$race, (string)$cf, $c['n'], $c['medLv'], $D['sources']['inspect'], $D['sources']['armory']];
      foreach (js_entries($c['spec']) as $i => [$spec, $n]) $specs[] = [$race, (string)$cf, $i, (string)$spec, $n];
      foreach ($c['tal'] as $i => $t) $talents[] = [$race, (string)$cf, $i, (string)$t['name'], $t['pct'], $t['avgRank'], $t['max'], (string)$t['icon'], (string)$t['tree']];
      foreach (js_entries($c['trees']) as $i => [$tree, $avg]) $trees[] = [$race, (string)$cf, $i, (string)$tree, $avg];
    }
    foreach ($records as $r)
      if ($r['race'] === $race && count($r['talents']) && is_int($r['level'])) $levels[$race][(int)$r['level']] = ($levels[$race][(int)$r['level']] ?? 0) + 1;
  }
  printf("%s %d builds (%.1fs, %.0f MiB)\n", $classFile, count($records), microtime(true) - $started, memory_get_usage(true) / 1048576);
  unset($records);
}
if (!$classes) throw new RuntimeException('No usable Forever builds');

// Classes in the page's order: most builds first.
usort($classes, fn($a, $b) => strcmp($a[0], $b[0]) ?: $b[2] <=> $a[2] ?: strcmp($a[1], $b[1]));
$pos = [];
$pdo->beginTransaction();
if (!$pdo->query("SELECT pg_try_advisory_xact_lock(hashtext('forever-race-profiles'))")->fetchColumn()) {
  $pdo->rollBack();
  fwrite(STDERR, "another build-forever-race-profiles.php is writing; skipped\n");
  exit;
}
foreach (['classes', 'specs', 'talents', 'trees', 'levels', 'meta'] as $t) $pdo->exec("DELETE FROM forever_race_profile_$t");
$ins = $pdo->prepare('INSERT INTO forever_race_profile_classes (race,class_file,pos,n,inspect_n,armory_n,median_level) VALUES (?,?,?,?,?,?,?)');
foreach ($classes as [$race, $cf, $n, $med, $inspect, $armory]) {
  $pos[$race] = ($pos[$race] ?? -1) + 1;
  $ins->execute([$race, $cf, $pos[$race], $n, $inspect, $armory, $med]);
}
$ins = $pdo->prepare('INSERT INTO forever_race_profile_specs (race,class_file,pos,spec,n) VALUES (?,?,?,?,?)');
foreach ($specs as $row) $ins->execute($row);
$ins = $pdo->prepare('INSERT INTO forever_race_profile_talents (race,class_file,pos,name,pct,avg_rank,max_rank,icon,tree) VALUES (?,?,?,?,?,?,?,?,?)');
foreach ($talents as $row) $ins->execute($row);
$ins = $pdo->prepare('INSERT INTO forever_race_profile_trees (race,class_file,pos,tree,avg_points) VALUES (?,?,?,?,?)');
foreach ($trees as $row) $ins->execute($row);
$ins = $pdo->prepare('INSERT INTO forever_race_profile_levels (race,level,n) VALUES (?,?,?)');
foreach ($levels as $race => $byLevel) foreach ($byLevel as $level => $n) $ins->execute([$race, $level, $n]);
$pdo->exec('INSERT INTO forever_race_profile_meta (built_at) VALUES (now())');
$pdo->commit();
printf("Forever race profiles: %d race/class rows in %.1fs, peak %.0f MiB\n", count($classes), microtime(true) - $started,
  memory_get_peak_usage(true) / 1048576);
