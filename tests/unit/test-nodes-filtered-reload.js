/* Nodes page: how often adverts reload the list.
 *
 * With a region or area filter the server returns part of the nodes, so an
 * advert from outside the filter is "unknown" to the page each time. Those
 * reload the list at most once per 5 minutes. Without a filter an unknown node
 * is a new one, and reloads it at once.
 *
 * Runs the registered page with the real debouncedOnWS and
 * createThrottledRefresher of app.js, on a fake clock.
 */
'use strict';
const vm = require('vm');
const fs = require('fs');
const assert = require('assert');
const { loadApiBase } = require('./api-base-sandbox');

const MIN = 60 * 1000;
const KNOWN = 'a0'.repeat(32), OTHER = 'b1'.repeat(32), NEW = 'c2'.repeat(32);
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };

let passed = 0, failed = 0;
async function test(name, fn) {
  try { await fn(); passed++; console.log('  ✅ ' + name); }
  catch (e) { failed++; console.log('  ❌ ' + name + ': ' + e.message); }
}

async function openPage({ region = '', area = '', hold = null } = {}) {
  let now = Date.parse('2026-01-01T12:00:00Z');
  const timers = [];
  class FakeDate extends Date {
    constructor(...a) { if (a.length) super(...a); else super(now); }
    static now() { return now; }
  }
  const els = {};
  const getEl = (id) => els[id] || (els[id] = {
    id, innerHTML: '', textContent: '', value: '', style: {}, dataset: {}, options: [],
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    addEventListener() {}, removeEventListener() {}, querySelectorAll() { return []; }, querySelector() { return null; },
    getAttribute() { return null; }, setAttribute() {}, contains() { return false; },
  });
  const onDocument = {};
  const document = {
    hidden: false, readyState: 'complete', head: { appendChild() {} }, body: { appendChild() {} },
    createElement: () => getEl('new'), querySelector: () => null,
    // The table exists once the panel with it is drawn.
    getElementById: (id) => (id === 'nodesBody' && !getEl('nodesLeft').innerHTML ? null : getEl(id)),
    querySelectorAll: () => [],
    addEventListener(type, fn) { (onDocument[type] = onDocument[type] || new Set()).add(fn); },
    removeEventListener(type, fn) { if (onDocument[type]) onDocument[type].delete(fn); },
  };
  const ctx = {
    window: { addEventListener() {}, removeEventListener() {}, dispatchEvent() {}, matchMedia: () => ({ matches: false }) }, document,
    console: { log() {}, warn() {}, error() {} }, Date: FakeDate,
    setTimeout: (fn, ms) => { const h = { fn, at: now + (ms || 0) }; timers.push(h); return h; },
    clearTimeout: (h) => { const i = timers.indexOf(h); if (i >= 0) timers.splice(i, 1); },
    requestAnimationFrame() {}, cancelAnimationFrame() {}, setInterval() {}, clearInterval() {}, performance: { now: () => now },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { hash: '#/nodes' }, history: { replaceState() {} }, CustomEvent: class {},
    URLSearchParams, addEventListener() {}, dispatchEvent() {},
    fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve({}) }),
  };
  ctx.locodeAttr = () => ''; // fork-only helper of locode.js
  vm.createContext(ctx);
  loadApiBase(ctx);
  const load = (file) => {
    vm.runInContext(fs.readFileSync(file, 'utf8'), ctx);
    for (const k of Object.keys(ctx.window)) ctx[k] = ctx.window[k];
  };
  load('public/roles.js');
  try { load('public/app.js'); } catch (_) { /* page start-up after the helpers */ }
  assert.strictEqual(typeof ctx.createThrottledRefresher, 'function');

  // From here on the page's own parts, with the server and the filters in the test's hands.
  const page = { requests: [], fail: false, hold, pages: 1, region, area, regionChange: new Set(), areaChange: new Set() };
  const send = { listeners: new Set() };
  let mod = null;
  const filter = (set) => ({ init() {}, onChange(fn) { set.add(fn); return fn; }, offChange(fn) { set.delete(fn); } });
  Object.assign(ctx, {
    api: async (url) => {
      if (!url.startsWith('/nodes')) return {};
      page.requests.push(url);
      if (page.fail) throw new Error('no answer');
      if (url === '/nodes/clock-skew') return [];
      const wanted = page.region;
      if (page.hold) await page.hold;
      if (url.includes('offset=1000')) await page.holdLast;
      return { nodes: [{ public_key: KNOWN, name: 'Known ' + wanted, role: 'repeater', advert_count: 1 }], counts: {}, has_more: Number(new URLSearchParams(url.split('?')[1]).get('offset')) / 500 < page.pages - 1 };
    },
    invalidateApiCache() {},
    onWS: (fn) => send.listeners.add(fn), offWS: (fn) => send.listeners.delete(fn),
    registerPage: (name, handlers) => { if (name === 'nodes') mod = handlers; },
    RegionFilter: Object.assign(filter(page.regionChange), { getRegionParam: () => page.region }),
    AreaFilter: Object.assign(filter(page.areaChange), { getAreaParam: () => page.area, getSelected: () => page.area }),
    initTabBar() {}, makeColumnsResizable() {}, bindFavStars() {}, getFavorites: () => [], favStar: () => '',
    debounce: (fn) => fn,
  });
  ctx.window.savedStatusFilter = () => 'all';
  load('public/rf-params.js');
  load('public/nodes.js');
  mod.init(getEl('page'));
  await settle();

  return Object.assign(page, {
    lists: () => page.requests.filter((u) => u.startsWith('/nodes?')).length,
    node: () => ctx.window._nodesGetAllNodes()[0],
    rows: () => getEl('nodesBody').innerHTML,
    panel: () => getEl('nodesLeft').innerHTML,
    leave: () => mod.destroy(),
    enter: async () => { mod.init(getEl('page')); await settle(); },
    hide(hidden) { document.hidden = hidden; (onDocument.visibilitychange || []).forEach((fn) => fn()); },
    advert(pubKey, name) {
      const msg = { type: 'packet', data: { packet: { payload_type: 4 }, decoded: { payload: { pubKey, name } } } };
      send.listeners.forEach((fn) => fn(msg));
    },
    async advance(ms) {
      const end = now + ms;
      for (;;) {
        timers.sort((a, b) => a.at - b.at);
        if (!timers.length || timers[0].at > end) break;
        const h = timers.shift();
        now = h.at;
        h.fn();
        await settle();
      }
      now = end;
    },
  });
}

