"use strict";
// Runs static/sw.js against a fake service worker scope. Usage: node sw_test.js <path to sw.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const src = fs.readFileSync(process.argv[2], "utf8");

function scope(fetchImpl) {
  const handlers = {};
  const stores = new Map(); // cache name -> Map(path -> response)
  const log = { put: 0, skipWaiting: 0, claim: 0, deleted: [], opened: [], added: [] };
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
    clients: { claim() { log.claim++; } },
  };
  const ctx = vm.createContext({ self, caches, fetch: fetchImpl, URL, Promise });
  vm.runInContext(src, ctx);
  return { handlers, stores, log, ctx };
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

(async () => {
  // The cache name and the shell: install stores them and never skips waiting.
  let s = scope(offline);
  assert.match(src, /const CACHE = "approk-ui-v14"/);
  await dispatch(s.handlers, "install", {});
  assert.deepEqual(s.log.opened, ["approk-ui-v14"]);
  for (const p of ["/static/offline.html", "/static/pwa.js", "/static/app.js", "/static/style.css", "/static/icon-maskable-512.png", "/manifest.webmanifest"]) {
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
  await dispatch(s.handlers, "activate", {});
  assert.deepEqual(s.log.deleted, ["approk-ui-v13"]);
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
  s.stores.get("approk-ui-v14").delete("/static/style.css");
  r = await fetchEvent(s.handlers, req("/static/style.css"));
  assert.equal(r.result.from, "network");

  // Nothing but the install step writes to the cache: pages are never stored.
  assert.equal(s.log.put, 0);
  assert.doesNotMatch(src, /cache\.put|\.put\(/);
  console.log("sw ok");
})().catch((e) => { console.error(e); process.exit(1); });
