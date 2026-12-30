/* API access in the browser: public/api-base.js renews the visitor pass and
 * keeps the daily limit, public/app.js renews before a WebSocket reconnect,
 * public/api-limit.js shows the banner. Fake fetch, clock, timers, socket and
 * DOM; the public files are the real ones. */
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const { loadApiBase } = require('./api-base-sandbox');

const PUBLIC = path.join(__dirname, '..', '..', 'public');
const src = (f) => fs.readFileSync(path.join(PUBLIC, f), 'utf8');

let passed = 0, failed = 0;
let chain = Promise.resolve();
function test(name, fn) {
  chain = chain.then(fn).then(
    () => { passed++; console.log('  ✅ ' + name); },
    (e) => { failed++; console.log('  ❌ ' + name + ': ' + (e && e.stack || e)); });
}
function section(title) { chain = chain.then(() => console.log(title)); }
const settle = () => new Promise((r) => setImmediate(() => setImmediate(r)));

const refusal = (status, code, headers) => new Response(JSON.stringify({ error: 'refused', code, docs: 'd' }),
  { status, headers: Object.assign({ 'Content-Type': 'application/json' }, headers) });
const ok = () => new Response('{"ok":true}', { status: 200, headers: { 'Content-Type': 'application/json' } });
// The first answer with daily_limit rejects like the requests after it.
const meetLimit = (box) => assert.rejects(box.api.fetch('/api/nodes'), (e) => e.code === 'daily_limit');
const noContent = () => new Response(null, { status: 204 });

// respond(url, opts, n) answers call n (0-based, visitor-pass posts included).
function sandbox(respond, deployment) {
  const clock = { now: Date.UTC(2026, 11, 30, 12, 0, 0) };
  class FakeDate extends Date {
    constructor(...a) { if (a.length) super(...a); else super(clock.now); }
    static now() { return clock.now; }
  }
  const timers = new Map();
  let nextId = 1;
  const listeners = {}, events = [], calls = [];
  const ctx = {
    console, Date: FakeDate, Promise, JSON, URLSearchParams, FormData, Blob, DOMException, AbortController,
    location: { protocol: 'https:', host: 'analyzer.test', origin: 'https://analyzer.test', pathname: '/', hash: '#/packets' },
    setTimeout(fn, ms) { const id = nextId++; timers.set(id, { fn, at: clock.now + Math.max(0, ms || 0) }); return id; },
    clearTimeout(id) { timers.delete(id); },
    setInterval: () => 0, clearInterval() {},
    CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init && init.detail; } },
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    removeEventListener() {},
    dispatchEvent(e) { events.push(e); (listeners[e.type] || []).forEach((fn) => fn(e)); },
    fetch(url, opts) {
      const n = calls.length;
      calls.push({ url, opts });
      if (opts && opts.signal && opts.signal.aborted) return Promise.reject(opts.signal.reason);
      return Promise.resolve().then(() => respond(url, opts, n));
    },
  };
  ctx.window = ctx;
  const api = loadApiBase(ctx, deployment);
  // Runs the due timers in order and lets promises settle in between.
  async function advance(ms) {
    const end = clock.now + ms;
    for (;;) {
      await settle();
      let id = null, due = null;
      for (const [i, t] of timers) if (t.at <= end && (!due || t.at < due.at)) { id = i; due = t; }
      if (!due) break;
      timers.delete(id);
      clock.now = Math.max(clock.now, due.at);
      due.fn();
    }
    clock.now = end;
    await settle();
  }
  return {
    ctx, api, clock, calls, advance,
    passes: () => calls.filter((c) => c.url === '/api/visitor-pass'),
    named: (type) => events.filter((e) => e.type === type),
    authChanged(user) { ctx.dispatchEvent(new ctx.CustomEvent('cs-auth-changed', { detail: user })); },
  };
}

// A server that wants a new pass until one was issued.
function passServer(code) {
  let issued = false;
  return (url) => {
    if (url === '/api/visitor-pass') { issued = true; return noContent(); }
    return issued ? ok() : refusal(401, code);
  };
}

section('renewing the visitor pass');

for (const code of ['visitor_pass_required', 'api_key_required']) {
  test('10 parallel 401 ' + code + ' share one new pass and are each repeated once', async () => {
    const box = sandbox(passServer(code));
    const res = await Promise.all(Array.from({ length: 10 }, (_, i) => box.api.fetch('/api/nodes?offset=' + i)));
    assert.deepStrictEqual(res.map((r) => r.status), Array(10).fill(200));
    assert.strictEqual(box.passes().length, 1);
    assert.strictEqual(box.passes()[0].opts.method, 'POST');
    assert.strictEqual(box.passes()[0].opts.credentials, 'same-origin');
    assert.strictEqual(box.calls.length, 21);
    assert.strictEqual(box.named('cs-api-pass-blocked').length, 0);
  });
}

test('a 401 that arrives after the renewal repeats without another pass', async () => {
  let release;
  const late = new Promise((r) => { release = r; });
  const server = passServer('visitor_pass_required');
  let slow = 0;
  const box = sandbox((url) => {
    if (url === '/api/slow' && slow++ === 0) return late.then(() => refusal(401, 'visitor_pass_required'));
    return server(url);
  });
  const p = box.api.fetch('/api/slow');
  assert.strictEqual((await box.api.fetch('/api/nodes')).status, 200);
  release();
  assert.strictEqual((await p).status, 200);
  assert.strictEqual(box.passes().length, 1);
});

