// Applies the saved theme before the first paint (no flash). app.js owns the rest.
(function () {
  try {
    var t = localStorage.getItem('gb-theme'), r = document.documentElement;
    if (t === 'dark' || t === 'light') r.setAttribute('data-theme', t);
    else if (t === 'system') r.removeAttribute('data-theme');
  } catch (_) {}
})();
