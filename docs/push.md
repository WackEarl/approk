# Push notifications (Web Push)

approk can notify approvers on their phone or computer when an approval is waiting, so a request does not sit unnoticed until someone opens the page. It uses standard **Web Push** (RFC 8030) with **VAPID** (RFC 8292) and encrypted payloads (RFC 8291). There is no Firebase project, no extra account and no third-party service of ours: the messages go to the push service of each browser (Google for Chrome and Edge, Mozilla for Firefox, Apple for Safari), which hands them to the device. The installed web app (PWA, see [PWA](pwa.md)) is the phone client; there is no native app.

## What a notification contains

A notification says that something needs attention and where to look. The payload is encrypted for the device; the push service only sees its (padded, constant) size and timing.

```json
{"title": "Approval needed", "body": "deploy-app", "url": "/approvals/01JX…", "tag": "approval:01JX…", "kind": "approval", "ts": 1796767860}
```

- **Title:** what happened (`Approval needed`, `Action review needed`, `Decision needed`, `Run halted`, `Run failed`, `Test notification`).
- **Body:** the action name (cut at 100 characters); for a run of an action with a [`display` block](actions.md#display) the title of the run and who asked for it instead, for example `Unlock uptime-kuma · homey (via mcportal)` (together cut at 100 characters); for `Decision needed` the question of the decision (cut at 100 characters).
- **URL:** a path on this server, for the click. Never parameters, code, reasons, tickets, logs or secrets, with one exception: the values that the author of an action put into `title` and `requested_by` of its `display` block. They are **on the lock screen** of the device, so name only parameters there that anyone who sees the phone may read. The highlighted values and the parameters under `details` never reach a notification. The other text of a client that does is the question of a decision: it is on the lock screen like the action name, so a client must not put secrets in a question (see [Decisions](api.md#decisions)).
- **Doc:** `"doc": "/documents/<id>"` on a new approval, or a decision, whose request named a document (see [A document with the request](api.md#a-document-with-the-request)): the path only, never its content.
- **Close:** `"close": true` marks a message that withdraws the notification with the same tag instead of announcing something (see [Withdrawing a notification](#withdrawing-a-notification)).

The action name appears on the lock screen like any notification. Hide previews in the system notification settings if that matters.

**Approving, or answering a decision, never happens from a notification.** The only button is "Document", on an approval whose request attached a document: it opens that document, read only. A tap on the notification opens the approval page; the person has to be signed in (and answer TOTP, if on) and press Approve there. A window that already shows that page is focused; another open page of approk is left alone (someone may be typing), and the page opens next to it.

## Who gets what

- **Always (approvers and admins with a registered device):** a new approval for a run, and a new storage review of an action definition. A new decision of a client (`Decision needed`, kind `decision`, URL `/decisions/<id>`) goes to the same people. A notification is only sent while the approval, review or decision is still open, and it is withdrawn when it is decided. A request that asked for reviews by policy is announced when they are answered or after `review.hold_timeout` (see [Reviews](api.md#reviews)), and the second line of the notification says what the reviews said: `Review ok`, `Review failed` or `Review not answered (timeout)`. With `review.hold_until_answered: false` the request is announced at once.
- **Optional per user** (Account → Notifications): a run that **halts** (`halted`, and `halted_reverted` after a remaining revert, with the title `Run halted, the rest was reverted`), and a run that **fails** (ends `reverted`, `interrupted`, or `queued_timeout`). Both are off by default. Cancelled, denied, expired and successful runs never notify.
- Viewers and disabled users get nothing, whatever they registered.

## Turn it on

Server side, nothing is needed when `server.base_url` is `https://…`: the VAPID key is created on first start and the base URL is the contact for the push services. Otherwise set a contact:

```yaml
push:
  subject: "mailto:ops@example.org"      # or an https:// URL; default: server.base_url when it is https://
  # vapid_key_file: /run/secrets/vapid.pem  # default: <data>/vapid.pem, created on first start
  # disabled: true                          # turn Web Push off
  timeout: 10s     # per delivery attempt
  attempts: 4      # attempts per notification and device
  backoff: 2s      # first retry delay, quadrupled each time (a Retry-After of the push service counts, up to 1 minute)
```

Without an `https://` base URL and without `push.subject`, push stays off and the start-up log says so; the Notifications section of the account page then explains it.

### The VAPID key

- Generated on first start as `<data>/vapid.pem` (PKCS#8, ECDSA P-256) with mode `0600`, atomically, so two starts never produce two keys. Back it up with the data directory.
- Or provide your own with `push.vapid_key_file`, a PEM file with a P-256 private key (`openssl ecparam -name prime256v1 -genkey -noout -out vapid.pem && chmod 600 vapid.pem`). approk never changes or creates a file you named, warns when others can read it, and refuses to start when it cannot read it (so a typo does not silently switch to a new key).
- The private key is never logged, shown or sent. The public half is the `applicationServerKey` the browser subscribes with; the account page carries it.
- **Changing the key breaks every existing subscription** (the push services reject the old ones with 401 or 403). Devices notice when their owner opens Account → Notifications: the old subscription is dropped and the button **Enable notifications** is offered again.
- Scripts that approk runs cannot read the key: the data directory and a configured key file are on the protected list (`approk doctor`).

### Enable notifications on a device

Every device is switched on by its owner, once, from the page: **Account → Notifications → Enable notifications**. The browser asks for permission (it only asks after that tap), and the device appears in the list below with a name derived from its browser, such as "Chrome on Android". **Send test notification** sends one to the current device (at most one every 10 seconds). **Turn off on this device** and **Remove** (in the list, also for devices you cannot reach any more) delete the registration; a device is removed on its own when its push service reports the subscription as gone (404 or 410). One account can register 10 devices.

- **Android (Chrome, Edge, Firefox):** works in the browser and in the installed app. Allow notifications when asked; if you declined once, allow them in the site settings of the browser.
- **iPhone and iPad (iOS and iPadOS 16.4 or later):** Apple only delivers Web Push to a web app that was **added to the Home Screen**. Open approk in Safari, tap Share → **Add to Home Screen**, open approk **from the Home Screen icon**, sign in, and turn notifications on there. In a normal Safari tab the page says "On iPhone and iPad, notifications only work in the installed app" and shows these steps. Older iOS versions cannot receive Web Push.
- **Desktop browsers:** Chrome, Edge, Firefox and Safari 16 or later work over HTTPS.

## Delivery

- **Never blocks a request.** Events are queued, and each delivery waits for its own slot: at most 16 requests are in flight, at most 4 to one push service, and a slot is held for one request only (not while a retry waits). A push service that hangs therefore delays only its own devices, never the delivery loop or the events behind it. A full queue (or more than 2000 deliveries waiting) drops the notification and logs it; it never delays the engine or a page.
- **Retries** on network errors, timeouts, `429` and `5xx` with backoff (2 s, 8 s, 32 s by default; `Retry-After` is honoured up to a minute). Other answers (for example `400` or `403`) are not retried.
- **Dead devices:** `404` and `410` remove the subscription and write `push_device_removed` to the audit log.
- **Still open:** an approval, a review or a decision is checked again before every attempt, so a retry or a late attempt never announces something that has been decided or withdrawn in the meantime. A decision whose answer can still be taken back counts as decided; taking it back sends no new notification.
- **Freshness:** an approval notification is kept by the push service for the approval time to live (`approvals.ttl`), run notifications for 6 hours, a test for a minute. Notifications with the same `tag` replace each other on the device, and messages with the same `Topic` header (a value derived from the tag, RFC 8030) replace each other at the push service while they are undelivered.

### Several approvals

With `approvals.min_approvals` above 1, the first approval of a run (or storage review) sends the other approvers a new notification with the title "Another approval needed" (same tag, so it replaces the first one on their devices). The user who approved and the user who requested the run get none. The notification is withdrawn as described below when the request is decided.

### Withdrawing a notification

When an approval is approved, denied, expires, is cancelled by its requester or becomes stale, when a storage review is approved, denied or expires, and when a decision is answered (after `decisions.undo_window`, when the answer is final), expires or is withdrawn by the client that asked it, approk sends every approver device a close message: the same `tag` and the same `Topic` as the announcement, with `"close": true`. At the push service it replaces an announcement that was not delivered yet (an offline device then only gets the close message). On the device the service worker closes the notification with that tag. The close message is sent in order with a delivery that is still on its way, so it is always the last one for that device.

Browsers demand that every push shows a notification (the subscription is created with `userVisibleOnly`), so a push that only closes one is a silent push, which each browser limits in its own way: Chrome spends a small budget and then shows a generic "updated in the background" notification, Firefox has a quota, and Safari removes the subscription after three silent pushes for good. The service worker therefore counts the silent pushes in a row (in the small cache `approk-push-state`) and allows two; the third close message, and every one on Safari, replaces the notification with a quiet one ("Approval closed" or "Action review closed", same tag, no sound or vibration) instead of removing it. A push that shows a notification starts the count again.
- **Outgoing requests** go to the endpoint of the subscription only: `https://` only, only to public addresses (the check runs on every connection, after DNS), no proxy, no redirects. A user cannot make approk call an address inside your network.

## Data and audit

- A subscription (endpoint and the two keys) is stored in the database per user and device. The endpoint is a capability to send that browser notifications, so treat the database like the other secrets it holds. Removing a device deletes the row.
- **The browser replaces its subscription.** Push services expire and rotate subscriptions. The service worker handles `pushsubscriptionchange`: it reads the server key, subscribes again when the browser did not, and calls `POST /me/push/resubscribe`, so the device keeps working without anyone opening the page. It needs the signed-in session cookie (the worker reads the CSRF token with `GET /me`). If the session has expired, the device was removed from the list, the permission is gone, the browser does not name the old subscription or the new endpoint belongs to another account, nothing changes, and the account page offers to turn notifications on again. The audit log records `push_resubscribed`.
- The same browser profile is one device: when another user registers it, it moves to that user, so the previous user stops getting these notifications.
- The audit log records `push_subscribed` and `push_unsubscribed` (user, device, label and the host of the push service, never the endpoint path) and `push_device_removed`.

## What is not handled

- Action buttons, images and badges in notifications.

## REST (user session only, CSRF token like every state change)

| Endpoint | Purpose |
|---|---|
| `GET /me/push` | `{enabled, reason, public_key, devices[], prefs}`; never the endpoints or keys |
| `POST /me/push/subscriptions` | register the browser's `PushSubscription` (`endpoint`, `keys.p256dh`, `keys.auth`); 201 new, 200 known |
| `POST /me/push/status` | `{endpoint}` → `{registered, id}` |
| `POST /me/push/resubscribe` | `{old_endpoint, endpoint, keys}` → `{id, label}`: the browser replaced its subscription; the device keeps its ID, label and age (404 `not_registered` when the old one is unknown; 409 `endpoint_in_use` when the new endpoint belongs to another account, which is never taken over) |
| `DELETE /me/push/subscriptions/{id}`, `POST /me/push/unsubscribe` | remove a device by ID, or by endpoint |
| `POST /me/push/test` | `{endpoint?}` → 202 `{queued}` |
| `PUT /me/push/prefs` | `{on_halted, on_failed}` |

## Troubleshooting

- **Nothing arrives:** the device list shows "last delivery" per device. Check the system settings for notifications and battery saving for the browser or the installed app, and the start-up log (`push: on`). Failed deliveries are logged as `push: delivery failed` or `push: delivery refused` with the host and status.
- **The button is missing:** the page says why (blocked in the browser, unsupported browser, iOS app not installed).
- **After a key change or a restore of an older database:** turn notifications off and on again on each device.

## For maintainers

- Tests use a fake push service (`internal/push/pushtest`) that decrypts what it gets with its own implementation of the receiving side of RFC 8291, and checks the VAPID token, TTL, urgency, `Topic`, retries, dead devices and the payload content. The service worker's `push` and `notificationclick` handlers and the settings page script run in fake browsers in the Node tests (`internal/server/testdata`).
- The sender is [`github.com/SherClockHolmes/webpush-go`](https://github.com/SherClockHolmes/webpush-go); its HTTP client is replaced by the guarded one in `internal/netguard`.
