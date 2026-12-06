/*
 * Client for uniq-core (the Go backend). When uniq-core answers, the app uses
 * the real model, runs real commands and reads the shared memory. When it
 * doesn't, the app keeps working in demo mode.
 *
 * Loaded as a plain script (window.UniqCore) and by the Node tests (module.exports).
 */
(function (root) {
  'use strict';

  var C = {
    url: 'http://127.0.0.1:7777',
    token: '',
    online: false,
    info: null,     // /api/health
    cluster: null,  // last cluster status
    lastError: ''
  };
  var listeners = {};

  C.on = function (ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); };
  function emit(ev, data) { (listeners[ev] || []).forEach(function (fn) { try { fn(data); } catch (e) { console.error(e); } }); }

  C.configure = function (url, token) {
    var u = String(url || '').trim().replace(/\/+$/, '');
    if (u && !/^https?:\/\//.test(u)) u = 'http://' + u;
    C.url = u || 'http://127.0.0.1:7777';
    C.token = token || '';
  };

  C.headers = function (json) {
    var h = { 'X-Uniq': '1' };
    if (json) h['Content-Type'] = 'application/json';
    if (C.token) h.Authorization = 'Bearer ' + C.token;
    return h;
  };

  function req(method, path, body, signal) {
    return fetch(C.url + path, {
      method: method, headers: C.headers(body !== undefined), signal: signal,
      body: body !== undefined ? JSON.stringify(body) : undefined
    });
  }

  // get/post resolve to {ok, status, data}; network errors resolve with ok:false too.
  C.get = function (path) { return wrap(req('GET', path)); };
  C.post = function (path, body) { return wrap(req('POST', path, body || {})); };
  C.put = function (path, body) { return wrap(req('PUT', path, body || {})); };
  // blob(path): an object URL for an image the API makes (img tags cannot send the headers)
  C.blob = function (path) {
    return fetch(C.url + path, { headers: C.headers() }).then(function (r) { return r.ok ? r.blob() : null; })
      .then(function (b) { return b ? URL.createObjectURL(b) : ''; }, function () { return ''; });
  };
  function wrap(p) {
    return p.then(function (r) {
      return r.text().then(function (t) {
        var data = null; try { data = t ? JSON.parse(t) : null; } catch (e) { data = { error: t }; }
        return { ok: r.ok, status: r.status, data: data };
      });
    }, function (e) { return { ok: false, status: 0, data: { error: 'uniq-core unreachable (' + e.message + ')' } }; });
  }

  /*
   * stream(path, body, onEvent, signal): POST and read server-sent events.
   * Resolves {ok:true} at the end of the stream, or {ok:false, status, data}
   * when the server answered with a JSON error instead of a stream.
   */
  C.stream = function (path, body, onEvent, signal) {
    return req(body === undefined ? 'GET' : 'POST', path, body, signal).then(function (r) {
      var type = r.headers.get('Content-Type') || '';
      if (!r.ok || type.indexOf('text/event-stream') === -1) {
        return r.text().then(function (t) { var d; try { d = JSON.parse(t); } catch (e) { d = { error: t }; } return { ok: false, status: r.status, data: d }; });
      }
      var reader = r.body.getReader();
      var dec = new TextDecoder();
      var buf = '';
      function pump() {
        return reader.read().then(function (x) {
          if (x.done) { flush(true); return { ok: true }; }
          buf += dec.decode(x.value, { stream: true });
          flush(false);
          return pump();
        });
      }
      function flush(end) {
        var parts = buf.split('\n\n');
        buf = end ? '' : parts.pop();
        parts.forEach(function (chunk) {
          var data = chunk.split('\n').filter(function (l) { return l.indexOf('data:') === 0; }).map(function (l) { return l.slice(5).replace(/^ /, ''); }).join('\n');
          if (!data) return;
          try { onEvent(JSON.parse(data)); } catch (e) { /* ignore bad event */ }
        });
      }
      return pump();
    }).catch(function (e) {
      if (e && e.name === 'AbortError') return { ok: true, aborted: true };
      return { ok: false, status: 0, data: { error: 'uniq-core unreachable (' + e.message + ')' } };
    });
  };

  // ---- connection ----
  var checkTimer = null, eventsAbort = null;

  C.check = function () {
    return C.get('/api/health').then(function (r) {
      var was = C.online;
      var authorized = !(r.data && r.data.authorized === false);
      C.online = !!(r.ok && r.data && r.data.name === 'uniq-core' && authorized);
      C.info = C.online ? r.data : null;
      C.lastError = C.online ? '' : !authorized ? 'wrong or missing token (scan the QR code in Settings again)' : (r.data && r.data.error) || 'no answer';
      if (C.online && !was) { startEvents(); C.get('/api/cluster').then(function (c) { if (c.ok) { C.cluster = c.data; emit('cluster', c.data); } }); }
      if (!C.online && was) { stopEvents(); C.cluster = null; }
      if (was !== C.online) emit('status', C.online);
      return C.online;
    });
  };

  C.start = function (url, token) {
    C.configure(url, token);
    if (checkTimer) clearInterval(checkTimer);
    stopEvents();
    C.online = false;
    checkTimer = setInterval(C.check, 10000);
    return C.check();
  };

  function startEvents() {
    stopEvents();
    var ctrl = new AbortController();
    eventsAbort = ctrl;
    C.stream('/api/events', undefined, function (ev) {
      if (ev.type === 'cluster') C.cluster = ev.data;
      emit(ev.type, ev.data);
    }, ctrl.signal).then(function () {
      // stream ended: reconnect while online
      if (eventsAbort === ctrl && C.online) setTimeout(function () { if (eventsAbort === ctrl) startEvents(); }, 2000);
    });
  }
  function stopEvents() { if (eventsAbort) { var a = eventsAbort; eventsAbort = null; a.abort(); } }

  /*
   * The model asks to run a command with a fenced block:  ```run pc\n<command>\n```
   * Returns [{machine, command, raw}] and the text with those blocks removed.
   */
  C.parseRunBlocks = function (text) {
    var re = /```run(?:[ \t]+([A-Za-z0-9_-]+))?[ \t]*\r?\n([\s\S]*?)\r?\n?```/g;
    var out = [], m;
    while ((m = re.exec(text)) !== null) {
      var cmd = m[2].trim();
      if (cmd) out.push({ machine: (m[1] || 'local').toLowerCase(), command: cmd, raw: m[0] });
    }
    var rest = text;
    out.forEach(function (b) { rest = rest.replace(b.raw, ''); });
    return { blocks: out, text: rest.replace(/\n{3,}/g, '\n\n').trim() };
  };

  if (typeof module !== 'undefined' && module.exports) module.exports = C;
  else root.UniqCore = C;
})(typeof window !== 'undefined' ? window : this);