test('still 401 after the renewal: that response, one event, no loop and no more renewals', async () => {
  const box = sandbox((url) => (url === '/api/visitor-pass' ? noContent() : refusal(401, 'visitor_pass_required')));
  const res = await Promise.all([box.api.fetch('/api/nodes'), box.api.fetch('/api/stats')]);
  assert.deepStrictEqual(res.map((r) => r.status), [401, 401]);
  assert.strictEqual((await res[0].json()).code, 'visitor_pass_required');
  assert.strictEqual(box.calls.length, 5);
  assert.strictEqual(box.named('cs-api-pass-blocked').length, 1);
  assert.strictEqual((await box.api.fetch('/api/nodes')).status, 401);
  assert.strictEqual(box.calls.length, 6, 'a poll while blocked costs one request');
  assert.strictEqual(box.named('cs-api-pass-blocked').length, 1);
  box.authChanged(null);
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.passes().length, 1, 'nobody logged in: still blocked');
  box.authChanged({ id: 1 });
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.passes().length, 2, 'a login proves that cookies work');
});

test('a data route that answers again ends the block; an open route does not', async () => {
  let works = false;
  const box = sandbox((url) => (url === '/api/visitor-pass' ? noContent()
    : works || /config\/client/.test(url) ? ok() : refusal(401, 'visitor_pass_required')));
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.api.passBlocked(), true);
  await box.api.fetch('/api/config/client');
  assert.strictEqual(box.api.passBlocked(), true);
  works = true;
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.api.passBlocked(), false);
  works = false;
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.passes().length, 2);
  assert.strictEqual(box.named('cs-api-pass-blocked').length, 2);
});

test('an answer of a route that was never refused does not end the block', async () => {
  // /api/stats is in apiAccess.openPaths: the site does not know that.
  const box = sandbox((url) => (url === '/api/visitor-pass' ? noContent() : /stats/.test(url) ? ok() : refusal(401, 'visitor_pass_required')));
  for (let i = 0; i < 5; i++) {
    await box.api.fetch('/api/nodes?offset=' + i);
    await box.api.fetch('/api/stats');
  }
  assert.strictEqual(box.api.passBlocked(), true);
  assert.strictEqual(box.passes().length, 1);
});

test('a repeated request that succeeds ends the block', async () => {
  let release;
  const late = new Promise((r) => { release = r; });
  const seen = {};
  const box = sandbox((url) => {
    if (url === '/api/visitor-pass') return noContent();
    seen[url] = (seen[url] || 0) + 1;
    if (url === '/api/slow' && seen[url] === 2) return late.then(ok);
    return refusal(401, 'visitor_pass_required');
  });
  const slow = box.api.fetch('/api/slow');
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.api.passBlocked(), true);
  release();
  assert.strictEqual((await slow).status, 200);
  assert.strictEqual(box.api.passBlocked(), false);
});

test('a 401 from /api/auth/me or with another body renews nothing and stays readable', async () => {
  const box = sandbox((url) => (/auth\/me/.test(url) ? refusal(401, 'visitor_pass_required')
    : /text/.test(url) ? new Response('nope', { status: 401 })
      : refusal(401, 'api_key_invalid')));
  assert.strictEqual((await (await box.api.fetch('/api/auth/me')).json()).error, 'refused');
  assert.strictEqual((await (await box.api.fetch('/api/nodes')).json()).code, 'api_key_invalid');
  assert.strictEqual(await (await box.api.fetch('/api/text')).text(), 'nope');
  assert.strictEqual(box.calls.length, 3);
});

test('a POST is repeated with the same method, headers and body', async () => {
  const bodies = ['{"a":1}', new URLSearchParams('a=1'), new Blob(['x']), new FormData()];
  for (const body of bodies) {
    const box = sandbox(passServer('visitor_pass_required'));
    assert.strictEqual((await box.api.fetch('/api/x', { method: 'POST', body, headers: { 'X-CS-CSRF': 't' } })).status, 200);
    assert.strictEqual(box.calls.length, 3);
    for (const c of [box.calls[0], box.calls[2]]) {
      assert.strictEqual(c.opts.method, 'POST');
      assert.strictEqual(c.opts.body, body);
      assert.strictEqual(c.opts.headers['X-CS-CSRF'], 't');
    }
  }
});

test('a stream body is not repeated', async () => {
  const box = sandbox(passServer('visitor_pass_required'));
  const res = await box.api.fetch('/api/x', { method: 'POST', body: new ReadableStream() });
  assert.strictEqual(res.status, 401);
  assert.strictEqual(box.calls.length, 1);
});

test('a failed renewal returns the original 401 without the blocked event, and a later one is tried', async () => {
  for (const fail of [() => refusal(500), () => { throw new TypeError('Failed to fetch'); }]) {
    const box = sandbox((url) => (url === '/api/visitor-pass' ? fail() : refusal(401, 'visitor_pass_required')));
    const res = await box.api.fetch('/api/nodes');
    assert.strictEqual(res.status, 401);
    assert.strictEqual((await res.json()).code, 'visitor_pass_required');
    assert.strictEqual(box.calls.length, 2);
    assert.strictEqual(box.named('cs-api-pass-blocked').length, 0);
    await box.api.fetch('/api/nodes');
    assert.strictEqual(box.passes().length, 2);
  }
});

