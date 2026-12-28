# mcp executor

The `mcp` executor calls tools on one MCP server (Streamable HTTP) that its
configuration defines, and checks the results. It does not run scripts:
parts on an mcp executor use the language `mcp`, a short list of
`call <name>` lines that name tool calls of the executor configuration.
Action parameters can only fill `${name}` placeholders in string values of
the arguments; they cannot pick another server, tool or argument.

approk is only a client here. It declares no client capabilities (no
sampling, roots or elicitation), so the server cannot ask approk anything
over this connection, and approvals never happen over MCP: a tool call is
one step of an action that a person has approved in approk.

Calls with `read_only: true` and no parameters can also serve as
[live status](live-status.md) next to fixed actions.

Typical uses are a fixed tool of an internal service that is easier to
reach over MCP than over its own API (pause a job, set a flag, rotate a
credential), with the test and revert of a part as further calls.

## Configuration

```yaml
executors:
  backup-mcp:
    type: mcp
    url: "https://backup.internal:8443/mcp"     # the Streamable HTTP endpoint
    connect_timeout: 10s
    max_response_bytes: 262144                   # default 256 KiB, at most 1 MiB
    tls:                                         # optional, https only
      ca_file: "/certs/backup-ca.pem"            # a private CA; the system roots otherwise
      cert_file: "/certs/client.pem"             # optional client certificate ...
      key_file: "/certs/client-key.pem"          # ... and key (both or neither)
    headers:                                     # sent with every request
      Authorization: { env: BACKUP_MCP_TOKEN, prefix: "Bearer " }
    calls:                                       # the only tool calls an action can make
      backup-status:
        tool: backup_status
        read_only: true                          # also called in dry runs and allowed in probes
        expect: { json: [{ path: paused, exists: true }] }
      pause-backups:
        tool: pause_backups
        arguments: { reason: "${reason}", hours: "${hours}" }
        expect: { text_contains: "paused" }
      resume-backups:
        tool: resume_backups
    probes:
      backups: { title: Backups, code: call backup-status }
```

| Field | Meaning |
|---|---|
| `url` | The MCP endpoint. `http://` or `https://`; no credentials, query, fragment or placeholders. approk sends every request to exactly this URL. |
| `connect_timeout` | Time limit for the TCP connection and the TLS handshake (default 10s). The part timeout bounds the whole script. |
| `max_response_bytes` | Limit for each HTTP response, including the answer to `initialize` and every page of the tool list (default 256 KiB, maximum 1 MiB). A larger response fails the part; it is never cut short. |
| `tls` | A CA for the server certificate and an optional client certificate and key. Certificates are always verified; there is no option to turn that off. |
| `headers` | Headers for every request, for example the token of the MCP server. |
| `calls` | Named tool calls. A part can only make these. |
| `probes` | Read-only checks for [live status](live-status.md). |

### Calls

| Field | Meaning |
|---|---|
| `tool` | The tool name on the server (1 to 128 of `A-Z`, `a-z`, `0-9`, `_`, `-`, `.`). |
| `arguments` | A map of argument names to values. Values can be any YAML (strings, numbers, lists, maps); placeholders work in string values only, never in names. |
| `read_only` | The call changes nothing: it is also made in a dry run and may be used by probes. approk enforces what the protocol allows: the call is **refused** (nothing called, in a request check, a dry run, a probe and a run) unless the server itself marks the tool read-only with the `readOnlyHint` annotation; a tool without the annotation, or with `readOnlyHint: false`, is refused. The hint is the server's own statement, and approk cannot prove it is true, so only point `read_only` at a server you trust to describe its tools honestly. |
| `expect.json` | Checks on the result, each with `path` and either `equals` (a value; strings may contain placeholders) or `exists: true`. They look at the structured result (`structuredContent`), or, when the tool returns none, at its text parsed as one JSON document. |
| `expect.text_contains` | A text that the text content of the result must contain. |

