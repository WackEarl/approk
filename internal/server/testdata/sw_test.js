"use strict";
// Runs static/sw.js against a fake service worker scope. Usage: node sw_test.js <path to sw.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

// The server fills the placeholder with a hash of the UI files; the test uses a fixed one.
const VERSION = "0123456789ab";
const CACHE_NAME = `approk-ui-${VERSION}`;
const raw = fs.readFileSync(process.argv[2], "utf8");
assert.ok(raw.includes("__ASSET_VERSION__"), "sw.js must carry the cache version placeholder");
const src = raw.replaceAll("__ASSET_VERSION__", VERSION);

const CHROME = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36";
const FIREFOX = "Mozilla/5.0 (X11; Linux x86_64; rv:130.0) Gecko/20100101 Firefox/130.0";
const SAFARI = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.4 Mobile/15E148 Safari/604.1";

// opts.notes: the notifications that are on screen; opts.ua: the user agent; opts.brokenState: the state cache fails.
function scope(fetchImpl, pushManager, opts = {}) {
  const handlers = {};
  const stores = new Map(); // cache name -> Map(path -> response)
  const log = { put: 0, skipWaiting: 0, claim: 0, deleted: [], opened: [], added: [], shown: [], openWindow: [], fetches: 0 };
  const windows = [];
  const caches = {
    async open(name) {
      log.opened.push(name);
      if (!stores.has(name)) stores.set(name, new Map());
      const m = stores.get(name);
      if (opts.brokenState && name === "approk-push-state") throw new Error("storage unavailable");
      return {
        async addAll(paths) { log.added.push(...paths); paths.forEach((p) => m.set(p, "cached:" + p)); },
        async put(key, res) { log.put++; m.set(key, await res.text()); },
        async match(key) { return m.has(key) ? new Response(m.get(key)) : undefined; },
      };
    },
    async keys() { return [...stores.keys()]; },
    async delete(name) { log.deleted.push(name); return stores.delete(name); },
    async match(req) {
      const p = new URL(typeof req === "string" ? "https://approk.example" + req : req.url).pathname;
      for (const m of stores.values()) if (m.has(p)) return m.get(p);
      return undefined;
    },
  };
  const notes = opts.notes || [];
  const self = {
    location: { origin: "https://approk.example" },
    navigator: { userAgent: opts.ua || CHROME },
    addEventListener(type, fn) { handlers[type] = fn; },
    skipWaiting() { log.skipWaiting++; },
    clients: {
      claim() { log.claim++; },
      async matchAll(o) { log.matchAll = o; return windows; },
      async openWindow(u) { log.openWindow.push(u); },
    },
    registration: {
      async showNotification(title, options) { log.shown.push({ title, options }); },
      async getNotifications(filter) { return notes.filter((n) => !filter || !filter.tag || n.tag === filter.tag); },
      pushManager,
    },
  };
  const counted = async (...a) => { log.fetches++; return fetchImpl(...a); };
  const ctx = vm.createContext({ self, caches, fetch: counted, URL, Promise, atob, Uint8Array, Response });
  vm.runInContext(src, ctx);
  return { handlers, stores, log, ctx, windows };
}

async function dispatch(h, type, ev) {
  let waited;
  h[type]({ ...ev, waitUntil: (p) => { waited = p; }, respondWith: (p) => { ev.responded = true; waited = p; ev.result = p; } });
  return waited;
}

async function fetchEvent(h, req) {
  let responded = false, result;
  h.fetch({ request: req, respondWith: (p) => { responded = true; result = p; } });
  return { responded, result: responded ? await result : undefined };
}

const req = (path, o = {}) => ({ url: "https://approk.example" + path, method: "GET", mode: "cors", ...o });
const offline = async () => { throw new TypeError("Failed to fetch"); };

