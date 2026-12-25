// Caches the UI shell and the offline page only. Pages and API responses always
// come from the network and are never stored. It also shows Web Push
// notifications and opens the page they name.
const CACHE = "approk-ui-__ASSET_VERSION__";
// Small state of the push handler (see withdraw); it is not part of the UI cache.
const PUSH_STATE = "approk-push-state";
const OFFLINE = "/static/offline.html";
const SHELL = [
  "/static/style.css", "/static/theme.js", "/static/app.js", "/static/pwa.js", "/static/push.js", "/static/offline.js",
  "/static/fonts/DMSans-var.woff2", "/static/fonts/Poppins-500.woff2", "/static/fonts/Poppins-600.woff2", "/static/fonts/JetBrainsMono-var.woff2",
  "/static/logo.svg", "/static/icon.svg", "/static/icon-192.png", "/static/icon-512.png",
  "/static/icon-maskable-512.png", "/static/apple-touch-icon.png", "/manifest.webmanifest", OFFLINE,
];

// A new version installs in the background and waits. The page offers "Reload"
// and then sends SKIP_WAITING, so an update never replaces the files under a
// page that is open (and never drops what someone is typing).
self.addEventListener("install", (e) => {
  e.waitUntil(caches.open(CACHE).then((c) => c.addAll(SHELL)));
});

self.addEventListener("message", (e) => {
  if (e.data && e.data.type === "SKIP_WAITING") {
    self.skipWaiting();
  }
});

self.addEventListener("activate", (e) => {
  e.waitUntil(caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== CACHE && k !== PUSH_STATE).map((k) => caches.delete(k)))));
  self.clients.claim();
});

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (e.request.method !== "GET" || url.origin !== self.location.origin) {
    return;
  }
  // A page that cannot be loaded because the network is gone shows the offline
  // page. An answer of the server, even an error, is never replaced.
  if (e.request.mode === "navigate") {
    e.respondWith(fetch(e.request).catch(() => caches.match(OFFLINE)));
    return;
  }
  if (!SHELL.includes(url.pathname)) {
    return;
  }
  e.respondWith(caches.match(e.request).then((hit) => hit || fetch(e.request)));
});

// ---- Web Push ----
// The payload is JSON: { title, body (the action name), url (a local path), tag,
// kind, close }. It never carries parameters or secrets. A payload with close
// set withdraws the notification with that tag (see withdraw). The handlers below only show a
// notification and open a page; nothing is fetched and nothing is approved
// from here. The person has to open the page and be signed in.

// localPath turns the url of a payload into a path on this origin, or "/".
function localPath(u) {
  if (typeof u !== "string" || !u.startsWith("/") || u.startsWith("//") || u.includes("\\")) {
    return "/";
  }
  try {
    const parsed = new URL(u, self.location.origin);
    return parsed.origin === self.location.origin ? parsed.pathname + parsed.search + parsed.hash : "/";
  } catch (err) {
    return "/";
  }
}

const clip = (v, max) => (typeof v === "string" ? v.slice(0, max) : "");

// Browsers insist that a push shows something (the subscription is created
// with userVisibleOnly): Chrome spends a small budget for every push that
// shows nothing, then shows a generic "updated in the background" notification;
// Firefox has a quota; Safari removes the subscription after three such pushes
// and never gives the count back. A message that only withdraws a notification
// is therefore silent only while that is safe: the number of silent pushes in a
// row is kept (a push that shows a notification resets it) and stays below
// MAX_SILENT, and Safari, whose limit is final, never gets a silent one. Past
// that, the notification is replaced by a quiet one ("closed", no sound or
// vibration) instead of removed, which counts as shown everywhere.
const MAX_SILENT = 2;
const STREAK = "/silent-streak";
const ua = (self.navigator && self.navigator.userAgent) || "";
const strictBrowser = /Safari\//.test(ua) && !/(Chrome|Chromium|CriOS|Edg|EdgA|OPR|FxiOS|Firefox)\//.test(ua);

async function silentStreak() {
  try {
    const hit = await (await caches.open(PUSH_STATE)).match(STREAK);
    const n = hit ? parseInt(await hit.text(), 10) : 0;
    return Number.isInteger(n) && n > 0 ? n : 0;
  } catch (err) {
    return MAX_SILENT; // unknown: do not risk another silent push
  }
}

async function setSilentStreak(n) {
  try {
    await (await caches.open(PUSH_STATE)).put(STREAK, new Response(String(n)));
  } catch (err) {
    // The counter is a safeguard; losing it must not lose the notification.
  }
}

