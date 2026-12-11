# approk – Specification

**Action service for bots with human approval**

| | |
|---|---|
| Version | Draft 0.1 (2026-12-08) |
| Requested by | Owner |
| Draft | Assistant |
| Review and repository | Developer (`WackEarl/approk`, `SPEC.md` in the repository root) |
| License | MIT |
| Language | Go, one static binary, container image |

Markers in the text: **Proposal** = from the draft; owner and developer may object with reasons. **Open** = not decided. **Decided (2026-12-08)** = settled in the review and approved by the owner. Everything without a marker was decided by the owner. Later decisions replace earlier ones.

---

## 1. Goal and scope

approk is a standalone service that runs **actions** requested by bots (or scripts) and only runs risky actions after **approval by a human**. It is a public project usable in any setup. The setup (hosts, paths, proxy) is pure configuration; none of it is fixed in the code.

Goals and features of approk:

- Bots submit actions themselves, over MCP or REST: as a one-time ad-hoc script or to be stored as a fixed action ("save action", section 3.1). No dropping of files, no configuration changes.
- An action consists of a few short parts (the upper limit is configurable, `parts.max_count`). Every part has a test, and a revert or backup where its category requires one.
- One approval per action, with a complete code preview on the phone, a deny button and a binding to exactly the submitted code.
- Dry run as a separate mode, locks per target, timeouts, rate limits.
- Built-in login (password, optional TOTP) and an API token per client with its own permissions. No dependency on an external authentication proxy.
- Searchable audit log and archive in SQLite that survive restarts.
- Usable directly as an MCP server and as a REST API.

Alternatives (research 2026-12-08) and why they are not enough:

| Tool | Gap compared with approk |
|---|---|
| opsgate | fixed action set for Kubernetes, no freely definable actions |
| GateMCP, toolstile, PrivacyFence | hold back other MCP calls, do not execute anything themselves |
| Rundeck, Semaphore, Windmill, Dagu, n8n, StackStorm | large platforms, approval only partly or only for their own agents |

Non-goals: no workflow system with branches and loops, no replacement for Ansible or Terraform, no secret manager.

## 2. Terms

| Term | Meaning |
|---|---|
| **Action** | A named sequence of 1 to `parts.max_count` parts. Either fixed (YAML) or ad-hoc (submitted). |
| **Part** | One step with a broadly defined purpose: its own process, its own test, its own category. |
| **Category** | `reversible`, `irreversible` or `safe` (section 8), per part. |
| **Run** | One execution of an action with parameters, requested by a client. |
| **Approval** | A human's decision about exactly one run: approve or deny. |
| **Saved action** | A fixed action that a client submits and a human approves in a storage review (3.1). |
| **Storage review** | A human's review of a submitted action definition before it is stored as a fixed action. Not a run. |
| **Client** | A bot, script or service with an API token and its own permissions. |
| **User** | A human with a login to the web UI. Only users can approve. |
| **Executor** | Plugin that runs the code of a part on a target (local, SSH, later Docker, HTTP). |
| **Target** | A named reference to something changeable (container, file, host), used for locking. |
| **Working directory** | Directory per run through which parts pass values on. |
| **Dry run** | Trial run: parts show their plan and change nothing. |

## 3. Modes of operation

Two modes, one core. Internally both are the same object: an action of at most `parts.max_count` parts.

| | Fixed action | Ad-hoc script |
|---|---|---|
| Definition | YAML file in the actions directory, maintained by the admin | JSON, submitted by the client over MCP or REST |
| Parameters | typed and validated | optional, same types |
| MCP | offered as its own tool (section 13) | through the tool `approk_submit_script` |
| Approval | configurable per action | **always** |
| Lifetime | stays; every call is a run | one-time, archived after the run |
| Visible to the operator | in the action list | in the approval inbox, without configuration changes |
| Origin | YAML file from the admin or saved action of a client (3.1) | submitted once |

Ad-hoc scripts may only run on executor aliases that the admin has enabled for them (`allow_adhoc: true`, section 14).

### 3.1 Save action

**Decided (2026-12-08):** A client with the permission `submit_action` can submit an action definition so that, after review by a human, it is stored as a fixed action. The format is the same as for fixed YAML actions (section 5), including parts, categories, parameters, `files:` and approval mode (`approval`). YAML actions maintained by the admin keep working unchanged.

Flow:

1. The client submits the definition over MCP (`approk_submit_action`) or REST (`POST /action-submissions`).
2. The service validates it like a YAML action (section 11.3), including the condition for `approval: none` (4.1). If the `id` already belongs to a YAML action maintained by the admin, the submission is refused. Nothing is executed, not even a dry run. `allow_adhoc` applies only to ad-hoc scripts, not to storage submissions; the control is the storage review.
3. A **storage review** in `pending` is created with the deadline `approvals.ttl`. It is not a run. In the approval inbox it is marked as "storage review".
4. The human sees the complete submitted definition: the code of all parts with `precheck`, `test`, `revert` and `backup`, `files:`, parameter definitions, categories and approval mode, **never shortened**. If an active version of the same `id` exists, the view also shows the differences to that version (**Proposal**). The definition is not edited in this view; whoever wants a change denies it, and the client submits again.
5. **Approve:** The submitted definition is stored unchanged as a new version and from then on is the active fixed action. It is bound to its `code_hash`; `version` (hash over the canonical definition, 4.1) additionally pins categories, parameters and approval mode. Before every run of a saved action the service checks both values against the stored active version. If anything differs, the run does not start and an audit entry is written.
6. **Deny** or deadline expiry: the submission ends as `denied` or `expired`. An already active version stays active.

**Changes:** A new submission with the same `id` is a new version and needs its own complete storage review. Until it is approved, the previous active version stays active; this also holds when the new version is denied or expires. There is at most one open storage review per `id`: an identical open submission returns the existing one (dedup); another one with a different definition is refused until the open one is decided.

**Storage location:** Saved actions and all their versions live in **SQLite**, not in the actions directory. The actions directory stays reserved for YAML files maintained by the admin. So there is only one source per action, and neither the file watcher nor a change on disk can activate an unreviewed version. Backing up the data directory is therefore enough (14.2).

**Unique IDs:** An `id` belongs either to a YAML action or to a saved action. If the admin later creates a YAML file with the `id` of a saved action, that file is disabled as faulty and appears in the validation list; the saved action stays active.

**List, disable, delete:**
- The action list in the UI and `GET /actions` show fixed actions from both sources, with source (`yaml` or `saved`), active version number, approval mode and a hint about an open storage review. Deleted saved actions do not appear there.
- A human disables and re-enables a saved action in the UI (role `approver` or `admin`). A disabled action cannot be started. New versions do not change the `disabled` state. YAML actions are still blocked through the file (`approval: disabled`).
- Only a human deletes, in the UI (role `approver` or `admin`). Clients have no endpoint for it. Deleting is a soft delete: the action disappears from the list and cannot be started; versions and audit entries are kept. If the same `id` is submitted again later, it needs a new storage review.

**States:**

| Object | States |
|---|---|
| Saved action | `active`, `disabled`, `deleted` |
| Version of a saved action | `pending`, `active`, `superseded` (earlier active version), `denied`, `expired` |

**Audit:** submission; storage review approved, denied or expired; saved action disabled, enabled or deleted; hash mismatch before a run. Each with client or user, action ID, version number and `code_hash`.

### 3.2 Document view (read only, stage 1b)

A client with the permission `share_document` submits a document for viewing: Markdown (rendered safely), plain text or an image. Nothing in it is executable; there is no approval and no run.

- Submission over MCP (`approk_share_document`) or REST (`POST /documents`) with title, format and content. The answer contains `document_id` and `view_url`. The size limit is configurable (**Proposal**: 1 MiB per document); larger documents are refused.
- Every document has its own URL in the UI, visible only to signed-in users. The UI lists the documents with title, submitting client and time.
- Storage: metadata in SQLite, content in the archive directory. Retention is configurable (**Proposal**: 180 days, like the run archive).
- Markdown rendering sanitizes HTML: no scripts, no event handlers, no `javascript:` or `data:` links. Images only when they are delivered with the document; external image URLs are not loaded (**Proposal**). The page runs under the strict Content Security Policy (section 16).
- Audit: document submitted, with client, `document_id`, format and size.

## 4. Data model

All times are UTC in the database and shown in the user's time zone. IDs are ULIDs (Proposal).

### 4.1 Action (`Action`)

| Field | Type | Description |
|---|---|---|
| `id` | string | slug `[a-z0-9-]+`, unique. Ad-hoc: `adhoc-<ULID>` |
| `title`, `description` | string | display and MCP description |
| `group` | string | optional, for permissions and the UI |
| `kind` | enum | `fixed` or `adhoc` |
| `source` | enum | only for `fixed`: `yaml` (maintained by the admin) or `saved` (through a storage review, 3.1) |
| `approval` | enum | `required` (default), `none`, `disabled` (blocked). Ad-hoc is always `required`. **Decided (2026-12-08):** For fixed actions (YAML and saved), `none` is allowed for all categories (`safe`, `reversible`, `irreversible`) when every parameter is restricted (4.6). Otherwise validation refuses the action. |
| `params[]` | list | parameter definitions (4.6) |
| `parts[]` | 1 to `parts.max_count` | parts (4.2) |
| `rate_limit`, `cooldown` | | per action (section 9.4) |
| `mcp.expose` | bool | offer as its own MCP tool (default `true`) |
| `env` | object | fixed configuration values of the action, passed to every part as environment variables of the same name (no secrets; for secrets see 11.5) |
| `version` | string | hash over the canonical definition, part of the approval binding |
| `version_no` | int | saved actions only: sequential version number (3.1) |

### 4.2 Part (`Part`)

| Field | Description |
|---|---|
| `id`, `title`, `purpose` | heading and broadly defined purpose, one sentence |
| `category` | `reversible`, `irreversible`, `safe` |
| `executor` | name of a configured executor alias |
| `language` | `bash`, `sh`, `python` (**Proposal**, extensible); `docker` for parts on a `docker` executor (10.3) |
| `code` | script of the part. Length limited in characters (section 6.3) |
| `targets[]` | lock keys, e.g. `container:<NAME>`. `${…}` with parameter and `env` values is resolved before locking (only here, never in code) |
| `inputs[]`, `outputs[]` | declared values from or for other parts (section 6.4) |
| `precheck` | optional: script; exit 0 = target already reached, the part is skipped |
| `test` | script plus `retries`, `interval`, `timeout`. Required for `reversible` and `irreversible`, optional for `safe` |
| `revert` | `run` plus `test`. Required for `reversible`, otherwise forbidden |
| `backup` | `run` plus `test`. Optional for `irreversible`, otherwise forbidden |
| `timeout` | time limit for `code` (default and maximum in the server configuration) |
| `dry_run` | `true` (default): in dry-run mode the part runs with `APPROK_DRY_RUN=1` and should only print its plan. `false`: the part is not run in a dry run, only mentioned in the plan |

`revert` and `backup` do not count against the `parts.max_count` limit, but they run the same way (executor, time limit, log) and are checked the same way (their own `test`). The same character limit as for parts applies to their length (**Proposal**).

### 4.3 Run (`Run`)

