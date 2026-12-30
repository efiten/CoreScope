/* The "API" tab of #/admin (public/admin-api.js), in jsdom with the real
 * admin.js, api-base.js and auth.js and a fake server. */
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');
const { JSDOM } = require('jsdom');

const PUBLIC = path.join(__dirname, '..', '..', 'public');
const src = (f) => fs.readFileSync(path.join(PUBLIC, f), 'utf8');
const ESCAPE = src('app.js').match(/function escapeHtml\(s\) \{[\s\S]*?\n\}/)[0];

let passed = 0, failed = 0;
let chain = Promise.resolve();
function test(name, fn) {
  chain = chain.then(fn).then(
    () => { passed++; console.log('  ✅ ' + name); },
    (e) => { failed++; console.log('  ❌ ' + name + ': ' + (e && e.stack || e)); });
}
function section(title) { chain = chain.then(() => console.log(title)); }
const settle = async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0)); };
const later = () => { let release; const p = new Promise((r) => { release = r; }); return [p, release]; };

const EVIL = '<img src=x onerror=1>';
const LIST = 'GET /api/admin/api-access';
const key = (o) => Object.assign({ id: 1, name: 'Weather site', url: '', purpose: 'Shows nodes.', expectedPerDay: 200, status: 'pending',
  note: '', prefix: '', hasToken: false, perDay: 0, perMinute: 0, burst: 0, liveFeed: false, createdAt: '2026-12-30T10:00:00Z', decidedAt: null,
  owner: { id: 7, displayName: 'Ann', email: 'ann@example.org' }, reviewer: null }, o);
const approved = (o) => key(Object.assign({ status: 'approved', perDay: 5000, perMinute: 60, burst: 70, hasToken: true, prefix: 'csk_AbCdEfGh',
  decidedAt: '2026-12-30T11:00:00Z', reviewer: { id: 1, displayName: 'Bob', email: 'bob@example.org' } }, o));
const answer = (o) => [200, Object.assign({ mode: 'observe', keys: [], usage: [], accounts: [], visitorDays: [], unkeyed: [],
  unkeyedOthers: { clients: 0, requests: 0, bytes: 0 } }, o)];
const twoKeys = [approved({ id: 3, name: 'Bot' }), key({ id: 2 })];

// open shows #/admin as the router does. o.routes answers '<METHOD> <path>'
// with [status, body], a function, or a promise.
async function open(o) {
  o = Object.assign({ hash: '#/admin?tab=api', mode: 'observe', routes: {} }, o);
  const dom = new JSDOM('<!doctype html><body><div id="app"></div></body>', { url: 'https://analyzer.test/' + o.hash, runScripts: 'outside-only' });
  const w = dom.window, calls = [], pages = {};
  const env = { w, calls, pages, routes: Object.assign({
    'GET /api/auth/me': [200, { id: 1, email: 'bob@example.org', displayName: 'Bob', role: 'admin', csrfToken: 'tok' }], [LIST]: answer({}),
  }, o.routes) };
  w.fetch = async (url, opts) => {
    const method = (opts && opts.method) || 'GET';
    calls.push({ call: method + ' ' + url, body: opts && opts.body ? JSON.parse(opts.body) : undefined });
    let r = env.routes[method + ' ' + url];
    if (typeof r === 'function') r = r();
    r = await (r || [404, { error: 'not found' }]);
    return { ok: r[0] < 400, status: r[0], headers: { get: () => null }, clone() { return this; }, json: async () => JSON.parse(JSON.stringify(r[1])) };
  };
  w.registerPage = (n, p) => { pages[n] = p; };
  w.MeshConfigReady = Promise.resolve();
  w.MC_USER_MGMT = { enabled: true, apiAccess: o.mode };
  w.CSAdminOverview = { mount() {}, unmount() {} };
  w.eval(ESCAPE + '\nwindow.escapeHtml = escapeHtml;');
  ['deployment.js', 'api-base.js', 'beta-ui.js', 'auth.js', 'channel-proposals.js', 'page-tabs.js', 'api-key-ui.js', 'admin-proposals.js', 'admin-api.js', 'admin.js']
    .forEach((f) => w.eval(src(f)));
  env.app = w.document.getElementById('app');
  env.$ = (sel) => w.document.querySelector(sel);
  env.count = (call) => calls.filter((c) => c.call === call).length;
  env.sent = (call) => calls.filter((c) => c.call === call).map((c) => c.body);
  // detail is what the browser counts: 0 for the keyboard, 2 for the second
  // click of a double click.
  env.click = async (sel, detail) => {
    assert(env.$(sel), 'no element ' + sel);
    env.$(sel).dispatchEvent(new w.MouseEvent('click', { bubbles: true, cancelable: true, detail: detail || 0 }));
    await settle();
  };
  env.row = (id) => env.$('li[data-key="' + id + '"]');
  env.act = (id, act, detail) => env.click('li[data-key="' + id + '"] [data-act="' + act + '"]', detail);
  env.field = (id, name) => env.row(id).querySelector('[name="' + name + '"]');
  env.msg = (id) => env.row(id).querySelector('[role="status"]');
  env.focused = () => w.document.activeElement;
  env.table = (id) => Array.from(w.document.querySelectorAll('#' + id + ' tr')).map((tr) => Array.from(tr.children).map(text));
  pages.admin.init(env.app, null);
  await settle();
  return env;
}
const text = (el) => el.textContent.replace(/\s+/g, ' ').trim();
const includes = (s, parts) => parts.forEach((p) => assert(s.includes(p), p + ' not in: ' + s));

