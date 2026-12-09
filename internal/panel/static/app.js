// kilerstack panel: the only JavaScript besides htmx. No framework, no build step.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var csrf = function () { var m = $('meta[name=csrf]'); return m ? m.content : ''; };
  // A toast stays long enough to read (WCAG 2.2.1): the time grows with the text, it stops while the
  // pointer or the keyboard focus is on it, and the Close button removes it at once.
  var toast = function (msg, bad) {
    var box = $('#toast'); if (!box) return;
    var t = document.createElement('div'); t.className = 't' + (bad ? ' error' : '');
    t.setAttribute('role', bad ? 'alert' : 'status');
    var tx = document.createElement('span'); tx.className = 't-msg'; tx.textContent = msg; t.appendChild(tx);
    var x = document.createElement('button'); x.type = 'button'; x.className = 't-x'; x.setAttribute('aria-label', 'Close message'); x.textContent = '\u00d7';
    x.addEventListener('click', function () { clearTimeout(timer); t.remove(); }); t.appendChild(x);
    var left = Math.max(bad ? 8000 : 4000, Math.min(20000, String(msg || '').length * 70)), started = Date.now(), timer = 0;
    var arm = function () { clearTimeout(timer); started = Date.now(); timer = setTimeout(function () { t.remove(); }, left); };
    var hold = function () { clearTimeout(timer); left = Math.max(2000, left - (Date.now() - started)); };
    t.addEventListener('mouseenter', hold); t.addEventListener('mouseleave', arm); t.addEventListener('focusin', hold); t.addEventListener('focusout', arm);
    box.appendChild(t); arm();
  };

  // A message the server left for this page load (flash cookie) goes through the same toast as the rest.
  (function () {
    var box = $('#toast'); if (!box || !box.dataset.flash) return;
    var m = box.dataset.flash; box.removeAttribute('data-flash'); toast(m, false);
  })();

  // htmx settings: 4xx answers are HTML parts and get swapped in; 5xx and network errors become a toast.
  htmx.config.historyCacheSize = 0;
  // htmx copies old attributes onto new nodes while it settles. A copied style attribute is an inline style that the CSP refuses.
  htmx.config.attributesToSettle = ['class', 'width', 'height'];
  htmx.config.responseHandling = [
    { code: '204', swap: false }, { code: '[23]..', swap: true },
    { code: '4..', swap: true, error: false }, { code: '...', swap: false, error: true }
  ];
  document.body.addEventListener('htmx:configRequest', function (e) { e.detail.headers['X-CSRF-Token'] = csrf(); });
  document.body.addEventListener('htmx:beforeRequest', function (e) {
    var el = e.detail.elt;
    if (document.hidden && el && el.hasAttribute('data-poll')) e.preventDefault();
    // A poll that replaces its box would close a menu the reader just opened.
    if (el && el.hasAttribute('data-poll') && el.querySelector('details[open]')) e.preventDefault();
  });
  document.body.addEventListener('htmx:responseError', function (e) { toast('Request failed (' + e.detail.xhr.status + '). Try again.', true); });
  document.body.addEventListener('htmx:sendError', function () { toast('The server is not reachable. Try again.', true); });
  document.body.addEventListener('showToast', function (e) { toast(e.detail.value || e.detail.message || '', e.detail.error); });
  document.body.addEventListener('smtpState', function (e) {
    var on = !!(e.detail && e.detail.on), b = $('#smtp-banner'), t = $('#smtp-test-btn');
    if (b) b.classList.toggle('hidden', on); if (t) t.disabled = !on;
  });
  document.body.addEventListener('closeModal', function () { var d = $('#modal-root dialog'); if (d) d.close(); });

  // dialogs
  document.body.addEventListener('htmx:afterSwap', function (e) {
    if (e.target && e.target.id === 'modal-root') { var d = $('dialog', e.target); if (d && !d.open) d.showModal(); }
    var lb = $('#log-body'); if (lb && lb.dataset.stick === '1') lb.scrollTop = lb.scrollHeight;
  });
  document.addEventListener('click', function (e) {
    var t = e.target;
    if (t.tagName === 'DIALOG') { var r = t.getBoundingClientRect();
      if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) t.close(); return; }
    var c = t.closest('[data-close]'); if (c) { var d = c.closest('dialog'); if (d) d.close(); return; }
    var b = t.closest('[data-copy],[data-copy-url],[data-copy-text]');
    if (b) {
      var iconBtn = b.classList.contains('icon-btn');
      var done = function (txt) {
        var old = b.dataset.label || b.textContent; b.dataset.label = old;
        var say = function (word) {
          var live = $('#live'); if (live) live.textContent = word;
          if (iconBtn) { b.classList.toggle('copied', word === 'Copied'); setTimeout(function () { b.classList.remove('copied'); if (live) live.textContent = ''; }, 1500); return; }
          b.textContent = word;
          setTimeout(function () { b.textContent = old; if (live) live.textContent = ''; }, word === 'Copied' ? 1500 : 4000);
        };
        var fallback = function () {
          // No Clipboard API (plain HTTP on a LAN address): try the old way, else leave the text selected.
          var ta = document.createElement('textarea'); ta.value = txt; ta.setAttribute('readonly', ''); ta.style.position = 'fixed'; ta.style.opacity = '0';
          document.body.appendChild(ta); ta.select(); var ok = false;
          try { ok = document.execCommand('copy'); } catch (_) {}
          ta.remove();
          if (ok) { say('Copied'); return; }
          var src = b.dataset.copy ? $(b.dataset.copy) : null;
          if (src && window.getSelection) { var r = document.createRange(); r.selectNodeContents(src); var sel = window.getSelection(); sel.removeAllRanges(); sel.addRange(r); }
          say('Press Ctrl/Cmd+C');
        };
        if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(txt).then(function () { say('Copied'); }, fallback);
        else fallback();
      };
      if (b.dataset.copyText !== undefined) done(b.dataset.copyText);
      else if (b.dataset.copyUrl) fetch(b.dataset.copyUrl, { credentials: 'same-origin' }).then(function (r) { return r.text(); }).then(done);
      else { var src = $(b.dataset.copy); done(src ? (src.value !== undefined && src.tagName !== 'PRE' ? src.value : src.textContent) : ''); }
      return;
    }
    var lb = t.closest('[data-jump]'); if (lb) { var l = $('#log-body'); l.scrollTop = l.scrollHeight; l.dataset.stick = '1'; }
  });
  document.addEventListener('close', function (e) { if (e.target.tagName === 'DIALOG' && e.target.closest('#modal-root')) $('#modal-root').innerHTML = ''; }, true);

  // menus (<details class="menu">): the pop-up is fixed so no table cell or scroll box clips it.
  function placeMenu(d) {
    var pop = $('.pop', d), sum = $('summary', d); if (!pop || !sum) return;
    var r = sum.getBoundingClientRect(), w = pop.offsetWidth, h = pop.offsetHeight;
    var left = Math.max(8, Math.min(r.right - w, window.innerWidth - w - 8));
    var top = r.bottom + 2; if (top + h > window.innerHeight - 8 && r.top - h - 2 > 8) top = r.top - h - 2;
    pop.style.left = left + 'px'; pop.style.top = top + 'px'; pop.style.right = 'auto';
  }
  function closeMenus(except) { document.querySelectorAll('details.menu[open], details.switcher[open]').forEach(function (d) { if (d !== except) d.removeAttribute('open'); }); }
  document.addEventListener('toggle', function (e) {
    var d = e.target; if (!d.matches || !d.matches('details.menu, details.switcher') || !d.open) return;
    closeMenus(d);
    if (d.matches('.menu')) placeMenu(d);
    if (d.matches('.switcher')) { var f = $('input', d); if (f) f.focus(); }
  }, true);
  document.addEventListener('click', function (e) {
    var inPop = e.target.closest && e.target.closest('details.menu .pop, details.switcher .pop');
    if (inPop) { if (e.target.closest('a, button')) { var d = e.target.closest('details'); setTimeout(function () { d.removeAttribute('open'); }, 0); } return; }
    closeMenus(e.target.closest && e.target.closest('details.menu, details.switcher'));
  });
  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') {
      var o = $('details.menu[open], details.switcher[open]');
      if (o) { o.removeAttribute('open'); var sm = $('summary', o); if (sm) sm.focus(); }
      else if (!$('dialog[open]')) escapeLayers();
    }
    // A clickable row opens on Enter too (rows are click targets for htmx).
    if (e.key === 'Enter' && e.target.matches && e.target.matches('tr.cell-link[tabindex], td.cell-link[tabindex]')) { e.preventDefault(); e.target.click(); }
  });
  window.addEventListener('resize', function () { closeMenus(); });
  document.addEventListener('scroll', function (e) { if (!(e.target.closest && e.target.closest('details.menu'))) closeMenus(); }, true);

  // typed confirmation: the action button stays disabled until the text matches (the server checks again)
  document.addEventListener('input', function (e) {
    var i = e.target; if (i.dataset && i.dataset.confirm !== undefined) {
      var btn = i.closest('form').querySelector('[data-confirm-btn]'); if (btn) btn.disabled = i.value !== i.dataset.confirm;
    }
    var f = i.dataset && i.dataset.filter; if (f) {
      var q = i.value.toLowerCase(); document.querySelectorAll(f).forEach(function (n) { n.classList.toggle('hidden', n.textContent.toLowerCase().indexOf(q) < 0); });
    }
    var a = i.dataset && i.dataset.slug; if (a) { var o = $(a); if (o && !o.dataset.touched) o.value = i.value.toLowerCase().replace(/[^a-z0-9]+/g, '').replace(/^[^a-z]+/, '').slice(0, 30); }
    if (i.dataset && i.dataset.touchedMark !== undefined) i.dataset.touched = '1';
  });

  // SQL editor: Ctrl/Cmd+Enter runs, a selection runs alone
  document.addEventListener('keydown', function (e) {
    var t = e.target;
    if (t.id === 'sql-text') {
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); t.form.requestSubmit(); }
    }
    if (e.key === '/' && !/INPUT|TEXTAREA|SELECT/.test(t.tagName)) { var f = $('[data-slash]'); if (f) { e.preventDefault(); f.focus(); } }
  });
  document.addEventListener('select', function (e) {
    var t = e.target; if (t.id !== 'sql-text') return;
    var sel = t.value.slice(t.selectionStart, t.selectionEnd).trim(), h = $('#sql-sel'), b = $('#run-btn');
    if (h) h.value = sel; if (b) b.textContent = sel ? 'Run selection' : 'Run';
  }, true);
  document.addEventListener('click', function (e) {
    var h = e.target.closest('[data-sql]'); if (h) { var t = $('#sql-text'); if (t) { t.value = h.dataset.sql; t.focus(); } e.preventDefault(); }
  });

  // table viewer: a click on a long value shows it whole in the side panel
  document.addEventListener('click', function (e) {
    var td = e.target.closest('td[data-full]'), p = $('#cell-panel'); if (!td || !p) return;
    p.textContent = ''; var h = document.createElement('div'), pre = document.createElement('pre'), x = document.createElement('button');
    h.className = 'lbl'; h.textContent = td.dataset.col; pre.className = 'block'; pre.textContent = td.dataset.full;
    x.type = 'button'; x.textContent = 'Close'; x.onclick = function () { p.textContent = ''; }; p.append(h, pre, x);
  });

  // forms that restart a service: warn before an action that needs the saved values
  document.addEventListener('input', function (e) { var f = e.target.closest && e.target.closest('form[data-track]'); if (f) f.dataset.dirty = '1'; });
  document.addEventListener('click', function (e) {
    if (e.target.closest('[data-needs-save]') && $('form[data-dirty="1"]')) { e.preventDefault(); e.stopPropagation(); toast('Save your changes first.', true); }
  }, true);
  document.body.addEventListener('htmx:afterRequest', function (e) { var f = e.detail.elt; if (f && f.dataset && f.dataset.dirty && e.detail.successful) delete f.dataset.dirty; });

  // a checkbox with data-show-on shows its target while it is checked
  document.addEventListener('change', function (e) {
    var c = e.target; if (!c.dataset || !c.dataset.showOn) return;
    var w = $(c.dataset.showOn); if (w) w.classList.toggle('hidden', !c.checked);
  });

  // a checkbox with data-warn shows its message while it is unchecked
  document.addEventListener('change', function (e) {
    var c = e.target; if (!c.dataset || !c.dataset.warnOff) return;
    var w = $(c.dataset.warnOff); if (w) w.classList.toggle('hidden', c.checked);
  });

  // logs: stay at the bottom unless the reader scrolled up
  document.addEventListener('scroll', function (e) {
    if (e.target.id === 'log-body') { var l = e.target; l.dataset.stick = (l.scrollHeight - l.scrollTop - l.clientHeight < 24) ? '1' : '0'; }
  }, true);

  // uploads: one request per file, with a progress bar
  function upload(box, file, over) {
    var row = document.createElement('div'); row.className = 'upl';
    var name = document.createElement('span'); name.textContent = file.name; var bar = document.createElement('progress'); bar.max = 100; bar.value = 0;
    var msg = document.createElement('span'); row.append(name, bar, msg); $('#upload-queue').appendChild(row);
    var x = new XMLHttpRequest(), url = box.dataset.upload + '?path=' + encodeURIComponent(box.dataset.prefix + file.name) + (over ? '&upsert=true' : '');
    x.open('POST', url); x.setRequestHeader('X-CSRF-Token', csrf()); x.setRequestHeader('Content-Type', file.type || 'application/octet-stream');
    x.upload.onprogress = function (p) { if (p.lengthComputable) bar.value = p.loaded * 100 / p.total; };
    x.onload = function () {
      var m = ''; try { m = JSON.parse(x.responseText).message || ''; } catch (_) {}
      if (x.status < 300) { bar.value = 100; msg.textContent = 'Uploaded'; refresh(); }
      else if (x.status === 409) { msg.textContent = 'A file with this name exists. ';
        ['Replace', 'Skip'].forEach(function (w) { var b = document.createElement('button'); b.type = 'button'; b.className = 'btn-link'; b.textContent = w;
          b.onclick = function () { if (w === 'Replace') { row.remove(); upload(box, file, true); } else row.remove(); }; msg.appendChild(b); }); }
      else { msg.className = 'st-error'; msg.textContent = m || ('Upload failed (' + x.status + ')'); var r = document.createElement('button'); r.type = 'button'; r.className = 'btn-link'; r.textContent = 'Retry'; r.onclick = function () { row.remove(); upload(box, file, over); }; msg.append(' ', r); }
    };
    x.onerror = function () { msg.className = 'st-error'; msg.textContent = 'Upload failed (network)'; };
    x.send(file);
  }
  // Several uploads finish close together: one refresh after the last one, or htmx drops the later requests.
  var refreshTimer = 0;
  function refresh() {
    clearTimeout(refreshTimer);
    refreshTimer = setTimeout(function () { var b = $('#file-list'); if (b && b.dataset.url) htmx.ajax('GET', b.dataset.url, { target: '#file-list', swap: 'outerHTML' }); }, 250);
  }
  document.addEventListener('change', function (e) {
    var i = e.target; if (i.matches && i.matches('input[type=file][data-upload-input]')) { var box = i.closest('[data-upload]'); Array.prototype.forEach.call(i.files, function (f) { upload(box, f); }); i.value = ''; }
  });
  ['dragover', 'drop'].forEach(function (n) { document.addEventListener(n, function (e) {
    var z = e.target.closest && e.target.closest('[data-upload]'); if (!z) return; e.preventDefault();
    z.classList.toggle('over', n === 'dragover');
    if (n === 'drop') Array.prototype.forEach.call(e.dataTransfer.files, function (f) { upload(z, f); });
  }); });

  // ---- theme: localStorage is the store; a cookie lets the server render the right theme (no flash) ----
  function getTheme() { try { return localStorage.getItem('gb-theme') || 'system'; } catch (_) { return 'system'; } }
  function markTheme() {
    var cur = getTheme();
    document.querySelectorAll('[data-theme-set]').forEach(function (b) { b.setAttribute('aria-checked', b.dataset.themeSet === cur ? 'true' : 'false'); });
    document.querySelectorAll('select[data-theme]').forEach(function (o) { o.value = cur; });
  }
  function setTheme(v) {
    if (v !== 'dark' && v !== 'light') v = 'system';
    try { localStorage.setItem('gb-theme', v); } catch (_) {}
    document.cookie = 'gb_theme=' + v + '; Path=/; Max-Age=31536000; SameSite=Lax';
    if (v === 'system') document.documentElement.removeAttribute('data-theme'); else document.documentElement.setAttribute('data-theme', v);
    markTheme();
  }
  document.addEventListener('click', function (e) { var b = e.target.closest('[data-theme-set]'); if (b) setTheme(b.dataset.themeSet); });
  document.addEventListener('change', function (e) { var s = e.target; if (s.dataset && s.dataset.theme !== undefined) setTheme(s.value); });
  markTheme();
  document.body.addEventListener('htmx:afterSettle', markTheme);

  // ---- navigation helper: a boosted link click, so history, target and out-of-band parts all behave ----
  function go(url) {
    var a = document.createElement('a'); a.href = url; a.hidden = true; document.body.appendChild(a); htmx.process(a); a.click(); dropLater(a);
  }
  // The helper link must stay in the page until the answer is swapped in (htmx drops out-of-band parts of a detached source).
  function dropLater(a) { var d = function () { a.remove(); }; a.addEventListener('htmx:afterSettle', d); setTimeout(d, 15000); }

  // ---- sheet: right-hand panel. State is in the URL (?sheet= ?new= ?edit=); the server renders it into #sheet-root ----
  var sheetOpener = null, sheetOpenerSel = '';
  function sheetURL(set) {
    var u = new URL(location.href);
    ['sheet', 'new', 'edit'].forEach(function (k) { u.searchParams.delete(k); });
    if (set) u.searchParams.set('sheet', set);
    return u.pathname + (u.search || '');
  }
  function sheetRequest(url) {
    var a = document.createElement('a'); a.href = url; a.hidden = true;
    a.setAttribute('hx-get', url); a.setAttribute('hx-target', '#sheet-root'); a.setAttribute('hx-swap', 'innerHTML'); a.setAttribute('hx-push-url', 'true');
    document.body.appendChild(a); htmx.process(a); a.click(); dropLater(a);
  }
  // The opener may be replaced while the sheet is open (the top bar refreshes out of band): keep a selector too.
  function openSheet(name) { sheetOpener = document.activeElement; sheetOpenerSel = '[data-sheet-open="' + name + '"]'; sheetRequest(sheetURL(name)); }
  function closeSheet() { if ($('#sheet-root .sheet')) sheetRequest(sheetURL('')); }
  function focusables(root) { return Array.prototype.filter.call(root.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'), function (n) { return n.offsetParent !== null; }); }
  document.addEventListener('click', function (e) {
    var o = e.target.closest('[data-sheet-open]'); if (o) { e.preventDefault(); openSheet(o.dataset.sheetOpen); return; }
    var c = e.target.closest('[data-sheet-close]'); if (c) { e.preventDefault(); closeSheet(); }
  });
  document.body.addEventListener('htmx:afterSwap', function (e) {
    var root = $('#sheet-root');
    if (!root || !(e.target === root || (e.detail.elt && e.detail.elt.id === 'sheet-root'))) return;
    var sh = $('.sheet', root);
    if (sh) { var f = $('[autofocus]', sh) || focusables($('.sheet-body', sh) || sh)[0] || $('.icon-btn', sh); if (f) f.focus(); }
    else {
      var back = sheetOpener && document.contains(sheetOpener) ? sheetOpener : (sheetOpenerSel && $(sheetOpenerSel)) || $('#main');
      sheetOpener = null; sheetOpenerSel = '';
      if (back && back.focus) back.focus({ preventScroll: true });
    }
  });
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Tab') return;
    var sh = $('#sheet-root .sheet'); if (!sh || $('dialog[open]') || !$('#cmdk').hidden) return;
    var f = focusables(sh); if (!f.length) return;
    var first = f[0], last = f[f.length - 1];
    if (!sh.contains(document.activeElement)) { e.preventDefault(); first.focus(); }
    else if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  });
  function escapeLayers() {
    var k = $('#cmdk'); if (k && !k.hidden) { closeCmdk(true); return; }
    if ($('#sheet-root .sheet')) closeSheet();
  }

  // ---- command menu (Cmd/Ctrl+K) ----
  var cmdk = { items: [], shown: [], sel: 0 };
  function cmdData() { var d = $('#cmdk-data'); if (!d) return []; try { return JSON.parse(d.dataset.cmds || '[]'); } catch (_) { return []; } }
  function runCommand(c) {
    closeCmdk(false);
    if (c.href) { go(c.href); return; }
    var a = c.action || '';
    if (a.indexOf('sheet:') === 0) openSheet(a.slice(6));
    else if (a.indexOf('theme:') === 0) setTheme(a.slice(6));
    else window.dispatchEvent(new CustomEvent('gb:command', { detail: { action: a, id: c.id } }));
  }
  function renderCmdk() {
    var q = ($('#cmdk-q').value || '').toLowerCase().trim().split(/\s+/).filter(Boolean), list = $('#cmdk-list');
    var order = ['Recent', 'Pages', 'Tables', 'Functions', 'Projects', 'Actions'], groups = {}, names = [];
    cmdk.items.forEach(function (c) {
      var hay = (c.label + ' ' + c.group + ' ' + (c.hint || '')).toLowerCase();
      if (!q.every(function (t) { return hay.indexOf(t) >= 0; })) return;
      (groups[c.group] = groups[c.group] || []).push(c);
    });
    Object.keys(groups).forEach(function (g) { names.push(g); });
    names.sort(function (a, b) { var i = order.indexOf(a), j = order.indexOf(b); return (i < 0 ? 9 : i) - (j < 0 ? 9 : j); });
    list.textContent = ''; cmdk.shown = [];
    names.forEach(function (g) {
      var h = document.createElement('li'); h.className = 'cg mono-label'; h.setAttribute('role', 'presentation'); h.textContent = g; list.appendChild(h);
      groups[g].slice(0, 30).forEach(function (c) {
        var li = document.createElement('li'); li.setAttribute('role', 'option'); li.id = 'cmdk-o' + cmdk.shown.length;
        var l = document.createElement('span'); l.textContent = c.label; li.appendChild(l);
        var hint = c.keys || c.hint; if (hint) { var k = document.createElement('span'); k.className = 'hint'; k.textContent = hint; li.appendChild(k); }
        li.dataset.i = cmdk.shown.length; cmdk.shown.push(c); list.appendChild(li);
      });
    });
    if (!cmdk.shown.length) { var n = document.createElement('li'); n.className = 'none'; n.textContent = 'No results.'; list.appendChild(n); }
    cmdk.sel = Math.min(cmdk.sel, Math.max(0, cmdk.shown.length - 1)); markCmdk();
  }
  function markCmdk() {
    var q = $('#cmdk-q');
    document.querySelectorAll('#cmdk-list li[role=option]').forEach(function (li) {
      var on = +li.dataset.i === cmdk.sel; li.setAttribute('aria-selected', on ? 'true' : 'false');
      if (on) { li.scrollIntoView({ block: 'nearest' }); q.setAttribute('aria-activedescendant', li.id); }
    });
  }
  function openCmdk() {
    var k = $('#cmdk'); if (!k) return;
    cmdk.items = cmdData(); cmdk.sel = 0; $('#cmdk-q').value = ''; k.hidden = false;
    window.dispatchEvent(new CustomEvent('gb:cmdk-open')); // module scripts add their own items with gb.cmdkAdd
    cmdk.opener = document.activeElement;
    renderCmdk(); $('#cmdk-q').focus();
  }
  function cmdkAdd(items) {
    var have = {}; cmdk.items.forEach(function (c) { have[c.id] = 1; });
    (items || []).forEach(function (c) { if (c && c.id && !have[c.id]) { cmdk.items.push(c); have[c.id] = 1; } });
    var k = $('#cmdk'); if (k && !k.hidden) renderCmdk();
  }
  // restore: give the focus back to what opened the menu. The top bar is replaced by a boosted
  // navigation, so the old element may be gone: look for the search button again, then for main.
  function closeCmdk(restore) {
    var k = $('#cmdk'); if (k) k.hidden = true;
    if (!restore) return;
    var o = cmdk.opener; cmdk.opener = null;
    if (!(o && document.contains(o) && o.offsetParent !== null)) o = $('[data-cmdk-open]') || $('#main');
    if (o && o.focus) o.focus({ preventScroll: true });
  }
  document.addEventListener('click', function (e) {
    if (e.target.closest('[data-cmdk-open]')) { e.preventDefault(); openCmdk(); return; }
    if (e.target.closest('[data-cmdk-close]')) { closeCmdk(true); return; }
    var li = e.target.closest('#cmdk-list li[role=option]'); if (li) runCommand(cmdk.shown[+li.dataset.i]);
  });
  document.addEventListener('input', function (e) { if (e.target.id === 'cmdk-q') { cmdk.sel = 0; renderCmdk(); } });
  document.addEventListener('keydown', function (e) {
    var k = $('#cmdk'); if (!k || k.hidden || e.target.id !== 'cmdk-q') return;
    if (e.key === 'ArrowDown') { e.preventDefault(); cmdk.sel = Math.min(cmdk.sel + 1, cmdk.shown.length - 1); markCmdk(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); cmdk.sel = Math.max(cmdk.sel - 1, 0); markCmdk(); }
    else if (e.key === 'Enter') { e.preventDefault(); if (cmdk.shown[cmdk.sel]) runCommand(cmdk.shown[cmdk.sel]); }
    else if (e.key === 'Tab') { e.preventDefault(); }
  });

  // ---- global keys: Ctrl/Cmd+K, ?, G then a letter ----
  var gPending = 0;
  function typing(t) { return t && (/INPUT|TEXTAREA|SELECT/.test(t.tagName) || t.isContentEditable); }
  document.addEventListener('keydown', function (e) {
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'k') { e.preventDefault(); var k = $('#cmdk'); if (k && !k.hidden) closeCmdk(true); else openCmdk(); return; }
    if (e.ctrlKey || e.metaKey || e.altKey || typing(e.target) || $('dialog[open]') || ($('#cmdk') && !$('#cmdk').hidden)) return;
    if (e.key === '?') { e.preventDefault(); openSheet('shortcuts'); return; }
    if (gPending && Date.now() - gPending < 1200) {
      gPending = 0; var key = e.key.toLowerCase();
      if (key === 'p') { e.preventDefault(); go('/projects'); return; }
      var r = $('#rail [data-key="' + key + '"]'); if (r) { e.preventDefault(); go(r.getAttribute('href')); }
      return;
    }
    if (e.key === 'g') gPending = Date.now();
  });
  // Show Cmd instead of Ctrl on a Mac, in every key hint (top bar, sheets, SQL editor).
  var isMacKeys = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
  function macKeys() {
    if (!isMacKeys) return;
    document.querySelectorAll('kbd').forEach(function (k) {
      if (/\bCtrl\b/.test(k.textContent)) k.textContent = k.textContent.replace(/\bCtrl\b/, '\u2318');
    });
  }
  macKeys();
  document.body.addEventListener('htmx:afterSettle', macKeys);

  // ---- settings card: Save wakes up when a field changes ----
  document.addEventListener('input', function (e) { var f = e.target.closest && e.target.closest('form[data-card-form]'); if (f) { var b = $('button[type=submit]', f); if (b) b.disabled = false; } });
  document.addEventListener('change', function (e) { var f = e.target.closest && e.target.closest('form[data-card-form]'); if (f) { var b = $('button[type=submit]', f); if (b) b.disabled = false; } });

  document.addEventListener('click', function (e) { var b = e.target.closest('[data-toast]'); if (b) toast(b.dataset.toast, b.hasAttribute('data-toast-error')); });

  // for module scripts
  window.gb = { toast: toast, go: go, openSheet: openSheet, closeSheet: closeSheet, setTheme: setTheme, openCommandMenu: openCmdk, cmdkAdd: cmdkAdd };
})();
