// Realtime Inspector: a small Phoenix-channel client that runs in the browser.
// It joins realtime:<channel> through the gateway, plays the chosen role and lists the messages.
// Everything is written with textContent: a message never becomes markup.
(function () {
  'use strict';
  var ws = null, hb = null, seq = 0, topic = '', msgs = [], selected = -1, kinds = {};

  function $(s, r) { return (r || document).querySelector(s); }
  function root() { return $('#rt'); }
  function csrf() { var m = $('meta[name=csrf]'); return m ? m.content : ''; }
  function pad(n, w) { n = String(n); while (n.length < (w || 2)) n = '0' + n; return n; }
  function clock(d) { return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds()) + '.' + pad(d.getMilliseconds(), 3); }

  function state(text, cls) {
    var s = $('#rt-state'); if (!s) return;
    s.textContent = '';
    var dot = document.createElement('span'); dot.className = 'dot dot-' + (cls || 'stopped'); dot.setAttribute('aria-hidden', 'true');
    s.appendChild(dot); s.appendChild(document.createTextNode(' ' + text));
  }
  function buttons(on) {
    var a = $('#rt-start'), b = $('#rt-stop'), c = $('#rt-send');
    if (a) a.disabled = on; if (b) b.disabled = !on; if (c) c.disabled = !on;
  }

  function wantKinds() {
    kinds = {
      broadcast: !!($('#rt-k-broadcast') || {}).checked,
      presence: !!($('#rt-k-presence') || {}).checked,
      changes: !!($('#rt-k-changes') || {}).checked,
    };
  }

  function add(kind, event, data) {
    msgs.push({ t: new Date(), kind: kind, event: event, data: data });
    if (msgs.length > 500) { msgs.shift(); if (selected >= 0) selected--; }
    render();
  }

  function render() {
    var list = $('#rt-list'); if (!list) return;
    var stick = list.scrollHeight - list.scrollTop - list.clientHeight < 40;
    list.textContent = '';
    var shown = 0;
    msgs.forEach(function (m, i) {
      if (m.kind !== 'system' && kinds[m.kind] === false) return;
      shown++;
      var row = document.createElement('div');
      row.className = 'rt-msg'; row.setAttribute('role', 'button'); row.tabIndex = 0; row.dataset.i = i;
      row.setAttribute('aria-selected', i === selected ? 'true' : 'false');
      var t = document.createElement('span'); t.className = 't'; t.textContent = clock(m.t);
      var e = document.createElement('span'); e.className = 'ev'; e.textContent = m.kind + ': ' + m.event;
      var p = document.createElement('span'); p.className = 'pv'; var s = ''; try { s = JSON.stringify(m.data); } catch (_) {} p.textContent = s;
      row.appendChild(t); row.appendChild(e); row.appendChild(p); list.appendChild(row);
    });
    if (!shown) {
      var em = document.createElement('div'); em.className = 'rt-empty';
      em.textContent = ws ? 'Listening. Messages show up here.' : 'No messages yet. Choose a role, then press Start listening.';
      list.appendChild(em);
    }
    if (stick) list.scrollTop = list.scrollHeight;
    detail();
  }

  function detail() {
    var d = $('#rt-detail'); if (!d) return;
    d.textContent = '';
    if (selected < 0 || !msgs[selected]) {
      var e = document.createElement('div'); e.className = 'rt-empty'; e.textContent = 'Select a message to see its content.'; d.appendChild(e); return;
    }
    var m = msgs[selected];
    var h = document.createElement('div'); h.className = 'mono-label'; h.textContent = m.kind + ' / ' + m.event; d.appendChild(h);
    var tm = document.createElement('p'); tm.className = 'muted'; tm.textContent = m.t.toISOString(); d.appendChild(tm);
    var pre = document.createElement('pre'); pre.className = 'block json'; pre.id = 'rt-json';
    try { pre.textContent = JSON.stringify(m.data, null, 2); } catch (_) { pre.textContent = String(m.data); }
    d.appendChild(pre);
  }

  function stop(reason) {
    if (hb) { clearInterval(hb); hb = null; }
    if (ws) { var w = ws; ws = null; try { w.close(); } catch (_) {} }
    buttons(false);
    state(reason || 'Not connected', 'stopped');
    render();
  }

  function send(obj) { if (ws && ws.readyState === 1) ws.send(JSON.stringify(obj)); }

  function start() {
    var r = root(); if (!r) return;
    stop();
    wantKinds();
    var channel = ($('#rt-channel').value || '').trim();
    if (!channel) { state('Enter a channel name', 'error'); return; }
    var role = $('#rt-role').value, user = ($('#rt-user') || {}).value || '';
    state('Getting a key for ' + role + '...', 'starting'); buttons(true);
    fetch(r.dataset.tokenUrl, {
      method: 'POST', credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf() },
      body: JSON.stringify({ role: role, user_id: user })
    }).then(function (res) { return res.json().then(function (j) { return { ok: res.ok, j: j }; }); }).then(function (x) {
      if (!x.ok) { buttons(false); state((x.j && x.j.message) || 'Could not get a key', 'error'); return; }
      connect(r, channel, x.j);
    }).catch(function () { buttons(false); state('The server is not reachable', 'error'); });
  }

  function connect(r, channel, key) {
    var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    var url = proto + '//' + location.host + r.dataset.ws + '?apikey=' + encodeURIComponent(key.apikey) + '&vsn=1.0.0';
    topic = 'realtime:' + channel;
    state('Connecting...', 'starting');
    var sock;
    try { sock = new WebSocket(url); } catch (e) { buttons(false); state('Could not open the WebSocket', 'error'); return; }
    ws = sock;
    sock.onopen = function () {
      if (ws !== sock) return;
      var cfg = { broadcast: { self: true, ack: false }, presence: { key: '' }, private: !!($('#rt-private') || {}).checked };
      if (kinds.changes) {
        var ch = { event: '*', schema: (($('#rt-schema') || {}).value || 'public').trim() || 'public' };
        var tb = (($('#rt-table') || {}).value || '').trim(); if (tb) ch.table = tb;
        cfg.postgres_changes = [ch];
      }
      send({ topic: topic, event: 'phx_join', payload: { config: cfg, access_token: key.access_token }, ref: String(++seq), join_ref: '1' });
      hb = setInterval(function () { send({ topic: 'phoenix', event: 'heartbeat', payload: {}, ref: String(++seq) }); }, 25000);
      state('Joining ' + channel + '...', 'starting');
    };
    sock.onmessage = function (ev) {
      if (ws !== sock) return;
      var m; try { m = JSON.parse(ev.data); } catch (_) { return; }
      if (m.topic === 'phoenix') return;
      if (m.event === 'phx_reply') {
        var st = m.payload && m.payload.status;
        if (st === 'ok') { state('Listening on ' + channel + ' as ' + $('#rt-role').value, 'running'); }
        else { state('Join refused', 'error'); }
        add('system', 'reply ' + (st || ''), m.payload);
        return;
      }
      var kind = 'system';
      if (m.event === 'broadcast') kind = 'broadcast';
      else if (m.event === 'presence_state' || m.event === 'presence_diff') kind = 'presence';
      else if (m.event === 'postgres_changes') kind = 'changes';
      add(kind, m.event, m.payload);
    };
    sock.onerror = function () { if (ws === sock) add('system', 'error', { message: 'WebSocket error' }); };
    sock.onclose = function () { if (ws === sock) { ws = null; if (hb) { clearInterval(hb); hb = null; } buttons(false); state('Disconnected', 'stopped'); add('system', 'closed', {}); } };
  }

  document.addEventListener('click', function (e) {
    var row = e.target.closest && e.target.closest('.rt-msg');
    if (row) { selected = +row.dataset.i; render(); return; }
    if (e.target.closest('#rt-stop')) { e.preventDefault(); stop('Stopped'); }
    else if (e.target.closest('#rt-clear')) { e.preventDefault(); msgs = []; selected = -1; render(); }
  });
  document.addEventListener('keydown', function (e) {
    if ((e.key === 'Enter' || e.key === ' ') && e.target.classList && e.target.classList.contains('rt-msg')) { e.preventDefault(); e.target.click(); }
  });
  document.addEventListener('submit', function (e) {
    var f = e.target;
    if (f.id === 'rt-form') { e.preventDefault(); start(); }
    else if (f.id === 'rt-send-form') {
      e.preventDefault();
      var ev = ($('#rt-event').value || '').trim() || 'test', raw = ($('#rt-payload').value || '').trim(), pl = {};
      if (raw) { try { pl = JSON.parse(raw); } catch (_) { state('The payload is not valid JSON', 'error'); return; } }
      send({ topic: topic, event: 'broadcast', payload: { type: 'broadcast', event: ev, payload: pl }, ref: String(++seq) });
    }
  });
  document.addEventListener('change', function (e) {
    var t = e.target;
    if (t.id === 'rt-role') { var u = $('#rt-user-field'); if (u) u.classList.toggle('hidden', t.value !== 'authenticated'); }
    if (t.id && t.id.indexOf('rt-k-') === 0) { wantKinds(); render(); var c = $('#rt-changes-opts'); if (c) c.classList.toggle('hidden', !($('#rt-k-changes') || {}).checked); }
  });
  // leaving the page closes the socket
  document.addEventListener('htmx:afterSettle', function () { if (ws && !root()) { stop(); msgs = []; selected = -1; } });
  window.addEventListener('pagehide', function () { if (ws) stop(); });
  document.addEventListener('htmx:afterSettle', function () { if (root()) { wantKinds(); render(); } });
  if (root()) { wantKinds(); render(); }
})();