section('tab and header');

test('the tab exists only with apiAccess on, and opens from the mail link', async () => {
  const off = await open({ mode: '' });
  assert.strictEqual(off.$('[data-tab="api"]'), null);
  assert.strictEqual(off.count(LIST), 0);
  const on = await open({});
  assert.strictEqual(on.$('[data-tab="api"]').textContent, 'API');
  assert.strictEqual(on.$('[data-tab="api"]').getAttribute('aria-current'), 'page');
  assert.strictEqual(on.count(LIST), 1);
});

test('the header shows the mode of the answer', async () => {
  const observe = await open({ routes: { [LIST]: answer({}) } });
  includes(text(observe.$('#adminApiMode')), ['observe', 'Counting only. Nothing is refused.']);
  const enforce = await open({ routes: { [LIST]: answer({ mode: 'enforce' }) } });
  includes(text(enforce.$('#adminApiMode')), ['enforce', 'Requests without access are refused.']);
  assert(!/Nothing is refused/.test(enforce.app.textContent));
});

test('empty lists say so', async () => {
  const env = await open({});
  includes(text(env.app), ['No API keys or requests yet.', 'No account used the site in the last 30 days.', 'No clients without access.', 'No visitors counted yet.']);
});

section('requests and keys');

test('pending requests come first, with owner, purpose, URL and expected requests', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: [approved({ id: 5 }), key({ id: 4, status: 'rejected' }),
    key({ id: 3, url: 'https://weather.example.org/a?b=1&c=2', expectedPerDay: 1200 }), key({ id: 2 })] }) } });
  assert.deepStrictEqual(Array.from(env.w.document.querySelectorAll('li[data-key]')).map((li) => li.getAttribute('data-key')), ['3', '2', '5', '4']);
  includes(text(env.row(3)), ['Weather site', 'Waiting for review', 'Ann', 'Shows nodes.', '1,200 requests per day']);
  const link = env.row(3).querySelector('a[href^="https://"]');
  assert.strictEqual(link.getAttribute('href'), 'https://weather.example.org/a?b=1&c=2');
  assert.strictEqual(link.rel, 'noopener noreferrer');
  assert.deepStrictEqual(Array.from(env.row(3).querySelectorAll('a')).map((a) => [a.textContent, a.getAttribute('href')])[0], ['Ann', '#/admin?tab=users&id=7']);
});

