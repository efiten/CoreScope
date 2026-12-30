/* The terms page (public/api-terms.js) and the user's own API keys on the
 * account page (public/api-keys.js, public/account.js), in jsdom with the
 * real api-base.js and auth.js and a fake server. */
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

const EVIL = '<img src=x onerror=1>';
const TOKEN = 'csk_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789';
const ME = { id: 7, email: 'ann@example.org', displayName: 'Ann', role: 'user', csrfToken: 'tok' };
const TERMS = { text: 'Name the source.\nDo not share <b>keys</b>.', hash: 'hash-1' };
const key = (o) => Object.assign({ id: 1, name: 'Weather site', url: '', purpose: 'Shows nodes.', expectedPerDay: 200, status: 'pending',
  note: '', prefix: '', hasToken: false, perDay: 0, perMinute: 0, burst: 0, liveFeed: false,
  createdAt: '2026-12-30T10:00:00Z', decidedAt: null, usage: [] }, o);
const approved = (o) => key(Object.assign({ status: 'approved', perDay: 5000, perMinute: 60, burst: 70, decidedAt: '2026-12-30T11:00:00Z' }, o));

// load builds a page. o.routes answers '<METHOD> <path>' with [status, body],
// a function of the request body, or a promise.
function load(o) {
  o = Object.assign({ hash: '#/account?tab=api', mode: 'enforce', user: ME, routes: {} }, o);
  const dom = new JSDOM('<!doctype html><body><div id="app"></div></body>', { url: 'https://analyzer.test/' + o.hash, runScripts: 'outside-only' });
  const w = dom.window, calls = [], copied = [], pages = {};
  const env = { w, calls, copied, pages, routes: Object.assign({
    'GET /api/auth/me': () => (o.user ? [200, o.user] : [401, {}]),
    'GET /api/terms': [200, TERMS],
    'GET /api/account/api-keys': [200, { keys: [] }],
  }, o.routes), copyWorks: true };
  w.fetch = async (url, opts) => {
    const method = (opts && opts.method) || 'GET';
    const body = opts && opts.body ? JSON.parse(opts.body) : undefined;
    calls.push({ call: method + ' ' + url, body });
    let r = env.routes[method + ' ' + url];
    if (typeof r === 'function') r = r(body);
    r = await (r || [404, { error: 'not found' }]);
    return { ok: r[0] < 400, status: r[0], headers: { get: () => null }, clone() { return this; },
      json: () => (r[0] === 204 ? Promise.reject(new Error('no body')) : Promise.resolve(JSON.parse(JSON.stringify(r[1])))) };
  };
  w.registerPage = (n, p) => { pages[n] = p; };
  w.viewGeneration = () => 0;
  w.MeshConfigReady = Promise.resolve();
  w.MC_USER_MGMT = o.mgmt === undefined ? { enabled: true, apiAccess: o.mode } : o.mgmt;
  w.copyToClipboard = (text, ok, fail) => { copied.push(text); (env.copyWorks ? ok : fail)(); };
  if (o.deployment) w.eval('window.CS_DEPLOYMENT = ' + JSON.stringify(o.deployment));
  else w.eval(src('deployment.js'));
  w.eval(ESCAPE + '\nwindow.escapeHtml = escapeHtml;');
  ['api-base.js', 'beta-ui.js', 'auth.js', 'channel-proposals.js', 'page-tabs.js', 'api-terms.js', 'api-key-ui.js', 'api-keys.js', 'account.js'].forEach((f) => w.eval(src(f)));
  env.app = w.document.getElementById('app');
  env.$ = (sel) => w.document.querySelector(sel);
  env.count = (call) => calls.filter((c) => c.call === call).length;
  // detail is what the browser counts: 0 for the keyboard, 2 for the second
  // click of a double click.
  env.click = async (sel, detail) => {
    const el = env.$(sel);
    assert(el, 'no element ' + sel);
    el.dispatchEvent(new w.MouseEvent('click', { bubbles: true, cancelable: true, detail: detail || 0 }));
    await settle();
  };
  env.act = (id, act, detail) => env.click('li[data-key="' + id + '"] [data-key-act="' + act + '"]', detail);
  env.submit = async () => {
    env.$('#apiKeyForm').dispatchEvent(new w.Event('submit', { bubbles: true, cancelable: true }));
    await settle();
  };
  env.fill = (o2) => {
    const v = Object.assign({ name: 'My tool', url: 'https://tool.example.org', purpose: 'Counts nodes.\nOnce an hour.', expected: '24', accept: true }, o2);
    env.$('#apiKeyName').value = v.name;
    env.$('#apiKeyUrl').value = v.url;
    env.$('#apiKeyPurpose').value = v.purpose;
    env.$('#apiKeyExpected').value = v.expected;
    env.$('#apiKeyAccept').checked = v.accept;
  };
  return env;
}
// openAccount shows the account page as the router does.
async function openAccount(o) {
  const env = load(o);
  env.pages.account.init(env.app, null);
  await settle();
  return env;
}
async function openTerms(o) {
  const env = load(Object.assign({ hash: '#/api-terms', user: null }, o));
  env.pages['api-terms'].init(env.app, null);
  await settle();
  return env;
}
const text = (el) => el.textContent.replace(/\s+/g, ' ').trim();

