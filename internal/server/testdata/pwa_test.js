"use strict";
// Runs static/pwa.js (the service worker registration and the update prompt)
// against a fake browser. Usage: node pwa_test.js <path to pwa.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const src = fs.readFileSync(process.argv[2], "utf8");
assert.doesNotMatch(src, /innerHTML|outerHTML|insertAdjacentHTML/, "no markup from strings");

function el(tag) {
  const e = {
    tag, children: [], attrs: {}, listeners: {}, disabled: false, className: "", id: "", type: "", _text: "",
    setAttribute(k, v) { e.attrs[k] = v; },
    addEventListener(t, f) { e.listeners[t] = f; },
    append(...c) { e.children.push(...c); },
    set textContent(v) { e._text = String(v); },
    get textContent() { return e._text; },
  };
  return e;
}

function browser({ controller, waiting, registerFails = false, noSW = false }) {
  const doc = { hidden: false, listeners: {}, body: el("body"), created: [],
    createElement(t) { const e = el(t); doc.created.push(e); return e; },
    getElementById(id) { return doc.body.children.find((c) => c.id === id) || null; },
    addEventListener(t, f) { doc.listeners[t] = f; } };
  const swc = { controller, listeners: {} };
  swc.addEventListener = (t, f) => { swc.listeners[t] = f; };
  const posted = [];
  const waitingWorker = waiting ? { postMessage: (m) => posted.push(m) } : null;
  const reg = { waiting: waitingWorker, installing: null, listeners: {}, updates: 0,
    addEventListener(t, f) { reg.listeners[t] = f; },
    async update() { reg.updates++; } };
  swc.register = async (url) => { if (registerFails) throw new Error("denied"); swc.url = url; return reg; };
  const intervals = [];
  const win = { location: { reloads: 0, reload() { win.location.reloads++; } } };
  const navigator = noSW ? {} : { serviceWorker: swc };
  const ctx = vm.createContext({ document: doc, navigator, window: win, setInterval: (f, ms) => intervals.push([f, ms]), Promise });
  vm.runInContext(src, ctx);
  return { doc, swc, reg, posted, win, intervals, waitingWorker };
}

const tick = () => new Promise((r) => setImmediate(r));

(async () => {
  // An old page with a waiting update offers it once, with a labelled button.
  let b = browser({ controller: {}, waiting: true });
  await tick();
  assert.equal(b.swc.url, "/sw.js");
  const banner = b.doc.getElementById("update-banner");
  assert.ok(banner, "banner");
  assert.equal(banner.attrs.role, "status");
  const [text, btn] = banner.children;
  assert.equal(text._text, "A new version of approk is available.");
  assert.equal(btn._text, "Reload");
  assert.equal(btn.type, "button");
  assert.equal(btn.className, "update-reload");

  // Nothing happens without the click: no message, no reload, even when the controller changes.
  b.swc.listeners.controllerchange();
  assert.equal(b.posted.length, 0);
  assert.equal(b.win.location.reloads, 0);
  // The click activates the waiting worker; the reload follows its takeover, once per change.
  btn.listeners.click();
  assert.equal(JSON.stringify(b.posted), '[{"type":"SKIP_WAITING"}]');
  assert.equal(btn.disabled, true);
  b.swc.listeners.controllerchange();
  assert.equal(b.win.location.reloads, 1);

  // A second offer does not stack banners.
  b = browser({ controller: {}, waiting: true });
  await tick();
  b.reg.listeners.updatefound();
  assert.equal(b.doc.body.children.length, 1);

  // First install (no controller yet): no prompt, and the takeover does not reload the page.
  b = browser({ controller: null, waiting: false });
  await tick();
  b.reg.installing = { state: "installing", listeners: {}, addEventListener(t, f) { this.listeners[t] = f; } };
  b.reg.listeners.updatefound();
  b.reg.installing.state = "installed";
  b.reg.installing.listeners.statechange();
  b.swc.listeners.controllerchange();
  assert.equal(b.doc.body.children.length, 0);
  assert.equal(b.win.location.reloads, 0);

  // A new version found later is offered when it has installed, not before.
  b = browser({ controller: {}, waiting: false });
  await tick();
  const w = { state: "installing", listeners: {}, posted: [], addEventListener(t, f) { this.listeners[t] = f; }, postMessage(m) { this.posted.push(m); } };
  b.reg.installing = w;
  b.reg.listeners.updatefound();
  w.listeners.statechange();
  assert.equal(b.doc.body.children.length, 0, "still installing");
  w.state = "installed";
  w.listeners.statechange();
  assert.equal(b.doc.body.children.length, 1);
  b.doc.body.children[0].children[1].listeners.click();
  assert.equal(JSON.stringify(w.posted), '[{"type":"SKIP_WAITING"}]');

  // It looks for a new version when the page becomes visible again, and hourly.
  assert.equal(b.reg.updates, 0);
  b.doc.hidden = true;
  b.doc.listeners.visibilitychange();
  assert.equal(b.reg.updates, 0);
  b.doc.hidden = false;
  b.doc.listeners.visibilitychange();
  assert.equal(b.reg.updates, 1);
  assert.equal(b.intervals.length, 1);
  assert.equal(b.intervals[0][1], 3600000);
  b.intervals[0][0]();
  assert.equal(b.reg.updates, 2);

  // A failing registration or a browser without service workers breaks nothing.
  b = browser({ controller: {}, registerFails: true });
  await tick();
  assert.equal(b.doc.body.children.length, 0);
  b = browser({ noSW: true });
  assert.equal(b.doc.body.children.length, 0);
  console.log("pwa ok");
})().catch((e) => { console.error(e); process.exit(1); });
