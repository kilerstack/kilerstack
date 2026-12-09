// Logs screen: show times in the reader's time zone, and turn the custom range into ISO times.
(function () {
  'use strict';
  function pad(n) { return (n < 10 ? '0' : '') + n; }
  function fmt(d) {
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
  }
  function localize(root) {
    (root || document).querySelectorAll('time[data-local]').forEach(function (t) {
      if (t.dataset.done) return;
      var d = new Date(t.getAttribute('datetime'));
      if (isNaN(d.getTime())) return;
      t.textContent = fmt(d);
      t.dataset.done = '1';
    });
  }
  localize();
  document.addEventListener('htmx:afterSettle', function (e) { localize(e.target); localize(document.getElementById('sheet-root')); });
  document.addEventListener('htmx:load', function (e) { localize(e.target); });

  // custom range: the datetime-local fields hold local time; the server wants RFC 3339 with a zone
  document.body.addEventListener('htmx:configRequest', function (e) {
    var f = e.detail.elt;
    if (!f || !f.matches || !f.matches('form[data-range-form]')) return;
    var a = f.querySelector('[data-from]'), b = f.querySelector('[data-to]');
    var from = a && a.value ? new Date(a.value) : null, to = b && b.value ? new Date(b.value) : null;
    if (!from || isNaN(from.getTime())) { e.detail.parameters.from = ''; e.detail.parameters.to = ''; return; }
    e.detail.parameters.from = from.toISOString();
    e.detail.parameters.to = to && !isNaN(to.getTime()) ? to.toISOString() : '';
    e.detail.parameters.range = 'custom';
  });
})();
