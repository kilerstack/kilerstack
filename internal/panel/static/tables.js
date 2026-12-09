// Table Editor behaviour (module tables_*). Small, framework-free. Everything that changes data goes
// through htmx requests to the server; this file only does selection, menus, filters of the list and guards.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };

  // The stylesheet is also linked from the page; this makes it available before the first visit of the page
  // (the sidebar of the module is swapped in together with the content).
  (function () {
    var href = '/static/tables.css', have = $$('link[rel=stylesheet]').some(function (l) { return (l.getAttribute('href') || '').indexOf(href) === 0; });
    if (have) return;
    var s = document.querySelector('script[src^="/static/tables.js"]'), v = '';
    if (s && s.src.indexOf('?') > 0) v = s.src.slice(s.src.indexOf('?'));
    var l = document.createElement('link'); l.rel = 'stylesheet'; l.href = href + v; document.head.appendChild(l);
  })();

  var view = function () { return $('#te-view'); };

  // A hidden link that htmx drives, so history, target and headers behave like a real click.
  function req(url, target, swap, push) {
    var a = document.createElement('a'); a.href = url; a.hidden = true;
    a.setAttribute('hx-get', url); a.setAttribute('hx-target', target); a.setAttribute('hx-swap', swap || 'outerHTML'); a.setAttribute('hx-push-url', push ? 'true' : 'false');
    a.setAttribute('hx-boost', 'false');
    document.body.appendChild(a); htmx.process(a); a.click();
    var drop = function () { a.remove(); }; a.addEventListener('htmx:afterSettle', drop); setTimeout(drop, 15000);
  }
  function post(url, fields, target, swap) {
    var f = document.createElement('form'); f.hidden = true; f.setAttribute('hx-post', url); f.setAttribute('hx-target', target); f.setAttribute('hx-swap', swap || 'innerHTML'); f.setAttribute('hx-push-url', 'false');
    Object.keys(fields).forEach(function (k) {
      [].concat(fields[k]).forEach(function (val) { var i = document.createElement('input'); i.type = 'hidden'; i.name = k; i.value = val; f.appendChild(i); });
    });
    document.body.appendChild(f); htmx.process(f); htmx.trigger(f, 'submit');
    var drop = function () { f.remove(); }; f.addEventListener('htmx:afterRequest', drop); setTimeout(drop, 15000);
  }
  function stateURL(drop) {
    var u = new URL(location.href);
    (drop || []).forEach(function (k) { u.searchParams.delete(k); });
    return u.pathname + (u.search || '');
  }

  // ---- table list in the sidebar: search, sort, entity types ----
  var listQ = '';
  var kindOrder = ['table', 'view', 'materialized view', 'foreign table'];
  function applyList() {
    var list = $('#te-list'); if (!list) return;
    var q = $('#te-q'); if (q && q.value !== listQ) q.value = listQ;
    var kinds = {}; $$('[data-te-kind]').forEach(function (c) { kinds[c.value] = c.checked; });
    var byKind = ($('[data-te-sort]:checked') || {}).value === 'kind';
    var items = $$('.te-li', list);
    items.sort(function (a, b) {
      if (byKind) { var d = kindOrder.indexOf(a.dataset.kind) - kindOrder.indexOf(b.dataset.kind); if (d) return d; }
      return a.dataset.name < b.dataset.name ? -1 : a.dataset.name > b.dataset.name ? 1 : 0;
    });
    var shown = 0, needle = listQ.toLowerCase();
    items.forEach(function (li) {
      list.insertBefore(li, $('#te-nomatch'));
      var ok = kinds[li.dataset.kind] !== false && (!needle || li.dataset.name.toLowerCase().indexOf(needle) >= 0);
      li.hidden = !ok; if (ok) shown++;
    });
    var nm = $('#te-nomatch'); if (nm) nm.hidden = shown > 0 || items.length === 0;
  }
  document.addEventListener('input', function (e) { if (e.target.matches && e.target.matches('[data-te-search]')) { listQ = e.target.value; applyList(); } });
  document.addEventListener('change', function (e) { if (e.target.matches && e.target.matches('[data-te-sort], [data-te-kind]')) applyList(); });
  document.body.addEventListener('htmx:afterSettle', applyList);
  applyList();

  // ---- selection of rows ----
  function sels() { return $$('[data-te-sel]'); }
  function updateSel() {
    var on = sels().filter(function (c) { return c.checked; });
    sels().forEach(function (c) { var tr = c.closest('tr'); if (tr) tr.classList.toggle('sel', c.checked); });
    var bar = $('#te-selbar'), all = $('[data-te-all]');
    if (bar) { bar.hidden = on.length === 0; var n = $('#te-selcount'); if (n) n.textContent = on.length + (on.length === 1 ? ' row selected' : ' rows selected'); }
    if (all) { all.checked = on.length > 0 && on.length === sels().length; all.indeterminate = on.length > 0 && on.length < sels().length; }
  }
  function selKeys() { return sels().filter(function (c) { return c.checked; }).map(function (c) { return c.value; }); }
  document.addEventListener('change', function (e) {
    var t = e.target;
    if (t.matches && t.matches('[data-te-all]')) { sels().forEach(function (c) { c.checked = t.checked; }); updateSel(); }
    else if (t.matches && t.matches('[data-te-sel]')) updateSel();
  });
  document.body.addEventListener('htmx:afterSettle', updateSel);

  function rowState() { var v = view(); return v ? { ref: v.dataset.ref, schema: v.dataset.schema, table: v.dataset.table, role: v.dataset.role, uid: v.dataset.uid } : null; }
  function askDelete(keys) {
    var s = rowState(); if (!s || !keys.length) return;
    post('/projects/' + encodeURIComponent(s.ref) + '/tables/_delete-rows', { key: keys, schema: s.schema, table: s.table, role: s.role, uid: s.uid }, '#modal-root', 'innerHTML');
  }
  function rowJSON(tr) {
    var o = {}; $$('td[data-col]', tr).forEach(function (td) { o[td.dataset.col] = td.hasAttribute('data-null') ? null : cellValue(td); });
    return JSON.stringify(o, null, 2);
  }
  function cellValue(td) { return td.dataset.v !== undefined ? td.dataset.v : td.textContent; }
  function copy(txt) {
    var b = document.createElement('button'); b.type = 'button'; b.hidden = true; b.setAttribute('data-copy-text', txt);
    document.body.appendChild(b); b.click(); b.remove();
    if (window.gb) window.gb.toast('Copied to clipboard.', false);
  }

  document.addEventListener('click', function (e) {
    var t = e.target;
    if (t.closest('[data-te-delete-selected]')) { askDelete(selKeys()); return; }
    if (t.closest('[data-te-clear-sel]')) { sels().forEach(function (c) { c.checked = false; }); updateSel(); return; }
    var ex = t.closest('[data-te-export]');
    if (ex) {
      var s = rowState(), keys = selKeys();
      var u = '/projects/' + encodeURIComponent(s.ref) + '/tables/export?schema=' + encodeURIComponent(s.schema) + '&table=' + encodeURIComponent(s.table) + '&format=' + ex.dataset.teExport;
      keys.forEach(function (k) { u += '&key=' + encodeURIComponent(k); });
      ex.setAttribute('href', u); ex.setAttribute('download', ''); return;
    }
    var fc = t.closest('[data-te-filter-col]');
    if (fc) { var q = $('#te-fq'); if (q) { q.value = fc.dataset.teFilterCol + ' = '; q.focus(); } return; }
    var act = t.closest('[data-act]');
    if (act && act.closest('tr[data-key]')) {
      var tr = act.closest('tr');
      if (act.dataset.act === 'copyrow') copy(rowJSON(tr));
      else if (act.dataset.act === 'delete') askDelete([tr.dataset.key]);
      return;
    }
    if (t.closest('#te-ctx')) return;
    // cell selection
    var td = t.closest('.te-table td[data-col]');
    $$('.te-table td.cur').forEach(function (x) { x.classList.remove('cur'); });
    if (td) td.classList.add('cur');
    hideCtx();
  });

  // double click edits the row
  document.addEventListener('dblclick', function (e) {
    var td = e.target.closest('.te-table td[data-col]'); if (!td) return;
    var a = $('[data-act=edit]', td.closest('tr')); if (a) a.click();
  });

  // ---- right click menu ----
  var ctx = null, ctxAt = 0;
  function hideCtx() { var m = $('#te-ctx'); if (m) m.hidden = true; ctx = null; }
  document.addEventListener('contextmenu', function (e) {
    var td = e.target.closest('.te-table td[data-col]'), m = $('#te-ctx');
    if (!td || !m) return;
    e.preventDefault();
    $$('.te-table td.cur').forEach(function (x) { x.classList.remove('cur'); }); td.classList.add('cur');
    ctx = { td: td, tr: td.closest('tr') };
    $$('[data-ctx]', m).forEach(function (b) { b.disabled = false; });
    m.hidden = false; ctxAt = Date.now();
    var w = m.offsetWidth, h = m.offsetHeight;
    m.style.left = Math.max(8, Math.min(e.clientX, window.innerWidth - w - 8)) + 'px';
    m.style.top = Math.max(8, Math.min(e.clientY, window.innerHeight - h - 8)) + 'px';
    var first = $('button', m); if (first) first.focus();
  });
  document.addEventListener('click', function (e) {
    var b = e.target.closest('[data-ctx]'); if (!b || !ctx) return;
    var td = ctx.td, tr = ctx.tr, a = b.dataset.ctx; hideCtx();
    if (a === 'copycell') copy(td.hasAttribute('data-null') ? '' : cellValue(td));
    else if (a === 'copyrow') copy(rowJSON(tr));
    else if (a === 'filter') {
      var u = new URL(location.href); u.searchParams.delete('page');
      u.searchParams.append('f', td.dataset.col + (td.hasAttribute('data-null') ? '.is.null' : '.eq.' + cellValue(td)));
      req(u.pathname + u.search, '#te-view', 'outerHTML', true);
    }
    else if (a === 'edit') { var l = $('[data-act=edit]', tr); if (l) l.click(); }
    else if (a === 'dup') { var d = $('[data-act=dup]', tr); if (d) d.click(); }
    else if (a === 'delete') askDelete([tr.dataset.key]);
  });
  document.addEventListener('keydown', function (e) { if (e.key === 'Escape') hideCtx(); });
  window.addEventListener('scroll', function () { if (Date.now() - ctxAt > 400) hideCtx(); }, true);
  window.addEventListener('resize', hideCtx);

  // ---- row form: a value, NULL or the default ----
  document.addEventListener('input', function (e) {
    var t = e.target; if (!t.matches || !t.matches('[data-te-v]')) return;
    var sel = $('[data-te-mode]', t.closest('.te-inrow')); if (sel && sel.value !== 'value') sel.value = 'value';
  });
  document.addEventListener('change', function (e) {
    var t = e.target; if (!t.matches || !t.matches('[data-te-mode]')) return;
    var inp = $('[data-te-v]', t.closest('.te-inrow')); if (!inp) return;
    var idle = t.value !== 'value';
    if (inp.tagName === 'SELECT') inp.disabled = idle;
    else { inp.readOnly = idle; if (idle) inp.setAttribute('data-te-idle', ''); else inp.removeAttribute('data-te-idle'); }
    if (!idle) inp.focus();
  });
  // A field in NULL or Default mode is read-only, not disabled: a click, a focus or a key press
  // switches the mode to Value, so the reader can just type.
  function wakeField(e) {
    var t = e.target; if (!t.matches || !t.matches('[data-te-idle]')) return;
    // Tabbing through a field must not change it: only a click or a character does.
    if (e.type === 'keydown' && (e.key.length !== 1 || e.ctrlKey || e.metaKey || e.altKey)) return;
    var sel = $('[data-te-mode]', t.closest('.te-inrow')); if (sel) sel.value = 'value';
    t.readOnly = false; t.removeAttribute('data-te-idle');
  }
  document.addEventListener('keydown', wakeField, true);
  document.addEventListener('pointerdown', wakeField);

  // ---- unsaved changes ----
  function guardForm() { return $('#sheet-root form[data-dirty-guard][data-dirty="1"]'); }
  document.addEventListener('input', function (e) { var f = e.target.closest && e.target.closest('form[data-dirty-guard]'); if (f && e.isTrusted) f.dataset.dirty = '1'; });
  document.addEventListener('change', function (e) { var f = e.target.closest && e.target.closest('form[data-dirty-guard]'); if (f && e.isTrusted) f.dataset.dirty = '1'; });
  var keepDirty = false;
  document.body.addEventListener('htmx:beforeSwap', function (e) {
    var t = e.detail.target; keepDirty = !!(t && t.matches && t.matches('form[data-dirty-guard]') && t.dataset.dirty === '1' && e.detail.xhr.status < 300 && !e.detail.xhr.getResponseHeader('HX-Redirect'));
  });
  document.body.addEventListener('htmx:afterSwap', function () {
    if (!keepDirty) return; keepDirty = false;
    var f = $('#sheet-root form[data-dirty-guard]'); if (f) f.dataset.dirty = '1';
  });
  function askDiscard() { var d = $('#te-unsaved'); if (d && !d.open) d.showModal(); }
  window.addEventListener('click', function (e) {
    var c = e.target.closest && e.target.closest('[data-sheet-close]');
    if (c && guardForm()) { e.preventDefault(); e.stopPropagation(); askDiscard(); return; }
    var fk = e.target.closest && e.target.closest('[data-fk-close]');
    if (fk) { var slot = $('#te-fk-slot'); if (slot) slot.textContent = ''; return; }
    var dc = e.target.closest && e.target.closest('[data-te-discard]');
    if (dc) { var f = guardForm(); if (f) delete f.dataset.dirty; var d = $('#te-unsaved'); if (d) d.close(); if (window.gb) window.gb.closeSheet(); }
  }, true);
  window.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') {
      if ($('dialog[open]') || $('details.menu[open]')) return;
      var slot = $('#te-fk-slot .te-sub'); if (slot) { e.preventDefault(); e.stopPropagation(); slot.parentNode.textContent = ''; return; }
      if (guardForm()) { e.preventDefault(); e.stopPropagation(); askDiscard(); }
    }
    // Ctrl/Cmd+Enter saves the open sheet
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      var sh = $('#sheet-root .sheet'); if (!sh) return;
      var f = $('form[data-dirty-guard]', sh); var btn = f && $('#sheet-root .sheet-foot button[type=submit][form="' + f.id + '"]');
      if (btn && !btn.disabled) { e.preventDefault(); e.stopPropagation(); f.requestSubmit(btn); }
    }
  }, true);

  // ---- events from the server ----
  document.body.addEventListener('teRefresh', function () {
    if (!view()) return;
    req(stateURL(['new', 'edit', 'from', 'sheet']), '#te-view', 'outerHTML', false);
  });
  document.body.addEventListener('closeSheet', function () { var f = guardForm(); if (f) delete f.dataset.dirty; if (window.gb) window.gb.closeSheet(); });

  // ---- keys: i r (insert row), i c (insert column); command menu entry ----
  var iPending = 0;
  function typing(t) { return t && (/INPUT|TEXTAREA|SELECT/.test(t.tagName) || t.isContentEditable); }
  document.addEventListener('keydown', function (e) {
    if (e.ctrlKey || e.metaKey || e.altKey || typing(e.target) || $('dialog[open]') || !view()) return;
    if (iPending && Date.now() - iPending < 1200) {
      iPending = 0;
      if (e.key === 'r') { var a = $('#te-insert-row'); if (a) { e.preventDefault(); a.click(); } }
      else if (e.key === 'c') { var c = $('.te-insmenu a[href*="new=column"]'); if (c) { e.preventDefault(); c.click(); } }
      return;
    }
    if (e.key === 'i') iPending = Date.now();
  });
  window.addEventListener('gb:command', function (e) {
    if (e.detail && e.detail.action === 'tables:insert-row') {
      var a = $('#te-insert-row'); if (a) a.click(); else if (window.gb) window.gb.toast('Open a table first.', true);
    }
  });
})();
