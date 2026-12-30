/* The banner for a page that gets no data: the daily limit is reached, the
 * browser does not keep the visitor pass, or the server gives no new one yet. Listens to the events of
 * api-base.js, and follows the login (auth.js) for the text. */
(function () {
  'use strict';
  // Timers stop while the device sleeps and the clock can be set, so look
  // again at least this often.
  var CHECK_MS = 60000;
  var LOGIN_CHECK_MS = 10000;
  var el = null, timer = null, shown = '', loginCheckedAt = 0;

  function link(text, href) {
    var a = document.createElement('a');
    a.textContent = text;
    a.href = href;
    return a;
  }

  // For a script the login does not help: it needs a key.
  var ABOUT_KEYS = ['For a tool or another site, see ', link('API access', '#/api-terms'), '.'];

  function clock(ms) {
    var d = new Date(ms);
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  }

  function limitParts(until) {
    if (window.CSAuth && window.CSAuth.user()) {
      return ["You reached today's limit. It resets at " + clock(until) + '. '].concat(ABOUT_KEYS);
    }
    return ["You reached today's limit for visitors. ", link('Log in', '#/account/login'), ' or ',
      link('create a free account', '#/account/register'), ' to continue. '].concat(ABOUT_KEYS);
  }

  function blockedParts() {
    var hash = location.hash || '';
    // In a frame on another site the browser never sends the pass, whatever
    // the visitor allows.
    if (window.top !== window && /[?&]embed=1(&|$)/.test(hash)) {
      var page = hash.replace(/([?&])embed=1(&|$)/, function (_, before, after) { return after ? before : ''; });
      var a = link('Open this page on the analyzer', location.origin + location.pathname + page);
      a.target = '_blank';
      a.rel = 'noopener';
      return ['This site cannot show the data here. ', a];
    }
    return ['This site needs cookies to load data. Allow cookies for this site and reload.'];
  }

  // The minute is rounded up, so the time shown is never too early.
  function waitParts(until) {
    return ['Too many visitors from your network right now. Data loads again from ' + clock(Math.ceil(until / 60000) * 60000) + '.'];
  }

  function render() {
    clearTimeout(timer);
    var limit = window.CSApi.limitedUntil(), wait = window.CSApi.passRetryAt(), until = limit || wait;
    if (until) timer = setTimeout(render, Math.min(until - Date.now(), CHECK_MS));
    var parts = limit ? limitParts(limit) : window.CSApi.passBlocked() ? blockedParts() : wait ? waitParts(wait) : [];
    // Writing the same text again would make a screen reader repeat it.
    var text = parts.map(function (part) { return part.href ? part.textContent + part.href : part; }).join('');
    if (text === shown) return;
    shown = text;
    if (!parts.length) { el.hidden = true; return; }
    if (!el) {
      el = document.createElement('div');
      el.className = 'api-limit-banner';
      el.setAttribute('role', 'status');
      document.body.appendChild(el);
    }
    el.textContent = '';
    parts.forEach(function (part) {
      el.appendChild(typeof part === 'string' ? document.createTextNode(part) : part);
    });
    el.hidden = false;
  }

  // checkLogin finds a login in another tab, such as after the link in the
  // activation mail: the event of auth.js then ends the limit here.
  function checkLogin() {
    if (document.visibilityState !== 'visible' || !window.CSApi.limitedUntil()) return;
    if (!window.CSAuth || !window.CSAuth.isEnabled()) return;
    var since = Date.now() - loginCheckedAt;
    if (since >= 0 && since < LOGIN_CHECK_MS) return;
    loginCheckedAt = Date.now();
    window.CSAuth.refreshMe().catch(function () {}); // the next time asks again
  }

  window.addEventListener('cs-api-limited', render);
  window.addEventListener('cs-api-pass-blocked', render);
  window.addEventListener('cs-api-pass-wait', render);
  window.addEventListener('cs-api-pass-unblocked', render);
  window.addEventListener('cs-auth-changed', render);
  document.addEventListener('visibilitychange', function () {
    render();
    checkLogin();
  });
})();