async function pushTests() {
  const pushEvent = (data) => ({ data: data === undefined ? null : { json: () => JSON.parse(data) } });
  const notified = async (s, ev) => { const w = await dispatch(s.handlers, "push", ev); await w; return s.log.shown; };

  // A push shows one notification with the title, the action name and the target.
  let s = scope(offline);
  let shown = await notified(s, pushEvent(JSON.stringify({
    title: "Approval needed", body: "deploy-app", url: "/approvals/ap1", tag: "approval:ap1", kind: "approval", ts: 1,
  })));
  assert.equal(shown.length, 1);
  assert.equal(shown[0].title, "Approval needed");
  assert.equal(shown[0].options.body, "deploy-app");
  assert.equal(shown[0].options.tag, "approval:ap1");
  assert.equal(shown[0].options.renotify, undefined, "a repeated message for the same approval (a retry) must not alert again");
  assert.equal(shown[0].options.data.url, "/approvals/ap1");
  assert.equal(shown[0].options.icon, "/static/icon-192.png");
  assert.equal(shown[0].options.actions, undefined, "no action buttons: nothing is approved from a notification");

  // A request with a document gets one read-only button that opens the document; a tampered path is ignored.
  s = scope(offline);
  shown = await notified(s, pushEvent(JSON.stringify({ title: "Approval needed", url: "/approvals/ap1", doc: "/documents/d1", tag: "approval:ap1", kind: "approval" })));
  assert.equal(JSON.stringify(shown[0].options.actions), JSON.stringify([{ action: "document", title: "Document" }]));
  assert.equal(shown[0].options.data.doc, "/documents/d1");
  for (const doc of ["https://evil.example/documents/x", "//evil.example", "/approvals/ap1", "documents/x", 5]) {
    s = scope(offline);
    shown = await notified(s, pushEvent(JSON.stringify({ title: "t", url: "/approvals/ap1", doc })));
    assert.equal(shown[0].options.actions, undefined, "doc " + JSON.stringify(doc));
  }
  s = scope(offline);
  await dispatch(s.handlers, "notificationclick", { action: "document", notification: { close() {}, data: { url: "/approvals/ap1", doc: "/documents/d1" } } });
  assert.deepEqual(s.log.openWindow, ["https://approk.example/documents/d1"]);
  s = scope(offline);
  await dispatch(s.handlers, "notificationclick", { action: "", notification: { close() {}, data: { url: "/approvals/ap1", doc: "/documents/d1" } } });
  assert.deepEqual(s.log.openWindow, ["https://approk.example/approvals/ap1"], "a click on the notification itself opens the approval");
  assert.equal(s.log.fetches, 0, "a push must not fetch anything");

  // Only the test notification, whose tag is always the same, alerts again.
  s = scope(offline);
  shown = await notified(s, pushEvent(JSON.stringify({ title: "Test notification", body: "b", url: "/account", tag: "test", kind: "test" })));
  assert.equal(shown[0].options.renotify, true);

  // A push without tag does not set renotify (the browser rejects renotify without a tag).
  s = scope(offline);
  shown = await notified(s, pushEvent(JSON.stringify({ title: "T", body: "b", url: "/runs/r1" })));
  assert.equal(shown[0].options.tag, undefined);
  assert.equal(shown[0].options.renotify, undefined);

  // Every push shows a notification, even an empty or unreadable one (browsers revoke the subscription otherwise).
  for (const ev of [pushEvent(), pushEvent("null"), pushEvent("42"), pushEvent('"text"'), pushEvent("[1]"), { data: { json() { throw new SyntaxError("bad json"); } } }, {}]) {
    s = scope(offline);
    shown = await notified(s, ev);
    assert.equal(shown.length, 1);
    assert.equal(shown[0].title, "approk");
    assert.equal(shown[0].options.data.url, "/");
  }
  // Wrong types are dropped, long texts are cut.
  s = scope(offline);
  shown = await notified(s, pushEvent(JSON.stringify({ title: { x: 1 }, body: 7, tag: [], url: { a: 1 } })));
  assert.equal(shown[0].title, "approk");
  assert.equal(shown[0].options.body, "");
  s = scope(offline);
  shown = await notified(s, pushEvent(JSON.stringify({ title: "t".repeat(500), body: "b".repeat(500), tag: "g".repeat(500) })));
  assert.equal(shown[0].title.length, 100);
  assert.equal(shown[0].options.body.length, 200);
  assert.equal(shown[0].options.tag.length, 100);

  // The target is always a path on this origin.
  for (const url of ["https://evil.example/x", "//evil.example/x", "javascript:alert(1)", "\\\\evil", "/\\evil.example", "evil", "", null, 5, "data:text/html,x", "http://approk.example/x"]) {
    s = scope(offline);
    shown = await notified(s, pushEvent(JSON.stringify({ title: "t", url })));
    assert.equal(shown[0].options.data.url, "/", "url " + JSON.stringify(url));
  }
  s = scope(offline);
  shown = await notified(s, pushEvent(JSON.stringify({ title: "t", url: "/approvals/ap1?x=1#top" })));
  assert.equal(shown[0].options.data.url, "/approvals/ap1?x=1#top");

  // Clicking closes the notification and opens the page; it never fetches, posts or navigates a window.
  const click = async (s, url) => {
    let closed = 0;
    const ev = { notification: { close() { closed++; }, data: url === undefined ? undefined : { url } } };
    await dispatch(s.handlers, "notificationclick", ev);
    return closed;
  };
  s = scope(offline);
  assert.equal(await click(s, "/approvals/ap1"), 1);
  assert.deepEqual(s.log.openWindow, ["https://approk.example/approvals/ap1"]);
  assert.equal(s.log.matchAll.type, "window");
  assert.equal(s.log.matchAll.includeUncontrolled, true);
  assert.equal(s.log.fetches, 0, "a click must not fetch anything: approving needs the page and the login");

  // A window that already shows the page is focused, not duplicated.
  s = scope(offline);
  let focused = 0, navigated = 0;
  s.windows.push({ url: "https://approk.example/runs", focus() { focused += 10; }, navigate() { navigated++; } });
  s.windows.push({ url: "https://approk.example/approvals/ap1", focus() { focused++; }, navigate() { navigated++; } });
  await click(s, "/approvals/ap1");
  assert.equal(focused, 1);
  assert.equal(s.log.openWindow.length, 0);
  // Another page of approk is left alone (someone may be typing there): the target opens next to it.
  s = scope(offline);
  s.windows.push({ url: "https://approk.example/runs", focus() { focused += 10; }, navigate() { navigated++; } });
  await click(s, "/approvals/ap2");
  assert.deepEqual(s.log.openWindow, ["https://approk.example/approvals/ap2"]);
  assert.equal(navigated, 0, "an open window is never navigated");

  // A tampered or missing target opens the start page.
  for (const url of [undefined, "https://evil.example/", "//evil.example", 7]) {
    s = scope(offline);
    await click(s, url);
    assert.deepEqual(s.log.openWindow, ["https://approk.example/"], String(url));
  }
  s = scope(offline);
  await dispatch(s.handlers, "notificationclick", { notification: { close() {}, data: null } });
  assert.deepEqual(s.log.openWindow, ["https://approk.example/"]);
  await withdrawTests();
  await subscriptionChangeTests();
}