section('terms page');

test('shows the text escaped with its line breaks, three steps and an example', async () => {
  const env = await openTerms();
  const box = env.$('.api-terms-text');
  assert.strictEqual(box.textContent, TERMS.text);
  assert.strictEqual(box.querySelector('b'), null);
  assert(/\.api-terms-text \{[^}]*white-space: pre-wrap/.test(src('account.css')), 'line breaks are not kept');
  assert.strictEqual(env.app.querySelectorAll('ol > li').length, 3);
  assert(env.$('pre').textContent.includes('curl -H "Authorization: Bearer csk_..." "https://analyzer.test/api/nodes?limit=50"'), env.$('pre').textContent);
  assert(env.$('a[href="#/account?tab=api"]'));
  assert(!/not required yet/.test(env.app.textContent));
});

test('observe: keys are not required yet', async () => {
  const env = await openTerms({ mode: 'observe' });
  assert(/API keys are not required yet/.test(env.app.textContent));
});

test('off: not enabled, and nothing is fetched', async () => {
  for (const mgmt of [null, { enabled: true, apiAccess: '' }]) {
    const env = await openTerms({ mgmt });
    assert(/not enabled/.test(env.app.textContent));
    assert.strictEqual(env.count('GET /api/terms'), 0);
  }
});

test('an anonymous static build points to the classic site', async () => {
  const env = await openTerms({ mgmt: null, deployment: { apiBase: 'https://api.test', auth: false, classicUrl: 'https://classic.test' } });
  assert.strictEqual(env.$('a.cs-classic-link').href, 'https://classic.test/#/api-terms');
});

test('terms that do not load show an error', async () => {
  const env = await openTerms({ routes: { 'GET /api/terms': [500, { error: 'internal error' }] } });
  assert(/internal error/.test(env.$('[role="status"]').textContent));
});

test('leaving before the terms arrive writes nothing', async () => {
  let release;
  const env = load({ hash: '#/api-terms', user: null, routes: { 'GET /api/terms': new Promise((r) => { release = r; }) } });
  env.pages['api-terms'].init(env.app, null);
  await settle();
  env.w.viewGeneration = () => 1;
  env.app.innerHTML = 'NEXT PAGE';
  release([200, TERMS]);
  await settle();
  assert.strictEqual(env.app.innerHTML, 'NEXT PAGE');
});

section('account tab');

test('the tab exists only with apiAccess on, and opens from the mail link', async () => {
  const off = await openAccount({ mode: '' });
  assert.strictEqual(off.$('[data-tab="api"]'), null);
  assert.strictEqual(off.count('GET /api/account/api-keys'), 0);
  const on = await openAccount({});
  assert.strictEqual(on.$('#accTab-api').hidden, false);
  assert.strictEqual(on.$('[data-tab="api"]').textContent, 'API keys');
  assert(on.$('#accTab-api a[href="#/api-terms"]'));
});

test('another tab loads no keys; opening the tab loads them once', async () => {
  const env = await openAccount({ hash: '#/account' });
  assert.strictEqual(env.count('GET /api/account/api-keys'), 0);
  await env.click('#accTabLink-api');
  assert.strictEqual(env.w.location.hash, '#/account?tab=api');
  assert.strictEqual(env.count('GET /api/account/api-keys'), 1);
  await env.click('#accTabLink-profile');
  await env.click('#accTabLink-api');
  assert.strictEqual(env.count('GET /api/account/api-keys'), 1);
});