test('a renewal that is refused for now is not asked again before Retry-After', async () => {
  for (const [header, seconds] of [['120', 120], [null, 60]]) {
    let full = true;
    const box = sandbox((url) => (url !== '/api/visitor-pass' ? (full ? refusal(401, 'visitor_pass_required') : ok())
      : full ? refusal(429, undefined, header ? { 'Retry-After': header } : {}) : noContent()));
    const until = box.clock.now + seconds * 1000;
    const first = await Promise.all([box.api.fetch('/api/nodes'), box.api.fetch('/api/packets')]);
    assert.deepStrictEqual(first.map((r) => r.status), [401, 401]);
    assert.strictEqual(box.api.passRetryAt(), until);
    assert.strictEqual(box.named('cs-api-pass-wait').length, 1);
    box.clock.now = until - 1;
    assert.strictEqual((await box.api.fetch('/api/nodes')).status, 401);
    assert.strictEqual(await box.api.renewPass(), false);
    assert.strictEqual(box.passes().length, 1);
    box.clock.now = until;
    assert.strictEqual(box.api.passRetryAt(), 0);
    await box.api.fetch('/api/nodes');
    assert.strictEqual(box.passes().length, 2);
    full = false;
  }
});

test('the wait for a pass ends at a login, and when a refused route answers', async () => {
  let pass = false;
  const box = sandbox((url) => (url === '/api/visitor-pass' ? refusal(429, undefined, { 'Retry-After': '120' })
    : pass || /stats/.test(url) ? ok() : refusal(401, 'visitor_pass_required')));
  await box.api.fetch('/api/nodes');
  await box.api.fetch('/api/stats');
  assert.ok(box.api.passRetryAt() > 0, 'a route that is open says nothing');
  box.authChanged({ id: 1 });
  assert.strictEqual(box.api.passRetryAt(), 0);
  await box.api.fetch('/api/nodes');
  assert.ok(box.api.passRetryAt() > 0);
  pass = true; // from another tab
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.api.passRetryAt(), 0);
});

test('a renewal without an answer holds the data requests 15 seconds, then a later one asks again', async () => {
  const box = sandbox((url) => (url === '/api/visitor-pass' ? new Promise(() => {}) : refusal(401, 'visitor_pass_required')));
  let done = 0;
  const all = ['/api/nodes', '/api/packets'].map((p) => box.api.fetch(p).then((r) => { done++; return r; }));
  await box.advance(14999);
  assert.strictEqual(done, 0);
  await box.advance(1);
  assert.strictEqual(done, 2);
  assert.strictEqual((await (await all[0]).json()).code, 'visitor_pass_required');
  assert.strictEqual(box.passes().length, 1);
  assert.strictEqual(box.passes()[0].opts.signal.aborted, true);
  assert.strictEqual(box.api.passBlocked(), false);
  box.api.fetch('/api/nodes');
  await settle();
  assert.strictEqual(box.passes().length, 2);
});

test('an abort while waiting rejects at once, is not repeated and leaves the renewal to the others', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const server = passServer('visitor_pass_required');
  const box = sandbox((url) => (url === '/api/visitor-pass' ? gate.then(() => server(url)) : server(url)));
  const ac = new AbortController();
  const aborted = box.api.fetch('/api/gone', { signal: ac.signal });
  const other = box.api.fetch('/api/nodes');
  await settle();
  assert.strictEqual(box.passes().length, 1);
  ac.abort();
  await assert.rejects(aborted, (e) => e.name === 'AbortError');
  assert.strictEqual(box.passes()[0].opts.signal.aborted, false);
  release();
  assert.strictEqual((await other).status, 200);
  assert.strictEqual(box.calls.filter((c) => c.url === '/api/gone').length, 1);
});

test('an API on another origin gets no renewal, no event and no limit', async () => {
  for (const auth of [false, true]) {
    const box = sandbox(() => refusal(401, 'api_key_required'), { apiBase: 'https://api.test', auth });
    assert.strictEqual((await box.api.fetch('/api/nodes')).status, 401);
    assert.strictEqual(await box.api.renewPass(), false);
    assert.strictEqual(box.calls.length, 1);
    assert.strictEqual(box.named('cs-api-pass-blocked').length, 0);
  }
});

section('the daily limit');

const HOUR = 3600 * 1000;
const limited = (retryAfter) => (url, opts, n) => (n === 0
  ? refusal(429, 'daily_limit', retryAfter === null ? {} : { 'Retry-After': retryAfter }) : ok());

test('daily_limit stops data requests until Retry-After, without a network call', async () => {
  const box = sandbox(limited('3600'));
  assert.strictEqual(box.api.limitedUntil(), 0);
  await meetLimit(box);
  const until = box.clock.now + HOUR;
  assert.deepStrictEqual(box.named('cs-api-limited').map((e) => e.detail.until), [until]);
  assert.strictEqual(box.api.limitedUntil(), until);
  await assert.rejects(box.api.fetch('/api/nodes'), (e) => e.code === 'daily_limit');
  await assert.rejects(box.api.fetch('/api/configured?x=/api/auth/'), (e) => e.code === 'daily_limit');
  assert.strictEqual(box.calls.length, 1);
  for (const p of ['/api/auth/me', '/api/account', '/api/account/settings', '/api/admin/users', '/api/config/client', '/api/terms?x=1',
    '/api/healthz', '/api/health', '/api/notifications/unsubscribe?token=t']) {
    assert.strictEqual((await box.api.fetch(p)).status, 200, p);
  }
  box.clock.now = until - 1;
  await assert.rejects(box.api.fetch('/api/nodes'), (e) => e.code === 'daily_limit');
  box.clock.now = until;
  assert.strictEqual(box.api.limitedUntil(), 0);
  assert.strictEqual((await box.api.fetch('/api/nodes')).status, 200);
});

