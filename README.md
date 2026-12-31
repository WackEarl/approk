<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/banner-dark.svg">
    <img src="assets/banner.svg" alt="approk" width="800">
  </picture>
</p>

<h3 align="center">Decide. Unlock. Execute.</h3>

<p align="center">
  Your bots ask, a person answers. A self-hosted service where bots get decisions, access to locked tools and approval for the actions they want to run.<br>
  Mobile-first web UI. Written in Go, shipped as a single static binary and a small container image.
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#mcp">MCP</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="#security">Security</a> ·
  <a href="#roadmap">Roadmap</a>
</p>

<p align="center">
  <a href="https://github.com/WackEarl/approk/actions/workflows/ci.yml"><img src="https://github.com/WackEarl/approk/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="https://github.com/WackEarl/approk/releases"><img src="https://img.shields.io/github/v/release/WackEarl/approk?include_prereleases" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/WackEarl/approk" alt="License: MIT"></a>
  <a href="https://github.com/WackEarl/approk/pkgs/container/approk"><img src="https://img.shields.io/badge/ghcr.io-wackearl%2Fapprok-2496ED?logo=docker&logoColor=white" alt="Container image on ghcr.io"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/WackEarl/approk"><img src="https://api.scorecard.dev/projects/github.com/WackEarl/approk/badge" alt="OpenSSF Scorecard"></a>
</p>

<table align="center">
<tr>
<td width="50%" align="center" valign="top">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/approval-phone-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/approval-phone.png">
  <img src="docs/assets/approval-phone.png" alt="The approval page of a run on a phone: who asked, why and the deadline, then the parts with their code, and Approve and Deny at the bottom">
</picture>

**Approve an action**

</td>
<td width="50%" align="center" valign="top">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/decision-phone-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/decision-phone.png">
  <img src="docs/assets/decision-phone.png" alt="A decision on a phone: the question When should the database upgrade run, who asked, the deadline and one big button per answer">
</picture>

**Answer a decision**

</td>
</tr>
</table>

## Why approk?

Giving an automated client the keys to your servers is convenient and risky, and a bot that is unsure should not guess.
approk sits in between: clients **request** actions over MCP or REST and a person **reviews the complete code** before anything runs, or clients **ask a question** and a person picks the answer, both on a phone or desktop. The approval is bound to exactly the code and parameters that were submitted, so nothing can be swapped in afterwards.

### Decide, unlock, execute

| Step | What happens | Example |
|---|---|---|
| **Decide** | The bot asks a question, a person picks the answer. | "Upgrade the database tonight or on the weekend?" Tonight. |
| **Unlock** | The bot needs a locked tool. A person grants access to it, for a few minutes or for one call. | `backup` on the database server, one call |
| **Execute** | The bot submits the script. A person reviews the complete code, then approk runs it with its tests and can revert the parts marked as reversible. | the upgrade script, with a test that the database answers |

