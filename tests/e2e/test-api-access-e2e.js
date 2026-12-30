/**
 * E2E: API access (docs/specs/2026-12-30-api-access-design.md).
 *   BASE_URL  an e2etest server (fake mailer) with a fresh users.db and apiAccess in "enforce"
 *
 * Local run: build and migrate as described in test-user-management-e2e.js, then start
 *   # config.json: port 13583, userManagement {enabled: true, dbPath "users.db", adminEmails ["admin@example.org"],
 *   #   publicBaseUrl "http://localhost:13583", trustedProxies ["127.0.0.1", "::1"],
 *   #   mail {provider "fake", fromEmail "noreply@example.org"}},
 *   #   apiAccess {mode "enforce", termsFile "terms.txt", visitor {perDay 60}}
 *   (cd "$CFGDIR" && corescope-server-e2e -config-dir . -port 13583 -db "$TMP/on.db" -public <repo>/public) &
 *   BASE_URL=http://localhost:13583 node tests/e2e/test-api-access-e2e.js
 *
 * trustedProxies lets every browser context be a visitor with an address of its own through
 * X-Forwarded-For. Playwright's Chromium does not send that header with a WebSocket and Chrome
 * does, so a socket counts toward the limit of its visitor only in Chrome.
 */
'use strict';
const http = require('http');
const { chromium, request } = require('playwright');
const { PW, assert, authReady, registerAndActivate, axeClean, until } = require('./lib/accounts');
const { installTileStub } = require('./lib/map-harness');
const BASE = process.env.BASE_URL || 'http://localhost:13583';
const PER_DAY = 60; // apiAccess.visitor.perDay of the server
const KEY_NAME = 'Example dashboard';

let passed = 0, failed = 0;
async function step(name, fn) {
  try { await fn(); passed++; console.log('  ✓ ' + name); }
  catch (e) { failed++; console.error('  ✗ ' + name + ': ' + e.message); }
}
const QUIET_MS = 1000;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Routes the server neither checks nor counts, as far as the site uses them.
const OPEN = /^\/api\/(healthz|health|config\/client|terms|visitor-pass|account|(auth|account|admin)\/.*)$/;
// minuteOnly of cmd/server/api_access_limits.go, as far as these pages use them.
const MINUTE_ONLY = ['/api/stats', '/api/packets/timestamps', '/api/observers', '/api/observers/clock-skew',
  '/api/observers/metrics/summary', '/api/mqtt/status'];

// watch records what a page asks for and what goes wrong. Two failures are
// normal for a visitor: /api/auth/me answers 401 without a login, and
// /api/nodes/reported answers 404 without clientRxCoverage.
function watch(page) {
  const w = { data: [], passes: 0, sockets: [], problems: [] };
  const pathOf = (url) => { try { return new URL(url).pathname; } catch (_) { return ''; } };
  const expected = (url, status) => (status === 401 && pathOf(url) === '/api/auth/me') ||
    (status === 404 && pathOf(url) === '/api/nodes/reported');
  const inFlight = new Set();
  let changed = Date.now();
  const ended = (r) => { inFlight.delete(r); changed = Date.now(); };
  page.on('requestfailed', ended);
  page.on('request', (r) => {
    inFlight.add(r);
    changed = Date.now();
    const p = pathOf(r.url());
    if (p === '/api/visitor-pass') w.passes++;
    if (p.startsWith('/api/') && !OPEN.test(p)) w.data.push(p);
  });
  page.on('websocket', (s) => w.sockets.push(s));
  page.on('response', (r) => {
    ended(r.request());
    if (r.status() >= 400 && !expected(r.url(), r.status())) w.problems.push(r.status() + ' ' + pathOf(r.url()));
  });
  page.on('console', (m) => {
    if (m.type() !== 'error') return;
    const status = Number((/status of (\d+)/.exec(m.text()) || [])[1]);
    if (!expected(m.location().url, status)) w.problems.push('console: ' + m.text());
  });
  page.on('pageerror', (e) => w.problems.push('pageerror: ' + e.message));
  // settled resolves when no request has been open for QUIET_MS. A request ends
  // with its answer: one whose body the page does not read never finishes. Playwright's
  // networkidle is no use here: after a hash change it holds at once.
  w.settled = async () => {
    const start = Date.now();
    while (inFlight.size || Date.now() - Math.max(start, changed) < QUIET_MS) {
      if (Date.now() - start > 20000) throw new Error('still open after 20 s: ' + [...inFlight].map((r) => pathOf(r.url())).join(', '));
      await sleep(50);
    }
  };
  w.counted = () => w.data.filter((p) => !MINUTE_ONLY.includes(p)).length;
  return w;
}