// withdraw closes the notifications with the tag, because the approval or the
// review they announce is decided. It shows nothing unless the browser needs
// one (see above); the replacement keeps the tag, so it takes the place of the
// notification that was there.
async function withdraw(tag, m) {
  try {
    for (const n of await self.registration.getNotifications({ tag })) {
      n.close();
    }
  } catch (err) {
    // Closing is best effort; a notification that stays is what happened before.
  }
  const streak = await silentStreak();
  if (!strictBrowser && streak < MAX_SILENT) {
    await setSilentStreak(streak + 1);
    return;
  }
  await self.registration.showNotification(clip(m.title, 100) || "approk", {
    body: clip(m.body, 200),
    icon: "/static/icon-192.png",
    tag,
    silent: true,
    data: { url: localPath(m.url) },
  });
  await setSilentStreak(0);
}

self.addEventListener("push", (e) => {
  let m = {};
  try {
    m = e.data ? e.data.json() : {};
  } catch (err) {
    m = {};
  }
  if (!m || typeof m !== "object") {
    m = {};
  }
  const tag = clip(m.tag, 100);
  if (m.close === true && tag) {
    e.waitUntil(withdraw(tag, m));
    return;
  }
  const options = {
    body: clip(m.body, 200),
    icon: "/static/icon-192.png",
    data: { url: localPath(m.url) },
  };
  // A request with a document: a second button opens the document itself.
  if (typeof m.doc === "string" && m.doc.startsWith("/documents/")) {
    options.data.doc = localPath(m.doc);
    options.actions = [{ action: "document", title: "Document" }];
  }
  if (tag) {
    options.tag = tag;
    // The tag of an approval, a review or a run belongs to that one item, so a
    // second message with it is a retry or a duplicate and must not alert again.
    // Only the test notification shares its tag and should alert every time.
    if (m.kind === "test") {
      options.renotify = true;
    }
  }
  // Browsers (and iOS in particular) require every push to show a notification:
  // even an empty or unreadable payload gets one, or the subscription is revoked.
  e.waitUntil(self.registration.showNotification(clip(m.title, 100) || "approk", options).then(() => setSilentStreak(0)));
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const data = e.notification.data || {};
  const path = e.action === "document" && data.doc ? data.doc : data.url;
  const target = new URL(localPath(path), self.location.origin).href;
  e.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then((list) => {
      // Never navigate a window that is open: someone may be typing in it.
      const open = list.find((c) => c.url === target);
      return open ? open.focus() : self.clients.openWindow(target);
    }),
  );
});

// ---- A browser that replaces its subscription ----
// Push services expire or rotate subscriptions. The browser then fires
// pushsubscriptionchange, and without a reaction the device would silently stop
// getting notifications. The worker asks the server for its key, subscribes
// again if the browser did not, and hands the new subscription to the server,
// which keeps the device (same entry, label and age). It works only while the
// session cookie is still valid: with an expired session, or after the device
// was removed in the list, nothing is changed, and the account page offers to
// turn notifications on again.

const b64urlBytes = (v) => {
  const raw = atob((v + "=".repeat((4 - (v.length % 4)) % 4)).replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(raw, (c) => c.charCodeAt(0));
};

const sameBytes = (buf, bytes) => {
  if (!buf) return false;
  const a = new Uint8Array(buf);
  return a.length === bytes.length && a.every((x, i) => x === bytes[i]);
};

async function apiJSON(method, path, csrf, body) {
  const headers = {};
  if (csrf) headers["X-CSRF-Token"] = csrf;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(path, { method, credentials: "same-origin", headers, body: body === undefined ? undefined : JSON.stringify(body) });
  if (!res.ok) {
    const err = new Error("HTTP " + res.status);
    err.status = res.status;
    throw err;
  }
  return res.json();
}

async function resubscribe(e) {
  // Without the old subscription there is no way to tell which device this was.
  const old = e.oldSubscription;
  if (!old || !old.endpoint) return;
  const me = await apiJSON("GET", "/api/v1/me");
  const state = await apiJSON("GET", "/api/v1/me/push");
  if (!state.enabled || !state.public_key || !me.csrf_token) return;
  const key = b64urlBytes(state.public_key);
  const pm = self.registration.pushManager;
  let sub = e.newSubscription || null;
  if (sub && !sameBytes(sub.options && sub.options.applicationServerKey, key)) {
    await sub.unsubscribe();
    sub = null;
  }
  if (!sub) {
    if ((await pm.permissionState({ userVisibleOnly: true, applicationServerKey: key })) !== "granted") return;
    sub = await pm.subscribe({ userVisibleOnly: true, applicationServerKey: key });
  }
  try {
    await apiJSON("POST", "/api/v1/me/push/resubscribe", me.csrf_token, { ...sub.toJSON(), old_endpoint: old.endpoint });
  } catch (err) {
    // The server does not know the old device (it was removed on purpose): do not keep a subscription it will not use.
    if (err && err.status === 404) await sub.unsubscribe();
    throw err;
  }
}

self.addEventListener("pushsubscriptionchange", (e) => {
  e.waitUntil(resubscribe(e).catch(() => {}));
});
