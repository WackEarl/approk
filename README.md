<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/banner-dark.svg">
    <img src="assets/banner.svg" alt="approk" width="800">
  </picture>
</p>

<h3 align="center">Bots request actions. A human approves before risky ones run.</h3>

<p align="center">
  A self-hosted action service for bots and scripts, with human approval in a mobile-first web UI.<br>
  Written in Go, shipped as a single static binary and a small container image.
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#mcp">MCP</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="#security-model">Security</a> ·
  <a href="#roadmap">Roadmap</a>
</p>

<p align="center">
  <a href="https://github.com/WackEarl/approk/actions/workflows/ci.yml"><img src="https://github.com/WackEarl/approk/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="https://github.com/WackEarl/approk/releases"><img src="https://img.shields.io/github/v/release/WackEarl/approk?include_prereleases" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/WackEarl/approk" alt="License: MIT"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/WackEarl/approk" alt="Go version"></a>
  <img src="https://img.shields.io/badge/MCP-Streamable%20HTTP-6f42c1" alt="MCP over Streamable HTTP">
  <a href="https://github.com/WackEarl/approk/actions/workflows/ci.yml"><img src="https://raw.githubusercontent.com/WackEarl/approk/badges/coverage.svg" alt="Test coverage"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/WackEarl/approk"><img src="https://api.scorecard.dev/projects/github.com/WackEarl/approk/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://github.com/WackEarl/approk/pkgs/container/approk"><img src="https://img.shields.io/badge/ghcr.io-wackearl%2Fapprok-2496ED?logo=docker&logoColor=white" alt="Container image on ghcr.io"></a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/approval-view-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/approval-view.png">
    <img src="docs/assets/approval-view.png" alt="approk approval view: a summary at the top shows the overall risk, who requested the run, why and the deadline; each part is a card coloured by category (safe, reversible, irreversible) with its complete code and a line about the sandbox; Approve and Deny sit in a bar at the bottom; the theme switch is in the header" width="900">
  </picture>
</p>

<p align="center">
  <img src="docs/assets/demo.gif" alt="Animated demo: a bot requests a run of the action deploy-status-page through the API and it appears in the empty inbox; an approver opens it, reviews the complete code of both parts and approves; the run executes and its log appears live on the run page until the run succeeds" width="900">
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/runs-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/runs.png">
    <img src="docs/assets/runs.png" alt="approk runs page: a filter by state and action id above the list of runs, each with its title, action id, time and state (succeeded, pending_approval or denied)" width="900">
  </picture>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/action-set-log-level-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/action-set-log-level.png">
    <img src="docs/assets/action-set-log-level.png" alt="approk action page: the action Set the log level of a service with its overall risk, a form with the parameter log_level, a reason and a ticket and a Request run button; below it the reversible part with its code, test, revert and revert test" width="900">
  </picture>
</p>

## 💡 Why approk?

Giving an automated client the keys to your servers is convenient and risky.
approk sits in between: clients **request** actions over MCP or REST, and a
person **reviews the complete code** on a phone or desktop and approves or
denies it. The approval is bound to exactly the code and parameters that were
submitted, so nothing can be swapped in afterwards.

