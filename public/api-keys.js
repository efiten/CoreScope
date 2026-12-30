/* The "API keys" tab of the account page (account.js): the user's keys and
 * the form to request one. window.CSApiKeys.mount(el) draws and loads it;
 * show(el) does so once and later loads again what failed.
 * A new key is shown once: it is only in the variable `tokens` and in its
 * row, and unmount drops both. After the first load an action redraws only
 * its own row. Every dynamic value goes through escapeHtml; messages use
 * textContent. */
(function () {
  'use strict';
  var EMPTY = '<li class="account-empty"><span>You have no API keys yet.</span></li>';
  var UI = window.CSApiKeyUi, num = UI.num, plural = UI.plural, field = UI.fieldHtml;
  // What to say about the first field the browser finds invalid.
  var INVALID = {
    apiKeyName: 'Enter a name.',
    apiKeyUrl: 'The URL must start with http:// or https://.',
    apiKeyPurpose: 'Tell what you need the data for.',
    apiKeyExpected: 'Enter a whole number from 1 to 10,000,000.',
    apiKeyAccept: 'Accept the terms to request an API key.'
  };

  var root = null;   // the mounted element; an answer for another one is dropped
  var keys = {};     // by id
  var tokens = {};   // by key id, only of keys created since mount
  var confirms = {}; // by key id: { act: 'replace' or 'delete', at } while its row asks
  var busy = {};     // by key id
  var gone = {};     // ids deleted since mount
  var loaded = false;      // the list of the server is shown
  var keysLoading = null;  // the request for it that is out
  var terms = null;        // { text, hash } as shown
  var termsLoading = null; // the request for them that is out

  function $(id) { return document.getElementById(id); }
  function fmtBytes(n) {
    n = Number(n || 0);
    if (n < 1000) return n + ' B';
    if (n < 1e6) return Math.round(n / 1000) + ' kB';
    return (n / 1e6).toFixed(1) + ' MB';
  }

  // tell shows a result and moves the focus to it.
  function tell(id, text, ok) {
    window.CSAuth.say(id, text, ok);
    $(id).focus();
  }

  // The aria-label starts with the visible label and names the key.
  function button(k, act, label, primary) {
    return '<button type="button" class="account-btn ' + (primary ? 'account-btn-primary' : 'account-btn-secondary') +
      '" data-key-act="' + act + '" aria-label="' + escapeHtml(label + (label === 'Delete' ? ' ' : ' for ') + k.name) + '">' + label + '</button>';
  }

  function actionsHtml(k) {
    if (confirms[k.id]) {
      var act = confirms[k.id].act, del = act === 'delete', askId = 'apiKeyAsk-' + Number(k.id);
      var ask = (del ? 'Delete "' + k.name + '"?' : 'Replace the key of "' + k.name + '"?') +
        (k.hasToken ? ' The current key stops working at once.' : '');
      return '<div class="api-key-actions" role="group" tabindex="-1" aria-labelledby="' + askId + '"><span id="' + askId + '">' + escapeHtml(ask) + '</span> ' +
        button(k, act + '-confirm', del ? 'Delete' : 'Replace key', true) + button(k, 'cancel', 'Cancel') + '</div>';
    }
    return '<div class="api-key-actions">' +
      (k.status !== 'approved' ? '' : k.hasToken ? button(k, 'replace', 'Replace key') : button(k, 'create', 'Create key', true)) +
      button(k, 'delete', 'Delete') + '</div>';
  }

  function tokenHtml(k) {
    var warnId = 'apiKeyWarn-' + Number(k.id);
    return '<div class="api-key-new" role="group" tabindex="-1" aria-label="New API key" aria-describedby="' + warnId + '">' +
      '<code class="api-key-token">' + escapeHtml(tokens[k.id]) + '</code>' + button(k, 'copy', 'Copy', true) +
      '<p id="' + warnId + '">You will not see this key again. Copy it now.</p></div>';
  }

  function usageHtml(k) {
    if (!k.usage || !k.usage.length) return k.hasToken ? '<p class="account-hint">No requests in the last 7 days.</p>' : '';
    return '<div class="um-table-wrap"><table class="um-table"><caption>Last 7 days</caption><thead><tr>' +
      '<th scope="col">Day (UTC)</th><th scope="col">Requests</th><th scope="col">Data</th><th scope="col">Refused</th></tr></thead><tbody>' +
      k.usage.map(function (d) {
        return '<tr><td>' + escapeHtml(d.day) + '</td><td>' + num(d.requests) + '</td><td>' + fmtBytes(d.bytes) + '</td><td>' + num(d.refused) + '</td></tr>';
      }).join('') + '</tbody></table></div>';
  }

  function rowHtml(k) {
    return '<div class="api-key-head"><strong>' + escapeHtml(k.name) + '</strong> ' + window.CSProposals.statusChip(k.status) +
      (k.prefix ? ' <code>' + escapeHtml(k.prefix) + '…</code>' : '') + '</div>' +
      '<p class="account-hint">Requested ' + escapeHtml(window.CSProposals.fmtDate(k.createdAt)) + ', ' +
      plural(k.expectedPerDay, 'request') + ' per day expected' + (k.url ? ', for ' + escapeHtml(k.url) : '') + '</p>' +
      '<p class="api-key-text">' + escapeHtml(k.purpose) + '</p>' +
      (k.status === 'approved' ? UI.limitsHtml(k) : '') +
      (k.note ? '<p class="api-key-text">Note from the admin: ' + escapeHtml(k.note) + '</p>' : '') +
      (tokens[k.id] ? tokenHtml(k) : '') + usageHtml(k) + actionsHtml(k);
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

  function sectionHtml() {
    return '<section class="account-group"><h3>API keys</h3>' +
      '<p class="account-hint">A key lets another site or a tool read data from this site. <a href="#/api-terms">How to use a key, and the terms</a></p>' +
      '<p class="account-msg" id="apiKeysMsg" role="status" tabindex="-1"></p>' +
      '<button type="button" class="account-btn account-btn-secondary" id="apiKeysRetry" hidden>Try again</button>' +
      '<ul class="api-key-list" id="apiKeyList"></ul></section>' +
      '<section class="account-group"><h3>Request an API key</h3>' +
      '<form id="apiKeyForm" class="account-form" novalidate>' +
      field('apiKeyName', 'Name', '<input id="apiKeyName" type="text" autocomplete="off" maxlength="80" required>') +
      field('apiKeyUrl', 'URL of the site or app (optional)', '<input id="apiKeyUrl" type="url" autocomplete="off" maxlength="300" pattern="https?://.+">') +
      field('apiKeyPurpose', 'What do you need the data for?', '<textarea id="apiKeyPurpose" rows="4" maxlength="1000" required></textarea>') +
      field('apiKeyExpected', 'Expected requests per day', '<input id="apiKeyExpected" type="number" inputmode="numeric" min="1" max="10000000" step="1" required>') +
      '<div class="api-terms-text api-terms-box" id="apiKeyTerms" role="region" aria-label="Terms" tabindex="0"></div>' +
      '<label class="account-check" for="apiKeyAccept"><input id="apiKeyAccept" type="checkbox" required disabled> I accept these terms</label>' +
      '<button type="submit" class="account-btn account-btn-primary">Send request</button>' +
      '<p class="account-msg" id="apiKeyFormMsg" role="status" tabindex="-1"></p></form></section>';
  }

  // loadKeys adds the keys of the server to the list. A row that is there came
  // from a request made meanwhile and is newer than this answer. With focus,
  // the result gets the focus (the button that asked for it disappears).
  function loadKeys(focus) {
    if (keysLoading) return keysLoading;
    var el = root;
    function done(text) {
      loaded = !text;
      $('apiKeysRetry').hidden = loaded;
      if (focus) tell('apiKeysMsg', text || 'API keys loaded.', loaded);
      else window.CSAuth.say('apiKeysMsg', text, loaded);
    }
    keysLoading = window.CSAuth.request('GET', '/api/account/api-keys').then(function (r) {
      if (el !== root) return;
      keysLoading = null;
      if (!r.ok) { done(window.CSAuth.errText(r)); return; }
      r.data.keys.forEach(function (k) {
        if (keys[k.id] || gone[k.id]) return;
        keys[k.id] = k;
        $('apiKeyList').insertAdjacentHTML('beforeend', liHtml(k));
      });
      done('');
      showEmpty();
    }, function () {
      if (el !== root) return;
      keysLoading = null;
      done('Network error, try again.');
    });
    return keysLoading;
  }

  function showEmpty() {
    if (loaded && !Object.keys(keys).length) $('apiKeyList').innerHTML = EMPTY;
  }

  // loadTerms shows the terms. They can be accepted only while they are shown.
  // Resolves to whether they are.
  function loadTerms() {
    if (termsLoading) return termsLoading;
    var el = root;
    termsLoading = window.CSAuth.request('GET', '/api/terms').then(function (r) { return r.ok ? r.data : null; }, function () { return null; }).then(function (t) {
      if (el !== root) return false;
      termsLoading = null;
      terms = t;
      var box = $('apiKeyTerms'), accept = $('apiKeyAccept');
      box.textContent = t ? t.text : 'The terms could not be loaded.';
      box.scrollTop = 0;
      accept.checked = false;
      accept.disabled = !t;
      return !!t;
    });
    return termsLoading;
  }

  function submit() {
    var el = root;
    if (!terms) {
      return loadTerms().then(function (ok) {
        if (el === root) tell('apiKeyFormMsg', ok ? 'Read the terms, then accept them.' : 'The terms could not be loaded. Try again later.', false);
      });
    }
    var bad = $('apiKeyForm').querySelector('input:invalid, textarea:invalid');
    if (bad) {
      window.CSAuth.say('apiKeyFormMsg', INVALID[bad.id], false);
      bad.focus();
      return Promise.resolve();
    }
    return window.CSAuth.request('POST', '/api/account/api-keys', {
      name: $('apiKeyName').value, url: $('apiKeyUrl').value, purpose: $('apiKeyPurpose').value,
      expectedPerDay: Number($('apiKeyExpected').value), acceptTerms: true, termsHash: terms.hash
    }).then(function (r) {
      if (el !== root) return;
      if (r.ok) { addKey(r.data); return; }
      var shown = r.data.code === 'terms_changed' ? loadTerms() : Promise.resolve();
      return shown.then(function () { if (el === root) tell('apiKeyFormMsg', window.CSAuth.errText(r), false); });
    });
  }

  function addKey(k) {
    var list = $('apiKeyList');
    var empty = list.querySelector('.account-empty');
    if (empty) empty.remove();
    // The list can have loaded between the request and this answer.
    if (!keys[k.id]) {
      keys[k.id] = k;
      list.insertAdjacentHTML('afterbegin', liHtml(k));
    }
    $('apiKeyForm').reset();
    tell('apiKeyFormMsg', 'Request sent. You get a mail when an admin has decided.', true);
  }

  function onSubmit(e) {
    e.preventDefault();
    var el = root, btn = e.target.querySelector('button[type="submit"]');
    if (btn.disabled) return;
    btn.disabled = true;
    submit().catch(function () { if (el === root) tell('apiKeyFormMsg', 'Network error, try again.', false); })
      .then(function () { btn.disabled = false; });
  }

  // send runs one request for a key; done gets the answer when it succeeded.
  function send(id, method, path, done) {
    if (busy[id]) return;
    var el = root;
    busy[id] = true;
    window.CSAuth.request(method, '/api/account/api-keys/' + id + path).then(function (r) {
      if (el !== root) return;
      delete busy[id];
      delete confirms[id];
      if (r.ok) { done(r.data); return; }
      renderRow(id);
      tell('apiKeysMsg', window.CSAuth.errText(r), false);
    }).catch(function () {
      if (el !== root) return;
      delete busy[id];
      tell('apiKeysMsg', 'Network error, try again.', false);
    });
  }

  function createToken(id) {
    send(id, 'POST', '/token', function (data) {
      tokens[id] = data.token;
      keys[id] = Object.assign({}, keys[id], data.key); // the answer has no usage
      window.CSAuth.say('apiKeysMsg', 'Key created.', true);
      renderRow(id, '.api-key-new');
    });
  }

  function deleteKey(id) {
    send(id, 'DELETE', '', function () {
      rowOf(id).remove();
      delete keys[id];
      delete tokens[id];
      gone[id] = true;
      showEmpty();
      tell('apiKeysMsg', 'Deleted.', true);
    });
  }

  function copyToken(id) {
    var el = root;
    window.copyToClipboard(tokens[id], function () { if (el === root) window.CSAuth.say('apiKeysMsg', 'Copied.', true); },
      function () { if (el === root) window.CSAuth.say('apiKeysMsg', 'Could not copy. Select the key and copy it yourself.', false); });
  }

  function onClick(e) {
    var btn = e.target.closest('[data-key-act]');
    if (!btn) return;
    var id = Number(btn.closest('li[data-key]').getAttribute('data-key'));
    var act = btn.getAttribute('data-key-act');
    if (busy[id] && act !== 'copy') return;
    if (/-confirm$/.test(act) && UI.tooSoon(e, confirms[id].at)) return;
    if (act === 'create' || act === 'replace-confirm') createToken(id);
    else if (act === 'delete-confirm') deleteKey(id);
    else if (act === 'copy') copyToken(id);
    else if (act === 'cancel') {
      var was = confirms[id].act;
      delete confirms[id];
      renderRow(id, '[data-key-act="' + was + '"]');
    } else {
      confirms[id] = { act: act };
      renderRow(id, '.api-key-actions');
      confirms[id].at = performance.now();
    }
  }

  function unmount() {
    if (root) root.innerHTML = '';
    root = null;
    keys = {};
    tokens = {};
    confirms = {};
    busy = {};
    gone = {};
    loaded = false;
    keysLoading = null;
    terms = null;
    termsLoading = null;
  }

  function mount(el) {
    unmount();
    root = el;
    el.innerHTML = sectionHtml();
    $('apiKeyList').addEventListener('click', onClick);
    $('apiKeyForm').addEventListener('submit', onSubmit);
    $('apiKeysRetry').addEventListener('click', function () { loadKeys(true); });
    return Promise.all([loadKeys(), loadTerms()]);
  }

  // show mounts el, or when it is mounted loads again what failed.
  function show(el) {
    if (root !== el) { mount(el); return; }
    if (!loaded) loadKeys();
    if (!terms) loadTerms();
  }

  window.CSApiKeys = { mount: mount, show: show, unmount: unmount, _test: { rowHtml: rowHtml, fmtBytes: fmtBytes } };
})();