// The five pages of a visit, each with what shows that its data is there.
const PAGES = [
  ['home', '.home-chooser'],
  ['nodes', '#nodesBody tr[data-key]'],
  // The fixture's packets can be older than the default window of 15 minutes.
  ['packets?timeWindow=0', '#pktBody tr[data-hash]'],
  ['map', '#leaflet-map .leaflet-marker-pane > *, #leaflet-map .leaflet-overlay-pane path'],
  ['live', '.live-page .leaflet-overlay-pane path, .live-page .leaflet-marker-pane > *'],
];

// socketOpen: the page's shared socket (app.js) is connected.
const socketOpen = (page) => page.waitForFunction(() => !!ws && ws.readyState === WebSocket.OPEN, null, { timeout: 15000 });

// upgrade asks for the live feed the way a script does, and resolves to the
// status and, for a refusal, its code.
function upgrade(headers) {
  return new Promise((resolve, reject) => {
    const req = http.get(BASE + '/ws', { headers: Object.assign({ Connection: 'Upgrade', Upgrade: 'websocket',
      'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': 'dGhlIHNhbXBsZSBub25jZQ==' }, headers) });
    req.on('upgrade', (res, socket) => { socket.destroy(); resolve({ status: res.statusCode }); });
    req.on('response', (res) => {
      let body = '';
      res.on('data', (d) => { body += d; });
      res.on('end', () => {
        let code = null;
        try { code = JSON.parse(body).code; } catch (_) { /* not a refusal of the gate */ }
        resolve({ status: res.statusCode, code });
      });
    });
    req.on('error', reject);
  });
}

async function login(page, email) {
  await page.waitForSelector('#loginForm');
  await page.fill('#loginEmail', email);
  await page.fill('#loginPassword', PW);
  await page.click('#loginForm button[type="submit"]');
  await page.waitForSelector('#profileForm');
}

