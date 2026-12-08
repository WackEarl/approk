# REST API

Base path `/api/v1`. Requests and responses are JSON. Errors look like
`{"error": "...", "code": "...", "details": ...}`.

Authentication:

- API clients send `Authorization: Bearer <token>`.
- Users sign in with `POST /auth/login` (`{"username", "password", "totp"}`;
  `totp` is the authenticator or a recovery code and only needed when TOTP is
  on, otherwise the answer is 401 with code `totp_required`), which
  sets a session cookie and returns a `csrf_token`. State-changing requests
  with the cookie must send it as `X-CSRF-Token`.

Approving and denying always needs a user session; API tokens can never
approve.

| Endpoint | Who | Purpose |
|---|---|---|
| `POST /auth/login`, `POST /auth/logout` | user | sign in and out |
| `GET /me` | any | current user or client |
| `POST /me/totp`, `POST /me/totp/confirm`, `DELETE /me/totp` | user | set up TOTP (returns secret and QR code), confirm with `{code}` (returns 10 recovery codes once), turn off with `{password, code}` |
| `GET /actions`, `GET /actions/{id}` | any | fixed actions (clients only see allowed ones) |
| `POST /actions/{id}/runs` | client, approver | request a run `{params, reason, ticket, dry_run}` |
| `POST /actions/{id}/disable`, `/enable`, `DELETE /actions/{id}` | approver | manage saved actions |
| `POST /action-submissions` | client with `submit_action` | submit an action definition (YAML or JSON, same format as action files) |
| `GET /action-submissions/{id}` | submitter, user | state of a storage review |
| `POST /action-submissions/{id}/approve`, `/deny` | approver | decide a storage review (`{reason}` for deny) |
| `POST /runs` | client with `submit_adhoc`, approver | submit an ad-hoc script (see `examples/adhoc.json`) |
| `GET /runs`, `GET /runs/{id}` | any | runs (clients: own runs unless `read_all_runs`) |
| `GET /runs/{id}/logs?part=&max_lines=&dry_run=` | any | run or part log |
| `GET /runs/{id}/stream` | any | live run log as Server-Sent Events (see below) |
| `POST /runs/{id}/cancel` | client with `cancel` (own runs), approver | cancel |
| `POST /runs/{id}/dry-run` | approver | start a dry run of a pending run |
| `GET /runs/{id}/target-status` | user | are processes of the run still alive |
| `POST /runs/{id}/release-locks` | approver | release locks of an interrupted run |
| `GET /approvals`, `GET /approvals/{id}` | user | open approvals (runs and storage reviews) |
| `POST /approvals/{id}/approve` | approver | `{categories: {part: category}, backup, double_confirm}` |
| `POST /approvals/{id}/deny` | approver | `{reason}` |
| `GET /audit?q=&actor=&event=&action=&run=&from=&to=` | user, client with `read_audit` | search the audit log |
| `GET/POST /admin/users`, `DELETE /admin/users/{id}` | admin | users (delete disables) |
| `GET/POST /admin/clients`, `DELETE /admin/clients/{id}`, `POST /admin/clients/{id}/rotate` | admin | clients and tokens |
| `PUT /admin/clients/{id}/callback`, `DELETE /admin/clients/{id}/callback` | admin | set the callback URL `{url}` (returns a new signing secret once) or remove it |
| `POST /admin/reload`, `GET /admin/validation` | admin | reload actions, validation results |
| `POST /documents` | client with `share_document` | share a read-only document (see below) |
| `GET /documents`, `GET /documents/{id}` | user | list and read shared documents |
| `GET /livez` | anyone | liveness: always 200 `{"status":"ok"}` while the process runs, no dependencies |
| `GET /readyz` | anyone | readiness: 200 `{"status":"ok"}` when startup finished and the database answers a ping, otherwise 503 `{"status":"not ready"}` |
| `GET /healthz` | anyone | deprecated alias of `/livez` |
| `GET /version` | anyone | version |

A run request answers `{run_id, state, approval_url, warnings}` (HTTP 201,
or 200 with `deduped: true` when an identical request is already pending).
Rate limits and cooldowns answer HTTP 429.

## Live log

`GET /runs/{id}/stream` sends the combined run log as Server-Sent Events:

- `event: state` with the run state whenever it changes,
- `event: log` with complete log lines; the event `id` is the byte offset, so
  a reconnect with `Last-Event-ID` continues where it stopped,
- `event: end` with the final state, after which the stream closes.

Secrets are masked in the log before it is written, as everywhere else.

## Documents

`POST /documents` with `{title, format, content}`:

- `format: markdown` – `content` is Markdown. Images must be delivered as
  `attachments: [{name, mime, data}]` (base64; PNG, JPEG, GIF or WebP) and
  referenced as `![alt](name)`; external images are dropped. HTML is
  sanitized: no scripts, event handlers, `javascript:` or `data:` links.
- `format: text` – shown as plain text.
- `format: image` – `content` is base64, `mime` the image type.

The answer is `{document_id, view_url}` (HTTP 201). Documents larger than
`documents.max_bytes` are refused with HTTP 413. Only signed-in users can
view documents; nothing in a document is executed and no run or approval is
created.
