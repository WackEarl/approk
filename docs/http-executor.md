# http executor

The `http` executor sends HTTP requests that its configuration defines and
checks the responses: the status code and, optionally, values in a JSON
response. It does not run scripts: parts on an http executor use the
language `http`, a short list of `call <request>` lines that name requests
of the executor configuration. Action parameters can only fill `${name}`
placeholders in those requests; they cannot pick another host, method,
header or request.

Requests with `read_only: true` and no parameters can also serve as
[live status](live-status.md) next to fixed actions.

Typical uses are a fixed call to an internal API (turn on a maintenance
mode, flush a cache, trigger a job, grant a time-limited permission) and a
check of its result, with the test and revert of a part as further requests.

## Configuration

```yaml
executors:
  app-api:
    type: http
    base_url: "https://app.internal:8443/api"   # scheme://host[:port][/prefix]
    connect_timeout: 10s
    max_response_bytes: 65536                    # default 64 KiB, at most 1 MiB
    follow_redirects: false                      # default: a redirect is the response
    redirect_hosts: []                           # with follow_redirects: extra host:port targets
    tls:                                         # optional, https only
      ca_file: "/certs/app-ca.pem"               # a private CA; the system roots otherwise
      cert_file: "/certs/client.pem"             # optional client certificate ...
      key_file: "/certs/client-key.pem"          # ... and key (both or neither)
    headers:                                     # sent with every request
      Authorization: { env: APP_API_TOKEN, prefix: "Bearer " }
      X-Client: approk                           # a plain value
    requests:                                    # the only requests an action can send
      health:
        method: GET
        path: /health
        read_only: true                          # also sent in dry runs
        expect: { status: [200], json: [{ path: status, equals: ok }] }
      maintenance-on:
        method: PUT
        path: /settings/maintenance
        json: { enabled: true, reason: "${reason}" }
        expect: { status: [200, 204] }
      unlock:
        method: POST
        path: /servers/${server}/unlock
        query: { minutes: "${minutes}" }
        headers: { X-Request-Source: approk }
        expect:
          status: [200]
          json:
            - { path: ok, equals: true }
            - { path: $.server.name, equals: "${server}" }
            - { path: grant.id, exists: true }
```

| Field | Meaning |
|---|---|
| `base_url` | Origin and optional path prefix of every request. `http://` or `https://`; no credentials, query, fragment or placeholders. |
| `connect_timeout` | Time limit for the TCP connection and the TLS handshake (default 10s). The part timeout bounds the whole request. |
| `max_response_bytes` | approk reads at most this much of a response body (default 64 KiB, maximum 1 MiB). |
| `follow_redirects` | Off by default: a redirect is the response, and its status (3xx) usually fails the expectation. On: approk follows up to 5 redirects to the origin of `base_url`, never from https to http. |
| `redirect_hosts` | With `follow_redirects`, further `host:port` targets that redirects may go to. approk sends neither the configured headers nor the TLS client certificate there. Any other redirect fails the part. |
| `tls` | A CA for the server certificate and an optional client certificate and key. The client certificate is only presented to the `base_url` host, never to a redirect target. Certificates are always verified; there is no option to turn that off. |
| `headers` | Headers for every request of the alias. |
| `requests` | Named requests. A part can only send these. |

### Requests

| Field | Meaning |
|---|---|
| `method` | `GET`, `HEAD`, `POST`, `PUT`, `PATCH` or `DELETE` |
| `path` | Path below `base_url`, starting with `/`. Placeholders fill whole or partial path segments. |
| `query` | Query parameters; values may contain placeholders, keys are fixed. |
| `headers` | Headers for this request only; they replace alias headers with the same name. |
| `json` | A JSON body. Placeholders work in strings (keys and values). |
| `form` | A form body (`application/x-www-form-urlencoded`); values may contain placeholders. |
| `read_only` | Only for `GET` and `HEAD` that change nothing: such a request is also sent in a dry run. |
| `expect.status` | Accepted status codes. Empty means any 2xx. |
| `expect.json` | Checks on the JSON response, each with `path` and either `equals` (a value; strings may contain placeholders) or `exists: true`. |

`json` and `form` exclude each other, and `GET` and `HEAD` have no body.
approk sets `Content-Type` for `json` and `form`, and `User-Agent: approk`.
The headers `Host`, `Content-Length`, `Transfer-Encoding`, `Connection`,
`Upgrade`, `TE`, `Trailer`, `Expect`, `Keep-Alive` and the proxy headers
cannot be configured.

A JSON path is `$` for the whole document, or keys separated by dots, with
an optional `$.` in front: `ok`, `$.server.name`, `items.0.id` (a number
indexes an array). Keys that contain a dot cannot be addressed. `equals`
compares JSON values: `1` and `1.0` are equal, `"1"` and `1` are not. A
`null` cannot be compared; check with `exists` instead.

### Placeholders

`${name}` is the value of the action parameter `name` (as the action passes
it to scripts in `APPROK_PARAM_<NAME>`). approk inserts values as data:

