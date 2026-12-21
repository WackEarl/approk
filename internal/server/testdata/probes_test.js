"use strict";
// Runs the live status script of static/app.js against a fake page.
// Usage: node probes_test.js <path to app.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const src = fs.readFileSync(process.argv[2], "utf8");

// One probe mark inside a row, as the templates render them.
function mark(key) {
  const parts = { ".probe-state": { className: "" }, ".probe-text": { textContent: "" }, ".probe-detail": { textContent: "" }, ".probe-time": { textContent: "" } };
  const row = { querySelector: (q) => parts[q] || null };
  const el = { dataset: { probe: key, state: "pending" }, parts, row, querySelector: (q) => (q === ".probe-state" || q === ".probe-text" ? parts[q] : null), closest: () => row };
  return el;
}

function page(keys, respond) {
  const marks = keys.map(mark);
  const urls = [];
  const again = { hidden: true, disabled: false, listeners: {}, addEventListener(t, f) { again.listeners[t] = f; } };
  const intervals = [];
  const doc = {
    hidden: false,
    getElementById: () => null,
    addEventListener() {},
    querySelectorAll: (q) => (q === "[data-probe]" ? marks : []),
    querySelector: (q) => (q === ".probe-refresh" ? again : null),
  };
  const fetch = async (url, opts) => {
    urls.push(url);
    assert.equal(opts.credentials, "same-origin");
    return respond(url);
  };
  const ctx = vm.createContext({ document: doc, window: { fetch, addEventListener() {} }, location: { hash: "" }, fetch, setInterval: (f, ms) => intervals.push([f, ms]), encodeURIComponent, Promise, Set, Date, isNaN });
  vm.runInContext(src, ctx);
  return { marks, urls, again, intervals };
}

const ok = (body) => ({ ok: true, status: 200, json: async () => body });
const tick = () => new Promise((r) => setImmediate(r));
const result = (key, state, detail) => ({ key, state, detail, checked_at: "2026-12-08T10:00:00Z" });

(async () => {
  // Six probes of two aliases: two requests, not six.
  const keys = ["dock/a", "dock/b", "dock/c", "dock/d", "web/x", "web/y"];
  const answers = {
    "/probes/dock": { alias: "dock", probes: keys.slice(0, 4).map((k, i) => result(k, i === 1 ? "failed" : "ok", "d " + k)) },
    "/probes/web": { alias: "web", probes: keys.slice(4).map((k) => result(k, "unknown", "w " + k)) },
  };
  let p = page(keys, (url) => ok(answers[url.split("?")[0]]));
  await tick();
  await tick();
  assert.deepEqual(p.urls.sort(), ["/probes/dock", "/probes/web"]);
  assert.equal(p.marks[0].dataset.state, "ok");
  assert.equal(p.marks[1].dataset.state, "failed");
  assert.equal(p.marks[1].parts[".probe-text"].textContent, "not ok");
  assert.equal(p.marks[1].row.querySelector(".probe-detail").textContent, "d dock/b");
  assert.equal(p.marks[4].dataset.state, "unknown");
  assert.equal(p.marks[5].row.querySelector(".probe-detail").textContent, "w web/y");

  // The same probe shown twice on a page (list and card) is requested once and both marks update.
  p = page(["dock/a", "dock/a"], () => ok({ alias: "dock", probes: [result("dock/a", "ok", "")] }));
  await tick();
  await tick();
  assert.deepEqual(p.urls, ["/probes/dock"]);
  assert.equal(p.marks[0].dataset.state, "ok");
  assert.equal(p.marks[1].dataset.state, "ok");

  // "Check again" asks with refresh=1, one request per alias.
  p = page(keys, (url) => ok(answers[url.split("?")[0]]));
  await tick();
  await tick();
  p.urls.length = 0;
  assert.equal(p.again.hidden, false);
  await p.again.listeners.click();
  assert.deepEqual(p.urls.sort(), ["/probes/dock?refresh=1", "/probes/web?refresh=1"]);
  assert.equal(p.again.disabled, false);

  // A probe missing from the answer, or a failing request, shows "unknown" for the affected marks only.
  p = page(["dock/a", "dock/b", "web/x"], (url) => (url.startsWith("/probes/web") ? { ok: false, status: 500, json: async () => ({}) } : ok({ alias: "dock", probes: [result("dock/a", "ok", "")] })));
  await tick();
  await tick();
  assert.equal(p.marks[0].dataset.state, "ok");
  assert.equal(p.marks[1].dataset.state, "unknown");
  assert.equal(p.marks[2].dataset.state, "unknown");
  assert.match(p.marks[2].row.querySelector(".probe-detail").textContent, /could not be loaded \(HTTP 500\)/);

  // The page repeats the check every 30 s.
  assert.ok(p.intervals.some(([, ms]) => ms === 30000));
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
