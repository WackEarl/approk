# Action reference

An action is a named, reviewable sequence of **parts**. Fixed actions are YAML files in the actions directory (`paths.actions`, one action per file, subdirectories allowed). The files are loaded at start and reloaded when they change; `approk validate` checks them without starting the server. A complete example is [`examples/actions/set-log-level.yaml`](../examples/actions/set-log-level.yaml), the smallest one is [`examples/quickstart/actions/hello.yaml`](../examples/quickstart/actions/hello.yaml). The design behind it is in [SPEC.md](../SPEC.md#5-action-yaml).

Unknown keys are rejected on purpose, so a typo cannot silently turn a safety setting off.

## Action fields

| Field | Required | Meaning |
| --- | --- | --- |
| `id` | yes | Name of the action: lowercase letters, digits and `-`, up to 64 characters, starting with a letter or digit. |
| `title` | yes | Short title shown in the approval and in the lists. |
| `description` | no | Longer text for people and for bots that list the actions. |
| `group` | no | Group name. A client's permission can name a group (`group:maintenance`) instead of single actions. |
| `approval` | no | `required` (default): a person approves every run. `none`: runs without approval, only with restricted parameters (see below). `disabled`: the action cannot be run. |
| `params` | no | Typed parameters, see [Parameters](#parameters). |
| `env` | no | Fixed environment values for all parts (not secret). Names are uppercase (`CONFIG_FILE`); names that change how interpreters or the loader behave are refused. |
| `files` | no | Files shipped with the action, see [Files](#files). |
| `parts` | yes | The steps, 1 to `limits.parts.max_count` (default 5), see [Parts](#parts). |
| `rate_limit` | no | `{max: N, per: 1h}`: at most N runs of this action per period, counted per client and in total. Beyond it a request is refused (HTTP 429) and recorded in the audit log. |
| `cooldown` | no | Minimum time between two runs of this action (per client and in total), for example `2m`. |
| `mcp` | no | `{expose: false}` keeps the action out of the MCP tool list. It is exposed by default. |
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
| `precheck` | no | Exit 0 means "already done": the part is skipped, the test still runs. A skipped part is never reverted. |
| `test` | see below | `{run, retries, interval, timeout}`: checks the effect, not only the exit code. Exit 0 passes; failed attempts are repeated up to `retries` at `interval`, within `timeout`. |
| `revert` | see below | `{run, timeout, test}`: undoes the part. Needs its own `test`. |
| `backup` | optional | `{run, timeout, test}` for `irreversible` parts: runs before the first change, and the part does not start if it fails. The approver can turn it off. |
| `dry_run` | no | `false` excludes the part from a dry run. Default `true`. |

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
| `required`, `default` | A required parameter has no default. |
| `secret` | The value is encrypted at rest and masked in logs (needs `APPROK_SECRET_KEY`). |
| `pattern` | Regular expression a `string` must match. |
| `min_len`, `max_len` | Length of a `string`. |
| `min`, `max` | Range of an `int` or `number`. |
| `values` | The allowed values of a `choice`. |

With `approval: none` every parameter must restrict its values: `choice` and `bool` always do, an `int` or `number` needs `min` and `max`, and a `string` needs an anchored pattern (`^…$`) that does not allow arbitrary text. `approk validate` names the offenders.

## Files

`files:` ships auxiliary files (templates, configuration) with the action. They do not count as code, but they are shown in full in the approval, are part of the code hash and are placed in `$APPROK_WORKDIR/files/`. Each file has a `name` and either `content` (text), `content_base64` (binary) or, in YAML files, `path` (relative to the action file). The size limit is 1 MiB per file.

## Validation and lint

On load, `approk validate` and on submission approk checks, among other things: part count and the character limit, known categories and executors, `test` and `revert` where the category requires them, parameter definitions, that `inputs` refer to `outputs` of earlier parts, and the syntax of the scripts (`bash -n`, `sh -n`, `python -m py_compile`). `shellcheck` findings are warnings and never block.

**Block headings are optional.** Comments such as `# --- Restart the web
container ---` in the code of a part help the approver read longer scripts,
and the examples use them, but they are never required. If the `code` of a
script part has no line starting with `# ---`, validation only adds the
warning `code has no block heading (# --- heading ---)`; the action is still
loaded and can still be submitted. Declarative parts (`docker`, `http`,
`mcp`) get no such warning. Only syntax errors block.

An action that fails validation is not loaded, and `/admin` lists it with the reason. The other actions keep working.

## Approval, bindings and changes

An approval is bound to a hash over the code, the parameters, the decisions and the isolation of each part. If the action file changes after a request, or the sandbox configuration changes, the approval goes **stale** and the run has to be requested again. Execution is always from the archived copy of what the approver saw.
