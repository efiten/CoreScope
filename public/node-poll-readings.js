/* Fork-only (#2502 stopgap): Battery and Temperature rows for a node, from
 * nodes.battery_mv / nodes.temperature_c. Those hold the last value from a
 * telemetry packet or a polling observer, without a timestamp. Remove with the
 * ingestor's poll readings handler when the upstream standard lands. */
(function (root) {
  'use strict';

  var TIP = 'Last value reported by a telemetry packet or a polling observer. No time is stored with it.';

  function row(label, value, table) {
    return table
      ? '<tr><td title="' + TIP + '">' + label + '</td><td>' + value + '</td></tr>'
      : '<dt title="' + TIP + '">' + label + '</dt><dd>' + value + '</dd>';
  }

  function num(v) {
    return typeof v === 'number' && Number.isFinite(v) ? v : null;
  }

  function html(n, table) {
    if (!n) return '';
    var out = '';
    var mv = num(n.battery_mv);
    if (mv != null && mv > 0) out += row('Battery', (mv / 1000).toFixed(3) + ' V', table);
    var tc = num(n.temperature_c);
    if (tc != null) out += row('Temperature', tc.toFixed(1) + ' °C', table);
    return out;
  }

  root.NodePollReadings = { html: html };
})(typeof window !== 'undefined' ? window : globalThis);
