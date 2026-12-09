// Storage module: row selection with a bulk bar, and closing the sheet after an action.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };

  function boxes() { return document.querySelectorAll('#file-body input[type=checkbox][name=file], #file-body input[type=checkbox][name=dir]'); }
  function sync() {
    var bar = $('#st-bulk'); if (!bar) return;
    var n = 0; boxes().forEach(function (b) { if (b.checked) n++; });
    bar.hidden = n === 0;
    var c = $('[data-bulk-count]', bar); if (c) c.textContent = String(n);
    var all = $('#file-body input[data-bulk-all]');
    if (all) { all.checked = n > 0 && n === boxes().length; all.indeterminate = n > 0 && n < boxes().length; }
  }
  document.addEventListener('change', function (e) {
    var t = e.target;
    if (t.matches && t.matches('input[data-bulk-all]')) { boxes().forEach(function (b) { b.checked = t.checked; }); }
    if (t.matches && t.matches('#file-body input[type=checkbox]')) sync();
  });
  document.addEventListener('click', function (e) {
    if (e.target.closest && e.target.closest('[data-bulk-clear]')) { boxes().forEach(function (b) { b.checked = false; }); sync(); }
  });
  // A new list (after a search, a page or a refresh) starts without a selection.
  document.body.addEventListener('htmx:afterSettle', sync);

  // The server asks for the sheet to close (after delete or move from the preview).
  document.body.addEventListener('closeSheet', function () { if (window.gb && window.gb.closeSheet) window.gb.closeSheet(); });
})();