test('a missing or invalid Retry-After counts as 60 seconds', async () => {
  for (const v of [null, 'soon', '0', '-5']) {
    const box = sandbox(limited(v));
    await meetLimit(box);
    assert.strictEqual(box.api.limitedUntil(), box.clock.now + 60000, String(v));
  }
});

test('cs-auth-changed clears the limit at once, and an answer from before it sets none', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const box = sandbox((url, opts, n) => (n === 0 ? refusal(429, 'daily_limit', { 'Retry-After': '3600' })
    : url === '/api/old' ? gate.then(() => refusal(429, 'daily_limit', { 'Retry-After': '3600' })) : ok()));
  const first = box.api.fetch('/api/nodes'), old = box.api.fetch('/api/old');
  await assert.rejects(first, (e) => e.code === 'daily_limit');
  assert.ok(box.api.limitedUntil() > 0);
  box.authChanged({ id: 1 });
  assert.strictEqual(box.api.limitedUntil(), 0);
  release();
  await assert.rejects(old, (e) => e.code === 'daily_limit');
  assert.strictEqual(box.api.limitedUntil(), 0);
  assert.strictEqual((await box.api.fetch('/api/nodes')).status, 200);
});

test('only another user id is a change: a repeated answer keeps the limit', async () => {
  const box = sandbox((url) => (/nodes/.test(url) ? refusal(429, 'daily_limit', { 'Retry-After': '3600' }) : ok()));
  await meetLimit(box);
  box.authChanged(null);
  assert.ok(box.api.limitedUntil() > 0, 'still nobody');
  box.authChanged({ id: 1 });
  assert.strictEqual(box.api.limitedUntil(), 0);
  await meetLimit(box);
  box.authChanged({ id: 1 });
  assert.ok(box.api.limitedUntil() > 0, 'the same user');
  box.authChanged({ id: 2 });
  assert.strictEqual(box.api.limitedUntil(), 0, 'another user');
});

test('a limit more than 24 hours away has expired: the clock stepped back', async () => {
  const box = sandbox(limited('86400'));
  await meetLimit(box);
  assert.strictEqual(box.api.limitedUntil(), box.clock.now + 24 * HOUR);
  box.clock.now -= 1000;
  assert.strictEqual(box.api.limitedUntil(), 0);
  assert.strictEqual((await box.api.fetch('/api/nodes')).status, 200);
  const long = sandbox(limited('9999999'));
  await meetLimit(long);
  assert.strictEqual(long.api.limitedUntil(), long.clock.now + 24 * HOUR);
});

test('daily_limit on the repeated request counts too', async () => {
  const box = sandbox((url, opts, n) => (url === '/api/visitor-pass' ? noContent()
    : n === 0 ? refusal(401, 'visitor_pass_required') : refusal(429, 'daily_limit', { 'Retry-After': '10' })));
  await meetLimit(box);
  assert.strictEqual(box.api.limitedUntil(), box.clock.now + 10000);
});

test('rate_limit sends no event and sets no limit', async () => {
  const box = sandbox(() => refusal(429, 'rate_limit', { 'Retry-After': '30' }));
  const res = await box.api.fetch('/api/nodes');
  assert.strictEqual((await res.json()).code, 'rate_limit');
  assert.strictEqual(box.api.limitedUntil(), 0);
  assert.strictEqual(box.named('cs-api-limited').length, 0);
});

section('app.js');

function appBox(respond, apiAccess) {
  const box = sandbox(respond);
  const el = () => new Proxy(function () {}, {
    get: (_, k) => (k === Symbol.toPrimitive ? () => '' : k === Symbol.iterator ? function* () {} : el()),
    set: () => true, apply: () => el(),
  });
  const sockets = [];
  Object.assign(box.ctx, {
    document: { readyState: 'complete', hidden: false, body: el(), documentElement: el(), head: el(), createElement: el,
      getElementById: () => null, querySelector: () => null, querySelectorAll: () => [], addEventListener() {}, removeEventListener() {} },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    performance: { now: () => box.clock.now },
    navigator: { userAgent: 'test' },
    requestAnimationFrame: () => 0,
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    MC_USER_MGMT: { enabled: true, apiAccess },
    WS_RECONNECT_MS: 3000,
    WebSocket: function (url) {
      this.url = url; this.readyState = 0;
      this.close = () => { this.readyState = 3; if (this.onclose) this.onclose({}); };
      sockets.push(this);
      if (box.onSocket) box.onSocket(this);
    },
  });
  vm.runInContext(src('app.js'), box.ctx);
  box.sockets = sockets;
  return box;
}
const refuseSocket = (box) => (s) => box.ctx.setTimeout(() => s.close(), 0);

test('api() passes the rejection on, caches nothing and logs nothing', async () => {
  const box = appBox((url) => (/config\/cache/.test(url) ? ok()
    : box.answered++ ? ok() : refusal(429, 'daily_limit', { 'Retry-After': '3600' })), 'enforce');
  box.answered = 0;
  const logged = [];
  box.ctx.console = { log() {}, warn: (m) => logged.push(m), error: (m) => logged.push(m) };
  await settle();
  await assert.rejects(box.ctx.api('/nodes', { ttl: 60000 }), (e) => e.code === 'daily_limit' && e.status === undefined);
  const before = box.calls.length;
  for (let i = 0; i < 5; i++) await assert.rejects(box.ctx.api('/nodes', { ttl: 60000 }), (e) => e.code === 'daily_limit');
  assert.strictEqual(box.calls.length, before);
  box.authChanged({ id: 1 });
  assert.strictEqual((await box.ctx.api('/nodes', { ttl: 60000 })).ok, true);
  assert.deepStrictEqual(logged, []);
});

