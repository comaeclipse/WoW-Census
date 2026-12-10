<script>
const PF = @@data@@;
const CARDS = @@cards@@;
const goldShort = g => g >= 1e6 ? (g / 1e6).toFixed(1) + 'M' : g >= 1e3 ? Math.round(g / 1e3) + 'k' : fmt(g);
const goldMoney = g => `<span class="money"><span>${goldShort(g)}<i class="g"></i></span></span>`;
const v = PF.views.find(v => v.realm === 'all' && v.faction === 'all') || PF.views[0];
const ok = v && !v.empty;
document.getElementById('pfstamp').textContent = ok ? `Scanned: ${v.scanned} · Page generated: ${PF.generated}` : `Page generated: ${PF.generated}`;
const rows = ok ? Object.entries(v.p).sort((a, b) => b[1][2] - a[1][2]) : [];
const max = rows.length ? rows[0][1][2] || 1 : 1;
document.getElementById('pfBoard').innerHTML = rows.length ? rows.map(([s, p], i) => `<tr>
    <td class="rk">${i + 1}</td>
    <td class="trade"><a href="${esc(CARDS[s].url)}">${wowIcon(CARDS[s].icon)}${esc(CARDS[s].name)}</a></td>
    <td class="num">${fmt(p[0])}</td><td class="num">${fmt(p[1])}</td>
    <td class="num">${goldMoney(p[2])}<span class="qbar"><i data-w="${p[2] / max * 100}%"></i></span></td></tr>`).join('')
  : '<tr><td colspan="5" style="padding:14px">No auction scan yet.</td></tr>';
grow(document.getElementById('pfBoard'));
</script>
