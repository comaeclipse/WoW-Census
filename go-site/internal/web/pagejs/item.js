<script>
const IT = @@data@@;
const NAME = @@itemName@@;
// One point per market and scanned day; markets are region + ruleset + faction ("US PvE · Alliance").
const SC = IT.points.map(p => ({ k: p[0], fac: IT.markets[p[0]][1], t: p[1], qty: p[2], lo: p[3], med: p[4] }));
const label = s => IT.markets[s.k][0];
const key = s => s.k;

function money(cu) {
  const g = Math.floor(cu / 10000), s = Math.floor(cu / 100) % 100, c = cu % 100;
  const parts = [];
  if (g) parts.push(`<span>${fmt(g)}<i class="g"></i></span>`);
  if (s || (g && c)) parts.push(`<span>${s}<i class="s"></i></span>`);
  if (c && !g) parts.push(`<span>${c}<i class="c"></i></span>`);
  if (!parts.length) parts.push(`<span>0<i class="c"></i></span>`);
  return `<span class="money">${parts.join('')}</span>`;
}
// Plain-text price for tooltips and axis labels.
const coins = cu => { const g = Math.floor(cu / 10000), s = Math.floor(cu / 100) % 100, c = cu % 100;
  return g ? `${fmt(g)}g${s ? ' ' + s + 's' : ''}` : s ? `${s}s${c ? ' ' + c + 'c' : ''}` : `${c}c`; };
const day = t => new Date(t * 1000).toISOString().slice(0, 10);
const stamp = t => new Date(t * 1000).toISOString().slice(0, 16).replace('T', ' ');
function chg(now, prev) {
  if (prev == null) return '<span class="chg none" title="No earlier scan to compare">—</span>';
  if (!prev) return '<span class="chg up">NEW</span>';
  const p = Math.round((now - prev) / prev * 100);
  return p === 0 ? '<span class="chg flat">0%</span>' : `<span class="chg ${p > 0 ? 'up' : 'dn'}">${p > 0 ? '+' : ''}${p}%</span>`;
}

// One series per market, in faction colours.
const series = {};
SC.forEach(s => (series[key(s)] ||= { k: s.k, fac: s.fac, pts: [] }).pts.push(s));
const lastScan = k => IT.lastScan[k];
const PAL = { Alliance: ['#5aa0ff', '#9cc8ff', '#2f6ad0'], Horde: ['#ff5a4a', '#ffa090', '#c02a18'], Neutral: ['#ffd75a', '#e0b040', '#fff0a0'] };
const used = {};
Object.values(series).forEach(sr => { const i = used[sr.fac] = (used[sr.fac] ?? -1) + 1; sr.color = PAL[sr.fac][i % 3]; });
const latest = Object.values(series).map(sr => ({ ...sr.pts[sr.pts.length - 1], prev: sr.pts.length > 1 ? sr.pts[sr.pts.length - 2] : null, color: sr.color }));

// Retail lists every realm as its own market; past a handful, the charts start from one combined line
// (each day: every realm's latest scan from the last 3 days, quantities summed, lowest the minimum,
// median weighted by quantity) and the dropdown picks a single realm.
const MANY = Object.keys(series).length > 8;
const ALL = MANY ? (() => {
  const srs = Object.values(series);
  const pts = [...new Set(SC.map(s => s.t))].sort((a, b) => a - b).map(t => {
    const rows = srs.map(sr => { let r = null; for (const p of sr.pts) if (p.t <= t && p.t > t - 3 * 86400) r = p; return r; }).filter(Boolean);
    const qty = rows.reduce((a, r) => a + r.qty, 0);
    rows.sort((a, b) => a.med - b.med);
    let med = rows[rows.length - 1].med, acc = 0;
    for (const r of rows) if ((acc += r.qty) * 2 >= qty) { med = r.med; break; }
    return { k: '*', fac: 'Neutral', t, qty, lo: Math.min(...rows.map(r => r.lo)), med, n: rows.length };
  });
  IT.markets['*'] = [`All ${srs.length} realms`, 'Neutral'];
  IT.lastScan['*'] = Math.max(...Object.values(IT.lastScan));
  return { k: '*', fac: 'Neutral', pts, color: '#ffd75a' };
})() : null;

// Region + ruleset ("US PvE") without the faction; the chart dropdown filters on it.
const groupOf = k => k.split('|')[0];
const groupLabel = k => IT.markets[k][0].replace(/ · (Alliance|Horde|Neutral)$/, '');
let pick = '';

