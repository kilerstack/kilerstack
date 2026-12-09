// Edge Functions module: repeatable rows (headers, query, secrets), .env paste, Test panel helpers, upload deploy.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var csrf = function () { var m = $('meta[name=csrf]'); return m ? m.content : ''; };
  function el(tag, attrs, kids) {
    var e = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) { e.setAttribute(k, attrs[k]); });
    (kids || []).forEach(function (k) { e.appendChild(typeof k === 'string' ? document.createTextNode(k) : k); });
    return e;
  }

  // ---- Test panel: header and query rows ----
  function kvRow(names, ph, vals) {
    var row = el('div', { 'class': 'fn-kvrow' });
    names.forEach(function (n, i) {
      var inp = el('input', { 'class': 'code', type: 'text', name: n, placeholder: ph[i] || '', 'aria-label': ph[i] || n, autocomplete: 'off' });
      if (vals && vals[i]) inp.value = vals[i];
      row.appendChild(inp);
    });
    var del = el('button', { type: 'button', 'class': 'icon-btn', 'data-del-row': '', 'aria-label': 'Remove row' }, ['x']);
    row.appendChild(del);
    return row;
  }
  document.addEventListener('click', function (e) {
    var add = e.target.closest && e.target.closest('[data-add-row]');
    if (add) {
      var box = $(add.getAttribute('data-add-row')); if (!box) return;
      var row = kvRow((add.dataset.names || 'a,b').split(','), (add.dataset.ph || '').split(','));
      box.appendChild(row); var f = $('input', row); if (f) f.focus();
      return;
    }
    var del = e.target.closest && e.target.closest('[data-del-row]');
    if (del) {
      var r = del.closest('.fn-kvrow, .fn-secrow'); if (!r) return;
      var rows = r.parentNode;
      if (r.classList.contains('fn-secrow') && rows.querySelectorAll('.fn-secrow').length === 1) {
        // the last secret row stays, and is emptied
        r.querySelectorAll('input, textarea').forEach(function (x) { x.value = ''; x.removeAttribute('readonly'); });
        return;
      }
      r.remove();
    }
  });
  document.addEventListener('change', function (e) {
    var s = e.target; if (!s.matches || !s.matches('[data-auth-select]')) return;
    var u = $('#iv-user'); if (u) u.classList.toggle('hidden', s.value !== 'user');
  });

  // ---- Secrets: add a row, show or hide a value, paste a .env into a name field ----
  function secretRow(name, value) {
    var first = $('#sec-rows .fn-secrow'); if (!first) return null;
    var row = first.cloneNode(true);
    row.querySelectorAll('.err').forEach(function (x) { x.remove(); });
    var n = $('input[name=sn]', row), v = $('textarea[name=sv]', row);
    n.value = name || ''; n.removeAttribute('readonly'); n.removeAttribute('autofocus');
    v.value = value || ''; v.removeAttribute('autofocus');
    return row;
  }
  document.addEventListener('click', function (e) {
    var add = e.target.closest && e.target.closest('[data-add-secret]');
    if (add) { var r = secretRow('', ''); if (r) { $('#sec-rows').appendChild(r); $('input[name=sn]', r).focus(); } return; }
    var t = e.target.closest && e.target.closest('[data-toggle-mask]');
    if (t) {
      var ta = $('textarea', t.parentNode); if (!ta) return;
      var masked = ta.classList.toggle('fn-masked');
      t.setAttribute('aria-pressed', masked ? 'false' : 'true');
    }
  });
  document.addEventListener('paste', function (e) {
    var inp = e.target; if (!inp.matches || !inp.matches('[data-env-paste]')) return;
    var text = (e.clipboardData || window.clipboardData).getData('text');
    if (!text || text.indexOf('\n') < 0) return;
    var pairs = [];
    text.split(/\r?\n/).forEach(function (line) {
      line = line.trim(); if (!line || line[0] === '#') return;
      line = line.replace(/^export\s+/, '');
      var i = line.indexOf('='); if (i < 1) return;
      var v = line.slice(i + 1).trim();
      if (v.length > 1 && (v[0] === '"' && v[v.length - 1] === '"' || v[0] === "'" && v[v.length - 1] === "'")) v = v.slice(1, -1);
      pairs.push([line.slice(0, i).trim(), v]);
    });
    if (!pairs.length) return;
    e.preventDefault();
    var rows = $('#sec-rows'), cur = inp.closest('.fn-secrow');
    pairs.forEach(function (p, idx) {
      if (idx === 0) { inp.value = p[0]; $('textarea[name=sv]', cur).value = p[1]; return; }
      var r = secretRow(p[0], p[1]); if (r) rows.appendChild(r);
    });
  });

  // ---- New function: upload an archive ----
  function setStatus(box, msg, bad, links) {
    box.textContent = ''; box.className = 'fn-status' + (bad ? ' bad' : '');
    box.appendChild(document.createTextNode(msg));
    (links || []).forEach(function (l) { box.appendChild(document.createTextNode(' ')); box.appendChild(l); });
  }
  var picked = null;
  function pick(f) {
    var up = $('#fn-upload'); if (!up) return;
    var st = $('#fn-up-status'), btn = $('#fn-deploy');
    if (!f) { picked = null; btn.disabled = true; return; }
    if (!/\.(tar\.gz|tgz|zip)$/i.test(f.name)) { picked = null; btn.disabled = true; setStatus(st, 'Choose a .tar.gz, .tgz or .zip file.', true); return; }
    if (f.size > 64 * 1024 * 1024) { picked = null; btn.disabled = true; setStatus(st, 'The file is larger than 64 MB.', true); return; }
    picked = f; btn.disabled = false; setStatus(st, 'Ready: ' + f.name + ' (' + Math.max(1, Math.round(f.size / 1024)) + ' KB).', false);
  }
  document.addEventListener('change', function (e) { if (e.target.id === 'fn-file') pick(e.target.files[0]); });
  ['dragover', 'dragleave', 'drop'].forEach(function (n) {
    document.addEventListener(n, function (e) {
      var z = e.target.closest && e.target.closest('#fn-drop'); if (!z) return;
      e.preventDefault(); z.classList.toggle('over', n === 'dragover');
      if (n === 'drop' && e.dataTransfer.files.length) pick(e.dataTransfer.files[0]);
    });
  });
  document.addEventListener('click', function (e) {
    var b = e.target.closest && e.target.closest('#fn-deploy'); if (!b || !picked) return;
    var up = $('#fn-upload'), st = $('#fn-up-status'), jwt = $('#fn-jwt');
    b.disabled = true; setStatus(st, 'Deploying...', false);
    var x = new XMLHttpRequest();
    x.open('POST', up.dataset.url + '?verify_jwt=' + (jwt && !jwt.checked ? '0' : '1'));
    x.setRequestHeader('X-CSRF-Token', csrf()); x.setRequestHeader('Content-Type', 'application/octet-stream');
    x.onload = function () {
      var r = {}; try { r = JSON.parse(x.responseText); } catch (_) {}
      if (x.status < 300) {
        var names = r.deployed || [];
        var links = names.map(function (n) { var a = el('a', { href: up.dataset.after + '/' + encodeURIComponent(n) }, [n]); return a; });
        setStatus(st, 'Deployed ' + names.length + (names.length === 1 ? ' function: ' : ' functions: '), false, links);
        if (window.gb) window.gb.toast('Deployed ' + names.join(', ') + '.', false);
      } else { b.disabled = false; setStatus(st, r.message || ('Deploy failed (' + x.status + ').'), true); }
    };
    x.onerror = function () { b.disabled = false; setStatus(st, 'The server is not reachable.', true); };
    x.send(picked);
  });
})();