test('a key shows limits, prefix, note, who decided, and its use in 30 days', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: [approved({ id: 3, note: 'Name the source.' }), approved({ id: 2 })],
    usage: [{ keyId: 3, day: '2026-12-28', requests: 1000, bytes: 1500000, refused: 2 }, { keyId: 3, day: '2026-12-29', requests: 234, bytes: 1000000, refused: 1 },
      { keyId: 9, day: '2026-12-30', requests: 5, bytes: 5, refused: 5 }] }) } });
  includes(text(env.row(3)), ['Approved', 'csk_AbCdEfGh', '5,000 requests per day', '60 per minute', 'burst 70', 'Name the source.', 'Bob',
    '1,234 requests within the limits, plus 3 over the limits. 2.5 MB for all of them. Last request 2026-12-29 (UTC).']);
  includes(text(env.row(2)), ['Not used in the last 30 days.']);
  env.routes[LIST] = answer({ mode: 'enforce', keys: [approved({ id: 3 })], usage: [{ keyId: 3, day: '2026-12-29', requests: 1, bytes: 0, refused: 2 }] });
  await env.click('#adminApiRefresh');
  includes(text(env.row(3)), ['1 request within the limits, plus 2 refused.']);
});

test('an account that is gone is marked', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: [key({ owner: { id: 7, deleted: true } })] }) } });
  includes(text(env.row(1)), ['deleted account']);
});

test('all values are escaped, and a javascript: URL is text', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: [
    approved({ id: 2, name: EVIL + '"', purpose: EVIL, note: EVIL, url: 'javascript:alert(1)', prefix: EVIL, owner: { id: 7, displayName: EVIL } }),
    key({ id: 1, url: 'https://x.example.org/"' + EVIL })],
  usage: [{ keyId: 2, day: EVIL, requests: 1, bytes: 1, refused: 0 }],
  visitorDays: [{ day: EVIL, addresses: 1, limited: 0, refused: 0 }],
  unkeyed: [{ address: EVIL, userAgent: EVIL, requests: 1, bytes: 1 }, { address: '', userAgent: EVIL, requests: 1, bytes: 1 }] }) } });
  for (const act of ['limits', 'cancel', 'revoke']) await env.act(2, act);
  assert.strictEqual(env.app.querySelector('img'), null);
  includes(text(env.row(2)), ['javascript:alert(1)', EVIL]);
  assert.strictEqual(env.app.querySelector('a[href^="javascript"]'), null);
  assert.strictEqual(env.app.querySelectorAll('[onerror]').length, 0);
});

section('decisions');

test('approve: starts at 5000, 60, 60 without live feed, sends the body, redraws one row', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/approve': [200, approved({ id: 2, note: 'Name the source.', perDay: 800 })] } });
  const other = env.row(3).firstElementChild, tables = env.$('#adminApiClients').firstElementChild;
  await env.act(2, 'approve');
  const at = (n) => env.field(2, n);
  assert.deepStrictEqual([at('perDay').value, at('perMinute').value, at('burst').value, at('liveFeed').checked, at('note').value], ['5000', '60', '60', false, '']);
  for (const n of ['perDay', 'perMinute', 'burst', 'liveFeed', 'note']) assert(env.$('label[for="' + at(n).id + '"]'), n + ' has no label');
  includes(text(env.row(2)), ['The user gets this note by mail.']);
  assert.strictEqual(env.focused(), env.row(2).querySelector('form'));
  at('perDay').value = '800';
  at('liveFeed').checked = true;
  at('note').value = 'Name the source.';
  await env.act(2, 'approve-confirm');
  assert.deepStrictEqual(env.sent('POST /api/admin/api-keys/2/approve'), [{ perDay: 800, perMinute: 60, burst: 60, liveFeed: true, note: 'Name the source.' }]);
  assert.strictEqual(env.row(2).querySelector('form'), null);
  includes(text(env.row(2)), ['Approved', '800 requests per day']);
  assert.strictEqual(env.msg(2).textContent, 'Approved.');
  assert.strictEqual(env.focused(), env.msg(2));
  assert.strictEqual(env.row(3).firstElementChild, other, 'another row was drawn again');
  assert.strictEqual(env.$('#adminApiClients').firstElementChild, tables, 'a table was drawn again');
  assert.strictEqual(env.count(LIST), 1);
});

test('edit limits starts at the current values and note', async () => {
  const now = approved({ id: 3, name: 'Bot', perDay: 900, perMinute: 1, burst: 5, liveFeed: true, note: 'Old "note"\nline 2' });
  const env = await open({ routes: { [LIST]: answer({ keys: [now], usage: [{ keyId: 3, day: '2026-12-29', requests: 7, bytes: 1, refused: 0 }] }),
    'PUT /api/admin/api-keys/3': [200, Object.assign({}, now, { burst: 9 })] } });
  await env.act(3, 'limits');
  env.field(3, 'burst').value = '9';
  await env.act(3, 'limits-confirm');
  assert.deepStrictEqual(env.sent('PUT /api/admin/api-keys/3'), [{ perDay: 900, perMinute: 1, burst: 9, liveFeed: true, note: 'Old "note"\nline 2' }]);
  includes(text(env.row(3)), ['burst 9', '7 requests', 'Limits saved.']);
});