- **Path:** the value is one path segment, percent-encoded. Values that are
  empty, `.` or `..`, or contain `/` or `\` are refused (also in escaped
  form, because servers decode `%2F` differently), so a parameter cannot
  leave the configured path.
- **Query and form:** the value is percent-encoded; it cannot add keys.
- **JSON:** the value is inserted as a JSON string, never as raw JSON.
- **Headers** cannot contain placeholders.

A request that uses a parameter the action does not set fails before it is
sent. Restrict parameters with `pattern`, `values` or a type, as for every
action; the approval view shows the values.

### Secrets

Header values are either plain (`value`, or a plain string) or secret:

```yaml
headers:
  Authorization: { env: APP_API_TOKEN, prefix: "Bearer " }   # from approk's environment
  X-Api-Key: { file: /run/secrets/app_key }                  # from a file; trailing newlines are dropped
```

Secrets are read at startup; a missing variable or file stops the
start with a message that names the source, never a value. A secret from a
file is read again when the file changes (modification time or size), so
rotating a token needs no restart (a file modified within the last two
seconds is read at every use, so a second change in the same clock tick is not
missed). If the file is gone or empty at that
point, the request fails (naming the file) instead of using the old value.
A secret from the environment stays what it was at startup. The approval
view, plans, logs and error messages name only the source
(`<secret from env APP_API_TOKEN>`). If a response repeats a secret header
value, the run log shows `[secret]` instead; earlier values of a rotated
file stay masked, and so does the bare secret without its prefix. Changing where a secret comes
from closes open approvals as `stale`; rotating the value itself does not.

Keep secrets out of paths, queries and bodies: those are shown in the
approval view. Use a secret action parameter only if the value has to be in
the body; approk masks secret parameters in the run log, but the receiving
service may log them.

## The `http` language

A part on an http executor uses `language: http`. Its `code`, `precheck`,
`test`, `revert` and `backup` are lists of `call <request>` lines, one per
line. Blank lines and lines starting with `#` are ignored.

| Line | Does | Exit code |
|---|---|---|
| `call <request>` | sends the request and checks the expectation | 0 when the response matches, 1 when it does not |

The calls run in order and stop at the first one that does not exit with 0.
A failed connection, a TLS error, a refused redirect or a missing parameter
fails the part with an error. The run log shows the method and URL, the
status line and the result of every JSON check, but no response body; a
mismatching value is repeated up to 200 characters.

Validation refuses a part when a line names a request that is not
configured or is not `call <request>`. Http parts cannot have `inputs` or
`outputs`.

```yaml
parts:
  - id: maintenance-on
    title: Turn on the maintenance mode
    purpose: Stop users from changing data while the app is maintained
    category: reversible
    executor: app-api
    language: http
    targets: ["app:maintenance"]
    timeout: 30s
    precheck: |
      call maintenance-status        # exit 0: already on, the part is skipped
    code: |
      call maintenance-on
    test:
      run: |
        call maintenance-status
      retries: 3
      interval: 2s
      timeout: 20s
    revert:
      run: |
        call maintenance-off
      test:
        run: |
          call maintenance-off-status
```

A complete action is in
[`examples/templates/enable-maintenance.yaml`](../examples/templates/enable-maintenance.yaml),
and the matching executor in [`examples/config.yaml`](../examples/config.yaml).

## Approval view

Every script of an http part shows, above the code, what it will send, with
the placeholders as configured, for example:

1. send PUT https://app.internal:8443/api/settings/maintenance with JSON body {"enabled":true,"reason":"${reason}"}, headers Authorization: &lt;secret from env APP_API_TOKEN&gt;, X-Client: "approk"; expect status 200 or 204

The parameter values are shown with the action. The sandbox line of the
part names `base_url` and a short hash of the alias configuration.

## Dry run

Only a part with `dry_run: true` takes part in a dry run. In a dry run, only
requests with `read_only: true` are sent (and checked).
Every other request is built, so missing or refused parameters still fail,
and the log says what would be sent.

## Timeouts and cancellation

The timeout of a script bounds all of its requests together, including the
connection. When it expires or the run is cancelled, approk stops waiting
and the part ends as timed out or cancelled. The server may still process a
request it already received; design the API calls to be idempotent where
you can.

## Approval binding

The alias configuration that changes what a request does (`base_url`,
whether TLS is on, `follow_redirects`, `redirect_hosts`,
`max_response_bytes`, the headers with their values or secret sources, and
all requests) is part of the binding hash of every part on the alias.
Changing it closes open approvals as `stale`, and a run that is under way
halts before its next part. Secret values, certificate files and
`connect_timeout` do not count.

## Network and SSRF

- Requests go only to the origin of `base_url`, below its path. Nothing in
  an action can change the host, port, scheme or method.
- Redirects are not followed unless `follow_redirects` is on, and then only
  to the same origin or `redirect_hosts`.
- approk does not use `HTTP_PROXY`, `HTTPS_PROXY` or `NO_PROXY` for these
  requests.
- Response headers are limited to 64 KiB and bodies to
  `max_response_bytes`.
- `approk doctor` and the start-up log warn when `base_url` is `http://`:
  the requests, the parameter values and the secret headers then cross the
  network unencrypted. Such targets stay allowed, because a service on an
  internal network is a normal setup.

## Not in this version

- Templates in headers, raw (non-JSON, non-form) bodies and URLs chosen by
  an action.
- Passing values from a response to later parts (`outputs`).
- Live status needs its own `probes` (see [Live status](live-status.md)); a
  part cannot be shown as status.
