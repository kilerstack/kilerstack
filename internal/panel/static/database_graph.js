// Schema Visualizer: zoom and pan for the SVG that the server draws. No library.
(function () {
  'use strict';
  var st = { x: 0, y: 0, k: 1 };
  var box = null, world = null;

  function apply() {
    if (!world) return;
    world.setAttribute('transform', 'translate(' + st.x.toFixed(1) + ' ' + st.y.toFixed(1) + ') scale(' + st.k.toFixed(4) + ')');
    var z = document.getElementById('gv-zoom');
    if (z) z.textContent = Math.round(st.k * 100) + '%';
  }

  function fit() {
    if (!box) return;
    var w = +box.dataset.w || 1, h = +box.dataset.h || 1, r = box.getBoundingClientRect();
    var pad = 32;
    var k = Math.min((r.width - pad * 2) / w, (r.height - pad * 2) / h, 1);
    st.k = Math.max(0.1, k);
    st.x = (r.width - w * st.k) / 2;
    st.y = Math.max(pad / 2, (r.height - h * st.k) / 2);
    apply();
  }

  function zoomAt(f, cx, cy) {
    var k = Math.min(2.5, Math.max(0.1, st.k * f));
    f = k / st.k;
    st.x = cx - (cx - st.x) * f;
    st.y = cy - (cy - st.y) * f;
    st.k = k;
    apply();
  }

  function center(node) {
    var r = box.getBoundingClientRect();
    var m = /translate\(([-\d.]+)[ ,]+([-\d.]+)\)/.exec(node.getAttribute('transform') || '');
    if (!m) return;
    var nx = +m[1], ny = +m[2];
    st.k = Math.max(st.k, 0.6);
    st.x = r.width / 2 - (nx + 125) * st.k;
    st.y = r.height / 2 - (ny + 60) * st.k;
    apply();
  }

  function find(q) {
    q = q.trim().toLowerCase();
    var first = null;
    document.querySelectorAll('#gv .gv-node').forEach(function (n) {
      var hit = !q || (n.getAttribute('data-name') || '').indexOf(q) >= 0;
      n.classList.toggle('dim', !hit);
      if (hit && q && !first) first = n;
    });
    return first;
  }

  function init() {
    var b = document.getElementById('gv');
    if (!b || b.dataset.ready) return;
    b.dataset.ready = '1';
    box = b;
    world = document.getElementById('gv-world');
    st = { x: 0, y: 0, k: 1 };
    fit();
    var drag = null;
    b.addEventListener('pointerdown', function (e) {
      if (e.button !== 0) return;
      drag = { x: e.clientX, y: e.clientY, sx: st.x, sy: st.y };
      b.classList.add('grab');
      try { b.setPointerCapture(e.pointerId); } catch (_) {}
    });
    b.addEventListener('pointermove', function (e) {
      if (!drag) return;
      st.x = drag.sx + (e.clientX - drag.x);
      st.y = drag.sy + (e.clientY - drag.y);
      apply();
    });
    var end = function () { drag = null; b.classList.remove('grab'); };
    b.addEventListener('pointerup', end);
    b.addEventListener('pointercancel', end);
    b.addEventListener('wheel', function (e) {
      e.preventDefault();
      var r = b.getBoundingClientRect();
      zoomAt(e.deltaY < 0 ? 1.12 : 1 / 1.12, e.clientX - r.left, e.clientY - r.top);
    }, { passive: false });
    b.addEventListener('keydown', function (e) {
      var r = b.getBoundingClientRect(), step = 60;
      if (e.key === '+' || e.key === '=') zoomAt(1.2, r.width / 2, r.height / 2);
      else if (e.key === '-') zoomAt(1 / 1.2, r.width / 2, r.height / 2);
      else if (e.key === '0') fit();
      else if (e.key === 'ArrowLeft') { st.x += step; apply(); }
      else if (e.key === 'ArrowRight') { st.x -= step; apply(); }
      else if (e.key === 'ArrowUp') { st.y += step; apply(); }
      else if (e.key === 'ArrowDown') { st.y -= step; apply(); }
      else return;
      e.preventDefault();
    });
    var f = document.getElementById('gv-find');
    if (f && f.value) find(f.value);
  }

  document.addEventListener('click', function (e) {
    var b = e.target.closest('[data-gv]');
    if (!b || !box) return;
    var r = box.getBoundingClientRect(), a = b.dataset.gv;
    if (a === 'in') zoomAt(1.25, r.width / 2, r.height / 2);
    else if (a === 'out') zoomAt(1 / 1.25, r.width / 2, r.height / 2);
    else if (a === 'fit') { find(''); var f = document.getElementById('gv-find'); if (f) f.value = ''; fit(); }
  });
  document.addEventListener('input', function (e) {
    if (e.target.id === 'gv-find') find(e.target.value);
  });
  document.addEventListener('keydown', function (e) {
    if (e.target.id === 'gv-find' && e.key === 'Enter') {
      e.preventDefault();
      var n = find(e.target.value);
      if (n && box) center(n);
    }
  });
  document.addEventListener('DOMContentLoaded', init);
  document.body && document.body.addEventListener('htmx:afterSettle', init);
  document.addEventListener('htmx:afterSettle', init);
  init();
})();
