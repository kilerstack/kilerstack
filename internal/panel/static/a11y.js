// kilerstack panel: keyboard and screen reader behavior shared by every page.
//   1. After a menu click (boosted navigation) focus moves to the page heading and the new title is announced.
//   2. Menus (details.menu with role=menu) answer ArrowDown, ArrowUp, Home, End and Esc, and close when focus leaves.
//   3. Segmented radio groups (the theme switch) use one tab stop and the arrow keys.
//   4. Long lists of links (log lines) use one tab stop and the arrow keys.
//   5. A submit button outside its form (it uses form="id") is disabled while the request runs.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };

  // ---- 1. focus and announcement after a page change ----
  document.body.addEventListener('htmx:afterSettle', function (e) {
    var cfg = e.detail && e.detail.requestConfig;
    if (!cfg || !cfg.boosted || !cfg.elt || cfg.elt.tagName !== 'A') return;
    var main = $('#main'); if (!main) return;
    var h = $('h1', main), t = h || main;
    if (!t.hasAttribute('tabindex')) t.setAttribute('tabindex', '-1');
    t.focus({ preventScroll: true });
    var live = $('#live'); if (live) live.textContent = document.title;
  });

  // ---- 2. menus ----
  var ITEMS = '[role=menuitem],[role=menuitemradio],[role=menuitemcheckbox]';
  function items(d) {
    return $$(ITEMS, d).filter(function (n) { return !n.disabled && n.offsetParent !== null; });
  }
  function menuOf(el) { var d = el.closest && el.closest('details.menu, details.avatar-menu'); return d && $('[role=menu]', d) ? d : null; }
  // While a menu is open its items are reached with the arrow keys, not with Tab.
  document.addEventListener('toggle', function (e) {
    var d = e.target; if (!d || d.tagName !== 'DETAILS' || !menuOf(d)) return;
    $$(ITEMS, d).forEach(function (n) { if (d.open) { n.setAttribute('data-tab0', n.hasAttribute('tabindex') ? n.getAttribute('tabindex') : ''); n.tabIndex = -1; } else if (n.hasAttribute('data-tab0')) { var v = n.getAttribute('data-tab0'); n.removeAttribute('data-tab0'); if (v === '') n.removeAttribute('tabindex'); else n.setAttribute('tabindex', v); } });
  }, true);
  document.addEventListener('keydown', function (e) {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    var t = e.target, d = menuOf(t); if (!d) return;
    var sum = $('summary', d), onSummary = t === sum || (sum && sum.contains(t));
    if (onSummary) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        if (!d.open) d.open = true;
        var it = items(d); if (it.length) (e.key === 'ArrowDown' ? it[0] : it[it.length - 1]).focus();
      }
      return;
    }
    if (!d.contains(t)) return;
    var list = items(d), i = list.indexOf(t.closest(ITEMS) || t);
    if (e.key === 'Escape') { if (d.open) { e.preventDefault(); e.stopPropagation(); d.open = false; if (sum) sum.focus(); } }
    else if (i < 0) return;
    else if (e.key === 'ArrowDown') { e.preventDefault(); list[(i + 1) % list.length].focus(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); list[(i - 1 + list.length) % list.length].focus(); }
    else if (e.key === 'Home') { e.preventDefault(); list[0].focus(); }
    else if (e.key === 'End') { e.preventDefault(); list[list.length - 1].focus(); }
  }, true);
  document.addEventListener('focusout', function (e) {
    var d = menuOf(e.target); if (!d || !d.open) return;
    var to = e.relatedTarget; if (to && d.contains(to)) return;
    if (!to) return; // focus went to the page itself (a click on text): the outside click handler closes the menu
    d.open = false;
  });

  // ---- 3. radio groups: one tab stop, arrows move and select ----
  function rovingRadios(g) {
    var r = $$('[role=radio]', g); if (!r.length) return;
    var on = r.filter(function (n) { return n.getAttribute('aria-checked') === 'true'; })[0] || r[0];
    r.forEach(function (n) { n.tabIndex = n === on ? 0 : -1; });
  }
  function initRadios() { $$('[role=radiogroup]').forEach(rovingRadios); }
  document.addEventListener('keydown', function (e) {
    var g = e.target.closest && e.target.closest('[role=radiogroup]'); if (!g || !e.target.matches('[role=radio]')) return;
    var k = e.key, r = $$('[role=radio]', g), i = r.indexOf(e.target), j = -1;
    if (k === 'ArrowRight' || k === 'ArrowDown') j = (i + 1) % r.length;
    else if (k === 'ArrowLeft' || k === 'ArrowUp') j = (i - 1 + r.length) % r.length;
    else if (k === 'Home') j = 0; else if (k === 'End') j = r.length - 1;
    if (j < 0) return;
    e.preventDefault(); r[j].focus(); r[j].click(); rovingRadios(g);
  });
  document.addEventListener('click', function (e) { var g = e.target.closest && e.target.closest('[role=radiogroup]'); if (g) setTimeout(function () { rovingRadios(g); }, 0); });

  // ---- 4. long lists of links: one tab stop (log lines) ----
  var ROVE = '.lg-list a.lg-row';
  function initRove() {
    $$('.lg-list').forEach(function (list) {
      var rows = $$('a.lg-row', list); if (!rows.length) return;
      var cur = rows.filter(function (n) { return n.tabIndex === 0 && n.dataset.rove === '1'; })[0] || rows[0];
      rows.forEach(function (n) { n.tabIndex = n === cur ? 0 : -1; n.dataset.rove = n === cur ? '1' : ''; });
    });
  }
  document.addEventListener('focusin', function (e) {
    var a = e.target.closest && e.target.closest(ROVE); if (!a) return;
    $$('a.lg-row', a.parentElement).forEach(function (n) { n.tabIndex = n === a ? 0 : -1; n.dataset.rove = n === a ? '1' : ''; });
  });
  document.addEventListener('keydown', function (e) {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    var a = e.target.closest && e.target.closest(ROVE); if (!a) return;
    var rows = $$('a.lg-row', a.parentElement), i = rows.indexOf(a), j = -1;
    if (e.key === 'ArrowDown') j = Math.min(rows.length - 1, i + 1); else if (e.key === 'ArrowUp') j = Math.max(0, i - 1);
    else if (e.key === 'Home') j = 0; else if (e.key === 'End') j = rows.length - 1;
    if (j < 0) return;
    e.preventDefault(); rows[j].focus();
  });

  // ---- 5. a submit button outside its form ----
  // hx-disabled-elt="find button[type=submit]" finds nothing when the button sits in a sheet footer and uses form="id".
  // htmx then logs a warning and does not guard against a double submit. Take the attribute away and disable the button here.
  function fixDisabledElt(root) {
    var forms = $$('form[hx-disabled-elt]', root);
    if (root.matches && root.matches('form[hx-disabled-elt]')) forms.push(root);
    forms.forEach(function (f) {
      if (f.getAttribute('hx-disabled-elt') !== 'find button[type=submit]' || $('button[type=submit]', f) || !f.id) return;
      f.removeAttribute('hx-disabled-elt'); f.dataset.disableOuter = '1';
    });
  }
  document.body.addEventListener('htmx:beforeProcessNode', function (e) { if (e.target && e.target.querySelectorAll) fixDisabledElt(e.target); });
  function outerButtons(f) { return f && f.id ? $$('button[type=submit][form="' + f.id + '"]') : []; }
  document.body.addEventListener('htmx:beforeRequest', function (e) {
    var f = e.detail && e.detail.elt; if (f && f.dataset && f.dataset.disableOuter) outerButtons(f).forEach(function (b) { b.disabled = true; });
  });
  document.body.addEventListener('htmx:afterRequest', function (e) {
    var f = e.detail && e.detail.elt; if (f && f.dataset && f.dataset.disableOuter) outerButtons(f).forEach(function (b) { b.disabled = false; });
  });

  // ---- 6. data tables get a name: the heading above them, else the page title ----
  function labelTables() {
    var page = ($('#main h1') || {}).textContent || document.title.replace(/ - kilerstack$/, '');
    $$('#main table').forEach(function (t) {
      if (t.hasAttribute('aria-label') || t.hasAttribute('aria-labelledby') || $('caption', t)) return;
      var name = '', box = t.closest('.tbl-wrap') || t, prev = box.previousElementSibling;
      for (var i = 0; prev && i < 3 && !name; i++, prev = prev.previousElementSibling) {
        if (/^H[1-6]$/.test(prev.tagName) || prev.classList.contains('mono-label')) name = prev.textContent;
      }
      t.setAttribute('aria-label', (name || page).replace(/\s+/g, ' ').trim());
    });
  }

  // ---- 7. a strip that scrolls sideways shows a fade at the edge that has more (module rail, sub menus, tabs) ----
  var STRIPS = '.rail, .ctxbar, .tabs';
  function fade(el) {
    var max = el.scrollWidth - el.clientWidth;
    el.classList.toggle('fade-r', max > 2 && el.scrollLeft < max - 2);
    el.classList.toggle('fade-l', max > 2 && el.scrollLeft > 2);
  }
  function initStrips() {
    $$(STRIPS).forEach(function (el) {
      if (!el.dataset.fadeInit) { el.dataset.fadeInit = '1'; el.addEventListener('scroll', function () { fade(el); }, { passive: true }); }
      // the current item is made visible, so a phone shows where the reader is
      var cur = $('[aria-current=page], [aria-current=true]', el);
      if (cur && el.scrollWidth > el.clientWidth && !el.dataset.centered) {
        el.dataset.centered = '1';
        el.scrollLeft = Math.max(0, cur.offsetLeft - (el.clientWidth - cur.offsetWidth) / 2);
      }
      fade(el);
    });
  }
  window.addEventListener('resize', function () { $$(STRIPS).forEach(fade); });

  function init() { initRadios(); initRove(); labelTables(); initStrips(); }
  init();
  document.body.addEventListener('htmx:afterSettle', init);
})();
