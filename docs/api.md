# REST API

Base path `/api/v1`. Requests and responses are JSON. Errors look like
`{"error": "...", "code": "...", "details": ...}`.

Authentication:

- API clients send `Authorization: Bearer <token>`.
- Users sign in with `POST /auth/login` (`{"username", "password"}`), which
  sets a session cookie and returns a `csrf_token`. State-changing requests
  with the cookie must send it as `X-CSRF-Token`.

Approving and denying always needs a user session; API tokens can never
approve.

| Endpoint | Who | Purpose |
|---|---|---|
| `POST /auth/login`, `POST /auth/logout` | user | sign in and out |
| `GET /me` | any | current user or client |
| `GET /actions`, `GET /actions/{id}` | any | fixed actions (clients only see allowed ones) |
| `POST /actions/{id}/runs` | client, approver | request a run `{params, reason, ticket, dry_run}` |
| `POST /actions/{id}/disable`, `/enable`, `DELETE /actions/{id}` | approver | manage saved actions |
| `POST /action-submissions` | client with `submit_action` | submit an action definition (YAML or JSON, same format as action files) |
| `GET /action-submissions/{id}` | submitter, user | state of a storage review |
| `POST /action-submissions/{id}/approve`, `/deny` | approver | decide a storage review (`{reason}` for deny) |
| `POST /runs` | client with `submit_adhoc`, approver | submit an ad-hoc script (see `examples/adhoc.json`) |
| `GET /runs`, `GET /runs/{id}` | any | runs (clients: own runs unless `read_all_runs`) |
| `GET /runs/{id}/logs?part=&max_lines=&dry_run=` | any | run or part log |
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
| `POST /admin/reload`, `GET /admin/validation` | admin | reload actions, validation results |
| `GET /healthz`, `GET /version` | anyone | health and version |

A run request answers `{run_id, state, approval_url, warnings}` (HTTP 201,
or 200 with `deduped: true` when an identical request is already pending).
Rate limits and cooldowns answer HTTP 429.
