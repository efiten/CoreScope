/* What the API key tabs of the account page (api-keys.js) and of the admin
 * area (admin-api.js) share. */
(function () {
  'use strict';
  // A second click or tap that was meant for the first button must not hit the
  // confirm button that took its place.
  var CONFIRM_AFTER_MS = 500;

  // tooSoon tells whether click event e on a confirm button came too early.
  // shownAt is the performance.now() of when the button appeared. The keyboard
  // has detail 0; its focus is not on the confirm button yet.
  function tooSoon(e, shownAt) {
    return !!e.detail && (e.detail > 1 || performance.now() - shownAt < CONFIRM_AFTER_MS);
  }

  function num(n) { return Number(n || 0).toLocaleString('en-US'); }
  function plural(n, word) { return num(n) + ' ' + word + (Number(n) === 1 ? '' : 's'); }

  function limitsHtml(k) {
    return '<p>Limits: ' + plural(k.perDay, 'request') + ' per day, ' + num(k.perMinute) + ' per minute, burst ' +
      num(k.burst) + '. Live feed: ' + (k.liveFeed ? 'yes' : 'no') + '.</p>';
  }

  // fieldHtml: id, label and control are markup of the caller.
  function fieldHtml(id, label, control) {
    return '<label class="account-field" for="' + id + '"><span>' + label + '</span>' + control + '</label>';
  }

  window.CSApiKeyUi = { tooSoon: tooSoon, num: num, plural: plural, limitsHtml: limitsHtml, fieldHtml: fieldHtml };
})();
