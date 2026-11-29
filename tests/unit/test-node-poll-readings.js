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

console.log(`test-node-poll-readings: ${passed} passed`);