test('the mail link leads to the tab after a login', async () => {
  const env = await openAccount({ user: null, routes: { 'POST /api/auth/login': [200, ME] } });
  assert.strictEqual(env.w.location.hash, '#/account/login?tab=api');
  env.pages.account.init(env.app, 'login');
  await settle();
  env.$('#loginForm').dispatchEvent(new env.w.Event('submit', { bubbles: true, cancelable: true }));
  await settle();
  assert.strictEqual(env.w.location.hash, '#/account?tab=api');
  // Any other text in the address does not end up in the next one.
  const other = await openAccount({ hash: '#/account?tab=%22x', user: null });
  assert.strictEqual(other.w.location.hash, '#/account/login?tab=profile');
});

section('key list');

test('shows status, note, limits, prefix and usage; texts are escaped', async () => {
  const env = await openAccount({ routes: { 'GET /api/account/api-keys': [200, { keys: [
    approved({ id: 3, name: EVIL, purpose: EVIL, note: 'Name the source.\n' + EVIL, url: 'https://x.test/?' + EVIL, hasToken: true, prefix: 'csk_AbCdEfGh',
      usage: [{ day: '2026-12-30', requests: 1200, bytes: 48000, refused: 3 }] }),
    key({ id: 2 }), key({ id: 1, status: 'rejected', note: 'Too many requests.' })] }] } });
  assert.strictEqual(env.app.querySelector('img'), null);
  const row = text(env.$('li[data-key="3"]'));
  for (const s of [EVIL, 'Approved', 'Name the source.', '5,000 requests per day', '60 per minute', 'burst 70', 'csk_AbCdEfGh', '2026-12-30', '1,200', '48 kB']) {
    assert(row.includes(s), s + ' not in: ' + row);
  }
  assert(text(env.$('li[data-key="2"]')).includes('Waiting for review'));
  assert(text(env.$('li[data-key="1"]')).includes('Too many requests.'));
});

test('Create key only for approved without a token, Replace key only with one', async () => {
  const env = await openAccount({ routes: { 'GET /api/account/api-keys': [200, { keys: [approved({ id: 4 }), approved({ id: 3, hasToken: true, prefix: 'csk_AbCdEfGh' }),
    key({ id: 2 }), key({ id: 1, status: 'revoked' })] }] } });
  const acts = (id) => Array.from(env.$('li[data-key="' + id + '"]').querySelectorAll('[data-key-act]')).map((b) => b.textContent);
  assert.deepStrictEqual(acts(4), ['Create key', 'Delete']);
  assert.deepStrictEqual(acts(3), ['Replace key', 'Delete']);
  assert.deepStrictEqual(acts(2), ['Delete']);
  assert.deepStrictEqual(acts(1), ['Delete']);
});

test('no keys', async () => {
  const env = await openAccount({});
  assert(/no API keys yet/.test(env.$('#apiKeyList').textContent));
  assert.strictEqual(env.$('#apiKeysRetry').hidden, true);
});

const LIST = 'GET /api/account/api-keys';

test('a failed list can be loaded again, with the button and by showing the tab', async () => {
  const env = await openAccount({ routes: { [LIST]: [500, { error: 'internal error' }], 'POST /api/account/api-keys': [201, key({ id: 9 })], 'DELETE /api/account/api-keys/9': [204] } });
  assert.strictEqual(env.$('#apiKeysMsg').textContent, 'internal error');
  assert.strictEqual(env.$('#apiKeysRetry').hidden, false);
  assert.strictEqual(env.$('#apiKeyList').textContent, '');
  // Whether there are more keys is not known, so no empty text.
  env.fill();
  await env.submit();
  await env.act(9, 'delete');
  await env.act(9, 'delete-confirm');
  assert.strictEqual(env.$('#apiKeyList').textContent, '');
  await env.click('#apiKeysRetry');
  assert.strictEqual(env.count(LIST), 2);
  assert.strictEqual(env.$('#apiKeysMsg').textContent, 'internal error');
  assert.strictEqual(env.w.document.activeElement, env.$('#apiKeysMsg'));
  env.routes[LIST] = [200, { keys: [key({ id: 1 })] }];
  env.$('#apiKeyName').value = 'Half filled in';
  await env.click('#accTabLink-profile');
  await env.click('#accTabLink-api');
  assert(env.$('li[data-key="1"]'));
  assert.strictEqual(env.$('#apiKeysRetry').hidden, true);
  assert.strictEqual(env.$('#apiKeysMsg').textContent, '');
  assert.strictEqual(env.$('#apiKeyName').value, 'Half filled in');
  await env.click('#accTabLink-profile');
  await env.click('#accTabLink-api');
  assert.strictEqual(env.count(LIST), 3, 'a loaded list is not loaded again');
});