// ---- Withdrawing a notification once the approval is decided ----
async function withdrawTests() {
  const pushEvent = (o) => ({ data: { json: () => o } });
  const closeMsg = (extra = {}) => pushEvent({ title: "Approval closed", body: "deploy-app", url: "/approvals/ap1", tag: "approval:ap1", kind: "approval", close: true, ...extra });
  const note = (tag) => { const n = { tag, closed: 0, close() { n.closed++; } }; return n; };
  // Delivers a message and returns the notifications it showed.
  const push = async (s, ev) => { const before = s.log.shown.length; const w = await dispatch(s.handlers, "push", ev); await w; return s.log.shown.slice(before); };

  // The notification with the tag is closed, the others stay, and nothing is shown or fetched.
  const a = note("approval:ap1"), a2 = note("approval:ap1"), b = note("approval:ap2");
  let s = scope(offline, undefined, { notes: [a, a2, b] });
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.deepEqual([a.closed, a2.closed, b.closed], [1, 1, 0]);
  assert.equal(s.log.fetches, 0, "a close message must not fetch anything");

  // Nothing to close is fine as well.
  s = scope(offline);
  assert.deepEqual(await push(s, closeMsg()), []);

  // Silent pushes are limited: after two in a row the notification is replaced by a quiet one that
  // keeps the tag (so it takes the place of the one on screen), then the count starts again.
  const open = note("approval:ap1");
  s = scope(offline, undefined, { notes: [open] });
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.deepEqual(await push(s, closeMsg()), []);
  let shown = await push(s, closeMsg());
  assert.equal(shown.length, 1, "the third close in a row shows a notification");
  assert.equal(shown[0].title, "Approval closed");
  assert.equal(shown[0].options.tag, "approval:ap1");
  assert.equal(shown[0].options.silent, true, "no sound or vibration");
  assert.equal(shown[0].options.renotify, undefined);
  assert.equal(shown[0].options.body, "deploy-app");
  assert.equal(shown[0].options.data.url, "/approvals/ap1");
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.equal((await push(s, closeMsg())).length, 1);

  // A push that shows a notification gives the silent pushes back.
  s = scope(offline);
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.equal((await push(s, pushEvent({ title: "Approval needed", body: "x", url: "/approvals/ap2", tag: "approval:ap2", kind: "approval" }))).length, 1);
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.deepEqual(await push(s, closeMsg()), []);
  assert.equal((await push(s, closeMsg())).length, 1);

  // Safari never keeps a silent push: its limit is final and removes the subscription.
  s = scope(offline, undefined, { ua: SAFARI, notes: [note("approval:ap1")] });
  for (let i = 0; i < 4; i++) {
    shown = await push(s, closeMsg());
    assert.equal(shown.length, 1, "close " + i + " on Safari shows a notification");
    assert.equal(shown[0].options.tag, "approval:ap1");
  }
  // Chrome's user agent also says Safari, and Firefox has neither: both may be silent.
  for (const ua of [CHROME, FIREFOX]) {
    s = scope(offline, undefined, { ua });
    assert.deepEqual(await push(s, closeMsg()), [], ua);
  }

  // Without a working counter the worker does not risk a silent push.
  s = scope(offline, undefined, { brokenState: true, notes: [note("approval:ap1")] });
  assert.equal((await push(s, closeMsg())).length, 1);
  // ...and a failing counter never keeps an announcement from being shown.
  s = scope(offline, undefined, { brokenState: true });
  assert.equal((await push(s, pushEvent({ title: "Approval needed", tag: "approval:ap3", kind: "approval" }))).length, 1);

  // A close message that cannot name a notification, or is not exactly close: true, is shown like any push.
  for (const extra of [{ tag: "" }, { close: "yes" }, { close: 1 }]) {
    s = scope(offline);
    shown = await push(s, closeMsg(extra));
    assert.equal(shown.length, 1, JSON.stringify(extra));
  }

  // The state cache survives an update of the worker.
  s = scope(offline);
  await push(s, closeMsg());
  await s.ctx.caches.open("approk-ui-v13");
  await dispatch(s.handlers, "activate", {});
  assert.deepEqual(s.log.deleted, ["approk-ui-v13"]);
  assert.ok(s.stores.has("approk-push-state"));
}

