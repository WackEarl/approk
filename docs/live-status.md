# Live status

Fixed actions can show the current state of their target next to them: on
the action list and at the top of the action page. A container shows
whether it is running or healthy, an HTTP service whether its status
request answers as expected, an MCP tool whether its status call returns
the expected result.

The status comes from **probes**. A probe is a read-only check that the
operator defines in the configuration of a `docker`, `http` or `mcp` executor. An
action lists the probes it shows. Nothing about a probe needs an approval,
and nothing in it can change a target.

## Configuration

Probes belong to an executor alias, because only the operator decides what
the server may ask a target:

```yaml
executors:
  web-docker:
    type: docker
    endpoint: "tcp://docker-proxy:2375"
    containers: { web: [status, restart] }
    probes:
      web-healthy:
        title: Web container      # label next to the action (default: the probe name)
        code: healthy web         # one or more lines of the executor's language
        timeout: 5s               # one run; default 5s, at most 30s
        cache: 15s                # reuse a result this long; default 15s, 5s to 1h
  app-api:
    type: http
    base_url: "https://app.internal:8443/api"
    requests:
      health:
        method: GET
        path: /health
        read_only: true
        expect: { status: [200], json: [{ path: status, equals: ok }] }
    probes:
      health: { title: App API, code: call health }
```

An action in a YAML file lists the probes it shows as `alias/probe`:

```yaml
id: restart-web
title: Check the web server configuration and restart it
status: [web-docker/web-healthy]
parts: [...]
```

Up to 6 probes per action. A probe can be shown by any number of actions;
it runs once for all of them.

### What a probe may contain

Only checks that change nothing. approk refuses the configuration at start
when a probe contains anything else, and checks again before every run:

| Executor | Allowed in `code` |
|---|---|
| `docker` | `status <container>` (ok whenever the container exists, the detail shows its state), `running <container>`, `healthy <container>`, for containers that the alias allows `status` on |
| `http` | `call <request>` for requests with `read_only: true` (GET or HEAD) that use no `${…}` parameters, because a probe has none |
| `mcp` | `call <name>` for tool calls with `read_only: true` that use no `${…}` parameters |

Other executors (`script`, `ssh`) have no probes. Actions that a client
submits (saved actions and ad-hoc runs) cannot have `status`; it is only
read from YAML files in the actions directory. `status` is not part of the
action version or the code hash: changing it never makes an approval stale.

## What the pages show

Each probe appears with its label and one of four states, always in words:

| State | Meaning |
|---|---|
| `ok` | every check passed |
| `not ok` (`failed` in the JSON) | the probe ran and a check said no, for example a container that is not running |
| `unknown` | the probe could not tell: the target did not answer, the time limit passed, a TLS or configuration error. The reason is shown next to it. |
| `checking…` | no result yet |

The action page also shows the detail line (for example `ok: container web is
running (image nginx:1, health healthy)`), the time of the check, and a
**Check again** button. The pages are rendered with the last known result
and never wait for a target. A small script then asks once per executor
alias (not once per probe) and repeats the check every 30 seconds while the
page is visible. Without JavaScript the
last known result stays (or `checking…` if there is none).

The status is for people who are signed in. `GET /probes/<alias>/<probe>`
returns it as JSON (`key`, `title`, `state`, `detail`, `checked_at`,
`cached`) for the probes that actions list (never cached by browsers); it takes no parameters except
`refresh=1`.

`GET /probes/<alias>` returns all listed probes of one executor alias in a
single response: `{"alias": "...", "probes": [...]}`, each entry like the
single answer, sorted by key. The probes run side by side, share the cache
and the limits below with the single endpoint, and a probe that cannot be
run is an `unknown` entry instead of an error for the whole answer. An
alias without a listed probe is `404`. The pages use this endpoint; one slow
probe of an alias delays the answer for that alias, not for other aliases.

## Load on the targets

- A result is reused for the `cache` time of the probe (default 15 s), no
  matter how many people or pages ask.
- `refresh=1` (the button) may only replace a result that is older than
  5 s.
- One run per probe at a time: callers that arrive during a run wait for it
  and share its result.
- At most 4 probes run at once.
- Every run has its own time limit (`timeout`), and probes stop when approk
  shuts down.
- A failed probe is cached like a successful one, so a target that is down
  is not asked more often than a healthy one.

## What a probe never does

- It needs no approval, and it cannot change anything: only the checks
  above are accepted.
- The viewer chooses nothing: probe, code and target come from the
  configuration.
- It shows no secrets. The detail is what the executor logs for a check;
  secret header values of the `http` and `mcp` executors never appear in it (a value
  that a server echoes is shown as `[secret]`). Control characters are
  removed and the text is cut at 300 characters.
- It does not appear in runs, the archive or the audit log.

When a probe fails, the page shows `unknown` and the reason. A probe that
panics or hangs is contained: the result is `unknown`, and everything else
keeps working.
