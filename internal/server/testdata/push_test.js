"use strict";
// Runs static/push.js (the Notifications section of the account page) against
// a fake browser. Usage: node push_test.js <path to push.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const src = fs.readFileSync(process.argv[2], "utf8");
assert.doesNotMatch(src, /innerHTML|outerHTML|insertAdjacentHTML/, "no markup from strings");

const SERVER_KEY = Buffer.concat([Buffer.from([4]), Buffer.alloc(64, 7)]);
const OTHER_KEY = Buffer.concat([Buffer.from([4]), Buffer.alloc(64, 9)]);
const asArrayBuffer = (b) => b.buffer.slice(b.byteOffset, b.byteOffset + b.byteLength);

function el(id, dataset = {}) {
  const e = { id, dataset, hidden: false, disabled: false, textContent: "", listeners: {},
    addEventListener(t, f) { e.listeners[t] = f; } };
  return e;
}

const IOS_UA = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1";
const ANDROID_UA = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Mobile Safari/537.36";

// page builds the account page and a fake browser around push.js.
function page(o = {}) {
  const log = { order: [], fetches: [], subscribed: [], unsubscribed: 0, reloads: 0, requested: 0 };
  const els = {};
  if (!o.noSection) {
    els.push = el("push", { key: SERVER_KEY.toString("base64url"), csrf: "csrf-token" });
    for (const id of ["push-status", "push-state", "push-hint", "push-enable", "push-disable", "push-test"]) els[id] = el(id);
    els["push-hint"].hidden = true;
    for (const id of ["push-enable", "push-disable", "push-test"]) els[id].hidden = true;
  }
  const marks = [{ hidden: true }, { hidden: true }];
  const lis = [
    { dataset: { id: "dev-a" }, querySelector: () => marks[0] },
    { dataset: { id: "dev-b" }, querySelector: () => marks[1] },
  ];
  const doc = { getElementById: (id) => els[id] || null, querySelectorAll: (q) => (q === "#push-devices li" ? lis : []) };

  const existing = o.sub === undefined ? null : o.sub;
  const makeSub = (endpoint, keyBuf) => ({
    endpoint,
    options: { applicationServerKey: asArrayBuffer(keyBuf) },
    toJSON: () => ({ endpoint, expirationTime: null, keys: { p256dh: "pk", auth: "au" } }),
    async unsubscribe() { log.unsubscribed++; log.order.push("browser-unsubscribe"); return true; },
  });
  let current = existing ? makeSub(existing.endpoint, existing.key || SERVER_KEY) : null;
  const reg = { pushManager: {
    async getSubscription() { return current; },
    async subscribe(opts) {
      log.order.push("subscribe");
      log.subscribed.push(opts);
      if (o.subscribeFails) throw new Error("push service unreachable");
      current = makeSub("https://push.example/new", SERVER_KEY);
      return current;
    },
  } };

  const routes = o.routes || {};
  const fetch = async (path, init) => {
    log.order.push("fetch " + init.method + " " + path);
    log.fetches.push({ path, init, body: init.body ? JSON.parse(init.body) : undefined });
    const r = routes[init.method + " " + path] || { status: 200, body: {} };
    const res = typeof r === "function" ? r(init) : r;
    return { ok: res.status >= 200 && res.status < 300, status: res.status, json: async () => { if (res.notJSON) throw new SyntaxError("x"); return res.body; } };
  };
  const Notification = { permission: o.permission || "default",
    async requestPermission() { log.order.push("requestPermission"); log.requested++; Notification.permission = o.grant || "granted"; return o.grant || "granted"; } };
  const navigator = { userAgent: o.ua || ANDROID_UA, platform: o.platform || "Linux armv8l", maxTouchPoints: o.touch || 0 };
  if (o.navigatorStandalone !== undefined) navigator.standalone = o.navigatorStandalone;
  if (!o.noSW) navigator.serviceWorker = { ready: Promise.resolve(reg) };
  const win = { location: { reload() { log.reloads++; } } };
  if (!o.noPush) win.PushManager = function PushManager() {};
  if (o.displayStandalone !== undefined) win.matchMedia = (q) => ({ matches: q === "(display-mode: standalone)" && o.displayStandalone });
  const ctx = vm.createContext({ document: doc, navigator, window: win, fetch, atob, Uint8Array, JSON, Promise, Error, Notification: o.noNotification ? undefined : Notification });
  if (o.noNotification) delete ctx.Notification;
  if (!o.noPush) ctx.PushManager = win.PushManager;
  // "x" in window: the script tests `"PushManager" in window`, so the window object is the global.
  ctx.window = Object.assign(ctx, win);
  vm.runInContext(src, ctx);
  return { els, log, marks, Notification, getSub: () => current };
}

const tick = () => new Promise((r) => setTimeout(r, 5));
const shownButtons = (p) => ["push-enable", "push-disable", "push-test"].filter((id) => !p.els[id].hidden);