`id`, `action_id`, `action_version`, `client_id` (requester), `params` (secret parameters masked), `reason`, `ticket` (optional, free text or URL), `state` (section 7), `dry_run_result`, `approval_id`, `code_hash` (immutable from submission on), `binding_hash` (computed at approval, 4.7), `backup_enabled` (decision at approval), `created_at`, `started_at`, `finished_at`, `workdir`, `archive_path`.

Per run and part (`RunPart`): `part_id`, `state` (`pending`, `skipped`, `backup`, `running`, `testing`, `ok`, `failed`, `timeout`, `reverting`, `reverted`, `revert_failed`, `not_reverted`), `exit_code`, `test_passed`, `test_attempts`, `reverted` (yes/no), `started_at`, `finished_at`, `log_path`.

### 4.4 Approval (`Approval`)

`id`, `run_id`, `state` (`pending`, `approved`, `denied`, `expired`), `binding_hash` (computed at approval, 4.7), `confirmed_categories` (per part, confirmed or changed by the human), `backup_enabled`, `double_confirmed_at` (only for `irreversible`), `decided_by` (user), `decided_at`, `deny_reason`, `expires_at`.

### 4.5 Client and user

**Client:** `id`, `name`, `token_hash`, `token_prefix` (for display), `permissions` (section 9.4), `callback_url`, `callback_secret` (encrypted), `created_at`, `last_used_at`, `revoked_at`.

**User:** `id`, `username`, `password_hash`, `totp_secret` (encrypted, optional), `role` (`admin`, `approver`, `viewer`; **Proposal**), `disabled`, `created_at`.

### 4.6 Parameters

Types: `string` (`pattern`, `min_len`, `max_len`), `int` and `number` (`min`, `max`), `bool`, `choice` (fixed list of values). Every parameter has `name` (`[a-z][a-z0-9_]*`), `description`, `required`, `default`, `secret` (when `true`, masked in logs, audit and approval view). Validation happens on the server before the run is created.

**Restricted parameters for `approval: none`** (**Decided (2026-12-08)**): every parameter must be limited to a fixed set of values so that a client cannot pass free text without approval:
- `choice`: fixed list of values.
- `bool`: two values.
- `string`: only with `pattern`. The pattern must start with `^` and end with `$` and must not allow arbitrary text (`^.*$`, `^.+$`, `^[\s\S]*$` are refused).
- `int` and `number`: only with `min` **and** `max` (bounded range, **Proposal**).
- An optional parameter without `default` allows the value "not given"; this counts as one more fixed value.
- An action without parameters meets the condition.

Otherwise validation refuses `approval: none`, when a YAML action is loaded and when a saved action is submitted.

**Parameters are never inserted into code.** They reach the part only as the environment variable `APPROK_PARAM_<NAME>` (upper case). So no shell strings are assembled, and approved code stays the same byte for byte.

### 4.7 Approval binding

**Decided (2026-12-08):** There are two hashes.

- `code_hash` = SHA-256 over the canonical form of the submitted code of all parts (code, `precheck`, `test`, `revert`, `backup`, plus `files:` from 6.3). It is immutable from the moment the run is created.
- `binding_hash` = SHA-256 over `code_hash`, action ID, executor, targets and time limits of the parts, the parameter values, the **confirmed categories**, the **backup choice**, the `dry_run` setting and the **configured isolation** of each part's executor (sandbox profile, network rule, script user, `sandbox.required`, `sandbox.allow_unconfined`, `sandbox.read_paths`, `sandbox.write_paths` and `sandbox.limits`; 10.4; for the `docker` executor the alias configuration that decides what an operation does: endpoint, `api_version`, TLS on or off, `stop_timeout`, `containers` and `commands`; 10.3). It is computed **at approval**, because the human may change categories and turn off the backup in the approval.

The server only runs the code that it copied into the archive directory when the run was created. Before every part it checks `code_hash` against the archived copy and `binding_hash` against the approved decisions. If anything changed, the approval is invalid and the run ends without starting the part. Weakening the sandbox configuration after an approval therefore stops the run before the next part. The configured isolation of each part is also stored when the run is created and shown on the approval page. If it differs from the current configuration while the approval is still open, the approval is closed as `stale` (checked at startup, when the approval is viewed and before someone approves or starts a manual dry run), so nobody approves an isolation other than the one shown; the client requests the run again.

## 5. Action YAML

Files live in the actions directory (section 14), one action per file, also in subdirectories. Example of a fixed action with two parts:

```yaml
id: set-log-level
title: Set the log level of a service and restart it
description: Sets log_level in the configuration file and restarts the container.
group: maintenance
approval: required
rate_limit: { max: 6, per: 1h }
cooldown: 2m
mcp: { expose: true }

params:
  - name: container
    type: string
    pattern: '^[a-z0-9][a-z0-9_.-]{0,62}$'
    description: Container name
    required: true
  - name: log_level
    type: choice
    values: [debug, info, warn, error]
    required: true

env:                                  # fixed configuration value, not a secret
  CONFIG_FILE: "<PATH_TO_CONFIG_FILE>"

parts:
  - id: set-value
    title: Remember and set the configuration value
    purpose: change log_level in the configuration file
    category: reversible
    executor: host-ssh
    language: bash
    targets: ["file:${CONFIG_FILE}"]
    outputs: [old_log_level]
    timeout: 30s
    code: |
      # --- Remember the old value ---
      grep -m1 '^log_level=' "$CONFIG_FILE" | cut -d= -f2 > "$APPROK_OUT/old_log_level"
      # --- Set the new value ---
      sed -i "s/^log_level=.*/log_level=${APPROK_PARAM_LOG_LEVEL}/" "$CONFIG_FILE"
    precheck: |
      grep -qx "log_level=${APPROK_PARAM_LOG_LEVEL}" "$CONFIG_FILE"
    test:
      run: |
        grep -qx "log_level=${APPROK_PARAM_LOG_LEVEL}" "$CONFIG_FILE"
      retries: 1
      interval: 1s
      timeout: 10s
    revert:
      run: |
        sed -i "s/^log_level=.*/log_level=$(cat "$APPROK_IN_OLD_LOG_LEVEL")/" "$CONFIG_FILE"
      test:
        run: |
          grep -qx "log_level=$(cat "$APPROK_IN_OLD_LOG_LEVEL")" "$CONFIG_FILE"
        retries: 1
        interval: 1s
        timeout: 10s

  - id: restart
    title: Restart the container and wait until it is healthy
    purpose: start the service with the new configuration
    category: safe
    executor: host-ssh
    language: bash
    targets: ["container:${container}"]
    timeout: 60s
    code: |
      docker restart "$APPROK_PARAM_CONTAINER"
    test:                              # optional for safe
      run: |
        [ "$(docker inspect -f '{{.State.Health.Status}}' "$APPROK_PARAM_CONTAINER")" = healthy ]
      retries: 12
      interval: 5s
      timeout: 90s
```

Strings in `<…>` are placeholders. If part 2 fails, it is not reverted itself, because it is `safe` and nothing has to be undone. It does not block the way back either, because it is not `irreversible`. So the revert of part 1 runs afterwards (configuration value restored).

