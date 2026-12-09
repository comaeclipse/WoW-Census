<script>
(function () {
  var nf = function (n) { return n.toLocaleString('en-US'); };

  var scanColumn = document.querySelectorAll('[data-scan-source]');
  var newestScan = document.getElementById('home-last-scan');
  var newestEdition = document.getElementById('home-last-scan-edition');
  function renderScanAge(el) {
    var timestamp = Number(el.dataset.ago);
    if (!Number.isFinite(timestamp) || timestamp <= 0) return;
    var seconds = Math.max(0, Date.now() / 1000 - timestamp);
    var minutes = Math.floor(seconds / 60), hours = Math.floor(seconds / 3600), days = Math.floor(seconds / 86400);
    if ('short' in el.dataset) {
      el.textContent = minutes < 1 ? 'Just now' : hours < 2 ? minutes + ' min' : days < 2 ? hours + ' hrs' : days + ' days';
    } else {
      el.textContent = minutes < 1 ? 'Just now' : hours < 1 ? minutes + ' min ago'
        : days < 1 ? hours + (hours === 1 ? ' hr' : ' hrs') + ' ago' : days + (days === 1 ? ' day' : ' days') + ' ago';
      el.classList.remove('fresh', 'stale', 'ok');
      el.classList.add(seconds < 86400 ? 'fresh' : seconds > 7 * 86400 ? 'stale' : 'ok');
    }
    el.title = new Date(timestamp * 1000).toISOString().replace('T', ' ').slice(0, 19) + ' UTC';
  }
  function refreshScanTimes() {
    fetch('/last-scans.json').then(function (response) {
      if (!response.ok) throw new Error('Scan times unavailable');
      return response.json();
    }).then(function (times) {
      scanColumn.forEach(function (cell) {
        var timestamp = times[cell.dataset.scanSource];
        if (!Number.isSafeInteger(timestamp) || timestamp <= 0) return;
        cell.dataset.ago = timestamp;
        renderScanAge(cell);
        if (timestamp >= Number(newestScan.dataset.ago)) {
          newestScan.dataset.ago = timestamp;
          newestEdition.textContent = cell.parentElement.querySelector('.nm a').textContent;
        }
      });
      renderScanAge(newestScan);
    }).catch(function () {});
  }
  scanColumn.forEach(renderScanAge);
  renderScanAge(newestScan);
  refreshScanTimes();
  setInterval(function () { if (!document.hidden) refreshScanTimes(); }, 30000);
  document.addEventListener('visibilitychange', function () { if (!document.hidden) refreshScanTimes(); });

  // News rotator.
  var slides = [].slice.call(document.querySelectorAll('#hero .slide')), dots = [].slice.call(document.querySelectorAll('#hero .dots button')), cur = 0, timer;
  function go(i) { slides[cur].classList.remove('on'); dots[cur].classList.remove('on'); cur = i; slides[cur].classList.add('on'); dots[cur].classList.add('on'); }
  function tick() { clearInterval(timer); timer = setInterval(function () { go((cur + 1) % slides.length); }, 6000); }
  dots.forEach(function (d, i) { d.onclick = function () { go(i); tick(); }; });
  if (slides.length > 1) tick();

  // The newest shouts, fetched from the shoutbox page (this page is cached; the shoutbox is not).
  var log = document.getElementById('mini-sb');
  function shouts() {
    fetch('/shoutbox/', {credentials: 'same-origin', cache: 'no-store'}).then(function (r) { if (!r.ok) throw r; return r.text(); }).then(function (html) {
      var lines = new DOMParser().parseFromString(html, 'text/html').querySelectorAll('#shoutbox-recent .sb-line');
      if (!lines.length) { log.innerHTML = '<p class="sb-empty">No shouts yet. Be the first!</p>'; return; }
      var stick = log.scrollHeight - log.scrollTop - log.clientHeight < 20 || !log.querySelector('.sb-line');
      log.innerHTML = '';
      [].slice.call(lines, -15).forEach(function (l) {
        var t = l.querySelector('.sb-time');
        if (t && t.dateTime) t.textContent = '[' + new Date(t.dateTime).toTimeString().slice(0, 5) + ']';
        log.appendChild(document.importNode(l, true));
      });
      if (stick) log.scrollTop = log.scrollHeight;
    }).catch(function () { if (!log.querySelector('.sb-line')) log.innerHTML = '<p class="sb-empty">The shoutbox is unavailable right now.</p>'; });
  }
  shouts();
  setInterval(function () { if (!document.hidden) shouts(); }, 30000);

  // Community poll: the tally lives at /poll (this page is cached, so a vote never shows up in its HTML).
  var form = document.getElementById('poll'), res = document.getElementById('poll-res'), err = document.getElementById('poll-err');
  function esc(s) { var d = document.createElement('div'); d.textContent = s; return d.innerHTML; }
  function results(p) {
    var h = '<div class="q">' + esc(p.question) + '</div>';
    p.options.forEach(function (o) {
      var pc = p.total ? Math.round(100 * o.votes / p.total) : 0;
      h += '<div class="pr' + (o.key === p.voted ? ' mine' : '') + '"><span>' + esc(o.label) + '</span><i style="width:' + pc + '%"></i><b>' + pc + '%</b></div>';
    });
    h += '<div class="pv">' + nf(p.total) + (p.total === 1 ? ' vote' : ' votes') + (p.voted ? ' · thanks for voting!' : ' · <a href="#" id="poll-back">Vote</a>') + '</div>';
    res.innerHTML = h;
    form.hidden = true; res.hidden = false;
    var back = document.getElementById('poll-back');
    if (back) back.onclick = function (e) { e.preventDefault(); res.hidden = true; form.hidden = false; };
  }
  function fail(text) { err.textContent = text; err.hidden = false; }
  function poll(opts) {
    return fetch('/poll', Object.assign({credentials: 'same-origin', cache: 'no-store'}, opts)).then(function (r) {
      return r.json().then(function (body) { if (!r.ok) throw new Error(body.error || 'The poll is unavailable right now'); return body; });
    });
  }
  poll().then(function (p) { if (p.voted) results(p); }).catch(function () {});
  document.getElementById('poll-show').onclick = function (e) {
    e.preventDefault();
    poll().then(results).catch(function (x) { fail(x.message); });
  };
  form.onsubmit = function (e) {
    e.preventDefault();
    var pick = form.querySelector('input[name=option]:checked');
    if (!pick) { fail('Pick an answer first.'); return; }
    err.hidden = true;
    form.querySelector('button').disabled = true;
    poll({method: 'POST', body: new URLSearchParams({option: pick.value})}).then(results)
      .catch(function (x) { fail(x.message); }).then(function () { form.querySelector('button').disabled = false; });
  };
})();
</script>