test('a slow first list keeps a request made meanwhile, without doubles or deleted keys', async () => {
  let release, post;
  const env = await openAccount({ routes: { [LIST]: new Promise((r) => { release = r; }), 'POST /api/account/api-keys': [201, key({ id: 5, name: 'New' })],
    'DELETE /api/account/api-keys/6': [204] } });
  env.fill();
  await env.submit();
  const row = env.$('li[data-key="5"]');
  env.routes['POST /api/account/api-keys'] = [201, key({ id: 6 })];
  env.fill();
  await env.submit();
  await env.act(6, 'delete');
  await env.act(6, 'delete-confirm');
  // This request is stored before the list is read, its answer comes after it.
  env.routes['POST /api/account/api-keys'] = new Promise((r) => { post = r; });
  env.fill();
  await env.submit();
  release([200, { keys: [key({ id: 7 }), key({ id: 6 }), key({ id: 1 })] }]);
  await settle();
  post([201, key({ id: 7 })]);
  await settle();
  const ids = Array.from(env.w.document.querySelectorAll('li[data-key]')).map((li) => li.getAttribute('data-key'));
  assert.deepStrictEqual(ids, ['5', '7', '1']);
  assert.strictEqual(env.$('li[data-key="5"]'), row);
});

test('row buttons and confirm texts have names for screen readers', async () => {
  const env = await openAccount({ routes: { [LIST]: [200, { keys: [approved({ id: 3, name: 'My "tool"' }), approved({ id: 2, name: 'Bot', hasToken: true })] }],
    'POST /api/account/api-keys/3/token': [200, { token: TOKEN, key: approved({ id: 3, name: 'My "tool"', hasToken: true }) }] } });
  const name = (id, act) => env.$('li[data-key="' + id + '"] [data-key-act="' + act + '"]').getAttribute('aria-label');
  assert.strictEqual(name(3, 'create'), 'Create key for My "tool"');
  assert.strictEqual(name(3, 'delete'), 'Delete My "tool"');
  assert.strictEqual(name(2, 'replace'), 'Replace key for Bot');
  const texts = (el, attr) => env.w.document.getElementById(el.getAttribute(attr)).textContent;
  await env.act(2, 'delete');
  assert.strictEqual(texts(env.$('li[data-key="2"] [role="group"]'), 'aria-labelledby'), 'Delete "Bot"? The current key stops working at once.');
  await env.act(3, 'create');
  assert(texts(env.$('.api-key-new'), 'aria-describedby').includes('You will not see this key again.'));
});

section('the token');

const twoKeys = { 'GET /api/account/api-keys': [200, { keys: [approved({ id: 3 }), approved({ id: 2, name: 'Other', hasToken: true, prefix: 'csk_OldOldOl' })] }],
  'POST /api/account/api-keys/3/token': [200, { token: TOKEN, key: approved({ id: 3, hasToken: true, prefix: 'csk_AbCdEfGh', usage: undefined }) }],
  'POST /api/account/api-keys/2/token': [200, { token: TOKEN, key: approved({ id: 2, name: 'Other', hasToken: true, prefix: 'csk_AbCdEfGh', usage: undefined }) }] };