(async () => {
  // Another page: no section, nothing happens.
  let p = page({ noSection: true });
  await tick();
  assert.equal(p.log.fetches.length, 0);

  // iPhone in Safari (not installed): the install hint, no buttons, no requests.
  for (const o of [
    { ua: IOS_UA, noPush: true, noNotification: true, navigatorStandalone: false },
    { ua: IOS_UA, noPush: true, noNotification: true },
    { ua: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15", platform: "MacIntel", touch: 5, noPush: true, noNotification: true },
  ]) {
    p = page(o);
    await tick();
    assert.match(p.els["push-status"].textContent, /iPhone and iPad.*installed app/);
    assert.match(p.els["push-hint"].textContent, /Add to Home Screen/);
    assert.match(p.els["push-hint"].textContent, /iOS 16\.4/);
    assert.equal(p.els["push-hint"].hidden, false);
    assert.deepEqual(shownButtons(p), []);
    assert.equal(p.log.fetches.length, 0);
  }

  // iPhone with the app on the Home Screen: the normal flow.
  for (const o of [{ ua: IOS_UA, navigatorStandalone: true }, { ua: IOS_UA, displayStandalone: true }]) {
    p = page(o);
    await tick();
    assert.equal(p.els["push-status"].textContent, "Notifications are off on this device."); assert.equal(p.els["push-state"].textContent, "Off");
    assert.deepEqual(shownButtons(p), ["push-enable"]);
  }

  // A browser without Web Push says so.
  for (const o of [{ noPush: true }, { noNotification: true }, { noSW: true }]) {
    p = page(o);
    await tick();
    assert.match(p.els["push-status"].textContent, /cannot receive notifications/);
    assert.deepEqual(shownButtons(p), []);
    assert.equal(p.log.fetches.length, 0);
  }

  // Off: only "Enable notifications" is offered.
  p = page({});
  await tick();
  assert.equal(p.els["push-status"].textContent, "Notifications are off on this device."); assert.equal(p.els["push-state"].textContent, "Off");
  assert.deepEqual(shownButtons(p), ["push-enable"]);
  assert.equal(p.els["push-hint"].hidden, true);
  assert.equal(p.log.requested, 0, "the permission prompt only comes from a click");
  assert.equal(p.log.subscribed.length, 0);

  // Blocked in the browser: explained, nothing to click.
  p = page({ permission: "denied" });
  await tick();
  assert.match(p.els["push-status"].textContent, /blocked/);
  assert.match(p.els["push-hint"].textContent, /settings/);
  assert.deepEqual(shownButtons(p), []);

  // Enable: permission first (from the click), then subscribe with the server key, then register, then reload.
  p = page({ routes: { "POST /api/v1/me/push/subscriptions": { status: 201, body: { id: "dev-x" } } } });
  await tick();
  p.els["push-enable"].listeners.click();
  await tick();
  assert.deepEqual(p.log.order.filter((x) => !x.startsWith("fetch POST /api/v1/me/push/status")),
    ["requestPermission", "subscribe", "fetch POST /api/v1/me/push/subscriptions"]);
  assert.equal(p.log.subscribed[0].userVisibleOnly, true, "iOS and Chrome require userVisibleOnly");
  assert.deepEqual([...p.log.subscribed[0].applicationServerKey], [...SERVER_KEY], "the key of the server, decoded from base64url");
  const reg = p.log.fetches.find((f) => f.path === "/api/v1/me/push/subscriptions");
  assert.equal(reg.init.method, "POST");
  assert.equal(reg.init.credentials, "same-origin");
  assert.equal(reg.init.headers["X-CSRF-Token"], "csrf-token");
  assert.equal(reg.init.headers["Content-Type"], "application/json");
  assert.deepEqual(reg.body, { endpoint: "https://push.example/new", expirationTime: null, keys: { p256dh: "pk", auth: "au" } });
  assert.equal(p.log.reloads, 1);

  // Permission refused: no subscription, no request, a clear message; "default" (dismissed) lets the user retry.
  p = page({ grant: "denied" });
  await tick();
  p.els["push-enable"].listeners.click();
  await tick();
  assert.equal(p.log.subscribed.length, 0);
  assert.equal(p.log.fetches.length, 0);
  assert.match(p.els["push-status"].textContent, /Permission was not granted/);
  assert.deepEqual(shownButtons(p), []);
  p = page({ grant: "default" });
  await tick();
  p.els["push-enable"].listeners.click();
  await tick();
  assert.deepEqual(shownButtons(p), ["push-enable"]);

  // The server refuses the device: the browser subscription is dropped again, the reason is shown, no reload.
  p = page({ routes: { "POST /api/v1/me/push/subscriptions": { status: 409, body: { error: "this account already has the maximum number of devices" } } } });
  await tick();
  p.els["push-enable"].listeners.click();
  await tick();
  assert.equal(p.log.unsubscribed, 1);
  assert.equal(p.log.reloads, 0);
  assert.match(p.els["push-status"].textContent, /Could not turn on notifications: this account already has the maximum number of devices/);
  assert.deepEqual(shownButtons(p), ["push-enable"]);
  assert.equal(p.els["push-enable"].disabled, false);

  // The push service refuses the subscription.
  p = page({ subscribeFails: true });
  await tick();
  p.els["push-enable"].listeners.click();
  await tick();
  assert.match(p.els["push-status"].textContent, /push service unreachable/);
  assert.equal(p.log.fetches.length, 0);

  // On: registered device, shown as this device in the list.
  const on = { sub: { endpoint: "https://push.example/mine" }, routes: { "POST /api/v1/me/push/status": { status: 200, body: { registered: true, id: "dev-b" } } } };
  p = page(on);
  await tick();
  assert.equal(p.els["push-status"].textContent, "Notifications are on for this device."); assert.equal(p.els["push-state"].textContent, "On");
  assert.deepEqual(shownButtons(p), ["push-disable", "push-test"]);
  assert.deepEqual(p.log.fetches[0].body, { endpoint: "https://push.example/mine" });
  assert.deepEqual([p.marks[0].hidden, p.marks[1].hidden], [true, false]);

  // The server forgot the device (removed in the list elsewhere): the browser follows.
  p = page({ sub: { endpoint: "https://push.example/mine" }, routes: { "POST /api/v1/me/push/status": { status: 200, body: { registered: false } } } });
  await tick();
  assert.equal(p.log.unsubscribed, 1);
  assert.equal(p.els["push-status"].textContent, "Notifications are off on this device."); assert.equal(p.els["push-state"].textContent, "Off");
  assert.deepEqual(shownButtons(p), ["push-enable"]);

  // A subscription for an older server key is dropped on both sides.
  p = page({ sub: { endpoint: "https://push.example/old", key: OTHER_KEY } });
  await tick();
  assert.equal(p.log.unsubscribed, 1);
  assert.deepEqual(p.log.fetches.map((f) => f.path), ["/api/v1/me/push/unsubscribe"]);
  assert.deepEqual(shownButtons(p), ["push-enable"]);

  // The state cannot be read: said so, no button.
  p = page({ sub: { endpoint: "https://push.example/mine" }, routes: { "POST /api/v1/me/push/status": { status: 500, body: {}, notJSON: true } } });
  await tick();
  assert.match(p.els["push-status"].textContent, /Could not check the notification state: The server answered 500/);
  assert.deepEqual(shownButtons(p), []);

  // The state cannot be read: an "On" from before must not stay.
  p = page({ sub: { endpoint: "https://push.example/mine" }, routes: { "POST /api/v1/me/push/status": { status: 500, body: {}, notJSON: true } } });
  p.els["push-state"].textContent = "On";
  await tick();
  assert.equal(p.els["push-state"].hidden, true);

  // Turn off: the server first, then the browser, then reload.
  p = page(on);
  await tick();
  p.log.order.length = 0;
  p.els["push-disable"].listeners.click();
  await tick();
  assert.deepEqual(p.log.order.filter((x) => !x.includes("/status")), ["fetch POST /api/v1/me/push/unsubscribe", "browser-unsubscribe"]);
  assert.deepEqual(p.log.fetches.at(-1).body, { endpoint: "https://push.example/mine" });
  assert.equal(p.log.reloads, 1);
  // When the server call fails, the browser keeps its subscription and the page says why.
  p = page({ ...on, routes: { ...on.routes, "POST /api/v1/me/push/unsubscribe": { status: 500, body: { error: "database busy" } } } });
  await tick();
  p.els["push-disable"].listeners.click();
  await tick();
  assert.equal(p.log.unsubscribed, 0);
  assert.equal(p.log.reloads, 0);
  assert.match(p.els["push-status"].textContent, /Could not turn off notifications: database busy/);

  // Test notification: for this device; the answer of the server is shown.
  p = page({ ...on, routes: { ...on.routes, "POST /api/v1/me/push/test": { status: 202, body: { queued: 1 } } } });
  await tick();
  p.els["push-test"].listeners.click();
  await tick();
  assert.deepEqual(p.log.fetches.at(-1).body, { endpoint: "https://push.example/mine" });
  assert.match(p.els["push-status"].textContent, /Test notification sent/);
  assert.equal(p.els["push-test"].disabled, false);
  p = page({ ...on, routes: { ...on.routes, "POST /api/v1/me/push/test": { status: 429, body: { error: "a test notification was sent a moment ago; wait a few seconds" } } } });
  await tick();
  p.els["push-test"].listeners.click();
  await tick();
  assert.match(p.els["push-status"].textContent, /Could not send the test notification: a test notification was sent a moment ago/);

  console.log("push ok");
})().catch((e) => { console.error(e); process.exit(1); });
