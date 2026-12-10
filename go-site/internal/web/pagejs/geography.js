<script>
const TOTAL = @@total@@;
const TYPES = {
  Capital:  { c:'#ffc23a', label:'Capital' },
  End:      { c:'#b06aff', label:'End game' },
  Leveling: { c:'#5ad02a', label:'Leveling' },
  Starting: { c:'#4ab0ff', label:'Starting' }
};
// [name, characters, type, avg level, continent, map x, map y].
const RAW = @@locs@@;
const LOCS = RAW.map(([name, n, type, lvl, continent, x, y], i) => ({ i, name, n, type, lvl, continent, x, y }));
const share = n => (n / TOTAL * 100).toFixed(1) + '%';
const tipOf = l => `${l.name}|${fmt(l.n)} characters · ${share(l.n)}|${TYPES[l.type].label} · average level ${l.lvl}`;

let active = new Set(Object.keys(TYPES)), selected = null;

// ---------- Continent art and interactive population markers ----------
const map = document.getElementById('map');
const MAPS = {
@@maps@@
};
const mapTabs = document.getElementById('map-tabs');
let activeMap = Object.keys(MAPS).sort((a, b) =>
  LOCS.filter(l => l.continent === b).reduce((sum, l) => sum + l.n, 0) -
  LOCS.filter(l => l.continent === a).reduce((sum, l) => sum + l.n, 0))[0];
if (MAPS.P && LOCS.some(l => l.continent === 'P')) activeMap = 'P';
@@retailActive@@
mapTabs.innerHTML = Object.entries(MAPS).map(([key, [label]]) =>
  `<button type="button" data-map="${key}" aria-pressed="false">${label}</button>`).join('');
const radius = n => Math.max(7, Math.min(24, Math.sqrt(n) * .52));
function renderMap() {
  const [label, art] = MAPS[activeMap];
  map.setAttribute('aria-label', `${label} population map`);
  mapTabs.querySelectorAll('button').forEach(b => b.setAttribute('aria-pressed', String(b.dataset.map === activeMap)));
  map.innerHTML = `<image href="${art}" width="1002" height="668" preserveAspectRatio="none"/>` +
    LOCS.filter(l => l.continent === activeMap && l.x != null).sort((a, b) => b.n - a.n).map(l => `
    <g class="mk${l.i === selected ? ' sel' : ''}${active.has(l.type) ? '' : ' dim'}" data-i="${l.i}" data-tip="${esc(tipOf(l))}">
      <circle class="dot" cx="${l.x}" cy="${l.y}" r="${radius(l.n)}" fill="${TYPES[l.type].c}" fill-opacity=".88"/>
      ${l.n >= @@labelMin@@ ? `<text x="${l.x}" y="${l.y - radius(l.n) - 5}" text-anchor="middle">${esc(l.name)}</text>` : ''}
    </g>`).join('');
}
mapTabs.addEventListener('click', e => {
  const button = e.target.closest('button[data-map]');
  if (button) { activeMap = button.dataset.map; renderMap(); }
});
renderMap();

map.addEventListener('click', e => {
  const g = e.target.closest('.mk'); if (g) select(+g.dataset.i, true);
});

// ---------- Type chips ----------
const chips = document.getElementById('chips');
chips.innerHTML = Object.entries(TYPES).map(([k, t]) =>
  `<span class="chip" data-k="${k}"><i style="background:${t.c}"></i>${t.label}</span>`).join('') +
  `<span class="hint">Click a type to show or hide it · click a marker for details</span>`;
chips.addEventListener('click', e => {
  const c = e.target.closest('.chip'); if (!c) return;
  const k = c.dataset.k;
  if (active.has(k) && active.size > 1) active.delete(k); else active.add(k);
  applyFilter();
});
function applyFilter() {
  chips.querySelectorAll('.chip').forEach(c => c.classList.toggle('off', !active.has(c.dataset.k)));
  map.querySelectorAll('.mk').forEach(g => g.classList.toggle('dim', !active.has(LOCS[g.dataset.i].type)));
  page = 1; renderTable();
}

// ---------- Top 16 ----------
const topList = document.getElementById('top');
const top16 = LOCS.slice(0, 16), max = top16[0].n;
// two columns, read down then across
const order = [...Array(8).keys()].flatMap(i => [top16[i], top16[i + 8]]).filter(Boolean);
topList.innerHTML = order.map(l => `<div class="bar" data-tip="${esc(tipOf(l))}" data-i="${l.i}" style="cursor:pointer">
  <span class="lbl" style="color:${TYPES[l.type].c}">${l.i + 1}. ${esc(l.name)}</span>
  <div class="track"><div class="fill" data-w="${l.n / max * 100}%" style="background:${TYPES[l.type].c}"></div></div>
  <span class="val">${fmt(l.n)}</span></div>`).join('');
