/* API tab of #/admin (docs/specs/2026-12-30-api-access-design.md): the mode,
 * requests for API keys and the keys with their use, the accounts with the
 * most requests, clients without access, and visitors per day. One GET /api/admin/api-access per load, no live
 * updates. A decision (approve, limits, reject, revoke) asks in its row with
 * a form and redraws only that row. Deep link: #/admin?tab=api. Mounted by
 * admin.js after its admin check, only with apiAccess on. Every dynamic value
 * goes through escapeHtml; messages use textContent. */
(function () {
  'use strict';
  var UI = window.CSApiKeyUi, num = UI.num, plural = UI.plural;
  var PATH = '/api/admin/api-access';
  var MODE_TEXT = {
    observe: 'Counting only. Nothing is refused. The refused numbers below are requests that "enforce" would refuse.',
    enforce: 'Requests without access are refused.'
  };
  var ACTIONS = { pending: ['approve', 'reject'], approved: ['limits', 'revoke'] }; // by status
  // submit is the label of the button that sends the form.
  var ACTS = {
    approve: { label: 'Approve', submit: 'Approve', limits: true, method: 'POST', path: '/approve', done: 'Approved.' },
    limits: { label: 'Edit limits', submit: 'Save limits', limits: true, method: 'PUT', path: '', done: 'Limits saved.' },
    reject: { label: 'Reject', submit: 'Reject', method: 'POST', path: '/reject', done: 'Rejected.' },
    revoke: { label: 'Revoke', submit: 'Revoke', warn: ' The key stops working at once.', method: 'POST', path: '/revoke', done: 'Revoked.' }
  };
  var DEFAULTS = { perDay: 5000, perMinute: 60, burst: 60, liveFeed: false, note: '' };

  // Rows without an address that sum many clients (users.UnkeyedSum), by user agent.
  var SUMS = { 'other': 'more clients, above the daily maximum of the list', 'expired visitor pass': 'expired visitor pass' };
  // The user agent of the row that sums those of one address above its daily maximum (users.UnkeyedAgents).
  var MORE_AGENTS = 'other user agents';

  var root = null;    // the mounted element; an answer for another one is dropped
  var mode = '';      // of the last answer
  var keys = {};      // by id
  var usage = {};     // by key id: { requests, refused, bytes, lastDay }
  var forms = {};     // by key id: { act, at, from } while its row shows a form, from: the key it started with
  var busy = {};      // by key id, only with a form
  var newer = {};     // by key id: what an answer since the last load() began said, null for a deleted key
  var loading = null; // the request of load() that is out

  function $(id) { return document.getElementById(id); }
  function mb(bytes) {
    return (Number(bytes || 0) / 1e6).toLocaleString('en-US', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
  }

  // tell shows a result and moves the focus to it, unless someone is in the
  // form of another row.
  function tell(id, text, ok) {
    window.CSAuth.say(id, text, ok);
    var form = document.activeElement.closest('form');
    if (!form || form.closest('li') === $(id).closest('li')) $(id).focus();
  }
  function rowMsg(id) { return 'adminApiMsg-' + Number(id); }

  // sumUsage adds up the days of each key.
  function sumUsage(list) {
    var out = {};
    list.forEach(function (d) {
      var u = out[d.keyId] || (out[d.keyId] = { requests: 0, refused: 0, bytes: 0, lastDay: '' });
      u.requests += d.requests;
      u.refused += d.refused;
      u.bytes += d.bytes;
      if (d.day > u.lastDay) u.lastDay = d.day;
    });
    return out;
  }

  function button(k, act, label, primary, type) {
    return '<button type="' + (type || 'button') + '" class="account-btn ' + (primary ? 'account-btn-primary' : 'account-btn-secondary') +
      '" data-act="' + act + '" aria-label="' + escapeHtml(label + ': ' + k.name) + '">' + label + '</button>';
  }

  function limitFieldsHtml(id, v) {
    function number(name, label) {
      return UI.fieldHtml(id + name, label, '<input id="' + id + name + '" name="' + name +
        '" type="number" inputmode="numeric" min="1" step="1" required value="' + escapeHtml(v[name]) + '">');
    }
    return '<div class="admin-api-limits">' + number('perDay', 'Requests per day') + number('perMinute', 'Requests per minute') + number('burst', 'Burst') + '</div>' +
      '<label class="account-check" for="' + id + 'liveFeed"><input id="' + id + 'liveFeed" name="liveFeed" type="checkbox"' + (v.liveFeed ? ' checked' : '') + '> Live feed</label>';
  }

  function formHtml(k, act) {
    var a = ACTS[act], id = 'adminApi-' + Number(k.id) + '-';
    var v = act === 'limits' ? k : DEFAULTS;
    return '<form class="account-form" novalidate tabindex="-1" aria-labelledby="' + id + 'ask" aria-describedby="' + id + 'changed"><strong id="' + id + 'ask">' +
      escapeHtml(a.label + ' "' + k.name + '"' + (act === 'limits' ? '' : '?') + (a.warn || '')) + '</strong>' +
      '<p class="account-hint admin-api-changed" id="' + id + 'changed"></p>' + (a.limits ? limitFieldsHtml(id, v) : '') +
      UI.fieldHtml(id + 'note', 'Note (optional). The user gets this note by mail.',
        '<textarea id="' + id + 'note" name="note" rows="2" maxlength="500">' + escapeHtml(v.note) + '</textarea>') +
      '<div class="api-key-actions">' + button(k, act + '-confirm', a.submit, true, 'submit') + button(k, 'cancel', 'Cancel') + '</div></form>';
  }

  function actionsHtml(k) {
    if (forms[k.id]) return formHtml(k, forms[k.id].act);
    var acts = ACTIONS[k.status] || [];
    return acts.length ? '<div class="api-key-actions">' + acts.map(function (act) { return button(k, act, ACTS[act].label, act === 'approve'); }).join('') + '</div>' : '';
  }

  // The server takes only http and https; anything else is no link.
  function urlHtml(url) {
    var text = escapeHtml(url);
    return /^https?:\/\//i.test(url) ? '<a href="' + text + '" target="_blank" rel="noopener noreferrer">' + text + '</a>' : text;
  }

  function usageHtml(k) {
    var u = usage[k.id];
    if (!u) return k.status === 'approved' ? '<p>Not used in the last 30 days.</p>' : '';
    return '<p>Last 30 days: ' + plural(u.requests, 'request') + ' within the limits, plus ' + num(u.refused) +
      (mode === 'observe' ? ' over the limits. ' : ' refused. ') + mb(u.bytes) + ' MB for all of them. Last request ' + escapeHtml(u.lastDay) + ' (UTC).</p>';
  }

  function rowHtml(k) {
    var P = window.CSProposals, ref = window.CSAdminProposals.refHtml;
    return '<div class="api-key-head"><strong>' + escapeHtml(k.name) + '</strong> ' + P.statusChip(k.status) +
      (k.prefix ? ' <code>' + escapeHtml(k.prefix) + '…</code>' : '') + '</div>' +
      '<p class="account-hint api-key-text">Requested by ' + ref(k.owner) + ', ' + escapeHtml(P.fmtDate(k.createdAt)) + '. Expected: ' +
      plural(k.expectedPerDay, 'request') + ' per day.' + (k.url ? ' For ' + urlHtml(k.url) : '') + '</p>' +
      '<p class="api-key-text">' + escapeHtml(k.purpose) + '</p>' +
      (k.status === 'approved' ? UI.limitsHtml(k) : '') +
      (k.decidedAt ? '<p class="account-hint">Decided by ' + ref(k.reviewer) + ', ' + escapeHtml(P.fmtDate(k.decidedAt)) + '</p>' : '') +
      (k.note ? '<p class="api-key-text">Note: ' + escapeHtml(k.note) + '</p>' : '') +
      usageHtml(k) + actionsHtml(k) +
      '<p class="account-msg" id="' + rowMsg(k.id) + '" role="status" tabindex="-1"></p>';
  }

  function liHtml(k) { return '<li data-key="' + escapeHtml(k.id) + '">' + rowHtml(k) + '</li>'; }
  function rowOf(id) { return root.querySelector('li[data-key="' + Number(id) + '"]'); }

  // renderRow redraws one row and focuses what selector (optional) names.
  function renderRow(id, selector) {
    var li = rowOf(id);
    li.innerHTML = rowHtml(keys[id]);
    var el = selector && li.querySelector(selector);
    if (el) el.focus();
  }

  // formFits: the key can still be decided with the form its row shows.
  function formFits(k) { return (ACTIONS[k.status] || []).indexOf(forms[k.id].act) !== -1; }

  function limitsChanged(a, b) {
    return ['perDay', 'perMinute', 'burst', 'liveFeed', 'note'].some(function (f) { return a[f] !== b[f]; });
  }

  // renderKeys draws the whole list, pending requests first. A row with a form
  // stays as it is, with what was typed, unless the key was decided meanwhile.
  function renderKeys(list) {
    var kept = {}, stay = {}, active = document.activeElement;
    list = list.map(function (k) { return k.id in newer ? newer[k.id] : k; }).filter(Boolean);
    list = list.filter(function (k) { return k.status === 'pending'; }).concat(list.filter(function (k) { return k.status !== 'pending'; }));
    keys = {};
    list.forEach(function (k) {
      keys[k.id] = k;
      if (!forms[k.id] || !(busy[k.id] || formFits(k))) return;
      stay[k.id] = forms[k.id];
      kept[k.id] = rowOf(k.id);
    });
    forms = stay;
    $('adminApiKeys').innerHTML = list.map(liHtml).join('');
    Object.keys(kept).forEach(function (id) {
      rowOf(id).replaceWith(kept[id]);
      kept[id].querySelector('.admin-api-changed').textContent = forms[id].act === 'limits' && limitsChanged(forms[id].from, keys[id])
        ? 'The limits or the note were changed in the meantime. Cancel to see them.' : '';
      if (kept[id].contains(active)) active.focus({ preventScroll: true }); // moving the row took it away
    });
    showEmpty();
  }

  function showEmpty() {
    if (!Object.keys(keys).length) $('adminApiKeys').innerHTML = '<li class="account-empty">No API keys or requests yet.</li>';
  }

  function accountsHtml(list) {
    return list.map(function (d) {
      return '<tr><td>' + window.CSAdminProposals.refHtml(d.account) + '</td><td>' + num(d.requests) + '</td><td>' + num(d.refused) + '</td><td>' +
        mb(d.bytes) + '</td><td>' + escapeHtml(d.lastDay) + '</td></tr>';
    }).join('');
  }

  // The sums come after the clients.
  function clientsHtml(list, others) {
    function sum(label, d) {
      return '<tr><td colspan="2">' + escapeHtml(label) + '</td><td>' + num(d.requests) + '</td><td>' + mb(d.bytes) + '</td></tr>';
    }
    function isSum(d) { return !d.address && SUMS.hasOwnProperty(d.userAgent); }
    var clients = list.filter(function (d) { return !isSum(d); }).sort(function (a, b) { return b.requests - a.requests; });
    return clients.map(function (d) {
      return '<tr><td>' + escapeHtml(d.address || 'unknown') + '</td><td class="admin-api-agent">' + escapeHtml(d.userAgent === MORE_AGENTS ? 'more user agents, above the daily maximum of this address' : d.userAgent || 'none') + '</td><td>' +
        num(d.requests) + '</td><td>' + mb(d.bytes) + '</td></tr>';
    }).join('') + list.filter(isSum).map(function (d) { return sum(SUMS[d.userAgent], d); }).join('') +
      (others.clients ? sum(plural(others.clients, 'client') + ' with fewer requests', others) : '');
  }

  function visitorsHtml(days) {
    return days.slice().reverse().map(function (d) { // the server has the oldest first
      return '<tr><td>' + escapeHtml(d.day) + '</td><td>' + num(d.addresses) + '</td><td>' + num(d.limited) + '</td><td>' + num(d.refused) + '</td></tr>';
    }).join('');
  }

  function render(data) {
    mode = data.mode;
    $('adminApiMode').innerHTML = 'Mode: <strong>' + escapeHtml(data.mode) + '</strong>. ' + escapeHtml(MODE_TEXT[data.mode]);
    usage = sumUsage(data.usage);
    renderKeys(data.keys);
    $('adminApiAccounts').innerHTML = accountsHtml(data.accounts) || '<tr><td colspan="5">No account used the site in the last 30 days.</td></tr>';
    $('adminApiAccounts').closest('table').querySelectorAll('th')[2].textContent = mode === 'observe' ? 'Over the limits' : 'Refused';
    $('adminApiClients').innerHTML = clientsHtml(data.unkeyed, data.unkeyedOthers) || '<tr><td colspan="4">No clients without access.</td></tr>';
    $('adminApiVisitors').innerHTML = visitorsHtml(data.visitorDays) || '<tr><td colspan="4">No visitors counted yet.</td></tr>';
  }

  // load shows a fresh answer. With focus, the result gets the focus.
  function load(focus) {
    if (loading) return loading;
    var el = root;
    newer = {};
    function done(text, ok) {
      if (focus) tell('adminApiMsg', text, ok);
      else window.CSAuth.say('adminApiMsg', ok ? '' : text, ok);
    }
    loading = window.CSAuth.request('GET', PATH).then(function (r) {
      if (el !== root) return;
      loading = null;
      if (!r.ok) { done(window.CSAuth.errText(r), false); return; }
      render(r.data);
      done('Refreshed.', true);
    }, function () {
      if (el !== root) return;
      loading = null;
      done('Network error, try again.', false);
    });
    return loading;
  }

  // refused shows why a decision failed. After a 409 or 404 the key can have
  // another state than its row shows, so the row comes from a fresh answer. The
  // form stays while it still fits that state.
  function refused(id, r) {
    var el = root, text = window.CSAuth.errText(r);
    var fresh = r.status === 409 || r.status === 404 ? window.CSAuth.request('GET', PATH).catch(function () { return { ok: false }; }) : Promise.resolve({ ok: false });
    return fresh.then(function (f) {
      if (el !== root) return;
      delete busy[id];
      if (!keys[id]) { tell('adminApiMsg', text, false); return; }
      if (f.ok) {
        var k = f.data.keys.filter(function (x) { return x.id === id; })[0] || null;
        newer[id] = k;
        if (!k) {
          rowOf(id).remove();
          delete keys[id];
          delete forms[id];
          showEmpty();
          tell('adminApiMsg', text, false);
          return;
        }
        if (!formFits(k)) {
          keys[id] = k;
          usage[id] = sumUsage(f.data.usage)[id];
          delete forms[id];
          renderRow(id);
        }
      }
      tell(rowMsg(id), text, false);
    });
  }

  function send(id) {
    var el = root, a = ACTS[forms[id].act], form = rowOf(id).querySelector('form');
    var bad = form.querySelector('input:invalid');
    if (bad) {
      window.CSAuth.say(rowMsg(id), 'Enter a whole number of at least 1.', false);
      bad.focus();
      return;
    }
    var f = form.elements, body = { note: f.note.value };
    if (a.limits) {
      body = { perDay: Number(f.perDay.value), perMinute: Number(f.perMinute.value), burst: Number(f.burst.value),
        liveFeed: f.liveFeed.checked, note: f.note.value };
    }
    busy[id] = true;
    window.CSAuth.request(a.method, '/api/admin/api-keys/' + id + a.path, body).then(function (r) {
      if (el !== root) return;
      if (!r.ok) return refused(id, r);
      delete busy[id];
      newer[id] = r.data;
      if (!keys[id]) { tell('adminApiMsg', a.done, true); return; } // deleted by its owner since
      keys[id] = r.data;
      delete forms[id];
      renderRow(id);
      tell(rowMsg(id), a.done, true);
    }).catch(function () {
      if (el !== root) return;
      delete busy[id];
      tell(keys[id] ? rowMsg(id) : 'adminApiMsg', 'Network error, try again.', false);
    });
  }

  function idOf(el) { return Number(el.closest('li[data-key]').getAttribute('data-key')); }

  function onClick(e) {
    var btn = e.target.closest('[data-act]');
    if (!btn) return;
    var id = idOf(btn), act = btn.getAttribute('data-act');
    if (/-confirm$/.test(act)) { // the form sends it, see onSubmit
      if (UI.tooSoon(e, forms[id].at)) e.preventDefault();
      return;
    }
    if (busy[id]) return;
    if (act === 'cancel') {
      var was = forms[id].act;
      delete forms[id];
      renderRow(id, '[data-act="' + was + '"]');
      return;
    }
    forms[id] = { act: act, from: keys[id] };
    renderRow(id, 'form');
    forms[id].at = performance.now();
  }

  function onSubmit(e) {
    e.preventDefault();
    var id = idOf(e.target);
    if (!busy[id]) send(id);
  }

  function tableHtml(id, heads) {
    return '<div class="um-table-wrap"><table class="um-table"><thead><tr>' + heads.map(function (h) { return '<th scope="col">' + h + '</th>'; }).join('') +
      '</tr></thead><tbody id="' + id + '"></tbody></table></div>';
  }

  function unmount() {
    root = null;
    mode = '';
    keys = {};
    usage = {};
    forms = {};
    busy = {};
    newer = {};
    loading = null;
  }

  function mount(container) {
    unmount();
    root = container;
    container.innerHTML = '<div class="admin-api"><div class="admin-toolbar"><p id="adminApiMode">Loading…</p>' +
      '<button type="button" class="account-btn account-btn-secondary" id="adminApiRefresh">Refresh</button></div>' +
      '<p class="account-msg" id="adminApiMsg" role="status" tabindex="-1"></p>' +
      '<section class="account-group"><h3>Requests and keys</h3><ul class="api-key-list" id="adminApiKeys"></ul></section>' +
      '<section class="account-group"><h3>Accounts</h3>' +
      '<p class="account-hint">The 20 accounts with the most requests in the last 30 days. "Requests" leaves out what an open tab repeats by itself, "MB" includes it.</p>' +
      tableHtml('adminApiAccounts', ['Account', 'Requests', 'Refused', 'MB', 'Last request (UTC)']) + '</section>' +
      '<section class="account-group"><h3>Clients without access</h3>' +
      '<p class="account-hint">The last 30 days. Requests without a valid visitor pass, login or key.</p>' +
      tableHtml('adminApiClients', ['Address', 'User agent', 'Requests', 'MB']) + '</section>' +
      '<section class="account-group"><h3>Visitors</h3>' +
      '<p class="account-hint">The last 30 days. "Refused" includes the requests of clients without access.</p>' +
      tableHtml('adminApiVisitors', ['Day (UTC)', 'Addresses', 'Reached the limit', 'Refused']) + '</section></div>';
    $('adminApiKeys').addEventListener('click', onClick);
    $('adminApiKeys').addEventListener('submit', onSubmit);
    $('adminApiRefresh').addEventListener('click', function () { load(true); });
    return load();
  }

  window.CSAdminApi = { mount: mount, unmount: unmount };
})();