test('a refused socket gets a new pass before the next attempt', async () => {
  for (const mode of ['enforce', 'observe']) {
    const box = appBox((url) => (url === '/api/visitor-pass' ? noContent() : ok()), mode);
    box.ctx.connectWS();
    box.sockets[0].close();
    assert.strictEqual(box.passes().length, 0);
    let socketsAtRenewal = -1;
    const fetchFn = box.ctx.fetch;
    box.ctx.fetch = (u, o) => { if (u === '/api/visitor-pass') socketsAtRenewal = box.sockets.length; return fetchFn(u, o); };
    await box.advance(3000);
    assert.strictEqual(box.passes().length, 1);
    assert.strictEqual(socketsAtRenewal, 1, 'the pass comes before the second socket');
    assert.strictEqual(box.sockets.length, 2);
  }
});

test('failed connects back off from 3 s to 60 s and renew once per 5 minutes', async () => {
  const box = appBox((url) => (url === '/api/visitor-pass' ? noContent() : ok()), 'enforce');
  const at = [];
  box.onSocket = (s) => { at.push(box.clock.now); refuseSocket(box)(s); };
  box.ctx.connectWS();
  await box.advance(5 * 60000);
  const gaps = at.slice(1).map((t, i) => (t - at[i]) / 1000);
  assert.deepStrictEqual(gaps.slice(0, 7), [3, 6, 12, 24, 48, 60, 60]);
  assert.strictEqual(box.passes().length, 1);
  await box.advance(2 * 60000);
  assert.strictEqual(box.passes().length, 2);
});

test('20 attempts within a minute renew once', async () => {
  const box = appBox((url) => (url === '/api/visitor-pass' ? noContent() : ok()), 'enforce');
  box.onSocket = refuseSocket(box);
  for (let i = 0; i < 20; i++) { box.ctx.connectWS(); await box.advance(2900); }
  assert.ok(box.sockets.length >= 19, 'attempts: ' + box.sockets.length);
  assert.strictEqual(box.passes().length, 1);
});

test('a socket that opens resets the back-off', async () => {
  const box = appBox((url) => (url === '/api/visitor-pass' ? noContent() : ok()), 'enforce');
  box.onSocket = refuseSocket(box);
  box.ctx.connectWS();
  await box.advance(60000);
  box.onSocket = null;
  await box.advance(60000);
  const last = box.sockets[box.sockets.length - 1], n = box.sockets.length;
  last.onopen();
  last.close();
  await box.advance(2999);
  assert.strictEqual(box.sockets.length, n);
  await box.advance(1);
  assert.strictEqual(box.sockets.length, n + 1);
});

test('no renewal for the socket while the pass is blocked', async () => {
  const box = appBox((url) => (url === '/api/visitor-pass' ? noContent()
    : /nodes/.test(url) ? refusal(401, 'visitor_pass_required') : ok()), 'enforce');
  await box.api.fetch('/api/nodes');
  assert.strictEqual(box.passes().length, 1);
  box.onSocket = refuseSocket(box);
  box.ctx.connectWS();
  await box.advance(HOUR);
  assert.ok(box.sockets.length > 50);
  assert.strictEqual(box.passes().length, 1);
});

test('a socket that was open reconnects without a renewal', async () => {
  const box = appBox(ok, 'enforce');
  box.ctx.connectWS();
  box.sockets[0].onopen();
  box.sockets[0].close();
  await box.advance(3000);
  assert.strictEqual(box.sockets.length, 2);
  assert.strictEqual(box.passes().length, 0);
});

test('a renewal that never answers does not stop the reconnects', async () => {
  const box = appBox((url) => (url === '/api/visitor-pass' ? new Promise(() => {}) : ok()), 'enforce');
  box.ctx.connectWS();
  box.sockets[0].close();
  await box.advance(3000);
  assert.strictEqual(box.sockets.length, 1);
  await box.advance(75000);
  assert.strictEqual(box.sockets.length, 2);
});

test('with apiAccess off a failed connect renews nothing', async () => {
  const box = appBox(ok, '');
  box.onSocket = refuseSocket(box);
  box.ctx.connectWS();
  await box.advance(60000);
  assert.strictEqual(box.sockets.length, 21, 'every 3 s, no back-off');
  assert.strictEqual(box.passes().length, 0);
});

test('while limited no socket is opened; it comes back when the limit ends', async () => {
  const box = appBox((url) => (/nodes/.test(url) ? refusal(429, 'daily_limit', { 'Retry-After': '600' }) : ok()), 'enforce');
  await meetLimit(box);
  box.ctx.connectWS();
  await box.advance(599000);
  assert.strictEqual(box.sockets.length, 0);
  await box.advance(4000);
  assert.strictEqual(box.sockets.length, 1);
});

section('roles.js');

