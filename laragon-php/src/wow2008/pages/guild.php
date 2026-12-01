<?php
namespace Wow2008;
/**
 * Page: one guild's roster
 * Vars: $name, $realm, $faction, $firstSeen, $lastSeen, $generated, $subtitle (strings),
 *       $members (list of [name, level, race, class name, zone, last seen date, Armory page URL or null]),
 *       $classes, $races, $bands (objects: label => characters), $specs (list of [class name, spec, characters]),
 *       $classColor (object: class name => color), $inspected (int), $avgLevel (float), $maxLevel (int), $allianceRaces (list)
 */
?>
  <main class="main">
    <?= component('crumb', ['trail' => [['label' => 'Realm Census', 'url' => url('census')], ['label' => 'Guilds', 'url' => url('guilds')], ['label' => '<' . $name . '>']]]) ?>

    <?= component('banner', ['art' => 'guilds', 'title' => '<' . $name . '>', 'subtitle' => $subtitle . ' · ' . strtoupper($faction), 'subtitle_color' => '#ffd8a0', 'stamp' => 'Last seen: ' . $lastSeen . ' · Page generated: ' . $generated]) ?>

    <div class="tiles">
      <?= component('stat', ['label' => 'Active members', 'value' => fmt(count($members)), 'note' => 'since ' . \GUILD_ACTIVITY_LABEL]) ?>
      <?= component('stat', ['label' => 'Average level', 'value' => (string)$avgLevel, 'note' => 'highest seen ' . $maxLevel]) ?>
      <?= component('stat', ['label' => $armorySpecs ? 'Armory Builds' : 'Inspected', 'value' => fmt($inspected), 'note' => 'members with a known spec']) ?>
      <?= component('stat', ['label' => 'First seen', 'value' => $firstSeen, 'value_style' => 'font-size:15px;line-height:26px', 'note' => 'earliest member sighting']) ?>
    </div>

    <?php component_start('section', ['title' => 'Guild Makeup', 'icon' => 'g', 'sub' => $faction, 'body_class' => 'cols2']) ?>
        <div class="panel"><h5 style="color:#ffd75a">Classes <small>members</small></h5><div class="bars" id="gClass"></div></div>
        <div class="panel"><h5 style="color:#ffd75a">Races <small>members</small></h5><div class="bars" id="gRace"></div></div>
    <?php component_end() ?>

    <?php component_start('section', ['title' => 'Specs & Levels', 'icon' => 'p', 'body_class' => 'cols2']) ?>
        <div class="panel"><h5 style="color:#ffd75a">Specs <small><?= e(fmt($inspected)) ?> <?= $armorySpecs ? 'Armory builds' : 'inspected' ?></small></h5><div class="bars wide" id="gSpec"></div></div>
        <div class="panel"><h5 style="color:#ffd75a">Levels <small>members</small></h5><div class="bars" id="gLevel"></div></div>
    <?php component_end() ?>

    <?php component_start('section', ['title' => 'Roster', 'icon' => 'r']) ?>
        <div class="gtools">
          <input id="mq" type="text" placeholder="Find a member…" aria-label="Find a member">
          <select class="realm-pick" id="mclass" aria-label="Class">
            <option value="">All Classes</option>
          </select>
        </div>
        <table class="rtable mtable">
          <thead><tr>
            <th data-s="0">Name</th>
            <th data-s="1" class="num">Level</th>
            <th data-s="2">Race</th>
            <th data-s="3">Class</th>
            <?php if ($officialRoster): ?><th data-s="7">Realm</th><?php endif; ?>
            <th data-s="4">Zone</th>
            <th data-s="5">Last Seen</th>
          </tr></thead>
          <tbody id="mrows"></tbody>
        </table>
        <div class="pager" id="mpager"></div>
        <p class="tfoot"><?= $officialRoster ? 'Members from the Blizzard roster are shown when a census sighting or Blizzard login is recorded on or after the activity cutoff.' : 'Membership and activity use available census and Armory records.' ?> <?= $armorySpecs ? 'Specs use each character’s active Blizzard Armory build.' : ($officialRoster ? '' : 'Specs come from in-game inspections.') ?></p>
    <?php component_end() ?>

    <div class="source">Guild data from <?= $officialRoster || $armorySpecs ? 'Blizzard Armory and in-game sightings' : 'in-game sightings and inspections' ?> · last member seen <?= e($lastSeen) ?></div>
  </main>

<?php start_section('scripts') ?>
<script>
// name | level | race | class | zone | last seen
const MEMBERS = <?= js($members) ?>;
const CLASSES = <?= js($classes) ?>, RACES = <?= js($races) ?>, BANDS = <?= js($bands) ?>;
const SPECS = <?= js($specs) ?>;
const armorySpecs = <?= js($armorySpecs) ?>;
const COLOR = <?= js($classColor) ?>;
const ALLIANCE_RACES = <?= js($allianceRaces) ?>;
const PER = 50;

