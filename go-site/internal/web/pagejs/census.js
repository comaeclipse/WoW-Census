<script>
const DATA = @@data@@;
const sum = o => Object.values(o).reduce((a,b)=>a+b,0);
const pct = (n,t) => (n/t*100).toFixed(1) + '%';

// Faction balance: every character seen, including those of no recorded class
const aT = DATA.n.A, hT = DATA.n.H, all = aT + hT;
document.getElementById('aTot').textContent = fmt(aT);
document.getElementById('hTot').textContent = fmt(hT);
const tugA = document.getElementById('tugA'), tugH = document.getElementById('tugH');
tugA.style.width = tugH.style.width = '50%';
tugA.dataset.w = pct(aT, all); tugH.dataset.w = pct(hT, all);
tugA.textContent = pct(aT, all); tugH.textContent = pct(hT, all);
document.getElementById('tugNote').textContent =
  `Alliance leads by ${fmt(aT - hT)} characters (${fmt(all)} shown in total)`;
document.getElementById('totalNote').textContent = fmt(all) + ' characters';
grow(document.querySelector('.tug'));

// Top combos
for (const k of ['A','H']) {
  document.getElementById('top'+k).innerHTML = DATA.top[k].map(([n,c,p],i) => {
    const cls = n.split(' ').pop();
    return `<li><span class="medal m${i+1}">${i+1}</span>
      <div><div class="nm" style="color:${CLASS_COLOR[cls]}">${esc(shortRace(n))}</div>
      <div class="meta">${fmt(c)} characters</div></div>
      <span class="pct">${p}%</span></li>`;
  }).join('');
}

// Roles
if (DATA.roles) {
document.getElementById('roles').innerHTML = DATA.roles.map(([n,p,c]) => {
  const r = 38, C = 2*Math.PI*r;
  return `<div class="role"><div class="orb">
    <svg viewBox="0 0 86 86">
      <circle cx="43" cy="43" r="40" fill="#f8e7b5" stroke="#7a5a20" stroke-width="2"/>
      <circle cx="43" cy="43" r="${r}" fill="none" stroke="#3a2608" stroke-width="7" opacity=".25"/>
      <circle class="arc" cx="43" cy="43" r="${r}" fill="none" stroke="${c}" stroke-width="7"
        stroke-dasharray="0 ${C}" data-d="${C*p/100} ${C}" style="transition:stroke-dasharray 1.1s ease"/>
    </svg><b>${p}%</b></div><span>${n}</span></div>`;
}).join('');
document.getElementById('roleStack').innerHTML = DATA.roles.map(([n,p,c]) =>
  `<div style="width:${p}%;background:${c}" data-tip="${n}|${p}% of characters"></div>`).join('');
requestAnimationFrame(() => requestAnimationFrame(() =>
  document.querySelectorAll('.arc').forEach(a => a.setAttribute('stroke-dasharray', a.dataset.d))));
}

// Bars helper
function bars(el, rows, max, color, fmtTip) {
  el.innerHTML = rows.map(r => {
    const [name, n] = r;
    const fill = r.split
      ? `<div class="fill split" data-w="${n/max*100}%">${r.split.map(([v,c]) =>
          `<i style="width:${v/n*100}%;background:${c}"></i>`).join('')}</div>`
      : `<div class="fill" data-w="${n/max*100}%" style="background:${color(name)}"></div>`;
    return `<div class="bar" data-tip="${esc(shortRace(fmtTip(r)))}">
      <span class="lbl" style="color:${color(name)}">${esc(shortRace(name))}</span>
      <div class="track">${fill}</div><span class="val">${fmt(n)}</span></div>`;
  }).join('');
  grow(el);
}

// Races
const raceShade = { A:['#7ab0ff','#5a90e8','#4a7ad0','#3a64b8','#2e52a0'], H:['#ff7a6a','#e85a48','#d04a3a','#b83a2c','#a02e22'] };
for (const k of ['A','H']) {
  const rows = DATA.race[k], t = rows.reduce((a,r)=>a+r[1],0);
  document.getElementById('race'+k+'T').textContent = fmt(t) + ' characters';
  const shade = Object.fromEntries(rows.map((r,i)=>[r[0], raceShade[k][Math.min(i, 4)]]));
  bars(document.getElementById('race'+k), rows, rows[0][1], n => shade[n],
    ([n,c]) => `${n}|${fmt(c)} characters|${pct(c,t)} of ${k==='A'?'Alliance':'Horde'}`);
}

// Classes
function showClass(k) {
  document.querySelectorAll('#classTabs button').forEach(b => b.classList.toggle('on', b.dataset.k === k));
  const title = document.getElementById('classTitle'), el = document.getElementById('classBars');
  document.getElementById('classLegend').hidden = k !== 'C';
  let rows, t, tip;
  if (k === 'C') {
    rows = Object.keys(CLASS_COLOR).filter(c => DATA.cls.A[c] || DATA.cls.H[c]).map(c => {
      const a = DATA.cls.A[c] || 0, h = DATA.cls.H[c] || 0;
      const r = [c, a+h]; r.split = [[a,'#3a6ad0'],[h,'#c0281a']]; r.a = a; r.h = h; return r;
    }).sort((x,y)=>y[1]-x[1]);
    t = all;
    title.innerHTML = `<span style="color:#ffd75a">Both Factions</span><small>${fmt(t)} characters shown</small>`;
    tip = r => `${r[0]}|${fmt(r[1])} total (${pct(r[1],t)})|Alliance ${fmt(r.a)} · Horde ${fmt(r.h)}`;
  } else {
    rows = Object.entries(DATA.cls[k]).sort((x,y)=>y[1]-x[1]);
    t = sum(DATA.cls[k]);
    const name = k==='A' ? 'Alliance' : 'Horde';
    title.innerHTML = `<span class="${k==='A'?'ally-c':'horde-c'}">${name}</span><small>${fmt(t)} characters shown</small>`;
    tip = ([n,c]) => `${n}|${fmt(c)} characters|${pct(c,t)} of ${name}`;
  }
  bars(el, rows, rows[0][1], n => CLASS_COLOR[n], tip);
}
document.getElementById('classTabs').addEventListener('click', e => {
  if (e.target.dataset.k) showClass(e.target.dataset.k);
});
showClass('A');

</script>