test('MC_USER_MGMT carries the apiAccess mode, empty when off', async () => {
  for (const mode of ['enforce', 'observe', undefined]) {
    const cfg = { userManagement: { enabled: true, apiAccess: mode } };
    const ctx = {
      console, Date,
      document: { readyState: 'complete', createElement: () => ({ style: {} }), head: { appendChild() {} },
        getElementById: () => null, querySelector: () => null, querySelectorAll: () => [], addEventListener() {},
        documentElement: { style: { setProperty() {} } } },
      location: { protocol: 'https:', host: 'analyzer.test', hash: '' },
      fetch: () => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(cfg) }),
      window: {},
    };
    vm.createContext(ctx);
    loadApiBase(ctx);
    vm.runInContext(src('roles.js'), ctx);
    await ctx.window.MeshConfigReady;
    assert.strictEqual(ctx.window.MC_USER_MGMT.apiAccess, mode || '');
  }
});

section('api-limit.js: the banner');

function fakeElement(tag) {
  let own = '';
  const el = {
    tag, children: [], attrs: {}, hidden: false, className: '',
    setAttribute(k, v) { el.attrs[k] = v; },
    appendChild(c) { el.children.push(c); return c; },
    get textContent() { return own + el.children.map((c) => c.textContent).join(''); },
    set textContent(v) { own = String(v); el.children = []; },
  };
  return el;
}
function bannerBox(retryAfter, respond) {
  const box = sandbox((url) => (respond && respond(url)) || (url === '/api/visitor-pass' ? noContent()
    : /blocked/.test(url) ? refusal(401, 'visitor_pass_required')
      : refusal(429, 'daily_limit', { 'Retry-After': String(retryAfter || 3600) })));
  const body = fakeElement('body');
  let user = null;
  const docListeners = {};
  Object.assign(box.ctx, {
    document: { body, createElement: fakeElement, createTextNode: (t) => ({ textContent: t }),
      getElementById: () => null, querySelector: () => null,
      addEventListener(type, fn) { (docListeners[type] = docListeners[type] || []).push(fn); } },
    CSAuth: { user: () => user },
  });
  box.ctx.top = box.ctx;
  vm.runInContext(src('api-limit.js'), box.ctx);
  box.body = body;
  box.login = (u) => { user = u; box.authChanged(u); };
  box.setUser = (u) => { user = u; };
  box.wake = () => docListeners.visibilitychange.forEach((fn) => fn({}));
  box.shown = () => body.children.filter((c) => !c.hidden);
  box.links = () => box.shown()[0].children.filter((c) => c.tag === 'a').map((a) => [a.textContent, a.href]);
  return box;
}
const COOKIES = 'This site needs cookies to load data. Allow cookies for this site and reload.';

test('a visitor reads how to continue, in one role=status element', async () => {
  const box = bannerBox();
  assert.strictEqual(box.shown().length, 0);
  await Promise.allSettled([box.api.fetch('/api/nodes'), box.api.fetch('/api/stats')]);
  assert.strictEqual(box.body.children.length, 1);
  assert.strictEqual(box.shown()[0].attrs.role, 'status');
  assert.strictEqual(box.shown()[0].textContent,
    "You reached today's limit for visitors. Log in or create a free account to continue. For a tool or another site, see API access.");
  assert.deepStrictEqual(box.links(), [['Log in', '#/account/login'], ['create a free account', '#/account/register'], ['API access', '#/api-terms']]);
});

test('a logged-in user reads when the limit resets, in local time', async () => {
  const box = bannerBox(5400);
  box.setUser({ id: 1 });
  await meetLimit(box);
  const d = new Date(box.clock.now + 5400000), two = (n) => String(n).padStart(2, '0');
  assert.strictEqual(box.shown()[0].textContent,
    "You reached today's limit. It resets at " + two(d.getHours()) + ':' + two(d.getMinutes()) + '. For a tool or another site, see API access.');
  assert.deepStrictEqual(box.links(), [['API access', '#/api-terms']]);
});

