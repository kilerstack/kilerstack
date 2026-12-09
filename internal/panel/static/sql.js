// kilerstack panel, SQL Editor module: highlighted editor, tabs, Run as / Row limit menus,
// saved-query menu, result hooks. No framework, no build step. Loaded on every full page;
// it does nothing unless the page holds #sql-form or the SQL sidebar.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };
  var isMac = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
  var toast = function (m, bad) { if (window.gb && window.gb.toast) window.gb.toast(m, bad); };

  function lsGet(k, d) { try { var v = localStorage.getItem(k); return v === null ? d : JSON.parse(v); } catch (_) { return d; } }
  function lsSet(k, v) { try { localStorage.setItem(k, JSON.stringify(v)); } catch (_) {} }
  function el(tag, cls) { var e = document.createElement(tag); if (cls) e.className = cls; return e; }
  function rand() { return Math.random().toString(36).slice(2, 8); }

  var ICONS = {
    x: '<path d="M6 6l12 12M18 6L6 18"/>', plus: '<path d="M12 5v14M5 12h14"/>',
    external: '<path d="M14 4h6v6M20 4l-9 9"/><path d="M18 14v5a1 1 0 01-1 1H5a1 1 0 01-1-1V7a1 1 0 011-1h5"/>',
    edit: '<path d="M4 20l4-1 11-11-3-3L5 16l-1 4z"/>', copy: '<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 012-2h9"/>',
    heart: '<path d="M12 20s-7.5-4.6-7.5-10A4.3 4.3 0 0112 7.2 4.3 4.3 0 0119.5 10c0 5.4-7.5 10-7.5 10z"/>',
    download: '<path d="M12 4v11M7 11l5 5 5-5M5 20h14"/>', trash: '<path d="M4 7h16M10 11v6M14 11v6"/><path d="M6 7l1 13h10l1-13M9 7V4h6v3"/>'
  };
  function svg(name, size) {
    var s = size || 14;
    return '<svg class="ic" width="' + s + '" height="' + s + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">' + ICONS[name] + '</svg>';
  }

  // ---------------------------------------------------------------- tokenizer
  var KW = {}, TY = {};
  ('select from where and or not in is null as join left right inner outer full cross natural on using group by order having limit offset union intersect except all distinct ' +
   'insert into values update set delete create alter drop table index view function trigger policy schema extension type sequence materialized if exists primary key foreign references ' +
   'constraint unique check default returning with recursive case when then else end begin commit rollback grant revoke to for each row execute procedure returns language security definer ' +
   'invoker replace enable disable level cascade restrict like ilike between asc desc true false over partition window filter lateral truncate explain analyze vacuum comment rename add column ' +
   'only do declare return loop while perform raise notice exception nulls first last any some cast interval array current_user session_user current_timestamp current_date new old after before ' +
   'instead of generated always identity stored owner role user usage unlogged temporary temp concurrently similar collate cube rollup grouping sets fetch next rows only ties tablesample ' +
   'savepoint release start transaction isolation read write immediate deferred deferrable initially no action matched merge conflict nothing').split(' ').forEach(function (w) { KW[w] = 1; });
  ('int integer bigint smallint serial bigserial smallserial text varchar char character boolean bool uuid timestamp timestamptz date time timetz numeric decimal real float float4 float8 double precision ' +
   'json jsonb bytea citext inet cidr macaddr money oid regclass tsvector tsquery vector bit varying int2 int4 int8 void record trigger_type').split(' ').forEach(function (w) { TY[w] = 1; });

  var reWord = /[A-Za-z_À-￿][A-Za-z0-9_$À-￿]*/y, reNum = /\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|\.\d+/y, reDollar = /\$([A-Za-z_][A-Za-z0-9_]*)?\$/y, reParam = /\$\d+/y, reSp = /\s+/y;

  // tokenize returns [{c, s, b}] where c is com, str, id, kw, type, fn, num, ws or op, and b marks the body of a $$ string.
  function tokenize(src, depth, body, out) {
    out = out || [];
    var i = 0, n = src.length, j, m;
    function push(c, s) { out.push({ c: c, s: s, b: body }); }
    while (i < n) {
      var ch = src.charAt(i);
      if (ch === '-' && src.charAt(i + 1) === '-') { j = src.indexOf('\n', i); if (j < 0) j = n; push('com', src.slice(i, j)); i = j; continue; }
      if (ch === '/' && src.charAt(i + 1) === '*') { j = src.indexOf('*/', i + 2); j = j < 0 ? n : j + 2; push('com', src.slice(i, j)); i = j; continue; }
      if (ch === "'") {
        j = i + 1;
        while (j < n) { if (src.charAt(j) === "'") { if (src.charAt(j + 1) === "'") { j += 2; continue; } j++; break; } j++; }
        push('str', src.slice(i, j)); i = j; continue;
      }
      if (ch === '"') { j = src.indexOf('"', i + 1); j = j < 0 ? n : j + 1; push('id', src.slice(i, j)); i = j; continue; }
      if (ch === '$') {
        reDollar.lastIndex = i; m = reDollar.exec(src);
        if (m) {
          var tag = m[0], bs = i + tag.length, end = src.indexOf(tag, bs);
          push('str', tag);
          var inner = end < 0 ? src.slice(bs) : src.slice(bs, end);
          if (depth < 2) tokenize(inner, depth + 1, true, out); else push('str', inner);
          if (end >= 0) push('str', tag);
          i = end < 0 ? n : end + tag.length; continue;
        }
        reParam.lastIndex = i; m = reParam.exec(src);
        if (m) { push('num', m[0]); i += m[0].length; continue; }
      }
      if (ch >= '0' && ch <= '9' || (ch === '.' && src.charAt(i + 1) >= '0' && src.charAt(i + 1) <= '9')) {
        reNum.lastIndex = i; m = reNum.exec(src);
        if (m) { push('num', m[0]); i += m[0].length; continue; }
      }
      reWord.lastIndex = i; m = reWord.exec(src);
      if (m) {
        var w = m[0], lw = w.toLowerCase(), c = 'id';
        if (KW[lw]) c = 'kw';
        else if (TY[lw]) c = 'type';
        else { j = i + w.length; while (j < n && (src.charAt(j) === ' ' || src.charAt(j) === '\t')) j++; if (src.charAt(j) === '(') c = 'fn'; }
        push(c, w); i += w.length; continue;
      }
      reSp.lastIndex = i; m = reSp.exec(src);
      if (m) { push('ws', m[0]); i += m[0].length; continue; }
      push('op', ch); i++;
    }
    return out;
  }
  function esc(s) { return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;'); }
  function highlight(src) {
    if (src.length > 300000) return esc(src);
    var out = '';
    tokenize(src, 0, false).forEach(function (t) {
      out += (t.c === 'ws' || t.c === 'op') ? esc(t.s) : '<span class="tk-' + t.c + '">' + esc(t.s) + '</span>';
    });
    return out;
  }

  // Prettify: upper-case keywords; one-line statements also get a line break before the main clauses.
  var CLAUSE = { from: 1, where: 1, group: 1, order: 1, having: 1, limit: 1, offset: 1, union: 1, returning: 1, values: 1, join: 1, left: 1, right: 1, inner: 1, full: 1, cross: 1 };
  var JOINMOD = { left: 1, right: 1, inner: 1, full: 1, cross: 1, outer: 1, natural: 1 };
  function prettify(src) {
    var toks = tokenize(src, 0, false), stmts = [[]], depth = 0;
    toks.forEach(function (t) {
      stmts[stmts.length - 1].push(t);
      if (!t.b && t.c === 'op') { if (t.s === '(') depth++; else if (t.s === ')') depth = Math.max(0, depth - 1); else if (t.s === ';' && depth === 0) stmts.push([]); }
    });
    var out = '';
    stmts.forEach(function (st) {
      var raw = st.map(function (t) { return t.s; }).join(''), one = raw.trim().indexOf('\n') < 0 && raw.indexOf('$') < 0 && raw.indexOf('--') < 0;
      var d = 0, prev = '', started = false, text = '';
      st.forEach(function (t) {
        var s = t.s;
        if (t.b) { text += s; return; }
        if (t.c === 'op') { if (s === '(') d++; else if (s === ')') d = Math.max(0, d - 1); }
        if (t.c === 'kw') {
          var w = s.toLowerCase(); s = s.toUpperCase();
          if (one && d === 0 && started) {
            if ((CLAUSE[w] && !(w === 'join' && JOINMOD[prev]) && !(JOINMOD[w] && JOINMOD[prev])) || ((w === 'and' || w === 'or') && /\bWHERE\b/.test(text))) {
              text = text.replace(/[ \t]+$/, '') + '\n' + (w === 'and' || w === 'or' ? '  ' : '');
            }
          }
          prev = w;
        } else if (t.c !== 'ws') prev = '';
        if (t.c !== 'ws') started = true;
        text += s;
      });
      out += text;
    });
    return out.replace(/[ \t]+$/gm, '');
  }

  // ---------------------------------------------------------------- state
  var ctx = null;          // the page that is open: {form, ref, ta, hl, gut, errline}
  var T = { tabs: [], active: '' };
  var RES = {};            // result html per tab, kept while the page stays open
  var runTab = '', pending = {}, errLine = 0, saveTimer = 0, hlTimer = 0;
  var prefs = lsGet('gb-sql-prefs', {});
  function savePrefs() { lsSet('gb-sql-prefs', prefs); }
  var tabsKey = function () { return 'gb-sql-tabs:' + ctx.ref; };
  function tabOf(k) { for (var i = 0; i < T.tabs.length; i++) if (T.tabs[i].k === k) return T.tabs[i]; return null; }
  function activeTab() { return tabOf(T.active); }
  function dirty(t) { return t.id ? t.sql !== t.base : t.sql.trim() !== ''; }
  function saveTabsNow() { if (!ctx) return; clearTimeout(saveTimer); lsSet(tabsKey(), { v: 1, active: T.active, tabs: T.tabs }); }
  function saveTabsSoon() { clearTimeout(saveTimer); saveTimer = setTimeout(saveTabsNow, 400); }
  function syncActive() {
    if (!ctx) return;
    var t = activeTab(); if (!t) return;
    t.sql = ctx.ta.value;
    var r = $('#sql-result'); if (r) RES[ctx.ref + ':' + t.k] = r.innerHTML;
  }

  // ---------------------------------------------------------------- editor
  function refresh() {
    var v = ctx.ta.value;
    ctx.hl.innerHTML = highlight(v) + '\n';
    var lines = v.split('\n').length;
    if (lines !== ctx.lines || errLine !== ctx.gerr) {
      ctx.lines = lines; ctx.gerr = errLine;
      var g = '';
      for (var i = 1; i <= lines; i++) g += (i === errLine ? '<span class="gerr">' + i + '</span>' : i) + (i < lines ? '\n' : '');
      ctx.gut.innerHTML = g;
    }
    syncScroll();
  }
  function syncScroll() {
    if (!ctx) return;
    var ta = ctx.ta;
    ctx.hl.scrollTop = ta.scrollTop; ctx.hl.scrollLeft = ta.scrollLeft; ctx.gut.scrollTop = ta.scrollTop;
    if (errLine) { ctx.errline.hidden = false; ctx.errline.style.top = (12 + (errLine - 1) * 20 - ta.scrollTop) + 'px'; } else ctx.errline.hidden = true;
  }
  function setText(v) { ctx.ta.value = v; ctx.lines = 0; ctx.ta.scrollTop = 0; ctx.ta.scrollLeft = 0; refresh(); updateSel(); }
  function insert(text, s, e) {
    var ta = ctx.ta; ta.focus();
    if (s !== undefined) ta.setSelectionRange(s, e);
    var a = ta.selectionStart, b = ta.selectionEnd, ok = false;
    try { ok = document.execCommand('insertText', false, text); } catch (_) {}
    if (!ok) { ta.setRangeText(text, a, b, 'end'); ta.dispatchEvent(new Event('input', { bubbles: true })); }
  }
  function lineStart(v, i) { return v.lastIndexOf('\n', i - 1) + 1; }
  function onEnter(e) {
    var ta = ctx.ta, v = ta.value, s = ta.selectionStart, en = ta.selectionEnd;
    var ls = lineStart(v, s), line = v.slice(ls, s), ind = /^[ \t]*/.exec(line)[0];
    var open = /(\(|\bbegin|\bthen|\bloop|\bas\s+\$\w*\$|\$\w*\$)\s*$/i.test(line);
    var extra = open ? '  ' : '';
    e.preventDefault();
    if (open && /\($/.test(line.trimEnd()) && v.charAt(en) === ')') insert('\n' + ind + extra + '\n' + ind);
    else insert('\n' + ind + extra);
    if (open && /\($/.test(line.trimEnd()) && v.charAt(en) === ')') { var p = ta.selectionStart - ind.length - 1; ta.setSelectionRange(p, p); }
  }
  function indentLines(out) {
    var ta = ctx.ta, v = ta.value, s = ta.selectionStart, en = ta.selectionEnd;
    var a = lineStart(v, s), b = en > s && v.charAt(en - 1) === '\n' ? en - 1 : en, e2 = v.indexOf('\n', b); if (e2 < 0) e2 = v.length;
    var block = v.slice(a, e2), lines = block.split('\n'), delta = 0, first = 0;
    lines = lines.map(function (l, i) {
      if (out) { var m = /^( {1,2}|\t)/.exec(l); if (m) { if (i === 0) first = -m[0].length; delta -= m[0].length; return l.slice(m[0].length); } return l; }
      delta += 2; if (i === 0) first = 2; return '  ' + l;
    });
    insert(lines.join('\n'), a, e2);
    ta.setSelectionRange(Math.max(a, s + first), en + delta);
  }
  function toggleComment() {
    var ta = ctx.ta, v = ta.value, s = ta.selectionStart, en = ta.selectionEnd;
    var a = lineStart(v, s), b = en > s && v.charAt(en - 1) === '\n' ? en - 1 : en, e2 = v.indexOf('\n', b); if (e2 < 0) e2 = v.length;
    var lines = v.slice(a, e2).split('\n'), all = lines.every(function (l) { return !l.trim() || /^\s*--/.test(l); });
    lines = lines.map(function (l) { if (!l.trim()) return l; return all ? l.replace(/^(\s*)-- ?/, '$1') : l.replace(/^(\s*)/, '$1-- '); });
    insert(lines.join('\n'), a, e2);
    ta.setSelectionRange(a, a + lines.join('\n').length);
  }
  function doPrettify() {
    var ta = ctx.ta, nv = prettify(ta.value);
    if (nv === ta.value) { toast('Nothing to change.', false); return; }
    insert(nv, 0, ta.value.length);
  }
  function updateSel() {
    if (!ctx) return;
    var ta = ctx.ta, has = ta.selectionEnd > ta.selectionStart && ta.value.slice(ta.selectionStart, ta.selectionEnd).trim() !== '';
    var l = $('#run-label'); if (l) l.textContent = has ? 'Run selection' : 'Run';
  }
  function gotoLine(line, col) {
    var ta = ctx.ta, v = ta.value, idx = 0;
    for (var i = 1; i < line; i++) { var n = v.indexOf('\n', idx); if (n < 0) { idx = v.length; break; } idx = n + 1; }
    idx = Math.min(v.length, idx + Math.max(0, (col || 1) - 1));
    ta.focus(); ta.setSelectionRange(idx, idx);
    var top = (line - 1) * 20, vis = ta.clientHeight;
    if (top < ta.scrollTop + 20 || top > ta.scrollTop + vis - 60) ta.scrollTop = Math.max(0, top - Math.floor(vis / 3));
    syncScroll();
  }
  function markError(line, col) { errLine = line; ctx.lines = 0; refresh(); gotoLine(line, col); }
  function clearError() { if (errLine) { errLine = 0; if (ctx) { ctx.lines = 0; refresh(); } } }

  function bindEditor() {
    var ta = ctx.ta;
    ta.addEventListener('input', function () {
      var t = activeTab(); if (t) { t.sql = ta.value; saveTabsSoon(); stateLabel(); renderTabs(); }
      clearError(); cancelAnimationFrame(hlTimer); hlTimer = requestAnimationFrame(refresh);
    });
    ta.addEventListener('scroll', syncScroll);
    ['select', 'keyup', 'mouseup'].forEach(function (n) { ta.addEventListener(n, updateSel); });
    ta.addEventListener('keydown', function (e) {
      var mod = e.ctrlKey || e.metaKey;
      if (e.key === 'Enter' && !mod && !e.shiftKey && !e.altKey && !e.isComposing) onEnter(e);
      else if (e.key === 'Tab' && !mod && !e.altKey) {
        // Tab must not trap the keyboard (WCAG 2.1.2). It indents only while text is selected;
        // without a selection it moves focus. Ctrl+] and Ctrl+[ indent and outdent at any time.
        if (ta.selectionStart === ta.selectionEnd) return;
        e.preventDefault();
        indentLines(e.shiftKey);
      } else if (mod && !e.altKey && (e.key === ']' || e.key === '[')) {
        e.preventDefault();
        indentLines(e.key === '[');
      } else if (e.key === 'Escape' && ta.selectionStart !== ta.selectionEnd) { ta.setSelectionRange(ta.selectionEnd, ta.selectionEnd); }
      else if (mod && e.key === '/') { e.preventDefault(); toggleComment(); }
    });
  }

  // ---------------------------------------------------------------- tabs
  function tabName(t) { return t.name || 'Untitled query'; }
  function renderTabs() {
    if (!ctx) return;
    var bar = $('#sql-tabs'); if (!bar) return;
    bar.textContent = '';
    T.tabs.forEach(function (t) {
      var on = t.k === T.active, d = el('div', 'sql-tab'); d.setAttribute('role', 'presentation'); d.dataset.active = on ? '1' : '';
      var b = el('button', 'tn' + (t.id ? '' : ' draft')); b.type = 'button'; b.setAttribute('role', 'tab'); b.setAttribute('aria-selected', on ? 'true' : 'false');
      b.tabIndex = on ? 0 : -1; b.dataset.tab = t.k; b.title = tabName(t); b.textContent = tabName(t);
      if (dirty(t)) { var dt = el('span', 'dirty'); dt.textContent = '●'; dt.setAttribute('aria-label', 'unsaved changes'); b.appendChild(dt); }
      var x = el('button', 'tx'); x.type = 'button'; x.dataset.closeTab = t.k; x.setAttribute('aria-label', 'Close ' + tabName(t)); x.innerHTML = svg('x', 12);
      d.appendChild(b); d.appendChild(x); bar.appendChild(d);
    });
    var add = el('button', 'sql-tab-add'); add.type = 'button'; add.dataset.sqlNewtab = '1'; add.setAttribute('aria-label', 'New query tab'); add.title = 'New query'; add.innerHTML = svg('plus', 16);
    bar.appendChild(add);
  }
  function stateLabel() {
    var t = activeTab(), s = $('#sql-state'); if (!t || !s) return;
    var txt = t.id ? (dirty(t) ? 'Unsaved changes' : 'Saved') : 'Not saved';
    if (prefs.rollback) txt += ' · Roll back after run is on';
    s.textContent = txt;
    var fl = $('#sql-fav-label'); if (fl) { var li = t.id && $('#sqlbar .sqlrow[data-snip="' + t.id + '"]'); fl.textContent = li && li.dataset.fav === '1' ? 'Remove from favorites' : 'Add to favorites'; }
  }
  function urlFor(t) { return '/projects/' + encodeURIComponent(ctx.ref) + '/sql' + (t && t.id ? '?id=' + t.id : ''); }
  function setURL(t) { try { history.replaceState(history.state, '', urlFor(t)); } catch (_) {} }
  function markSidebar() {
    var t = activeTab();
    $$('#sqlbar .sqlrow > a[aria-current]').forEach(function (a) { a.removeAttribute('aria-current'); });
    if (t && t.id) $$('#sqlbar .sqlrow[data-snip="' + t.id + '"] > a').forEach(function (a) { a.setAttribute('aria-current', 'page'); });
  }
  function showResult(t) {
    var r = $('#sql-result'); if (!r) return;
    var h = RES[ctx.ref + ':' + t.k];
    if (h) { r.innerHTML = h; if (window.htmx) htmx.process(r); var p = $('#sql-errpos', r); if (p) { errLine = +p.dataset.line; ctx.lines = 0; refresh(); } }
    else r.innerHTML = '<p class="sql-hint">Click <kbd>Run</kbd> to execute your query.</p>';
  }
  function activate(k, noFocus) {
    var t = tabOf(k); if (!t) return;
    syncActive(); errLine = 0;
    T.active = k; setText(t.sql); showResult(t);
    setURL(t); renderTabs(); stateLabel(); markSidebar(); saveTabsNow();
    if (!noFocus) ctx.ta.focus();
  }
  function addTab(t) { T.tabs.push(t); return t; }
  function newTab(sql, name) {
    var cur = activeTab();
    if (!sql && cur && !cur.id && !cur.sql.trim()) { ctx.ta.focus(); return; }
    var t = addTab({ k: 't' + rand(), id: null, name: name || '', sql: sql || '', base: '' });
    activate(t.k);
  }
  function closeTab(k) {
    var t = tabOf(k); if (!t) return;
    if (k === T.active) syncActive();
    if (dirty(t) && prefs.confirm !== false && !window.confirm('Discard the unsaved changes in "' + tabName(t) + '"?')) return;
    var i = T.tabs.indexOf(t); T.tabs.splice(i, 1); delete RES[ctx.ref + ':' + k];
    if (!T.tabs.length) T.tabs.push({ k: 't' + rand(), id: null, name: '', sql: '', base: '' });
    if (k === T.active) { T.active = ''; activate(T.tabs[Math.min(i, T.tabs.length - 1)].k); } else { renderTabs(); saveTabsNow(); }
  }

  function initPage(form) {
    form.dataset.init = '1';
    ctx = { form: form, ref: form.dataset.ref, ta: $('#sqled-input', form), hl: $('#sqled-hl', form), gut: $('#sqled-gutter', form), errline: $('#sqled-errline', form), lines: 0 };
    errLine = 0;
    var s = lsGet(tabsKey(), null);
    T = s && Array.isArray(s.tabs) ? { tabs: s.tabs.filter(function (t) { return t && t.k; }), active: s.active || '' } : { tabs: [], active: '' };
    var serverSQL = ctx.ta.value, key = form.dataset.key, src = form.dataset.src, name = form.dataset.name || '', t;
    if (form.dataset.given && key) {
      if (src === 'snippet') {
        t = tabOf(key);
        if (t) { if (!dirty(t)) t.sql = serverSQL; t.base = serverSQL; t.name = name; t.id = +form.dataset.id; }
        else t = addTab({ k: key, id: +form.dataset.id, name: name, sql: serverSQL, base: serverSQL });
        T.active = key;
      } else {
        var cur = tabOf(T.active);
        if (src === 'new' && cur && !cur.id && !cur.sql.trim()) { /* the empty tab is the new tab */ }
        else {
          if (cur && !cur.id && !cur.sql.trim()) T.tabs.splice(T.tabs.indexOf(cur), 1);
          t = addTab({ k: key, id: null, name: src === 'new' ? '' : name, sql: serverSQL, base: '' });
          T.active = key;
        }
        setURL(null);
      }
    }
    if (!T.tabs.length) addTab({ k: 't' + rand(), id: null, name: '', sql: '', base: '' });
    if (!tabOf(T.active)) T.active = T.tabs[0].k;
    t = activeTab();
    bindEditor();
    setText(t.sql);
    showResult(t);
    if (form.dataset.given && src === 'snippet') setURL(t);
    applyPrefs(); renderTabs(); stateLabel(); markSidebar(); saveTabsNow();
    var h = lsGet('gb-sql-edh', 0); if (h > 96) form.style.setProperty('--ed-h', h + 'px');
    ctx.ta.focus();
    macLabels();
  }

  // ---------------------------------------------------------------- toolbar prefs
  function roleLabel() {
    var r = prefs.role || 'postgres';
    if (r === 'authenticated' && prefs.user) return 'authenticated · ' + (prefs.userLabel || prefs.user.slice(0, 8)).slice(0, 22);
    return r;
  }
  function applyPrefs() {
    var f = ctx.form, q = new URLSearchParams(location.search);
    if (q.has('role')) { prefs.role = f.dataset.role; prefs.user = f.dataset.user || ''; prefs.userLabel = ''; }
    if (q.has('limit')) prefs.limit = f.dataset.limit;
    var role = prefs.role || 'postgres', limit = prefs.limit || '100';
    $('#sql-role').value = role; $('#sql-user').value = role === 'authenticated' ? (prefs.user || '') : '';
    $('#sql-limit').value = limit; $('#sql-rollback').value = prefs.rollback ? '1' : '';
    var rl = $('#sql-role-label'); if (rl) rl.textContent = roleLabel();
    // A role other than postgres changes what a query returns: the button says so by its color.
    var rs = $('#sql-rolemenu > summary'); if (rs) rs.classList.toggle('warn', role !== 'postgres');
    var ll = $('#sql-limit-label'); if (ll) ll.textContent = limit === 'none' ? 'No limit' : Number(limit).toLocaleString('en-US') + ' rows';
    $$('[data-sql-role]').forEach(function (b) { b.setAttribute('aria-checked', b.dataset.sqlRole === role ? 'true' : 'false'); });
    $$('[data-sql-limit]').forEach(function (b) { b.setAttribute('aria-checked', b.dataset.sqlLimit === limit ? 'true' : 'false'); });
    $$('[data-sql-opt]').forEach(function (b) {
      var on = b.dataset.sqlOpt === 'rollback' ? !!prefs.rollback : prefs.confirm !== false;
      b.setAttribute('aria-checked', on ? 'true' : 'false');
    });
    var up = $('#sql-userpick'); if (up) up.hidden = role !== 'authenticated';
    var us = $('#sql-usersel');
    if (us) {
      us.textContent = '';
      if (prefs.user) {
        us.appendChild(document.createTextNode('Acting as ')); var b = el('b'); b.textContent = prefs.userLabel || prefs.user; us.appendChild(b);
        us.appendChild(document.createTextNode(' ')); var c = el('button', 'btn-link'); c.type = 'button'; c.dataset.sqlUserClear = '1'; c.textContent = 'Clear'; us.appendChild(c);
      } else us.textContent = 'No user picked: auth.uid() is null.';
    }
    var note = $('#sql-rolenote');
    if (note) note.textContent = role === 'postgres' || role === 'service_role' ? 'Bypasses RLS and can return all rows.' : 'Row Level Security applies. Changes run inside a transaction.';
    stateLabel();
  }
  function loadUsers(q) {
    var box = $('#sql-userlist'); if (!box || !ctx) return;
    fetch('/projects/' + encodeURIComponent(ctx.ref) + '/sql/_users?q=' + encodeURIComponent(q || ''), { credentials: 'same-origin' })
      .then(function (r) { return r.text(); }).then(function (h) { box.innerHTML = h; });
  }
  function macLabels() { if (isMac) $$('.kbd-mod2').forEach(function (k) { k.textContent = k.textContent.replace('Ctrl', '⌘'); }); }

  // ---------------------------------------------------------------- save and friends
  function save() {
    if (!ctx) return;
    syncActive();
    var t = activeTab();
    if (!t.sql.trim()) { toast('Nothing to save. Type a query first.', true); return; }
    pending[t.k] = t.sql;
    htmx.ajax('POST', '/projects/' + encodeURIComponent(ctx.ref) + '/sql/save', { values: { id: t.id || '', name: t.id ? '' : (t.name || ''), sql: t.sql, tab: t.k }, target: '#live', swap: 'none' });
  }
  function download(name, text) {
    var a = el('a'), u = URL.createObjectURL(new Blob([text], { type: 'application/sql' }));
    a.href = u; a.download = (name || 'query').toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/^-+|-+$/g, '') + '.sql';
    a.setAttribute('hx-boost', 'false'); document.body.appendChild(a); a.click(); a.remove(); setTimeout(function () { URL.revokeObjectURL(u); }, 2000);
  }
  function post(path, values) { htmx.ajax('POST', '/projects/' + encodeURIComponent(ctx.ref) + '/sql/' + path, { values: values, target: '#live', swap: 'none' }); }
  function toggleFav() {
    var t = activeTab(); syncActive();
    if (!t.id) { toast('Save the query first, then add it to favorites.', true); return; }
    var li = $('#sqlbar .sqlrow[data-snip="' + t.id + '"]');
    post('fav', { id: t.id, on: li && li.dataset.fav === '1' ? '0' : '1' });
  }
  function runAct(a) {
    if (!ctx) return;
    if (a === 'save') save();
    else if (a === 'fav') toggleFav();
    else if (a === 'prettify') doPrettify();
    else if (a === 'download') { syncActive(); var t = activeTab(); download(tabName(t), t.sql); }
  }

  document.body.addEventListener('sqlSaved', function (e) {
    if (!ctx) return;
    var d = e.detail || {}, t = tabOf(d.tab); if (!t) return;
    var text = pending[d.tab]; delete pending[d.tab];
    var oldK = t.k, nk = 's' + d.id;
    if (tabOf(nk) && tabOf(nk) !== t) T.tabs.splice(T.tabs.indexOf(tabOf(nk)), 1);
    t.k = nk; t.id = d.id; t.name = d.name; t.base = text !== undefined ? text : t.sql;
    if (T.active === oldK) T.active = nk;
    if (RES[ctx.ref + ':' + oldK] !== undefined) { RES[ctx.ref + ':' + nk] = RES[ctx.ref + ':' + oldK]; delete RES[ctx.ref + ':' + oldK]; }
    if (T.active === nk) setURL(t);
    renderTabs(); stateLabel(); markSidebar(); saveTabsNow();
  });
  document.body.addEventListener('sqlRenamed', function (e) {
    if (!ctx) return; var d = e.detail || {};
    T.tabs.forEach(function (t) { if (t.id === d.id) t.name = d.name; });
    renderTabs(); saveTabsNow();
  });
  document.body.addEventListener('sqlDeleted', function (e) {
    if (!ctx) return; var d = e.detail || {};
    T.tabs.forEach(function (t) { if (t.id === d.id) { t.id = null; t.base = ''; } });
    if (activeTab() && !activeTab().id) setURL(null);
    renderTabs(); stateLabel(); saveTabsNow();
  });
  document.body.addEventListener('sqlFav', function () { setTimeout(stateLabel, 30); });

  // ---------------------------------------------------------------- context menu of a saved query
  var ctxMenu = null;
  function closeCtx() { if (ctxMenu) { ctxMenu.remove(); ctxMenu = null; } $$('.sqlmore[aria-expanded]').forEach(function (b) { b.removeAttribute('aria-expanded'); }); }
  function openCtx(li, x, y) {
    closeCtx();
    var id = li.dataset.snip, fav = li.dataset.fav === '1', ref = $('#sqlbar').dataset.ref, base = '/projects/' + encodeURIComponent(ref) + '/sql';
    var m = el('div', 'sql-ctx'); m.setAttribute('role', 'menu');
    var items = [
      ['Open in new tab', 'external', function () { openSnippet(id, li.querySelector('a').href); }],
      ['Rename query', 'edit', function () { htmx.ajax('GET', base + '/_rename?id=' + id, { target: '#modal-root', swap: 'innerHTML' }); }],
      ['Duplicate query', 'copy', function () { htmx.ajax('POST', base + '/dup', { values: { id: id }, target: '#live', swap: 'none' }); }],
      [fav ? 'Remove from favorites' : 'Add to favorites', 'heart', function () { htmx.ajax('POST', base + '/fav', { values: { id: id, on: fav ? '0' : '1' }, target: '#live', swap: 'none' }); }],
      ['Export query', 'download', function () { var a = el('a'); a.href = base + '/snippets/' + id + '/export'; a.download = ''; a.setAttribute('hx-boost', 'false'); document.body.appendChild(a); a.click(); a.remove(); }],
      '-',
      ['Delete query', 'trash', function () { htmx.ajax('GET', base + '/_delete?id=' + id, { target: '#modal-root', swap: 'innerHTML' }); }, true]
    ];
    items.forEach(function (it) {
      if (it === '-') { m.appendChild(el('hr')); return; }
      var b = el('button', it[3] ? 'dng' : ''); b.type = 'button'; b.setAttribute('role', 'menuitem'); b.innerHTML = svg(it[1], 16);
      var s = el('span'); s.textContent = it[0]; b.appendChild(s);
      b.addEventListener('click', function () { closeCtx(); it[2](); });
      m.appendChild(b);
    });
    document.body.appendChild(m); ctxMenu = m;
    var w = m.offsetWidth, h = m.offsetHeight;
    m.style.left = Math.max(8, Math.min(x, window.innerWidth - w - 8)) + 'px';
    m.style.top = Math.max(8, Math.min(y, window.innerHeight - h - 8)) + 'px';
    var f = m.querySelector('button'); if (f) f.focus();
  }
  function openSnippet(id, href) {
    if (ctx && tabOf('s' + id)) { activate('s' + id); return; }
    if (window.gb && window.gb.go) window.gb.go(href); else location.href = href;
  }
  document.addEventListener('contextmenu', function (e) {
    var li = e.target.closest && e.target.closest('#sqlbar .sqlrow[data-snip]');
    if (li) { e.preventDefault(); openCtx(li, e.clientX, e.clientY); }
  });
  document.addEventListener('keydown', function (e) {
    if (!ctxMenu) return;
    var bs = $$('button', ctxMenu), i = bs.indexOf(document.activeElement);
    if (e.key === 'Escape') { e.preventDefault(); closeCtx(); }
    else if (e.key === 'ArrowDown') { e.preventDefault(); bs[(i + 1) % bs.length].focus(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); bs[(i - 1 + bs.length) % bs.length].focus(); }
  });
  window.addEventListener('resize', closeCtx);

  // ---------------------------------------------------------------- clicks
  document.addEventListener('click', function (e) {
    var t = e.target;
    if (ctxMenu && !t.closest('.sql-ctx')) closeCtx();
    var more = t.closest('[data-sql-menu]');
    if (more) { e.preventDefault(); var r = more.getBoundingClientRect(); more.setAttribute('aria-expanded', 'true'); openCtx(more.closest('.sqlrow'), r.left, r.bottom + 2); return; }
    var nw = t.closest('[data-sql-new]');
    if (nw && ctx) { e.preventDefault(); e.stopPropagation(); newTab(); return; }
    var lnk = t.closest('#sqlbar .sqlrow[data-snip] > a');
    if (lnk && ctx && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
      var id = lnk.closest('.sqlrow').dataset.snip;
      if (tabOf('s' + id)) { e.preventDefault(); e.stopPropagation(); activate('s' + id); return; }
    }
    if (!ctx) {
      if (t.closest('[data-sql-pause]')) pause();
      return;
    }
    var tb = t.closest('[data-tab]'); if (tb) { if (tb.dataset.tab !== T.active) activate(tb.dataset.tab); return; }
    var tx = t.closest('[data-close-tab]'); if (tx) { closeTab(tx.dataset.closeTab); return; }
    if (t.closest('[data-sql-newtab]')) { newTab(); return; }
    var ro = t.closest('[data-sql-role]');
    if (ro) {
      prefs.role = ro.dataset.sqlRole; if (prefs.role !== 'authenticated') { prefs.user = ''; prefs.userLabel = ''; }
      savePrefs(); applyPrefs();
      if (prefs.role === 'authenticated') { e.stopPropagation(); loadUsers(''); }
      return;
    }
    var us = t.closest('[data-sql-user]');
    if (us) { prefs.user = us.dataset.sqlUser; prefs.userLabel = us.dataset.label; savePrefs(); applyPrefs(); return; }
    if (t.closest('[data-sql-user-clear]')) { e.stopPropagation(); prefs.user = ''; prefs.userLabel = ''; savePrefs(); applyPrefs(); return; }
    var lm = t.closest('[data-sql-limit]'); if (lm) { prefs.limit = lm.dataset.sqlLimit; savePrefs(); applyPrefs(); return; }
    var op = t.closest('[data-sql-opt]');
    if (op) { if (op.dataset.sqlOpt === 'rollback') prefs.rollback = !prefs.rollback; else prefs.confirm = prefs.confirm === false; savePrefs(); applyPrefs(); return; }
    var ac = t.closest('[data-sql-act]'); if (ac) { runAct(ac.dataset.sqlAct); return; }
    var gt = t.closest('[data-sql-goto]'); if (gt) { gotoLine(+gt.dataset.sqlGoto, +gt.dataset.col); return; }
  }, true);
  document.addEventListener('keydown', function (e) { if (e.key === 'Enter' && e.target.id === 'sql-userq') e.preventDefault(); });
  document.addEventListener('input', function (e) {
    if (e.target.id === 'sql-userq') { clearTimeout(e.target._t); var v = e.target.value; e.target._t = setTimeout(function () { loadUsers(v); }, 250); }
  });
  document.addEventListener('toggle', function (e) {
    var d = e.target;
    if (d.id === 'sql-rolemenu' && d.open && prefs.role === 'authenticated') loadUsers('');
    if (d.matches && d.matches('details[data-grp]')) { var g = lsGet('gb-sql-grp', {}); g[d.dataset.grp] = d.open; lsSet('gb-sql-grp', g); }
  }, true);

  // ---------------------------------------------------------------- keys
  document.addEventListener('keydown', function (e) {
    if (!ctx || !ctx.form.isConnected) return;
    var mod = e.ctrlKey || e.metaKey;
    if (mod && e.key === 'Enter') { e.preventDefault(); if (!ctx.form.classList.contains('htmx-request')) ctx.form.requestSubmit(); }
    else if (mod && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 's') { e.preventDefault(); save(); }
    else if (e.altKey && e.shiftKey && (e.code === 'KeyF' || e.key.toLowerCase() === 'f')) { e.preventDefault(); doPrettify(); }
    else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      var tb = e.target.closest && e.target.closest('[data-tab]'); if (!tb) return;
      var i = T.tabs.indexOf(tabOf(tb.dataset.tab)), n = T.tabs[e.key === 'ArrowLeft' ? Math.max(0, i - 1) : Math.min(T.tabs.length - 1, i + 1)];
      e.preventDefault(); activate(n.k, true); var nb = $('[data-tab="' + n.k + '"]'); if (nb) nb.focus();
    }
  });
  // The run sends the selection when there is one.
  document.addEventListener('submit', function (e) {
    if (!ctx || e.target !== ctx.form) return;
    var ta = ctx.ta, s = ta.selectionStart, en = ta.selectionEnd, sel = ta.value.slice(s, en);
    $('#sql-sel').value = sel.trim() ? sel : '';
    $('#sql-selline').value = sel.trim() ? String(ta.value.slice(0, s).split('\n').length) : '';
    syncActive(); saveTabsNow();
  }, true);

  // ---------------------------------------------------------------- htmx hooks
  document.body.addEventListener('htmx:beforeRequest', function (e) {
    var elt = e.detail.elt;
    if (elt && elt.hasAttribute && elt.hasAttribute('data-poll') && elt.closest('[data-paused="1"]')) { e.preventDefault(); return; }
    if (ctx) { syncActive(); saveTabsNow(); if (elt === ctx.form) { runTab = T.active; clearError(); } }
  });
  document.body.addEventListener('htmx:afterSwap', function (e) {
    if (!ctx) return;
    var t = e.target;
    if (t && t.id === 'sql-result') {
      if (runTab) RES[ctx.ref + ':' + runTab] = t.innerHTML;
      var p = $('#sql-errpos', t); if (p) markError(+p.dataset.line, +p.dataset.col);
      macLabels();
    }
  });
  document.body.addEventListener('htmx:afterSettle', function () {
    scan();
    var g = lsGet('gb-sql-grp', {});
    $$('#sqlbar details[data-grp]').forEach(function (d) { if (g[d.dataset.grp] !== undefined && d.open !== g[d.dataset.grp]) d.open = g[d.dataset.grp]; });
    var f = $('#sqlbar input[data-filter]'); if (f && f.value) f.dispatchEvent(new Event('input', { bubbles: true }));
    if (ctx) { markSidebar(); macLabels(); }
  });
  // Back and Forward bring a whole page from the server: build the editor again.
  document.body.addEventListener('htmx:historyRestore', function () { scan(); if (ctx) { markSidebar(); macLabels(); } });
  window.addEventListener('pagehide', function () { if (ctx) { syncActive(); saveTabsNow(); } });

  // ---------------------------------------------------------------- resizer
  (function () {
    var drag = null;
    document.addEventListener('pointerdown', function (e) {
      var h = e.target.closest && e.target.closest('#sql-resize'); if (!h || !ctx) return;
      drag = { h: h, top: $('#sql-editor').getBoundingClientRect().top, total: ctx.form.getBoundingClientRect().height }; h.classList.add('drag'); h.setPointerCapture(e.pointerId); e.preventDefault();
    });
    document.addEventListener('pointermove', function (e) {
      if (!drag) return;
      var px = Math.max(96, Math.min(e.clientY - drag.top, drag.total - 260));
      ctx.form.style.setProperty('--ed-h', px + 'px'); drag.px = px; syncScroll();
    });
    document.addEventListener('pointerup', function () { if (!drag) return; drag.h.classList.remove('drag'); if (drag.px) lsSet('gb-sql-edh', Math.round(drag.px)); drag = null; });
    document.addEventListener('keydown', function (e) {
      if (!ctx || !e.target.id || e.target.id !== 'sql-resize') return;
      if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
      e.preventDefault();
      var cur = $('#sql-editor').getBoundingClientRect().height, px = Math.max(96, cur + (e.key === 'ArrowUp' ? -32 : 32));
      ctx.form.style.setProperty('--ed-h', px + 'px'); lsSet('gb-sql-edh', Math.round(px)); syncScroll();
    });
  })();

  // ---------------------------------------------------------------- running queries page
  function pause() {
    var w = $('#sql-actwrap'), b = $('#sql-pause'), live = $('#sql-live'); if (!w || !b) return;
    var on = w.dataset.paused !== '1';
    w.dataset.paused = on ? '1' : ''; b.textContent = on ? 'Resume' : 'Pause'; b.setAttribute('aria-pressed', on ? 'true' : 'false');
    if (live) { live.textContent = on ? 'PAUSED' : 'LIVE'; live.classList.toggle('paused', on); }
  }

  function scan() {
    var f = $('#sql-form.sqlpage');
    if (!f) { if (ctx) { syncActive(); saveTabsNow(); } ctx = null; closeCtx(); return; }
    if (!f.dataset.init) initPage(f);
  }
  scan();
})();
