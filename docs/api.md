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

### Confirming admin actions

An admin session alone cannot create or change access. These requests also need
the password of the signed-in admin and, when that admin uses TOTP, a code, as
`confirm_password` and `confirm_code` in the JSON body (also of `DELETE` and
`rotate`, which have no other content):

- `POST /admin/users`
- `POST /admin/clients`, `PATCH` and `DELETE /admin/clients/{id}`,
  `POST /admin/clients/{id}/rotate`
- `PUT` and `DELETE /admin/clients/{id}/callback`

```sh
curl -b cookies.txt -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -d '{"confirm_password": "...", "confirm_code": "123456"}' \
  https://approk.example/api/v1/admin/clients/$ID/rotate
```

`password` in `POST /admin/users` is the password of the new user. A code is an
authenticator code or a recovery code and works once, so two actions need two
codes. A missing or wrong password is `403` with code `bad_login`, a missing or
wrong code `403` with `bad_totp`; nothing is changed then. After 5 wrong
attempts every confirmation of that user, including turning TOTP on or off, is
refused for 15 minutes with `429` and code `throttled`; a missing field does not
count. Refusals are audited as `stepup_failed` and `stepup_throttled` with the
name of the action. Disabling a user (`DELETE /admin/users/{id}`) and
`POST /admin/reload` need no confirmation, and neither do `approk user` and
`approk client` on the console.

## OpenAPI description

[`api/openapi.yaml`](../api/openapi.yaml) describes the API as OpenAPI 3.1:
every endpoint with its parameters, bodies, answers, error format and the
authentication it needs (`x-approk-access` names who may call it: `any`,
`client`, `user`, `approver` or `admin`). It covers the JSON API under
`/api/v1`, the probe endpoints (`/livez`, `/readyz`, `/healthz`, `/version`),
the live status endpoints (`/probes/...`) and the MCP endpoint. The HTML pages
and forms of the web interface are not part of it.

The server serves the document of its own version at
`GET /api/v1/openapi.yaml`, for every caller that may use the API (a client
token or a session). Use it to generate a client or to browse the API in a
viewer:

```sh
curl -s -H "Authorization: Bearer $APPROK_TOKEN" https://approk.example/api/v1/openapi.yaml
```

The description is kept by hand and checked by tests (`internal/server/openapi_test.go`):
every route of the server must be in it and every operation in it must be a
route, the document must be valid OpenAPI 3.1, the access level of every
operation must behave as described (who is refused, with which answer, and
where the CSRF token is needed), and the answers of a run through the API must
match the schemas. A change to the API that does not change the description
fails the tests.

