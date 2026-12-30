/* The one place that knows where the API lives. Every /api request and the
 * WebSocket go through window.CSApi, so the same files work embedded in the
 * Go server (apiBase '') and from a static host that calls the API on another
 * origin (apiBase 'https://api.example'). Reads window.CS_DEPLOYMENT, set by
 * deployment.js, which must load first. .eslintrc.json keeps raw '/api'
 * fetches out of every other file. */
(function () {
  'use strict';
  var dep = window.CS_DEPLOYMENT || {};
  var base = String(dep.apiBase || '').replace(/\/+$/, '');
  var auth = dep.auth !== false;
  var classicBase = String(dep.classicUrl || '').replace(/\/+$/, '');

  // Logins on another origin send the session cookie, which no server accepts
  // across origins yet, so CORS blocks every request. build.sh refuses the
  // pair; a hand-edited deployment.js gets told why instead.
  if (base && auth && window.console) {
    window.console.warn('CoreScope: deployment.js pairs an apiBase on another origin with auth: true. ' +
      'The server does not accept the session cookie across origins, so every API request will be blocked. ' +
      'Set auth: false, or serve this UI from the API origin.');
  }

  // url('/api/nodes?limit=50') is the full URL of an API path.
  function url(path) {
    if (typeof path !== 'string' || path.charAt(0) !== '/') throw new Error('api path must start with /: ' + path);
    return base + path;
  }

  // wsUrl('/ws') is the WebSocket URL on the API host.
  function wsUrl(path) {
    if (base) return base.replace(/^http/, 'ws') + path;
    return (location.protocol === 'https:' ? 'wss:' : 'ws:') + '//' + location.host + path;
  }

  // credentials picks what a request may carry. Same origin keeps the
  // browser default. Cross-origin with logins sends the session cookie, which
  // no server accepts yet: build.sh refuses that combination. Cross-origin
  // without logins sends nothing: the server's embed CORS tier never allows
  // credentials, so an 'include' request would be blocked.
  function credentials() {
    if (!base) return 'same-origin';
    return auth ? 'include' : 'omit';
  }

  function apiFetch(path, opts) {
    var o = {};
    if (opts) for (var k in opts) if (Object.prototype.hasOwnProperty.call(opts, k)) o[k] = opts[k];
    if (!o.credentials) o.credentials = credentials();
    var target = url(path);
    // Another origin sends no visitor pass, so there is nothing to renew.
    if (base || alwaysOpen(path)) return fetch(target, o);
    if (limitedUntil()) return Promise.reject(dailyLimitError());

    function send(repeated) {
      var pass = passCount, login = loginCount;
      return fetch(target, o).then(function (res) {
        if (res.ok && (repeated || refusedPaths[pathOnly(path)])) passWorks();
        if (res.status !== 401 && res.status !== 429) return res;
        return refusalCode(res).then(function (code) {
          if (code === 'daily_limit') {
            // An answer from before a login or logout says nothing about now.
            if (login === loginCount) startLimit(res);
            // Not as a 429: to a page that means busy, try again soon.
            throw dailyLimitError();
          }
          if (code !== 'visitor_pass_required' && code !== 'api_key_required') return res;
          noteRefused(path);
          if (repeated) { blockPass(); return res; }
          if (passBlocked || !canResend(o.body)) return res;
          // A pass that came in after this request was sent needs no other.
          var renewed = pass === passCount ? renewPass() : Promise.resolve(true);
          return orAbort(renewed, o.signal).then(function (ok) { return ok ? send(true) : res; });
        });
      });
    }
    return send(false);
  }

  // API access (cmd/server/api_access.go): the server answers data routes
  // only with a visitor pass, a login or an API key. The pass is an HttpOnly
  // cookie of 24 hours, so an open tab has to renew it.

  function pathOnly(path) { return path.split('?')[0]; }

  // Paths the site needs while the daily limit is reached. The server does
  // not check them.
  function alwaysOpen(path) {
    var p = pathOnly(path);
    return p === '/api/account' || p === '/api/config/client' || p === '/api/terms' ||
      p === '/api/healthz' || p === '/api/health' || p === '/api/notifications/unsubscribe' ||
      /^\/api\/(auth|account|admin)\//.test(p);
  }

  // refusalCode reads the code from a copy, so the caller can read the body.
  function refusalCode(res) {
    return Promise.resolve().then(function () { return res.clone().json(); })
      .then(function (body) { return body && body.code; }, function () { return null; });
  }

  // A stream is used up by the first attempt.
  function canResend(body) {
    return body == null || typeof body === 'string' || body instanceof URLSearchParams ||
      body instanceof FormData || body instanceof Blob;
  }

  function emit(type, detail) { window.dispatchEvent(new CustomEvent(type, { detail: detail })); }

  var renewing = null;     // the request for a new pass that is out
  var passCount = 0;       // passes received
  var passBlocked = false; // a new pass did not help: cookies are blocked
  var passWait = 0;        // ms; the server gives this address no new pass before
  var refusedPaths = {};   // refused for a missing pass, until a pass works
  var refusedCount = 0;
  var REFUSED_MAX = 200;
  var RENEW_TIMEOUT_MS = 15000;

  // renewPass asks for a new visitor pass; callers at the same time share one
  // request. Resolves to whether the server issued one, and never rejects.
  // Without an answer in RENEW_TIMEOUT_MS the callers go on without.
  function renewPass() {
    if (base || passRetryAt()) return Promise.resolve(false);
    if (!renewing) {
      renewing = new Promise(function (resolve) {
        var ctl = new AbortController();
        var timer = setTimeout(function () { resolve(false); ctl.abort(); }, RENEW_TIMEOUT_MS);
        fetch('/api/visitor-pass', { method: 'POST', credentials: 'same-origin', signal: ctl.signal }).then(function (res) {
          if (res.ok) passCount++;
          if (res.status === 429) {
            passWait = retryTime(res);
            emit('cs-api-pass-wait', { until: passWait });
          }
          return res.ok;
        }, function () { return false; }).then(function (ok) {
          clearTimeout(timer);
          resolve(ok);
        });
      }).then(function (ok) {
        renewing = null;
        return ok;
      });
    }
    return renewing;
  }

  // passRetryAt is when a new pass can be asked again (ms), 0 for now.
  function passRetryAt() { return ahead(passWait); }

  // A route that was never refused can be one the operator left open, so its
  // answer does not show that a pass works.
  function noteRefused(path) {
    var p = pathOnly(path);
    if (refusedPaths[p] || refusedCount >= REFUSED_MAX) return;
    refusedPaths[p] = true;
    refusedCount++;
  }

  // Until a login, a reload or an answer of a route that was refused,
  // nothing renews again: passes are limited per address.
  function blockPass() {
    if (passBlocked) return;
    passBlocked = true;
    emit('cs-api-pass-blocked');
  }

  function passWorks() {
    refusedPaths = {};
    refusedCount = 0;
    if (!passBlocked && !passWait) return;
    passBlocked = false;
    passWait = 0;
    emit('cs-api-pass-unblocked');
  }

  // orAbort settles like promise, which never rejects, or rejects as soon as
  // signal aborts.
  function orAbort(promise, signal) {
    if (!signal) return promise;
    return new Promise(function (resolve, reject) {
      function onAbort() { reject(signal.reason || new DOMException('Aborted', 'AbortError')); }
      if (signal.aborted) { onAbort(); return; }
      signal.addEventListener('abort', onAbort);
      promise.then(function (v) {
        signal.removeEventListener('abort', onAbort);
        resolve(v);
      });
    });
  }

  var DAY_MS = 24 * 60 * 60 * 1000;
  var limitUntil = 0; // ms; in memory, so per tab
  var userId = null;  // who is logged in, null for nobody
  var loginCount = 0; // changes of userId

  // ahead returns time (ms) while it is still to come, else 0. The limits are
  // per day at most, so more than a day to go means the clock stepped back.
  function ahead(time) {
    var left = time - Date.now();
    return left > 0 && left <= DAY_MS ? time : 0;
  }

  // retryTime is when Retry-After of res ends (ms).
  function retryTime(res) {
    var seconds = parseInt(res.headers.get('Retry-After'), 10);
    return Date.now() + Math.min((seconds > 0 ? seconds : 60) * 1000, DAY_MS);
  }

  // limitedUntil is when the daily limit ends (ms), 0 when not limited.
  function limitedUntil() { return ahead(limitUntil); }

  function startLimit(res) {
    limitUntil = retryTime(res);
    emit('cs-api-limited', { until: limitUntil });
  }

  function dailyLimitError() {
    var err = new Error('daily limit reached');
    err.code = 'daily_limit';
    return err;
  }

  // Visitors and accounts have limits of their own, and a login shows that
  // cookies work. The first answer of a page load (e.initial, auth.js) only
  // tells who was logged in all along. Test sandboxes have no
  // addEventListener.
  if (window.addEventListener) window.addEventListener('cs-auth-changed', function (e) {
    var id = e.detail ? e.detail.id : null;
    var changed = id !== userId && !e.initial;
    userId = id;
    if (!changed) return;
    loginCount++;
    limitUntil = 0;
    if (e.detail) passWorks();
  });

  // postJSON sends a JSON body as text/plain, so a cross-origin POST stays a
  // CORS simple request with no preflight. The server decodes the body as JSON
  // whatever its Content-Type; cmd/server/simple_post_test.go pins that.
  function postJSON(path, body) {
    return apiFetch(path, { method: 'POST', body: JSON.stringify(body), headers: { 'Content-Type': 'text/plain;charset=UTF-8' } });
  }

  // classicHref('#/account') opens the same route on the embedded UI, or
  // returns null when this build has no classic UI to send people to.
  function classicHref(hash) {
    if (!classicBase) return null;
    var h = typeof hash === 'string' ? hash : (location.hash || '');
    return classicBase + '/' + (h && h.charAt(0) !== '#' ? '#' + h : h);
  }

  window.CSApi = {
    base: base,
    auth: auth,
    crossOrigin: !!base,
    // anonymous: a static build that must not offer logins or admin actions.
    anonymous: !!base && !auth,
    // embedded: the server serves this UI (the classic descriptor on its own
    // origin). A packaged build in the web container is same-origin but not
    // embedded.
    embedded: !base && (dep.channel || 'classic') === 'classic',
    channel: dep.channel || 'classic',
    commit: dep.commit || null,
    url: url,
    wsUrl: wsUrl,
    fetch: apiFetch,
    postJSON: postJSON,
    renewPass: renewPass,
    limitedUntil: limitedUntil,
    passBlocked: function () { return passBlocked; },
    passRetryAt: passRetryAt,
    classicHref: classicHref
  };
})();
