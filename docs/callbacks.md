# Callbacks

Each API client can have a callback URL. approk sends `POST` requests with a
JSON body when one of the client's runs or storage reviews changes:

`approval_requested`, `approved` (once, with the last of several approvals; a first vote sends no callback), `denied`, `expired`, `run_finished`,
`action_submission_approved`, `action_submission_denied`,
`action_submission_expired`.

Set the URL in the admin page ("Edit callback"), with
`PUT /api/v1/admin/clients/{id}/callback` or with
`approk client callback <client> <url>`. The page and the API ask for the
password of the admin and, with TOTP, a code
([confirming admin actions](api.md#confirming-admin-actions)). Each time a URL is set, a
new signing secret is generated and shown once.
`approk client list` shows the callback URL of each client in its last
column, or `-` when the client has none.

## Request

Headers:

- `X-Approk-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`
- `Authorization: Bearer <token>`: only for clients with a bearer token in
  the configuration (see [Bearer token](#bearer-token)); sent in addition to
  the signature
- `X-Approk-Delivery`: delivery ID, the same for every retry of one event
- `X-Approk-Event`: event name

Body (example):

```json
{
  "source": "approk",
  "event": "run_finished",
  "delivery_id": "01J...",
  "run_id": "01J...",
  "action": "restart-service",
  "kind": "fixed",
  "title": "Restart the service",
  "ticket": "T-42",
  "reason": "certificate renewed",
  "state": "succeeded",
  "started": "2026-01-01T10:00:00Z",
  "finished": "2026-01-01T10:00:20Z",
  "parts": [
    {"id": "restart", "category": "reversible", "state": "ok", "exit_code": 0, "test_passed": true, "reverted": false}
  ],
  "log_tail": ["10:00:19.870 [restart/run] service restarted", "10:00:20.001 [approk] run exited with 0"],
  "log_truncated": true,
  "run_url": "https://approk.example.com/runs/01J..."
}
```

`kind` is `fixed`, `adhoc` or `revert` (a run that reverts an earlier run, see
[Request the revert of a finished run](api.md#request-the-revert-of-a-finished-run)).

`title`, `ticket` and `reason` (the last two only when the request had them)
are the ones of the run, so a receiver does not need a second request. For an
action with a [`display` block](actions.md#display) `title` is the finished
one, for example `Unlock uptime-kuma`. They are text typed by the requester, not secrets; do not put secrets in them.
`log_tail` is only sent to clients with `log_lines` (see
[Log excerpt](#log-excerpt)).

The event `approval_requested` goes out when the approvers are told about the request. With `review.required_for` and `review.reviewers` set it waits until the asked reviews are answered or `review.hold_timeout` has passed (`review.hold_until_answered`, see [Reviews](api.md#reviews)); the request answers with `review_hold_until` meanwhile. A request that is decided while it is held (a person opened it by its link) sends no `approval_requested`, only the decision.

The event `review_requested` goes to the client that is asked for a review
(see [Reviews](api.md#reviews)), not to the one that requested the run, and it is
signed with the secret of the asked client. It carries `review_id`,
`review_url` (`<base_url>/api/v1/reviews/<review_id>`), `code_hash` and
`params_hash` (the hashes to send back with the answer; the second is over the
masked parameters, so it does not reveal a secret), the run fields
(`run_id`, `action`, `kind`, `title`, `state`, ...) but no `parts`, no
`log_tail` and no `run_url` or `approval_url`: the reviewer reads the run
through the review.

<a id="decisions"></a>The events `decision_answered` and `decision_expired` go to the client that asked the
question (see [Decisions](api.md#decisions)), signed with its secret, and to no other
client. They carry `decision_id`, `title` (the question), `state` (`answered` or
`expired`), `decision_url` (`<base_url>/decisions/<id>`) and, for
`decision_answered`, `answer` (the `key` of the option, of several the keys separated by
commas: `a,b`), `answers` (the keys as a list, also when it is only one) and `comment`
(the text of the person, if there is one). When the person picked none of the options
(only with `allow_other`), the callback has `other: true` and the answer in `comment`,
and `answer` and `answers` are missing. `action` is empty and there is no run field. The
context of the decision, a document, is not part of the callback. `decision_requested`
(the question was asked) is for the push notification only and is not sent as a callback,
and neither is the withdrawal of a decision: only the client that asked can do that
([`POST /decisions/{id}/cancel`](api.md#decisions)), so it knows.

`decision_answered` is sent when the answer can no longer be taken back: 10 seconds
after the tap by default (`decisions.undo_window`, `0` sends it at once). An answer that
the person took back is never sent; the next one is.

```json
{"source": "approk", "event": "decision_answered", "delivery_id": "01J...", "decision_id": "01J...",
 "action": "", "title": "Ship variant A or B?", "state": "answered", "answer": "a",
 "answers": ["a"], "comment": "A, the text is shorter", "decision_url": "https://approk.example.com/decisions/01J..."}
```

A run that is cancelled while it waits for approval sends only `run_finished` (state
`cancelled`): its approval is `cancelled`, nobody denied it, so there is no `denied`
event.

`comment` is the optional text of the person who decided (see
[A comment with the decision](api.md#a-comment-with-the-decision)). It is in the
events `approved` and `denied` and in the storage review events
`action_submission_approved` and `action_submission_denied`, when there is one.

Storage review events carry `submission_id`, `action`, `version_no`,
`state` and `approval_url` instead of run fields. Callbacks never contain
code, parameter values or secrets.

To verify a request, recompute the HMAC over `t + "." + raw body` with the
secret, compare it in constant time and reject old timestamps (for example
older than five minutes). Use the delivery ID to drop duplicates.

## Bearer token

A receiver behind a proxy or a gateway that only lets requests with
`Authorization: Bearer <token>` through can get that header from approk. The
signature stays: the receiver can check one or both.

The setting is per API client (by name) in the configuration file, because
the token must come from the operator and not from the admin page:

```yaml
callbacks:
  clients:
    my-bot:                                   # the name of the API client
      bearer_token_env: MY_BOT_CALLBACK_TOKEN # or: bearer_token_file: /run/secrets/my-bot-callback-token
```

- A bearer token is sent in clear text over a plain `http://` callback URL. For a target that is not on the local machine, approk logs a warning once per client at the first delivery; use `https://`.
- Set exactly one of `bearer_token_env` (the name of an environment variable
  of approk) and `bearer_token_file` (a file that holds the token; a trailing
  line break is ignored). The token itself is never written to the
  configuration file or the database.
- The token must be visible ASCII without spaces (at most 4096 bytes). A
  missing or empty variable or file, or an invalid value, stops approk at the
  start with an error that names the source (never the value). A name under
  `callbacks.clients` that matches no API client is logged as a warning.
- A file is read again for every delivery attempt, so a rotated token is used
  without a restart. If the source cannot be read at that time, nothing is
  sent and the failure (naming the source) is written to the audit log.
- The token is not logged, not written to the audit log, and not shown by the
  admin page or the API; error messages mask it.

## Log excerpt

A client can get the end of the run log in the callback, so the receiver does
not need a second request. It is set per API client (by name) in the
configuration file:

```yaml
callbacks:
  clients:
    my-bot:
      log_lines: 20   # 0 (default) = no log; at most 200
```

- `log_tail` holds the last `log_lines` lines of the run log, as the run page
  shows them (with the time and the part in front). `log_truncated: true`
  says that the log has more lines before them. Lines longer than 1000 bytes
  are cut. Without a log (for example `approval_requested`, `denied`) the
  fields are left out.
- The log was masked when it was written: parameters marked `secret` and
  secrets from the server configuration are `***`, as on the run page and in
  `GET /runs/{id}/logs`. The limit of that masking applies (see SPEC.md,
  *Secrets*): an altered value (encoded or split) is not recognised. Only
  turn `log_lines` on for a receiver that may read the log.
- `log_lines` can be used with or without a bearer token.

## Event filter

By default a client gets a callback for every event. A client that only wants
some of them, for example only the end of a run and refusals, lists them per
API client (by name) in the configuration file:

```yaml
callbacks:
  clients:
    my-bot:
      events: [run_finished, denied, expired]
```

- Known events: `approval_requested`, `approved`, `denied`, `expired`,
  `run_finished`, `review_requested`, `decision_answered`, `decision_expired`,
  `action_submission_approved`, `action_submission_denied` and
  `action_submission_expired`. An unknown name or the same name twice is
  a configuration error.
- An empty list means every event. Events that are filtered out are not sent
  and leave no audit entry.
- The filter only limits callbacks. It changes nothing about the runs, and
  Web Push notifications have their own settings.
- `events` can be used together with a bearer token and `log_lines`.

## Delivery

- A 2xx answer counts as delivered. Network errors, timeouts, `408`, `429`
  and `5xx` answers are retried with exponential backoff
  (`callbacks.attempts`, `callbacks.backoff`), each attempt limited by
  `callbacks.timeout`. Any other answer (other `4xx`, or a redirect) is
  final and is not repeated.
- Redirects are not followed and proxy settings are ignored.
- The URL must be `https`, or `http` to a private (LAN) address. Loopback,
  link-local (including cloud metadata addresses), multicast, unspecified and
  reserved addresses (`192.0.0.0/24`, `198.18.0.0/15`, `240.0.0.0/4`,
  `fec0::/10`, Teredo) are refused; a NAT64 (`64:ff9b::/96`) or 6to4
  (`2002::/16`) address is judged by the IPv4 address it contains; this is checked for every resolved address at
  connect time. `callbacks.allow_loopback: true` allows loopback targets.
- The result of each event (delivered or failed) is written to the audit
  log. A failed callback never changes the run.
- Deliveries run in parallel: at most 8 requests at the same time, and at
  most 2 of them to one client. A request holds its place for one attempt
  only; while a failed delivery waits for its next attempt (backoff) it holds
  none. A slow or failing target therefore does not delay the callbacks of
  other clients. There is no order between the events of a client. When more
  than 2000 deliveries are running or waiting, further events are dropped and
  logged (`approk_callback_deliveries_total{result="dropped"}`).