// ---- pushsubscriptionchange ----
// The server key is the bytes 1..5; its URL-safe base64 is "AQIDBAU".
const SERVER_KEY = "AQIDBAU";
const keyBuf = (arr) => Uint8Array.from(arr).buffer;
const goodKey = keyBuf([1, 2, 3, 4, 5]);
const sub = (endpoint, key = goodKey) => {
  const o = { endpoint, options: { applicationServerKey: key }, unsubscribed: 0,
    toJSON() { return { endpoint, expirationTime: null, keys: { p256dh: "P-" + endpoint, auth: "A-" + endpoint } }; },
    async unsubscribe() { o.unsubscribed++; return true; } };
  return o;
};
const json = (status, body) => ({ ok: status >= 200 && status < 300, status, json: async () => body });

// A fake server and push manager that record what the worker does.
function changeEnv({ me = json(200, { csrf_token: "CSRF1" }), state = json(200, { enabled: true, public_key: SERVER_KEY }), resub = json(200, { id: "d1" }), permission = "granted", subscribed } = {}) {
  const calls = [];
  const fetchImpl = async (path, init = {}) => {
    calls.push({ path, method: init.method || "GET", headers: init.headers || {}, body: init.body ? JSON.parse(init.body) : undefined, credentials: init.credentials });
    if (path === "/api/v1/me") return me;
    if (path === "/api/v1/me/push") return state;
    if (path === "/api/v1/me/push/resubscribe") return resub;
    throw new Error("unexpected request to " + path);
  };
  const pm = { subscribeCalls: [], permissionCalls: 0,
    async permissionState(o) { pm.permissionCalls++; return permission; },
    async subscribe(o) { pm.subscribeCalls.push(o); return subscribed || sub("https://push.example/fresh"); } };
  return { calls, pm, s: scope(fetchImpl, pm) };
}
const change = async (env, ev) => { const w = await dispatch(env.s.handlers, "pushsubscriptionchange", ev); await w; };

