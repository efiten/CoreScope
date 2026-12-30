/* #/api-terms: how to get an API key, and the operator's terms (GET
 * /api/terms). Only when /api/config/client has userManagement.apiAccess
 * (roles.js sets window.MC_USER_MGMT). Refused clients get a link here. */
(function () {
  'use strict';

  function mode() { return (window.MC_USER_MGMT && window.MC_USER_MGMT.apiAccess) || ''; }

  // The placeholder is never a real key.
  function curlExample() {
    var url = new URL(window.CSApi.url('/api/nodes?limit=50'), location.href).href;
    return 'curl -H "Authorization: Bearer csk_..." "' + url + '"';
  }

  function bodyHtml() {
    return '<p>You do not need a key to use this site in your browser. ' + (mode() === 'observe'
      ? 'Other sites and tools will need an API key to read its data.</p><p><strong>API keys are not required yet.</strong> Requests without a key still work for now.</p>'
      : 'Other sites and tools need an API key to read its data.</p>') +
      '<h3>How to get a key</h3>' +
      '<ol>' +
      '<li>Log in, or create a free account.</li>' +
      '<li><a href="#/account?tab=api">Request a key</a> on your account page. An admin reviews the request.</li>' +
      '<li>After approval, create the key on the same page and send it with every request:</li>' +
      '</ol>' +
      '<pre class="api-example" tabindex="0">' + escapeHtml(curlExample()) + '</pre>' +
      '<p class="account-hint">Send the key only in this header, never in the URL. Do not put it in a web page: everyone can read it there.</p>' +
      '<h3>Terms</h3>' +
      '<div class="api-terms-text" id="apiTermsText"></div>' +
      '<p class="account-msg" id="apiTermsMsg" role="status"></p>';
  }

  function loadTerms() {
    var gen = viewGeneration();
    return window.CSAuth.request('GET', '/api/terms').then(function (r) {
      if (gen !== viewGeneration()) return;
      if (!r.ok) { window.CSAuth.say('apiTermsMsg', window.CSAuth.errText(r), false); return; }
      document.getElementById('apiTermsText').textContent = r.data.text;
    }, function () {
      if (gen === viewGeneration()) window.CSAuth.say('apiTermsMsg', 'Network error, try again.', false);
    });
  }

  function init(app) {
    // The heading is there at once: the router moves the focus to it.
    app.innerHTML = '<div class="account-page"><div class="account-card account-card-tabs api-terms-page"><h2>API access</h2><div id="apiTermsBody"></div></div></div>';
    var body = document.getElementById('apiTermsBody');
    if (window.CSApi.anonymous) { body.innerHTML = window.CSBeta.classicOnlyHtml('API access'); return; }
    var gen = viewGeneration();
    Promise.resolve(window.MeshConfigReady).then(function () {
      if (gen !== viewGeneration()) return;
      if (!mode()) { body.innerHTML = '<p>API keys are not enabled on this site.</p>'; return; }
      body.innerHTML = bodyHtml();
      return loadTerms();
    });
  }

  registerPage('api-terms', { init: init, destroy: function () {} });
})();