A result that the tool marks as an error (`isError`) always fails the call.
JSON paths work as for the [http executor](http-executor.md#requests): `$`,
or keys separated by dots, with numbers indexing arrays. Numbers are
compared by value: `5` equals `5.0`, and integers are compared exactly, also
above 2^53. A text result must be one JSON document with nothing but white
space after it.

approk sets `Content-Type`, `Accept`, `Mcp-Session-Id`,
`Mcp-Protocol-Version` and `User-Agent: approk`; these and the headers that
the [http executor](http-executor.md#requests) refuses cannot be configured.

### Placeholders

`${name}` is the value of the action parameter `name` (as the action passes
it to scripts in `APPROK_PARAM_<NAME>`). approk inserts values as data:

- A value is inserted as a JSON string, never as raw JSON, so it cannot add
  arguments or change their structure.
- Exception for typed arguments: when a placeholder is the whole string
  (`"${hours}"`) and the tool's input schema asks for an `integer`,
  `number` or `boolean` there (and not also a `string`), a value that is
  exactly such a literal (`2`, `2.5`, `true`) is inserted with that type.
  Anything else stays a string and fails the schema check.
- The number that is sent is the number that was shown. Integers are sent
  with all their digits, also above 2^53 and in the fixed `arguments` of the
  configuration. For a `number`, a value that a 64-bit float would change
  (`9007199254740993.0`, `0.1234567890123456789`) stays a string and fails
  the schema check.
- Argument names, the tool and the URL cannot contain placeholders.

A call that uses a parameter the action does not set fails before anything
is called. Restrict parameters with `pattern`, `values` or a type, as for
every action; the approval view shows the values.

### Tool schema check

approk checks every call against the server's tool list:

- **When a run is requested**, approk lists the tools and checks that each
  tool of the action exists and that its arguments, filled with the
  request's parameters, match the tool's input schema (JSON Schema). A
  mismatch refuses the request with an error that names the call, the tool
  and the problem; nothing is called. A call configured `read_only` whose
  tool is not marked read-only by the server is refused the same way. This
  check is advisory (the next one runs before the script), so it is short:
  it stops after 4 seconds. If the server cannot be reached or does not
  answer in time, the request goes on with a warning (`tool schemas not
  checked`), and for the next 30 seconds further requests skip the check and
  carry the same warning without waiting. A request is held up by a server
  that is down once, for at most 4 seconds.
- **Before a script runs**, approk lists the tools again and checks all calls
  of the script before it makes the first one. A tool that is gone or a
  schema that changed fails the part with `nothing called`, and so does a
  `read_only` call on a tool that is not marked read-only.

Numbers in the schema itself (`enum`, `const`, `minimum`, `maximum`) are
read as 64-bit floats. If one of them is an integer above 2^53, the check can
refuse the exact value. Nothing is sent then.

A tool without an input schema, or with references to other documents
(remote `$ref`) in it, cannot be checked and fails the call. Error messages can quote parameter values;
secret parameters are masked (`***`) in them, in the part message and in
the log.

### Secrets

Header values are either plain (`value`, or a plain string) or secret, read
from approk's environment (`env`) or a file (`file`), optionally after a
`prefix`, exactly as for the [http executor](http-executor.md#secrets).
Secrets are read at startup, and a file is read again when it changes (see
the http executor); they are only named by their source in the
approval view, plans, logs and errors (`<secret from env BACKUP_MCP_TOKEN>`).
If a result repeats a secret header value, the run log shows `[secret]`
instead. Changing where a secret comes from closes open approvals as
`stale`; rotating the value itself does not.

The MCP server sees the arguments, including secret action parameters, and
may log them.

## The `mcp` language

A part on an mcp executor uses `language: mcp`. Its `code`, `precheck`,
`test`, `revert` and `backup` are lists of `call <name>` lines, one per
line. Blank lines and lines starting with `#` are ignored.

| Line | Does | Exit code |
|---|---|---|
| `call <name>` | calls the configured tool with the configured arguments and checks the expectation | 0 when the result matches, 1 when it does not (or the tool reports an error) |

Each script opens one MCP session, lists the tools, checks every call,
makes the calls in order and stops at the first one that does not exit with
0. A failed connection, a TLS error, a refused redirect, a JSON-RPC error, a
response over `max_response_bytes`, a missing parameter or a schema
mismatch fails the part with an error. The run log shows each tool call,
the text content of the result, the structured result and the result of
every check; other content types are only named.

Validation refuses a part when a line names a call that is not configured
or is not `call <name>`, and when a call uses a parameter that the action
does not define. Mcp parts cannot have `inputs` or `outputs`.

```yaml
parts:
  - id: pause
    title: Pause the backups
    purpose: Keep backups from running while the storage is maintained
    category: reversible
    executor: backup-mcp
    language: mcp
    targets: ["backup:schedule"]
    timeout: 30s
    precheck: |
      call backups-paused            # exit 0: already paused, the part is skipped
    code: |
      call pause-backups
    test:
      run: |
        call backups-paused
      retries: 3
      interval: 2s
      timeout: 20s
    revert:
      run: |
        call resume-backups
      test:
        run: |
          call backups-running
```

A complete action is in
[`examples/templates/pause-backups.yaml`](../examples/templates/pause-backups.yaml),
and the matching executor in [`examples/config.yaml`](../examples/config.yaml).

## Approval view

Every script of an mcp part shows, above the code, which tool it will call,
with the arguments as configured, for example:

1. call tool pause_backups on https://backup.internal:8443/mcp with arguments {"hours":"${hours}","reason":"${reason}"}, headers Authorization: &lt;secret from env BACKUP_MCP_TOKEN&gt;; expect no tool error, text contains "paused"

The parameter values are shown with the action. The sandbox line of the
part names the server URL and a short hash of the alias configuration.

## Dry run

Only a part with `dry_run: true` takes part in a dry run. In a dry run,
approk connects, lists the tools and checks every call
against its schema, but only calls with `read_only: true` are made (and
checked). The log says which other tools would be called.

## Timeouts and cancellation

The timeout of a script bounds the whole session: connecting, listing the
tools and all calls. When it expires or the run is cancelled, approk stops
waiting, ends the session in the background and the part ends as timed out
or cancelled. The server may still finish a call it already received;
prefer idempotent tools.

## Approval binding

The alias configuration that changes what a call does (`url`, whether TLS is
on, `max_response_bytes`, the headers with their values or secret sources,
and all calls) is part of the binding hash of every part on the alias.
Changing it closes open approvals as `stale`, and a run that is under way
halts before its next part. Secret values, certificate files and
`connect_timeout` do not count. A change on the server (a tool or schema)
is caught by the check before each script.

## Network

- Requests go only to `url` (same scheme, host, port and path). Nothing in
  an action can change it.
- Redirects are refused; configure the final endpoint.
- approk does not use `HTTP_PROXY`, `HTTPS_PROXY` or `NO_PROXY` for these
  requests, does not open the optional standalone event stream, and does
  not reconnect a broken stream.
- Response headers are limited to 64 KiB and each response to
  `max_response_bytes`.
- `approk doctor` and the start-up log warn when `url` is `http://`: the
  calls, the parameter values and the secret headers then cross the network
  unencrypted.

## Not in this version

- OAuth sign-in to the MCP server (use a token header), the stdio and SSE
  transports, resources and prompts.
- Passing values from a result to later parts (`outputs`).
- Anything that would let an MCP server ask for or give approvals.
