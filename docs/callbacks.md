# Callbacks

Each API client can have a callback URL. approk sends `POST` requests with a
JSON body when one of the client's runs or storage reviews changes:

`approval_requested`, `approved`, `denied`, `expired`, `run_finished`,
`action_submission_approved`, `action_submission_denied`,
`action_submission_expired`.

Set the URL in the admin page, with `PUT /api/v1/admin/clients/{id}/callback`
or with `approk client callback <client> <url>`. Each time a URL is set, a
new signing secret is generated and shown once.

## Request

Headers:

- `X-Approk-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`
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
  "state": "succeeded",
  "started": "2026-01-01T10:00:00Z",
  "finished": "2026-01-01T10:00:20Z",
  "parts": [
    {"id": "restart", "category": "reversible", "state": "ok", "exit_code": 0, "test_passed": true, "reverted": false}
  ],
  "run_url": "https://approk.example.com/runs/01J..."
}
```

Storage review events carry `submission_id`, `action`, `version_no`,
`state` and `approval_url` instead of run fields. Callbacks never contain
code, parameter values or secrets.

To verify a request, recompute the HMAC over `t + "." + raw body` with the
secret, compare it in constant time and reject old timestamps (for example
older than five minutes). Use the delivery ID to drop duplicates.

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
