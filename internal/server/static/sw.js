// Caches the UI shell and the offline page only. Pages and API responses always
// come from the network and are never stored.
const CACHE = "approk-ui-v14";
const OFFLINE = "/static/offline.html";
const SHELL = [
  "/static/style.css", "/static/theme.js", "/static/app.js", "/static/pwa.js", "/static/offline.js",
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
  e.waitUntil(caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k)))));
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