(async () => {
  const browser = await chromium.launch({
    headless: true,
    executablePath: process.env.CHROMIUM_PATH || undefined,
    args: ['--no-sandbox', '--disable-gpu', '--disable-dev-shm-usage'],
  });
  console.log(`\n=== API access E2E against ${BASE} ===`);

  // open starts a visitor with an address (and cookies) of its own.
  async function open(address) {
    const ctx = await browser.newContext({ extraHTTPHeaders: { 'X-Forwarded-For': address }, serviceWorkers: 'block' });
    const page = await ctx.newPage();
    page.setDefaultTimeout(10000);
    await installTileStub(page);
    return { ctx, page, seen: watch(page) };
  }

  const visitor = await open('203.0.113.10');
  await step('first visit: five pages load their data without an error or a 401', async () => {
    const { page, ctx, seen } = visitor;
    for (const [route, shows] of PAGES) {
      const before = seen.counted();
      await page.goto(BASE + '/#/' + route, { waitUntil: 'domcontentloaded' });
      await page.waitForSelector(shows, { state: 'attached' });
      await seen.settled();
      console.log('    ' + route + ': ' + (seen.counted() - before) + ' counted requests');
      assert(seen.problems.length === 0, route + ': ' + seen.problems.join(' | '));
    }
    await socketOpen(page);
    await seen.settled();
    assert(seen.problems.length === 0, 'after the last page: ' + seen.problems.join(' | '));
    const mode = await page.evaluate(() => window.MC_USER_MGMT && window.MC_USER_MGMT.apiAccess);
    assert(mode === 'enforce', 'the server is not in mode enforce: ' + mode);
    const pass = (await ctx.cookies()).find((c) => c.name === 'cs_visitor');
    assert(pass && pass.httpOnly && pass.sameSite === 'Lax', 'pass cookie: ' + JSON.stringify(pass));
    assert(seen.passes === 0, 'the page asked for a pass although it came with the page');
  });

  // The pass is HttpOnly, so only the cookie store can change it.
  async function breakPass(ctx) {
    const pass = (await ctx.cookies()).find((c) => c.name === 'cs_visitor');
    await ctx.addCookies([Object.assign({}, pass, { value: 'invalid' })]);
  }
  const passOf = async (ctx) => (await ctx.cookies()).find((c) => c.name === 'cs_visitor').value;

  await step('open tab: with an invalid pass the next page asks for one new pass and loads', async () => {
    const { page, ctx, seen } = visitor;
    const passes = seen.passes;
    await breakPass(ctx);
    // Not visited yet, so nothing comes from memory. It sends several requests at once.
    await page.evaluate(() => { location.hash = '#/observers'; });
    await page.waitForSelector('#obsTable tbody tr');
    await seen.settled();
    assert(seen.passes === passes + 1, 'requests for a pass: ' + (seen.passes - passes));
    assert(await passOf(ctx) !== 'invalid', 'the pass was not replaced');
  });

  await step('open tab: a closed socket gets a new pass by itself, reconnects and receives frames', async () => {
    const { page, ctx, seen } = visitor;
    await page.evaluate(() => { location.hash = '#/home'; }); // it does not poll; the visitor stays here
    await page.waitForSelector('.home-chooser');
    await seen.settled();
    await socketOpen(page);
    // A data request would renew the pass too, so none gets through (app.js polls the stats on every page).
    const dataRoutes = (url) => url.origin === BASE && url.pathname.startsWith('/api/') && url.pathname !== '/api/visitor-pass';
    const block = (route) => route.abort();
    const sockets = seen.sockets.length, passes = seen.passes;
    await page.route(dataRoutes, block);
    try {
      await breakPass(ctx);
      await page.evaluate(() => { ws.close(); });
      await page.waitForFunction(() => !ws || ws.readyState !== WebSocket.OPEN);
      await socketOpen(page);
    } finally {
      await page.unroute(dataRoutes, block);
    }
    assert(seen.passes === passes + 1, 'requests for a pass: ' + (seen.passes - passes));
    assert(await passOf(ctx) !== 'invalid', 'the pass was not replaced');
    const socket = seen.sockets[seen.sockets.length - 1];
    assert(seen.sockets.length > sockets && !socket.isClosed(), 'no new socket');
    // The server writes a heartbeat every 30 s.
    await socket.waitForEvent('framereceived', { timeout: 40000 });
  });

  await step('without cookies or a key: 401 on the data and on the live feed', async () => {
    const bare = await request.newContext({ extraHTTPHeaders: { 'X-Forwarded-For': '203.0.113.11' } });
    const r = await bare.get(BASE + '/api/packets');
    assert(r.status() === 401 && (await r.json()).code === 'api_key_required', '/api/packets: ' + r.status());
    await bare.dispose();
    const feed = await upgrade({});
    assert(feed.status === 401 && feed.code === 'api_key_required', '/ws: ' + JSON.stringify(feed));
  });

  const admin = await open('203.0.113.12');
  const user = await open('203.0.113.13');
  await step('an admin and a user register', async () => {
    await registerAndActivate(admin.page, BASE, 'admin@example.org', 'Example Admin');
    await registerAndActivate(user.page, BASE, 'user@example.org', 'Example User');
  });

  await step('a refused request is not shown as "no data" and a default view that did not come is not kept', async () => {
    const { page, ctx, seen } = await open('203.0.113.17');
    const refused = ['/api/config/map', '/api/packets', '/api/nodes/clock-skew'];
    await ctx.route((url) => url.origin === BASE && (refused.includes(url.pathname) || (url.pathname === '/api/nodes' && url.searchParams.has('search'))),
      (route) => route.fulfill({ status: 429, contentType: 'application/json', headers: { 'Retry-After': '1' }, body: '{"error":"too many requests","code":"rate_limit"}' }));
    for (const [route, pane, key] of [['map', '#leaflet-map', 'map-view'], ['live', '#liveMap', 'live-map-view']]) {
      const asked = page.waitForResponse((r) => r.url().endsWith('/api/config/map'));
      await page.goto(BASE + '/#/' + route, { waitUntil: 'domcontentloaded' });
      assert((await asked).status() === 429, route + ': the default view was not refused');
      await page.waitForSelector(pane + ' .leaflet-control-zoom-in');
      await seen.settled();
      await page.locator(pane + ' .leaflet-control-zoom-in').evaluate((b) => b.click());
      await sleep(1500);
      const kept = await page.evaluate((k) => localStorage.getItem(k), key);
      assert(kept === null, route + ' kept ' + kept);
    }
    await page.goto(BASE + '/#/home');
    await page.evaluate(() => document.getElementById('searchToggle').click());
    await page.fill('#searchInput', 'zzzz-not-there');
    await page.waitForFunction(() => /Search error|No results/.test(document.getElementById('searchResults').textContent));
    assert(/Search error/.test(await page.textContent('#searchResults')), 'search: ' + await page.textContent('#searchResults'));
    await page.goto(BASE + '/#/analytics?tab=clock-health');
    await page.waitForFunction(() => /clock health data|clock skew data|No nodes/i.test(document.getElementById('analyticsContent')?.textContent || ''));
    assert(/Failed to load clock health data/.test(await page.textContent('#analyticsContent')), 'clock health: ' + (await page.textContent('#analyticsContent')).slice(0, 200));
    await ctx.close();
  });

  const limited = await open('203.0.113.14');
  await step('limit: one banner, no data requests for 20 seconds, and a login loads the page again', async () => {
    const { page, ctx, seen } = limited;
    await page.goto(BASE + '/#/home', { waitUntil: 'domcontentloaded' });
    await authReady(page);
    await socketOpen(page);
    await seen.settled();
    // The day is a UTC day: a run that crosses 00:00 UTC here fails.
    let used = seen.counted(), refusal = null;
    while (!refusal && used <= PER_DAY) {
      const r = await ctx.request.get(BASE + '/api/config/regions');
      if (r.ok()) { used++; continue; }
      refusal = { status: r.status(), code: (await r.json()).code, wait: Number(r.headers()['retry-after']) };
    }
    assert(refusal && refusal.status === 429 && refusal.code === 'daily_limit' && refusal.wait > 0, JSON.stringify(refusal));
    assert(used === PER_DAY || used + seen.sockets.length === PER_DAY,
      'refused after ' + used + ' requests and ' + seen.sockets.length + ' sockets');

    await page.evaluate(() => { location.hash = '#/packets'; });
    const banner = page.locator('.api-limit-banner');
    await banner.waitFor();
    assert(/^You reached today's limit for visitors\. Log in or create a free account to continue\./.test(await banner.textContent()),
      'banner: ' + await banner.textContent());
    await seen.settled();
    await axeClean(page, '.api-limit-banner');
    const data = seen.data.length, sockets = seen.sockets.length;
    await page.evaluate(() => { ws.close(); }); // the page must not connect again either
    await page.evaluate(() => { location.hash = '#/nodes'; });
    await sleep(20000);
    assert(seen.data.length === data, 'requests while limited: ' + seen.data.slice(data).join(', '));
    assert(seen.sockets.length === sockets, 'a new socket while limited');
    assert(await banner.count() === 1 && await banner.isVisible(), 'not one visible banner');

    // An open dialog is in front of the banner.
    await page.evaluate(() => { location.hash = '#/channels'; });
    for (const [width, height] of [[1280, 800], [390, 844]]) {
      await page.setViewportSize({ width, height });
      const front = () => banner.evaluate((b) => {
        const r = b.getBoundingClientRect(), el = document.elementFromPoint(r.left + r.width / 2, r.top + 4);
        return b.contains(el) ? 'banner' : el.closest('.modal-overlay') ? 'dialog' : el.className;
      });
      assert(await front() === 'banner', 'without a dialog at ' + width + ' px: ' + await front());
      await page.locator('#chAddChannelBtn').click();
      await page.waitForSelector('#chAddChannelModal:not(.hidden)');
      assert(await front() === 'dialog', 'with the dialog at ' + width + ' px: ' + await front());
      await page.locator('#chAddChannelModal .ch-modal-close').click();
      await page.waitForSelector('#chAddChannelModal', { state: 'hidden' });
    }
    await page.setViewportSize({ width: 1280, height: 800 });

    await banner.locator('a', { hasText: 'Log in' }).click();
    await login(page, 'user@example.org');
    await banner.waitFor({ state: 'hidden' });
    await page.goto(BASE + '/#/nodes');
    await page.waitForSelector('#nodesBody tr[data-key]');
    await socketOpen(page);
  });

  let token = null;
  // The key as a tool on another machine uses it: no cookies.
  async function useKey() {
    assert(token, 'no key from the earlier step');
    const tool = await request.newContext({ extraHTTPHeaders: { 'X-Forwarded-For': '203.0.113.15', Authorization: 'Bearer ' + token } });
    const r = await tool.get(BASE + '/api/packets?limit=1');
    const out = { status: r.status(), body: await r.json() };
    await tool.dispose();
    return out;
  }
  const keyRow = (page) => page.locator('li[data-key]', { hasText: KEY_NAME });

  await step('key: a user requests one and an admin approves it', async () => {
    const { page } = user;
    await page.goto(BASE + '/#/account?tab=api');
    await page.waitForSelector('#apiKeyAccept:not([disabled])');
    assert((await page.textContent('#apiKeyTerms')).trim().length > 0, 'no terms shown');
    await page.fill('#apiKeyName', KEY_NAME);
    await page.fill('#apiKeyUrl', 'https://dashboard.example.org');
    await page.fill('#apiKeyPurpose', 'A public dashboard with the packets of the last hour.');
    await page.fill('#apiKeyExpected', '2000');
    await page.check('#apiKeyAccept');
    await page.click('#apiKeyForm button[type="submit"]');
    await keyRow(page).waitFor();
    assert(await keyRow(page).locator('[data-key-act="create"]').count() === 0, 'a key can be created before the approval');

    await admin.page.goto(BASE + '/#/admin?tab=api');
    await keyRow(admin.page).locator('[data-act="approve"]').click();
    // By keyboard: the confirm button ignores a click in its first half second (api-key-ui.js).
    await keyRow(admin.page).locator('[data-act="approve-confirm"]').press('Enter');
    await keyRow(admin.page).locator('.account-msg', { hasText: 'Approved.' }).waitFor();
  });

  await step('key: the user creates it, sees it once, and it works without cookies', async () => {
    const { page } = user;
    await page.reload();
    await keyRow(page).locator('[data-key-act="create"]').click();
    token = (await keyRow(page).locator('.api-key-token').textContent()).trim();
    assert(/^csk_/.test(token), 'not an API key');
    const r = await useKey();
    assert(r.status === 200 && r.body.packets.length === 1, '/api/packets with the key: ' + r.status);
    const feed = await upgrade({ Authorization: 'Bearer ' + token });
    assert(feed.status === 403 && feed.code === 'live_feed_not_allowed', '/ws with the key: ' + JSON.stringify(feed));
    await page.reload();
    await keyRow(page).locator('[data-key-act="replace"]').waitFor();
    assert(await page.locator('.api-key-token').count() === 0, 'the key is shown again');
  });

  for (const [width, height] of [[1280, 800], [390, 844]]) {
    await step('axe at ' + width + ' px: terms page, API keys tab and admin tab, dark and light, no sideways scroll', async () => {
      const views = [[visitor, '/#/api-terms', '#apiTermsText:not(:empty)'], [user, '/#/account?tab=api', '#apiKeyAccept:not([disabled])'],
        [admin, '/#/admin?tab=api', '#adminApiVisitors tr']];
      for (const [{ page, seen }, route, shows] of views) {
        await page.setViewportSize({ width, height });
        await page.goto(BASE + route);
        await page.waitForSelector(shows);
        await seen.settled();
        await page.mouse.move(0, 0);
        for (const theme of ['dark', 'light']) {
          await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme);
          await axeClean(page, '#app');
        }
        const over = await page.evaluate(() => {
          const app = document.getElementById('app');
          return Math.max(document.documentElement.scrollWidth - innerWidth, app.scrollWidth - app.clientWidth);
        });
        assert(over <= 0, route + ' is ' + over + ' px too wide');
      }
    });
  }

  await step('key: the admin revokes it and the next request gets 401', async () => {
    await keyRow(admin.page).locator('[data-act="revoke"]').click();
    await keyRow(admin.page).locator('[data-act="revoke-confirm"]').press('Enter');
    await keyRow(admin.page).locator('.account-msg', { hasText: 'Revoked.' }).waitFor();
    const r = await useKey();
    assert(r.status === 401 && r.body.code === 'api_key_invalid', '/api/packets: ' + r.status + ' ' + r.body.code);
  });

  await step('cookies blocked: one banner says so and the page does not keep asking for a pass', async () => {
    const { page, ctx, seen } = await open('203.0.113.16');
    // The two answers that set the pass come through without their cookie.
    await ctx.route((url) => url.origin === BASE && (url.pathname === '/' || url.pathname === '/api/visitor-pass'), async (route) => {
      const req = route.request();
      const res = await fetch(req.url(), { method: req.method(), headers: { Accept: req.headers().accept, Origin: BASE, 'X-Forwarded-For': '203.0.113.16' } });
      const body = Buffer.from(await res.arrayBuffer());
      await route.fulfill({ status: res.status, contentType: res.headers.get('content-type') || undefined, body });
    });
    await page.goto(BASE + '/#/nodes', { waitUntil: 'domcontentloaded' });
    const banner = page.locator('.api-limit-banner');
    await banner.waitFor();
    assert(/^This site needs cookies to load data\./.test(await banner.textContent()), 'banner: ' + await banner.textContent());
    assert((await ctx.cookies()).length === 0, 'the test did not block the pass');
    await seen.settled();
    const passes = seen.passes, data = seen.data.length;
    assert(passes >= 1 && passes <= 2, 'requests for a pass: ' + passes);
    // app.js asks for the stats every 15 s; by then the packets page has settled.
    const stats = page.waitForResponse((r) => r.url().endsWith('/api/stats'), { timeout: 25000 });
    await page.evaluate(() => { location.hash = '#/packets'; });
    assert((await stats).status() === 401, 'the stats were not refused');
    await seen.settled();
    assert(seen.passes === passes, (seen.passes - passes) + ' more requests for a pass');
    assert(seen.data.length - data <= 15, (seen.data.length - data) + ' data requests for one page');
    assert(await banner.count() === 1, 'more than one banner');
    await ctx.close();
  });

  await browser.close();
  console.log('\n' + passed + '/' + (passed + failed) + ' tests passed');
  process.exit(failed > 0 ? 1 : 0);
})();