Each step works on its own. Unlock needs [MCPortal](https://github.com/WackEarl/MCPortal), which keeps the tools locked. Once it is [connected to approk](https://github.com/WackEarl/MCPortal/blob/main/docs/approk.md), its requests arrive here as approvals; without that, they are decided in MCPortal.

| | Approval | Decision |
|---|---|---|
| The bot sends | an action with parameters, or a script | a question with 2 to 6 options |
| The person | reviews the code, then approves or denies | picks an answer |
| Then | approk runs the parts and their tests | the bot gets the answer, nothing is run |
| Example | deploy the status page | when should the upgrade run? |

- **One small service** instead of a workflow platform: no branches, no loops, no replacement for configuration management.
- **Fixed actions** you define in YAML, **saved actions** that clients submit for a one-time storage review, and one-time **ad-hoc scripts**.
- **Built-in accounts** with optional TOTP, and per-client API tokens with their own permissions. No dependency on an external authentication proxy.
- **Sandboxed local scripts:** scripts of the `script` executor can run as a separate unprivileged user and under Landlock, which limits what they can read and write, for example approk's database, keys or archive.
- **Works with [MCPortal](https://github.com/WackEarl/MCPortal)**, an MCP hub for your bots. approk works just as well on its own.

## How it works

### Approve an action

1. A client submits a fixed or saved action with parameters, or an ad-hoc script.
2. approk validates it, lints the code and puts it in the approval inbox.
3. A person sees every part with its code, test, revert and backup, then approves or denies.
4. The executor runs the parts in order, each with its test; a failure reverts backwards up to an irreversible part.
5. The client learns the outcome by polling, the live log or a signed callback.

<p align="center">
  <img src="docs/assets/demo.gif" alt="Animated demo: a bot requests a run of the action deploy-status-page through the API, an approver opens it in the inbox, reviews the complete code and approves, and the run executes with its log appearing live until it succeeds" width="900">
</p>

### Ask for a decision

1. A client asks a question with 2 to 6 options over MCP or REST, with optional context and images.
2. approk puts it in the inbox and sends the approvers a push notification.
3. A person taps one option, or, where the client allows it, picks several or "None of these" and writes what should happen instead.
4. For 10 seconds by default the person can undo; until then no client learns the answer.
5. The client gets a signed callback or reads the decision. Nothing is executed. Details: [REST API](docs/api.md#decisions).

<p align="center">
  <img src="docs/assets/demo-decision.gif" alt="Animated demo: a bot asks when the database upgrade should run, the approver opens the question in the inbox, taps an answer, can undo it for ten seconds and then sees it as answered" width="900">
</p>

## Screenshots

<table>
<tr>
<td width="50%" align="center" valign="top">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/inbox-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/inbox.png">
  <img src="docs/assets/inbox.png" alt="The inbox with two approvals and two decisions waiting">
</picture>

Inbox

</td>
<td width="50%" align="center" valign="top">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/decisions-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/decisions.png">
  <img src="docs/assets/decisions.png" alt="The list of decisions with their state, open ones first">
</picture>

Decisions

</td>
</tr>
<tr>
<td width="50%" align="center" valign="top">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/runs-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/runs.png">
  <img src="docs/assets/runs.png" alt="The list of runs with their title, time and state">
</picture>

Runs

</td>
<td width="50%" align="center" valign="top">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/action-set-log-level-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/action-set-log-level.png">
  <img src="docs/assets/action-set-log-level.png" alt="The page of the action Set the log level of a service with its risk and a form to request a run">
</picture>

Action page

</td>
</tr>
</table>

## Features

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

**❓ Decisions**
- A question with 2 to 6 options, one tap to answer ([REST API](docs/api.md#decisions))
- Multiple choice and "None of these" with an own answer, where the client allows it
- Context as a document with images
- Undo, withdraw and search

</td>
</tr>
<tr>
<td width="50%" valign="top">

**🧩 Actions in parts**
- A few short parts per action (limit: `limits.parts.max_count`)
- Categories `safe`, `reversible`, `irreversible`
- Test, revert and backup per part
- bash, sh or Python, or the `docker`, `http` and `mcp` executors

</td>
<td width="50%" valign="top">

**📚 Three kinds of actions**
- Fixed actions from YAML files, reloaded automatically
- Saved actions from clients, stored after a storage review, with versions
- Ad-hoc scripts for one-time jobs, always approved

</td>
</tr>
<tr>
<td width="50%" valign="top">

**🔌 MCP and REST**
- MCP server over Streamable HTTP, one typed tool per fixed or saved action
- REST API under `/api/v1` with an [OpenAPI 3.1 description](api/openapi.yaml), also served at `/api/v1/openapi.yaml`
- Clients and MCP can never approve; that takes a signed-in `approver` or `admin`
- A client can [cancel its own run](docs/api.md#cancelling-a-run-from-a-client)

</td>
<td width="50%" valign="top">

**📡 Live log and callbacks**
- Live run log as Server-Sent Events, also on the run page
- Signed webhook callbacks per client, with retries and an SSRF guard
- Optional [event filter](docs/callbacks.md#event-filter), [bearer token](docs/callbacks.md#bearer-token) and [log excerpt](docs/callbacks.md#log-excerpt)

</td>
</tr>
<tr>
<td width="50%" valign="top">

**🛡️ Safety rails**
- Dry runs, locks per target, timeouts, retries, rate limits and cooldowns
- A request can ask for a [shorter approval time](docs/api.md#shorter-approval-time-per-request)
- A succeeded run can be [reverted later](docs/api.md#request-the-revert-of-a-finished-run) with its own approval
- shellcheck warnings and configurable path warnings

</td>
<td width="50%" valign="top">

**👤 Accounts and clients**
- Local users with roles `admin`, `approver`, `viewer`, optional TOTP with recovery codes
- Per-client API tokens, stored hashed and revocable
- Sign-in throttle per user name and client address
- Users can be disabled and deleted; password reset only on the command line

</td>
</tr>
<tr>
<td width="50%" valign="top">

**📄 Documents, audit and archive**
- Read-only view for Markdown, text and images, sanitized
- Searchable audit log
- Per-run archive with code and logs
- Mobile-first web UI, installable as a PWA

</td>
</tr>
</table>

## Quick start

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

### Upgrading

Read the [CHANGELOG](CHANGELOG.md) for the versions in between, take a backup (`approk backup <file>`), pull the new image tag or replace the binary, and restart. Database migrations run at start and only go forward, so a downgrade means restoring the backup from before the upgrade. [Deployment, Upgrade](docs/deployment.md#upgrade) has the steps and [Stability](docs/stability.md) says what stays compatible.

## Configuration

All options are in [`examples/config.yaml`](examples/config.yaml), the actions are described in the [action reference](docs/actions.md).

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

## MCP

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

The tool list follows the client's permissions:

- **Actions and runs:** `approk_list_actions`, one typed `action_<id>` tool per fixed or saved action, `approk_run_action`, `approk_submit_script`, `approk_submit_action`, `approk_get_run`, `approk_get_logs`, `approk_list_runs`, `approk_get_approval`, `approk_get_action_submission`, `approk_cancel_run`
- **Decisions:** `approk_ask_decision`, `approk_get_decision`, `approk_list_decisions`, `approk_cancel_decision`
- **Reviews:** `approk_list_reviews`, `approk_get_review`, `approk_answer_review`
- **Documents and audit:** `approk_share_document`, `approk_search_audit`

No MCP tool can approve or deny. See [MCP server](docs/mcp.md).

## Security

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

## Documentation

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

## Roadmap

**Possible later additions:**
- **Webhook triggers for fixed actions:** one signed endpoint per fixed action that accepts calls from outside.
- **File sharing:** upload and download with expiring share links, size limits and sign-in, building on the document view.
- OIDC sign-in and passkeys (WebAuthn).

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for the full guide (build, tests, style, pull requests), [docs/stability.md](docs/stability.md) for what stays compatible between versions, and the [Code of Conduct](CODE_OF_CONDUCT.md).

```sh
go vet ./...
go test -race ./...
```

The ssh executor tests start a throwaway `sshd` on `127.0.0.1` when one is installed; set `APPROK_REQUIRE_SSHD=1` to make them mandatory. The docker executor runs against a fake Docker API in the unit tests; `TestDockerIntegration` runs against a real engine behind a socket proxy when `APPROK_DOCKER_ENDPOINT` and `APPROK_DOCKER_CONTAINER` are set (CI does this). The tests that run a script need Landlock (or root with a separate script user): on a kernel without it they skip, and in CI (`CI=true`) or with `APPROK_REQUIRE_LANDLOCK=1` they fail instead, see [CONTRIBUTING.md](CONTRIBUTING.md#tests-that-need-landlock).

## Contributing

Security problems: please do not open an issue, see [SECURITY.md](SECURITY.md). Bug reports and ideas are welcome as [issues](https://github.com/WackEarl/approk/issues). For larger changes, please open an issue first to discuss the design. Pull requests should keep `gofmt`, `go vet` and the tests (with `-race`) green and add tests for new behaviour.

## License

[MIT](LICENSE)