- **One small service** instead of a workflow platform: no branches, no loops, no replacement for configuration management.
- **Fixed actions** you define in YAML, **saved actions** that clients submit for a one-time storage review, and one-time **ad-hoc scripts**.
- **Built-in accounts** with optional TOTP, and per-client API tokens with their own permissions. No dependency on an external authentication proxy.
- **Sandboxed local scripts:** scripts of the `script` executor can run as a separate unprivileged user and under Landlock, which limits what they can read and write, for example approk's database, keys or archive.
- **Works with [MCPortal](https://github.com/WackEarl/MCPortal)**, an MCP hub that can use approk to approve unlocks of locked MCP servers. approk works just as well on its own.

## 🔁 How it works

```mermaid
flowchart TD
    B["Bot or script submits an action over MCP or REST"] --> A["approk validates it and queues the approval"]
    A --> H{"Human reviews the full code"}
    H -- "approve" --> E["Executor runs the parts and their tests"]
    H -- "deny" --> D["Denied"]
    E -- "part failed" --> R["Revert, or halted"]
    E -- "all parts ok" --> C["Signed callback to the client"]
    D --> C
    R --> C
```

1. A client submits a fixed or saved action with parameters, or an ad-hoc script.
2. approk validates the request, lints the code and puts it in the approval inbox.
3. A person sees every part with its code, test, revert and backup, then approves or denies.
4. The executor runs the parts in order, each with its own test. If a part fails, approk reverts backwards until it reaches an irreversible part.
5. The client learns the outcome by polling, through the live log, or through a signed callback.

## ✨ Features

<table>
<tr>
<td width="50%" valign="top">

**✅ Human approval**
- One approval per run, with a deny button and a reason
- Complete, never shortened code preview
- Bound to the submitted code (`code_hash`) and the decision (`binding_hash`)
- Second confirmation for `irreversible` parts

</td>
<td width="50%" valign="top">

**🧩 Actions in parts**
- A few short parts per action (limit configurable with `limits.parts.max_count`)
- Categories `safe`, `reversible`, `irreversible`
- Test, revert and backup per part
- Code in bash, sh or Python, allowlisted container operations for the `docker` executor, configured requests for the `http` executor, or configured tool calls for the `mcp` executor

</td>
</tr>
<tr>
<td valign="top">

**📚 Three kinds of actions**
- Fixed actions from YAML files, reloaded automatically
- Saved actions submitted by clients and stored after a storage review, with versions
- Ad-hoc scripts for one-time jobs, always approved

</td>
<td valign="top">

**🔌 MCP and REST**
- MCP server over Streamable HTTP with client-token authentication
- One typed tool per fixed or saved action (`action_<id>`)
- REST API under `/api/v1`, described as OpenAPI 3.1 in [`api/openapi.yaml`](api/openapi.yaml) (also served at `/api/v1/openapi.yaml`)
- Clients (tokens) and MCP can never approve; approving needs a signed-in user with the role `approver` or `admin`
- A client can cancel its own run (`POST /api/v1/runs/{id}/cancel`, permission `cancel`, see [REST API](docs/api.md#cancelling-a-run-from-a-client))

</td>
</tr>
<tr>
<td valign="top">

**📡 Live log and callbacks**
- Live run log as Server-Sent Events, also shown on the run page
- Signed webhook callbacks per client (`t=…,v1=HMAC-SHA256`)
- Optional per client: an [event filter](docs/callbacks.md#event-filter), a [bearer token](docs/callbacks.md#bearer-token) and a [log excerpt](docs/callbacks.md#log-excerpt) (`log_tail`, `log_lines`)
- Retries with exponential backoff, no redirects, SSRF guard

</td>
<td valign="top">

**🛡️ Safety rails**
- Dry runs as a separate mode
- Locks per target, timeouts, retries, rate limits and cooldowns
- A request can ask for a shorter approval time (`approval_ttl`, see [REST API](docs/api.md#shorter-approval-time-per-request))
- A succeeded run can be reverted later with its own approval (see [REST API](docs/api.md#request-the-revert-of-a-finished-run))
- Linting with shellcheck (warnings only)
- Configurable path warnings in the approval view

</td>
</tr>
<tr>
<td valign="top">

**👤 Accounts and clients**
- Local users with roles `admin`, `approver`, `viewer`
- Optional TOTP with single-use recovery codes
- Per-client API tokens, stored hashed and revocable
- Sign-in throttle per user name and client address
- Users can be disabled and deleted; password reset only on the command line

</td>
<td valign="top">

**📄 Documents, audit and archive**
- Read-only document view for Markdown, text and images, with sanitized rendering
- Searchable audit log
- Per-run archive with code and logs
- Mobile-first web UI, installable as a PWA (offline page, update prompt)
- Decisions: a client asks a person a question with a few options; the person answers with one tap on a big button on `/decisions/<id>`, or, where the client allows it, picks several options or rejects them all and writes what should happen instead (see [REST API](docs/api.md#decisions))

</td>
</tr>
</table>

<a id="quick-start"></a>

## 🚀 Quick start

### From source

```sh
git clone https://github.com/WackEarl/approk.git
cd approk
go build -o approk ./cmd/approk
```

Create a minimal `config.yaml` that runs parts locally inside the approk process:

```yaml
server:
  listen: ":8080"
  base_url: "http://localhost:8080"   # your https:// URL behind a reverse proxy
paths:
  data: ./data
  actions: ./actions
  archive: ./archive
executors:
  local:
    type: script
    allow_adhoc: true
```

`server.base_url` is the address in every approval and run link that approk hands to clients and sends in callbacks. Set it to the address that approvers open; while it points at `localhost`, `127.0.0.1` or `::1`, those links only open on the approk host, and `approk validate`, `approk doctor` and `approk serve` warn about it.

Add a first fixed action, `actions/hello.yaml`:

```yaml
id: hello
title: Say hello
approval: required
parts:
  - id: greet
    title: Print a greeting
    purpose: Greet the user
    category: safe
    executor: local
    language: bash
    code: |
      # --- Greet ---
      echo "Hello from approk"
```

Start the service and create an admin and a client:

```sh
./approk validate                                   # check config and action files
printf '%s' 'a long password' > bootstrap.password
APPROK_BOOTSTRAP_USER=admin APPROK_BOOTSTRAP_PASSWORD_FILE=bootstrap.password ./approk serve
./approk client add demo-bot --actions hello        # in a second terminal; prints the client token once
```

Request the action as the client:

```sh
curl -s -X POST http://localhost:8080/api/v1/actions/hello/runs \
  -H "Authorization: Bearer <client-token>" \
  -H "Content-Type: application/json" \
  -d '{"reason": "first test"}'
# {"run_id": "...", "state": "pending_approval", "approval_url": "http://localhost:8080/approvals/...", "warnings": []}
```

Open the `approval_url` in your browser, sign in as `admin` with the bootstrap password from above, review the code and approve it. The run then finishes with the log `Hello from approk`.

For remote targets, see the [ssh executor](docs/ssh-executor.md). To start, stop or restart containers and run fixed commands in them, use the [docker executor](docs/docker-executor.md) behind a Docker socket proxy. For fixed calls to an HTTP API with checks on the response, use the [http executor](docs/http-executor.md); for fixed tool calls on an MCP server, the [mcp executor](docs/mcp-executor.md). A larger action with parameters, tests and revert is in [`examples/templates/set-log-level.yaml`](examples/templates/set-log-level.yaml), and all options are in [`examples/config.yaml`](examples/config.yaml).

### Container

Container images for `linux/amd64` and `linux/arm64` are published to the GitHub Container Registry for every version tag. Final releases get the tags `1.2.3`, `1.2`, `1` and `latest`; pre-releases only their own tag, so pick the tag you want from the [releases](https://github.com/WackEarl/approk/releases):

```sh
docker pull ghcr.io/wackearl/approk:<VERSION>   # a tag from the releases page, without the leading "v"
```

Images, binaries and checksums are signed (keyless, with Sigstore) and come with an SBOM and a build provenance attestation (the release asset `provenance.intoto.jsonl` and the image attestations); [docs/releasing.md](docs/releasing.md) shows how to verify them.

You can also build the image from the repository:

```sh
docker build -t approk .
```

**The image runs approk as the non-root user `65532:65532`.** Everything approk reads must therefore be readable by that user, and the directories it writes to must belong to it. The named volumes below get the right owner from the image. Secret files are the usual trap: with a `umask` of `077` or mode `0600` they belong to you and the container cannot read them. Create the configuration and the secret key, and put the first admin password in a file that user `65532` can read:

```sh
mkdir -p config actions
cp examples/config.container.yaml config/config.yaml  # adjust the URL and executors
(umask 077
 openssl rand -hex 32 > config/secret.key
 printf '%s' 'a long password' > config/bootstrap.password)
sudo chown -R 65532:65532 config   # hand the files to the user approk runs as
```

Without `sudo`, `chmod 0755 config && chmod 0644 config/*` makes them readable by every user of the host, which is only acceptable on a machine that you alone use. Bind-mounted data, archive and work directories (instead of the named volumes below) need `chown -R 65532:65532` as well.

Then start it with Compose (a ready-to-use setup with an example action is in [`examples/quickstart`](examples/quickstart/README.md)). An **empty actions directory** gets a few example actions at start, such as a check of the free disk space and, with a docker executor, `approk doctor`, a database backup and a restart that loads a changed configuration (the ones that load with your configuration, see [Example actions](docs/deployment.md#example-actions); `actions.install_examples: false` switches it off). That needs a directory approk can write to, so the `:ro` of the example below keeps them out:

```yaml
# compose.yaml
services:
  approk:
    build: .
    ports:
      - "127.0.0.1:8080:8080"   # a reverse proxy with HTTPS goes in front
    volumes:
      - ./config:/config:ro      # config.yaml, secret.key, bootstrap.password
      - ./actions:/actions:ro    # fixed actions (*.yaml); without :ro, and owned by 65532, an empty folder gets the example actions
      - approk-data:/data        # SQLite database
      - approk-archive:/archive  # per-run code and logs
      - approk-work:/work        # work directories of the scripts (work_dir: /work)
      # - ./keys:/keys:ro        # key and known_hosts for an ssh executor
    environment:
      APPROK_SECRET_KEY_FILE: /config/secret.key
      APPROK_BOOTSTRAP_USER: admin
      APPROK_BOOTSTRAP_PASSWORD_FILE: /config/bootstrap.password
    # A non-root process needs no capabilities.
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true

volumes:
  approk-data:
  approk-archive:
  approk-work:
```

Scripts of the `script` executor then run as the same user `65532`, kept away from approk's files by Landlock. To run them as the separate unprivileged user `approk-run` (`10001:10001`), start the container as root (`user: "0:0"`, with `cap_add: [CHOWN, DAC_OVERRIDE, FOWNER, SETUID, SETGID, KILL]`): only root can switch the user of a script. A script executor with `sandbox: none` needs that separate user or `sandbox.allow_unconfined: true`, otherwise its script parts are refused (`approk validate` and `approk doctor` say so).

**Upgrading a container that ran as root:** the data directories belong to root and approk refuses to start (before it creates anything). Either `chown -R 65532:65532` the data, archive and work directories, or keep running the container as root with `--user 0:0`. Details: [Deployment, Data directory owner](docs/deployment.md#data-directory-owner).

For the `docker` executor, add a Docker socket proxy on an internal network and point the executor at it; never mount `/var/run/docker.sock` into approk. The [docker executor guide](docs/docker-executor.md) has a Compose example and the proxy permissions each operation needs.

**Handing out accounts without running commands in the container:** besides the first admin, the `provision` block of `config.yaml` creates more users and API clients at start from files (`password_file`, `token_file`). It only creates, never overwrites, never logs a value, and stops the start without creating anything when a file is bad:

```yaml
provision:
  users:
    tester: { role: approver, password_file: /run/secrets/approk-tester-password }
  clients:
    callback: { token_file: /run/secrets/approk-callback-token, read_all_runs: true }
```

Formats, restart behavior and checks (`approk validate`, `approk doctor`): [Deployment, Provisioning from files](docs/deployment.md#provisioning-from-files).

`APPROK_SECRET_KEY` encrypts secret parameter values, TOTP secrets and callback secrets at rest. Keep the key safe and stable: changing it makes stored secrets unreadable. More in [Deployment](docs/deployment.md).

For health checks, `GET /livez` answers 200 while the process runs, and `GET /readyz` answers 200 when startup has finished and the database responds (otherwise 503). Both need no sign-in and reveal no details. `/healthz` is a deprecated alias of `/livez`, and `/version` returns the version. For Prometheus, `GET /metrics` can be turned on with `APPROK_METRICS_TOKEN` (or `APPROK_METRICS_TOKEN_FILE`) or served on a separate address with `APPROK_METRICS_LISTEN`; it is off by default ([Deployment, Metrics](docs/deployment.md#metrics)).

### Command line

`approk help` (or `--help` on any command) prints the usage to standard output and exits with 0. The global option `-config <path>` (or `APPROK_CONFIG`) selects the configuration file.

| Command | What it does |
|---|---|
| `approk serve` | Runs the service. |
| `approk validate` | Checks the configuration, all action files and the saved actions in the database (read-only, on a copy) without starting anything. A misspelled key is reported with its line and a "did you mean" hint. |
| `approk user add <name> <role>` | Adds a user (`admin`, `approver` or `viewer`); the password is read from standard input. |
| `approk user reset-password <name>` | Sets a new password, read from standard input. |
| `approk user disable <name>`, `approk user enable <name>` | Disables a user (its sessions end) or enables it again. |
| `approk user delete <name>` | Deletes a user; its sessions end and its runs keep the name. The last admin cannot be deleted. |
| `approk user disable-totp <name>` | Removes the second factor of a user who lost the device and the recovery codes. |
| `approk client add <name> [flags]` | Adds an API client and prints its token once. Flags: `--actions`, `--submit-adhoc`, `--submit-action`, `--read-all-runs`, `--read-audit`, `--cancel`, `--request-revert`, `--share-document`, `--review`, `--ask-decision` (on by default, `--ask-decision=false` turns it off), `--read-all-decisions`. |
| `approk client set <name\|id> [flags]` | Changes the rights of a client that is not revoked, without a new token: only the flags you give change (`--ask-decision=false`, `--cancel`, ...); `--actions a,b` replaces the list, `--add-actions` and `--remove-actions` change single patterns. Prints the new rights, or `unchanged`. Audit `client_rights_changed` (actor `cli`). |
| `approk client list`, `approk client rotate <name\|id>`, `approk client revoke <name\|id>` | Lists clients, issues a new token (the old one stops working), revokes a client. |
| `approk client callback <name\|id> <url\|->` | Sets the callback URL of a client (prints a new signing secret once) or removes it with `-`. |
| `approk backup <file>` | Writes a consistent copy of the database. |
| `approk doctor` | Shows what the script sandbox enforces on this host; exits with 1 when script parts would be refused. |
| `approk version` | Prints the version. |

### Environment variables

| Variable | Purpose |
|---|---|
| `APPROK_CONFIG` | Path of the configuration file (default: `config.yaml`, `/config/config.yaml` in the image). |
| `APPROK_SECRET_KEY`, `APPROK_SECRET_KEY_FILE` | Key that encrypts secrets at rest. Prefer the file. |
| `APPROK_BOOTSTRAP_USER`, `APPROK_BOOTSTRAP_PASSWORD_FILE` | Create the first admin when the database has no users yet, with the password from the file. The removed plain variable `APPROK_BOOTSTRAP_PASSWORD` stops `serve`, `validate` and `doctor` with an error. |
| `APPROK_METRICS_TOKEN`, `APPROK_METRICS_TOKEN_FILE`, `APPROK_METRICS_LISTEN` | Turn on Prometheus [metrics](docs/deployment.md#metrics) at `/metrics` (Bearer token) and/or on a separate address; off by default. |
| `APPROK_LOG_LEVEL` | Log level: `debug`, `info` (default), `warn` or `error`. Any other value stops the command with an error. |
| `APPROK_LOG_FORMAT` | Log format: `text` (default) or `json`, one JSON object per line, for log collectors. Any other value stops the command with an error. |

Logs go to standard error. All variables are described in [Deployment](docs/deployment.md#environment-variables).

### Upgrading

Read the [CHANGELOG](CHANGELOG.md) for the versions in between, take a backup (`approk backup <file>`), pull the new image tag or replace the binary, and restart. Database migrations run at start and only go forward, so a downgrade means restoring the backup from before the upgrade. [Deployment, Upgrade](docs/deployment.md#upgrade) has the steps and [Stability](docs/stability.md) says what stays compatible.

<a id="mcp"></a>

## 🔌 MCP

approk is an MCP server over Streamable HTTP at `/mcp` (configurable with `server.mcp_path`). Clients authenticate with their API token. Example client configuration:

```json
{
  "mcpServers": {
    "approk": {
      "type": "http",
      "url": "https://approk.example.com/mcp",
      "headers": {
        "Authorization": "Bearer <client-token>"
      }
    }
  }
}
```

The tool list follows the client's permissions: `approk_list_actions`, one typed `action_<id>` tool per fixed or saved action, `approk_run_action`, `approk_submit_script`, `approk_submit_action`, `approk_get_run`, `approk_get_logs`, `approk_list_runs`, `approk_get_approval`, `approk_get_action_submission`, `approk_list_reviews`, `approk_get_review`, `approk_answer_review`, `approk_cancel_run`, `approk_search_audit`, `approk_share_document`, `approk_ask_decision`, `approk_cancel_decision`, `approk_get_decision` and `approk_list_decisions`. No MCP tool can approve or deny. See [MCP server](docs/mcp.md).

<a id="security-model"></a>

## 🛡️ Security model

- **Approval is the main control.** Ad-hoc code runs with the rights of the executor, so the person approving sees the complete code, the categories and the plan first.
- **Bound to the code.** approk executes only from the archived copy and checks the hash before every part.
- **Clients cannot approve.** Approving needs a signed-in user with the role `approver` or `admin` in the web UI.
- **No shell strings from parameters.** Parameters are validated by type and passed as environment variables.
- **Secrets stay protected.** Tokens are stored as hashes, passwords with argon2id, and TOTP and callback secrets are encrypted. Secrets are masked in logs.
- **Sandboxed local scripts.** Scripts of the `script` executor can run as a separate unprivileged user (`sandbox.run_as`) and, where the kernel supports it, under Landlock. The approval and run pages show the isolation of every part. Details: [Deployment, Hardening](docs/deployment.md#hardening).
- **No raw Docker socket.** The `docker` executor talks to a socket proxy and only touches allowlisted containers and configured commands; parameters cannot change either.
- **Read-only live status.** Probes only run checks that change nothing, are cached and rate limited, and show no secrets.
- **Fixed HTTP targets.** The `http` executor only sends configured requests to the origin of its `base_url`; parameters fill placeholders as data, redirects to other hosts are refused, certificates are verified and secret headers come from the environment or a file.
- **Fixed MCP tools, outbound only.** The `mcp` executor only calls configured tools on the one MCP server of its `url`, with the same network limits; parameters are data checked against the tool's input schema, and no approval ever happens over MCP.
- **Throttled sign-in.** Failed sign-ins lock a user name for 15 minutes after 5 attempts from the same client address; 50 attempts per user name from all addresses and 50 per address are the outer limits, so one address cannot lock the real user out. Behind a reverse proxy set `server.trusted_proxies` ([details](docs/deployment.md#reverse-proxy)).
- **No unconfined scripts by accident.** An executor with `sandbox: none` needs a separate script user (approk as root with `sandbox.run_as`) or `sandbox.allow_unconfined: true`; on a kernel without Landlock the same holds for every script part. Otherwise the part is refused, and `approk validate` and `approk doctor` warn.
- **Hardened web and SSH.** Secure session cookies, CSRF protection, a strict Content Security Policy and the sign-in throttle above; SSH host key checks and a forced-command wrapper on the target.
- **Safe documents.** Shared documents are sanitized and only visible to signed-in users.

Details: [docs/security.md](docs/security.md) (what approk protects against and what it does not) and [SPEC.md, section 16](SPEC.md#16-security). To report a vulnerability, see [SECURITY.md](SECURITY.md).

<a id="documentation"></a>

## 📚 Documentation

| Document | Contents |
|---|---|
| [SPEC.md](SPEC.md) | Full design: action model, life cycle, categories, approval, security |
| [Security model](docs/security.md) | What approk protects against, what it does not, what the sandbox does |
| [Deployment](docs/deployment.md) | Container, environment variables, reverse proxy, health checks, backup, restore, upgrade, retention |
| [Action reference](docs/actions.md) | The action YAML format: fields, parts, categories, parameters, files |
| [Quick start](examples/quickstart/README.md) | A working Compose setup with one example action |
| [ssh executor](docs/ssh-executor.md) | Target host setup and the forced-command wrapper |
| [docker executor](docs/docker-executor.md) | Socket proxy, permissions, allowlists and the `docker` operations |
| [Live status](docs/live-status.md) | Probes, states, caching and what a probe never does |
| [http executor](docs/http-executor.md) | Configured requests, placeholders, response checks, secrets and network limits |
| [mcp executor](docs/mcp-executor.md) | Configured tool calls on an MCP server, schema checks, result checks, secrets and network limits |
| [Push notifications](docs/push.md) | Web Push for approvers: setup, the VAPID key, iOS requirements, what is sent, delivery and privacy |
| [REST API](docs/api.md) | Endpoints, authentication, live log, documents, the OpenAPI description |
| [MCP server](docs/mcp.md) | Tools, permissions, `wait_seconds` |
| [Callbacks](docs/callbacks.md) | Events, signature format, verification, delivery rules |
| [Example actions](docs/deployment.md#example-actions) | The actions that approk installs into an empty actions directory ([`examples/actions`](examples/actions)), and the configuration for the ones that need a docker executor ([`examples/config.container-docker.yaml`](examples/config.container-docker.yaml)) |
| [Example action](examples/templates/set-log-level.yaml) | Fixed action with parameters, tests and revert |
| [CHANGELOG](CHANGELOG.md) | What changed in every version, with upgrade notes |
| [Releases](docs/releasing.md) | What a release contains and how to verify binaries and images |
| [Stability](docs/stability.md) | What stays compatible between versions: configuration, API, action YAML, database; upgrades and downgrades |
| [Docker example action](examples/templates/restart-web.yaml) (a template: adapt it first) | Configuration test and restart through the `docker` executor |
| [ssh variants of the approk examples](docs/ssh-executor.md#actions-for-the-approk-container-through-ssh-host-root) ([`examples/templates/ssh-host-root`](examples/templates/ssh-host-root), configuration [`examples/config.container-ssh.yaml`](examples/config.container-ssh.yaml)) | `approk doctor`, `approk validate`, logs, a database backup and a restart as root on the Docker host, for an installation without a Docker socket proxy; templates, never installed |
| [HTTP example action](examples/templates/enable-maintenance.yaml) | Health check, maintenance mode with test and revert through the `http` executor |
| [MCP example action](examples/templates/pause-backups.yaml) | Pause backups with test and revert through the `mcp` executor |
| [Ad-hoc submission](examples/adhoc.json) | JSON body for `POST /api/v1/runs` |
| [Example configuration](examples/config.yaml) | Every configuration option |

<a id="roadmap"></a>

## 🗺️ Roadmap

**Possible later additions:**
- **Webhook triggers for fixed actions:** one signed endpoint per fixed action that accepts calls from outside.
- **File sharing:** upload and download with expiring share links, size limits and sign-in, building on the document view.
- OIDC sign-in and passkeys (WebAuthn).

## 🧑‍💻 Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for the full guide (build, tests, style, pull requests), [docs/stability.md](docs/stability.md) for what stays compatible between versions, and the [Code of Conduct](CODE_OF_CONDUCT.md).

```sh
go vet ./...
go test -race ./...
```

The ssh executor tests start a throwaway `sshd` on `127.0.0.1` when one is installed; set `APPROK_REQUIRE_SSHD=1` to make them mandatory. The docker executor runs against a fake Docker API in the unit tests; `TestDockerIntegration` runs against a real engine behind a socket proxy when `APPROK_DOCKER_ENDPOINT` and `APPROK_DOCKER_CONTAINER` are set (CI does this). The tests that run a script need Landlock (or root with a separate script user): on a kernel without it they skip, and in CI (`CI=true`) or with `APPROK_REQUIRE_LANDLOCK=1` they fail instead, see [CONTRIBUTING.md](CONTRIBUTING.md#tests-that-need-landlock).

## 🤝 Contributing

Security problems: please do not open an issue, see [SECURITY.md](SECURITY.md). Bug reports and ideas are welcome as [issues](https://github.com/WackEarl/approk/issues). For larger changes, please open an issue first to discuss the design. Pull requests should keep `gofmt`, `go vet` and the tests (with `-race`) green and add tests for new behaviour.

## 📄 License

[MIT](LICENSE)