test('reject and revoke ask first, in the row, with a note', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/reject': [200, key({ id: 2, status: 'rejected', note: 'Too much.' })],
    'POST /api/admin/api-keys/3/revoke': [200, approved({ id: 3, status: 'revoked', hasToken: false })] } });
  for (const [id, act, status, note] of [[2, 'reject', 'Rejected', 'Too much.'], [3, 'revoke', 'Revoked', '']]) {
    const call = 'POST /api/admin/api-keys/' + id + '/' + act;
    await env.act(id, act);
    assert.strictEqual(env.count(call), 0);
    await env.act(id, 'cancel');
    assert.strictEqual(env.row(id).querySelector('form'), null);
    assert.strictEqual(env.focused().getAttribute('data-act'), act);
    await env.act(id, act);
    env.field(id, 'note').value = note;
    await env.act(id, act + '-confirm');
    assert.deepStrictEqual(env.sent(call), [{ note }]);
    includes(text(env.row(id)), [status]);
    assert.strictEqual(env.row(id).querySelector('[data-act]'), null, 'an ended key has no actions');
    assert.strictEqual(env.focused(), env.msg(id));
  }
});

test('row buttons name their key', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }) } });
  const names = (id) => Array.from(env.row(id).querySelectorAll('button')).map((b) => b.getAttribute('aria-label'));
  assert.deepStrictEqual(names(2), ['Approve: Weather site', 'Reject: Weather site']);
  assert.deepStrictEqual(names(3), ['Edit limits: Bot', 'Revoke: Bot']);
  await env.act(3, 'revoke');
  assert.deepStrictEqual(names(3), ['Revoke: Bot', 'Cancel: Bot']);
  const form = env.row(3).querySelector('form');
  includes(env.$('#' + form.getAttribute('aria-labelledby')).textContent, ['Revoke "Bot"?', 'stops working at once']);
});

test('limits must be whole numbers of at least 1', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }) } });
  await env.act(2, 'approve');
  for (const [name, v] of [['perDay', ''], ['perMinute', '0'], ['burst', '1.5']]) {
    const was = env.field(2, name).value;
    env.field(2, name).value = v;
    await env.act(2, 'approve-confirm');
    assert(/whole number/.test(env.msg(2).textContent), name);
    assert.strictEqual(env.focused(), env.field(2, name));
    env.field(2, name).value = was;
  }
  assert.strictEqual(env.count('POST /api/admin/api-keys/2/approve'), 0);
});

test('an error of the server or the network keeps the form', async () => {
  const call = 'POST /api/admin/api-keys/2/approve';
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), [call]: [400, { error: 'note must be at most 500 characters' }] } });
  await env.act(2, 'approve');
  env.field(2, 'perDay').value = '7';
  await env.act(2, 'approve-confirm');
  assert.strictEqual(env.msg(2).textContent, 'note must be at most 500 characters');
  assert.strictEqual(env.focused(), env.msg(2));
  env.routes[call] = () => { throw new Error('offline'); };
  await env.act(2, 'approve-confirm');
  assert(/Network error/.test(env.msg(2).textContent));
  assert.strictEqual(env.field(2, 'perDay').value, '7');
  assert.strictEqual(env.count(LIST), 1);
});

test('409 because another admin was first: the text of the server and the fresh row', async () => {
  const error = "not possible in the API key's current state";
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/reject': [409, { error }] } });
  const other = env.row(3).firstElementChild;
  await env.act(2, 'reject');
  env.routes[LIST] = answer({ keys: [approved({ id: 3, name: 'Renamed' }), approved({ id: 2, perDay: 42 })] });
  await env.act(2, 'reject-confirm');
  includes(text(env.row(2)), ['Approved', '42 requests per day', error]);
  assert.strictEqual(env.row(2).querySelector('form'), null);
  assert.strictEqual(env.focused(), env.msg(2));
  assert.strictEqual(env.row(3).firstElementChild, other);
});

