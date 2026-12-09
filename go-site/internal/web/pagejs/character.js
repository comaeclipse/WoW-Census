<script>
document.querySelectorAll('.cp-tabs button').forEach(b => b.addEventListener('click', () => {
  document.querySelectorAll('.cp-tabs button').forEach(x => x.classList.toggle('on', x === b));
  document.querySelectorAll('.cp-pane').forEach(p => p.classList.toggle('on', p.id === b.dataset.pane));
}));
(() => {
  const tt = document.getElementById('cp-tt'), QC = ['#9d9d9d', '#fff', '#1eff00', '#0070dd', '#a335ee', '#ff8000', '#e6cc80', '#00ccff'];
  const h = s => String(s).replace(/[&<>"]/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;'}[c]));
  document.querySelectorAll('.cp-slot[data-item]').forEach(el => {
    el.addEventListener('mouseenter', () => {
      const d = JSON.parse(el.dataset.item);
      tt.innerHTML = `<b style="color:${QC[d.q] || '#fff'}">${h(d.n)}</b>` + (d.i ? `<div class="y">Item Level ${d.i}</div>` : '') +
        (d.t ? `<div>${h(d.t)}</div>` : '') + d.l.map(l => `<div class="${/^(Use|Equip|Chance)/.test(l) ? 'g' : ''}">${h(l)}</div>`).join('') +
        d.x.map(x => `<div class="g">${h(x)}</div>`).join('');
      tt.style.display = 'block';
    });
    el.addEventListener('mousemove', ev => {
      tt.style.left = Math.min(ev.clientX + 16, innerWidth - 320) + 'px';
      tt.style.top = Math.max(8, Math.min(ev.clientY + 16, innerHeight - tt.offsetHeight - 8)) + 'px';
    });
    el.addEventListener('mouseleave', () => { tt.style.display = 'none'; });
  });
})();
</script>
