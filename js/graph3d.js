/*
 * Graph3D: a small, dependency-free 3D force graph on a 2D canvas.
 *
 * Mouse / touch:
 *   drag a node        -> moves it; linked nodes follow on springs; it stays put
 *   drag empty space   -> rotate in 3D
 *   right-drag / shift -> pan
 *   wheel / pinch      -> zoom
 *   click node         -> select (highlights it and its links, fades the rest)
 *   double-click node  -> focus: show only it and its neighbours
 *   hover              -> tooltip with name and short description
 * Keyboard (canvas focused): arrows rotate, + and - zoom, 0 resets, Esc clears.
 */
(function () {
  'use strict';

  var STYLE = {
    you:      { r: 15, fill: '#ffffff', stroke: '#ffffff', label: '#ffffff' },
    machine:  { r: 10, fill: '#e8e8e8', stroke: '#ffffff', label: '#e8e8e8' },
    project:  { r: 9,  fill: null, stroke: '#e8e8e8', label: '#e8e8e8' },
    topic:    { r: 8,  fill: null, stroke: '#b5b5b5', label: '#cfcfcf' },
    person:   { r: 8,  fill: '#9a9a9a', stroke: '#e8e8e8', label: '#e8e8e8' },
    preference:{ r: 6, fill: '#6f6f6f', stroke: '#9a9a9a', label: '#bdbdbd' },
    fact:     { r: 5,  fill: '#7d7d7d', stroke: '#7d7d7d', label: '#a8a8a8' },
    chat:     { r: 8,  fill: null, stroke: '#d0d0d0', label: '#d6d6d6' },
    folder:   { r: 9,  fill: null, stroke: '#e8e8e8', label: '#e8e8e8' },
    file:     { r: 6,  fill: '#8a8a8a', stroke: '#bdbdbd', label: '#bdbdbd' },
    'function': { r: 4, fill: '#5d5d5d', stroke: '#8a8a8a', label: '#9a9a9a' },
    target:   { r: 12, fill: '#ffffff', stroke: '#ffffff', label: '#ffffff' },
    port:     { r: 6,  fill: '#8a8a8a', stroke: '#bdbdbd', label: '#cfcfcf' },
    service:  { r: 7,  fill: null, stroke: '#bdbdbd', label: '#cfcfcf' },
    high:     { r: 9,  fill: '#ff5c5c', stroke: '#ff8a80', label: '#ff8a80' },
    medium:   { r: 8,  fill: '#ffb547', stroke: '#ffc266', label: '#ffc266' },
    low:      { r: 7,  fill: null, stroke: '#9ab0c8', label: '#9ab0c8' },
    info:     { r: 6,  fill: null, stroke: '#7d7d7d', label: '#a8a8a8' }
  };
  var DEFAULT_STYLE = { r: 6, fill: '#8a8a8a', stroke: '#bdbdbd', label: '#bdbdbd' };

  function Graph3D(container, opts) {
    opts = opts || {};
    this.el = container;
    this.onSelect = opts.onSelect || function () {};
    this.onFocus = opts.onFocus || function () {};
    this.canvas = document.createElement('canvas');
    this.canvas.className = 'g3d-canvas';
    this.canvas.tabIndex = 0;
    this.canvas.setAttribute('role', 'application');
    this.canvas.setAttribute('aria-label', 'Knowledge graph. Drag to rotate, scroll to zoom, arrow keys rotate, plus and minus zoom.');
    this.tip = document.createElement('div');
    this.tip.className = 'g3d-tip';
    this.tip.hidden = true;
    container.appendChild(this.canvas);
    container.appendChild(this.tip);
    this.ctx = this.canvas.getContext('2d');
    this.nodes = []; this.links = []; this.byId = {};
    this.cam = { yaw: 0.6, pitch: -0.25, dist: 620, panX: 0, panY: 0 };
    this.camTarget = null;
    this.alpha = 1;
    this.selected = null; this.hovered = null; this.focusId = null;
    this.autoRotate = true; this.lastInput = 0;
    this.stats = { fps: 0, frameMs: 0, frames: 0 };
    this._fpsT = performance.now(); this._fpsN = 0;
    this._bind();
    this._resize();
    var self = this;
    this._ro = new ResizeObserver(function () { self._resize(); });
    this._ro.observe(container);
    this._raf = requestAnimationFrame(function f(t) { if (self._dead) return; self._raf = requestAnimationFrame(f); self._frame(t); });
  }

  Graph3D.STYLE = STYLE;

  Graph3D.prototype.setData = function (nodes, links) {
    var self = this, old = this.byId;
    this.byId = {};
    this.nodes = nodes.map(function (n, i) {
      var o = old[n.id];
      var node = Object.assign({}, n);
      if (o) { node.x = o.x; node.y = o.y; node.z = o.z; node.vx = o.vx; node.vy = o.vy; node.vz = o.vz; node.pinned = o.pinned; }
      else {
        // spread on a sphere, so the first frames already look 3D
        var phi = Math.acos(1 - 2 * (i + 0.5) / Math.max(1, nodes.length)), th = Math.PI * (1 + Math.sqrt(5)) * i;
        var rad = 120 + Math.random() * 80;
        node.x = rad * Math.sin(phi) * Math.cos(th); node.y = rad * Math.cos(phi); node.z = rad * Math.sin(phi) * Math.sin(th);
        node.vx = node.vy = node.vz = 0;
      }
      node.deg = 0;
      self.byId[node.id] = node;
      return node;
    });
    this.links = links.filter(function (l) { return self.byId[l.source] && self.byId[l.target]; }).map(function (l) {
      self.byId[l.source].deg++; self.byId[l.target].deg++;
      return { source: self.byId[l.source], target: self.byId[l.target], label: l.label || '' };
    });
    if (this.selected && !this.byId[this.selected]) this.select(null);
    if (this.focusId && !this.byId[this.focusId]) this.clearFocus();
    this.alpha = 1;
  };

  Graph3D.prototype.neighbours = function (id) {
    var out = {};
    this.links.forEach(function (l) {
      if (l.source.id === id) out[l.target.id] = true;
      if (l.target.id === id) out[l.source.id] = true;
    });
    return out;
  };

  Graph3D.prototype._visible = function (n) {
    if (!this.focusId) return true;
    return n.id === this.focusId || !!this._focusSet[n.id];
  };

  Graph3D.prototype.select = function (id, silent) {
    this.selected = id && this.byId[id] ? id : null;
    this._selSet = this.selected ? this.neighbours(this.selected) : null;
    if (!silent) this.onSelect(this.selected ? this.byId[this.selected] : null);
  };

  Graph3D.prototype.focus = function (id) {
    if (!this.byId[id]) return;
    this.focusId = id;
    this._focusSet = this.neighbours(id);
    this.select(id);
    this.centerOn(id);
    this.onFocus(this.byId[id]);
  };

  Graph3D.prototype.clearFocus = function () {
    this.focusId = null; this._focusSet = null;
    this.onFocus(null);
  };

  Graph3D.prototype.centerOn = function (id) {
    var n = this.byId[id];
    if (!n) return;
    var p = this._rot(n);
    this.camTarget = { panX: -p.x * (this.cam.dist / (this.cam.dist + p.z)) * 0.9, panY: -p.y * (this.cam.dist / (this.cam.dist + p.z)) * 0.9, dist: Math.max(260, this.cam.dist * 0.75) };
  };

  Graph3D.prototype.reset = function () {
    this.nodes.forEach(function (n) { n.pinned = false; });
    this.camTarget = { yaw: 0.6, pitch: -0.25, dist: 620, panX: 0, panY: 0 };
    this.clearFocus();
    this.select(null);
    this.alpha = 1;
  };

  Graph3D.prototype.zoom = function (factor) {
    this.cam.dist = Math.max(120, Math.min(3000, this.cam.dist * factor));
    this._touch();
  };
  Graph3D.prototype.rotate = function (dyaw, dpitch) {
    this.cam.yaw += dyaw;
    this.cam.pitch = Math.max(-1.45, Math.min(1.45, this.cam.pitch + (dpitch || 0)));
    this._touch();
  };
  Graph3D.prototype.setAutoRotate = function (on) { this.autoRotate = !!on; };
  Graph3D.prototype.destroy = function () {
    this._dead = true;
    cancelAnimationFrame(this._raf);
    this._ro.disconnect();
    window.removeEventListener('pointermove', this._onMove);
    window.removeEventListener('pointerup', this._onUp);
    this.el.innerHTML = '';
  };
  Graph3D.prototype._touch = function () { this.lastInput = performance.now(); };

  Graph3D.prototype._resize = function () {
    var r = this.el.getBoundingClientRect(), dpr = Math.min(window.devicePixelRatio || 1, 2);
    this.w = Math.max(1, r.width); this.h = Math.max(1, r.height);
    this.canvas.width = Math.round(this.w * dpr); this.canvas.height = Math.round(this.h * dpr);
    this.canvas.style.width = this.w + 'px'; this.canvas.style.height = this.h + 'px';
    this.ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  };

  // world -> camera space
  Graph3D.prototype._rot = function (n) {
    var cy = Math.cos(this.cam.yaw), sy = Math.sin(this.cam.yaw), cp = Math.cos(this.cam.pitch), sp = Math.sin(this.cam.pitch);
    var x = n.x * cy - n.z * sy, z = n.x * sy + n.z * cy;
    var y = n.y * cp - z * sp; z = n.y * sp + z * cp;
    return { x: x, y: y, z: z };
  };
  // camera space -> world
  Graph3D.prototype._unrot = function (p) {
    var cy = Math.cos(this.cam.yaw), sy = Math.sin(this.cam.yaw), cp = Math.cos(this.cam.pitch), sp = Math.sin(this.cam.pitch);
    var y = p.y * cp + p.z * sp, z = -p.y * sp + p.z * cp;
    var x = p.x * cy + z * sy; z = -p.x * sy + z * cy;
    return { x: x, y: y, z: z };
  };
  Graph3D.prototype._project = function (n) {
    var p = this._rot(n), d = this.cam.dist, z = p.z + d;
    if (z < 20) z = 20;
    var s = d / z;
    return { x: this.w / 2 + this.cam.panX + p.x * s, y: this.h / 2 + this.cam.panY + p.y * s, s: s, z: p.z, cz: p.z };
  };

  Graph3D.prototype._hit = function (sx, sy) {
    var best = null, bestD = Infinity, self = this;
    this.nodes.forEach(function (n) {
      if (!self._visible(n) || !n._p) return;
      var st = STYLE[n.type] || DEFAULT_STYLE;
      var r = Math.max(8, st.r * n._p.s + 4);
      var dx = n._p.x - sx, dy = n._p.y - sy, d = dx * dx + dy * dy;
      if (d < r * r && n._p.z < bestD) { best = n; bestD = n._p.z; }
    });
    return best;
  };

  Graph3D.prototype._bind = function () {
    var self = this, c = this.canvas, drag = null, pointers = {}, pinch = null, lastClick = { t: 0, id: undefined };
    function pos(e) { var r = c.getBoundingClientRect(); return { x: e.clientX - r.left, y: e.clientY - r.top }; }

    c.addEventListener('contextmenu', function (e) { e.preventDefault(); });
    c.addEventListener('pointerdown', function (e) {
      c.focus({ preventScroll: true });
      self._touch();
      pointers[e.pointerId] = pos(e);
      var ids = Object.keys(pointers);
      if (ids.length === 2) {
        var a = pointers[ids[0]], b = pointers[ids[1]];
        pinch = { d: Math.hypot(a.x - b.x, a.y - b.y), dist: self.cam.dist };
        drag = null;
        return;
      }
      var p = pos(e), hit = self._hit(p.x, p.y);
      drag = { start: p, last: p, moved: false, node: null, mode: 'rotate' };
      if (hit && e.button === 0 && !e.shiftKey) { drag.node = hit; drag.mode = 'node'; drag.depth = self._rot(hit).z; }
      else if (e.button === 2 || e.button === 1 || e.shiftKey) drag.mode = 'pan';
      c.classList.add('is-dragging');
    });
    this._onMove = function (e) {
      if (pointers[e.pointerId]) pointers[e.pointerId] = pos(e);
      if (pinch) {
        var ids = Object.keys(pointers);
        if (ids.length === 2) {
          var a = pointers[ids[0]], b = pointers[ids[1]], d = Math.hypot(a.x - b.x, a.y - b.y);
          self.cam.dist = Math.max(120, Math.min(3000, pinch.dist * pinch.d / Math.max(10, d)));
        }
        return;
      }
      var p = pos(e);
      if (!drag) {
        if (e.target !== c) { if (self.hovered) { self.hovered = null; self.tip.hidden = true; } return; }
        var h = self._hit(p.x, p.y);
        if ((h && h.id) !== (self.hovered && self.hovered.id)) self.hovered = h;
        c.style.cursor = h ? 'pointer' : 'grab';
        self._tip(h, p);
        return;
      }
      self._touch();
      var dx = p.x - drag.last.x, dy = p.y - drag.last.y;
      if (Math.abs(p.x - drag.start.x) + Math.abs(p.y - drag.start.y) > 4) drag.moved = true;
      drag.last = p;
      if (drag.mode === 'node' && drag.moved) {
        var d = self.cam.dist, s = d / Math.max(20, drag.depth + d);
        var cpos = { x: (p.x - self.w / 2 - self.cam.panX) / s, y: (p.y - self.h / 2 - self.cam.panY) / s, z: drag.depth };
        var wpos = self._unrot(cpos);
        drag.node.x = wpos.x; drag.node.y = wpos.y; drag.node.z = wpos.z;
        drag.node.vx = drag.node.vy = drag.node.vz = 0;
        drag.node.pinned = true;
        self.alpha = Math.max(self.alpha, 0.35);
        self.tip.hidden = true;
      } else if (drag.mode === 'rotate') {
        self.rotate(dx * 0.008, dy * 0.008);
      } else if (drag.mode === 'pan') {
        self.cam.panX += dx; self.cam.panY += dy;
      }
    };
    this._onUp = function (e) {
      delete pointers[e.pointerId];
      if (pinch) { if (Object.keys(pointers).length < 2) pinch = null; return; }
      if (!drag) return;
      c.classList.remove('is-dragging');
      var d = drag; drag = null;
      if (d.moved) return;
      // click or double-click
      var hit = d.node || self._hit(d.start.x, d.start.y);
      var id = hit ? hit.id : null, now = performance.now();
      if (now - lastClick.t < 320 && lastClick.id === id) {
        lastClick.t = 0;
        if (id) self.focus(id); else self.clearFocus();
        return;
      }
      lastClick = { t: now, id: id };
      self.select(id);
    };
    window.addEventListener('pointermove', this._onMove);
    window.addEventListener('pointerup', this._onUp);
    window.addEventListener('pointercancel', this._onUp);
    c.addEventListener('pointerleave', function () { if (!drag) { self.hovered = null; self.tip.hidden = true; } });
    c.addEventListener('wheel', function (e) {
      e.preventDefault();
      self.zoom(Math.exp(e.deltaY * 0.0012));
    }, { passive: false });
    c.addEventListener('keydown', function (e) {
      var k = e.key, used = true;
      if (k === 'ArrowLeft') self.rotate(-0.12, 0);
      else if (k === 'ArrowRight') self.rotate(0.12, 0);
      else if (k === 'ArrowUp') self.rotate(0, -0.12);
      else if (k === 'ArrowDown') self.rotate(0, 0.12);
      else if (k === '+' || k === '=') self.zoom(0.85);
      else if (k === '-' || k === '_') self.zoom(1.18);
      else if (k === '0') self.reset();
      else if (k === 'Escape') { self.clearFocus(); self.select(null); }
      else used = false;
      if (used) e.preventDefault();
    });
  };

  Graph3D.prototype._tip = function (n, p) {
    if (!n) { this.tip.hidden = true; return; }
    this.tip.hidden = false;
    this.tip.innerHTML = '';
    var b = document.createElement('b'); b.textContent = n.label;
    var s = document.createElement('span'); s.textContent = n.desc || 'No description yet. Click to have Uniq write one.';
    this.tip.appendChild(b); this.tip.appendChild(s);
    var x = Math.min(p.x + 14, this.w - 260), y = Math.min(p.y + 14, this.h - 70);
    this.tip.style.transform = 'translate(' + Math.max(4, x) + 'px,' + Math.max(4, y) + 'px)';
  };

  Graph3D.prototype._step = function () {
    var nodes = this.nodes, links = this.links, n = nodes.length, a = this.alpha;
    if (a < 0.004) return;
    var rep = 9000 * a, i, j;
    // repulsion; with many nodes compare against a stride sample to stay fast
    var stride = n > 450 ? 2 : 1;
    for (i = 0; i < n; i++) {
      var p = nodes[i];
      for (j = i + 1; j < n; j += stride) {
        var q = nodes[j];
        var dx = p.x - q.x, dy = p.y - q.y, dz = p.z - q.z;
        var d2 = dx * dx + dy * dy + dz * dz + 25;
        if (d2 > 250000) continue;
        var f = rep * stride / d2, inv = 1 / Math.sqrt(d2);
        dx *= f * inv; dy *= f * inv; dz *= f * inv;
        p.vx += dx; p.vy += dy; p.vz += dz;
        q.vx -= dx; q.vy -= dy; q.vz -= dz;
      }
    }
    // springs
    for (i = 0; i < links.length; i++) {
      var l = links[i], s = l.source, t = l.target;
      var lx = t.x - s.x, ly = t.y - s.y, lz = t.z - s.z;
      var len = Math.sqrt(lx * lx + ly * ly + lz * lz) || 1;
      var rest = 70 + 6 * Math.min(8, Math.max(s.deg, t.deg));
      var k = (len - rest) / len * 0.06 * a;
      lx *= k; ly *= k; lz *= k;
      s.vx += lx; s.vy += ly; s.vz += lz;
      t.vx -= lx; t.vy -= ly; t.vz -= lz;
    }
    for (i = 0; i < n; i++) {
      var m = nodes[i];
      m.vx -= m.x * 0.004 * a; m.vy -= m.y * 0.004 * a; m.vz -= m.z * 0.004 * a; // gravity
      if (m.pinned) { m.vx = m.vy = m.vz = 0; continue; }
      m.vx *= 0.82; m.vy *= 0.82; m.vz *= 0.82;
      var sp = Math.abs(m.vx) + Math.abs(m.vy) + Math.abs(m.vz);
      if (sp > 60) { m.vx *= 60 / sp; m.vy *= 60 / sp; m.vz *= 60 / sp; }
      m.x += m.vx; m.y += m.vy; m.z += m.vz;
    }
    this.alpha *= 0.985;
  };

  Graph3D.prototype._frame = function (t) {
    var t0 = performance.now();
    if (this.camTarget) {
      var done = true, ct = this.camTarget, cam = this.cam;
      Object.keys(ct).forEach(function (k) {
        cam[k] += (ct[k] - cam[k]) * 0.14;
        if (Math.abs(ct[k] - cam[k]) > 0.002) done = false; else cam[k] = ct[k];
      });
      if (done) this.camTarget = null;
    }
    if (this.autoRotate && performance.now() - this.lastInput > 5000 && !this.camTarget) this.cam.yaw += 0.0018;
    this._step();
    this._draw();
    var dt = performance.now() - t0;
    this._fpsN++;
    if (t - this._fpsT > 1000) { this.stats.fps = Math.round(this._fpsN * 1000 / (t - this._fpsT)); this._fpsN = 0; this._fpsT = t; }
    this.stats.frameMs = this.stats.frameMs * 0.9 + dt * 0.1;
    this.stats.frames++;
  };

  Graph3D.prototype._draw = function () {
    var ctx = this.ctx, self = this, w = this.w, h = this.h;
    ctx.clearRect(0, 0, w, h);
    var vis = this.nodes.filter(function (n) { return self._visible(n); });
    vis.forEach(function (n) { n._p = self._project(n); });
    this.nodes.forEach(function (n) { if (!self._visible(n)) n._p = null; });
    var sel = this.selected, selSet = this._selSet, hov = this.hovered && this.hovered.id;
    function depthAlpha(z) { return Math.max(0.12, Math.min(1, 1 - (z + 260) / 900)); }

    // links
    ctx.lineWidth = 1;
    this.links.forEach(function (l) {
      var a = l.source._p, b = l.target._p;
      if (!a || !b) return;
      var on = sel && (l.source.id === sel || l.target.id === sel);
      var dim = sel && !on;
      var al = depthAlpha((a.z + b.z) / 2) * (on ? 0.95 : dim ? 0.06 : 0.32);
      ctx.strokeStyle = on ? 'rgba(255,255,255,' + al + ')' : 'rgba(200,200,200,' + al + ')';
      ctx.lineWidth = on ? 1.6 : 1;
      ctx.beginPath(); ctx.moveTo(a.x, a.y); ctx.lineTo(b.x, b.y); ctx.stroke();
      if (on && l.label && Math.min(a.s, b.s) > 0.7) {
        ctx.fillStyle = 'rgba(200,200,200,0.75)';
        ctx.font = '10px "IBM Plex Mono", Consolas, monospace';
        ctx.fillText(l.label, (a.x + b.x) / 2 + 4, (a.y + b.y) / 2 - 4);
      }
    });

    // nodes, far to near
    vis.sort(function (a, b) { return b._p.z - a._p.z; });
    var labelBudget = 60;
    vis.forEach(function (n) {
      var st = STYLE[n.type] || DEFAULT_STYLE, p = n._p;
      var isSel = n.id === sel, isNb = selSet && selSet[n.id], isHov = n.id === hov;
      var dim = sel && !isSel && !isNb;
      var al = depthAlpha(p.z) * (dim ? 0.18 : 1);
      var r = Math.max(2, st.r * p.s);
      ctx.globalAlpha = al;
      if (isSel || isHov) {
        ctx.save();
        ctx.shadowColor = st.stroke; ctx.shadowBlur = 18;
        ctx.strokeStyle = st.stroke; ctx.lineWidth = 1.5;
        ctx.beginPath(); ctx.arc(p.x, p.y, r + 6, 0, Math.PI * 2); ctx.stroke();
        ctx.restore();
      }
      ctx.beginPath(); ctx.arc(p.x, p.y, r, 0, Math.PI * 2);
      if (st.fill) { ctx.fillStyle = st.fill; ctx.fill(); }
      else { ctx.fillStyle = '#050505'; ctx.fill(); }
      ctx.strokeStyle = st.stroke; ctx.lineWidth = n.pinned ? 2 : 1.2;
      ctx.stroke();
      if (n.pinned) { ctx.fillStyle = st.stroke; ctx.fillRect(p.x - 1.5, p.y - r - 6, 3, 3); }
      var showLabel = isSel || isHov || isNb || (!dim && labelBudget > 0 && (p.s > 0.85 || n.deg > 3 || vis.length < 40));
      if (showLabel) {
        labelBudget--;
        ctx.font = (isSel ? '600 ' : '') + Math.round(Math.max(10, Math.min(14, 11 * p.s))) + 'px "IBM Plex Mono", Consolas, monospace';
        ctx.fillStyle = st.label;
        ctx.textAlign = 'center';
        ctx.fillText((isSel ? '> ' : '') + n.label, p.x, p.y + r + 14);
        ctx.textAlign = 'start';
      }
      ctx.globalAlpha = 1;
    });
  };

  window.Graph3D = Graph3D;
})();