function chart(el, title, field, fmtAxis, fmtTip, withLow) {
  const W = 440, H = 210, L = 54, R = 10, T = 22, B = 26;
  const pts = ALL && !pick ? ALL.pts : SC.filter(s => !pick || groupOf(s.k) === pick);
  const srs = ALL && !pick ? [ALL] : Object.values(series).filter(sr => !pick || groupOf(sr.k) === pick);
  const ts = pts.map(s => s.t), t0 = Math.min(...ts), t1 = Math.max(...ts);
  const vals = pts.flatMap(s => withLow ? [s[field], s.lo] : [s[field]]);
  let v1 = Math.max(...vals) * 1.1 || 1, v0 = 0;
  const x = t => t1 === t0 ? L + (W - L - R) / 2 : L + (t - t0) / (t1 - t0) * (W - L - R);
  const y = v => T + (1 - (v - v0) / (v1 - v0)) * (H - T - B);
  let g = `<text class="ttl" x="${L}" y="13">${title}</text>`;
  for (let i = 0; i <= 4; i++) { const v = v0 + (v1 - v0) * i / 4, yy = y(v);
    g += `<line class="grid" x1="${L}" x2="${W - R}" y1="${yy}" y2="${yy}"/><text x="${L - 6}" y="${yy + 3}" text-anchor="end">${fmtAxis(v)}</text>`; }
  const days = [...new Set(pts.map(s => day(s.t)))];
  const tickDays = days.length <= 6 ? days : days.filter((_, i) => i % Math.ceil(days.length / 6) === 0);
  tickDays.forEach(d => { const t = Date.parse(d + 'T12:00:00Z') / 1000; const xx = t1 === t0 ? x(t0) : Math.min(Math.max(x(t), L), W - R);
    const anchor = xx > W - R - 16 ? 'end' : xx < L + 16 ? 'start' : 'middle';
    g += `<text x="${xx}" y="${H - 8}" text-anchor="${anchor}">${d.slice(5)}</text>`; });
  srs.forEach(sr => {
    const p = sr.pts;
    if (withLow && p.length > 1) g += `<polyline fill="none" stroke="${sr.color}" stroke-width="1.5" stroke-dasharray="4 3" opacity=".55" points="${p.map(s => `${x(s.t)},${y(s.lo)}`).join(' ')}"/>`;
    if (p.length > 1) g += `<polyline fill="none" stroke="${sr.color}" stroke-width="2.5" points="${p.map(s => `${x(s.t)},${y(s[field])}`).join(' ')}"/>`;
    p.forEach(s => g += `<circle cx="${x(s.t)}" cy="${y(s[field])}" r="4.5" fill="${sr.color}" stroke="#000" stroke-width="1.5" style="cursor:pointer"
      data-tip="${esc(label(s))}|${day(s.t)}|${fmtTip(s)}${s.n ? `|${s.n} realm${s.n === 1 ? '' : 's'} scanned` : ''}"/>`);
  });
  const legend = srs.map(sr => `<span><i style="background:${sr.color}"></i>${esc(label(sr))}</span>`).join('') +
    (withLow ? '<span><span class="lo"></span>lowest listing</span>' : '');
  el.innerHTML = `<svg viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(title)}">${g}</svg><div class="it-legend">${legend}</div>` +
    (srs.every(sr => sr.pts.length < 2) ? '<div class="it-one">One day of scans so far — the lines appear once this item is seen on another day.</div>' : '');
}

function charts() {
  chart(document.getElementById('itPrice'), 'Median unit price', 'med', v => coins(Math.round(v)),
    s => `Median ${coins(s.med)}|Lowest ${coins(s.lo)}|${fmt(s.qty)} listed`, true);
  chart(document.getElementById('itQty'), 'Units listed', 'qty', v => v >= 1e3 ? (v / 1e3).toFixed(v >= 1e4 ? 0 : 1) + 'k' : fmt(Math.round(v)),
    s => `${fmt(s.qty)} listed|Median ${coins(s.med)}`, false);
}

function render() {
  const groups = {};
  Object.keys(series).forEach(k => groups[groupOf(k)] ||= groupLabel(k));
  const sel = document.getElementById('itPick');
  if (MANY) { sel.closest('label').firstChild.textContent = 'Realm '; sel.options[0].text = 'All realms combined'; }
  Object.entries(groups).sort((a, b) => a[1].localeCompare(b[1])).forEach(([g, l]) => sel.add(new Option(l, g)));
  if (Object.keys(groups).length < 2) sel.closest('label').style.display = 'none';
  sel.onchange = () => { pick = sel.value; charts(); };
  charts();

  const tbl = (title, sub, head, rows) => `<div class="ahwin"><div class="wt">${title}<small>${sub}</small></div>
    <table class="ahtable"><thead><tr>${head.map(([h, n]) => `<th class="${n ? 'num' : ''}">${h}</th>`).join('')}</tr></thead><tbody>${rows}</tbody></table></div>`;
  const sw = c => `<i style="display:inline-block;width:9px;height:9px;border-radius:50%;margin-right:6px;background:${c};border:1px solid #000"></i>`;
  const SHOWN = 10;
  const row = (s, i) => `<tr${MANY && i >= SHOWN ? ' class="it-more" hidden' : ''}${s.k === '*' ? ' style="font-weight:bold"' : ''}><td>${MANY ? '' : sw(s.color)}${esc(label(s))}</td><td class="num">${fmt(s.qty)}</td>
      <td class="num">${chg(s.qty, s.prev ? s.prev.qty : null)}</td><td class="num">${money(s.lo)}</td><td class="num">${money(s.med)}</td><td class="num">${day(lastScan(s.k))}</td></tr>`;
  const rows = [...latest].sort((a, b) => b.qty - a.qty).map(row).join('');
  const allNow = ALL ? row({ ...ALL.pts[ALL.pts.length - 1], prev: ALL.pts.length > 1 ? ALL.pts[ALL.pts.length - 2] : null }, -1) : '';
  const now = document.getElementById('itNow');
  now.innerHTML = tbl('Current Listings', MANY ? `latest scan per realm · ${latest.length} realms, most listed first`
      : @@marketScope@@,
    [[MANY ? 'Realm' : 'Market'], ['Qty', 1], ['Change', 1], ['Lowest', 1], ['Median', 1], ['Scanned', 1]], allNow + rows) +
    (MANY && latest.length > SHOWN ? `<p class="tfoot"><a href="#" id="itMore">Show all ${latest.length} realms</a></p>` : '');
  const more = document.getElementById('itMore');
  if (more) more.onclick = e => {
    e.preventDefault();
    const open = more.dataset.open !== '1';
    now.querySelectorAll('.it-more').forEach(tr => tr.hidden = !open);
    more.dataset.open = open ? '1' : '';
    more.textContent = open ? `Show the top ${SHOWN} only` : `Show all ${latest.length} realms`;
  };
}
if (SC.length) render();
// The worn-by bars grow in like the other charts.
grow(document.querySelector('.main'));
</script>