| Endpoint | Who | Purpose |
|---|---|---|
| `POST /auth/login`, `POST /auth/logout` | user | sign in and out |
| `GET /me` | any | current user or client |
| `POST /me/totp`, `POST /me/totp/confirm`, `DELETE /me/totp` | user | set up TOTP with `{password}` (returns secret and QR code), confirm with `{code}` (returns 10 recovery codes once), turn off with `{password, code}` |
| `GET /me/push`, `POST /me/push/subscriptions`, `POST /me/push/status`, `POST /me/push/resubscribe`, `DELETE /me/push/subscriptions/{id}`, `POST /me/push/unsubscribe`, `POST /me/push/test`, `PUT /me/push/prefs` | user | Web Push devices and choices of the signed-in user (see [Push notifications](push.md)) |
| `GET /actions`, `GET /actions/{id}` | any | fixed actions (clients only see allowed ones); in the definition of `GET /actions/{id}` the `default` of a `secret` parameter is `"***"` |
| `POST /actions/{id}/runs` | client, approver | request a run `{params, reason, ticket, dry_run, approval_ttl}`. `dry_run: true` runs the parts with `dry_run: true` as a dry run first, then the request goes on as usual (with `approval: none` the action runs for real); if no part has it, `warnings` says that no dry run was run |
| `POST /actions/{id}/disable`, `/enable`, `DELETE /actions/{id}` | approver | manage saved actions |
| `POST /action-submissions` | client with `submit_action` | submit an action definition (YAML or JSON, same format as action files) |
| `GET /action-submissions/{id}` | submitter, user | state of a storage review |
| `POST /action-submissions/{id}/approve`, `/deny` | approver | decide a storage review (`{reason}` for deny) |
| `POST /runs` | client with `submit_adhoc`, approver | submit an ad-hoc script (see `examples/adhoc.json`); text with an invisible character (format characters (Cf), control characters (Cc) except the line break and the tab, all other default ignorable code points (also unassigned ones), variation selectors except U+FE0E and U+FE0F, and U+2028, U+2029 and U+2800; so also a carriage return; see SPEC 16) in a title, purpose, target, script, `reason` or `ticket` is refused with `400` that names the field and `U+XXXX` |
| `GET /runs`, `GET /runs/{id}` | any | runs (clients: own runs unless `read_all_runs`). A run of an action with a [`display` block](actions.md#display) has the finished `title` and `display` (`requester`, `requested_by`, `via`, `highlight`, `details`); `params` stay as requested |
| `GET /runs/{id}/logs?part=&max_lines=&dry_run=` | any | run or part log |
| `GET /runs/{id}/stream` | any | live run log as Server-Sent Events (see below) |
| `POST /runs/{id}/cancel` | client with `cancel` (own runs), approver | cancel |
| `POST /runs/{id}/dry-run` | approver | start a dry run of a pending run; `409` when no part of the run has `dry_run: true` |
| `POST /runs/{id}/request-again` | approver | request a `stale` run again; creates a new run that needs its own approval (see below) |
| `POST /runs/{id}/request-revert` | client with `request_revert`, approver | request the revert of a `succeeded` run; creates a revert run that needs its own approval (see below) |
| `POST /runs/{id}/revert` | approver | start the remaining revert of a halted run `{plan, confirm: true}` (see below) |
| `GET /runs/{id}/target-status` | user | are processes of the run still alive |
| `POST /runs/{id}/release-locks` | approver | release the locks of a finished (for example interrupted) run; answers `{"status": "locks released", "released": [targets]}`, or `{"status": "no locks to release", "released": []}` with status 200 when the run held none (nothing is recorded in the audit log then) |
| `POST /runs/{id}/reviews` | approver | ask a client for a review of a run that waits for approval `{reviewer}` (see [Reviews](#reviews)) |
| `GET /reviews`, `GET /reviews/{id}` | client with `review` | the reviews asked of this client, and one with the run and its code |
| `POST /reviews/{id}` | client with `review` | answer a review `{result, comment, code_hash, params_hash}` |
| `GET /runs/{id}/similar` | approver | earlier approvals of the same client that resemble an ad-hoc run, with a diff ([Ad-hoc scripts as templates](#ad-hoc-scripts-as-templates)) |
| `POST /runs/{id}/template` | approver | save an approved ad-hoc run as a template (creates a storage review) |
| `GET /approvals`, `GET /approvals/{id}` | user | open approvals (runs and storage reviews); `display` as for a run, `requester` stays the client or user |
| `POST /approvals/{id}/approve` | approver | `{categories: {part: category}, backup, double_confirm, confirm_failed_review}` |
| `POST /approvals/{id}/deny` | approver | `{reason}` |
| `GET /audit?q=&actor=&event=&action=&run=&from=&to=` | user, client with `read_audit` | search the audit log; `from` and `to` take RFC 3339, `YYYY-MM-DDTHH:MM` or `YYYY-MM-DD`, any other value is `400` |
| `GET/POST /admin/users`, `DELETE /admin/users/{id}` | admin | users (delete disables); creating one needs the [confirmation](#confirming-admin-actions) |
| `GET/POST /admin/clients`, `DELETE /admin/clients/{id}`, `POST /admin/clients/{id}/rotate` | admin | clients and tokens; every change needs the [confirmation](#confirming-admin-actions) |
| `PATCH /admin/clients/{id}` | admin | change the rights of a client that is not revoked, without a new token: `{"permissions": {"ask_decision": false, "actions": ["a"]}, "confirm_password": "..."}` ([confirmation](#confirming-admin-actions)). Only the named rights change, `actions` replaces the list; an unknown key, `name`, `token` or an empty body is `400`, an unknown client `404`, a revoked one `409`. Answers `{"client", "changes": ["-ask_decision", "actions+=a"]}` (an empty list when nothing changed). Only a user session of an admin: a client token, even with every right, an approver and a viewer get `403`. Audit `client_rights_changed`. |
| `PUT /admin/clients/{id}/callback`, `DELETE /admin/clients/{id}/callback` | admin | set the callback URL `{url}` (returns a new signing secret once) or remove it, both with the [confirmation](#confirming-admin-actions). A bearer token for the callback is not part of the API: the operator configures it in the configuration file ([callbacks](callbacks.md#bearer-token)) |
| `POST /admin/reload`, `GET /admin/validation` | admin | reload actions, validation results |
| `POST /documents` | client with `share_document` | share a read-only document (see below) |
| `GET /documents`, `GET /documents/{id}` | user | list and read shared documents |
| `POST /decisions` | client with `ask_decision` | ask a person a question with 2 to 6 options `{question, options, context, attachments, document_id, ticket, ttl, allow_comment, multiple, min_choices, max_choices, allow_other}` ([Decisions](#decisions)) |
| `GET /decisions`, `GET /decisions/{id}` | client with `ask_decision` (own) or `read_all_decisions` (all), user (all) | list and search (`?state=`, `q`, `ticket`, `mine`, `limit`, `before`) and read decisions |
| `POST /decisions/{id}/answer` | approver | `{key, comment}`, `{keys, comment}` or `{other: true, comment}`, once |
| `POST /decisions/{id}/undo` | approver (the one who answered) | take back the answer for a short time, no body |
| `POST /decisions/{id}/cancel` | client with `ask_decision` (own) | withdraw an open decision, no body |
| `GET /livez` | anyone | liveness: always 200 `{"status":"ok"}` while the process runs, no dependencies |
| `GET /readyz` | anyone | readiness: 200 `{"status":"ok"}` when startup finished and the database answers a ping, otherwise 503 `{"status":"not ready"}` |
| `GET /healthz` | anyone | deprecated alias of `/livez` |
| `GET /version` | anyone | version |
| `GET /api/v1/openapi.yaml` | any | the OpenAPI description of this server version |

### Cancelling a run from a client

`POST /api/v1/runs/{id}/cancel` lets a client withdraw its own run, for
example when the client stops waiting for the approval (its own timeout) or
decides the request elsewhere. The client needs the permission `cancel`
(`approk client add --cancel`) and can cancel only runs it requested itself.

- A run that is `pending_approval` (or in a dry run) ends as `cancelled`, and
  its approval is closed. A later approval of it is refused, so a run that
  the client gave up on cannot start afterwards.
- A queued run ends as `cancelled`. A running run is terminated and reverted, as
  when an approver cancels it. A remaining revert that still waits does not
  start, and the run is `halted` again.
- A run that waits for the restart of approk (`restarting`) ends as
  `interrupted` and keeps its locks until a person releases them, because
  something may still run on the target.
- The answer is `202` with `{"status": "cancel requested"}`. It is `409`, and
  nothing is cancelled, when the run has already finished or is just being
  finished (`the run is already finishing`), while a revert runs (`the revert
  runs to its end and cannot be cancelled`) and while approk shuts down
  (`approk is shutting down`). A client with `cancel`
  that can see another client's run gets `403`, and so does a client without
  `cancel` that can see the run. A client that cannot see the run (another
  client's run without `read_all_runs`) gets `404`, like an unknown run.
- The audit log records an accepted `cancel`, and one `run_finished` callback is
  sent when the run has ended.
- A run that is cancelled while it waits for approval (`pending_approval` or
  `dry_run`) ends as `cancelled`, and its approval gets the state `cancelled` (not
  `denied`), with `decided_by` the one who cancelled it and the comment
  `cancelled by <actor>`. Nobody denied it: no `denied` callback is sent, it leaves
  the list of open approvals, and a late approval of it is refused with `409`
  (`approval is cancelled`). Before this change the approval of such a run was
  stored as `denied`; migration `0019` rewrites those rows.

A run request answers `{run_id, state, approval_url, warnings}` (HTTP 201,
or 200 with `deduped: true` when an identical request is already pending).
Rate limits and cooldowns answer HTTP 429. A client has one open ad-hoc run per
title: a second request with the same title and other code answers `409 conflict`
with the run id of the open one (audit `duplicate_title_refused`), and the same
request again answers `200` with `deduped: true`. Cancel the open run
(`POST /runs/{id}/cancel`) or use another title.

`warnings` is a list of texts. The approval page shows them as one line (for
example "2 warnings: rm, protected path") with the details folded; the
list itself does not change. The patterns of `ui.safe_patterns` now also apply
to parts that are not safe, so a reversible or irreversible part that deletes
or overwrites files has a warning such as `part x: code contains rm (deletes
files)`.

### Shorter approval time per request

A pending approval expires after `approvals.ttl` (24 h by default). A request
for a risky run can ask for less with `approval_ttl`, a duration such as
`"15m"` or `"2h"`, in `POST /actions/{id}/runs`, in an ad-hoc submission
(`POST /runs`) and over MCP (`action_<id>`, `approk_run_action`,
`approk_submit_script`). It can only shorten: at least one minute (less is
refused as a validation error), and a longer value is capped to
`approvals.ttl`, so a client can send its own deadline without knowing the
configuration. The approval's `expires_at` shows the result. An identical request that is already
open is returned unchanged (`deduped: true`), with the deadline it has.

### Several approvals (four-eyes principle)

With `approvals.min_approvals` above 1 (default 1) a run or a storage review needs that many **different users**. The setting is part of the server configuration; no request, action or client can set it. Approving with `POST /approvals/{id}/approve` (or `POST /action-submissions/{id}/approve`) is then one vote:

- While more votes are needed the answer is `200` and the approval is still `pending`: `approvals_given` is below `approvals_required`, `votes` lists who voted (`user`, `decision`, `at`, `counts`, and for runs the confirmed `categories` and `backup`). `counts` is `false` for a vote of a user who is no longer an active approver (disabled, deleted or demoted); such a vote is not counted in `approvals_given` while the request is open. The run starts with the last vote; its `decided_by` lists the approvers (`user:alice,user:bob`).
- `409` when the same user votes twice, when an earlier vote confirmed other categories or another backup choice (every vote must confirm the same decision; the message says so), and for a late vote (expired, denied, cancelled, stale). `403` for the user who requested the run, or who saved it as a template: their vote does not count.
- A deny (`POST /approvals/{id}/deny`) ends the request at once. `expires_at` is the deadline of the whole request.
- `GET /approvals` has `approvals_given` and `approvals_required` per entry; the MCP tool `approk_get_approval` and `GET /runs/{id}` show them too. A client sees the counts and the names of the voters of its own runs; it still can never approve.
- Callbacks do not change: `approved` is sent once, when the run is approved. After a vote that is not the last, approvers get a push notification (not the voter, not the requester).

### Standing approval: end and revoke

An action with `approval: none` can have an end, `approval_until` (see [actions](actions.md#standing-approval-with-an-end-approval_until)). `GET /actions` and `GET /actions/{id}` show it: `no_approval` is true only while requests run without approval; `standing_approval` is `active`, `expired` or `revoked`; `approval_until`, `revoked_by` and `revoked_at` say when and by whom. `approval` still shows the mode of the definition (`none`), so read `no_approval` and `standing_approval`. After the end or a revocation a request answers `201` with `state: pending_approval` and an `approval_url`, like for an action that needs approval; the MCP tool description of `action_<id>` says "required (the standing approval expired|revoked)".

`POST /actions/{id}/standing/revoke` and `.../standing/restore` (user session of an approver or admin, CSRF token; clients get `403`) end and take back the standing approval of an action with `approval: none`, `409` for other actions, for restore when `approvals.min_approvals` is above 1 (one person cannot bring a standing approval back; a new definition does), when the standing approval has ended (`approval_until` has passed: nothing to revoke or restore) or when nothing was revoked. Revoke answers with `summary` and `open_runs` (the runs of the action that are queued or restarting, at most 50 with `open_runs_more`; the revocation does not stop them, `POST /runs/{id}/cancel` does) and `open_runs_unknown` (`true` when the list could not be read: `open_runs` is empty then and `open_runs_more` is `true`; the revocation holds anyway). Restore takes an optional JSON body `{"version": "<version of the summary>"}`: another current version is `409`. A revocation holds for the version of the definition that was active; a new version is a new standing approval (audit `standing_revocation_lapsed`; `summary.earlier_revocation_at` says that an earlier version was revoked), and the revocation of the old version holds again if that definition comes back. `revoked_by` is only shown to users; a client sees `standing_approval: revoked` and `revoked_at`. `approval_until: null` or the zero time in a definition is refused.

### Tickets

A request can name a ticket: the optional field `ticket` of a run (`POST /actions/{id}/runs`, `POST /runs`, `POST /runs/{id}/request-revert`, the form of an action, and the MCP tools) and of a decision (`POST /decisions`, `approk_ask_decision`) takes the same everywhere:

| `ticket` | With `tickets.base_url` | Without |
|---|---|---|
| nothing | no row "Ticket" | the same |
| an ID: 1 to 64 letters, digits, `-` and `_`, the first one a letter or a digit (`888`, `ABC-12`) | the ID, linked to the base URL and the ID | the ID as text |
| an absolute `https://` URL without user info, spaces and invisible characters | the URL as a link (on the page of a decision its host and path, or the whole URL when the host has no dot, cut at 48 characters), also when it is a ticket of the base URL | the same |
| any other text | the text, no link | the same |

Nothing is refused because of its form. The limits are 2000 characters and no invisible character (`400`). Spaces around the ticket and one `#` in front of an ID (`#888`) are removed; otherwise it is stored as it was sent, and `ticket` in answers and callbacks is this value, not the link. approk does not ask the tracker whether a ticket exists, so a single word (`later`) counts as an ID too. A run that is requested again or reverted without a ticket of its own keeps the ticket of the old run unchanged.

### A document with the request

A request can name a shared document with `document_id` (`POST /actions/{id}/runs`,
`POST /runs`, and over MCP `action_<id>`, `approk_run_action`,
`approk_submit_script`): a design draft, a spec, a text with images. Share it
first with `POST /documents` (or `approk_share_document`); a client can only name
a document of its own, and one that does not exist or belongs to another client is the same
validation error (the answer does not tell which ids exist). A person requesting a run
can name any document. The approval
page says which client attached the document and that approk has not checked it, shows a link and, below the summary, a preview of the document (Markdown with
tables and code blocks, text or an image) before the parts, the run page links it,
and the push notification has a button that opens it. The run has
`document_id`. It is only a pointer for the approver: it is not part of any
hash, there is no new state and no document versioning. If the retention has
removed the document by the time someone looks, the approval says so, and "Request
again" of a stale run then leaves the document out. The same request with another
document (or none) is a request of its own, not a duplicate; an open request is only
returned again for the same document.

### A comment with the decision

`POST /approvals/{id}/approve` takes an optional `comment`, like the denial
(`POST /approvals/{id}/deny`, `POST /action-submissions/{id}/approve|deny`): a few
words for the requester, for example which draft was meant or what was changed.
It is stored with the approval (up to 2000 characters, longer text is cut), shown
on the approval and run pages, written to the audit log, and the requester gets it
in `GET /runs/{id}` (`approval.comment`, for a stored action `comment` of the
submission), in `approk_get_approval`, and in the callbacks `approved`, `denied`
and `action_submission_approved|denied` (`comment`). `deny_reason` stays as the
old name: the deny request still accepts `reason`, and `deny_reason` is still
in the approval of a denied (or cancelled, stale) run, with the same text as
`comment`. With several approvals needed (`approvals.min_approvals`, see above) every vote keeps its own comment: `comment` of the approval (for a stored action of the version) joins the comments of all approving votes, one line per vote with the name of the voter and in the order of the votes (`alice: Draft A`, `carol: Draft B`; votes without a comment add nothing), so a requester never sees only the last one; `votes[].comment` lists the comment of each vote on its own (a denial too). With one approval needed `comment` is the text as typed. `approval.comment` is the binding text: it holds the comments of the votes that count. A vote of a user who is no longer an active approver stays in `votes` with `counts: false` and its comment, for information only; it is not part of `approval.comment`. Every vote has up to 2000 characters, so the joined comment is up to `approvals.min_approvals` times that plus the names; a comment with several lines is indented from its second line on, so that it cannot look like the line of another voter. Format characters that are not seen (direction overrides, zero-width characters other than the joiners of emoji, tag characters) are removed. The comment never changes what is approved: it is not part of the
binding hash, and a client cannot approve. In the web form one field serves both
buttons.

## Live log

### Request the revert of a finished run

A run that ended as `succeeded` can be reverted later, for example when the change turns out to be wrong. `POST /runs/{id}/request-revert` (optional body `{"reason": "...", "ticket": "..."}`) creates a **new run** of `kind: revert` with `revert_of` set to the ID of the original run. Like `request-again`, it only creates the request: the answer is `201` with `run_id`, `state: pending_approval` and `approval_url`, and nothing runs before a human approves it.

- **What it runs.** The stored revert steps (with their revert tests) of the reversible parts that changed something, last part first, taken from the archive of the original run, not from the current action definition. Parameters, including secret ones, are those of the original run. Irreversible parts stay as they are. Because the revert parts are irreversible, the approval asks for the double confirmation, and a failing revert halts the run.
- **`GET /runs/{id}`** of a `succeeded` run has `revert_plan` (`parts`, `irreversible`, `warnings`, `blocked`, `open_revert`) and, once there are revert runs, `revert_runs` (`run_id`, `state`, `created_at`). The revert run has `revert_of`. The run page of each shows a link to the other, and the audit log has `revert_requested` on both runs and `revert_finished` on the original.
- **Who may.** A user with the role approver or admin. A client needs the permission **`request_revert`** (`approk client add --request-revert`, or the checkbox on the admin page), can ask only for runs it may see (its own, or all with `read_all_runs`) and only for an action in its `actions` list (for an ad-hoc run: `submit_adhoc`). Clients can request a revert but never approve it.
- **Once.** While a revert request is open, the same call answers `200` with that run and `deduped: true`. After a revert run succeeded, the run cannot be reverted again (`409`). A failed, denied, expired or cancelled revert run can be requested again. A run that is not `succeeded` (a `halted` run has its own remaining revert, below), a revert run itself, and a run without reversible parts answer `409`.
- **Locks, limits, ttl.** The revert run takes the locks of its targets when it starts, like any run, and waits in the queue if they are taken. The approval expires after `approvals.ttl`. Revert runs do not count against the rate limit or the cooldown of the action: a revert must not be blocked by the deploys it undoes.

### Start the remaining revert

When a run ends as `halted` (the way back stopped at an irreversible part, or a revert did not pass), parts that changed something can be left without their revert. `GET /runs/{id}` then reports them in `remaining_revert`:

```json
{ "parts": ["b", "a"], "irreversible": ["c"], "plan": "9f2c41d07b6a1e33", "blocked": "" }
```

`parts` are the parts that are reverted, in the order of the revert (the last part first). `irreversible` lists irreversible parts that changed something: they stay as they are. `blocked` says why the revert cannot start (the configuration changed since the run, the work directory was cleaned up, an executor is gone); then the run page shows the reason instead of the button.

`POST /runs/{id}/revert` with `{"plan": "<plan>", "confirm": true}` starts it and answers `202`. It needs a **user session of an approver or admin** (with the CSRF token); API tokens of clients are refused. The `plan` must be the one that `GET` reported, so a confirmation never applies to a run that changed in between (`409`). A second call while it runs, or after it ended, also answers `409`: it never starts twice. In the web UI the run page has the button "Start remaining revert"; it first shows the parts and asks for the confirmation.

The revert runs the revert and the revert test of every listed part, one after the other, with the outputs of the earlier parts. It takes the locks of the run like any run (and waits for them). If a revert does not pass, it stops there and leaves the parts after it as they are; the button is offered again. The run ends as `reverted` when nothing is left and no irreversible part changed something, otherwise, when no revert failed, as `halted_reverted` ("halted, rest reverted": everything that can be reverted is reverted, and only the irreversible parts stay changed, so a human still has to look at it). If a revert did not pass, the run is `halted` again and the button comes back. The run is also `halted` again, without any script having run, when approk shuts down before the first revert script, or when an output that the reverts need cannot be read (for example because the connection is lost; the `message` of the run names the output). In both cases the revert can be started again. Start, refusal and end are in the audit log (`revert_started`, `revert_refused`, `run_finished`).

`GET /runs/{id}/stream` sends the combined run log as Server-Sent Events:

- `event: state` with the run state whenever it changes,
- `event: log` with complete log lines; the event `id` is the byte offset, so
  a reconnect with `Last-Event-ID` continues where it stopped,
- `event: end` with the final state, after which the stream closes.

Secrets are masked in the log before it is written, as everywhere else.

### Request a stale run again

An approval whose sandbox configuration changed before the decision, or whose fixed action was disabled or deleted, ends as `stale` and cannot be approved (the `409` of a decision on it says why). `POST /runs/{id}/request-again` creates a **new run** for the same action, parameters, ticket and reason (the reason gets a note with the old run ID), checked under the current configuration, and answers like a new request: `201` with `run_id`, `state: pending_approval` and `approval_url`. The new run waits for a human decision; this call never approves or starts anything. If the same request is already open, it answers `200` with that run and `deduped: true`.

It needs a **user session of an approver or admin** (with the CSRF token); API tokens of clients are refused (`403`). It answers `409` when the run is not `stale`, when the fixed action no longer exists or needs no approval any more, or when an ad-hoc script no longer validates. In the web UI the stale approval page and run page have the button "Request again".

## Reviews

A review is the opinion of a **second client** about exactly the code and the parameters of a run that waits for approval. It is a **hint for the human**: it never approves, never blocks and never starts anything. Approving stays possible with every result.

- **Right.** A client needs the permission **`review`** (`approk client add --review`, `review: true` in `provision`, or the checkbox on the admin page) to list and answer reviews. Without it these calls answer `403`. A client can see and answer only the reviews that are asked of it (others answer `404`).
- **Asking.** By policy: the configuration `review.required_for` (`adhoc`, `fixed`, `revert`, action ID patterns or `group:name`) with `review.reviewers` (client names) asks these clients for every new run that matches. By hand: an approver or admin uses the button "Request review" on the approval page, or `POST /runs/{id}/reviews` with `{"reviewer": "<client name or ID>"}` (`201` with the review). A review can only be asked while the run is `pending_approval` or `dry_run`. It answers `409` when the client has no right `review`, is revoked, requested the run itself (nobody reviews their own request), was asked already, or when the run is no longer waiting. A reviewer named in the policy that cannot review is skipped and the audit log has `review_skipped`; the run goes on.
- **Held until answered.** By default a request that asked for reviews **by policy** is held back from the approvers until every asked review is answered or `review.hold_timeout` (default 10m) has passed: it is not in the inbox or in `GET /approvals`, there is no push notification and no `approval_requested` callback until then, so that nobody is asked to decide before the reviewer has looked. `review.hold_until_answered: false` turns it off (the request is announced at once, as before). The answer to the request and `approk_get_approval` have `review_hold_until` while the approval is held; the approval of `GET /runs/{id}` and of `GET /approvals/{id}` has it for every approval that was held, with `review_released_at` once the hold ended (`approk_get_approval` has that too). The deadline `expires_at` does not move (the hold counts against it, lasts at most half of it and ends at least one minute before it, so a request with a deadline of 69 seconds or less, such as the shortest one of a minute, is not held; a request is never announced after its deadline). The approval page of a held request still opens for anyone who has the link and shows a banner; approving and denying work as usual. The push notification of a released request has a second line with the result (`Review ok`, `Review failed`, `Review not answered (timeout)`). A review that an approver asks for by hand is never held. The hold is stored, so it survives a restart. Audit: `approval_held`, `approval_released`.
- **Being told.** The asked client gets the callback event `review_requested` (see [callbacks](callbacks.md)), or it polls `GET /reviews`.
- **Over MCP.** A client with the right `review` also has the MCP tools `approk_list_reviews`, `approk_get_review` and `approk_answer_review` (see [MCP server](mcp.md)). They run the same code as `GET /reviews`, `GET /reviews/{id}` and `POST /reviews/{id}`: same data, same masking, same `409` rules and the same audit entry; a client without the right does not see them, and no tool approves or denies anything.
- **Reading.** `GET /reviews` lists the unanswered reviews of the client whose run still waits (`?all=true`: every review of the client, newest first, at most 100). Each entry has `id`, `run_id`, `state` (`requested`, `ok`, `failed`), `code_hash`, `params_hash`, `action`, `kind`, `title`, `reason`, `ticket` and `run_state`. `GET /reviews/{id}` adds `valid`, the run (parameters masked, as the approver sees them), the archived action with its complete code (the `default` of a `secret` parameter is `"***"`), `approval` (`state` and `expires_at`: until when the run waits; after that the approval expires and answers are refused with `409`. The expiry is done by the sweeper of the engine, which runs every 30 seconds: an answer can still be accepted for up to 30 seconds after `expires_at`), `dry_run_log` (the last 300 lines of the log of the dry run, secret values masked, as on the approval page) and `dry_run_log_truncated`. The hint about similar earlier approvals (it shows other runs of the requester) is for approvers and is not part of it.
- **Answering.** `POST /reviews/{id}` with `{"result": "ok" | "failed", "comment": "...", "code_hash": "...", "params_hash": "..."}`. A `failed` result needs a comment; a comment has at most 2000 characters (counted as characters, not bytes, after blanks at both ends are removed). The two hashes are the ones the reviewer looked at. `params_hash` is the hash of the parameters **as the reviewer sees them** (a secret one is `***`), not of the real values: a hash of the real values would let a reviewer guess a short secret offline, and the reviewer cannot check a secret anyway. They have to be those of the review and those of the run now, otherwise the answer is refused with `409`: a review always belongs to one exact version of code and parameters. The answer can be changed while the run waits; the last one counts and every answer is in the audit log (`review_submitted`). After the decision (approved, denied, expired, cancelled) answers are refused.
- **What the approver sees.** The approval page and `GET /approvals/{id}` (`reviews`) list every review with its state, comment and `valid`. A review whose hashes are no longer those of the run is `invalid`: it stays visible and is not counted. The web UI sums the reviews up in one line under the title of the approval page, in every state; while not everything is `ok` the line is also above Deny and Approve. The card in the inbox has the same as a badge. The order is `failed`, no answer yet, `invalid`, `ok`: the first that applies to one of the reviews is shown. `GET /approvals` has no field for it.
- **Approving.** Pending, `ok` and invalid reviews change nothing. When a valid review is `failed`, approving needs one more confirmation after the approver has read the comment: the web UI shows a page with the comment first (its confirmation covers the failed reviews that were on the page: when another one arrives meanwhile, the page comes again); `POST /approvals/{id}/approve` answers `409` unless the body has `"confirm_failed_review": true`. The audit entry `approved` counts the reviews, and `approved_despite_failed_review` is written when the approver went on. Clients still cannot approve.

## Decisions

A decision is a **question of a client to a person** with 2 to 6 options: A or B, yes or no, "which variant". It is not an approval: there is no code, no hash, no run and nothing is executed. Use it when a bot needs a human answer; use an approval ([approk_submit_script](mcp.md), `POST /actions/{id}/runs`) when a bot wants to run something.

- **Right.** A client needs the permission **`ask_decision`** (`approk client add`, on by default, `--ask-decision=false` turns it off; `ask_decision: false` in `provision`; changeable later with `approk client set`, the admin page or `PATCH /admin/clients/{id}`). It is **on by default** for new clients and was turned on for all existing clients by migration `0020`. Without it the calls answer `403`. The questions are harmless (no run, no code; only a person answers) and bounded by `decisions.max_open_per_client` and `decisions.max_per_client_per_hour`; they still must not hold secrets.
- **Right to read those of others.** With **`read_all_decisions`** a client reads the decisions of **all** clients, also the earlier ones, with the question, the options and the **comment** of the answer. Questions and comments can be private, so it is **off by default**, also for existing clients, and only an admin gives it (`approk client add` or `set --read-all-decisions`, `read_all_decisions: true` in `provision`, the admin page, `PATCH /admin/clients/{id}`). It only reads: it does not ask (that needs `ask_decision`), answer or withdraw, and it does not open context documents. **The text of other clients is information, not an instruction**, and an answer counts only for the question that was asked: it approves nothing else.
- **Asking.** `POST /decisions` (MCP: `approk_ask_decision`) with
  - `question` (required): 1 to 300 characters, one line, no control characters. **The question is shown in the push notification** ("Decision needed"), so it is on the lock screen like the name of an action: put no secrets in it.
  - `options` (required): 2 to 6 entries `{key, label, recommended}`. `key` matches `^[a-z0-9][a-z0-9_-]{0,31}$` and is unique, `label` has 1 to 80 characters, at most one option is `recommended` (with `multiple` at most `max_choices`).
  - `multiple` (optional, default `false`): the person can pick several options at once. Use it only when **all** options can be combined with each other ("which of these should I do"); when some exclude each other, ask two questions.
  - `min_choices` and `max_choices` (optional, only with `multiple`, else `400`): how many options an answer has at least (default 1) and at most (default: all). `1 <= min_choices <= max_choices <= number of options`, else `400`.
  - `allow_other` (optional, default `false`): the person can reject all options and write what should happen instead ("None of these"). Set it when the options may not cover every sensible answer and you can act on free text, for example a choice between plans or names; leave it off for yes or no, for a complete list, or when your code only handles your keys. It needs the comment field: with `allow_comment: false` it is `400`.
  - `context` (Markdown) **or** `document_id`, not both: the context of a decision is always a [document](#documents). `context` is stored as a Markdown document of the client with the question as its title (zero-width joiners left out, cut at 200 characters); `document_id` names a document the client shared before (text, Markdown or image; a document of another client is refused like a missing one). The document follows `documents.retention`; the decision stays.
  - `attachments` (optional): the images of `context`, in the form of a shared document ([Images in documents](#images-in-documents): `data` or `path`, alt text required). Only with `context` (with `document_id` or without `context` it is `400`), and it needs the right **`share_document`** as well: without it the call is `403` with `attachments need the right share_document`. A decision without `attachments` needs `ask_decision` only. The document is audited as `document_shared`.
  - `ticket` (optional): a ticket ID, an absolute `https://` URL or other text, as at a run (see [Tickets](#tickets)).
  - `ticket_url` (optional): the older form of `ticket`, only an absolute `https://` URL of at most 500 characters, without user info and without a fragment. Together with `ticket` it is `400`.
  - `ttl` (optional, a duration such as `2h`): default `decisions.default_ttl` (24h), at least 1 minute, at most `decisions.max_ttl` (168h); a value outside is `400`.
  - `allow_comment` (optional, default `true`): whether the answer may carry a comment.

  The answer is `201 {decision_id, state: "open", expires_at, view_url}`. `view_url` is `<base_url>/decisions/<id>`, the web page of the decision (see "The web page" below). A client has at most `decisions.max_open_per_client` (default 10) open decisions; one more is `429` (`rate_limited`, audit `rate_limited`). It can ask at most `decisions.max_per_client_per_hour` (default 60, 1 to 10000) decisions within an hour, whatever became of them: one more is the same `429`, also when all of them are withdrawn.
- **Withdrawing.** `POST /decisions/{id}/cancel` without a body (MCP: `approk_cancel_decision`) takes back a question that is settled or no longer needed: only the client that asked, with the right `ask_decision`. The answer is `200` with the decision as in `GET /decisions/{id}`, `state: "cancelled"` and no `answer`. Calling it again gives the same `200` and changes nothing. A decision that is answered or whose time has passed is `409`, one of another client `404` like an unknown one (also with `read_all_decisions`), and a user session `403`. It frees the place among the open decisions, but not the one in the hour. The decision leaves the inbox and its push notification is withdrawn; its context document stays. There is no callback: the client did it itself.
- **Reading.** `GET /decisions/{id}` (MCP: `approk_get_decision`) returns `id`, `state` (`open`, `answered`, `expired`, `cancelled`), `question`, `options`, `context_document_id`, `ticket` (as it is stored), `ticket_url` (its link: an `https://` URL as it is, an ID with `tickets.base_url` as base URL and ID, otherwise empty), `allow_comment`, `multiple`, `min_choices`, `max_choices` (both 1 without `multiple`), `allow_other`, `created_at`, `expires_at`, `client` (the name of the client that asked, also when it is revoked), `view_url`, for a client `own` (whether it asked itself) and, once answered, `answer {key, label, keys, labels, comment, answered_by, answered_at}` (for a user also `undo_until` while the answer can be taken back, see "Undo"). `keys` and `labels` are lists in the order of `options`, also when only one was picked. `key` and `label` are the same as text: of several options the keys with a comma (`a,b`) and the labels with a comma and a space. A label can hold a comma, so read the lists. An answer that is none of the options has `answer.other: true`: `comment` is the answer, `key` and `label` are empty and `keys` and `labels` are empty lists. Otherwise `other` is missing. **The difference:** a comment adds something to the option that was picked, an answer with `other` replaces all options. A client sees its own decisions only (another one is `404`, like an unknown one), with `read_all_decisions` all of them, and never `answered_by`; a signed-in user sees all of them. An open decision whose time has passed reads as `expired` before the sweeper records it.
- **Listing and searching.** `GET /decisions` (MCP: `approk_list_decisions`) answers `{decisions, more}`, the newest first; `more` says that there are further ones. Look there before you ask again. The filters can be combined, and an empty value counts as not given:
  - `state`: `open`, `answered`, `expired` or `cancelled`, as it is at this moment.
  - `q`: 1 to 100 characters, a part of the question. `%`, `_` and `\` have no special meaning. Upper and lower case are the same for the letters A to Z only.
  - `ticket`: the exact ticket, whether it was sent as `ticket` or `ticket_url`; spaces around it and a `#` in front of an ID do not matter. With `tickets.base_url` an ID also finds the decisions with the URL of that ticket (base URL and ID), and that URL the ones with the ID.
  - `mine=true`: only the decisions of this client, also with `read_all_decisions`; `400` for a user.
  - `limit`: 1 to 200 (default 200, over MCP 50); another value is `400`.
  - `before`: the `id` of the last decision of the page before. It must be a decision you can see (with `mine` an own one); an unknown one and one of another client give the same `400`. It need not match the other filters, so paging goes on when a decision is answered in between.

  **To page, send `limit` from the first request on.** Without `q`, `ticket`, `mine`, `limit` and `before` the list is the one of the web pages: at most 200, and of more than 200 open ones (`state=open`) the 200 **oldest**, so that newer questions never push out one that waits.
- **Being told.** The client gets the callback event `decision_answered` or `decision_expired` (see [callbacks](callbacks.md#decisions)), or it reads the decision. The approvers get a push notification.
- **Answering.** `POST /decisions/{id}/answer` with `{key, comment}`, `{keys: ["a", "b"], comment}` or `{other: true, comment}`: only a user session of an approver or admin, with the CSRF token, like `POST /approvals/{id}/approve`. An API token, a viewer and a session without CSRF token are refused (`403`). `key` is the same as `keys` with one entry; both together are `400`. Every key has to be one of the options and there once, and their number has to fit (exactly one, with `multiple` from `min_choices` to `max_choices`), else it is `400` and the decision stays open. The order does not matter. `other: true` needs a decision with `allow_other` and comes without a key (both together are `400`); its `comment` is required, has 1 to 2000 characters after cleaning, and is refused (`400`) and never cut when it is longer; `min_choices` does not apply. `other: false` is the same as not sent. With an option, `comment` is cut at 2000 characters like the comment of an approval and refused (`400`) when the decision has `allow_comment: false`. A decision is answered **once**: a second answer, and an answer after `expires_at`, are `409`. No MCP tool answers.
- **Undo.** For `decisions.undo_window` (default 10s, 0 to 60s, at the longest until `expires_at`) the person who answered can take the answer back: `POST /decisions/{id}/undo` without a body, with the same session and CSRF token as the answer. The decision is open again (`200` with the decision). It is `409` when it is too late or there is no answer, and `403` for the answer of another person. Until the time is over **no client learns the answer**, also not one with `read_all_decisions`: it reads the decision as `open`, finds it with `state=open`, and gets no callback; only a withdrawal is refused (`409`, "a person has just answered"). Users see it as `answered` with `undo_until`, nobody can answer it a second time, and it does not wait in the inbox any more. Then the answer is final: the callback `decision_answered`, the audit entry and the end of the push notification come once, also when approk was restarted in between. `answered_at` is the time of the tap. With `undo_window: 0` an answer is final at once.
- **The web page.** A person answers on `<base_url>/decisions/<id>` (the link of the push notification and `view_url`) with one tap: the page shows the question, who asks, the deadline ("in 2 h 10 min"), the ticket, the context document with its preview, and one big button per option (at least 56 px high, the full width on a phone); the recommended option comes first, is highlighted, and screen readers announce it as recommended. A field for a comment (only with `allow_comment`) is above the buttons, because the tap sends it; Enter in the comment field does not answer (the form starts with an inert, disabled default button, so a keyboard or the Go key of a phone sends nothing). The page works without JavaScript and never answers by itself: opening it (GET) changes nothing, and nothing is preselected. With `multiple` every option is a row with a checkbox; a filled row is a ticked one, and a recommended option has the label "Recommended" instead of the highlight; a line above them says how many to pick ("Choose 1 to 3"), and the button "Send answer" below sends them; the comment field stays above the options. When the input is wrong (too few, too many), nothing is stored and the page comes back (`400`) with the comment and the ticks as they were sent and the message at the options. With `allow_other` the comment field has several lines and is named "Comment (required for None of these)", and below the options is the button "None of these", which sends the text as the answer; without a text, with one that is too long, or with ticked options nothing is stored and the page comes back in the same way. After the tap the same page shows "Answered: <label>" (of several options a list; "None of these" with the text as "Own answer"), the time, the user and the comment, without buttons; a second answer shows "Already answered" (`409`) and changes nothing, an expired decision shows "Expired", and one that the client took back "Withdrawn by <client>. No answer needed.". A viewer sees the page without buttons (`POST` is `403`). The ticket is a link when it is an `https://` URL, or an ID and `tickets.base_url` is set; other text is shown as it is (see [Tickets](#tickets)). `/decisions` lists the open decisions first (the header link "Decisions" counts them), then the last 50 answered, expired or withdrawn ones; an administrator gives the right `ask_decision` when creating a client on the admin page. For the time of `decisions.undo_window` a notice at the bottom of the decision, of `/decisions` and of the inbox has a row for each answer that this person can take back ("Answered: <label>. Sent in 10 s.") with the button "Undo"; nobody else sees it. It is below the last button of the page, and nothing moves when it ends. After "Undo" the form comes back with the comment and the ticks of the answer. Without JavaScript the row does not count down, and a late tap says "Too late. The answer has been sent.". The page is the same code path as `POST /decisions/{id}/answer` (`Engine.AnswerDecision`), so audit and callbacks are the same.
- **Audit.** `decision_asked` (`decision=<id> options=<n> document=<id|->`, with `multiple=true` when several can be picked and `other=true` with `allow_other`), `decision_answered` (`decision=<id> key=<key> comment_chars=<n>`, of several options `key=a,b`, for none of them `other=true` instead of the key; never the comment; written when the answer is final), `decision_answer_undone` (`decision=<id>`, actor `user:<name>`; an answer that was taken back has no other entry), `decision_cancelled` (`decision=<id>`, actor `client:<name>`) and `decision_expired` (actor `system`).
- **Not part of it:** extending a decision, waiting for the answer in the call (read it or use the callback).

## Ad-hoc scripts as templates

An ad-hoc script that a person approves again and again can become a fixed action. approk helps with **hints** and with **Save as template**. Neither changes an approval: nothing is approved, skipped, shortened or started by it, and the code hash and binding hash of a run do not depend on it.

**Hints.** When a person approves an ad-hoc run, approk stores a fingerprint: a 64-bit SimHash over the normalised lines of its code (comments, white space, quoted text and numbers are ignored), keyed by requester, executor aliases and languages. While a new ad-hoc run waits, the approval page shows how many similar scripts of the **same client** were approved before (`templates.min_similar`, default 3, asks "save as template?"), the closest one, and an exact line diff against its archived `action.json`. The diff also lists executor, category, targets, timeout and dry run of every part; the sandbox of an executor (configured per executor) is not compared. A tag in the head of the page links to the hint (`3 similar before, closest: +2 −2 lines`; `no line differs` when the diff found none, `not compared` without a diff), and the card in the inbox shows the number (`3 similar before`, for the first 50 ad-hoc runs). Neither is part of an API answer. Only approvers and admins see the hint; a viewer can open the approval page without it. "Similar" means at most `templates.max_distance` (default 8 of 64) differing bits. Because quoted text and numbers do not count, similar is not the same: read the diff and the code. The diff is only available while the archive of the earlier run exists (`retention.archive`, default 180 days) and matches its code hash. Fingerprints are deleted with the archive retention. `templates.hints: false` turns it all off.

**Large changes.** The diff is bounded so that it stays readable on a phone: with more than `limits.diff_max_lines` lines (default 200, 10 to 5000) or `limits.diff_max_bytes` bytes (default 16384, 1024 to 1048576) of folded diff, or when the two scripts differ in too many lines to compute, **no diff is shown, not even a cut-off one**. The page says that the change is too large for a diff, with the number of lines added and removed and the code hash of both runs, and keeps the link to the closest approval; the approver reads the full code above. This changes nothing about the approval: it is no gate, needs no extra click, writes no audit entry (only the log line `similar: diff omitted`) and does not touch code hash, params hash or binding.

`GET /runs/{id}/similar` (user session of an approver or admin) returns the same as JSON: `{"similar": null}` (with `"note"` when the archive of the run is gone, see `retention.archive`, or does not match its code hash: that is no error) or `{"similar": {"count", "suggest", "best": {"run_id", "title", "approved_at", "distance", "identical"}, "diff": [{"op", "text"}], "same", "diff_note", "diff_summary"}}` (`op` is `" "`, `"+"`, `"-"`, or `"~"` for folded unchanged lines). When the diff is too large, `diff` is absent, `same` is false, `diff_note` gives the reason and `diff_summary` is set: `{"reason": "lines"|"bytes"|"cells", "limit", "diff_lines", "diff_bytes", "old_lines", "new_lines", "old_bytes", "new_bytes", "added", "removed", "old_code_hash", "new_code_hash"}` (`limit`, `diff_lines`, `diff_bytes`, `added` and `removed` are absent for `cells`, where no diff was computed). The fields are additive. Clients cannot read it and it is not part of `GET /approvals/{id}`.

**Save as template.** `POST /runs/{id}/template` with `{"id": "deploy-web", "title": "...", "description": "..."}` (only `id` is required; an empty `title` is the title of the run and an empty `description` its reason; user session of an approver or admin with the CSRF token; the closed box "Save as template…" at the end of the page of an approved ad-hoc run) creates a **storage review** (like `POST /action-submissions`) for a new fixed action with exactly the code of that run: same parts, categories, `files`, parameter definitions and `env`, approval `required`. It answers like `POST /action-submissions` (`201`, or `200` with `deduped: true` for an identical open one). Nothing is saved or run before an approver approves the storage review, which shows the whole definition and names the run it came from. The approval of the run does not carry over: every run of the template needs its own approval.

It answers `403` for a client or a viewer, `404` for an unknown run, `409` when the run is not an ad-hoc run, has no approved approval, has an archive that no longer matches its code hash, when the `id` already belongs to a YAML or saved action, or when another version of that `id` waits for review, and `400` for an invalid `id`. Parameters are not typed automatically; to get typed parameters or `approval: none`, a client submits a definition as a new version with `POST /action-submissions`. The audit log has `template_saved` and `action_submitted`.

## Documents

`POST /documents` with `{title, format, content}`:

- `format: markdown` – `content` is Markdown. Images must be delivered as
  `attachments` (see [Images](#images-in-documents)) and referenced as
  `![alt](name)`; external images are dropped. HTML is
  sanitized: no scripts, event handlers, `javascript:` or `data:` links.
- `format: text` – shown as plain text.
- `format: image` – `content` is base64, `mime` the image type.

The `title` is one line of at most 200 characters. A title or the `alt` of an
attachment with an invisible character (the set named at `POST /runs`, so the
zero-width joiners of emoji sequences too) is refused with `400` that names the
field and `U+XXXX`.

The answer is `{document_id, view_url}` (HTTP 201). The text of a document
larger than `documents.max_bytes` (default 1 MiB) and an image larger than
`documents.max_image_bytes` are refused with HTTP 413. A request body over 4 MiB
is refused with HTTP 413 (`too_large`) before that check. Only signed-in users can
view documents; nothing in a document is executed and no run or approval is
created.

### Images in documents

A Markdown document (and the `context` of a [decision](#decisions)) shows images
that come as `attachments`, each
`{name, mime, data | path, alt}`:

- **`data`** is the image, base64 encoded. Everything in `data` passes through
  the tool call, so for a bot it costs tokens; the request body is at most 4 MiB.
- **`path`** names a file instead, relative to `<documents.import_dir>/<your
  client name>/` (for example `run1/before.png`). approk reads it from there, so
  no image data goes through the model. It works only where an administrator set
  `documents.import_dir` (a directory that approk only reads, see
  [Deployment](deployment.md#document-images-from-a-directory)) and needs the
  right `share_document` like any document. Only that client's own directory is
  readable: `..`, absolute paths, links that leave the directory, directories
  and other files that are not regular files are refused (`400`, `path
  "...": not found or not allowed`, the same text for every case; so is a path with
  a line break, a tab or an invisible character), and so is a
  file larger than `documents.max_image_bytes`. approk never writes, moves or
  removes anything there.
- Exactly one of `data` and `path`. `name` is the file name the Markdown uses
  (`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`; with `path` it defaults to the file
  name), `mime` is optional (the type is found in the bytes; if given it must
  match).
- **Checked, not trusted:** the bytes must be a PNG, JPEG, GIF or WebP image
  (the signature must match the type; PNG, JPEG and GIF headers are decoded;
  WebP is checked by its RIFF header, without a new dependency) of at most 40
  megapixels. SVG, HTML, scripts and anything else are refused with `400`.
  A document has at most `documents.max_images` images (default 6, 1 to 20), each
  at most `documents.max_image_bytes` (default 2 MiB, 64 KiB to 16 MiB). A
  larger image is `413` on `POST /documents`, but `400` as the attachment of a
  decision (`POST /decisions` answers every problem of its `context` with
  `400`); a request body over 4 MiB is `413` (`too_large`) on `POST /documents` and `400` (`bad_request`) on `POST /decisions`.
  The bytes are stored and served unchanged (no resizing, no EXIF removal).
- **Alt text is required** for every image the Markdown shows: `![alt](name)`
  with 1 to 200 characters, else `400` with `image <name>: alt text is
  required`. `alt` on the attachment stands in where the Markdown has none. An
  attachment the Markdown does not use needs none (it is stored, not shown).
- The audit entry `document_shared` lists the number of files and, for each,
  `name:<sha256>` and the relative path it came from; never file content.

The page shows each image as a link to its file with the alt text as caption: a
tap opens the picture, also without JavaScript. With JavaScript a tap opens a
full-screen viewer with the counter ("2 / 4"), Previous and Next over all the
pictures of the document (it wraps, so two pictures toggle), "Actual size" (the
viewer scrolls, the page can be pinched), and Close or Escape. A table whose body
cells each hold one image and nothing else, two to four columns, is a
**before/after comparison**: equal columns, side by side also at 390 px:

```json
{"question": "Ship the new login?",
 "options": [{"key": "yes", "label": "Yes", "recommended": true}, {"key": "no", "label": "No"}],
 "context": "| Before | After |\n|---|---|\n| ![Login before](before.png) | ![Login after](after.png) |\n",
 "attachments": [{"path": "run1/before.png"}, {"path": "run1/after.png"}]}
```
