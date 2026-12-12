/* Winter decorations: snow on the logo, lights strung between the header's ornaments, pixel snowfall. */
(function () {
  'use strict';
  var now = new Date(), m = now.getMonth(), d = now.getDate();
  if (!(m === 11 || (m === 0 && d <= 6))) return;
  if (window.wcFestive) return;
  window.wcFestive = true;

  var NS = 'http://www.w3.org/2000/svg';
  var version = (document.querySelector('script[src*="festive.js"]') || {}).src;
  version = version && version.indexOf('?') > 0 ? version.slice(version.indexOf('?')) : '';

  // ---- Snow piled on the logo (logo-snow.svg, made by go-site/tools/logo-snow.py) ----
  var logo = document.querySelector('.header .logo');
  if (logo) {
    var cap = document.createElement('img');
    cap.className = 'logo-snow';
    cap.src = '/wow2008/logo-snow.svg' + version;
    cap.alt = '';
    cap.setAttribute('aria-hidden', 'true');
    logo.appendChild(cap);
  }

  // ---- Lights hanging under the header band ----
  // 2 CSS px per light pixel; the wire dips in 128 px arcs and a bulb hangs every 36 px.
  var U = 2, ARC = 64, STEP = 18;
  var COLORS = ['#ee5b63', '#e9bb50', '#57c78a', '#6aa9f5'];
  var DIM = ['#7e3a40', '#80672f', '#356f50', '#3d5d8a']; // what a bulb shows between blinks
  var header = document.querySelector('.header');
  var lights = null, built = -1;

  function path(parent, fill, d, opacity) {
    var p = document.createElementNS(NS, 'path');
    p.setAttribute('fill', fill);
    p.setAttribute('d', d);
    if (opacity) p.setAttribute('opacity', opacity);
    parent.appendChild(p);
  }
  function wireY(x) { return 2 + Math.round(2 * Math.sin((x % ARC) / ARC * Math.PI)); }

  function buildLights() {
    if (!header) return;
    var width = header.clientWidth;
    if (width === built) return;
    built = width;
    var cols = Math.round(width / U);
    var svg = document.createElementNS(NS, 'svg');
    svg.setAttribute('class', 'xmas-lights');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('focusable', 'false');
    svg.setAttribute('shape-rendering', 'crispEdges');
    svg.setAttribute('width', cols * U);
    svg.setAttribute('height', 15 * U);
    svg.setAttribute('viewBox', '0 0 ' + cols + ' 15');

    var wire = '', sockets = '', shells = '';
    for (var x = 0; x < cols; x++) wire += 'M' + x + ' ' + wireY(x) + 'h1v1h-1z';
    path(svg, '#31533a', wire);
    var bulbs = [];
    for (var bx = 9, i = 0; bx < cols - 4; bx += STEP, i++) {
      var y = wireY(bx);
      sockets += 'M' + (bx - 1) + ' ' + (y + 1) + 'h3v2h-3z';
      shells += 'M' + (bx - 2) + ' ' + (y + 3) + 'h5v4h-1v1h-3v-1h-1z';
      bulbs.push([bx, y, i]);
    }
    path(svg, '#526b47', sockets);
    path(svg, '#17151c', shells);
    bulbs.forEach(function (b) {
      var x = b[0], y = b[1], i = b[2];
      var g = document.createElementNS(NS, 'g');
      g.setAttribute('class', 'bulb');
      g.style.setProperty('--dur', (3.1 + (i % 5) * 0.47).toFixed(2) + 's');
      g.style.setProperty('--delay', (-i * 0.71).toFixed(2) + 's');
      var glass = 'M' + (x - 1) + ' ' + (y + 3) + 'h3v4h-3zM' + x + ' ' + (y + 7) + 'h1v1h-1z';
      path(svg, DIM[i % DIM.length], glass);
      path(g, COLORS[i % COLORS.length], 'M' + (x - 1) + ' ' + (y + 3) + 'h3v4h-3zM' + x + ' ' + (y + 7) + 'h1v1h-1z');
      path(g, '#fff5cc', 'M' + (x - 1) + ' ' + (y + 3) + 'h1v2h-1z', '0.8');
      svg.appendChild(g);
    });
    if (lights) lights.remove();
    lights = svg;
    header.appendChild(svg);
  }

  buildLights();
  var resizeTimer = 0;
  addEventListener('resize', function () {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(function () { buildLights(); sizeSnow(); }, 150);
  });

  // ---- Falling pixel snow ----
  // ?snow=1 shows the motion even where the system asks for reduced motion (for previews).
  var reduce = /[?&]snow=1\b/.test(location.search) ? { matches: false } : matchMedia('(prefers-reduced-motion: reduce)');
  if (!reduce.media) document.documentElement.classList.add('xmas-motion');
  var canvas = document.createElement('canvas'), ctx = canvas.getContext('2d'), flakes = [], last = 0, running = false;
  canvas.className = 'xmas-snowfall';
  canvas.setAttribute('aria-hidden', 'true');
  var PX = 2; // CSS px per canvas pixel

  function flake(top) {
    var r = Math.random(), size = r < 0.5 ? 1 : r < 0.84 ? 2 : r < 0.96 ? 3 : 4;
    return {
      x: Math.random() * canvas.width,
      y: top ? -2 : Math.random() * canvas.height,
      s: size,                            // 2, 4, 6 or 8 CSS px
      v: 5 + size * 3 + Math.random() * 9, // canvas px per second; bigger flakes fall a little faster
      a: size > 1 ? 0.7 + Math.random() * 0.25 : 0.45 + Math.random() * 0.3,
      w: 0.4 + Math.random() * 1.2,       // sway speed
      p: Math.random() * 6.3,
      r: 1.5 + Math.random() * 3          // sway reach
    };
  }
  function sizeSnow() {
    canvas.width = Math.ceil(innerWidth / PX);
    canvas.height = Math.ceil(innerHeight / PX);
    var want = Math.round(innerWidth * innerHeight / 22000);
    while (flakes.length < want) flakes.push(flake(false));
    flakes.length = want;
  }
  function frame(t) {
    if (!running) return;
    var dt = last ? Math.min((t - last) / 1000, 0.1) : 0;
    last = t;
    ctx.clearRect(0, 0, canvas.width, canvas.height);
    for (var i = 0; i < flakes.length; i++) {
      var f = flakes[i];
      f.y += f.v * dt;
      f.p += f.w * dt;
      if (f.y > canvas.height + 2) { flakes[i] = f = flake(true); }
      var fx = Math.round(f.x + Math.sin(f.p) * f.r), fy = Math.round(f.y);
      ctx.fillStyle = 'rgba(40,28,14,' + (f.a * 0.35).toFixed(2) + ')'; // shadow keeps it visible on the parchment panels
      ctx.fillRect(fx + 1, fy + 1, f.s, f.s);
      ctx.fillStyle = 'rgba(255,255,255,' + f.a + ')';
      ctx.fillRect(fx, fy, f.s, f.s);
    }
    requestAnimationFrame(frame);
  }
  function startSnow() {
    if (running || reduce.matches) return;
    if (!canvas.parentNode) document.body.appendChild(canvas);
    sizeSnow();
    running = true;
    last = 0;
    requestAnimationFrame(frame);
  }
  function stopSnow() {
    running = false;
    ctx.clearRect(0, 0, canvas.width, canvas.height);
  }
  if (reduce.addEventListener) reduce.addEventListener('change', function () { reduce.matches ? stopSnow() : startSnow(); });
  startSnow();
})();