test('409 while the request is still open keeps the form', async () => {
  const error = 'this user has the maximum number of active API keys; revoke one first';
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/approve': [409, { error }] } });
  await env.act(2, 'approve');
  env.field(2, 'note').value = 'Typed text';
  await env.act(2, 'approve-confirm');
  assert.strictEqual(env.msg(2).textContent, error);
  assert.strictEqual(env.field(2, 'note').value, 'Typed text');
});

test('a key that its owner deleted meanwhile leaves the list', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: [key({ id: 2 })] }), 'POST /api/admin/api-keys/2/reject': [404, { error: 'API key not found' }] } });
  await env.act(2, 'reject');
  env.routes[LIST] = answer({});
  await env.act(2, 'reject-confirm');
  assert.strictEqual(env.row(2), null);
  assert.strictEqual(env.$('#adminApiMsg').textContent, 'API key not found');
  assert.strictEqual(env.focused(), env.$('#adminApiMsg'));
  includes(text(env.$('#adminApiKeys')), ['No API keys or requests yet.']);
});

test('a double click or two fast taps do not decide; the keyboard and a later click do', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }) } });
  for (const [id, act, call] of [[2, 'approve', 'POST /api/admin/api-keys/2/approve'], [3, 'revoke', 'POST /api/admin/api-keys/3/revoke']]) {
    env.routes[call] = [500, { error: 'internal error' }];
    await env.act(id, act, 1);
    await env.act(id, act + '-confirm', 2);
    await env.act(id, act + '-confirm', 1);
    assert.strictEqual(env.count(call), 0, act);
    await new Promise((r) => setTimeout(r, 520));
    await env.act(id, act + '-confirm', 1);
    assert.strictEqual(env.count(call), 1, act);
    await env.act(id, act + '-confirm');
    assert.strictEqual(env.count(call), 2, act + ', keyboard');
  }
});

test('a second click while the request runs sends nothing; an answer after leaving is dropped', async () => {
  const [p, release] = later();
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/reject': p } });
  await env.act(2, 'reject');
  await env.act(2, 'reject-confirm');
  await env.act(2, 'reject-confirm');
  await env.act(2, 'cancel');
  assert.strictEqual(env.count('POST /api/admin/api-keys/2/reject'), 1);
  assert(env.row(2).querySelector('form'));
  env.pages.admin.destroy();
  env.app.innerHTML = 'NEXT PAGE';
  release([200, key({ id: 2, status: 'rejected' })]);
  await settle();
  assert.strictEqual(env.app.innerHTML, 'NEXT PAGE');
});

section('accounts, clients and visitors');

test('accounts: link, requests, refused, MB and last request, in the order of the server', async () => {
  const accounts = [{ account: { id: 7, displayName: 'Ann', email: 'ann@example.org' }, requests: 12000, refused: 3, bytes: 2500000, lastDay: '2026-12-30' },
    { account: { id: 8, displayName: EVIL }, requests: 1, refused: 0, bytes: 0, lastDay: EVIL }];
  const env = await open({ routes: { [LIST]: answer({ accounts }) } });
  assert.deepStrictEqual(env.table('adminApiAccounts'), [['Ann', '12,000', '3', '2.5', '2026-12-30'], [EVIL, '1', '0', '0.0', EVIL]]);
  assert.strictEqual(env.$('#adminApiAccounts a').getAttribute('href'), '#/admin?tab=users&id=7');
  assert.strictEqual(env.app.querySelector('img'), null);
  const heads = () => Array.from(env.$('#adminApiAccounts').closest('table').querySelectorAll('th[scope="col"]')).map(text);
  assert.deepStrictEqual(heads(), ['Account', 'Requests', 'Over the limits', 'MB', 'Last request (UTC)']);
  includes(text(env.$('#adminApiAccounts').closest('section')), ['The 20 accounts with the most requests', 'repeats by itself']);
  env.routes[LIST] = answer({ mode: 'enforce', accounts });
  await env.click('#adminApiRefresh');
  assert.strictEqual(heads()[2], 'Refused');
});

const client = (n, requests) => ({ address: '192.0.2.' + n, userAgent: 'curl/8', requests, bytes: requests * 1000 });