test('is shown once with a copy button, and only its row changes', async () => {
  const env = await openAccount({ routes: twoKeys });
  const logged = [];
  ['log', 'info', 'warn', 'error'].forEach((k) => { env.w.console[k] = (...a) => logged.push(a.join(' ')); });
  const other = env.$('li[data-key="2"]').firstElementChild;
  await env.act(3, 'create');
  const row = env.$('li[data-key="3"]');
  assert.strictEqual(row.querySelector('.api-key-token').textContent, TOKEN);
  assert(row.textContent.includes('You will not see this key again.'));
  assert(row.querySelector('[data-key-act="replace"]'));
  assert.strictEqual(env.w.document.activeElement, row.querySelector('.api-key-new'));
  assert.strictEqual(env.$('li[data-key="2"]').firstElementChild, other, 'another row was drawn again');
  assert.strictEqual(env.count('GET /api/account/api-keys'), 1);
  await env.act(3, 'copy');
  assert.deepStrictEqual(env.copied, [TOKEN]);
  assert.strictEqual(env.$('#apiKeysMsg').textContent, 'Copied.');
  env.copyWorks = false;
  await env.act(3, 'copy');
  assert(/Select the key/.test(env.$('#apiKeysMsg').textContent));
  // Another action in the row keeps the token on screen.
  await env.act(3, 'delete');
  await env.act(3, 'cancel');
  assert.strictEqual(env.$('li[data-key="3"] .api-key-token').textContent, TOKEN);
  assert.strictEqual(env.w.localStorage.length + env.w.sessionStorage.length, 0);
  assert(!env.w.location.href.includes('csk_'));
  assert(!logged.join('\n').includes(TOKEN));
  // Leaving the page.
  const section_ = env.$('#apiKeysSection');
  env.pages.account.destroy();
  assert(!section_.innerHTML.includes(TOKEN));
  assert(!env.w.document.documentElement.outerHTML.includes(TOKEN));
  env.pages.account.init(env.app, null);
  await settle();
  assert(!env.w.document.documentElement.outerHTML.includes(TOKEN));
});

test('an answer after unmount is dropped', async () => {
  let release;
  const env = await openAccount({ routes: Object.assign({}, twoKeys, { 'POST /api/account/api-keys/3/token': new Promise((r) => { release = r; }) }) });
  await env.act(3, 'create');
  env.w.CSApiKeys.unmount();
  release(twoKeys['POST /api/account/api-keys/3/token']);
  await settle();
  assert(!env.w.document.documentElement.outerHTML.includes(TOKEN));
});

test('Replace key asks first, in the row', async () => {
  const env = await openAccount({ routes: twoKeys });
  await env.act(2, 'replace');
  assert.strictEqual(env.count('POST /api/account/api-keys/2/token'), 0);
  const ask = env.$('li[data-key="2"] [role="group"]');
  assert(/stops working/.test(ask.textContent));
  assert.strictEqual(env.w.document.activeElement, ask);
  await env.act(2, 'cancel');
  assert.strictEqual(env.$('li[data-key="2"] [role="group"]'), null);
  assert.strictEqual(env.w.document.activeElement.getAttribute('data-key-act'), 'replace');
  await env.act(2, 'replace');
  await env.act(2, 'replace-confirm');
  assert.strictEqual(env.count('POST /api/account/api-keys/2/token'), 1);
  assert.strictEqual(env.$('li[data-key="2"] .api-key-token').textContent, TOKEN);
});

test('a second click while the request runs sends nothing', async () => {
  let release;
  const env = await openAccount({ routes: Object.assign({}, twoKeys, { 'POST /api/account/api-keys/3/token': new Promise((r) => { release = r; }) }) });
  await env.act(3, 'create');
  await env.act(3, 'create');
  assert.strictEqual(env.count('POST /api/account/api-keys/3/token'), 1);
  release([409, { error: "not possible in the API key's current state" }]);
  await settle();
  assert.strictEqual(env.$('#apiKeysMsg').textContent, "not possible in the API key's current state");
  assert.strictEqual(env.w.document.activeElement, env.$('#apiKeysMsg'));
  await env.act(3, 'create');
  assert.strictEqual(env.count('POST /api/account/api-keys/3/token'), 2, 'usable again after an error');
});

test('a double click or two fast taps do not confirm; the keyboard and a later click do', async () => {
  const env = await openAccount({ routes: Object.assign({}, twoKeys, { 'DELETE /api/account/api-keys/3': [204] }) });
  for (const [id, act, call] of [[2, 'replace', 'POST /api/account/api-keys/2/token'], [3, 'delete', 'DELETE /api/account/api-keys/3']]) {
    await env.act(id, act, 1);
    await env.act(id, act + '-confirm', 2);
    await env.act(id, act + '-confirm', 1);
    assert.strictEqual(env.count(call), 0, act);
    await new Promise((r) => setTimeout(r, 520));
    await env.act(id, act + '-confirm', 2);
    assert.strictEqual(env.count(call), 0, act + ', slow double click');
    await env.act(id, act + '-confirm', 1);
    assert.strictEqual(env.count(call), 1, act);
  }
  await env.act(2, 'replace');
  await env.act(2, 'replace-confirm');
  assert.strictEqual(env.count('POST /api/account/api-keys/2/token'), 2, 'keyboard');
});

