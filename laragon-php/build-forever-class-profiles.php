<?php
declare(strict_types=1);

require __DIR__ . '/src/bootstrap.php';

$pdo = Db::pdo();
$pdo->exec("CREATE TABLE IF NOT EXISTS forever_class_profile_rollup (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  profiles jsonb NOT NULL,
  built_at timestamptz NOT NULL
)");
$pdo->beginTransaction();
$pdo->exec('SET TRANSACTION ISOLATION LEVEL REPEATABLE READ');
if (!$pdo->query("SELECT pg_try_advisory_xact_lock(hashtext('forever-class-profile-rollup'))")->fetchColumn()) {
  $pdo->rollBack();
  exit;
}
$profiles = [];
foreach (FOREVER_CLASS_FILES as $classId => $classFile) {
  $inspects = forever_class_inspect_records($classFile);
  $armory = forever_armory_talent_records($classId);
  $records = merge_talent_records('forever', $inspects, $armory);
  $profile = class_profile(['records' => $records], $classFile, 'forever');
  $profiles[$classFile] = $profile;
  printf("%s %d builds (%d Armory, %d inspected)\n", $classFile, $profile['n'], $profile['sources']['armory'], $profile['sources']['inspect']);
  unset($inspects, $armory, $records);
}
if (!array_sum(array_column($profiles, 'n'))) throw new RuntimeException('No usable Forever builds');
$statement = $pdo->prepare("INSERT INTO forever_class_profile_rollup(singleton,profiles,built_at)
  VALUES (true,CAST(? AS jsonb),transaction_timestamp())
  ON CONFLICT(singleton) DO UPDATE SET profiles=excluded.profiles,built_at=excluded.built_at");
$statement->execute([json_encode($profiles, JSON_THROW_ON_ERROR | JSON_UNESCAPED_UNICODE)]);
$pdo->commit();
printf("Peak memory %.1f MiB\n", memory_get_peak_usage(true) / 1048576);