// ---------- Breakdowns ----------
function countBars(el, rows, tip, cap) {
  if (!rows.length) { el.innerHTML = '<p class="tfoot" style="color:#a8a8a8">No data available yet.</p>'; return; }
  const rest = cap && rows.length > cap ? [...rows].sort((a, b) => b[1] - a[1]).slice(cap) : [];
  if (rest.length) rows = rows.filter(r => !rest.includes(r));
  const max = Math.max(...rows.map(r => r[1]));
  el.innerHTML = rows.map(([n, c, col]) => `<div class="bar" data-tip="${esc(shortRace(n))}|${fmt(c)} ${c === 1 ? 'character' : 'characters'}|${tip(c)}">
    <span class="lbl" style="color:${col}">${esc(shortRace(n))}</span>
    <div class="track"><div class="fill" data-w="${c / max * 100}%" style="background:${col}"></div></div>
    <span class="val">${fmt(c)}</span></div>`).join('')
    + (rest.length ? `<p class="tfoot" style="color:#a8a8a8">+ ${fmt(rest.length)} more (${fmt(rest.reduce((a, r) => a + r[1], 0))} characters)</p>` : '');
  grow(el);
}
const total = MEMBERS.length, pct = c => (c / total * 100).toFixed(1) + '% of members seen';
countBars(document.getElementById('gClass'), Object.entries(CLASSES).map(([n, c]) => [n, c, COLOR[n]]), pct);
countBars(document.getElementById('gRace'), Object.entries(RACES).map(([n, c]) => [n, c, ALLIANCE_RACES.includes(n) ? '#6fa8ff' : '#ff6a5a']), pct);
countBars(document.getElementById('gLevel'), Object.entries(BANDS).map(([n, c]) => ['Level ' + n, c, '#c9a050']), pct, 15);
const inspected = SPECS.reduce((a, s) => a + s[2], 0);
countBars(document.getElementById('gSpec'), SPECS.map(([cls, spec, c]) => [`${spec} ${cls}`, c, COLOR[cls]]),
  c => (c / inspected * 100).toFixed(1) + (armorySpecs ? '% of members with an Armory build' : '% of inspected members'), 15);

// ---------- Roster ----------
const mclass = document.getElementById('mclass');
mclass.insertAdjacentHTML('beforeend', Object.keys(CLASSES).sort().map(c => `<option>${esc(c)}</option>`).join(''));
let q = '', cls = '', sortKey = 1, sortDir = -1, page = 0;

function rows() {
  return MEMBERS.filter(m => (!cls || m[3] === cls) && m[0].toLowerCase().includes(q))
    .sort((a, b) => {
      const x = a[sortKey] ?? '', y = b[sortKey] ?? '';
      return (x > y ? 1 : x < y ? -1 : 0) * sortDir || a[0].localeCompare(b[0]);
    });
}
function render() {
  const list = rows(), pages = Math.max(1, Math.ceil(list.length / PER));
  page = Math.min(page, pages - 1);
  document.querySelectorAll('.mtable th').forEach(th => {
    th.innerHTML = th.textContent.replace(/[▲▼]/g, '').trim() + (+th.dataset.s === sortKey ? `<span class="arr">${sortDir < 0 ? '▼' : '▲'}</span>` : '');
  });
  const tb = document.getElementById('mrows');
  tb.innerHTML = list.length ? list.slice(page * PER, page * PER + PER).map(([n, lvl, race, c, zone, seen, href, realm]) => `<tr>
      <td><span class="rn">${href ? `<a href="${esc(href)}">${esc(n)}</a>` : esc(n)}</span></td>
      <td class="num">${lvl ?? '—'}</td>
      <td>${race ? esc(shortRace(race)) : '—'}</td>
      <td><span class="tc" style="color:${COLOR[c] ?? '#5a2a00'}">${c ? esc(c) : '—'}</span></td>
      <?php if ($officialRoster): ?><td>${realm ? esc(realm) : '—'}</td><?php endif; ?>
      <td>${zone ? esc(zone) : '—'}</td>
      <td>${seen ?? '—'}</td></tr>`).join('')
    : `<tr class="empty"><td colspan="<?= $officialRoster ? 7 : 6 ?>">No members match these filters.</td></tr>`;

  const pg = document.getElementById('mpager');
  let html = `<button data-p="${page - 1}" ${page === 0 ? 'disabled' : ''}>«</button>`;
  for (let i = 0; i < pages; i++) html += `<button data-p="${i}" class="${i === page ? 'on' : ''}">${i + 1}</button>`;
  html += `<button data-p="${page + 1}" ${page >= pages - 1 ? 'disabled' : ''}>»</button>`;
  const from = list.length ? page * PER + 1 : 0, to = Math.min(list.length, page * PER + PER);
  html += `<span class="info">Showing ${from}–${to} of ${list.length}</span>`;
  pg.innerHTML = html;
}
document.querySelector('.mtable thead').addEventListener('click', e => {
  const th = e.target.closest('th'); if (!th) return;
  const k = +th.dataset.s;
  if (k === sortKey) sortDir *= -1; else { sortKey = k; sortDir = k === 1 || k === 5 ? -1 : 1; }
  page = 0; render();
});
document.getElementById('mpager').addEventListener('click', e => {
  const p = e.target.dataset.p; if (p == null || e.target.disabled) return;
  page = +p; render();
  document.querySelector('.mtable').scrollIntoView({ behavior: 'smooth', block: 'start' });
});
document.getElementById('mq').addEventListener('input', e => { q = e.target.value.trim().toLowerCase(); page = 0; render(); });
mclass.addEventListener('change', () => { cls = mclass.value; page = 0; render(); });
render();
</script>
<?php end_section() ?>