test('Delete asks first and removes only its row', async () => {
  const env = await openAccount({ routes: Object.assign({}, twoKeys, { 'DELETE /api/account/api-keys/3': [204], 'DELETE /api/account/api-keys/2': [404, { error: 'API key not found' }] }) });
  const other = env.$('li[data-key="2"]');
  await env.act(3, 'delete');
  assert.strictEqual(env.count('DELETE /api/account/api-keys/3'), 0);
  await env.act(3, 'delete-confirm');
  assert.strictEqual(env.$('li[data-key="3"]'), null);
  assert.strictEqual(env.$('li[data-key="2"]'), other);
  assert.strictEqual(env.$('#apiKeysMsg').textContent, 'Deleted.');
  assert.strictEqual(env.w.document.activeElement, env.$('#apiKeysMsg'));
  await env.act(2, 'delete');
  await env.act(2, 'delete-confirm');
  assert(env.$('li[data-key="2"]'), 'a refused delete keeps the row');
  assert.strictEqual(env.$('#apiKeysMsg').textContent, 'API key not found');
});

test('deleting the last key shows the empty text', async () => {
  const env = await openAccount({ routes: { 'GET /api/account/api-keys': [200, { keys: [key({ id: 1 })] }], 'DELETE /api/account/api-keys/1': [204] } });
  await env.act(1, 'delete');
  await env.act(1, 'delete-confirm');
  assert(/no API keys yet/.test(env.$('#apiKeyList').textContent));
});

section('request form');

const POST = 'POST /api/account/api-keys';

test('labels, limits of the server, and the terms with a link', async () => {
  const env = await openAccount({});
  for (const [id, max] of [['apiKeyName', '80'], ['apiKeyUrl', '300'], ['apiKeyPurpose', '1000']]) {
    assert.strictEqual(env.$('#' + id).getAttribute('maxlength'), max, id);
  }
  ['apiKeyName', 'apiKeyUrl', 'apiKeyPurpose', 'apiKeyExpected', 'apiKeyAccept'].forEach((id) => assert(env.$('label[for="' + id + '"]'), id));
  assert.strictEqual(env.$('#apiKeyTerms').textContent, TERMS.text);
  assert.strictEqual(env.$('#apiKeyTerms').tabIndex, 0, 'the terms cannot be scrolled with the keyboard');
  assert.strictEqual(env.$('#apiKeyFormMsg').getAttribute('role'), 'status');
});

