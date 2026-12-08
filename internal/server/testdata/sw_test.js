"use strict";
// Runs static/sw.js against a fake service worker scope. Usage: node sw_test.js <path to sw.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const src = fs.readFileSync(process.argv[2], "utf8");

function scope(fetchImpl) {
  const handlers = {};
  const stores = new Map(); // cache name -> Map(path -> response)
  const log = { put: 0, skipWaiting: 0, claim: 0, deleted: [], opened: [], added: [], shown: [], openWindow: [], fetches: 0 };
  const windows = [];
  const caches = {
    async open(name) {
      log.opened.push(name);
      if (!stores.has(name)) stores.set(name, new Map());
      const m = stores.get(name);
      return {
        async addAll(paths) { log.added.push(...paths); paths.forEach((p) => m.set(p, "cached:" + p)); },
        async put() { log.put++; },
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
  const self = {
    location: { origin: "https://approk.example" },
    addEventListener(type, fn) { handlers[type] = fn; },
    skipWaiting() { log.skipWaiting++; },
    clients: {
      claim() { log.claim++; },
      async matchAll(o) { log.matchAll = o; return windows; },
      async openWindow(u) { log.openWindow.push(u); },
    },
    registration: { async showNotification(title, options) { log.shown.push({ title, options }); } },
  };
  const counted = async (...a) => { log.fetches++; return fetchImpl(...a); };
  const ctx = vm.createContext({ self, caches, fetch: counted, URL, Promise });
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
  assert.equal(shown[0].options.renotify, true, "a newer notification with the same tag alerts again");
  assert.equal(shown[0].options.data.url, "/approvals/ap1");
  assert.equal(shown[0].options.icon, "/static/icon-192.png");
  assert.equal(shown[0].options.actions, undefined, "no action buttons: nothing is approved from a notification");
  assert.equal(s.log.fetches, 0, "a push must not fetch anything");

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
  assert.doesNotMatch(src, /method:\s*["']POST|pushsubscriptionchange/, "the worker neither posts nor handles subscription changes");
}

(async () => {
  // The cache name and the shell: install stores them and never skips waiting.
  let s = scope(offline);
  assert.match(src, /const CACHE = "approk-ui-v15"/);
  await dispatch(s.handlers, "install", {});
  assert.deepEqual(s.log.opened, ["approk-ui-v15"]);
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
  await s.ctx.caches.open("approk-ui-v15");
  await dispatch(s.handlers, "activate", {});
  assert.deepEqual(s.log.deleted, ["approk-ui-v13", "approk-ui-v14"]);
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
  s.stores.get("approk-ui-v15").delete("/static/style.css");
  r = await fetchEvent(s.handlers, req("/static/style.css"));
  assert.equal(r.result.from, "network");

  // Nothing but the install step writes to the cache: pages are never stored.
  assert.equal(s.log.put, 0);
  assert.doesNotMatch(src, /cache\.put|\.put\(/);
  await pushTests();
  console.log("sw ok");
})().catch((e) => { console.error(e); process.exit(1); });