test('the banner goes when the limit ends, and at a login', async () => {
  const box = bannerBox();
  await meetLimit(box);
  await box.advance(HOUR - 1000);
  assert.strictEqual(box.shown().length, 1);
  await box.advance(1000);
  assert.strictEqual(box.shown().length, 0);
  await meetLimit(box);
  assert.strictEqual(box.shown().length, 1);
  box.login({ id: 1 });
  assert.strictEqual(box.shown().length, 0);
  await meetLimit(box);
  assert.ok(/^You reached today's limit\. It resets at/.test(box.shown()[0].textContent));
  assert.strictEqual(box.body.children.length, 1);
});

test('a page that slept hides the banner as soon as it is visible', async () => {
  const box = bannerBox();
  await meetLimit(box);
  box.clock.now += 2 * HOUR;
  assert.strictEqual(box.shown().length, 1, 'the timer did not run yet');
  box.wake();
  assert.strictEqual(box.shown().length, 0);
});

test('no banner timer waits longer than a minute, and an unchanged text is not written again', async () => {
  const box = bannerBox(86400);
  const delays = [], st = box.ctx.setTimeout;
  box.ctx.setTimeout = (fn, ms) => { delays.push(ms); return st(fn, ms); };
  await meetLimit(box);
  const first = box.shown()[0].children[0];
  await box.advance(10 * 60000);
  assert.ok(delays.length >= 10 && Math.max(...delays) <= 60000, String(delays));
  assert.strictEqual(box.shown()[0].children[0], first);
  box.clock.now -= 40 * 24 * HOUR;
  box.wake();
  assert.strictEqual(box.shown().length, 0, 'the clock stepped back');
});

test('with the real auth.js: the first answer keeps limit and banner, a login and a logout end them', async () => {
  const me = { id: 7, displayName: 'T', role: 'user' };
  for (const start of [null, me]) {
    let session = start;
    const box = bannerBox(3600, (url) => {
      const json = (status, body) => new Response(JSON.stringify(body), { status });
      if (url === '/api/auth/me') return session ? json(200, session) : json(401, { error: 'not logged in' });
      if (url === '/api/auth/logout') { session = null; return json(200, {}); }
      return null;
    });
    box.ctx.MC_USER_MGMT = { enabled: true, apiAccess: 'enforce' };
    let configured;
    box.ctx.MeshConfigReady = new Promise((r) => { configured = r; });
    vm.runInContext(src('auth.js'), box.ctx);
    const auth = box.ctx.CSAuth;
    await meetLimit(box);
    assert.strictEqual(box.shown().length, 1);
    configured();
    await auth.ready();
    assert.strictEqual(box.named('cs-auth-changed').length, 1);
    assert.ok(box.api.limitedUntil() > 0, 'still limited');
    assert.strictEqual(/visitors/.test(box.shown()[0].textContent), !start);
    await auth.refreshMe();
    assert.ok(box.api.limitedUntil() > 0, 'still limited after a second answer');

    if (!start) {
      auth.setUser(session = me);
      assert.strictEqual(box.api.limitedUntil(), 0, 'login');
      assert.strictEqual(box.shown().length, 0);
      await meetLimit(box);
      assert.ok(box.api.limitedUntil() > 0);
    }
    await auth.logout('#/home');
    assert.strictEqual(box.api.limitedUntil(), 0, 'logout');
    assert.strictEqual(box.shown().length, 0);
  }
});

// auth.js and api-limit.js on one page; o.session is what /api/auth/me answers.
async function authBox(o) {
  const box = bannerBox(3600, (url) => (url !== '/api/auth/me' ? null : typeof o.session === 'number' ? new Response('{}', { status: o.session })
    : new Response(JSON.stringify(o.session || { error: 'not logged in' }), { status: o.session ? 200 : 401 })));
  box.ctx.MC_USER_MGMT = o.off ? undefined : { enabled: true, apiAccess: 'enforce' };
  vm.runInContext(src('auth.js'), box.ctx);
  await box.ctx.CSAuth.ready();
  box.asked = () => box.calls.filter((c) => c.url === '/api/auth/me').length;
  return box;
}

test('a login in another tab ends the limit when this tab is visible again', async () => {
  const o = { session: null }, box = await authBox(o);
  await meetLimit(box);
  o.session = { id: 7, displayName: 'T', role: 'user' };
  box.ctx.document.visibilityState = 'hidden';
  box.wake();
  await settle();
  assert.strictEqual(box.asked(), 1, 'hidden: only the page load asked');
  box.ctx.document.visibilityState = 'visible';
  box.wake();
  await settle();
  assert.strictEqual(box.asked(), 2);
  assert.strictEqual(box.ctx.CSAuth.user().id, 7);
  assert.strictEqual(box.api.limitedUntil(), 0);
  assert.strictEqual(box.shown().length, 0);
});

test('a visible tab asks who is logged in at most once per 10 seconds, and only while limited', async () => {
  const box = await authBox({ session: null });
  box.ctx.document.visibilityState = 'visible';
  box.wake();
  await settle();
  assert.strictEqual(box.asked(), 1, 'not limited');
  await meetLimit(box);
  for (let i = 0; i < 5; i++) { box.wake(); await settle(); }
  assert.strictEqual(box.asked(), 2);
  await box.advance(9999);
  box.wake();
  await settle();
  assert.strictEqual(box.asked(), 2);
  await box.advance(1);
  box.wake();
  await settle();
  assert.strictEqual(box.asked(), 3);
  assert.ok(box.api.limitedUntil() > 0, 'still nobody logged in');
  const off = await authBox({ session: null, off: true });
  off.ctx.document.visibilityState = 'visible';
  await meetLimit(off);
  off.wake();
  await settle();
  assert.strictEqual(off.asked(), 0, 'no accounts');
});

test('a server error when the tab is visible again is no logout', async () => {
  const o = { session: { id: 7, displayName: 'T', role: 'user' } }, box = await authBox(o);
  box.ctx.document.visibilityState = 'visible';
  for (const status of [500, 429]) {
    await meetLimit(box);
    o.session = status;
    await box.advance(10000);
    box.wake();
    await settle();
    assert.strictEqual(box.ctx.CSAuth.user().id, 7);
    assert.ok(box.api.limitedUntil() > 0);
  }
});

test('with the real auth.js: a login after a failed /api/auth/me ends the limit', async () => {
  const box = bannerBox(3600, (url) => { if (url === '/api/auth/me') throw new TypeError('Failed to fetch'); });
  box.ctx.MC_USER_MGMT = { enabled: true };
  vm.runInContext(src('auth.js'), box.ctx);
  await box.ctx.CSAuth.ready();
  await meetLimit(box);
  box.ctx.CSAuth.setUser({ id: 7, displayName: 'T' });
  assert.strictEqual(box.api.limitedUntil(), 0);
});

test('the cookies banner goes when a data route answers again', async () => {
  let works = false;
  const box = bannerBox(3600, () => works && ok());
  await box.api.fetch('/api/blocked');
  assert.strictEqual(box.shown()[0].textContent, COOKIES);
  works = true;
  await box.api.fetch('/api/blocked');
  assert.strictEqual(box.shown().length, 0);
});

test('a wait for a new pass is shown with its end, and the banner goes then', async () => {
  const box = bannerBox(3600, (url) => url === '/api/visitor-pass' && refusal(429, undefined, { 'Retry-After': '90' }));
  await box.api.fetch('/api/blocked');
  const d = new Date(Math.ceil((box.clock.now + 90000) / 60000) * 60000), two = (n) => String(n).padStart(2, '0');
  assert.strictEqual(box.shown()[0].textContent,
    'Too many visitors from your network right now. Data loads again from ' + two(d.getHours()) + ':' + two(d.getMinutes()) + '.');
  assert.strictEqual(box.shown()[0].attrs.role, 'status');
  await box.advance(89999);
  assert.strictEqual(box.shown().length, 1);
  await box.advance(1);
  assert.strictEqual(box.shown().length, 0);
});

test('blocked cookies are named as the cause, until a login works', async () => {
  const box = bannerBox();
  await box.api.fetch('/api/blocked');
  assert.strictEqual(box.shown()[0].textContent, COOKIES);
  box.login(null);
  assert.strictEqual(box.shown()[0].textContent, COOKIES);
  box.login({ id: 1 });
  assert.strictEqual(box.shown().length, 0);
});

test('an embed in a frame links to the page itself; embed=1 in a tab of its own does not', async () => {
  for (const [hash, want] of [
    ['#/map?embed=1&theme=dark', 'https://analyzer.test/#/map?theme=dark'],
    ['#/map?lat=51&embed=1', 'https://analyzer.test/#/map?lat=51'],
    ['#/map?embed=1', 'https://analyzer.test/#/map'],
  ]) {
    const box = bannerBox();
    box.ctx.location.hash = hash;
    box.ctx.top = {};
    await box.api.fetch('/api/blocked');
    assert.deepStrictEqual(box.links(), [['Open this page on the analyzer', want]]);
    const a = box.shown()[0].children.find((c) => c.tag === 'a');
    assert.strictEqual(a.target, '_blank');
    assert.strictEqual(a.rel, 'noopener');
    assert.ok(!/cookies/i.test(box.shown()[0].textContent));
  }
  const tab = bannerBox();
  tab.ctx.location.hash = '#/map?embed=1';
  await tab.api.fetch('/api/blocked');
  assert.strictEqual(tab.shown()[0].textContent, COOKIES);
});

test('index.html loads api-limit.js after api-base.js, before the first data request', () => {
  const html = src('index.html');
  const at = (f) => html.indexOf('<script src="' + f + '?v=__BUST__"></script>');
  assert.ok(at('api-base.js') > 0 && at('api-limit.js') > at('api-base.js') && at('roles.js') > at('api-limit.js'));
});

section('callers that keep what they read');

test('region-filter.js: a refusal keeps the saved regions, and the next call loads them', async () => {
  let refuse = true;
  const store = { 'meshcore-region-filter': '["SJC"]' };
  const box = sandbox((url) => (refuse ? refusal(429, 'daily_limit') : new Response('{"SJC":"San Jose","SFO":"SF"}')));
  Object.assign(box.ctx, {
    localStorage: { getItem: (k) => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = v; }, removeItem: (k) => { delete store[k]; } },
    document: { addEventListener() {}, removeEventListener() {} },
  });
  vm.runInContext(src('region-filter.js'), box.ctx);
  const rf = box.ctx.RegionFilter;
  assert.deepStrictEqual(Object.keys(await rf.fetchRegions()), []);
  assert.strictEqual(store['meshcore-region-filter'], '["SJC"]');
  assert.strictEqual(rf.getRegionParam(), 'SJC');
  refuse = false;
  box.authChanged({ id: 1 });
  assert.deepStrictEqual(Object.keys(await rf.fetchRegions()), ['SJC', 'SFO']);
  assert.strictEqual(rf.getRegionParam(), 'SJC');
});

