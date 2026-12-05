/*
 * The wallpaper: the two reaching hands from assets/hands.jpg, redrawn as real
 * ASCII characters so they stay sharp at any screen size.
 *
 * - Static characters are drawn once to an offscreen canvas.
 * - Each frame adds: flickering characters, a glow that follows the mouse, and
 *   "the spark" jumping the gap between the two fingertips. The spark gets
 *   stronger while Uniq is thinking.
 */
(function () {
  'use strict';
  var RAMP = [' ', '.', ':', '-', '=', '+', '*', '#', '%', '@'];
  var NOISE = '01<>/\\|[]{}()=+*#%@&$?!;:';
  var SPARK = ['.', '*', '+', "'", '`', ':', 'x'];

  var canvas, ctx, staticLayer, grid, cell = { w: 6, h: 10 }, origin = { x: 0, y: 0 };
  var animated = true, spark = 0.25, sparkTarget = 0.25, raf = 0, last = 0;
  var flickers = [], particles = [], lit = [];
  var mouse = { x: -9999, y: -9999 };
  var seedCache = [];

  function rnd(i) { // stable pseudo random per cell
    var x = Math.sin(i * 12.9898) * 43758.5453;
    return x - Math.floor(x);
  }

  function charFor(level, i) {
    if (level <= 0) return ' ';
    var r = rnd(i);
    if (r < 0.35) return NOISE.charAt(Math.floor(rnd(i + 7) * NOISE.length));
    return RAMP[Math.min(9, level + (r > 0.85 ? 1 : 0))];
  }

  function shade(level, boost) {
    var v = Math.min(255, Math.round(70 + level * 19 + (boost || 0)));
    return 'rgb(' + v + ',' + v + ',' + v + ')';
  }

  function layout() {
    var W = window.innerWidth, H = window.innerHeight, dpr = Math.min(window.devicePixelRatio || 1, 2);
    canvas.width = Math.round(W * dpr);
    canvas.height = Math.round(H * dpr);
    canvas.style.width = W + 'px';
    canvas.style.height = H + 'px';
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    // Cover the screen, centred on the gap between the fingertips.
    var cw = Math.max(W / grid.cols, (H / grid.rows) * 0.6) * 1.02;
    cell.w = cw;
    cell.h = cw / 0.6;
    var artW = grid.cols * cell.w, artH = grid.rows * cell.h;
    var gapX = ((grid.tipLeft[0] + grid.tipRight[0]) / 2) * cell.w;
    origin.x = Math.round(W / 2 - gapX);
    origin.x = Math.min(0, Math.max(W - artW, origin.x));
    origin.y = Math.round((H - artH) / 2 - H * 0.06);

    staticLayer = document.createElement('canvas');
    staticLayer.width = canvas.width;
    staticLayer.height = canvas.height;
    var s = staticLayer.getContext('2d');
    s.setTransform(dpr, 0, 0, dpr, 0, 0);
    s.fillStyle = '#000';
    s.fillRect(0, 0, W, H);
    s.font = '500 ' + (cell.h * 0.78).toFixed(1) + 'px "IBM Plex Mono", Consolas, monospace';
    s.textBaseline = 'top';
    lit = [];
    for (var r = 0; r < grid.rows; r++) {
      var row = grid.rowsData[r];
      for (var c = 0; c < grid.cols; c++) {
        var lvl = row.charCodeAt(c) - 48;
        if (lvl <= 0) continue;
        var i = r * grid.cols + c;
        var x = origin.x + c * cell.w, y = origin.y + r * cell.h;
        if (x < -cell.w || x > W || y < -cell.h || y > H) continue;
        s.fillStyle = shade(lvl);
        s.fillText(charFor(lvl, i), x, y);
        lit.push(i);
      }
    }
    draw(performance.now(), true);
  }

  function tipPx(tip) {
    return { x: origin.x + tip[0] * cell.w, y: origin.y + tip[1] * cell.h };
  }

  function draw(t, force) {
    if (!canvas) return;
    var W = canvas.width, H = canvas.height;
    ctx.save();
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.drawImage(staticLayer, 0, 0, W, H);
    ctx.restore();
    if (!animated && !force) return;

    var font = '500 ' + (cell.h * 0.78).toFixed(1) + 'px "IBM Plex Mono", Consolas, monospace';
    ctx.font = font;
    ctx.textBaseline = 'top';

    // Flicker: a few lit cells swap to a bright random glyph for a moment.
    if (animated && lit.length) {
      var n = 3 + Math.floor(spark * 10);
      for (var k = 0; k < n; k++) flickers.push({ i: lit[Math.floor(Math.random() * lit.length)], life: 1, ch: NOISE.charAt(Math.floor(Math.random() * NOISE.length)) });
    }
    flickers = flickers.filter(function (f) { return (f.life -= 0.08) > 0; });
    flickers.forEach(function (f) {
      var r = Math.floor(f.i / grid.cols), c = f.i % grid.cols;
      var x = origin.x + c * cell.w, y = origin.y + r * cell.h;
      ctx.fillStyle = '#000';
      ctx.fillRect(x, y, cell.w, cell.h);
      ctx.fillStyle = 'rgba(255,255,255,' + (0.35 + f.life * 0.6).toFixed(2) + ')';
      ctx.fillText(f.ch, x, y);
    });

    // Mouse glow: lit cells near the cursor brighten.
    if (mouse.x > -999) {
      var radius = 7;
      var mc = Math.floor((mouse.x - origin.x) / cell.w), mr = Math.floor((mouse.y - origin.y) / cell.h);
      for (var rr = mr - radius; rr <= mr + radius; rr++) {
        if (rr < 0 || rr >= grid.rows) continue;
        for (var cc = mc - radius * 2; cc <= mc + radius * 2; cc++) {
          if (cc < 0 || cc >= grid.cols) continue;
          var lv = grid.rowsData[rr].charCodeAt(cc) - 48;
          if (lv <= 0) continue;
          var dx = (cc - mc) / 2, dy = rr - mr, d = Math.sqrt(dx * dx + dy * dy);
          if (d > radius) continue;
          var x2 = origin.x + cc * cell.w, y2 = origin.y + rr * cell.h;
          ctx.fillStyle = '#000';
          ctx.fillRect(x2, y2, cell.w, cell.h);
          ctx.fillStyle = shade(lv, 140 * (1 - d / radius));
          ctx.fillText(charFor(lv, rr * grid.cols + cc), x2, y2);
        }
      }
    }

    // The spark between the fingertips.
    spark += (sparkTarget - spark) * 0.06;
    var a = tipPx(grid.tipLeft), b = tipPx(grid.tipRight);
    if (animated && Math.random() < 0.25 + spark * 1.5) {
      particles.push({ p: 0, speed: 0.012 + Math.random() * 0.03 + spark * 0.03, wob: (Math.random() - 0.5) * cell.h * 1.8, ch: SPARK[Math.floor(Math.random() * SPARK.length)] });
    }
    particles = particles.filter(function (q) { return (q.p += q.speed) < 1; });
    ctx.save();
    ctx.shadowColor = 'rgba(255,255,255,' + (0.25 + spark * 0.6).toFixed(2) + ')';
    ctx.shadowBlur = 6 + spark * 14;
    particles.forEach(function (q) {
      var x = a.x + (b.x - a.x) * q.p;
      var y = a.y + (b.y - a.y) * q.p + Math.sin(q.p * Math.PI) * q.wob;
      ctx.fillStyle = 'rgba(255,255,255,' + (0.4 + spark * 0.6 * Math.sin(q.p * Math.PI)).toFixed(2) + ')';
      ctx.fillText(q.ch, x, y);
    });
    // a faint pulse on each fingertip
    var pulse = 0.35 + 0.65 * Math.abs(Math.sin(t / (600 - spark * 350)));
    ctx.fillStyle = 'rgba(255,255,255,' + (pulse * (0.3 + spark * 0.7)).toFixed(2) + ')';
    ctx.fillText('*', a.x, a.y);
    ctx.fillText('*', b.x - cell.w, b.y);
    ctx.restore();
  }

  function loop(t) {
    raf = requestAnimationFrame(loop);
    if (document.hidden) return;
    if (t - last < 1000 / 24) return; // 24 fps is plenty for text
    last = t;
    draw(t);
  }

  var resizeTimer = 0;
  window.UniqWallpaper = {
    init: function (el) {
      if (!window.UNIQ_HANDS) return;
      canvas = el;
      ctx = canvas.getContext('2d');
      grid = window.UNIQ_HANDS;
      layout();
      window.addEventListener('resize', function () {
        clearTimeout(resizeTimer);
        resizeTimer = setTimeout(layout, 80);
      });
      window.addEventListener('pointermove', function (e) { mouse.x = e.clientX; mouse.y = e.clientY; }, { passive: true });
      document.addEventListener('pointerleave', function () { mouse.x = mouse.y = -9999; });
      // Fonts arrive a moment after first paint; redraw once they do.
      if (document.fonts && document.fonts.ready) document.fonts.ready.then(layout);
      raf = requestAnimationFrame(loop);
    },
    setSpark: function (v) { sparkTarget = Math.max(0, Math.min(1, v)); },
    setAnimated: function (on) { animated = !!on; draw(performance.now(), true); },
    redraw: function () { if (canvas) layout(); }
  };
})();