Validation on load (section 11.3) checks among other things: 1 to `parts.max_count` parts, the character limit, known category and executor, test and revert where the category requires them, parameter definitions, that the `inputs` of a part only refer to `outputs` of **earlier** parts, never to its own (a part does not list its own output in `inputs`; `revert` and `backup` receive their own part's `outputs` automatically, 6.4). In `targets`, `${name}` stands for a parameter or `env` value, not `APPROK_PARAM_<NAME>`; syntax check of the scripts.

## 6. Parts, code and working directory

### 6.1 Rules for code

- At most `parts.max_count` parts per action (server configuration, default 5). The service refuses more on load or submission. Short parts remain the goal, so that every part can be reviewed and tested on its own.
- A part has one purpose, which may be broad. Every part works on its own.
- Minimal comments; the code explains itself. Every block gets a short heading (`# --- Heading ---`). **Decided (2026-12-08):** not enforced, only a hint in the validation.
- Consistent code, linted where that is easy (6.5).

### 6.2 Every part is a process

Every part (and every `precheck`, `test`, `revert`, `backup`) runs as **its own process** through the executor. State between parts passes only through the working directory (6.4). No shared shell state, no fixed temp paths.

### 6.3 Character limit

The characters (Unicode code points) of the `code` field are counted per part. **Decided (2026-12-08):** without exceptions for comments and heredocs (simple, cannot be bypassed). One configurable limit in the server configuration, `parts.hard_limit_chars` (refusal on load or submission). In addition there is a soft threshold `parts.soft_limit_chars` with a warning (Proposal). **Decided (2026-12-08):** starting values soft 6,000 and hard 10,000 characters per part. The limit also applies to `revert`, `backup`, `test` and `precheck`.

Scripts may contain larger embedded content such as templates. So an action may bring `files:`: files that do not count as code, but are fully visible in the approval view (binary files with hash and size), are included in the `code_hash` and are placed in the working directory under `$APPROK_WORKDIR/files/`. **Decided (2026-12-08):** `files:` comes in stage 1, lean, with a size limit (Proposal: 1 MiB per file).

### 6.4 Working directory and values between parts

For every run the service creates a working directory on the target (through the executor). Environment variables every process receives:

| Variable | Content |
|---|---|
| `APPROK_WORKDIR` | working directory of the run |
| `APPROK_OUT` | `$APPROK_WORKDIR/out`: a part writes its declared `outputs` here as files `<name>` |
| `APPROK_IN_<NAME>` | path to the file with the value of a declared `input` (`part.name`). Names of `outputs` are unique per action; validation refuses duplicates |
| `APPROK_PARAM_<NAME>` | parameter value |
| `APPROK_DRY_RUN` | `1` in a dry run, otherwise `0` |
| `APPROK_RUN_ID`, `APPROK_PART` | run ID and part ID |

The service only passes on declared values (Proposal: at most 64 KiB per value). `revert` and `backup` of a part additionally receive all `outputs` of their part and of earlier parts as `APPROK_IN_<NAME>`. The working directory is deleted after the run, except for `reverted`, `halted`, `halted_reverted` and `interrupted` (there after 7 days, configurable, so that one can inspect it; **Decided (2026-12-08)**).

### 6.5 Lint

On load or submission: syntax check (`bash -n`, `sh -n`, `python -m py_compile`). In addition `shellcheck` and `ruff` when available in the image. Result (**Proposal**): syntax error = refusal, lint findings = warning in the validation and in the approval view. **Decided (2026-12-08):** lint findings never block; they stay warnings.

## 7. Life cycle of a run

```mermaid
stateDiagram-v2
    [*] --> submitted: client requests
    submitted --> invalid: validation failed
    submitted --> dry_run: dry run needed
    submitted --> pending_approval: no dry run
    dry_run --> pending_approval: plan available
    dry_run --> queued: approval = none, plan available
    submitted --> queued: approval = none
    pending_approval --> denied: denied
    pending_approval --> expired: deadline passed
    pending_approval --> stale: sandbox configuration changed before the decision
    pending_approval --> queued: approved
    queued --> running: locks acquired
    queued --> queued_timeout: lock not free in time
    running --> succeeded: all parts ok
    running --> reverting: part failed or cancelled
    reverting --> reverted: everything changed was reverted
    reverting --> reverted: nothing changed (only safe parts)
    reverting --> halted: irreversible part or revert failed
    halted --> reverting: button remaining revert (7.2)
    reverting --> halted_reverted: remaining revert done, irreversible parts stay
    running --> interrupted: service restarted
    succeeded --> [*]
    reverted --> [*]
    halted --> [*]
    halted_reverted --> [*]
    denied --> [*]
    expired --> [*]
    invalid --> [*]
    queued_timeout --> [*]
    interrupted --> [*]
```

If the dry run fails, the run still proceeds to approval or to the queue; the error is shown in the plan in the approval view (Proposal).

Final states: `succeeded`, `reverted` (run failed, everything reverted), `halted` (run failed, way back stopped, a human must intervene), `halted_reverted` ("halted, rest reverted": the remaining revert reverted everything that can be reverted, only irreversible parts stay changed, a human still has to look), `denied`, `expired`, `invalid`, `stale` (open approval closed because the configured isolation changed; a human can request it again, 12.2), `queued_timeout` (lock not free in time), `interrupted`.

### 7.1 Flow of a part

1. `precheck` (if present): exit 0 → part `skipped`; the test still runs, the part counts as unchanged and is never reverted. **Decided (2026-12-08):** If the test fails after a skipped part, this does **not** trigger a revert of that part. The run ends as `halted` with a note that the precheck reported the target as reached but the test did not confirm it.
2. `backup` (only `irreversible`, only if `backup_enabled`): must run **before the first change** of the part and pass its test. If it fails, the part does not start.
3. `code` with time limit.
4. `test`: up to `retries` attempts at intervals of `interval`, at most `timeout` in total. The test checks the effect of the part specifically, not only the exit code of the code. Exit 0 = passed. `safe` without test: the exit code of `code` is the result.
5. If the test passes, the next part follows. Otherwise the part counts as `failed` and **blocks all following parts**.

### 7.2 Revert after failure or cancellation

- The revert runs **backwards**. If the failed part is `reversible`, its own revert runs first (it may be half done; its revert must also clean up that state). The completed parts before it follow.
- Skipped and `safe` parts are not reverted and do not stop the way back.
- Every revert has its own test. If it does not pass, the run stops as `halted` with a message.
- If the way back reaches an `irreversible` part (the failed one or a completed one before it), **the run stops** (`halted`). The message states exactly what was reverted, what was not, and (if a backup ran) where it is. Parts before the irreversible part are not reverted automatically. **Decided (2026-12-08):** The button "Start remaining revert" comes in stage 2 (implemented, see below); in stage 1 the exact message is enough.
- **Button "Start remaining revert" (stage 2):** on the run page of a `halted` run that has parts which changed something and were not reverted (`not_reverted`, or `revert_failed` after a revert that did not pass). It reverts exactly those reversible parts, backwards, each with its revert test and the outputs of the earlier parts. Irreversible parts are never touched; they stay as they are. If a revert does not pass, the run stops there and the parts after it stay as they are; the button is then offered again.
  - **Approval:** the human who presses it is the approval. Only a signed-in user with the approver or admin role can start it (user session with CSRF token; API tokens of clients cannot), and only after a **second confirmation** that shows the exact parts, in order, and the irreversible parts that stay. The confirmation carries a plan identifier; if the remaining parts changed in between, it is refused (409).
  - **Safety:** the state changes atomically from `halted` to `reverting`, so it can never run twice at once, and a repeated request answers 409 (the web UI shows "already running"). It takes the locks of the run like any run and waits `locks.wait_timeout`; if they stay taken the run is `halted` as before and the button comes back. Before it starts, the binding of the run (code, parameters, targets, isolation, categories) is checked against the current configuration; if it changed, or the work directory was cleaned up, or an executor is gone, it is refused and the page says why (**stale handling**). Start, refusal and end are in the audit log (`revert_started`, `revert_refused`, `run_finished`).
  - **End state:** `reverted` when nothing is left and no irreversible part changed something; `halted_reverted` when no revert failed but irreversible parts stay changed; `halted` again when a revert did not pass. The message names what was reverted, what was not and which irreversible parts stay.
  - **Not covered:** `interrupted` runs (the process on the target may still be running) and clients; reverting those stays a new ad-hoc script with approval.
- Cancellation by a user or an authorized client: the running process receives SIGTERM, after 10 s SIGKILL, and is then treated like a failure (**Decided (2026-12-08)**). With SSH the **whole process group on the target** is terminated, not only the local SSH client. A run waiting in `queued` for a lock can also be cancelled.
- After a restart of the service, runs in `running` or `reverting` are marked `interrupted` and not continued automatically. The human sees the state per part and can trigger the revert (**Proposal**). **Decided (2026-12-08):** The wrapper on the target writes a PID file into the working directory. For `interrupted` runs approk uses it to check whether the process on the target is still running and shows this in the UI.

### 7.3 Time limits and locks

- Time limit per part (`timeout`), per test (`test.timeout`), per revert and backup. When exceeded: terminate the process; the part counts as `timeout` (like `failed`).
- An overall limit per run (server configuration, Proposal).
- **Lock per target:** Before a run starts, the service takes all `targets` of all parts exclusively in sorted order (prevents deadlocks). If they are taken, the run waits in `queued` up to `locks.wait_timeout`, then `queued_timeout` with a note about who holds the lock. Locks live in SQLite. After a restart, locks of runs marked `interrupted` are **not** released immediately while it is unclear from the PID file whether the process on the target is still running. The UI then shows a warning, and the human releases the lock (**Decided (2026-12-08)**).
- Global upper limit of parallel runs (server configuration).

### 7.4 Revert of a run that finished cleanly

A `succeeded` run can be reverted afterwards. "Request revert" (run page, or `POST /runs/{id}/request-revert`) creates a new run of kind `revert` with `revert_of` = the original run. Its parts are the stored revert steps and revert tests of the original's reversible parts that changed something, last part first, from the archive of the original run; parameters are those of the original run. It needs its own approval, with the double confirmation (the revert parts count as irreversible, so a failing revert halts the run), and it never starts by itself. It takes the locks of its targets, respects `approvals.ttl` and the permissions of the requester (approver or admin; clients need `request_revert` and can see the run). Only one revert request can be open per run; after a revert run succeeded the run cannot be reverted again. Revert runs are not counted by rate limits and cooldowns. Both runs link to each other in the API and the UI; the audit log has `revert_requested` (both runs) and `revert_finished` (original).

## 8. Categories

The bot **proposes** the category per part; the human **confirms** it in the approval and may change it. If the change leaves required fields missing (e.g. `reversible` without `revert`), the human cannot approve. **Decided (2026-12-08):** A change downwards (e.g. `reversible` to `safe`) removes the revert from the flow. The approval view shows a note about it, and the change is recorded in the audit log.

| | `reversible` | `irreversible` | `safe` |
|---|---|---|---|
| Meaning | can be undone with an attached revert script | cannot be undone, or only with great effort | changes nothing that would have to be changed back |
| `revert` | required, with its own test | forbidden | not needed |
| `backup` | not intended | optional, can be turned off at approval, with its own test | not needed |
| `test` | required | required | optional; `safe` is its own test |
| Approval | once | once **plus double confirmation by a human** | once (with `approval: required`) |
| with `approval: none` | runs without approval | runs without approval and without double confirmation | runs without approval |

Rules:

- The category of an action is the strictest of its parts (`irreversible` > `reversible` > `safe`). It is shown in the approval view, in the audit line and in the callback.
- An action with an `irreversible` part is **always also offered without backup**: the backup is an offer, not an obligation. The human chooses in the approval; the default is "backup on" (Proposal).
- Double confirmation only exists when at least one part is `irreversible`. It comes from a human (second step in the UI, Proposal: explicit confirmation with the text "Cannot be undone"). A client can never confirm.
- **Decided (2026-12-08):** With `approval: none` there is no approval and therefore no double confirmation. Parts of every category, including `irreversible`, then run without confirmation by a human. This is the owner's explicit decision for that action. For saved actions the human reviews the definition once in the storage review (3.1). The UI marks such actions clearly: note "without approval", and for `irreversible` parts additionally "irreversible, runs without confirmation". With `approval: none` no human chooses the backup at run time: a defined `backup` runs (Proposal).
- In the first version there is **no deny list** for `safe`. The service does not check whether a `safe` part really changes nothing. **Decided (2026-12-08):** The approval view shows a note for `safe` parts when the code contains conspicuous patterns (e.g. `rm`, `>` redirection, `mv`, `dd`, `sed -i`, `docker rm`). The pattern list is short and configurable. The note blocks nothing.

## 9. Approval, authentication and permissions

### 9.1 Approval flow

1. A client requests an action (`approk_run_action`, `approk_submit_script` or REST). The service validates, creates the run and (if needed) starts the dry run (9.2).
2. With `approval: required`, an approval in `pending` is created with a deadline (`approvals.ttl`, default 24 h). A request can ask for a shorter deadline for its own approval with `approval_ttl` (a duration, at least 1 minute, at most `approvals.ttl`; REST, ad-hoc submission and MCP). The answer to the client contains `run_id`, `state` and `approval_url`. The client does not block; it polls the state or receives the callback.
3. The human opens the **approval view** (section 12), sees everything in one view and decides:
   - **Approve:** with confirmed categories, backup choice and (for `irreversible`) double confirmation.
   - **Deny:** button, optional reason. The run ends as `denied`; the client learns the reason.
4. Approval and run are bound to `binding_hash` (4.7). When the deadline passes: `expired`.
5. A new request for the same action with the same parameters does not automatically replace a pending approval. **Decided (2026-12-08):** Dedup. If the same action from the same client with the same parameters and the same code is already `pending`, the server returns the existing run. No `superseded`. Approval deadline `approvals.ttl`: default 24 h.
6. **Only a user with the role `approver` or `admin` can approve.** Tokens do not have this right and cannot get it (hard rule in the code). Approving happens only through the web UI session.

### 9.2 Dry run

The dry run is a separate mode: every part with `dry_run: true` runs with `APPROK_DRY_RUN=1` and prints its plan, but changes nothing. The result appears in the approval view. It runs **before the approval** (owner's decision).

The plan is **reported by the script**: approk does not verify that a dry run changes nothing, and the approval view and the run log say so. The sandbox (10.4) applies to dry runs as to every other script.

**Risk:** In a dry run, code runs that nobody has approved yet, and a part may ignore `APPROK_DRY_RUN`. **Decided (2026-12-08):** A dry run before approval runs automatically only for fixed actions maintained by the admin. For ad-hoc scripts **no** automatic dry run runs before approval, not even with the permission `dry_run_adhoc`. There is only the button "Start dry run" after a human has looked at the code. The dry run never uses backup, revert or test.

### 9.3 Login and clients (stage 1)

**Users (web UI):**
- Local users with passwords (argon2id or bcrypt, Proposal: argon2id), session cookie (`HttpOnly`, `Secure`, `SameSite=Strict`), CSRF protection.
- **TOTP** as an optional second factor (a library such as `pquerna/otp`), with recovery codes (Proposal).
- Brute-force protection: delay and lockout after failed attempts.
- The first user is created on the command line or through environment variables (`approk user add`, Proposal); no default password.
- Roles (**Proposal**): `admin` (everything, including users and clients), `approver` (approve, read everything), `viewer` (read).

**Clients (bots):**
- One API token per client, high entropy, in the format `apk_<prefix>_<secret>` (Proposal), **stored only as a hash** (SHA-256), visible in plain text once at creation, revocable and rotatable.
- Sent as `Authorization: Bearer <token>` (REST and MCP).
- Every client has its own permissions (9.4) and its own callback URL (section 15).

**Not in stage 1:** passkeys (WebAuthn) and OIDC (later versions, after stage 3 at the earliest). A reverse proxy or OIDC in front is optional and does not change the built-in accounts. No dependency on an external authentication proxy.

### 9.4 Permissions, rate limit, cooldown

Permissions per client:

| Permission | Meaning |
|---|---|
| `actions` | list of action IDs or groups (patterns allowed) the client may call |
| `submit_adhoc` | may submit ad-hoc scripts (only on allowed executor aliases) |
| `submit_action` | may submit action definitions to be stored as fixed actions (3.1) |
| `share_document` | may share documents for viewing (3.2, stage 1b) |
| `dry_run_adhoc` | reserved; does not trigger a dry run before approval for ad-hoc scripts (9.2, decided 2026-12-08) |
| `read_runs` | read own runs (default), `read_all_runs` all runs |
| `read_audit` | search the audit log |
| `cancel` | cancel own runs |
| `request_revert` | request the revert of a finished run it may see (7.4); never approves it |

Rate limit and cooldown per action (`rate_limit: {max, per}`, `cooldown`) apply per client and additionally globally (Proposal). When exceeded, the request is refused (HTTP 429, MCP error) and recorded in the audit log. In addition there is a limit of open approvals per client (Proposal) against approval floods; open storage reviews count towards it.

## 10. Executor plugins

An executor runs the code of a part on a target. The interface is cut so that new executors can be added without changing the core.

**Stage 1:** `script` (local, in the approk container) and `ssh`. **Stage 2:** `docker` (Docker API), `http` and `mcp` (tool calls on an MCP server). The core does not know any executor type by name; it only knows the interface and the registry.

Interface sketch (**Proposal**):

```go
package executor

type Executor interface {
    // Type returns the type name, e.g. "script" or "ssh".
    Type() string

    // Validate checks the configuration of an alias at startup.
    Validate(cfg Config) error

    // ValidatePart checks on load whether the executor can run the part
    // (language, required fields) without running anything.
    ValidatePart(cfg Config, p PartSpec) error

    // Prepare creates the working directory and returns a handle.
    Prepare(ctx context.Context, cfg Config, run RunInfo) (Session, error)
}

type Session interface {
    // Exec runs a script (part, precheck, test, revert, backup).
    // The output is written to log line by line.
    Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error)

    // Put/Get transfer declared values and files into or out of the working directory.
    Put(ctx context.Context, name string, data []byte) error
    Get(ctx context.Context, name string) ([]byte, error)

    // Close cleans up the working directory (depending on the configuration).
    Close(ctx context.Context) error
}

type ExecRequest struct {
    Mode     Mode              // Run | Test | Revert | Backup | Precheck | DryRun
    Language string
    Code     string
    Env      map[string]string // APPROK_*, parameters, fixed env
    Timeout  time.Duration
}

type ExecResult struct {
    ExitCode int
    TimedOut bool
}

// Registration at startup (stage 1: compiled in).
func Register(typ string, factory func() Executor)
```

Go plugins are impractical. **Decided (2026-12-08):** Stage 1: executors are compiled in (registry). External executors later only if needed, then as a separate process over stdio with JSON, no gRPC.

### 10.1 `script` (local)

Starts the interpreters in the approk container (working directory below the data directory). Meant for tests, development and setups in which approk itself has the necessary rights. Every script runs through the sandbox helper (10.4).

### 10.2 `ssh`

Connects to a target over SSH. Configuration per alias: host, port, user, key file, `known_hosts` (host key verification is mandatory), wrapper path. Recommended example setup: the key is restricted to a wrapper through `authorized_keys` with a **forced command**. The wrapper checks the name (only `A-Za-z0-9._-`), forbids symlinks, sets a time limit and starts the interpreter. approk ships a reference wrapper script and instructions for it. The wrapper path and all host data are configuration.

**Decided (2026-12-08):** The code reaches the host through standard input of the SSH session. Protocol: a header with mode, run ID, part ID, language, length and env, then the code. The wrapper checks length and names, puts the code into the working directory and starts it. A shared visible directory is not used, because it would be a second delivery path next to the approval (the file could be swapped after the approval).

### 10.3 `docker` and `http` (stage 2)

`docker`: start, stop and restart containers, image and status through the Docker API (through a socket proxy, not through the raw `docker.sock`). `http`: HTTP call with template parameters and an expectation on status code or JSON path. Both also serve the live status (stage 2).

**`docker` (implemented, Proposal for the details):**

- **Endpoint:** a Docker socket proxy (`tcp://`, `http://`, `https://` or `unix://`), never the raw `docker.sock` (`approk doctor` warns). Optional TLS with CA, client certificate and key, read only from approk's configuration. The API version is negotiated through `/_ping` (1.40 to 1.57) or pinned with `api_version`. No `DOCKER_*` or proxy environment variables, no redirects.
- **Allowlist per alias:** `containers` maps each container name to its allowed operations (`start`, `stop`, `restart`, `status`); `commands` names the only commands an action can `exec` (container, argv, optional user and working directory). Nothing from a run request (parameters, environment) reaches the API.
- **Language `docker`:** the scripts of a docker part (code, `precheck`, `test`, `revert`, `backup`) are operations, one per line: `start|stop|restart|status|running|healthy|inspect <container>`, `logs <container> [lines]` and `exec <command>`. Validation checks every line against the allowlist; `${…}` is not expanded. Operations run in order and stop at the first non-zero exit; `running` and `healthy` exit with 1 when the check fails, `logs` prints the last lines (default 100, at most 1000 and 256 KiB) and `inspect` a safe subset of the details (never environment, command line or labels); a container must list them in `containers` explicitly, and a probe refuses them. `exec` with the command's exit code, and its output goes to the run log. Docker parts have no `inputs` or `outputs`. The `targets` of a docker part (its lock keys) are checked against the containers its scripts touch when the action loads: every touched container must be listed as `container:<name>`, and every `container:<name>` target must be one of them (`exec <command>` counts as the container of the configured command; targets with another prefix are not checked; a `container:${parameter}` target cannot be checked and is refused).
- **Lookup:** every operation looks the container up by name and refuses an answer with a different name (Docker also resolves ID prefixes). The requests after the lookup address the container by the full ID from that answer, so they cannot reach another container that was created with a matching ID prefix in between.
- **Dry run:** `start`, `stop`, `restart` and `exec` only report the plan and the current state (an `exec` on a stopped container fails); the checks, `logs` and `inspect` run.
- **Time limit:** the part timeout bounds the API calls. The Docker API cannot stop an `exec`; on timeout or cancellation approk stops waiting and says so in the log.
- **Approval view:** each script of a docker part lists what it will do with the configured details (container, operation, argv, user, working directory).
- **Binding:** the alias configuration is the part's configured isolation (4.7); a change closes open approvals as `stale`.
- **Not in the first version:** one-off containers (`docker run`): choosing image, mounts, networks, capabilities and user needs an allowlist larger than the rest of the executor. Also no image pull, log following, `kill`, `pause` or removal.

**`http` (implemented, Proposal for the details):**

- **Target:** `base_url` (`http://` or `https://`, no credentials, query or placeholders) fixes the origin and path prefix of every request. TLS certificates are always verified, optionally against a configured CA, with an optional client certificate. No proxy environment variables. Redirects are not followed by default; with `follow_redirects` only to the same origin or `redirect_hosts`, never from https to http, and without the configured headers on another origin. `approk doctor` and the start-up log warn about an `http://` base URL.
- **Allowlist per alias:** `requests` names the only requests an action can send: method, path, query, headers, a JSON or form body, and the expectation (`expect.status`, default any 2xx; `expect.json` with `equals` or `exists` on a simple JSON path). `read_only` marks a GET or HEAD that is also sent in dry runs.
- **Parameters:** `${name}` placeholders in path, query values, form values and JSON strings take the action parameter `name`. Path values are one escaped segment (empty, `.`, `..`, `/` and `\` are refused), query and form values are encoded, JSON values are strings. Headers have no placeholders.
- **Secrets:** header values from approk's environment (`env`) or a file (`file`), read at startup, never shown; the approval view names the source, and the run log masks a repeated value.
- **Language `http`:** the scripts of an http part are `call <request>` lines. A call exits with 0 when the response matches the expectation and 1 when not; transport errors fail the part. Http parts have no `inputs` or `outputs`.
- **Limits:** `connect_timeout` for connecting, the part timeout for all requests, response headers up to 64 KiB, bodies up to `max_response_bytes` (default 64 KiB, at most 1 MiB).
- **Approval view and binding:** as for `docker`: each script lists the requests with method, URL template, body, headers (secrets by source) and expectation; the alias configuration without secret values is the part's configured isolation (4.7), and a change closes open approvals as `stale`.
- **Later:** this executor is the basis for actions that only carry an approval to another system (a grant through a signed request or callback); not in this version.

**`mcp` (implemented, Proposal for the details):** calls fixed tools on one MCP server over Streamable HTTP as an approved part. approk is only an outbound client: it declares no client capabilities (no sampling, roots or elicitation), and nothing is ever approved over MCP. Details in `docs/mcp-executor.md`.

- **Target:** `url` (`http://` or `https://`, no credentials, query, fragment or placeholders) is the endpoint; every request goes to exactly this URL. TLS, `connect_timeout`, `headers` (plain or secret from `env`/`file`) and the proxy rules are those of `http`. Redirects are refused. No standalone event stream and no reconnects. `approk doctor` and the start-up log warn about an `http://` URL.
- **Allowlist per alias:** `calls` names the only tool calls an action can make: `tool`, `arguments` (a map; `${name}` placeholders in string values only), `read_only` (also made in dry runs and allowed in probes) and the expectation (`expect.json` with `equals` or `exists` on the structured result, or on the text result parsed as JSON; `expect.text_contains`). A result with `isError` always fails the call.
- **Parameters:** values are inserted as JSON strings. When a placeholder is the whole string and the tool's input schema asks for `integer`, `number` or `boolean` there (and not `string`), a value that is exactly such a literal is inserted with that type. Argument names, tool and URL have no placeholders.
- **Tool schema check:** when a run is requested, approk lists the server's tools and checks that every tool of the action exists and that the arguments with the request's parameters match its input schema (JSON Schema, no remote references); a mismatch refuses the request, an unreachable server only adds a warning. Before every script approk checks all its calls again and calls nothing when one fails. Secret parameter values are masked in these errors.
- **Language `mcp`:** the scripts of an mcp part are `call <name>` lines, run in one MCP session. A call exits with 0 when the result matches the expectation and 1 when not; transport, protocol and schema errors fail the part. The run log shows the text and structured content of each result. Mcp parts have no `inputs` or `outputs`.
- **Limits:** `connect_timeout` for connecting, the part timeout for the whole session, response headers up to 64 KiB, each response up to `max_response_bytes` (default 256 KiB, at most 1 MiB; also for the tool list).
- **Approval view and binding:** as for `http`: each script lists the calls with tool, URL, argument template, headers (secrets by source) and expectation; the alias configuration without secret values is the part's configured isolation (4.7), and a change closes open approvals as `stale`.
- **Not in this version:** OAuth to the MCP server, the stdio and SSE transports, resources and prompts, and anything that unlocks or approves through an MCP gateway.

### 10.4 Sandbox of the `script` executor

**Decided (2026-12-08):** Scripts of the `script` executor never run with approk's own access to its files. Two layers protect the data directory, the database, the archive, the secret key and the SSH keys:

1. **Separate user** (works on every kernel). `sandbox.run_as` is `auto` (default), `none` or `UID:GID`. With `auto` and approk running as root, scripts run as `10001:10001` (the image has the user `approk-run`); approk sets the user, group and an empty supplementary group list when it starts the process. approk's files stay private to root (umask `077`, data directory `0700`, data files `0600`, archive `0700`); only the work root is searchable for the script user (`0711`), and it belongs outside the data directory (`work_dir`; with the default work root inside it, the data directory itself stays `0711` and approk warns). In the work directory `in/`, `files/` and `code/` are readable, `out/` and `tmp/` belong to the script user, `pids/` and `logs/` stay private. An explicit `UID:GID` while approk does not run as root is a startup error; `auto` without root keeps the same user and logs a warning.
2. **Landlock** (when the kernel offers it). approk re-executes itself as `approk sandbox-exec`, applies a Landlock rule set and then executes the interpreter. The ABI is detected at runtime with `landlock_create_ruleset(…, LANDLOCK_CREATE_RULESET_VERSION)` at startup, in `approk doctor` and before every script. Profiles per executor (`sandbox:`):
   - `none`: no Landlock rules.
   - `workdir` (default): read the system directories (`/bin`, `/sbin`, `/usr`, `/lib`, `/lib64`, `/etc`), a few device files, `sandbox.read_paths` and the run's work directory; write `out/` and `tmp/` of the work directory and `sandbox.write_paths`. The work directory itself, `in/`, `files/` and `code/` stay read-only, so a script cannot rename or replace them. Nothing else, in particular not `/proc`, the data directory, the archive, the keys or other work directories.
   - `readonly`: like `workdir`, but `sandbox.write_paths` are not writable.
   - Entries of `sandbox.read_paths` and `sandbox.write_paths` may be directories or files; missing paths are skipped and `approk doctor` warns.
   - `network: deny` blocks TCP bind and connect from ABI 4 and UDP from ABI 10. Below ABI 4 the rule is reported as not enforced, and `sandbox.required: true` refuses the part. `sandbox: none` with `network: deny` is a configuration error.
   - From ABI 6 signals and abstract unix sockets are scoped to the sandbox. Pathname unix sockets are limited only from ABI 9.

3. **Work directory access by approk.** approk opens each work directory as an `os.Root` and refuses symbolic links and non-regular files when it writes inputs and code, reads `out/` or `pids/` and removes the directory, so a script cannot redirect approk outside its run, whatever user it runs as.
4. **Processes and limits.** The helper has two stages: a supervisor that is a child subreaper (`PR_SET_CHILD_SUBREAPER`), not dumpable and not under Landlock, and a second stage that applies Landlock and the resource limits and executes the interpreter. The supervisor keeps the user that started the helper (approk's own, root in the container); only the second stage drops to the script user (group, empty supplementary groups, user) before Landlock and the interpreter start, so the script cannot signal the supervisor at any Landlock ABI. Without a separate script user both share a user and only Landlock ABI 6 (scoped signals) protects the supervisor: `sandbox.required: true` then refuses script parts below ABI 6 with a Landlock profile, `approk doctor` warns, and if the supervisor ends without reporting the script's exit approk kills the process group and fails the run. When the script exits, times out or is canceled, the supervisor stops every remaining descendant, also those that left the process group with `setsid`: `SIGTERM`, then `SIGKILL` after `limits.kill_grace`. approk sends the process group `SIGKILL` if the helper has not ended a short margin after that. `sandbox.limits` sets soft and hard `RLIMIT_NPROC` (`processes`, default 512 with a separate user, otherwise none), `RLIMIT_NOFILE` (`open_files`, default 1024) and `RLIMIT_FSIZE` (`file_size_mb`, default none); `0` means the default, `-1` no limit. There is no CPU limit; the part timeout bounds the run time.

`sandbox.required` (default `false`) decides what happens without Landlock: `false` runs the script with the separate user only and records "landlock unavailable: files and network NOT enforced"; `true` refuses the part with a clear error before the script starts. The default is `false` so that a kernel without Landlock does not stop every script that a separate user confines; startup and `approk doctor` warn about it. **Fail closed (decided 2026-12-09):** when the kernel has no Landlock **and** there is no separate script user, nothing confines the script at all; the part is then refused whatever `sandbox.required` says, and the approval view shows the refusal beforehand. `sandbox.allow_unconfined: true` (default `false`, part of the configured isolation and of the `binding_hash`) runs such scripts anyway, for hosts where the container or machine around approk is the isolation. Profile `none` is an explicit choice and not refused.

The helper reports what it enforced over a pipe before it executes the script. approk stores this effective sandbox per part (`run_parts.sandbox`) and shows it in the run view and the part log; the approval view shows the configured isolation. If the helper does not report, approk kills the process group and fails the part. `approk doctor` prints the ABI, the features it enforces, the script user, a probe run per `script` executor and warnings (same user as approk, Landlock missing, network rule not enforced, protected paths inside read paths or readable by the script user).

Not covered: the `ssh` executor (the target confines scripts, e.g. with the wrapper), concurrent runs share the script user (Landlock separates their work directories, the user alone does not; `processes` counts all runs together), memory, total disk usage and CPU time (use container limits), and the Docker default seccomp profile is assumed to allow the Landlock system calls.

### 10.5 Live status (stage 2)

Fixed actions from YAML files show the current state of their target next to them (action list and action page).

- **Probes:** an executor alias of type `docker`, `http` or `mcp` defines `probes` (name, optional `title`, `code`, `timeout` default 5 s and at most 30 s, `cache` default 15 s, 5 s to 1 h). An action lists them in `status: [alias/probe]` (at most 6). Probes are operator configuration; clients cannot add them, and `status` in a submission is refused. `status` is not part of the action version or the code hash.
- **Read-only:** the code of a probe may only contain checks: for `docker` `status`, `running`, `healthy`; for `http` `call` of requests with `read_only: true` that use no parameters; for `mcp` `call` of tool calls with `read_only: true` that use no parameters. This is checked when the executor is created and before every run. A probe needs no approval, uses no run, archive or audit entry, and never changes a target.
- **States:** `ok` (all checks passed), `failed` (shown as "not ok": a check said no), `unknown` (error, time limit, shutdown; with the reason). Detail text is the check's log without the request, connection and tool call lines, cleaned of control characters and cut at 300 characters; secrets of the `http` and `mcp` executors never appear in it.
- **Load limits:** one run per probe at a time, shared by all callers; a result (also a failed one) is reused for `cache`; a refresh request replaces results only older than 5 s; at most 4 probes run at once.
- **UI:** the pages show the last known result at once and never wait for a target. A script asks `GET /probes/<alias>` (signed-in users, all probes of that alias that actions list, `{alias, probes: [...]}`, JSON, no store) once per alias, and `GET /probes/<alias>/<probe>` returns one probe; the script repeats every 30 s while the page is visible, and the action page has a "Check again" button (44 px touch target). States are always words, with a mark, never colour alone.


## 11. Storage, archive and audit

### 11.1 SQLite

All approvals, runs, part states, clients, users, the audit log, and saved actions with all versions and storage reviews (3.1) live in one SQLite database in the data directory (WAL mode, **Proposal**: `modernc.org/sqlite`, so that the binary stays static without CGO). After a restart, open approvals and history are complete. Schema migrations are versioned.

### 11.2 Archive per run

One directory per run in the archive directory (**Proposal**: metadata in SQLite, code and logs as files):

```
<ARCHIVE>/<YYYY>/<run_id>/
  run.json               metadata, parameters (masked), states, hash
  run.log                combined view of all parts, in time order
  parts/<no>-<id>/
    code.<ext>           the executed, approved code
    run.log              output of the part
    test.log, revert.log, backup.log
```

The archive contains: code, log per part plus combined view, exit codes, test results, whether a revert happened, start and end. Ad-hoc scripts are archived after the run, not deleted. Retention: configurable. **Decided (2026-12-08):** archive 180 days, audit 1 year. The archive path is freely configurable, so that it can, for example, live on a shared folder.

### 11.3 Action files and validation

Fixed actions live as YAML in the actions directory (location configurable, backed up with the host backup). At startup and on every change (hot reload through a file watcher, plus `POST /api/v1/admin/reload`) every file is validated: number of parts, character limit, category, test and revert, executor alias, parameters, `inputs`/`outputs`, lint. **A faulty action does not block the others**: it is disabled, with the error text in the UI and in the validation list (`GET /api/v1/admin/validation`). Runs already approved with an earlier version keep their code (archived copy).

### 11.4 Audit

Append-only table: time, actor (user or client), event, run, action, details. Events include: request, validation, dry run, approval created, approved, denied, expired, part start, part end, test, revert, cancellation, login, failed attempts, token created and revoked, configuration loaded, storage submission, storage review approved, denied or expired, saved action disabled, enabled or deleted, hash mismatch before a run, run started without approval (`approval: none`), document shared for viewing. Searchable (filters by actor, action, time, state, full text through SQLite FTS5, **Proposal**) and readable through the API. **Internal background jobs** (reload, cleanup, status checks) do not appear in the history, only in the technical log of approk. Secrets and `secret` parameters never appear in the audit log.

### 11.5 Secrets in logs

Secrets from the server configuration (values from environment variables or files, marked as secret) and `secret` parameters are replaced by `***` in all logs, in the audit log and in callbacks before they are stored. Limit: altered values (encoded, split) are not detected by the masking. Scripts should only print secrets as "set/empty".

## 12. UI

Mobile-first, as a **PWA** (manifest, installable), large buttons, light and dark. The UI is embedded in the binary (Go `embed`) and needs no build server at run time. The service worker only caches the interface, no API responses (details in 12.1).

| View | Content |
|---|---|
| Sign in | user name, password, TOTP |
| **Approval inbox** | open approvals with a counter, sorted by age, client, action, category chips. Also open storage reviews, marked as "storage review" |
| **Storage review** | submitting client, action ID, version number, approval mode, parameter definitions, every part with category, executor and target, **complete code** (with `precheck`, `test`, `revert`, `backup`) and `files:`, lint notes, differences to the active version (Proposal). Buttons **Save** and **Deny** (with reason) |
| **Approval view** | client, reason, ticket, parameters, every part with title, purpose, category chip (proposed by the bot, changeable by the human), executor and target, **complete code** (wrapping, with syntax highlighting, test, revert, backup), dry-run plan, lint notes, backup switch (for `irreversible`), binding hash. Buttons **Approve** and **Deny** (with reason). For `irreversible` a second confirmation step |
| Actions | fixed actions as large buttons, by group, with source (`yaml` or `saved`) and version number. Parameter form, dry-run button. Marked "without approval" for `approval: none`, additionally "irreversible, runs without confirmation" for `irreversible` parts. For saved actions: disable, enable, delete (human only). Live status next to the action (stage 2, 10.5) |
| Runs | active runs with **live log** (Server-Sent Events), progress per part, cancel |
| History and archive | finished runs, filters, detail page with code, logs per part, tests, revert |
| Audit | search and filters |
| Documents (stage 1b) | list of shared documents; document page at its own URL with safely rendered Markdown, plain text or image (3.2) |
| Administration (admin) | users, TOTP, clients and tokens (create, revoke, permissions, callback), validation list of the actions, server configuration (read only) |

Push notifications to the phone: **Web Push for the PWA** (stage 2, 12.3). There is no native app; the installed PWA is the phone client.

### 12.1 PWA (stage 2)

- **Manifest** (`/manifest.webmanifest`, always revalidated): `id`, `name`, `short_name`, `lang`, `dir`, `display: standalone`, `start_url` and `scope` `/`, `theme_color` and `background_color`, shortcuts to the inbox, the actions and the runs, and icons: PNG 192 and 512 (`any`), a **maskable** PNG 512 (opaque, the glyph inside the safe zone) and the SVG. The PNGs are rendered from the SVGs by `contrib/make-icons.sh`.
- **iOS:** `apple-touch-icon` (180 px, opaque), `apple-mobile-web-app-capable`, `mobile-web-app-capable`, `apple-mobile-web-app-title` and `apple-mobile-web-app-status-bar-style` in every page.
- **Service worker** (`/sw.js`, always revalidated, cache `approk-ui-v<N>`): precaches only the interface (scripts, stylesheet, icons, manifest, offline page). Pages, API answers, logs and anything else that comes from the server are **never** cached or replaced; the worker does not touch non-`GET`, cross-origin or API requests.
- **Offline page:** when the network fails during a page navigation, the worker shows a static page ("You are offline") with a button to try again; it reloads on its own when the device is online again. It contains no data of the server, and a server answer (even an error or a redirect to the sign-in) is always shown as it is.
- **Update flow:** a new version is not activated on its own, so an open form or approval is not disturbed. The page shows a banner "A new version of approk is available." with a button **Reload**; only the click activates the new worker and reloads once. The page checks for updates when it becomes visible again and every hour. The first installation shows no banner.
- **Cache version:** the cache name is raised whenever a cached file changes, so installed clients load it.
- **Web Push:** the same worker shows notifications; see 12.3.

### 12.2 Request again after `stale`

An approval is closed as `stale` when the configured isolation changed before the decision (4.7). The status line says it once ("sandbox configuration changed since the request, request the run again"). On the approval page and the run page, an approver or admin gets the button **Request again**: it creates a **new request** for the same action, parameters (secret ones too), ticket and reason (with a note that names the stale run), checked and recorded under the **current** configuration. It is a new run in `pending_approval`; **it is never approved or started by this step**, and a human has to decide on it like on any request. A request that is already open for the same action and parameters is returned instead of a second one. It is refused (409) when the run is not `stale`, when the fixed action no longer exists or needs no approval any more (it can then be started from the action page), and when the ad-hoc script no longer validates. It needs a signed-in approver or admin (user session with CSRF token; API tokens of clients cannot) and is written to the audit log (`requested_again`). The old run stays `stale`.

### 12.3 Web Push (stage 2)

Approvers get a notification on their devices when an approval is waiting. Standard Web Push: VAPID (RFC 8292), encrypted payloads (RFC 8291), delivery protocol RFC 8030. The messages go to the browsers' own push services; there is no Firebase and no other account. Details and operation: `docs/push.md`.

- **VAPID key:** a P-256 key, generated on first start as `<data>/vapid.pem` (mode `0600`, created atomically) or read from `push.vapid_key_file`; an unreadable configured file stops the start. Never logged, shown or sent; the data directory and a configured file are protected from scripts. Push is off without `push.subject` or an `https://` `server.base_url`, and when `push.disabled` is set.
- **Opt-in per device:** Account → Notifications has **Enable notifications** (the permission prompt follows the tap, 44 px target), **Turn off on this device**, **Send test notification** (rate limited) and the device list with **Remove**. One user can register 10 devices; a browser profile is one device and moves to the user who registered it last. iOS and iPadOS 16.4 or later deliver only to a web app on the Home Screen; in a Safari tab the page says so and shows the steps.
- **Who and what:** admins and approvers with a device get **a new approval** and **a new storage review** (always) and, per user and off by default, **a halted run** and **a failed run** (`reverted`, `interrupted`, `queued_timeout`). Viewers and disabled users get nothing. An approval that is already decided is not announced.
- **Payload:** `{title, body (the action name), url (a local path), tag, kind, ts}`. No parameters, reasons, tickets, code, logs or secrets. The worker always shows a notification (browsers require it) and the click opens the page; it has no action buttons, fetches nothing and **never approves**: approving needs the signed-in page (9.1).
- **Delivery:** queued, never blocks a request or the engine; each delivery waits for its own slot (at most 16 requests in flight, 4 per push service, held for one request only), so a hanging push service delays only its own devices; retries on network errors, timeouts, 429 and 5xx with backoff (Retry-After honoured up to a minute); 404 and 410 remove the device; other answers are not retried. Outgoing requests: `https://` and public addresses only (checked at every connection), no proxy, no redirects.
- **Audit:** `push_subscribed`, `push_unsubscribed` (user, device, label, push service host; never the endpoint) and `push_device_removed`.
- **Not part of it:** a native app, action buttons in notifications, background re-subscription after `pushsubscriptionchange` (the page offers to enable again).

## 13. Interfaces: MCP and REST

### 13.1 MCP

Direct MCP server (official MCP Go SDK, Streamable HTTP, endpoint path placeholder `<MCP_PATH>`), authentication with the client token. Optionally approk can also be placed behind an MCP gateway that aggregates several servers. Approvals are **not** possible over MCP: MCP elicitation never decides an approval either.

Tools (each only when the client's permissions allow it):

| Tool | Purpose |
|---|---|
| `approk_list_actions` | fixed actions with description, parameters, category, approval requirement |
| `action_<id>` | every fixed action as its own tool with a typed parameter schema (when `mcp.expose`). Answers at once with `run_id`, `state`, `approval_url`. The optional parameter `wait_seconds` waits a bounded time for the result |
| `approk_run_action` | the same, generic: `{action, params, reason, ticket, dry_run}` |
| `approk_submit_script` | submit an ad-hoc action (format in section 13.3) |
| `approk_submit_action` | submit an action definition for storage (permission `submit_action`, same format as fixed YAML actions, section 5). Answers with `submission_id`, `state`, `version_no` |
| `approk_get_action_submission` | state of the submitted version (`pending`, `active`, `superseded`, `denied`, `expired`) |
| `approk_get_run` | state, parts, exit codes, test results, log path |
| `approk_get_logs` | log of a run or part (excerpt, line limit) |
| `approk_list_runs` | own runs, filter by state and action |
| `approk_get_approval` | state of the approval of a run |
| `approk_cancel_run` | cancel a run (permission `cancel`) |
| `approk_search_audit` | search the audit log (permission `read_audit`) |
| `approk_share_document` | share a document for viewing (permission `share_document`, 3.2, stage 1b). Answers with `document_id`, `view_url` |

Note (Proposal): with many fixed actions, one tool per action uses a lot of context. Per client the admin can control through `actions` which tools are visible.

### 13.2 REST (`/api/v1`)

JSON, bearer token or session cookie. Errors as JSON `{error, code, details}`.

| Method and path | Purpose |
|---|---|
| `POST /auth/login`, `POST /auth/logout` | sign in (password, TOTP) and sign out |
| `POST /me/totp`, `DELETE /me/totp` | set up or remove TOTP |
| `GET /me/push`, `POST /me/push/subscriptions`, `POST /me/push/status`, `POST /me/push/resubscribe`, `DELETE /me/push/subscriptions/{id}`, `POST /me/push/unsubscribe`, `POST /me/push/test`, `PUT /me/push/prefs` | Web Push devices and choices (user session only, 12.3) |
| `GET /actions`, `GET /actions/{id}` | actions and details |
| `POST /actions/{id}/runs` | request a run `{params, reason, ticket, dry_run}` |
| `POST /action-submissions` | submit an action definition for storage (permission `submit_action`) |
| `GET /action-submissions/{id}` | state of a storage review |
| `POST /action-submissions/{id}/approve`, `POST /action-submissions/{id}/deny` | decide a storage review (user session only) |
| `POST /actions/{id}/disable`, `POST /actions/{id}/enable` | disable or enable a saved action (user session only) |
| `DELETE /actions/{id}` | delete a saved action (soft delete, user session only) |
| `POST /runs` | submit an ad-hoc script |
| `GET /runs`, `GET /runs/{id}` | list runs, details |
| `GET /runs/{id}/logs?part=` | log; `GET /runs/{id}/stream` as SSE |
| `POST /runs/{id}/cancel` | cancel |
| `POST /runs/{id}/dry-run` | start a dry run afterwards (9.2) |
| `POST /runs/{id}/request-again` | request a `stale` run again as a new request under the current configuration; it needs a new approval (user session of an approver or admin, 12.2) |
| `POST /runs/{id}/request-revert` | request the revert of a `succeeded` run as a new run of kind `revert` that needs its own approval (approver or admin, or a client with `request_revert`; 7.4) |
| `POST /runs/{id}/revert` | start the remaining revert of a `halted` run `{plan, confirm: true}` (user session of an approver or admin, 7.2) |
| `GET /approvals` | approvals of runs and storage reviews, marked by type (users only) |
| `GET /approvals/{id}` | approval of a run (users only) |
| `POST /approvals/{id}/approve` | approve `{categories, backup, double_confirm}` (user session only) |
| `POST /approvals/{id}/deny` | deny `{reason}` (user session only) |
| `GET /audit?q=&actor=&from=&to=` | audit log |
| `POST /documents`, `GET /documents/{id}` | share a document for viewing (permission `share_document`) or read it (user session only), stage 1b |
| `GET/POST/DELETE /admin/users` | manage users |
| `GET/POST/DELETE /admin/clients`, `POST /admin/clients/{id}/rotate` | clients, tokens, permissions, callback |
| `POST /admin/reload`, `GET /admin/validation` | reload actions, validation errors |
| `GET /livez`, `GET /healthz`, `GET /version` | liveness and version (without sign-in, without details); `/healthz` is a deprecated alias of `/livez` |
| `GET /readyz` | readiness: 200 when startup finished and the database answers, otherwise 503 `{"status":"not ready"}` (without sign-in, without details) |
| `GET /metrics` | Prometheus metrics, off by default (13.4) |

### 13.4 Probes and metrics

| Endpoint | Answer |
|---|---|
| `GET /livez` | always `200 {"status":"ok"}` while the process serves HTTP |
| `GET /healthz` | deprecated alias of `/livez` |
| `GET /readyz` | `200 {"status":"ok"}` when startup finished and the database answers a ping within 2 s, otherwise `503 {"status":"not ready"}` |
| `GET /version` | `200 {"version":"…"}` |

None of them needs a sign-in, and none reveals details. The container `HEALTHCHECK` asks `/livez`.

**Metrics** in the Prometheus text format (0.0.4) on `GET /metrics`, **off by default**:
- `APPROK_METRICS_TOKEN` (min. 16 printable ASCII characters without spaces, or the file `APPROK_METRICS_TOKEN_FILE`; the file wins when both are set) turns it on at `/metrics` of the main address; scrapers send `Authorization: Bearer <token>`. Anything else is `401`, compared in constant time.
- `APPROK_METRICS_LISTEN` (`host:port`) serves `/metrics` **only** on that extra address (nothing else is served there, and the main address answers 404). The token is optional there; without one on a non-loopback address the start log warns. The address must differ from `server.listen`.
- Without either variable there is no `/metrics`.
- A bad value (short token, unreadable file, invalid address, address busy) stops the start. `approk validate` and `approk doctor` check the settings without starting the service. The token and the content of its file are never logged.

| Metric | Type | Labels |
|---|---|---|
| `approk_approval_requests_created_total` | counter | none |
| `approk_approval_requests_decided_total` | counter | `outcome`: `approved`, `denied`, `expired`, `cancelled`, `stale` |
| `approk_approval_requests_pending` | gauge | none |
| `approk_action_submissions_total` | counter | `outcome`: `created`, `approved`, `denied`, `expired` |
| `approk_action_submissions_pending` | gauge | none |
| `approk_runs_finished_total` | counter | `state`: the final state of the run |
| `approk_runs_active` | gauge | none: queued, running or reverting |
| `approk_callback_deliveries_total` | counter | `result`: `delivered`, `failed`, `dropped` |
| `approk_logins_total` | counter | `outcome`: `succeeded`, `failed`, `throttled` |
| `approk_http_requests_total` | counter | `route`: `api`, `mcp`, `web`, `static`, `probe`, `other`; `status`: `1xx` to `5xx` |
| `approk_build_info` | gauge | `version` |
| `metrics_series_dropped_total` | counter | none |

Counters count since the start of the process; gauges are read from the database on every scrape. **Labels stay small and fixed:** no user or client names, action names, run IDs, paths, addresses or secrets. Each metric keeps at most 1,000 series; the rest is dropped and counted in `metrics_series_dropped_total`. The exporter is the package `internal/metrics` (standard library only), the settings and names are in `cmd/approk/metrics.go` and `cmd/approk/metricssettings.go`.

### 13.3 Submission format for ad-hoc scripts

The same for `approk_submit_script` and `POST /runs`:

```json
{
  "title": "Short title",
  "reason": "Why, in one sentence",
  "ticket": "<TICKET_URL>",
  "params": { "name": "value" },
  "parts": [
    {
      "id": "create",
      "title": "Create container",
      "purpose": "One sentence, broadly defined",
      "category": "reversible",
      "executor": "<ALIAS>",
      "language": "bash",
      "targets": ["container:<NAME>"],
      "timeout": "120s",
      "outputs": [],
      "inputs": [],
      "code": "# --- ... ---\n...",
      "precheck": "...",
      "test":   { "run": "...", "retries": 12, "interval": "5s", "timeout": "90s" },
      "revert": { "run": "...", "test": { "run": "...", "retries": 1, "interval": "1s", "timeout": "10s" } },
      "backup": null
    }
  ],
  "dry_run": true
}
```

The server validates as for fixed actions (number of parts, character limit, required fields per category, executor allowed for ad-hoc, lint). `category` is the bot's proposal. Answer: `{run_id, state: "pending_approval", approval_url, warnings: []}`.

## 14. Configuration and deployment

### 14.1 Server configuration

One YAML file (path by flag or environment variable); secrets only through environment variables or files, not inline. Sketch (all values in `<…>` are placeholders; none of them is decided):

```yaml
server:
  listen: "<ADDRESS>:<PORT>"
  base_url: "<URL>"            # for approval_url and cookies
  trusted_proxies: []          # optional, if a proxy is in front
paths:
  data: "<DATA_DIRECTORY>"     # SQLite
  actions: "<ACTIONS_DIRECTORY>"
  archive: "<ARCHIVE_DIRECTORY>"
limits:
  parts: { max_count: <NUMBER>, soft_limit_chars: <NUMBER>, hard_limit_chars: <NUMBER> }
  part_timeout_default: <DURATION>
  part_timeout_max: <DURATION>
  run_timeout_max: <DURATION>
  max_parallel_runs: <NUMBER>
approvals: { ttl: <DURATION> }
locks: { wait_timeout: <DURATION> }
executors:
  host-ssh:
    type: ssh
    allow_adhoc: true
    host: "<HOST>"
    port: <PORT>
    user: "<USER>"
    key_file: "<KEY_FILE>"
    known_hosts: "<KNOWN_HOSTS>"
    wrapper: "<WRAPPER_PATH_ON_TARGET>"
  local:
    type: script
    allow_adhoc: false
    sandbox: workdir             # none | workdir | readonly (10.4)
    network: allow               # allow | deny
  containers-docker:
    type: docker                 # 10.3
    endpoint: "<SOCKET_PROXY_URL>" # tcp://, http://, https:// or unix://, never the raw docker.sock
    stop_timeout: <DURATION>
    containers: { "<CONTAINER>": [status, restart] }
    commands:
      "<NAME>": { container: "<CONTAINER>", command: ["<ARG>", "..."] }
sandbox:
  required: false              # refuse scripts when Landlock is missing
  run_as: auto                 # auto | none | "<UID>:<GID>"
  read_paths: []               # directories or files
  write_paths: []              # directories or files (profile workdir)
  limits: { processes: 0, open_files: 0, file_size_mb: 0 }   # 0 = default, -1 = no limit
auth: { password_hash: argon2id, session_ttl: <DURATION> }
```

### 14.2 Container

- One static Go binary, one minimal container image (the developer chooses the base and tools such as `bash`, `openssh-client`, optionally `shellcheck`, `ruff`).
- The container starts as root so that scripts can run as the separate user `approk-run` (10.4); recommended capabilities: drop all, add `CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `SETUID`, `SETGID`, `KILL`, plus `no-new-privileges`.
- Volumes: data directory, actions directory, archive directory, SSH keys and `known_hosts` (read only). Ports and paths are placeholders (`<PORT>`, `<APPDATA>`). No `docker.sock` in the container.
- Environment variables: configuration path, key for encrypting TOTP and callback secrets (`APPROK_SECRET_KEY`, Proposal), optional bootstrap credentials.
- Health endpoints: `/livez` (liveness, always 200 while the process runs) and `/readyz` (readiness: startup finished and database reachable). `/healthz` stays as a deprecated alias of `/livez`. TLS: **Decided (2026-12-08):** approk speaks HTTP and runs behind a reverse proxy; no certificate in the service. Passkeys (later versions) require HTTPS and a fixed domain.
- Backup: data directory (SQLite) and actions directory, e.g. with the host backup. For SQLite a consistent dump or `VACUUM INTO` is created first (Proposal).

### 14.3 Repository and project structure (Proposal)

Repository `WackEarl/approk`, MIT license, `SPEC.md` in the root. Layout: `cmd/approk`, `internal/{config,store,engine,executor,auth,api,mcp,web}`, `examples/`, `docs/`. Building blocks (Proposal): `net/http` from the standard library, `modernc.org/sqlite`, `golang.org/x/crypto` (argon2id), `pquerna/otp`, the official MCP Go SDK, UI as lean server-side HTML with little JavaScript.

## 15. Callbacks

Every client has its own **callback URL** (webhook). approk sends a `POST` with JSON when a run reaches a state the client needs to know about.

Events (Proposal): `approval_requested`, `approved`, `denied`, `expired`, `action_submission_approved`, `action_submission_denied`, `action_submission_expired`, `run_finished` (`succeeded`, `reverted`, `halted`, `halted_reverted`, `denied`, `expired`, `stale`, `queued_timeout`, `interrupted`, `cancelled`).

Content, **without script contents, without parameter values and without secrets**:

```json
{
  "source": "approk",
  "event": "run_finished",
  "run_id": "…",
  "action": "set-log-level",
  "kind": "fixed",
  "title": "Set the log level",
  "ticket": "T-17",
  "reason": "debugging the proxy",
  "state": "reverted",
  "started": "2026-12-08T02:30:00Z",
  "finished": "2026-12-08T02:31:12Z",
  "parts": [
    { "id": "set-value", "category": "reversible", "state": "reverted",
      "exit_code": 0, "test_passed": true, "reverted": true },
    { "id": "restart", "category": "safe", "state": "failed",
      "exit_code": 1, "test_passed": false, "reverted": false }
  ],
  "run_url": "<BASE_URL>/runs/<run_id>"
}
```

`title`, `ticket` and `reason` are those of the run. A client can also get the last lines of the run log (`log_tail`, masked like every log) when `callbacks.clients.<client>.log_lines` is set in the configuration (0 = off, at most 200). A client can also limit its callbacks to some events with `callbacks.clients.<client>.events` (empty = all; unknown names are a configuration error).

A callback failure never changes the result of the run. Retries with backoff (Proposal: 5 attempts), result in the audit log. **Decided (2026-12-08):** signature in the header `X-Approk-Signature: t=<unix>,v1=<HMAC-SHA256(secret, t + "." + body)>`, so that retries can be recognized; additionally a delivery ID and a time limit. Instead of `log_path` the callback contains a `run_url` to the UI. The callback URL is `https` (or `http` inside the LAN); redirects are not followed (SSRF). **Decided (2026-12-10):** per client an optional fixed `Authorization: Bearer <token>` header in addition to the signature; the token comes from an environment variable or a file named in `callbacks.clients.<client>` (`bearer_token_env` / `bearer_token_file`), never from the configuration file or the database, and is never logged, audited or shown.

## 16. Security

- **Approval is the main control.** Ad-hoc code runs on the target with the rights of the executor, which can be far-reaching (for example root). Therefore the human sees the complete code, the categories and the plan before anything runs. The preview must never be shortened.
- **Binding to the code:** hash over code and parameters, execution only from the archived copy, hash check before every part (4.7).
- **Bots cannot approve,** cannot change the category and cannot confirm their own approval. Double confirmation is done by a human.
- **No shell strings from parameters:** parameters only as environment variables, validated by type.
- **Tokens** stored only as hashes, revocable one by one, with minimal permissions per client. Passwords with argon2id. TOTP and callback secrets stored encrypted.
- **Web:** `HttpOnly`, `Secure`, `SameSite=Strict`, CSRF protection, strict Content Security Policy, login rate limit.
- **Local scripts:** the `script` executor runs scripts as a separate user and, when the kernel offers it, under Landlock (10.4), so a script cannot read approk's database, secret key, SSH keys or process environment. Without Landlock only the separate user protects these files, and `approk doctor` says so.
- **SSH:** host key verification mandatory, forced-command wrapper with name check, symlink block and time limit, keys read-only in the container.
- **Protected paths:** whether bots may read or write certain drives or paths is up to the operator. approk does not enforce this technically (a script with the executor's rights could read them). The control is the approval: the human sees every path in the code. **Decided (2026-12-08):** There is a general, configurable list of path patterns (`ui.warn_paths`), empty by default. A match produces a warning in the approval view and an audit entry, not a block.
- **Wrong category:** without a deny list (owner's decision), a part wrongly classified as `safe` is only noticed by the human or after the run. Countermeasures in the first version: note in the approval view (section 8) and audit.
- **Saved actions:** a bot can submit a definition that, after a single review, runs permanently as a fixed action. Countermeasures: every version needs its own storage review with complete, never shortened code; the active version is bound to `code_hash` and `version` and checked before every run; deleting and disabling only by a human in the UI; audit for submission, decision and state changes; limit of open approvals per client (3.1).
- **`approval: none`:** runs of fixed and saved actions with `approval: none` run without a human, even with `irreversible` parts. For YAML actions only whoever maintains the file sees the code; for saved actions the human reviews it once in the storage review. Countermeasures: `none` only with restricted parameters (fixed list of values or a strict, anchored pattern, 4.6), check of the pinned `code_hash` before every run, marking in the UI, an audit entry for every run without approval, rate limit and cooldown per action.
- **Document view:** shared documents are not executable but may contain harmful HTML. Countermeasures: HTML sanitizing when rendering, strict Content Security Policy, signed-in users only (3.2).
- **Dry run before approval** runs unreviewed code (9.2); its plan is labelled as reported by the script: for ad-hoc scripts therefore only through the button after review (18, item 3).
- **Denial of service:** rate limits, limit of open approvals per client, upper limits for code size, number of parts and logs (Proposal: log size per part limited, then truncated with a note).
- **Retention:** archived code and logs may contain sensitive content. Access only for users and for clients with read permission.

## 17. Stage plan

**Decided (2026-12-08):** Stage 1 is split into two steps.

**Stage 1a** (core):
- Login: local users with passwords, API token per client with permissions
- Action model: fixed actions (YAML) and ad-hoc scripts, configurable upper limit of parts (`parts.max_count`), character limit, `files:`, categories `reversible`, `irreversible`, `safe`
- One approval per action with code preview, deny, double confirmation for `irreversible` (except with `approval: none`), binding through `code_hash` and `binding_hash`
- Tests with retries, revert, backup, time limit per part, lock per target, dry run
- SQLite, archive, searchable audit log
- REST API and MCP server (generic tools, without one tool per fixed action)
- Executors `script` and `ssh`
- Rate limit, cooldown, YAML validation with hot reload
- Mobile web UI as a PWA (approval inbox, approval view, actions, runs, audit)
- "Save action": saved actions from clients with the permission `submit_action`, storage review, versions in SQLite, disabling and deleting by a human (3.1)
- `approval: none` for all categories for fixed and saved actions, with restricted parameters (4.1, 4.6)

**Stage 1b** (rest of stage 1):
- MCP tools per fixed action (`action_<id>`)
- Live log through Server-Sent Events
- Callbacks
- TOTP
- Document view (read only): documents from clients with the permission `share_document`, own URL for signed-in users (3.2)

**Stage 2:**
- Executors `docker`, `http` and `mcp` (all implemented)
- Live status next to fixed actions (implemented, 10.5)
- PWA polish (implemented, 12.1) and the button "Request again" for `stale` runs (implemented, 12.2)
- Button "Start remaining revert" (implemented, 7.2)
- Web Push for the PWA (implemented, 12.3). There is no native app: the installed PWA is the phone client.

External executor processes come only if needed, in a later stage (section 10).

**Later versions (outlook, not planned):**
- **Webhook triggers for fixed actions:** one endpoint per fixed action accepts calls from outside; the sender identifies itself by signature (HMAC) or by a secret in the URL. Parameters come from the body through a JSON path mapping; the body can be passed to the action as a file. With `approval: none` the parameters stay restricted (4.6).
- **File share:** simple upload and download with share links with expiry date, size limits and sign-in, building on the document view (3.2).
- **OIDC and passkeys (WebAuthn):** after stage 3 at the earliest (decided 2026-12-08).

## 18. Decisions on the open points

All points were settled in the review and approved by the owner on 2026-12-08.

1. **Character limit – decided:** soft 6,000, hard 10,000 characters per part. Comments and heredocs count. The same limit applies to `revert`, `backup`, `test` and `precheck` (6.3).
2. **`files:` – decided:** yes, in stage 1, lean: size limit (Proposal: 1 MiB per file), fully visible in the approval view, included in the `code_hash` (6.3).
3. **Dry run before approval for ad-hoc code – decided:** no automatic dry run before approval for ad-hoc scripts, not even with the permission and alias allowance. Only the button "Start dry run" after the code has been reviewed. For fixed actions from the admin it runs automatically (9.2).
4. **Code delivery over SSH – decided:** through standard input with a header (mode, IDs, language, length, env), no shared visible directory (10.2).
5. **Executor extension – decided:** compiled in through a registry in stage 1. External processes later only if needed, over stdio with JSON, no gRPC (10).
6. **Revert after `halted` – decided:** stop at the irreversible part. The button "Start remaining revert" comes in stage 2 (implemented, 7.2). In stage 1 the exact message was enough; reverting was done through a new ad-hoc script with approval.
7. **Cancellation and restart – decided:** SIGTERM, after 10 s SIGKILL, then revert. With SSH the whole process group on the target is terminated. The wrapper writes a PID file so that the UI shows for `interrupted` runs whether the process is still running. No automatic resume (7.2).
8. **Approval deadline and resubmission – decided:** `approvals.ttl` default 24 h. Dedup instead of `superseded`: an identical open request returns the existing run (9.1).
9. **`approval: none` for fixed actions – Decided (2026-12-08):** `none` is allowed for fixed actions (YAML and saved) for all categories (`safe`, `reversible`, `irreversible`). Condition: every parameter is limited to a fixed list of values or a strict, anchored pattern, no free text; otherwise validation refuses (4.6). Ad-hoc scripts always stay `required`. With `none` there is no approval and no double confirmation; `irreversible` parts then also run without confirmation. This is the owner's explicit decision, and the UI marks such actions clearly (4.1, 8).
10. **Roles and password recovery – decided:** roles `admin`, `approver`, `viewer`. One user is enough to start with. Password reset only on the command line in the container (`approk user reset-password`); recovery codes only for TOTP.
11. **Lint – decided:** syntax errors block. `shellcheck` and `ruff` always stay warnings. Headings per block are not enforced, only a hint (6.1, 6.5).
12. **Note on conspicuous patterns in `safe` parts – decided:** as a note without blocking, with a short configurable pattern list (8).
13. **Path warning for protected paths – decided:** general, configurable list `ui.warn_paths`, empty by default. Warning in the approval view and an audit entry, no block (16).
14. **Retention – decided:** archive 180 days; delete the working directory after the run, for `reverted`, `halted` and `interrupted` after 7 days. Audit 1 year. Everything configurable.
15. **TLS – decided:** in stage 1 only HTTP behind the reverse proxy, no certificate in the service (14.2).
16. **Callback signature and events – decided:** `X-Approk-Signature: t=<unix>,v1=<HMAC-SHA256(secret, t + "." + body)>`, delivery ID and time limit. Event list as in section 15. A `run_url` instead of `log_path`. Callback URL only `https` (or `http` inside the LAN), no redirects.
17. **Schema and libraries – decided:** `modernc.org/sqlite` (without CGO), migrations as embedded, numbered SQL files with a small routine of our own, UI with `html/template` and little JavaScript, image on Alpine with `bash`, `openssh-client`, optionally `shellcheck`, multi-arch `amd64` and `arm64`.
18. **Name and namespace – decided:** repository `WackEarl/approk`, Go module `github.com/WackEarl/approk`, binary `approk`.
19. **Save action – Decided (2026-12-08):** clients with the permission `submit_action` submit action definitions; after a storage review by a human they are stored as fixed, versioned actions bound to `code_hash`. Every new version needs a complete storage review; until then the old one stays active. Saved actions live in SQLite, not in the actions directory. Deleting only by a human in the UI (3.1). Stage 1a.

## 19. Success criterion (stage 1)

approk runs as a container. Fixed actions from YAML and ad-hoc scripts are requested over MCP and REST. A request that needs approval appears in the mobile web UI with client, action, parameters, parts, categories and complete code. A human approves or denies. Tests, revert, dry run, locks, archive, callback and audit work.

Acceptance criteria for stage 1 (**Proposal**):

- An ad-hoc script can be submitted, reviewed in the approval view and approved; run, archive and callback are correct.
- A deliberately failing part triggers the revert.
- An `irreversible` part stops the way back with an exact message.
- Deny works.
- A restart of approk does not lose any open approval.
- A client submits an action definition for storage; it appears as a storage review with complete code, is approved and can then be started as a fixed action. A new version of the same `id` needs a new storage review; until then the old version runs.
- `approval: none` is accepted for all categories with restricted parameters and refused with free text; the UI marks such actions.

## 20. Tests

**Decided (2026-12-08):**

- **Sandbox:** real Landlock tests run where the kernel supports it and are skipped with the reason otherwise (CI requires them). They cover both profiles, the network rule against a local listener and a regression test: a script cannot read a private key file or `/proc/<approk>/environ`, while a control run without sandbox can. The same regression runs as root with the separate user and Landlock turned off. Without Landlock, `sandbox.required` refuses before the script starts. Weakening the isolation after an approval stops the run.
- In tests the engine runs against a **fake executor** that dictates exit codes, output, timeouts and cancellations, without real processes or SSH.
- **Table tests** for the engine cover: life cycle and state transitions, order of the revert, stop at the `irreversible` part (`halted`), skipped part with failed test (no revert), locks per target, dedup of open approvals, and `code_hash` and `binding_hash` (also after the human changes the category or the backup choice).
- Validation of the action YAML and the ad-hoc format with example files, including the examples from section 5.
- The `ssh` executor is tested against a local SSH server in a test container, including the wrapper, process-group cancellation and the PID file.
- The `docker` executor is tested against a fake Docker API (allowlist refusal, exact name lookup, timeout, cancellation, error mapping, dry run, API version negotiation, unix socket and TLS, and that no request value changes container or command) and, in CI, against a real Docker Engine behind a socket proxy. The tests cover the review findings D1 (action by the inspected container ID, also after a recreate; exact name), D2 (a hanging ping does not block other runs), D3 (warnings for the raw socket and for unencrypted endpoints, in `approk doctor` and in the start-up log), D4 (`targets` against the code), D5 (truncated exec stream), D6 (quoted `work_dir`) and D8 (the example marks `restart` as irreversible).
- Every bug fix gets a regression test that fails without the fix and passes with it.
- **Saved actions:** a submission without the permission `submit_action` is refused. A submission appears as a storage review in `pending` and cannot be started before that. After approval the version is active and bound to `code_hash`. A new submission with the same `id` creates a new version with its own storage review while the old one stays active; denying or expiring the new version leaves the old one active. An `id` of a YAML action is refused on submission; a YAML file created later with the `id` of a saved action is disabled. Disabling, enabling and deleting only work with a user session, not with a client token. A tampered saved version (differing `code_hash` or `version`) does not start and produces an audit entry. Open storage reviews survive a restart.
- **`approval: none`:** for `safe`, `reversible` and `irreversible`, `none` is accepted when all parameters are restricted, and refused for a free `string` without `pattern`, for an unanchored or arbitrary pattern and for ad-hoc scripts. A run with `approval: none` and an `irreversible` part runs without approval and without double confirmation and gets an audit entry.
- **Document view (stage 1b):** a submission without the permission `share_document` is refused. A document is visible through its URL only to signed-in users and appears in the list. Markdown with `<script>`, event handlers or `javascript:` links is sanitized; external images are not loaded. A document above the size limit is refused. Neither a run nor an approval is created, and there is an audit entry.
