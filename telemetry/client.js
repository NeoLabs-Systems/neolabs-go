// NeoLabs telemetry for the landing page and the web app. Events go to this
// server only, which checks them against the app's manifest and forwards
// counts to NeoAnalytics. No cookies, identifiers, paths, URLs or texts are sent.
(function () {
  'use strict';
  var nav = navigator;
  if (nav.doNotTrack === '1' || window.doNotTrack === '1' || nav.globalPrivacyControl === true) return;
  var relay = '/_neolabs/telemetry';
  var page = /^\/app(\/|$)/.test(location.pathname) ? 'app' : 'landing';
  var queue = {};

  function add(name, props, n) {
    var key = name + '|' + JSON.stringify(props || {});
    var e = queue[key] || (queue[key] = { name: name, props: props || {}, count: 0 });
    e.count = Math.min(e.count + (n || 1), 1000);
  }

  function flush(beacon) {
    var events = Object.keys(queue).map(function (k) { return queue[k]; });
    queue = {};
    if (!events.length) return;
    var body = JSON.stringify({ events: events });
    if (beacon && nav.sendBeacon) {
      nav.sendBeacon(relay, new Blob([body], { type: 'application/json' }));
      return;
    }
    try {
      fetch(relay, { method: 'POST', body: body, keepalive: true, credentials: 'omit',
        headers: { 'Content-Type': 'application/json', 'X-NeoLabs-Client': 'web' } }).catch(function () {});
    } catch (_) {}
  }

  add('web_views', { page: page });

  function reportLoad() {
    var t = performance.getEntriesByType && performance.getEntriesByType('navigation')[0];
    if (!t || !t.loadEventEnd) return;
    var s = t.loadEventEnd / 1000;
    add('web_load', { duration: s < 1 ? '<1s' : s < 3 ? '1-3s' : s < 10 ? '3-10s' : '10s+' });
    flush(false);
  }
  if (document.readyState === 'complete') setTimeout(reportLoad, 0);
  else window.addEventListener('load', function () { setTimeout(reportLoad, 0); }, { once: true });

  var errors = 0;
  function onError() { if (errors++ < 50) add('client_errors', { client: 'web' }); }
  window.addEventListener('error', onError);
  window.addEventListener('unhandledrejection', onError);

  // One active minute per visible minute; only the web app counts as usage.
  if (page === 'app') {
    setInterval(function () {
      if (document.visibilityState === 'visible') add('client_active', { client: 'web' });
    }, 60000);
  }
  setInterval(function () { flush(false); }, 5 * 60000);
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'hidden') flush(true);
  });
})();