test('clients without access: sorted by requests, sums last and not as clients', async () => {
  const env = await open({ routes: { [LIST]: answer({ unkeyed: [
    { address: '', userAgent: 'other', requests: 99999, bytes: 1000000 }, client(1, 900), { address: '2001:db8::7', userAgent: '', requests: 7200, bytes: 7260000 },
    { address: '', userAgent: 'expired visitor pass', requests: 50, bytes: 10 }, { address: '', userAgent: '', requests: 3, bytes: 0 }], unkeyedOthers: { clients: 1234, requests: 4100, bytes: 820000 } }) } });
  assert.deepStrictEqual(env.table('adminApiClients'), [
    ['2001:db8::7', 'none', '7,200', '7.3'], ['192.0.2.1', 'curl/8', '900', '0.9'], ['unknown', 'none', '3', '0.0'],
    ['more clients, above the daily maximum of the list', '99,999', '1.0'], ['expired visitor pass', '50', '0.0'],
    ['1,234 clients with fewer requests', '4,100', '0.8']]);
  includes(text(env.app), ['without a valid visitor pass, login or key']);
  assert.strictEqual(env.$('#adminApiClients td[colspan="2"] code'), null);
  assert.deepStrictEqual(Array.from(env.$('#adminApiClients').closest('table').querySelectorAll('th[scope="col"]')).map(text), ['Address', 'User agent', 'Requests', 'MB']);
});

test('the other user agents of one address read as such, among the clients', async () => {
  const env = await open({ routes: { [LIST]: answer({ unkeyed: [client(1, 5), { address: '192.0.2.2', userAgent: 'other user agents', requests: 600, bytes: 0 }] }) } });
  assert.deepStrictEqual(env.table('adminApiClients'), [['192.0.2.2', 'more user agents, above the daily maximum of this address', '600', '0.0'], ['192.0.2.1', 'curl/8', '5', '0.0']]);
});

test('one client with fewer requests; no such line when every client is listed', async () => {
  const one = await open({ routes: { [LIST]: answer({ unkeyed: [client(1, 5)], unkeyedOthers: { clients: 1, requests: 1, bytes: 0 } }) } });
  assert.strictEqual(one.table('adminApiClients')[1][0], '1 client with fewer requests');
  const none = await open({ routes: { [LIST]: answer({ unkeyed: [client(1, 5)] }) } });
  assert.strictEqual(none.table('adminApiClients').length, 1);
});

test('visitors: addresses, limited and refused per UTC day, newest first', async () => {
  const env = await open({ routes: { [LIST]: answer({ visitorDays: [{ day: '2026-12-29', addresses: 1400, limited: 2, refused: 31 }, { day: '2026-12-30', addresses: 12, limited: 0, refused: 0 }] }) } });
  assert.deepStrictEqual(env.table('adminApiVisitors'), [['2026-12-30', '12', '0', '0'], ['2026-12-29', '1,400', '2', '31']]);
  assert.deepStrictEqual(Array.from(env.$('#adminApiVisitors').closest('table').querySelectorAll('th[scope="col"]')).map(text),
    ['Day (UTC)', 'Addresses', 'Reached the limit', 'Refused']);
});

section('refresh');

test('Refresh reloads the answer; a failure keeps what is shown', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: [key({ id: 2 })] }) } });
  env.routes[LIST] = answer({ mode: 'enforce', keys: twoKeys, unkeyed: [client(1, 5)] });
  await env.click('#adminApiRefresh');
  assert(env.row(3));
  includes(text(env.$('#adminApiMode')), ['enforce']);
  assert.strictEqual(env.table('adminApiClients')[0][0], '192.0.2.1');
  assert.strictEqual(env.focused(), env.$('#adminApiMsg'));
  env.routes[LIST] = [500, { error: 'internal error' }];
  await env.click('#adminApiRefresh');
  assert.strictEqual(env.$('#adminApiMsg').textContent, 'internal error');
  assert(env.row(3));
});

test('a first load that fails shows the error and no empty lists', async () => {
  const env = await open({ routes: { [LIST]: [500, { error: 'internal error' }] } });
  assert.strictEqual(env.$('#adminApiMsg').textContent, 'internal error');
  assert(!/No API keys/.test(env.app.textContent));
  env.routes[LIST] = answer({});
  await env.click('#adminApiRefresh');
  assert(/No API keys/.test(env.app.textContent));
});

