// Command menu additions: recent pages and live search of tables and functions.
// The menu itself lives in app.js. This file adds items through gb.cmdkAdd().
(function () {
  'use strict';
  var RECENT = "gb-recent", MAX = 5;

  function store() { try { return window.localStorage; } catch (_) { return null; } }
  function readRecent() {
    var s = store(); if (!s) return [];
    try { var a = JSON.parse(s.getItem(RECENT) || '[]'); return Array.isArray(a) ? a : []; } catch (_) { return []; }
  }
  function projectRef() {
    var a = document.querySelector('#rail a[data-key="h"]'); if (!a) return '';
    var m = (a.getAttribute('href') || '').match(/^\/projects\/([^\/?#]+)/); return m ? m[1] : '';
  }

  // Remember the pages the reader opens (path and query without sheet state).
  function remember() {
    var s = store(); if (!s) return;
    var p = location.pathname; if (!/^\/projects\/[^\/]+\/.+/.test(p) && !/^\/(projects|settings)$/.test(p)) return;
    var u = new URL(location.href); ['sheet', 'new', 'edit', 'ctab', 'fw'].forEach(function (k) { u.searchParams.delete(k); });
    var href = u.pathname + (u.search || '');
    var h = document.querySelector('#main h1'), title = ((h && h.textContent) || document.title.replace(/ - kilerstack$/, '')).trim();
    if (!title) return;
    var ctx = document.querySelector('#sidebar .ctx-head'); if (ctx && ctx.textContent.trim() && ctx.textContent.trim() !== title) title = ctx.textContent.trim() + ' › ' + title;
    var list = readRecent().filter(function (r) { return r.href !== href; });
    list.unshift({ href: href, title: title.slice(0, 80) });
    try { s.setItem(RECENT, JSON.stringify(list.slice(0, MAX + 1))); } catch (_) {}
  }
  remember();
  document.body.addEventListener('htmx:afterSettle', function (e) { if (e.target && e.target.id === 'main' || (e.detail && e.detail.boosted)) setTimeout(remember, 0); });
  window.addEventListener('popstate', function () { setTimeout(remember, 50); });

  function recentItems() {
    var here = location.pathname + location.search;
    return readRecent().filter(function (r) { return r.href !== here; }).slice(0, MAX).map(function (r) {
      return { id: 'recent:' + r.href, label: r.title, group: 'Recent', href: r.href };
    });
  }

  var cache = {};
  function projectItems(ref) {
    var hit = cache[ref];
    if (hit && Date.now() - hit.at < 30000) { window.gb.cmdkAdd(hit.items); return; }
    fetch('/projects/' + encodeURIComponent(ref) + '/_cmdk', { credentials: 'same-origin', headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.ok ? r.json() : Promise.reject(); })
      .then(function (d) {
        var items = [];
        (d.tables || []).forEach(function (t) {
          items.push({ id: 'table:' + t.schema + '.' + t.name, label: (t.schema === 'public' ? '' : t.schema + '.') + t.name, group: 'Tables', hint: t.kind || 'table',
            href: '/projects/' + ref + '/tables?schema=' + encodeURIComponent(t.schema) + '&table=' + encodeURIComponent(t.name) });
        });
        (d.functions || []).forEach(function (f) {
          items.push({ id: 'fn:' + f, label: f, group: 'Functions', hint: 'edge function', href: '/projects/' + ref + '/functions' });
        });
        cache[ref] = { at: Date.now(), items: items };
        window.gb.cmdkAdd(items);
      }, function () {});
  }

  window.addEventListener('gb:cmdk-open', function () {
    if (!window.gb || !window.gb.cmdkAdd) return;
    window.gb.cmdkAdd(recentItems());
    var ref = projectRef(); if (ref) projectItems(ref);
  });
})();
