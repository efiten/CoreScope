// Fork-only (#2502 stopgap): Battery / Temperature rows on the node page.
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const root = path.join(__dirname, '..', '..');
const ctx = { window: {} };
vm.createContext(ctx);
vm.runInContext(fs.readFileSync(path.join(root, 'public/node-poll-readings.js'), 'utf8'), ctx);
const { html } = ctx.window.NodePollReadings;

let passed = 0;
function test(name, fn) { fn(); passed++; console.log('  ok ' + name); }

test('table rows for both values', () => {
  const out = html({ battery_mv: 4095, temperature_c: -1.2 }, true);
  assert.ok(out.includes('<td title="') && out.includes('>Battery</td><td>4.095 V</td></tr>'), out);
  assert.ok(out.includes('>Temperature</td><td>-1.2 °C</td></tr>'), out);
});

test('side panel uses dt/dd', () => {
  const out = html({ battery_mv: 3950, temperature_c: 21.5 }, false);
  assert.ok(out.includes('>Battery</dt><dd>3.950 V</dd>'), out);
  assert.ok(out.includes('>Temperature</dt><dd>21.5 °C</dd>'), out);
  assert.ok(!out.includes('<tr>'), out);
});

test('nothing without values', () => {
  assert.strictEqual(html({}, true), '');
  assert.strictEqual(html({ battery_mv: null, temperature_c: null }, true), '');
  assert.strictEqual(html(null, true), '');
});

test('zero battery is "no sensor", not shown; zero degrees is shown', () => {
  const out = html({ battery_mv: 0, temperature_c: 0 }, true);
  assert.ok(!out.includes('Battery'), out);
  assert.ok(out.includes('>0.0 °C<'), out);
});

test('non-numbers are ignored', () => {
  assert.strictEqual(html({ battery_mv: '4000', temperature_c: 'x' }, true), '');
});

test('nodes.js calls it on the full page and in the side panel', () => {
  const src = fs.readFileSync(path.join(root, 'public/nodes.js'), 'utf8');
  assert.ok(src.includes('NodePollReadings.html(n, true)'));
  assert.ok(src.includes('NodePollReadings.html(n, false)'));
  const index = fs.readFileSync(path.join(root, 'public/index.html'), 'utf8');
  assert.ok(index.indexOf('src="node-poll-readings.js?v=__BUST__"') < index.indexOf('src="nodes.js?v=__BUST__"'));
});

test('sourceLabel names the poller and SNR', () => {
  const { sourceLabel } = ctx.window.NodePollReadings;
  assert.strictEqual(sourceLabel({ source: 'poll', observer_id: 'efef7943505052b4', snr: 12.7 }), 'polled by efef7943, SNR 12.7 dB');
  assert.strictEqual(sourceLabel({ source: 'poll', observer_id: 'efef7943505052b4' }), 'polled by efef7943');
  assert.strictEqual(sourceLabel({ source: 'self' }), 'own status report');
});

test('batteryTooltip names the poller only when poll samples exist', () => {
  const { batteryTooltip } = ctx.window.NodePollReadings;
  assert.strictEqual(batteryTooltip([{ source: 'self' }]), null);
  assert.strictEqual(batteryTooltip([]), null);
  const samples = [{ source: 'self' }, { source: 'poll', observer_id: 'abcdef1234', snr: -2.2 }];
  const cb = batteryTooltip(samples).callbacks.afterLabel;
  assert.strictEqual(cb({ datasetIndex: 0, dataIndex: 1 }), 'polled by abcdef12, SNR -2.2 dB');
  assert.strictEqual(cb({ datasetIndex: 0, dataIndex: 0 }), 'own status report');
  assert.strictEqual(cb({ datasetIndex: 1, dataIndex: 1 }), '', 'threshold lines get no source');
});

// A minimal DOM for temperatureChart: elements with children, ids and removal.
function fakeDoc() {
  const byId = {};
  const doc = {
    getElementById: id => byId[id] || null,
    createElement: tag => {
      const el = { tag, style: {}, children: [], attrs: {}, ownerDocument: doc,
        setAttribute(k, v) { this.attrs[k] = v; },
        appendChild(c) { this.children.push(c); c.parent = this; if (c.id) byId[c.id] = c; c.children.forEach(x => { if (x.id) byId[x.id] = x; }); return c; },
        remove() { if (this.parent) this.parent.children = this.parent.children.filter(x => x !== this); if (this.id) delete byId[this.id]; } };
      return el;
    },
  };
  return doc;
}

test('temperatureChart draws one chart in the card and replaces it on reload', () => {
  const made = [];
  ctx.window.Chart = function (canvas, cfg) { this.canvas = canvas; this.cfg = cfg; made.push(this); };
  const { temperatureChart } = ctx.window.NodePollReadings;
  const doc = fakeDoc();
  const card = doc.createElement('div');
  const data = { temperatures: [
    { timestamp: '2026-11-29T09:00:00Z', temperature_c: 2.5, source: 'poll', observer_id: 'efef7943aa' },
    { timestamp: '2026-11-29T10:00:00Z', temperature_c: -1.5, source: 'poll', observer_id: 'efef7943aa' }] };
  const c1 = temperatureChart(card, data, 7);
  assert.ok(c1, 'returns the chart');
  assert.deepStrictEqual(Array.from(c1.cfg.data.datasets[0].data), [2.5, -1.5]);
  assert.strictEqual(c1.cfg.options.plugins.tooltip.callbacks.afterLabel({ dataIndex: 0 }), 'polled by efef7943');
  temperatureChart(card, data, 7);
  assert.strictEqual(card.children.length, 1, 'a reload replaces the old chart');
  assert.strictEqual(temperatureChart(card, { temperatures: [] }, 7), null);
  assert.strictEqual(card.children.length, 0, 'no temperatures removes the chart');
  delete ctx.window.Chart;
});

test('node-analytics.js wires both helpers', () => {
  const src = fs.readFileSync(path.join(root, 'public/node-analytics.js'), 'utf8');
  assert.ok(src.includes('NodePollReadings.temperatureChart(ctx.parentNode, data, days)'));
  assert.ok(src.includes('window.NodePollReadings.batteryTooltip(samples)'));
});

console.log(`test-node-poll-readings: ${passed} passed`);