test('Refresh keeps a form that is being filled in, unless the key was decided', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }) } });
  await env.act(2, 'approve');
  env.field(2, 'note').value = 'Typed text';
  await env.click('#adminApiRefresh');
  assert.strictEqual(env.field(2, 'note').value, 'Typed text');
  env.routes[LIST] = answer({ keys: [key({ id: 2, status: 'rejected' })] });
  await env.click('#adminApiRefresh');
  assert.strictEqual(env.row(2).querySelector('form'), null);
  includes(text(env.row(2)), ['Rejected']);
});

test('a refresh that was asked before a decision does not undo it', async () => {
  const [p, release] = later();
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/reject': [200, key({ id: 2, status: 'rejected' })] } });
  env.routes[LIST] = p;
  await env.click('#adminApiRefresh');
  await env.click('#adminApiRefresh');
  assert.strictEqual(env.count(LIST), 2, 'one request at a time');
  await env.act(2, 'reject');
  await env.act(2, 'reject-confirm');
  release(answer({ keys: twoKeys }));
  await settle();
  includes(text(env.row(2)), ['Rejected']);
});

test('a refresh while a decision runs keeps the form; a refusal then shows the fresh row', async () => {
  const [p, release] = later();
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/approve': p } });
  await env.act(2, 'approve');
  await env.act(2, 'approve-confirm');
  env.routes[LIST] = answer({ keys: [key({ id: 2, status: 'rejected' })] });
  await env.click('#adminApiRefresh');
  assert(env.row(2).querySelector('form'));
  release([409, { error: 'too late' }]);
  await settle();
  assert.strictEqual(env.row(2).querySelector('form'), null);
  includes(text(env.row(2)), ['Rejected', 'too late']);
});

test('Refresh tells an open Edit limits form that the limits or note were changed', async () => {
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }) } });
  const changed = () => text(env.row(3).querySelector('.admin-api-changed'));
  await env.act(3, 'limits');
  env.field(3, 'burst').value = '9';
  await env.click('#adminApiRefresh');
  assert.strictEqual(changed(), '');
  for (const o of [{ perDay: 6000 }, { perMinute: 61 }, { burst: 71 }, { liveFeed: true }, { note: 'New' }]) {
    env.routes[LIST] = answer({ keys: [approved(Object.assign({ id: 3, name: 'Bot' }, o))] });
    await env.click('#adminApiRefresh');
    assert(/changed in the meantime/.test(changed()), JSON.stringify(o));
    assert.strictEqual(env.field(3, 'burst').value, '9');
  }
  env.routes[LIST] = answer({ keys: twoKeys });
  await env.click('#adminApiRefresh');
  assert.strictEqual(changed(), '');
});

test('a result does not take the focus from another form', async () => {
  const [p, release] = later(), [q, releaseList] = later();
  const env = await open({ routes: { [LIST]: answer({ keys: twoKeys }), 'POST /api/admin/api-keys/2/reject': p } });
  await env.act(2, 'reject');
  await env.act(2, 'reject-confirm');
  await env.act(3, 'limits');
  const note = env.field(3, 'note');
  note.focus();
  release([200, key({ id: 2, status: 'rejected' })]);
  await settle();
  assert.strictEqual(env.msg(2).textContent, 'Rejected.');
  assert.strictEqual(env.focused(), note);
  env.routes[LIST] = q;
  await env.click('#adminApiRefresh');
  note.focus();
  releaseList(answer({ keys: twoKeys }));
  await settle();
  assert.strictEqual(env.$('#adminApiMsg').textContent, 'Refreshed.');
  assert.strictEqual(env.focused(), note);
});

section('files');

test('index.html loads the files with a cache buster, before admin.js', () => {
  const html = src('index.html');
  const at = ['api-key-ui.js', 'admin-proposals.js', 'admin-api.js', 'admin.js'].map((f) => html.indexOf('<script src="' + f + '?v=__BUST__"'));
  assert(at[0] > 0 && at.every((n, i) => !i || at[i - 1] < n), String(at));
});

chain.then(() => {
  console.log('\n' + passed + ' passed, ' + failed + ' failed');
  process.exit(failed ? 1 : 0);
});
