/* A refused request (public/api-base.js, cmd/server/api_access.go) is no data:
 * it must not be shown as "there is nothing", drop what a page shows, or be
 * kept. The real files, each in a vm sandbox with a fake fetch. The map, the
 * live page, the search and the Clock Health tab: tests/e2e/test-api-access-e2e.js. */
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const { loadApiBase } = require('./api-base-sandbox');

const src = (f) => fs.readFileSync(path.join(__dirname, '..', '..', 'public', f), 'utf8');
let passed = 0, failed = 0;
let chain = Promise.resolve();
function test(name, fn) {
  chain = chain.then(fn).then(
    () => { passed++; console.log('  ✅ ' + name); },
    (e) => { failed++; console.log('  ❌ ' + name + ': ' + (e && e.stack || e)); });
}
process.on('unhandledRejection', (e) => { failed++; console.log('  ❌ unhandled: ' + (e && e.stack || e)); });
const settle = async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setImmediate(r)); };
const json = (body) => new Response(JSON.stringify(body));
// The refusals a page can meet: no pass, too fast, and the daily limit, for
// which CSApi.fetch rejects.
const REFUSALS = [() => new Response('{"code":"api_key_invalid"}', { status: 401 }), () => new Response('{"code":"rate_limit"}', { status: 429 }),
  () => { throw Object.assign(new Error('daily limit reached'), { code: 'daily_limit' }); }];

function sandbox(respond, extra) {
  const ctx = Object.assign({ console: { log() {}, warn() {}, error() {} }, Date, Promise, JSON, Math, Map, Set, URLSearchParams, Response,
    setTimeout, clearTimeout, setInterval: () => 0, clearInterval() {}, addEventListener() {}, dispatchEvent() {}, CustomEvent: class {},
    location: { protocol: 'https:', host: 'analyzer.test', hash: '' }, fetch: async (url) => respond(url) }, extra);
  ctx.window = ctx;
  loadApiBase(ctx);
  return ctx;
}

test('mqtt-status-panel.js: a refusal keeps the panel, and at first shows nothing', async () => {
  for (const refuse of REFUSALS) {
    let answer = refuse, tick;
    const ctx = sandbox(() => answer(), { setInterval: (fn) => { tick = fn; return 1; }, innerWidth: 1280 });
    vm.runInContext(src('mqtt-status-panel.js'), ctx);
    const el = { innerHTML: '' };
    ctx.MqttStatusPanel.mount(el);
    await settle();
    assert.strictEqual(el.innerHTML, '');
    answer = () => json({ sources: [{ name: 'Broker one', connected: true }] });
    tick();
    await settle();
    assert.ok(/Broker one/.test(el.innerHTML));
    answer = refuse;
    tick();
    await settle();
    assert.ok(/Broker one/.test(el.innerHTML), el.innerHTML);
  }
});

test('node-reach-coverage.js: a refusal keeps the hexagons', async () => {
  for (const refuse of REFUSALS) {
    let answer = () => json({ features: [{ geometry: { coordinates: [[[4, 51]]] }, properties: { count: 1 } }] }), moved, shown = 0;
    const group = { addTo() { return group; }, clearLayers() { shown = 0; } };
    const polygon = { addTo() { shown++; return polygon; }, bindTooltip() {} };
    const ctx = sandbox(() => answer(), { L: { layerGroup: () => group, polygon: () => polygon }, document: {}, getComputedStyle: () => ({ getPropertyValue: () => '' }) });
    vm.runInContext(src('node-reach-coverage.js'), ctx);
    ctx.NodeReachCoverage.addLayer({ getBounds: () => ({ getSouth: () => 0, getWest: () => 0, getNorth: () => 1, getEast: () => 1 }), getZoom: () => 9,
      on: (_, fn) => { moved = fn; } }, 'ab', 7);
    await settle();
    assert.strictEqual(shown, 1);
    answer = refuse;
    moved();
    await settle();
    assert.strictEqual(shown, 1);
  }
});

