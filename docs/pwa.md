# Installing the web UI as an app (PWA)

The web UI can be installed on a phone or desktop ("Add to Home Screen" or "Install app"). It needs HTTPS (or `localhost`), like every service worker.

## What the installed app does

- **Icons and manifest:** the app has an `any` icon (PNG 192 and 512 and an SVG) and a **maskable** icon, so Android shapes it without a white frame. iOS uses the `apple-touch-icon` (180 px). The manifest also has shortcuts to the inbox, the actions and the runs.
- **Offline page:** when the server cannot be reached while a page opens, the app shows a short offline page with a "Try again" button instead of a browser error. It reloads by itself when the device is online again. Nothing from the server is stored for this: the page is part of the interface.
- **Updates:** after an upgrade of approk, the app notices the new interface (when it is opened or becomes visible again, and every hour) and shows the banner "A new version of approk is available." with a **Reload** button. The new version is only activated when you press it, so a form or an approval that you are reading is not replaced under your fingers. The first installation shows no banner.
- **Notifications:** approvers can get a notification when an approval is waiting ([Push notifications](push.md)). On iPhone and iPad this needs the app to be added to the Home Screen first (iOS 16.4 or later).
- **What is cached:** only the interface files (scripts, stylesheet, icons, manifest, offline page). Pages, approvals, logs and API answers always come from the server and are never cached.

## For maintainers

- The cache name in `internal/server/static/sw.js` is `approk-ui-__ASSET_VERSION__`: `/sw.js` replaces the placeholder with the first 12 hex characters of a SHA-256 over all files of `internal/server/static/`, so nobody raises it by hand and every change of a UI file gives installed clients a new cache. A test checks that the value follows the files and that every file in the list exists.
- `contrib/make-icons.sh` renders `icon-192.png`, `icon-512.png`, `icon-maskable-512.png` and `apple-touch-icon.png` from `icon.svg` and `icon-maskable.svg` (needs `rsvg-convert`). The favicon `icon.svg` is the green "ok" on a transparent background; the PNG app icons are opaque with the near-black background `#1f1f1f` (`icon-192.png` and `icon-512.png` get it from `rsvg-convert -b`, `icon-maskable.svg` has it as a rectangle). The maskable icon keeps its glyph inside the safe zone; a test checks both.
- The behaviour of the service worker and of the update prompt is tested with Node scripts (`internal/server/testdata/*_test.js`) that run inside the Go tests. Without Node the tests are skipped; set `APPROK_REQUIRE_NODE=1` to fail instead (CI does).
- Notifications (Web Push) are described in [Push notifications](push.md); `push.js` and the `push` and `notificationclick` handlers of the service worker belong to them.