test('does not send without the terms box ticked, or with a wrong number', async () => {
  const env = await openAccount({});
  env.fill({ accept: false });
  await env.submit();
  assert(/Accept the terms/.test(env.$('#apiKeyFormMsg').textContent));
  assert.strictEqual(env.w.document.activeElement, env.$('#apiKeyAccept'));
  for (const expected of ['', '0', '1.5', '10000001']) {
    env.fill({ expected });
    await env.submit();
    assert(/whole number/.test(env.$('#apiKeyFormMsg').textContent), expected);
    assert.strictEqual(env.w.document.activeElement, env.$('#apiKeyExpected'));
  }
  env.fill({ url: 'javascript:alert(1)' });
  await env.submit();
  assert(/https:\/\//.test(env.$('#apiKeyFormMsg').textContent));
  assert.strictEqual(env.count(POST), 0);
});

test('sends the hash of the shown terms, adds one row and clears the form', async () => {
  const env = await openAccount({ routes: { 'GET /api/account/api-keys': [200, { keys: [key({ id: 1 })] }], [POST]: [201, key({ id: 2, name: 'My tool', usage: undefined })] } });
  const old = env.$('li[data-key="1"]');
  env.fill({ url: '' });
  await env.submit();
  assert.deepStrictEqual(env.calls.filter((c) => c.call === POST)[0].body, { name: 'My tool', url: '', purpose: 'Counts nodes.\nOnce an hour.',
    expectedPerDay: 24, acceptTerms: true, termsHash: 'hash-1' });
  assert.deepStrictEqual(Array.from(env.w.document.querySelectorAll('li[data-key]')).map((li) => li.getAttribute('data-key')), ['2', '1']);
  assert.strictEqual(env.$('li[data-key="1"]'), old);
  assert.strictEqual(env.$('#apiKeyName').value, '');
  assert.strictEqual(env.$('#apiKeyAccept').checked, false);
  assert(/Request sent/.test(env.$('#apiKeyFormMsg').textContent));
  assert.strictEqual(env.w.document.activeElement, env.$('#apiKeyFormMsg'));
});

test('the first request replaces the empty text', async () => {
  const env = await openAccount({ routes: { [POST]: [201, key({ id: 2 })] } });
  env.fill();
  await env.submit();
  assert.strictEqual(env.$('#apiKeyList').children.length, 1);
});

test('changed terms: loads them again, clears the box, shows the text of the server', async () => {
  const env = await openAccount({ routes: { [POST]: [409, { error: 'the terms have changed; read the terms again and accept them', code: 'terms_changed' }] } });
  env.fill();
  env.routes['GET /api/terms'] = [200, { text: 'New terms.', hash: 'hash-2' }];
  await env.submit();
  assert.strictEqual(env.$('#apiKeyFormMsg').textContent, 'the terms have changed; read the terms again and accept them');
  assert.strictEqual(env.$('#apiKeyTerms').textContent, 'New terms.');
  assert.strictEqual(env.$('#apiKeyAccept').checked, false);
  assert.strictEqual(env.$('#apiKeyName').value, 'My tool');
  env.$('#apiKeyAccept').checked = true;
  await env.submit();
  assert.strictEqual(env.calls.filter((c) => c.call === POST)[1].body.termsHash, 'hash-2');
});

test('another 409 shows the text of the server and keeps the values', async () => {
  const error = 'you have too many open requests; wait for a decision or delete one';
  const env = await openAccount({ routes: { [POST]: [409, { error }] } });
  env.fill();
  await env.submit();
  assert.strictEqual(env.$('#apiKeyFormMsg').textContent, error);
  assert.strictEqual(env.w.document.activeElement, env.$('#apiKeyFormMsg'));
  assert.strictEqual(env.$('#apiKeyPurpose').value, 'Counts nodes.\nOnce an hour.');
  assert.strictEqual(env.$('#apiKeyAccept').checked, true);
  assert.strictEqual(env.count('GET /api/terms'), 1);
  assert.strictEqual(env.$('#apiKeyForm button[type="submit"]').disabled, false);
});

test('the terms can only be accepted when shown, and a tick stays while the text is the same', async () => {
  let release;
  const env = await openAccount({ routes: { 'GET /api/terms': new Promise((r) => { release = r; }), [LIST]: [500, {}] } });
  assert.strictEqual(env.$('#apiKeyAccept').disabled, true);
  release([200, TERMS]);
  await settle();
  assert.strictEqual(env.$('#apiKeyAccept').disabled, false);
  env.$('#apiKeyAccept').checked = true;
  await env.click('#accTabLink-profile');
  await env.click('#accTabLink-api');
  await env.click('#apiKeysRetry');
  assert.strictEqual(env.$('#apiKeyAccept').checked, true);
});

test('terms that failed load again when the tab is shown', async () => {
  const env = await openAccount({ routes: { 'GET /api/terms': [500, {}] } });
  assert.strictEqual(env.$('#apiKeyAccept').disabled, true);
  env.routes['GET /api/terms'] = [200, TERMS];
  await env.click('#accTabLink-profile');
  await env.click('#accTabLink-api');
  assert.strictEqual(env.$('#apiKeyTerms').textContent, TERMS.text);
  assert.strictEqual(env.$('#apiKeyAccept').disabled, false);
});

test('terms that did not load are loaded by the next send, and nothing is accepted unseen', async () => {
  const env = await openAccount({ routes: { 'GET /api/terms': [500, { error: 'internal error' }] } });
  assert(/could not be loaded/.test(env.$('#apiKeyTerms').textContent));
  env.fill();
  env.routes['GET /api/terms'] = [200, TERMS];
  await env.submit();
  assert.strictEqual(env.count(POST), 0);
  assert.strictEqual(env.$('#apiKeyTerms').textContent, TERMS.text);
  assert.strictEqual(env.$('#apiKeyAccept').checked, false);
  assert(/Read the terms/.test(env.$('#apiKeyFormMsg').textContent));
});

section('links and files');

test('index.html loads the files with a cache buster, before account.js', () => {
  const html = src('index.html');
  const at = ['api-terms.js', 'api-key-ui.js', 'api-keys.js', 'account.js'].map((f) => html.indexOf('<script src="' + f + '?v=__BUST__"'));
  assert(at[0] > 0 && at.every((n, i) => !i || at[i - 1] < n), String(at));
});

// Runs roles.js with a config and returns the links it adds to the top nav.
async function navLinks(cfg, hash) {
  const dom = new JSDOM('<!doctype html><body><div class="nav-links"><a class="nav-link" data-route="analytics" href="#/analytics"></a>' +
    '<a class="nav-link" data-route="audio-lab" href="#/audio-lab"></a></div></body>', { url: 'https://analyzer.test/#/api-terms', runScripts: 'outside-only' });
  const w = dom.window;
  let resized = 0;
  w.addEventListener('resize', () => resized++);
  w.fetch = () => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(cfg) });
  if (hash) w.location.hash = hash;
  ['deployment.js', 'api-base.js', 'roles.js'].forEach((f) => w.eval(src(f)));
  await w.MeshConfigReady;
  return { routes: Array.from(w.document.querySelectorAll('.nav-link')).map((a) => a.getAttribute('data-route')), resized,
    active: (w.document.querySelector('.nav-link.active') || { getAttribute() {} }).getAttribute('data-route') };
}