topList.addEventListener('click', e => { const b = e.target.closest('[data-i]'); if (b) select(+b.dataset.i, true); });
requestAnimationFrame(() => requestAnimationFrame(() =>
  topList.querySelectorAll('[data-w]').forEach(el => el.style.width = el.dataset.w)));

// ---------- Play-style mix ----------
const MIX = @@mix@@;
const mix = document.getElementById('mix');
mix.innerHTML = MIX.map(([k, p]) => `<div style="flex:0 1 0;flex-grow:0;background:${TYPES[k].c}" data-g="${p}"
  data-tip="${TYPES[k].label}|${p}% of recent characters">${p >= 8 ? `${TYPES[k].label} ${p}%` : `${p}%`}</div>`).join('');
requestAnimationFrame(() => requestAnimationFrame(() =>
  mix.querySelectorAll('[data-g]').forEach(d => d.style.flexGrow = d.dataset.g)));

// ---------- Detail table ----------
let sortKey = 'n', sortDir = -1, q = '', page = 1;
const PAGE = 25;
function rows() {
  return LOCS.filter(l => active.has(l.type) && l.name.toLowerCase().includes(q))
    .sort((a, b) => {
      const x = sortKey === 'type' ? TYPES[a.type].label : a[sortKey], y = sortKey === 'type' ? TYPES[b.type].label : b[sortKey];
      return (x > y ? 1 : x < y ? -1 : 0) * sortDir;
    });
}
function renderTable() {
  const all = rows(), shown = all.slice(0, page * PAGE);
  document.querySelectorAll('.ltable th').forEach(th => {
    const base = th.textContent.replace(/[▲▼]/g, '').trim();
    const on = th.dataset.s === sortKey && (sortKey !== 'n' || base === 'Characters');
    th.innerHTML = base + (on ? `<span class="arr">${sortDir < 0 ? '▼' : '▲'}</span>` : '');
  });
  const tb = document.getElementById('lrows');
  tb.innerHTML = shown.length ? shown.map(l => `<tr data-i="${l.i}" class="${l.i === selected ? 'sel' : ''}">
      <td class="rn">${esc(l.name)}</td>
      <td class="num">${fmt(l.n)}</td>
      <td class="num">${share(l.n)}</td>
      <td><span class="ltype"><i style="background:${TYPES[l.type].c}"></i>${TYPES[l.type].label}</span></td>
      <td class="num"><span class="lvl">${l.lvl}</span></td></tr>`).join('')
    : `<tr class="empty"><td colspan="5">No locations match.</td></tr>`;
  const more = document.getElementById('more');
  more.parentElement.hidden = all.length <= PAGE;
  more.textContent = shown.length < all.length ? `Show more (${all.length - shown.length} left) ↓` : 'Show fewer ↑';
}
document.getElementById('more').addEventListener('click', e => {
  e.preventDefault();
  page = rows().length > page * PAGE ? page + 1 : 1;
  renderTable();
});
document.querySelector('.ltable thead').addEventListener('click', e => {
  const k = e.target.closest('th')?.dataset.s; if (!k) return;
  if (k === sortKey) sortDir *= -1; else { sortKey = k; sortDir = k === 'name' || k === 'type' ? 1 : -1; }
  renderTable();
});
document.getElementById('lrows').addEventListener('click', e => {
  const tr = e.target.closest('tr[data-i]'); if (tr) select(+tr.dataset.i, false);
});
document.getElementById('lq').addEventListener('input', e => { q = e.target.value.trim().toLowerCase(); page = 1; renderTable(); });

function select(i, scrollToTable) {
  selected = selected === i ? null : i;
  if (selected != null && LOCS[i].continent) activeMap = LOCS[i].continent;
  renderMap();
  map.querySelectorAll('.mk').forEach(g => g.classList.toggle('sel', +g.dataset.i === selected));
  if (selected != null && !active.has(LOCS[i].type)) { active.add(LOCS[i].type); applyFilter(); }
  // make sure the row is visible
  if (selected != null) {
    const pos = rows().findIndex(l => l.i === selected);
    if (pos >= page * PAGE) page = Math.ceil((pos + 1) / PAGE);
  }
  renderTable();
  if (scrollToTable && selected != null)
    document.querySelector(`#lrows tr[data-i="${selected}"]`)?.scrollIntoView({ behavior: 'smooth', block: 'center' });
}

applyFilter();

</script>
