// Home, Connect and settings helpers. Small, no framework.
(function () {
  'use strict';
  var $ = function (s, r) { return (r || document).querySelector(s); };

  function say(msg, bad) { if (window.gb) window.gb.toast(msg, bad); }

  function copyText(txt) {
    var ok = function () { say('Copied to the clipboard.'); };
    var fallback = function () {
      var ta = document.createElement('textarea'); ta.value = txt; ta.setAttribute('readonly', ''); ta.style.position = 'fixed'; ta.style.opacity = '0';
      document.body.appendChild(ta); ta.select(); var done = false;
      try { done = document.execCommand('copy'); } catch (_) {}
      ta.remove(); if (done) ok(); else say('Copy failed. Select the text and press Ctrl/Cmd+C.', true);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(txt).then(ok, fallback); else fallback();
  }

  // Copy menu on Home: [data-gbcopy] holds the text, [data-gbcopy-url] is fetched (a key never sits in the page).
  document.addEventListener('click', function (e) {
    var b = e.target.closest('[data-gbcopy],[data-gbcopy-url]'); if (!b) return;
    if (b.dataset.gbcopy !== undefined) { copyText(b.dataset.gbcopy); return; }
    fetch(b.dataset.gbcopyUrl, { credentials: 'same-origin' }).then(function (r) { return r.ok ? r.text() : Promise.reject(); }).then(copyText, function () { say('Could not read the value.', true); });
  });

  // The project in context: the Home link of the rail is /projects/<ref>.
  function projectRef() {
    var a = $('#rail a[data-key="h"]'); if (!a) return '';
    var m = (a.getAttribute('href') || '').match(/^\/projects\/([^\/?#]+)/); return m ? m[1] : '';
  }

  // Command menu actions of this module.
  window.addEventListener('gb:command', function (e) {
    var a = e.detail && e.detail.action, ref = projectRef(); if (!ref) return;
    if (a === 'home:copy-url') {
      fetch('/projects/' + ref + '/_home/url', { credentials: 'same-origin' }).then(function (r) { return r.text(); }).then(copyText);
    } else if (a === 'home:copy-anon') {
      fetch('/projects/' + ref + '/_key/anon?raw=1', { credentials: 'same-origin' }).then(function (r) { return r.text(); }).then(copyText);
    }
  });

  // "O" then "C" opens the Connect sheet (same chord as the cloud dashboard).
  var oAt = 0;
  document.addEventListener('keydown', function (e) {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    var t = e.target; if (t && (/INPUT|TEXTAREA|SELECT/.test(t.tagName) || t.isContentEditable)) return;
    if ($('dialog[open]') || ($('#cmdk') && !$('#cmdk').hidden)) return;
    var k = e.key.toLowerCase();
    if (oAt && Date.now() - oAt < 1200) {
      oAt = 0;
      if (k === 'c' && $('[data-sheet-open="connect"]')) { e.preventDefault(); window.gb.openSheet('connect'); }
      return;
    }
    if (k === 'o') oAt = Date.now();
  });
})();
