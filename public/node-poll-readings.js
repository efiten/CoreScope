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

  function cssVar(name, fallback) {
    try {
      var v = root.getComputedStyle(root.document.documentElement).getPropertyValue(name).trim();
      return v || fallback;
    } catch (e) {
      return fallback;
    }
  }

  function sourceLabel(sample) {
    if (!sample || sample.source !== 'poll') return 'own status report';
    var s = 'polled by ' + String(sample.observer_id || '?').slice(0, 8);
    if (typeof sample.snr === 'number') s += ', SNR ' + sample.snr.toFixed(1) + ' dB';
    return s;
  }

  // batteryTooltip is the Chart.js tooltip option that adds the source of each
  // battery point, or null when no sample came from a polling observer. It is
  // passed at creation: Chart.js options must not be reassigned afterwards.
  function batteryTooltip(samples) {
    if (!samples || !samples.some(function (p) { return p.source === 'poll'; })) return null;
    return { callbacks: { afterLabel: function (item) {
      return item.datasetIndex === 0 ? sourceLabel(samples[item.dataIndex]) : '';
    } } };
  }

  function axisLabel(ts, days) {
    var d = new Date(ts);
    if (typeof root.formatChartAxisLabel === 'function') return root.formatChartAxisLabel(d, days <= 3);
    return days <= 3 ? d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
      : d.toLocaleDateString([], { month: 'short', day: 'numeric' });
  }

  // temperatureChart draws the temperature readings below the battery chart
  // in the same card and returns the Chart, or null when there are none.
  function temperatureChart(card, data, days) {
    if (!card || !card.ownerDocument) return null;
    var doc = card.ownerDocument;
    var old = doc.getElementById('pollTemperatureWrap');
    if (old) old.remove();
    var temps = (data && data.temperatures) || [];
    if (!temps.length || typeof root.Chart !== 'function') return null;
    var wrap = doc.createElement('div');
    wrap.id = 'pollTemperatureWrap';
    wrap.style.marginTop = '16px';
    var title = doc.createElement('h4');
    title.textContent = 'Temperature';
    var desc = doc.createElement('div');
    desc.className = 'analytics-chart-desc';
    desc.textContent = 'Chip temperature reported in polled telemetry. It follows the enclosure, not the battery cell itself.';
    var canvas = doc.createElement('canvas');
    canvas.id = 'pollTemperatureChart';
    canvas.setAttribute('role', 'img');
    canvas.setAttribute('aria-label', 'Temperature trend chart');
    wrap.appendChild(title);
    wrap.appendChild(desc);
    wrap.appendChild(canvas);
    card.appendChild(wrap);
    var color = cssVar('--warning', '#e67700');
    var chart = new root.Chart(canvas, {
      type: 'line',
      data: {
        labels: temps.map(function (p) { return axisLabel(p.timestamp, days); }),
        datasets: [{ label: 'Temperature (°C)', data: temps.map(function (p) { return p.temperature_c; }),
          borderColor: color, backgroundColor: color, tension: 0.25, pointRadius: 2, fill: false }]
      },
      options: {
        responsive: true,
        plugins: {
          legend: { display: true, position: 'bottom' },
          tooltip: { callbacks: { afterLabel: function (item) { return sourceLabel(temps[item.dataIndex]); } } }
        },
        scales: { x: { ticks: { maxTicksAutoSkip: true, maxRotation: 45 } }, y: { title: { display: true, text: '°C' } } }
      }
    });
    return chart;
  }

  root.NodePollReadings = {
    html: html,
    batteryTooltip: batteryTooltip,
    temperatureChart: temperatureChart,
    sourceLabel: sourceLabel
  };
})(typeof window !== 'undefined' ? window : globalThis);