test('live.js: with the roster refused the region filter drops nothing, and it asks again once a minute', async () => {
  const el = () => ({ style: {}, classList: { add() {}, remove() {}, contains: () => false }, setAttribute() {}, addEventListener() {}, appendChild() {}, getContext: () => ({}) });
  const clock = { now: 1e12 };
  class FakeDate extends Date { static now() { return clock.now; } }
  const livePage = (roster) => {
    const ctx = sandbox((url) => (url === '/api/observers' ? roster() : json({})), {
      Date: FakeDate, getParsedDecoded: () => ({}), getParsedPath: () => [], registerPage() {}, onWS() {}, offWS() {}, performance: { now: () => 0 },
      requestAnimationFrame: () => 0, cancelAnimationFrame() {}, localStorage: { getItem: () => null, setItem() {} }, navigator: {},
      matchMedia: () => ({ matches: false, addEventListener() {} }), getComputedStyle: () => ({ getPropertyValue: () => '' }), ROLE_COLORS: {}, TYPE_COLORS: {}, ROLE_STYLE: {},
      document: Object.assign(el(), { readyState: 'complete', createElement: el, createElementNS: el, head: el(), body: el(), documentElement: el(),
        getElementById: () => null, querySelector: () => null, querySelectorAll: () => [] }),
    });
    vm.runInContext(src('payload-labels.js'), ctx);
    vm.runInContext(src('live.js'), ctx);
    return ctx;
  };
  for (const refuse of REFUSALS) {
    let answer = refuse, asked = 0;
    const ctx = livePage(() => { asked++; return answer(); });
    const hides = (sel) => ctx._liveRegionHides([{ observer_id: 'obs1' }], sel);
    await ctx._liveLoadObserverRoster();
    assert.strictEqual(hides(null), false);
    assert.strictEqual(hides(['SFO']), false);
    await settle();
    assert.strictEqual(asked, 1, 'not again at once');
    answer = () => new Response('{}', { status: 500 });
    clock.now += 60000;
    hides(['SFO']);
    await settle();
    assert.strictEqual(asked, 2);
    assert.strictEqual(hides(['SFO']), false, 'a failed retry does not end the refused state');
    answer = () => json({ observers: [{ id: 'obs1', iata: 'SJC' }] });
    clock.now += 60000;
    for (let i = 0; i < 5; i++) hides(['SFO']);
    await settle();
    assert.strictEqual(asked, 3);
    assert.strictEqual(hides(['SFO']), true, 'the filter works again');
    assert.strictEqual(hides(['SJC']), false);
  }
  // Not a refusal: as before, without the list the filter hides everything.
  for (const fail of [() => new Response('{}', { status: 500 }), () => { throw new Error('offline'); }]) {
    const ctx = livePage(fail);
    await ctx._liveLoadObserverRoster();
    assert.strictEqual(ctx._liveRegionHides([{ observer_id: 'obs1' }], ['SFO']), true);
  }
});

test('route-view.js: a refused hop detail claims nothing about the node and is not kept', async () => {
  for (const refuse of REFUSALS) {
    let answer = refuse, asked = 0;
    const ctx = sandbox((url) => { asked++; return answer(url); }, { document: { addEventListener() {} }, escapeHtml: String, relativeTime: String });
    vm.runInContext(src('route-view-utils.js') + '\n' + src('route-view.js'), ctx);
    const el = { innerHTML: '' }, show = async () => { ctx.MeshRouteView._test.renderHopDetail({ pubkey: 'AB12', name: 'Hill' }, el); await settle(); };
    await show();
    assert.strictEqual(asked, 3);
    assert.ok(/Hill/.test(el.innerHTML) && !/no relay data|mc-rt-detail-snr/.test(el.innerHTML), el.innerHTML);
    answer = (url) => json(/analytics/.test(url) ? {} : /paths/.test(url) ? {} : { node: { name: 'Hill', relay_count_24h: 12 } });
    await show();
    assert.strictEqual(asked, 6, 'the refusal was kept');
    assert.ok(/<b>12<\/b> relays/.test(el.innerHTML));
    await show();
    assert.strictEqual(asked, 6, 'an answer is kept');
  }
});

test('a node the server does not know is kept as before', async () => {
  let asked = 0;
  const ctx = sandbox(() => { asked++; return new Response('{}', { status: 404 }); }, { document: { addEventListener() {} }, escapeHtml: String, relativeTime: String });
  vm.runInContext(src('route-view-utils.js') + '\n' + src('route-view.js'), ctx);
  const el = {};
  for (let i = 0; i < 2; i++) { ctx.MeshRouteView._test.renderHopDetail({ pubkey: 'AB12' }, el); await settle(); }
  assert.strictEqual(asked, 3);
  assert.ok(/no relay data/.test(el.innerHTML));
});

chain.then(() => {
  console.log('\n' + passed + ' passed, ' + failed + ' failed');
  process.exit(failed ? 1 : 0);
});