test('the top nav has the link only with apiAccess on', async () => {
  const on = await navLinks({ userManagement: { enabled: true, apiAccess: 'observe' }, clientRxCoverage: true });
  assert.deepStrictEqual(on.routes, ['analytics', 'rx-coverage', 'audio-lab', 'api-terms']);
  assert.strictEqual(on.active, 'api-terms');
  assert.strictEqual(on.resized, 2);
  const off = await navLinks({ userManagement: { enabled: true }, clientRxCoverage: true }, '#/rx-coverage');
  assert.deepStrictEqual(off.routes, ['analytics', 'rx-coverage', 'audio-lab']);
  assert.strictEqual(off.active, undefined, 'apiAccess off changed the Coverage link');
});

// The real nav of index.html with roles.js and app.js at 1024 px, where every
// link without high priority goes into More.
async function moreMenu(cfg) {
  const nav = src('index.html').match(/<nav class="top-nav"[\s\S]*?<\/nav>/)[0];
  const dom = new JSDOM('<!doctype html><body>' + nav + '<main id="app"></main></body>',
    { url: 'https://analyzer.test/#/home', runScripts: 'outside-only', pretendToBeVisual: true });
  const w = dom.window;
  await new Promise((r) => setTimeout(r, 0));
  w.matchMedia = () => ({ matches: false, addEventListener() {}, addListener() {} });
  w.WebSocket = class { close() {} };
  w.console.error = w.console.warn = () => {};
  w.fetch = async (url) => ({ ok: true, status: 200, headers: { get: () => null }, json: async () => (/config\/client/.test(url) ? cfg : {}) });
  ['deployment.js', 'api-base.js', 'roles.js', 'app.js'].forEach((f) => w.eval(src(f)));
  w.document.dispatchEvent(new w.Event('DOMContentLoaded', { bubbles: true }));
  await w.MeshConfigReady;
  await new Promise((r) => setTimeout(r, 60));
  const more = Array.from(w.document.querySelectorAll('#navMoreMenu .nav-link')).map((a) => a.getAttribute('data-route'));
  w.close();
  return more;
}

test('app.js: the API link moves into More; with apiAccess off More is as before', async () => {
  const usual = ['channels', 'tools', 'observers', 'analytics', 'scope-audit', 'perf', 'audio-lab'];
  assert.deepStrictEqual(await moreMenu({ clientRxCoverage: true, userManagement: { enabled: true } }), usual);
  assert.deepStrictEqual(await moreMenu({ userManagement: { enabled: true, apiAccess: 'enforce' } }), usual.concat('api-terms'));
});

chain.then(() => {
  console.log('\n' + passed + ' passed, ' + failed + ' failed');
  process.exit(failed ? 1 : 0);
});