(async () => {
  console.log('nodes page: reloads on adverts');

  for (const filter of [{ region: 'AAA' }, { area: 'north' }]) {
    const label = Object.keys(filter)[0];
    await test(label + ' filter: 20 unknown adverts in a minute reload once, and again only after 5 minutes', async () => {
      const p = await openPage(filter);
      assert.strictEqual(p.lists(), 1, 'the page loads the list');
      for (let i = 0; i < 20; i++) { p.advert(OTHER); await p.advance(3000); }
      assert(p.lists() <= 2, 'reloads in the first minute: ' + (p.lists() - 1));
      await p.advance(5 * MIN);
      assert.strictEqual(p.lists(), 2, 'one reload for all 20');
      for (let i = 0; i < 20; i++) { p.advert(OTHER); await p.advance(3000); }
      assert.strictEqual(p.lists(), 2, 'none within 5 minutes of the last one');
      await p.advance(5 * MIN);
      assert.strictEqual(p.lists(), 3, 'one more after 5 minutes');
      await p.advance(30 * MIN);
      assert.strictEqual(p.lists(), 3, 'none without adverts');
    });
  }

  await test('no filter: one unknown advert reloads at once', async () => {
    const p = await openPage();
    p.advert(NEW);
    await p.advance(5000); // the batching of the messages
    assert.strictEqual(p.lists(), 2);
  });

  await test('a known node is updated without a request, also behind an unknown one', async () => {
    for (const filter of [{}, { region: 'AAA' }]) {
      const p = await openPage(filter);
      p.requests.length = 0;
      if (filter.region) p.advert(OTHER);
      p.advert(KNOWN, 'Renamed');
      await p.advance(5000);
      assert.strictEqual(p.node().name, 'Renamed');
      assert.match(p.rows(), /Renamed/);
      assert.deepStrictEqual(p.requests, []);
    }
  });

  await test('filter: nothing while the tab is hidden, one reload once it is shown', async () => {
    const p = await openPage({ region: 'AAA' });
    p.hide(true);
    p.advert(OTHER);
    await p.advance(20 * MIN);
    assert.strictEqual(p.lists(), 1);
    p.hide(false);
    await p.advance(5 * MIN);
    assert.strictEqual(p.lists(), 2);
  });

  await test('a change of filter loads at once and drops the reload that was waiting', async () => {
    const p = await openPage({ region: 'AAA' });
    p.advert(OTHER);
    await p.advance(5000);
    p.region = 'BBB';
    p.regionChange.forEach((fn) => fn());
    await settle();
    assert.strictEqual(p.lists(), 2, 'loads at once');
    await p.advance(30 * MIN);
    assert.strictEqual(p.lists(), 2, 'nothing left from the old filter');
  });

  await test('a reload that answers after a change of filter does not replace the new list', async () => {
    const p = await openPage({ region: 'AAA' });
    let answer;
    p.hold = new Promise((r) => { answer = r; });
    p.advert(OTHER);
    await p.advance(6 * MIN);
    assert.strictEqual(p.lists(), 2, 'the reload is under way');
    p.hold = null;
    p.region = 'BBB';
    p.regionChange.forEach((fn) => fn());
    await settle();
    answer();
    await settle();
    assert.strictEqual(p.node().name, 'Known BBB');
    assert.strictEqual(p.lists(), 3, 'no load for the dropped answer');
  });

  await test('a filter changed on another page: the list is loaded again on return', async () => {
    for (const change of [{ region: 'BBB' }, { area: 'north' }]) {
      const p = await openPage({ region: 'AAA' });
      p.leave();
      await p.enter();
      assert.strictEqual(p.lists(), 1, 'same filter: from memory');
      p.leave();
      Object.assign(p, change);
      await p.enter();
      assert.strictEqual(p.lists(), 2);
    }
  });

  // region-filter.js and area-filter.js drop a saved choice the server no
  // longer has without telling the page.
  for (const saved of [{ region: 'OLD' }, { area: 'old' }]) {
    const label = Object.keys(saved)[0], none = { [label]: '' };
    await test('a saved ' + label + ' dropped during the first load: one more load, and the list shows', async () => {
      let answer;
      const p = await openPage(Object.assign({ hold: new Promise((r) => { answer = r; }) }, saved));
      Object.assign(p, none);
      answer();
      await settle();
      assert.strictEqual(p.lists(), 2);
      assert(!p.requests[p.requests.length - 1].includes('old') && !p.requests[p.requests.length - 1].includes('OLD'));
      assert.match(p.panel(), /nodesBody/);
      assert.match(p.rows(), /Known/);
      await p.advance(30 * MIN);
      assert.strictEqual(p.lists(), 2, 'no loop');
    });

    await test('a saved ' + label + ' dropped during a background reload: one more load', async () => {
      const p = await openPage(saved);
      let answer;
      p.hold = new Promise((r) => { answer = r; });
      p.advert(OTHER);
      await p.advance(6 * MIN);
      assert.strictEqual(p.lists(), 2, 'the reload is under way');
      Object.assign(p, none);
      answer();
      await settle();
      assert.strictEqual(p.lists(), 3);
      if (label === 'region') assert.strictEqual(p.node().name, 'Known ');
      await p.advance(30 * MIN);
      assert.strictEqual(p.lists(), 3, 'no loop');
    });
  }

  await test('a saved region dropped during the first load, an advert meanwhile: the list shows', async () => {
    let answer;
    const p = await openPage({ region: 'OLD', hold: new Promise((r) => { answer = r; }) });
    p.region = '';
    p.advert(NEW);
    await p.advance(5000); // starts a newer load, one that only refreshes the rows
    answer();
    await settle();
    assert.strictEqual(p.lists(), 2);
    assert.match(p.rows(), /Known/);
  });

  await test('a filter changed after leaving during a load: no load for a page that is gone', async () => {
    let answer;
    const p = await openPage({ region: 'AAA', hold: new Promise((r) => { answer = r; }) });
    p.leave();
    p.region = 'BBB';
    answer();
    await settle();
    assert.strictEqual(p.lists(), 1);
  });

  await test('a background reload of more than one page keeps the rows', async () => {
    const p = await openPage({ region: 'AAA' });
    p.pages = 3;
    let last;
    p.holdLast = new Promise((r) => { last = r; });
    p.advert(OTHER);
    await p.advance(6 * MIN);
    assert.strictEqual(p.lists(), 4, 'the last page is asked for');
    assert.match(p.rows(), /Known AAA/);
    last();
    await settle();
    assert.match(p.rows(), /Known AAA/);
  });

  await test('a failed reload keeps the list and waits for its next turn', async () => {
    const p = await openPage({ region: 'AAA' });
    p.fail = true;
    p.advert(OTHER);
    await p.advance(6 * MIN);
    assert.strictEqual(p.lists(), 2);
    assert.match(p.rows(), /Known AAA/);
    p.advert(OTHER);
    await p.advance(MIN);
    assert.strictEqual(p.lists(), 2);
  });

  await test('nothing after leaving the page', async () => {
    for (const filter of [{}, { region: 'AAA' }]) {
      const p = await openPage(filter);
      if (filter.region) { p.advert(OTHER); await p.advance(5000); } // a reload is waiting
      p.advert(NEW); // still being batched
      p.leave();
      p.requests.length = 0;
      await p.advance(30 * MIN);
      p.hide(false);
      p.regionChange.forEach((fn) => fn());
      p.areaChange.forEach((fn) => fn());
      await p.advance(30 * MIN);
      assert.deepStrictEqual(p.requests, []);
    }
  });

  console.log('\n' + passed + ' passed, ' + failed + ' failed');
  process.exit(failed ? 1 : 0);
})();