test('rx-coverage.js: a refused leaderboard is an error, not an empty list', async () => {
  const box = sandbox(() => refusal(429, 'rate_limit'));
  const board = { innerHTML: '' };
  Object.assign(box.ctx, { document: { getElementById: (id) => (id === 'rxBoard' ? board : null) }, registerPage() {}, escapeHtml: String,
    console: { warn() {} } });
  vm.runInContext(src('rx-coverage.js'), box.ctx);
  await box.ctx.CSRxCoverage._test.loadBoard();
  assert.ok(/Could not load mobile observers/.test(board.innerHTML), board.innerHTML);
});

test('theme config: a failed or refused request deletes no saved override', async () => {
  const saved = JSON.stringify({ timestamps: { defaultMode: 'ago' } });
  for (const answer of [() => refusal(429, 'daily_limit'), () => { throw new TypeError('Failed to fetch'); }]) {
    const box = appBox((url) => (/config\/theme/.test(url) ? answer() : ok()), 'enforce');
    const store = { 'cs-theme-overrides': saved };
    box.ctx.localStorage = { getItem: (k) => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = v; }, removeItem: (k) => { delete store[k]; } };
    vm.runInContext(src('payload-labels.js') + '\n' + src('customize-v2.js'), box.ctx);
    box.ctx.loadThemeConfig();
    await settle();
    assert.strictEqual(box.ctx._customizerV2.initDone, true);
    assert.deepStrictEqual(box.ctx.SITE_CONFIG.timestamps.defaultMode, 'ago');
    assert.strictEqual(store['cs-theme-overrides'], saved);
  }
});

chain.then(() => {
  console.log('\n' + passed + ' passed, ' + failed + ' failed');
  process.exit(failed ? 1 : 0);
});