async function subscriptionChangeTests() {
  // The browser already made the new subscription (Chrome): it is handed to the server with the CSRF token.
  let e = changeEnv();
  const old = sub("https://push.example/old");
  const fresh = sub("https://push.example/fresh");
  await change(e, { oldSubscription: old, newSubscription: fresh });
  assert.deepEqual(e.calls.map((c) => c.method + " " + c.path), ["GET /api/v1/me", "GET /api/v1/me/push", "POST /api/v1/me/push/resubscribe"]);
  const post = e.calls[2];
  assert.equal(post.headers["X-CSRF-Token"], "CSRF1");
  assert.equal(post.credentials, "same-origin", "the session cookie goes along");
  assert.deepEqual(post.body, { endpoint: "https://push.example/fresh", expirationTime: null, keys: { p256dh: "P-https://push.example/fresh", auth: "A-https://push.example/fresh" }, old_endpoint: "https://push.example/old" });
  assert.equal(e.pm.subscribeCalls.length, 0, "no second subscription when the browser made one");
  assert.equal(fresh.unsubscribed, 0);

  // The browser gave only the old subscription (Firefox): the worker subscribes with the server key.
  e = changeEnv();
  await change(e, { oldSubscription: sub("https://push.example/old") });
  assert.equal(e.pm.subscribeCalls.length, 1);
  assert.equal(e.pm.subscribeCalls[0].userVisibleOnly, true);
  assert.deepEqual([...e.pm.subscribeCalls[0].applicationServerKey], [1, 2, 3, 4, 5]);
  assert.equal(e.calls.at(-1).body.endpoint, "https://push.example/fresh");
  assert.equal(e.calls.at(-1).body.old_endpoint, "https://push.example/old");

  // A new subscription made for another server key is dropped and replaced.
  e = changeEnv();
  const wrong = sub("https://push.example/wrong", keyBuf([9, 9, 9]));
  await change(e, { oldSubscription: old, newSubscription: wrong });
  assert.equal(wrong.unsubscribed, 1);
  assert.equal(e.pm.subscribeCalls.length, 1);
  assert.equal(e.calls.at(-1).body.endpoint, "https://push.example/fresh");

  // Nothing happens without the old subscription (the device is unknown), when the server has push off,
  // or when the permission is gone. Never a request that changes anything.
  for (const [name, ev, opts] of [
    ["no old subscription", { newSubscription: fresh }, {}],
    ["push off on the server", { oldSubscription: old, newSubscription: fresh }, { state: json(200, { enabled: false }) }],
    ["no csrf token", { oldSubscription: old, newSubscription: fresh }, { me: json(200, {}) }],
  ]) {
    e = changeEnv(opts);
    await change(e, ev);
    assert.ok(!e.calls.some((c) => c.method === "POST"), name);
  }
  e = changeEnv({ permission: "denied" });
  await change(e, { oldSubscription: old });
  assert.equal(e.pm.subscribeCalls.length, 0, "no subscription without permission");
  assert.ok(!e.calls.some((c) => c.method === "POST"));

  // An expired session ends quietly: the page offers to turn notifications on again.
  e = changeEnv({ me: json(401, { error: "login required" }) });
  await change(e, { oldSubscription: old, newSubscription: fresh });
  assert.deepEqual(e.calls.map((c) => c.path), ["/api/v1/me"]);
  // So does a network error.
  e = changeEnv();
  const s2 = scope(async () => { throw new TypeError("Failed to fetch"); }, e.pm);
  await change({ s: s2 }, { oldSubscription: old, newSubscription: fresh });

  // The server does not know the old device (removed on purpose): the new subscription is not kept.
  e = changeEnv({ resub: json(404, { code: "not_registered" }) });
  const unwanted = sub("https://push.example/unwanted");
  await change(e, { oldSubscription: old, newSubscription: unwanted });
  assert.equal(unwanted.unsubscribed, 1);

  // A failure of the server is not hidden by dropping the subscription.
  e = changeEnv({ resub: json(500, {}) });
  const kept = sub("https://push.example/kept");
  await change(e, { oldSubscription: old, newSubscription: kept });
  assert.equal(kept.unsubscribed, 0);

  // The worker talks only to these three paths, and never approves anything.
  assert.doesNotMatch(src, /\/approvals\/[^"']*["']\s*,\s*\{[^}]*POST/);
  const posts = [...src.matchAll(/apiJSON\(\s*"POST"\s*,\s*"([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(posts, ["/api/v1/me/push/resubscribe"]);
}

(async () => {
  // The cache name and the shell: install stores them and never skips waiting.
  let s = scope(offline);
  assert.match(src, new RegExp(`const CACHE = "${CACHE_NAME}"`));
  await dispatch(s.handlers, "install", {});
  assert.deepEqual(s.log.opened, [CACHE_NAME]);
  for (const p of ["/static/offline.html", "/static/pwa.js", "/static/push.js", "/static/app.js", "/static/style.css", "/static/icon-maskable-512.png", "/manifest.webmanifest"]) {
    assert.ok(s.log.added.includes(p), "precached: " + p);
  }
  assert.equal(s.log.skipWaiting, 0, "install must not skip waiting: the page offers the update");

  // SKIP_WAITING comes only from the page's message.
  s.handlers.message({ data: { type: "other" } });
  s.handlers.message({ data: null });
  assert.equal(s.log.skipWaiting, 0);
  s.handlers.message({ data: { type: "SKIP_WAITING" } });
  assert.equal(s.log.skipWaiting, 1);

  // Activation drops old caches, keeps the current one and takes control.
  s = scope(offline);
  await s.ctx.caches.open("approk-ui-v13");
  await s.ctx.caches.open("approk-ui-v14");
  await s.ctx.caches.open(CACHE_NAME);
  await s.ctx.caches.open("approk-push-state");
  await dispatch(s.handlers, "activate", {});
  assert.deepEqual(s.log.deleted, ["approk-ui-v13", "approk-ui-v14"], "the push state is kept");
  assert.equal(s.log.claim, 1);

  // A navigation without a network shows the offline page.
  s = scope(offline);
  await dispatch(s.handlers, "install", {});
  let r = await fetchEvent(s.handlers, req("/runs/abc", { mode: "navigate" }));
  assert.equal(r.responded, true);
  assert.equal(r.result, "cached:/static/offline.html");

  // An answer of the server is never replaced, not even an error.
  for (const status of [200, 401, 500]) {
    s = scope(async () => ({ status }));
    await dispatch(s.handlers, "install", {});
    r = await fetchEvent(s.handlers, req("/", { mode: "navigate" }));
    assert.equal(r.result.status, status);
  }

  // Pages, API and everything else that is not the shell goes to the network untouched.
  s = scope(async () => ({ status: 200 }));
  await dispatch(s.handlers, "install", {});
  for (const q of [
    req("/api/v1/runs"), req("/runs"), req("/static/other.txt"), req("/probes/a/b"),
    req("/static/style.css", { method: "POST" }),
    { url: "https://elsewhere.example/static/style.css", method: "GET", mode: "cors" },
    { url: "https://elsewhere.example/", method: "GET", mode: "navigate" },
  ]) {
    assert.equal((await fetchEvent(s.handlers, q)).responded, false, q.url);
  }

  // Shell files come from the cache first, from the network when missing.
  s = scope(async () => ({ status: 200, from: "network" }));
  await dispatch(s.handlers, "install", {});
  r = await fetchEvent(s.handlers, req("/static/style.css"));
  assert.equal(r.result, "cached:/static/style.css");
  s.stores.get(CACHE_NAME).delete("/static/style.css");
  r = await fetchEvent(s.handlers, req("/static/style.css"));
  assert.equal(r.result.from, "network");

  // Nothing but the install step writes to the UI cache: pages are never stored. The one other
  // write is the small counter of the push handler, in a cache of its own.
  assert.equal(s.log.put, 0);
  assert.deepEqual([...src.matchAll(/\.put\(([^,]*),/g)].map((m) => m[1]), ["STREAK"]);
  assert.doesNotMatch(src, /cache\.put/);
  await pushTests();
  console.log("sw ok");
})().catch((e) => { console.error(e); process.exit(1); });
