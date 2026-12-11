// Plugin pages drawn by a ui function (templates/shared_plugins_ui.html). No framework: tabs, dialogs,
// confirm, client-side sort of the visible rows, row selection, the JSON field check, the refresh guard and
// focus after an action. Every request goes through htmx; this file sends none itself.
(function () {
  'use strict';
  var acted = false;

  function rootOf(el) { return el && el.closest ? el.closest('[data-ui-root]') : null; }

  // Tabs without an action switch here; arrow keys move between tabs (WAI-ARIA tabs pattern).
  function selectTab(tab) {
    var list = tab.closest('[role=tablist]'); if (!list) return;
    list.querySelectorAll('[role=tab]').forEach(function (t) {
      var on = t === tab;
      t.setAttribute('aria-selected', on ? 'true' : 'false'); t.tabIndex = on ? 0 : -1; t.classList.toggle('cur', on);
      var p = document.getElementById(t.getAttribute('aria-controls')); if (p) p.hidden = !on;
    });
  }
  document.addEventListener('click', function (e) {
    var t = e.target.closest && e.target.closest('[data-ui-tab]'); if (t) { selectTab(t); return; }
    var o = e.target.closest && e.target.closest('[data-ui-opens]');
    if (o) { var d = document.getElementById(o.dataset.uiOpens); if (d && d.showModal && !d.open) d.showModal(); return; }
    var s = e.target.closest && e.target.closest('[data-ui-sort]'); if (s) sortBy(s);
  });
  document.addEventListener('keydown', function (e) {
    var t = e.target; if (!t.matches || !t.matches('[role=tab]') || !rootOf(t)) return;
    var tabs = Array.prototype.slice.call(t.closest('[role=tablist]').querySelectorAll('[role=tab]'));
    var i = tabs.indexOf(t), n = -1;
    if (e.key === 'ArrowRight') n = (i + 1) % tabs.length; else if (e.key === 'ArrowLeft') n = (i - 1 + tabs.length) % tabs.length;
    else if (e.key === 'Home') n = 0; else if (e.key === 'End') n = tabs.length - 1;
    if (n < 0) return;
    e.preventDefault(); tabs[n].focus(); if (tabs[n].hasAttribute('data-ui-tab')) selectTab(tabs[n]);
  });

  // Client-side sort of the rows on this page (server paging stays as it is).
  function sortBy(btn) {
    var th = btn.closest('th'), table = btn.closest('table'); if (!th || !table) return;
    var idx = Array.prototype.indexOf.call(th.parentNode.children, th);
    var desc = th.getAttribute('aria-sort') === 'ascending';
    th.parentNode.querySelectorAll('th').forEach(function (h) { h.removeAttribute('aria-sort'); });
    th.setAttribute('aria-sort', desc ? 'descending' : 'ascending');
    var body = table.tBodies[0]; if (!body) return;
    var rows = Array.prototype.slice.call(body.rows).filter(function (r) { return r.cells.length > idx; });
    var val = function (r) { var c = r.cells[idx]; return c.dataset.v !== undefined ? c.dataset.v : c.textContent; };
    rows.sort(function (a, b) {
      var x = val(a), y = val(b), nx = parseFloat(x), ny = parseFloat(y), r;
      if (!isNaN(nx) && !isNaN(ny) && String(nx) === x.trim() && String(ny) === y.trim()) r = nx - ny; else r = x.localeCompare(y);
      return desc ? -r : r;
    });
    rows.forEach(function (r) { body.appendChild(r); });
  }

  // Select all rows of a table; the bulk buttons include the checked boxes.
  document.addEventListener('change', function (e) {
    var a = e.target; if (!a.dataset) return;
    if (a.dataset.uiSelall !== undefined) {
      document.querySelectorAll('[data-ui-sel="' + a.dataset.uiSelall + '"]').forEach(function (c) { c.checked = a.checked; });
    }
  });
  // An inline edit saves on change; Enter must not submit the little form as a page load.
  document.addEventListener('submit', function (e) { if (e.target.matches && e.target.matches('.ui-cell-edit')) e.preventDefault(); }, true);

  // A JSON field says at once when its text does not parse (the panel checks again).
  document.addEventListener('input', function (e) {
    var f = e.target; if (!f.matches || !f.matches('textarea[data-ui-json]')) return;
    var v = f.value.trim(), msg = '';
    if (v) { try { JSON.parse(v); } catch (err) { msg = 'Not valid JSON: ' + err.message; } }
    f.setCustomValidity(msg);
  });

  // Confirm in a dialog of the panel instead of window.confirm. The text is set as text, never as markup.
  var dlg;
  function confirmDialog(question, ok) {
    if (!dlg) {
      dlg = document.createElement('dialog'); dlg.className = 'ui-modal'; dlg.setAttribute('aria-labelledby', 'ui-confirm-t');
      var box = document.createElement('div'); box.className = 'dlg';
      var h = document.createElement('h2'); h.id = 'ui-confirm-t'; h.textContent = 'Please confirm';
      var p = document.createElement('p'); p.className = 'ui-confirm-text';
      var acts = document.createElement('div'); acts.className = 'dlg-actions';
      var no = document.createElement('button'); no.type = 'button'; no.className = 'btn'; no.textContent = 'Cancel';
      var yes = document.createElement('button'); yes.type = 'button'; yes.className = 'btn btn-primary ui-confirm-yes'; yes.textContent = 'Continue';
      no.addEventListener('click', function () { dlg.close(); });
      acts.append(no, yes); box.append(h, p, acts); dlg.appendChild(box); document.body.appendChild(dlg);
    }
    dlg.querySelector('.ui-confirm-text').textContent = question;
    var yesBtn = dlg.querySelector('.ui-confirm-yes');
    var fresh = yesBtn.cloneNode(true); yesBtn.replaceWith(fresh);
    fresh.addEventListener('click', function () { dlg.close(); ok(); });
    dlg.showModal(); fresh.focus();
  }
  document.body.addEventListener('htmx:confirm', function (e) {
    if (!e.detail.question || !rootOf(e.detail.elt)) return;
    e.preventDefault();
    confirmDialog(e.detail.question, function () { e.detail.issueRequest(true); });
  });

  // Refresh only while the page is visible and nobody is typing or has a dialog open.
  document.body.addEventListener('htmx:beforeRequest', function (e) {
    var el = e.detail.elt, root = rootOf(el); if (!root) return;
    if (el.hasAttribute('data-ui-refresh')) {
      var a = document.activeElement;
      if (document.hidden || root.querySelector('dialog[open]') || (a && rootOf(a) === root && a.matches('input, textarea, select'))) e.preventDefault();
      return;
    }
    if (!el.matches('[hx-get]')) acted = true;
  });

  // After an answer: open the dialogs it asks for, then move focus to the first error, the toast, or the region.
  function init(root) {
    root.querySelectorAll('dialog[data-ui-open]').forEach(function (d) { if (!d.open && d.showModal) d.showModal(); });
    if (!acted) return;
    acted = false;
    var bad = root.querySelector('[aria-invalid=true]');
    if (bad) { bad.focus(); return; }
    if (root.querySelector('dialog[open]')) return;
    var t = document.querySelector('#toast .t:last-child');
    if (t) { t.tabIndex = -1; t.focus(); return; }
    root.focus();
  }
  document.body.addEventListener('htmx:load', function (e) {
    var el = e.detail.elt; if (!el || !el.querySelectorAll) return;
    if (el.matches('[data-ui-root]')) init(el); else el.querySelectorAll('[data-ui-root]').forEach(init);
  });
})();
