# Action reference

An action is a named, reviewable sequence of **parts**. Fixed actions are YAML files in the actions directory (`paths.actions`, one action per file, subdirectories allowed). The files are loaded at start and reloaded when they change; `approk validate` checks them without starting the server. A complete example is [`examples/templates/set-log-level.yaml`](../examples/templates/set-log-level.yaml), the smallest one is [`examples/quickstart/actions/hello.yaml`](../examples/quickstart/actions/hello.yaml). An empty actions directory gets the [example actions](deployment.md#example-actions) at start. The design behind it is in [SPEC.md](../SPEC.md#5-action-yaml).

Unknown keys are rejected on purpose, so a typo cannot silently turn a safety setting off.

## Action fields

| Field | Required | Meaning |
| --- | --- | --- |
| `id` | yes | Name of the action: lowercase letters, digits and `-`, up to 64 characters, starting with a letter or digit. |
| `title` | yes | Short title shown in the approval and in the lists. |
| `description` | no | Longer text for people and for bots that list the actions. |
| `group` | no | Group name. A client's permission can name a group (`group:maintenance`) instead of single actions. |
| `approval` | no | `required` (default): a person approves every run. `none`: runs without approval, only with restricted parameters (see below). `disabled`: the action cannot be run; an open approval of it ends as `stale` and an approved run that has not started yet halts. |
| `params` | no | Typed parameters, see [Parameters](#parameters). |
| `env` | no | Fixed environment values for all parts (not secret: the approver sees names and values). Names are uppercase (`CONFIG_FILE`); names that change how interpreters or the loader behave are refused, and so is a value with an invisible or control character other than a line break and a tab (the list is in SPEC 16). |
| `files` | no | Files shipped with the action, see [Files](#files). |
| `parts` | yes | The steps, 1 to `limits.parts.max_count` (default 5), see [Parts](#parts). |
| `rate_limit` | no | `{max: N, per: 1h}`: at most N runs of this action per period, counted per client and in total. Beyond it a request is refused (HTTP 429) and recorded in the audit log. |
| `cooldown` | no | Minimum time between two runs of this action (per client and in total), for example `2m`. |
| `mcp` | no | `{expose: false}` keeps the action out of the MCP tool list. It is exposed by default. |
| `display` | no | What the pages, the inbox and notifications show of a run at the top: its title, the bot that asked, and key values. See [Display](#display). |
| `status` | no | Live status probes shown next to the action, as `alias/probe` of an executor configuration (at most 6). They are not part of the approved code. See [Live status](live-status.md). |

## Parts

A part is one step. Every part, and its `precheck`, `test`, `revert` and `backup`, runs as its **own process** through its executor. State between parts passes only through declared outputs and inputs.

| Field | Required | Meaning |
| --- | --- | --- |
| `id` | yes | Lowercase letters, digits, `_` and `-`, unique in the action. |
| `title`, `purpose` | yes | What the part does and why. Both are shown to the approver. |
| `category` | yes | `safe`, `reversible` or `irreversible`, see [Categories](#categories). |
| `executor` | yes | Alias of an executor in the server configuration. |
| `language` | yes | `bash`, `sh` or `python` for `script` and `ssh` executors. The `docker`, `http` and `mcp` executors have their own fixed language (`docker`, `http`, `mcp`); see their guides. |
| `code` | yes | The code. Limits: `limits.parts.soft_limit_chars` (warning) and `hard_limit_chars` (refusal), counted in characters. |
| `targets` | no | What the part touches, for the approver, for example `file:${CONFIG_FILE}` or `container:${container}`. `${name}` stands for a parameter or an `env` value. |
| `inputs` / `outputs` | no | Values passed between parts. A part writes each declared output as a file `$APPROK_OUT/<name>`; a later part lists it under `inputs` and reads the path in `$APPROK_IN_<NAME>`. Output names are unique in the action, and a part never lists its own output as input. |
| `timeout` | no | Time limit of `code`. |
| `restarts_approk` | no | `true` if the part stops approk itself, for example a self-update. `ssh` and `docker` executors only, and a `test` is required. See [A part that restarts approk](#a-part-that-restarts-approk). Shown to the approver and part of the approval binding. |
| `precheck` | no | Exit 0 means "already done": the part is skipped, the test still runs. A skipped part is never reverted. |
| `test` | see below | `{run, retries, interval, timeout}`: checks the effect, not only the exit code. Exit 0 passes; failed attempts are repeated up to `retries` at `interval`, within `timeout`. |
| `revert` | see below | `{run, timeout, test}`: undoes the part. Needs its own `test`. |
| `backup` | optional | `{run, timeout, test}` for `irreversible` parts: runs before the first change, and the part does not start if it fails. The approver can turn it off. |
| `dry_run` | no | `true` lets the part take part in a dry run: its `code` then runs **before the approval** with `APPROK_DRY_RUN=1` and must only print what it would do. Without the key, or with `false`, a dry run leaves the part out and says so in the plan. Set it only when the code reads `APPROK_DRY_RUN`; validation warns about a script that does not (the `docker`, `http` and `mcp` executors take care of it themselves). |

### Categories

The client (or the file author) proposes the category; the approver confirms or changes it in the approval.

| | `safe` | `reversible` | `irreversible` |
| --- | --- | --- | --- |
| Meaning | changes nothing that would have to be changed back | can be undone with an attached revert | cannot be undone, or only with great effort |
| `test` | optional (the exit code of `code` is the result) | required | required |
| `revert` | not needed | **required**, with its own test | forbidden |
| `backup` | not needed | not intended | optional, can be turned off at approval |
| Approval | once | once | once, plus a second confirmation by a person |

The category of an action is the strictest of its parts. If a part fails, the parts that changed something and can be reverted are reverted in reverse order; an `irreversible` part stops the way back (the run ends `halted`).

### A part that restarts approk

An action can update approk itself. Mark the part that stops approk with `restarts_approk: true`:

```yaml
- id: update
  title: Update approk
  purpose: Pull the new image and restart the container.
  category: reversible
  executor: host-ssh
  language: sh
  restarts_approk: true
  code: |
    docker compose pull approk && docker compose up -d approk
  test:
    run: curl -fsS http://127.0.0.1:8080/status | grep -q '"version":"1.2.3"'
    retries: 30
    interval: 5s
    timeout: 10s
  revert: { run: "...", test: { run: "..." } }
```

What happens:

1. The approval shows "Restarts approk itself".
2. Before the code starts, the part gets the state `awaiting_restart`. When approk is shut down by the restart, the run goes to `restarting` (not `interrupted`), and the exit code of the restart command is not evaluated. Output of the restart command after that point is not collected.
3. When approk starts again it resumes the run: it reconnects to the target, runs the `test` of this part (with its retries), then runs the remaining parts and ends the run as usual.
4. If the test fails, the normal revert path applies. If approk is not back, or the test does not pass, within `limits.restart_wait` (default 5 minutes, see [deployment](deployment.md)), the run ends `interrupted` and its locks stay, as for any interrupted run. A restart normally takes seconds to a minute; raise the setting for slow hosts.

Rules and advice:

- Ready-made examples: [`restart-approk`](../examples/actions/restart-approk.yaml) for the `docker` executor and [its ssh variant](../examples/templates/ssh-host-root/restart-approk.yaml) for an `ssh` executor on the Docker host (see [ssh executor](ssh-executor.md#actions-for-the-approk-container-through-ssh-host-root)).
- A restart is allowed in any part. Put it **last** in `code`; what runs after the restart in the same script is not seen.
- **The test must prove the new instance**, for example a changed version or a short uptime. A test that also passes on the old instance defeats the purpose: it is the only thing that decides success.
- The resumed run executes exactly the approved parts. approk checks the binding hash again before every part. On a mismatch the run is `halted` **without any revert**: the archived revert scripts would run against a configuration that was not approved. The parts that changed something are marked `not_reverted`, and a person decides about the remaining revert (which checks the binding again). A self-update that changes how the hash is computed therefore halts the run: keep the binding stable between the two versions.
- A second flagged part later in the run starts a new wait; the deadline begins again. The same happens when approk is stopped again while the test after the restart runs.
- With the `ssh` executor, the script keeps running on the target while approk is down. After the restart approk first waits (within `limits.restart_wait`) until it has ended, and only then runs the test, the later parts and the cleanup. The test still has to tell the new instance from the old one: it may run while approk answers again but before the update is complete in your sense.
- With the `docker` executor, approk keeps the restart request alive while it shuts down, but whether the Docker daemon completes it is Docker's behaviour. The `ssh` executor is the safer choice: the script runs detached on the target and survives the shutdown. The `docker` executor has no outputs, so nothing is read back after the restart. In practice `docker restart approk` often ends with approk being killed when its shutdown timeout is over; the run is then recognised at the next start (audit `restarting` appears then, not before).
- The wait starts when approk stops. If approk was killed hard and could not record that, it starts at the next start instead: the upper bound is then `restart_wait` after approk came back.
- A run in `restarting` can be cancelled over the API and MCP (`POST /runs/{id}/cancel`, `approk_cancel_run`). It ends `interrupted` and its locks stay until a person releases them, because the restart code may still run on the target. The Cancel button of the run page does the same and says so next to it.
- If the run is given up (approk not back, or the test not passing within `limits.restart_wait`), it ends `interrupted` and the part stays `awaiting_restart`: whether the restart code ran to its end is not known.
- Only `code` can restart approk. If the *revert* script of a part restarts approk, the run ends `interrupted` as before: the shutdown stops the revert, and no run waits for it.
- A dry run leaves the restart code out unless the part has `dry_run: true`, and a shutdown during a dry run is never treated as a restart.

### Environment of a part

| Variable | Content |
| --- | --- |
| `APPROK_WORKDIR` | Working directory of the run (`$APPROK_WORKDIR/files/` holds the action's files). |
| `APPROK_OUT` | Where a part writes its declared outputs. |
| `APPROK_IN_<NAME>` | Path of the file holding the value of a declared input. `revert` and `backup` also get the outputs of their own part and of earlier parts. |
| `APPROK_PARAM_<NAME>` | Value of a parameter. |
| `APPROK_DRY_RUN` | `1` in a dry run, otherwise `0`. |
| `APPROK_RUN_ID`, `APPROK_PART` | Run ID and part ID. |

Parameters reach the code only as environment variables, never spliced into the code text.

## Parameters

| Field | Meaning |
| --- | --- |
| `name` | Lowercase letters, digits and `_`, starting with a letter. |
| `type` | `string`, `int`, `number`, `bool` or `choice`. |
| `description` | Shown to the approver and to bots. |
| `required`, `default` | A required parameter has no default. The default is shown to the approver. |
| `secret` | The value is encrypted at rest and masked in logs (needs `APPROK_SECRET_KEY`). A secret parameter should have no `default`: the pages only say that one is set. In an action file it gives a warning, in a submitted action it is refused. |
| `pattern` | Regular expression a `string` must match. |
| `min_len`, `max_len` | Length of a `string`. |
| `min`, `max` | Range of an `int` or `number`. |
| `values` | The allowed values of a `choice`. |

**Large numbers.** An `int` is a 64-bit integer (-9223372036854775808 to 9223372036854775807) and reaches the script exactly as it was requested; anything outside is refused. Write a large integer as plain digits: another notation (`1e18`, `9007199254740993.0`) is accepted only below 2^53 (9007199254740992) and refused above with `too large for this notation; write it as plain digits`, also as a `default` (the action does not load). A `number` is a floating-point value: it is rounded to about 16 digits before the approver sees it, and what is shown is what is sent. Use `int` or `string` for IDs, not `number`. A client should send an ID above 2^53 as a string (`"123456789012345678"`, also for an `int`) unless it is sure that its JSON library writes all digits: many, JavaScript among them, round it before approk sees it. `min` and `max` are floating-point values; a bound above 2^53 is the nearest one that a float64 can hold. A `choice` takes a JSON integer as its digits, so `1000000` matches the value `"1000000"`.

With `approval: none` every parameter must restrict its values: `choice` and `bool` always do, an `int` or `number` needs `min` and `max`, and a `string` needs an anchored pattern (`^…$`) that cannot match a shell metacharacter anywhere in a value: a newline, a carriage return, `;`, a backtick, `$`, `|`, `&`, `<` or `>`. approk reads the syntax tree of the pattern, so `.`, `.+`, `\S`, `[^;]`, `^id:.+$` and `^[a-z]+;[0-9]+$` are refused, because they can match one of these characters (a space, quotes and brackets are not in the list). Prefer a list of what is allowed (`^[a-z0-9._-]{1,64}$`) over a list of what is not: a negated class passes when it names all nine, and then still lets everything else through. A pattern that starts with `^` and ends with `$` always has to match the whole value, also with an alternation (`^foo|bar$`) or an inline flag such as `(?m)`. `approk validate` names the offenders.

### Display

By default a request shows the fixed title of the action, the client that asked (`client:mcportal`) and all parameters in one list. With `display` the action says what matters:

```yaml
display:
  title: "Unlock ${server}"
  requested_by: bot
  highlight:
    - {param: tool,    label: "Tool"}
    - {param: minutes, label: "Access", values: {"0": "one call"}, suffix: " min"}
    - {param: code,    label: "Code"}
  details: [request]
```

A request of the client `mcportal` with `server: uptime-kuma`, `bot: homey` and `minutes: 0` then has the title "Unlock uptime-kuma", is requested by "homey (via mcportal)", and shows Tool, Access ("one call") and Code at the top. The reason is a quotation with its source.

| Field | Required | Meaning |
| --- | --- | --- |
| `title` | yes | Title of the run, 1 to 100 characters. `${name}` stands for a parameter; no other `${` is allowed. A value goes in only when it has 1 to 64 characters of `A-Z a-z 0-9 . _ : / @ -`; otherwise the run gets the fixed title of the action. |
| `requested_by` | no | Parameter with the name of the bot or person for whom the client asks. It is shown as `NAME (via CLIENT)`, and only for a request of a client. The value must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`; otherwise the client is shown as without `display`. |
| `highlight` | no | At most 6 entries: `param`, `label` (1 to 40 characters), `values` (texts shown instead of a value, at most 20, each at most 40 characters) and `suffix` (at most 20 characters, added to a value that is not in `values`). An empty value, one over 200 characters and one with a line break or an invisible character is not highlighted. |
| `details` | no | Parameters that stand only under Details. The page names them. |

- **The name in `requested_by` is what the client says.** approk does not check it, and it counts for nothing: rights, limits, the duplicate check, reviews and callbacks go by the client. The audit log keeps `client:mcportal` as the actor and adds `requested_by=homey`.
- **Nothing is hidden before the approval.** Every parameter with a value that is not highlighted stays open under Parameters. Only empty parameters and the ones in `details` stand under Details alone, and a line above says which. Details has all parameters with their raw values. The scripts stay open.
- **Title and requester are in push notifications**, so on the lock screen (see [Push notifications](push.md#what-a-notification-contains)). The title is also the title of the run in the API and in callbacks.
- A display never makes a request fail: a value that does not fit is shown as without the block.
- Only parameters of the action that are not `secret` can be named, each at most once in `highlight` and `details` together. `arguments` is not allowed there: it keeps its own view. All texts are one line without invisible characters.
- The block is part of the definition: changing it gives a new version, and open approvals of the old one end as `stale`. It is computed once, when the run is requested; a run that exists keeps its title. Ad-hoc scripts and runs that revert an earlier run have no display.
- A version of approk before 1.3.0 does not know the key and refuses the file: update approk first.

### Standing approval with an end (`approval_until`)

`approval: none` is a standing approval: the definition was approved once and every request runs without a human. `approval_until` gives it an end:

```yaml
approval: none
approval_until: 2027-03-31T23:59:00+02:00   # a full time stamp. An unquoted bare date means 00:00 UTC of that day: the window ends at the start of it, not at its end
```

Write the time **unquoted** (a full time stamp, or an unquoted date). A quoted date such as `"2027-01-01"` is a string, not a time, and is refused (it does not load, a submission is refused with `400`); in JSON only a full time stamp (`"2027-01-01T00:00:00Z"`) is a time. From that moment on a request needs an approval again, like with `approval: required`: the run waits in `pending_approval`, the parameters stay as restricted as before (the rule above still applies), and a person can approve it as usual. The action is not disabled. `approval_until` only goes with `approval: none`. The key is either a time or left out: `null`, an empty string and the zero time `0001-01-01T00:00:00Z` are refused (a standing approval without an end leaves the key out). A time in the past loads, with a warning (the action needs an approval); a **saved action** whose definition has a time in the past is refused when it is submitted. The end is part of the definition and of its version: a saved action changes it only with a new storage review, which shows the end to the approver. Runs that were created inside the window are not affected by its end (they were decided when they were requested).

An approver or admin can end a standing approval earlier with **Revoke** on the action page (or `POST /api/v1/actions/{id}/standing/revoke`), also for an action without `approval_until`; **Restore** takes it back. A revocation names the version of the definition that was revoked: when the definition changes (an edited file, a new saved version) the new version has a standing approval that nobody revoked. The audit log says so (`standing_revocation_lapsed`) and the action page shows an "earlier revocation" note. The revocation of the old version is kept: if that exact definition comes back, it is revoked again. **Restore** is refused (`409`) while `approvals.min_approvals` is above 1: one person can end a standing approval, but to bring it back the action needs a new definition (a new storage review with that many approvals). **Restore** deletes the revocation of the current version only, and only while it is in force: after `approval_until` there is nothing left to restore (`409`). Revoking again what is revoked already is `409`. When an action file is edited while the service is stopped, the start writes no `standing_revocation_lapsed` entry (the page still shows the earlier revocation). A revocation does not stop runs that were already queued or are restarting (they were decided when they were requested): the answer of the revocation lists the newest 50 (`open_runs`, `open_runs_more`; `open_runs_unknown` when the list could not be read) and the action page offers to cancel them. While `approvals.min_approvals` is above 1 the page shows no Restore button. The action list and page show "no approval until …", "approval required again: the window ended …" or "revoked by …"; the audit log has `standing_revoked`, `standing_restored` and, for a run inside the window, `run_without_approval` with the end.

## Files

`files:` ships auxiliary files (templates, configuration) with the action. They do not count as code, but they are shown in full in the approval, the storage review and on the action page (with size and SHA-256), are part of the code hash and are placed in `$APPROK_WORKDIR/files/`. Each file has a `name` and either `content` (text), `content_base64` (binary) or, in YAML files, `path` (relative to the action file). The size limit is 1 MiB per file. A file that is not valid UTF-8 or has a NUL byte is labelled `binary` and gives a warning; its content is shown too, with the bytes that are not text written as `<0x…>`.

## Validation and lint

On load, `approk validate` and on submission approk checks, among other things: part count and the character limit, known categories and executors, `test` and `revert` where the category requires them, parameter definitions, that `inputs` refer to `outputs` of earlier parts, and the syntax of the scripts (`bash -n`, `sh -n`, for Python `ast.parse`, which reads the script without running it). A syntax error is a refusal. `shellcheck` findings are warnings and never block, and so are these two:

- **The shebang contradicts `language`.** approk never reads the first line `#!...`: the key `language` alone decides what runs the script. A script with `#!/usr/bin/env python3` and `language: bash` therefore gives a warning that names both. The version of an interpreter does not count (`python3.12` is `python`), `#!/bin/sh` is fine with `bash`, `#!/bin/bash` with `sh` is not, and an interpreter that approk does not know is always a contradiction.
- **A here-document is not closed.** When the end marker is missing (often because it is indented), bash takes the rest of the script as text and only warns about it; approk passes the warning on. `sh -n` of dash and busybox does not report this, so a script with `language: sh` gives no such warning there.

The approval page condenses all warnings into one line at the top of the summary (for example "2 warnings: rm, protected path") and folds the details away. The patterns of `ui.safe_patterns` (by default `rm`, `mv`, `dd`, `sed -i`, `docker rm`/`rmi`/`prune`, a redirect `>` to a file, `>>`, `tee`, `shred`, `truncate`, `find -delete`, `rsync --delete`, `chmod`/`chown`/`chgrp`, `systemctl start|stop|restart|…`, `mkfs` and `kill -9`) are checked in the code of every part: in a safe part a hit is a warning that the part claims to change nothing, in any other part it only names what the code does. `ui.warn_paths` works the same way for protected paths. Full-line comments are left out before the patterns apply. **No warning does not mean harmless:** the patterns are hints and not a parser. They name a `>` in a heredoc or in `[[ a > b ]]`, and they miss what a shell builds at run time (`eval`, a variable that holds a command, a command in a downloaded script). The approver reads the code; the risk line only points at what is easy to overlook.

**How the pages show a script.** The head of every script names its language and its length (`Code · bash · 12 lines`), and `bash`, `sh` and `python` are coloured. The colours change no character: the text is exactly what runs, and characters that are otherwise invisible are written as `<U+XXXX>`. For shell scripts that are not laid out evenly the checkbox "Also show formatted code" adds a version with uniform indentation below the original. It says "Formatted, not what runs", exists only on the page, and is no part of the approval, the hash, the archive or the API; the browser remembers the choice in the cookie `approk_formatted`. A script above 20,000 characters is plain and has no formatted version, and so does a script that is not ready within half a second for the whole page.

**Block headings.** Comments such as `# --- Restart the web container ---` in the
code of a part help the approver read longer scripts, and the examples use them.
This is a tip for readability only: validation does not check for headings and
never warns when they are missing. Only syntax errors block.

An action that fails validation is not loaded, and `/admin` lists it with the reason. The other actions keep working.

A **saved action** with `approval: none` is checked again each time it is loaded, not only when it is submitted: a version that was stored by an earlier release and does not pass the check of this release (a parameter pattern that can match a shell metacharacter, see above) is not offered any more. It appears in `/admin` and in `approk validate` as `saved:<id>` with the reason (`FAIL saved:<id>: ...`, exit 1; `validate` reads the database of the service read-only and checks a copy of it), the audit log has `saved_action_refused` (once per version and reason, not at every start), and requests for it get `404`. The stored version stays as it was reviewed. Submit a new version with a restricted pattern (it needs a storage review like any version) to bring the action back. A refused version cannot be enabled again (`400` with the reason). Saved actions that need an approval are not affected.

## Approval, bindings and changes

An approval is bound to a hash over the code, the parameters, the decisions and the isolation of each part. If the action file changes after a request, or the sandbox configuration changes, the approval goes **stale** and the run has to be requested again. Execution is always from the archived copy of what the approver saw.
