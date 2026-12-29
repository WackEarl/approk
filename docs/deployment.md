# Deployment

approk is a single static binary. It speaks plain HTTP and is meant to run
behind a reverse proxy that terminates TLS. Set `server.base_url` to the
public `https://` URL so approval links are correct, cookies are marked
`Secure` and HSTS is sent. `approk validate`, `approk doctor` and the start log warn when it
points at the approk host itself (the default `http://localhost:8080`,
`localhost` or a loopback address), because approval links would then only
open there, and when it is a plain `http://` address of another machine: the
sign-in cookie is then not marked `Secure` (unless the request comes over TLS or
from a trusted proxy that sends `X-Forwarded-Proto: https`, see below), no HSTS
header is sent and passwords cross the network in clear text. A TLS-terminating
proxy in front of approk therefore needs the `https://` address in
`server.base_url`.

## Container

The examples publish the port on the loopback address only
(`127.0.0.1:8080`), so that the plain-HTTP login is reachable by the reverse
proxy on the same host and not by the whole network. Publish it on another
address only when something in front of it terminates TLS.

```sh
docker run -d --name approk \
  -p 127.0.0.1:8080:8080 \
  -v <APPDATA>/config:/config:ro \
  -v <APPDATA>/actions:/actions:ro \
  -v <APPDATA>/data:/data \
  -v <APPDATA>/archive:/archive \
  -v <APPDATA>/work:/work \
  -v <APPDATA>/keys:/keys:ro \
  --cap-drop ALL \
  --security-opt no-new-privileges \
  -e APPROK_SECRET_KEY_FILE=/config/secret.key \
  -e APPROK_BOOTSTRAP_USER=admin \
  -e APPROK_BOOTSTRAP_PASSWORD_FILE=/config/bootstrap.password \
  ghcr.io/wackearl/approk:<VERSION>   # or your own build: approk
```

approk runs as the non-root user `65532:65532`, so it needs no capability and
everything it reads must be readable by that user: `chown` the bind-mounted
directories (`data`, `archive`, `work`) and the files in `config` to
`65532:65532` (named volumes get the owner from the image). A file that belongs
to you with mode `0600`, for example one created with `umask 077`, cannot be
read by the container. The same command with `--user 0:0` and the capabilities
`CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `SETUID`, `SETGID` and `KILL`
(`--cap-add CHOWN --cap-add DAC_OVERRIDE --cap-add FOWNER --cap-add SETUID --cap-add SETGID --cap-add KILL`)
runs approk as root, which scripts need if they are to run as the separate user
`approk-run` (see below).

The image is published for `linux/amd64` and `linux/arm64` for every version tag (pre-releases included); you can also build it from the repository (`docker build -t approk .`). It contains
`bash`, `openssh-client`, `python3` and `shellcheck` and needs no Docker
socket (the `docker` executor talks to a socket proxy, see
[Docker executor: socket proxy](#docker-executor-socket-proxy)). The container runs approk as the fixed non-root user
`65532:65532`. Scripts of the `script` executor then run as that same user,
and Landlock keeps them away from approk's files. To run scripts as the
separate, unprivileged user `approk-run` (`10001:10001`,
`sandbox.run_as: auto` when approk is root), start the container as root
(`--user 0:0`): only root can switch the user of a script. With a non-root
user, `auto` and `none` both keep approk's user, and `UID:GID` needs root
(approk refuses to start otherwise).
On a kernel without Landlock such a script part is then refused, unless
`sandbox.allow_unconfined: true` is set (see [Local scripts: Landlock](#local-scripts-landlock)).
See [Hardening](#hardening).

### Data directory owner

At start approk checks that its data directory and archive directory belong
to the user it runs as. File modes alone do not protect a directory, because
its owner can change them. If a directory belongs to another user, or to the
separate script user, approk stops with an error that names the directory,
the owner and the command to fix it, for example `chown -R 65532:65532` on
the data directory for the container image. The directories approk creates
itself belong to its own user.

**Existing container installs that ran approk as root** have data
directories that belong to root. With the new default user `65532:65532`
approk then refuses to start. Either give the directories to the new user
(stop the container, then change the owner of the data, archive and work
directories to `65532:65532` from a root shell or a helper container), or
keep running the container as root (`--user 0:0`), which keeps the separate
script user. Installs that already ran approk as root and keep doing so need
no change.

## Environment variables

| Variable | Purpose |
|---|---|
| `APPROK_CONFIG` | Path of the configuration file (default in the image: `/config/config.yaml`). |
| `APPROK_SECRET_KEY` / `APPROK_SECRET_KEY_FILE` | Key used to encrypt `secret` parameter values, TOTP secrets and callback signing secrets at rest. Without it, actions with secret parameters, TOTP and callbacks are refused. Use random data of at least 32 characters, for example `openssl rand -hex 32`. The value is stretched with Argon2id (64 MiB, once at start), which slows guessing down but does not make a short passphrase safe: it can still be guessed offline from a copy of the database (approk logs a warning below 16 characters). **Breaking:** sealed values must carry the `v2:` prefix. Secrets stored by earlier versions (secret parameters, TOTP secrets and callback secrets) can no longer be read and are rejected with `unsupported secret format: re-create secrets`; existing installs must re-create these secrets or start with a new database. Keep it stable: changing it makes stored secrets unreadable. |
| `APPROK_BOOTSTRAP_USER`, `APPROK_BOOTSTRAP_PASSWORD_FILE` | Creates the first admin when the database has no users yet, with the password from the file. More users and API clients: [Provisioning from files](#provisioning-from-files). |
| `APPROK_METRICS_TOKEN` / `APPROK_METRICS_TOKEN_FILE` | Turns on Prometheus metrics at `/metrics` on the main address; scrapers send it as a Bearer token. At least 16 printable characters, for example `openssl rand -hex 32`. The file wins when both are set. See [Metrics](#metrics). |
| `APPROK_METRICS_LISTEN` | Serves `/metrics` only on this separate address (`host:port`, for example `127.0.0.1:9100`); the token is optional there. Must differ from `server.listen`. See [Metrics](#metrics). |
| `APPROK_LOG_LEVEL` | Log level: `debug`, `info` (default), `warn` or `error`. Any other value stops the command with an error (`version`, `help` and `sandbox-exec` ignore it). |
| `APPROK_LOG_FORMAT` | Log format on standard error: `text` (default, `key=value`) or `json` (one object per line). Any other value stops the command with an error. |

## First steps

```sh
approk validate                                # check config and action files
approk user add alice approver < password.txt  # password is read from stdin
approk client add my-bot --actions 'restart-*,group:maintenance'
approk client add script-bot --submit-adhoc --submit-action
approk client add report-bot --share-document
approk client callback my-bot https://hooks.example.com/approk   # prints the signing secret once
```

A client token is printed once. Clients send it as
`Authorization: Bearer <token>`.

### API clients: `approk client add`

```
approk client add <name> [--actions a,b,group:x] [--submit-adhoc] [--submit-action]
                         [--read-all-runs] [--read-audit] [--cancel] [--request-revert]
                         [--share-document] [--review] [--ask-decision=false] [--read-all-decisions]
```

| Flag | Lets the client |
|---|---|
| `--actions a,b,group:x` | request these fixed actions: IDs, ID patterns such as `restart-*`, or whole groups. Without it the client can request no fixed action. |
| `--submit-adhoc` | submit ad-hoc runs with its own code. |
| `--submit-action` | submit new versions of actions for storage review. |
| `--read-all-runs` | read the runs of all clients, not only its own. |
| `--read-audit` | read the audit log. |
| `--cancel` | cancel its own open requests and queued runs. |
| `--request-revert` | ask for the revert of a `succeeded` run it may see. The revert needs its own approval; a client can never approve it. |
| `--share-document` | share documents. |
| `--review` | answer reviews that are asked of it (a hint for the approver; see [Reviews](api.md#reviews)). It never approves. |
| `--ask-decision` | ask a person a question with a few options and read the answer (see [Decisions](api.md#decisions)). It cannot answer one. **On by default** since 1.2.0-rc3: `--ask-decision=false` turns it off. |
| `--read-all-decisions` | read the decisions of all clients, not only its own, with the comment of the answer. Off by default: questions and comments can be private. It only reads. |

Without flags the client can only read its own runs and ask decisions. The
flags give permissions; they do not skip approvals.

### Changing the rights of a client: `approk client set`

The rights of a client change without a new token. The token, the callback
URL and the name stay as they are; the new rights apply from the next request
of the client (nothing is cached).

```
approk client set <name|id> [--actions a,b] [--add-actions c] [--remove-actions d]
                            [--submit-adhoc=false] [--cancel] [--ask-decision=false] ...
```

Only the flags you give change; `--actions` replaces the list (`--actions ''`
clears it), `--add-actions` and `--remove-actions` change single patterns, and
every on/off flag of `client add` takes `=true` or `=false`. The command prints
the line of `client list` with the new rights, or `unchanged: ...` when nothing
changed. Without a flag it is a usage error (exit 2); an unknown or revoked
client is an error (exit 1): a revocation is final. The same is possible on the
admin page ("Edit rights") and with `PATCH /api/v1/admin/clients/{id}`; only an
admin session, with the password and a TOTP code as
[confirmation](api.md#confirming-admin-actions), or the operator on the console
can do it, never a client token, and there is no MCP tool for it. Every change is audited as
`client_rights_changed` (details `client=NAME +ask_decision -cancel actions+=a,b actions-=c`:
names of rights and patterns only). Open decisions of a client that lost
`ask_decision` stay open and a person can still answer them (the client can no
longer read them, unless it has `read_all_decisions`); open reviews of a client that lost `review` can no longer be
answered by it.

**Upgrading to 1.2.0-rc3:** migration `0020` turns `ask_decision` on for every
client that is not revoked (it was off for all clients of 1.2.0-rc2, and a stored
`false` cannot tell "never set" from "off on purpose"). Switch it off for a
client with `approk client set NAME --ask-decision=false`. Runs still need an approval by a
person, unless the action is configured with `approval: none`.

**Where to run it.** In a container, run the command inside it, for example
`docker exec <container> approk client add my-bot --submit-adhoc`. The
token is printed to that terminal once and is not written to the container
log. The admin page (`/admin`, **Clients**, **New client**) has the same
settings as checkboxes, but it shows the new token in the browser. If the
token must not appear in a browser, use the command line and pass the token
on without copying it through a web page. A lost token cannot be shown again;
`approk client rotate <name>` or **Rotate** on the admin page prints a new one
and stops the old one.

Users turn on TOTP on their account page. If a user loses both the device
and the recovery codes, remove the second factor with
`approk user disable-totp <name>`. Passwords are reset only on the command
line: `approk user reset-password <name>`.

An admin deletes a user on the admin page (**Delete** next to the user, then
**Delete user** on the confirmation page) or with `approk user delete <name>`.
A deleted user disappears from the user list and can no longer sign in; its
sessions end, and its second factor, recovery codes and push devices are
removed. Runs, approvals and audit entries keep its name. The username stays
reserved, so it cannot be given to a new user. Nobody can delete their own
account or the last admin that can still sign in. To block a user for a while, use **Disable** instead.

## Provisioning from files

Accounts can be created when approk starts, from files that the operator
places in the container (container secrets, a mounted directory). Nobody has
to run `approk user add` or `approk client add` in the container or copy a
value out of it. approk only ever **creates**: a user or client that exists is
left exactly as it is, so provisioning is safe at every start.

There are two parts. Neither takes a secret value from the environment or from
the configuration file; both name **files**.

**The first admin** (`APPROK_BOOTSTRAP_USER` and `APPROK_BOOTSTRAP_PASSWORD_FILE`)
is created only while the database has no users at all. It stays set for good:
once any user exists, approk does not look at it (a file that is gone then
does not stop the start). A password that was changed later is therefore never
set back. The plain variable `APPROK_BOOTSTRAP_PASSWORD` is no longer supported:
when it is still set (even empty), `approk serve`, `approk validate` and
`approk doctor` stop with an error that names `APPROK_BOOTSTRAP_PASSWORD_FILE`;
the value itself is never shown. Move the password into a file and remove the
variable.

**More users and API clients** go into the `provision` block of the
configuration file, keyed by name:

```yaml
provision:
  users:
    tester:                          # username
      role: approver                 # admin, approver or viewer
      password_file: /run/secrets/approk-tester-password
  clients:
    callback:                        # client name
      token_file: /run/secrets/approk-callback-token
      actions: [deploy, "group:maintenance"]   # same as --actions
      read_all_runs: true            # the other flags of "approk client add", in snake_case:
      # submit_adhoc, submit_action, share_document, read_audit, cancel, request_revert, review, ask_decision,
      # read_all_decisions
                                       # ask_decision is on when the key is missing; false turns it off
```

Relative paths are made absolute against the working directory, like the other
paths of the configuration.

**Password file:** one line, at least 12 characters (the same rule as for
`approk user add`), at most 1024 bytes. **Token file:** one line with a token of
the form `apk_` + 8 + `_` + 48 lowercase hex characters, for example

```sh
(umask 077; printf 'apk_%s_%s\n' "$(openssl rand -hex 4)" "$(openssl rand -hex 24)" > callback-token)
```

The caller sends that token as `Authorization: Bearer <token>`. approk stores
only its SHA-256 hash and the 8-character prefix (which identifies the client
and must be unique). A single trailing line break is removed; an empty file, a
file with only white space, several lines, a directory, a pipe and a file
larger than 4096 bytes are refused.

What happens at every start:

- **All or nothing.** approk reads and checks every file first. If any of them
  is missing, unreadable, malformed, too short, or a token clashes with another
  client (the same token twice, or a prefix that another client has), the
  start stops with an error that names every problem and the setting, and
  **nothing is created**. The error never contains a file's content, a token or
  a token prefix.
- **Create only (the default).** A user or client whose name exists is skipped, also when it
  is disabled, deleted or revoked: a revoked client is not enabled again and a
  deleted user is not brought back. When the stored password or token differs
  from the file, approk logs a warning (`... another password than its file` /
  `... another token than its file`) and changes nothing. To change a secret,
  use `approk user reset-password` or `approk client rotate`; to make the file
  the truth again, change the file to match, or remove the account first
  (names stay reserved, so use a new name for a deleted or revoked account).
- **Rights of existing clients (`provision.reconcile_permissions`).** Off by
  default: an existing client keeps its rights, and an info line lists the
  rights (names only) in which it differs from its file. With
  `reconcile_permissions: true` the file is the truth: at every start the rights
  of a client that is not revoked and whose token is the one of its file are set
  to exactly those of the file, also a right that is taken away, and the list of
  `actions` is replaced; what was given only on the admin page or with
  `approk client set` is lost. A client with another token, and a revoked
  client, stay untouched. Each change is one audit entry
  `client_rights_changed` with the actor `provision`; a start with nothing to
  change writes nothing.
- **Audit.** Created accounts appear in the audit log with the actor
  `provision`.
- **Never logged.** Log lines and warnings name the user or client and the file
  path, never a password, a token or a prefix.
- **Permissions.** approk warns for a file that every user can read, and for a
  file that the script user (`sandbox.run_as`) can read through its owner or
  group. Use mode `0400`, owned by the user approk runs as (`65532` in the
  image). The files are also listed as protected paths, so `approk doctor`
  warns when a script could read them.

`approk validate` and `approk doctor` check the files without changing the
database (`validate` also reads the saved actions from a copy of it): `validate` prints `FAIL provisioning: ...` and exits with 1 for what
would stop the start, `doctor` prints the same as a warning. A problem with
the first-admin file is only a warning there, because it matters only while
the database has no users.

## Hardening

Run `approk doctor` after every change of host, kernel or configuration. It
prints the Landlock ABI of the kernel, what each `script` executor enforces
(from a real probe run) and warnings:

```sh
docker exec approk approk doctor
```

### Secrets

- Pass secrets as files: `APPROK_SECRET_KEY_FILE`,
  `APPROK_BOOTSTRAP_PASSWORD_FILE` and the files of the `provision` block
  ([Provisioning from files](#provisioning-from-files)). Values in
  `APPROK_SECRET_KEY` sit in approk's environment; the plain
  `APPROK_BOOTSTRAP_PASSWORD` is no longer accepted.
- Give the files, SSH keys and Docker TLS keys mode `0600` (or `0400`), owned
  by the user approk runs as (`65532` in the image, root when the container
  starts with `--user 0:0`), in a directory that is not world-readable. A file
  that belongs to another user, for example to you after `umask 077`, cannot be
  read by approk and the start fails with a permission error; hand it over with
  `chown 65532:65532 <file>`. `approk doctor` warns when the script user could
  read one of them.
- Scripts never inherit approk's environment: they get only `PATH`, `LANG`,
  `HOME`, `TMPDIR`, the `APPROK_*` variables of the run, the parameters and
  the `env:` values of the action file.

### Local scripts: separate user

With `sandbox.run_as: auto` (default) and approk running as root, scripts of
the `script` executor run as `10001:10001` (`approk-run` in the image) with no
supplementary groups. Set `run_as: "UID:GID"` to use another
user, or `none` to run scripts as approk itself (not recommended).

#### File permissions

The data directory, the database, the keys and the backups belong to approk
alone; the script user must not be able to list or read them. approk
enforces this itself:

- The data directory (`paths.data`) is `0700`, the database with its `-wal`
  and `-shm` files, `vapid.pem` and every other file in it `0600`, every
  subdirectory `0700`; the archive directory is `0700`. New files are created
  private (umask `077` while the database is opened). `approk backup <file>`
  creates a missing directory `0700` and the copy `0600`.
- At every start approk checks what already exists, for example a data
  directory that came from the host as `0755`, a database copied in with
  `0644`, or a `backup/` directory made with `mkdir`. Anything that is too
  open is restricted with `chmod` and logged as
  `permissions: restricted a path that was too open` (a path it cannot change,
  for example one owned by another user, is logged as a warning too).
- Only the **work root** of the script executor is reachable for the script
  user, because a script needs a searchable path to its work directory
  (`0711`: search, not list or read). Set `work_dir` of the executor to a
  directory **outside** the data directory, for example `/work` (the image has
  it, and the example configurations use it): then nothing in the data
  directory is reachable at all. Without `work_dir` the work root is
  `<data>/work/<executor>`, so the data directory itself has to stay `0711`;
  approk then logs a warning, leaves the work tree to the executor and still
  restricts everything else in the data directory.

The checks and warnings need no extra setting.

This works on every kernel. approk has to run as root for it (`--user 0:0` in
the container) and needs these capabilities: `SETUID` and
`SETGID` (switch user), `CHOWN` and `FOWNER` (hand `out/` and `tmp/` to the
script user), `DAC_OVERRIDE` (clean up work directories) and `KILL` (stop
scripts on cancel or timeout). Drop all others.

If approk does not run as root (e.g. `--user`), `auto` keeps scripts on
approk's own user and approk logs a warning: such scripts can read and write
everything approk's user can (database, keys, archive) unless Landlock hides
it. Without Landlock nothing does, so approk refuses to run the script part
unless `sandbox.allow_unconfined: true` is set.

Whatever the user, approk itself only touches a work directory through a
handle rooted at that directory: it never follows symbolic links when it
writes inputs, reads `out/` or removes the directory, so a script cannot
redirect approk to files outside its own run.

### Local scripts: Landlock

When the kernel offers Landlock, scripts additionally run under a Landlock
rule set (profiles `workdir` and `readonly`, option `network: deny`; see
[`examples/config.yaml`](../examples/config.yaml)). A script can then read only
the system directories, `sandbox.read_paths` and its own work directory, and
not `/proc`, the data directory, the archive, the keys or other runs.

Both profiles let a script write only `out/` and `tmp/` of its work
directory; the work directory itself, `in/`, `files/` and `code/` stay
read-only, so a script cannot replace them. `workdir` additionally allows
writing `sandbox.write_paths`; `readonly` ignores them. Entries of
`sandbox.read_paths` and `sandbox.write_paths` may be directories or single
files; paths that do not exist are skipped and `approk doctor` warns about
them. Changing a path, the profile, the network setting, the user or the
limits changes the isolation of the affected executors. An open approval
whose stored isolation (the one shown on the approval page, recorded when
the run was requested) differs from the current configuration is closed as
`stale`: approk checks this at startup, when the approval page is opened
and before someone approves or starts a manual dry run. An open approval is also closed as `stale` when its fixed action is disabled or deleted: at once for a saved action, at startup and when the approval is opened or decided on for a YAML action with `approval: disabled`. The approver cannot
approve it; the client or an approver (button "Request again") has to request the run again. An approval that was already given is checked
before every part, and the run stops as `halted` if the binding no longer
matches.

`network: deny` is enforced by Landlock (ABI 4+), so it needs profile
`workdir` or `readonly`: approk refuses `sandbox: none` together with
`network: deny`.

Landlock needs a kernel with `CONFIG_SECURITY_LANDLOCK` and `landlock` in the
active LSM list (for example `lsm=landlock,…` on the kernel command line);
check `cat /sys/kernel/security/lsm` on the host. Docker's default seccomp
profile allows the Landlock system calls; no extra capability is needed.

What is enforced depends on the ABI:

| ABI | Enforced |
|---|---|
| none | nothing from Landlock; only the separate user protects approk's files (without a separate user the part is refused unless `allow_unconfined`) |
| 1–3 | file system rules |
| 4–5 | plus TCP bind and connect for `network: deny` |
| 6–8 | plus scoped signals and abstract unix sockets |
| 9 | plus pathname unix sockets |
| 10+ | plus UDP |

Below ABI 10, `network: deny` blocks TCP only: a script can still send UDP (for example DNS queries), and `approk doctor` says so. Where that matters, use a network namespace or a firewall around approk.

`sandbox.required: false` (default) runs scripts without Landlock when the
kernel lacks it **if a separate script user confines them** (see above) and
records "landlock unavailable: files and network NOT enforced" for the part.
If the kernel has no Landlock **and** there is no separate script user
(approk does not run as root and `run_as` is `auto` or `none`), nothing at
all would confine a script, so approk **refuses the part** (fail closed):
the approval view says so before the run, the start-up log and
`approk doctor` warn, and `approk doctor` exits with 1. Profile `none` is
treated the same way: without a separate script user it leaves the script
unconfined (it could read approk's database, keys and environment), so the
part is refused as well, whatever `sandbox.required` says. If the container or host around approk
is the isolation (for example a container that is thrown away after the
run), set `sandbox.allow_unconfined: true` to run scripts anyway; the run
view then records that nothing is enforced. `allow_unconfined` is part of the
isolation that open approvals are bound to.

On a host whose kernel has no Landlock at all (Unraid is one), the options are,
from best to worst: run approk as root so that scripts run as the separate
user `approk-run` (`run_as: auto`, protects approk's files but not the
network), run the work on another machine with the `ssh` executor, or accept
unconfined scripts with `allow_unconfined: true`. Set `sandbox.required: true` to refuse script parts
instead. The same applies to `network: deny` when the kernel's ABI is below
4: with `sandbox.required: true` the part is refused, otherwise the run view
and `approk doctor` say that the rule is not enforced. The run view shows
the effective sandbox of every part.
With `sandbox.required: true` the approval view already shows before the run
that a part will be refused, and why.

### Local scripts: processes and resource limits

Each script starts under a small supervisor (`approk sandbox-exec`) that is
a child subreaper: processes that leave the process group (`setsid`,
double fork) stay its descendants. When the script ends, times out or is
canceled, the supervisor sends every remaining descendant `SIGTERM` and,
after `limits.kill_grace`, `SIGKILL`. When the script itself has already
exited, leftovers get no grace: the supervisor reports the script's exit to
approk and kills them with `SIGKILL` right away. The part deadline only
counts until the script itself exits, so cleaning up leftovers never turns
a finished script into a timeout. The supervisor itself is not
confined by Landlock and not dumpable, so the script cannot trace it.

The supervisor runs as the user that started the helper (root in the
container). Only the second stage drops to the separate script user, before
Landlock and the interpreter start. So the script cannot signal the
supervisor, whatever the Landlock ABI is (Landlock scopes signals only from
ABI 6). Without a separate script user the script and the supervisor share
one user: from ABI 6 Landlock protects the supervisor, below that a script
can kill it and leave detached processes behind. `approk doctor` warns about
that, and `sandbox.required: true` refuses the part. If the supervisor ends
without reporting the exit of the script, approk kills what is left in the
process group and fails the run; it never reports success.

`sandbox.limits` sets resource limits (soft and hard, so a script cannot
raise them); `0` or unset means the default, `-1` no limit:

| Option | Limit | Default |
|---|---|---|
| `processes` | `RLIMIT_NPROC`, all processes of the script user | 512 with a separate script user, otherwise none (it would count approk's own processes too) |
| `open_files` | `RLIMIT_NOFILE` | 1024 |
| `file_size_mb` | `RLIMIT_FSIZE`, size of each written file | none |

There is no CPU limit: the part timeout bounds the run time.

### Docker executor: socket proxy

The `docker` executor never needs `/var/run/docker.sock`. Run a Docker
socket proxy next to approk, on an internal network without published
ports, and allow only what the configured operations need (table in the
[docker executor guide](docker-executor.md#permissions-per-operation)).
`approk doctor` warns when an endpoint looks like the raw socket.

The proxy trusts everyone who reaches it. Local scripts with
`network: allow` and processes on an `ssh` target that can reach the proxy
can call it directly, past the allowlist of the docker executor. Use
`network: deny` for `script` executors when a proxy is reachable over TCP,
give a proxy's unix socket permissions that the script user (`10001` by
default) does not have, and keep the proxy out of reach of `ssh` targets.

### Not covered

- Scripts on `ssh` targets: confine them with the wrapper on the target.
- A docker `exec` that times out or is cancelled: the Docker API cannot stop
  it, so it may go on in the container. Bound it with `timeout` in the argv.
- Concurrent local runs share the script user: Landlock separates their
  work directories, the user alone does not, and `processes` counts the
  processes of all runs together.
- Sign-in hashes passwords with Argon2id, which needs 64 MiB per hash and runs
  at most 4 hashes at once, so plan for about 256 MiB on top of the base use
  when a container has a memory limit (`--memory`); a limit below roughly
  350 MiB can get the process killed under a burst of logins.
- Memory, disk usage of `out/` and `tmp/` as a whole, and CPU time are not
  limited; use the container's limits (`--memory`, `--pids-limit`, a size
  limited volume) for that.
- A script that forks faster than the supervisor can kill (without a
  `processes` limit) may delay the end of its part; `--pids-limit` on the
  container bounds it.
- Without Landlock and without a separate user, scripts could read approk's
  files and signal its processes; approk refuses to run them unless
  `sandbox.allow_unconfined: true` is set.
- Without a separate user and below Landlock ABI 6 a script can kill the
  supervisor. approk then fails the run and stops the process group, but a
  process that left it with `setsid` is not found. Use a separate user, or
  `sandbox.required: true` to refuse such setups. A per-run cgroup is not
  used.
- If the supervisor itself dies (for example because of the OOM killer or a
  crash), processes that left the process group with `setsid` can survive
  the end of the run even with a separate script user, because there is no
  per-run cgroup.

## Reverse proxy

Sign-in failures are throttled per user name and client address together
(5 attempts lock that name for that address for 15 minutes), per user name
from all addresses (50 attempts) and per client address (50 attempts, for
15 minutes). Guessing from one address therefore cannot lock the real user
out from the user's own address, while a guess that is spread over many
addresses still stops at the limit per user name. Attempts that are refused
because the name is locked for the address count against the address too,
so a client cannot go on with one account after the other. Every attempt is counted before the password is checked, so
parallel attempts cannot get past the limit. A successful sign-in (and one that only lacks the second factor) takes back its own count from the name and the address limit, so many users behind one address do not lock it; the failures of other attempts stay counted. A user name that is not a valid name (longer than 64 characters, or with other characters than letters, digits, `.`, `_` and `-`) is answered like an unknown user and written to the audit log in a shortened form. Passwords are at most 1024
bytes; a longer one is refused without checking it. At most 4 password
checks run at the same time (each needs 64 MiB), further ones wait.

**Behind a reverse proxy you must set `server.trusted_proxies`.** Without it
approk cannot know who the client is: every request comes from the proxy's
address, so all clients share one address, one client's failures lock out
everybody, and the audit log names the proxy for every sign-in. Set it to
the proxy:

```yaml
server:
  trusted_proxies: ["172.18.0.0/16"]   # IP addresses or CIDR ranges of your proxies
```

For requests from a trusted proxy, approk takes the client address from
`X-Forwarded-For`: the rightmost entry that is not itself a trusted proxy.
Entries further left were written by the client and are never used, and
the header is ignored for requests that do not come from a trusted proxy.
The proxy must append the address it sees (nginx
`proxy_add_x_forwarded_for`, Caddy and Traefik do it by default). The
setting is off by default; approk then logs a warning once when sign-in
requests carry `X-Forwarded-For`. It only affects login throttling and the
client address in the audit log: the entries `login`, `login_failed` and
`login_throttled` carry `client=<address>`, the address approk resolved by
the rules above (the full address, also for IPv6; the throttle itself counts
an IPv6 client by its /64).

The session cookie is marked `Secure` when `server.base_url` is `https://`,
when the request reaches approk over TLS, or when it comes from a trusted proxy
and its `X-Forwarded-Proto` is `https` (the last entry of the header counts, the
spelling does not). The header of a peer that is not a trusted proxy is
ignored. So a proxy that terminates TLS still gets `Secure` cookies when
`base_url` is wrong; HSTS and the links approk builds follow `base_url` only, so
set it to the `https://` address anyway. The proxy must set the header (nginx
`proxy_set_header X-Forwarded-Proto $scheme`; Caddy and Traefik do it by
default).

Make sure that approk is not reachable directly from other peers inside a
trusted proxy network (for example other containers in the same Docker
network), because such a peer could forge `X-Forwarded-For` and pick its own
throttling address (or send `X-Forwarded-Proto` for the cookie flag).

The live log (`GET /api/v1/runs/{id}/stream`) uses Server-Sent Events; turn
off response buffering for it (approk sends `X-Accel-Buffering: no`). The MCP
endpoint (`server.mcp_path`) rejects requests that reach approk on a loopback
address with a foreign `Host` header (DNS rebinding protection), so let the
proxy connect to the container address or keep the original host.

## Web Push

Notifications to approvers' browsers ([Push notifications](push.md)) need
**outbound HTTPS** from the container to the push services of the browsers
(for example `fcm.googleapis.com`, `updates.push.services.mozilla.com`,
`web.push.apple.com`); nothing inbound. approk only connects to public
addresses and ignores proxy settings. The VAPID key `vapid.pem` lives in the
data directory with mode `0600`; keep it in the backup, because a new key
makes every device register again. Set `push.subject` when `server.base_url`
is not `https://`.

## Health checks

| Endpoint | Answers 200 when | Use it for |
|---|---|---|
| `GET /livez` | the process is running and serving HTTP | liveness (the image's `HEALTHCHECK`). It does **not** look at the database. |
| `GET /readyz` | startup has finished and the database answers a ping within 2 s, otherwise 503 | readiness: a reverse proxy or orchestrator should send traffic only while this is 200 |
| `GET /healthz` | like `/livez` | deprecated alias of `/livez` |
| `GET /version` | always | the running version |

None of them needs a sign-in, and none reveals details (no paths, no error text). A database that is locked, full or corrupt shows up in `/readyz`, not in `/livez`.

## Status page

The navigation of every signed-in page of the web interface has a "Status" link to the status page at `/status`; the pages have no version footer, and the sign-in page shows neither the link nor the version. The status page needs a sign-in (any role) and shows:

- the version, the commit and the build date of the binary, and how long approk has been running;
- a traffic light for the database, which is the check behind `/readyz`, and for Web Push (on, or off when it is not configured);
- optionally an update hint.

It shows no paths, no configuration and no secrets.

The update hint is on by default. approk asks the public GitHub releases API (`api.github.com`, no token) for the latest stable release, at most every 6 hours (every 30 minutes after a failure), from the background: a page shows what is cached and never waits for the network. GitHub sees the IP address of the server and the user agent `approk-update-check`; no token and no version of this installation are sent. A development build or a release candidate is not compared. Set `ui.update_check: false` (also `0`, `no` or `off`, quoted or not, in any letter case) to switch it off, for example on an instance that has no access to the internet or must not make outgoing requests.

The binaries of a release and the image carry the commit and its date. A build with `go build` inside a Git checkout takes them from the Go build information; otherwise the page shows "unknown".

## Metrics

`/metrics` (Prometheus text format) is off until you set one of:

- `APPROK_METRICS_TOKEN` or `APPROK_METRICS_TOKEN_FILE` (at least 16 characters, for example `openssl rand -hex 32`): serves `/metrics` on the main address; scrapers must send `Authorization: Bearer <token>`. Anything else gets `401`. Prefer the file, so the token is not visible in `docker inspect`.
- `APPROK_METRICS_LISTEN` (for example `127.0.0.1:9100` or `:9100`): serves `/metrics` only on that address and nothing else, and no longer on the main one. Use it to keep metrics off the address your reverse proxy publishes; add the token as well if the address is reachable by more than the scraper. Without a token on a non-loopback address the start log warns.

Without either variable there is no `/metrics`. A bad value stops the start; `approk validate` and `approk doctor` check the settings beforehand. The token is never logged.

Scrape configuration:

```yaml
scrape_configs:
  - job_name: approk
    authorization:
      credentials_file: /etc/prometheus/approk-metrics-token
    static_configs:
      - targets: ["approk:8080"]
```

| Metric | Type | Meaning |
|---|---|---|
| `approk_approval_requests_created_total` | counter | approval requests created for runs since the start |
| `approk_approval_requests_decided_total{outcome}` | counter | decided approval requests: `approved`, `denied`, `expired`, `cancelled` (withdrawn while waiting, not denied by anybody) or `stale` (the isolation changed, or the action was disabled or deleted, before the decision) |
| `approk_approval_requests_pending` | gauge | approval requests of runs waiting for a decision |
| `approk_action_submissions_total{outcome}` | counter | submitted versions of saved actions: `created`, `approved`, `denied`, `expired` |
| `approk_action_submissions_pending` | gauge | submitted action versions waiting for a decision |
| `approk_runs_finished_total{state}` | counter | runs that reached a final state, by state (`succeeded`, `halted`, `denied`, ...) |
| `approk_runs_active` | gauge | runs that are queued, running or reverting |
| `approk_callback_deliveries_total{result}` | counter | callback deliveries: `delivered`, `failed` (after all attempts) or `dropped` (queue full) |
| `approk_logins_total{outcome}` | counter | sign-in attempts: `succeeded`, `failed`, `throttled` |
| `approk_http_requests_total{route,status}` | counter | HTTP requests on the main address by route class (`api`, `mcp`, `web`, `static`, `probe`, `other`) and status class (`2xx`, `4xx`, ...) |
| `approk_build_info{version}` | gauge | always 1, labelled with the version |
| `metrics_series_dropped_total` | counter | label combinations dropped at the limit of 1,000 series per metric |

Counters count since the start of the process. The metrics never contain user or client names, action names, run IDs, paths, addresses or secrets.

## Example actions

A new installation starts with a few fixed actions to try and to set up approk. At start, when the actions directory (`paths.actions`) has **no action file** (no `*.yaml` or `*.yml` at any depth: it is missing or empty), approk writes the example actions into it. They are the files of [`examples/actions`](../examples/actions), built into the binary and the image, so the repository, this page and the image show the same actions. Nothing is written when the directory already holds an action, and an existing file is never overwritten. The files are `0600`, belong to approk, and can be edited or deleted like your own actions.

- approk installs an example only when it **loads with your configuration**: the executors, commands and probes it names have to exist. The others are left out and listed in one log line (`example actions skipped`). No example in the directory fails to load.
- The directory must be writable for approk (user `65532` in the image). A read-only mount (the `:ro` of the Compose files) or a directory of another user is fine: approk logs that it could not install the examples and starts without them. To get them, hand the directory to the user (`sudo chown 65532:65532 actions`) and drop the `:ro`.
- The installation is all or nothing: when a file cannot be written, the files written before it are removed again, so the next start tries the whole set again.
- Deleting every action brings the examples back at the next start. To stop that, set `actions.install_examples: false`. Do so too when the directory is filled later by `git clone` or by configuration management: approk writes first at the first start, and a clone into a directory that is not empty fails.
- `approk validate` never installs anything.

| Action | Executor | What it does |
|---|---|---|
| `check-disk-space` | `local` | Size and free space of the volumes (work, data, archive); fails below `min_free_percent` (default 10). Only reads. |
| `check-sandbox` | `local` | Tries to open the database, the configuration and the archive from a script; fails when the sandbox lets it. Only tries to open, never reads. |
| `approk-doctor` | `docker` | `approk doctor` in the approk container: what the sandbox enforces, permissions, executors. Only reads. |
| `validate-config` | `docker` | `approk validate` in the approk container: the configuration and every action file. Only reads. |
| `backup-database` | `docker` | `approk backup /data/backup/approk-<date>.db`: a new, private copy of the database. The secret key, the archive and the files are not part of it (see [Backup](#backup)). The file stays in the data volume next to the database and is never rotated (at the limit of 6 runs per hour that can be 144 files a day): copy it away and delete old ones. |
| `restart-approk` | `docker` | Runs `approk validate`, then restarts the approk container and waits until it is healthy: the way to load a changed `config.yaml`. See [A part that restarts approk](actions.md#a-part-that-restarts-approk). |
| `approk-logs` | `docker` | The last 200 log lines of the approk container in the run log. |

The first two work with [`examples/config.container.yaml`](../examples/config.container.yaml), the configuration of the image, or with any configuration that has an executor `local` of type `script` (see [below](#the-executor-local-for-check-disk-space-and-check-sandbox)). The `docker` ones act on the approk container itself and need a docker executor named `docker`, a container named `approk` and the three commands of [`examples/config.container-docker.yaml`](../examples/config.container-docker.yaml): start from that file instead, and put a Docker socket proxy in front of the daemon (never the raw socket; see the [docker executor](docker-executor.md) for the proxy and its variables: these actions need `CONTAINERS`, `POST`, `EXEC` and `LOGS`). **`POST` with `CONTAINERS` and `EXEC` means that whoever reaches the proxy can create containers and run commands in every container**, so approk's allowlist of containers and commands is then the only layer: give approk a proxy of its own (not the one that Traefik or another service shares), and use the stricter regular-expression variant of the [docker executor](docker-executor.md) if you want the proxy to refuse more. Every run of an example needs an approval like any other action; read its code in the approval.

### The executor `local` for `check-disk-space` and `check-sandbox`

The two script examples run on an executor named `local` of type `script`. `examples/config.container.yaml` has one; a configuration that was written without it (for example a production configuration with only `ssh` and `http` executors) loads every other action but not these two: `approk validate` says `unknown executor "local"` for them, and at the first start they are left out of the installed examples (`example actions skipped`). To run them, add the executor:

```yaml
executors:
  local:
    type: script
    work_dir: /work       # the work volume of the container (see Container, above)
    allow_adhoc: false    # no ad-hoc scripts on this executor; the two examples are fixed actions and run all the same
```

- **`allow_adhoc: false`** is the safe choice for a production configuration: nobody can submit an ad-hoc script to this executor, and the fixed actions that name it still run, each after an approval. `config.container.yaml` sets `true` so that a new installation can try ad-hoc scripts.
- **The executor is a real one.** Anything a fixed action puts on it runs as a script of the container (as `65532:65532`, or as the separate script user when approk runs as root), so the rules of [Hardening](#hardening) apply: a kernel with Landlock, or approk as root with `sandbox.run_as`, or `sandbox.allow_unconfined: true` (not recommended). Without one of them a script part is refused. Run `approk doctor` after you add it: it shows what the executor enforces and warns when the script user could read a secret or a key file (the key of an `ssh` executor, for example).
- **`/work` must exist and be writable for the user approk runs as**: the image has it, a bind mount needs `chown 65532:65532`. The two examples use the paths of the image: `check-disk-space` measures the volume of the work directory of the run (below `work_dir`), `/data` and `/archive`, and skips one that is not mounted; `check-sandbox` tries `/data/approk.db`, `/config/config.yaml`, `/data` and `/archive`, and a path that does not exist counts as protected. With other mount points, change the paths in your copy.
- **Installing them.** An actions directory that already holds an action gets no examples, so copy `examples/actions/check-disk-space.yaml` and `check-sandbox.yaml` from the repository into it by hand, then run `approk validate`. If your script executor has another name, change `executor: local` in the copies; the example files in the repository stay as they are.
- **Template configurations.** `config.container-docker.yaml` and `config.container-ssh.yaml` both have the `local` executor of `config.container.yaml`, so every file derived from them has it. `config.container-docker.yaml` keeps `allow_adhoc: true` like the image configuration; `config.container-ssh.yaml` sets `allow_adhoc: false` (it is meant for an installation with root access to the host). Set it to `false` in the other two when the instance is not for trying things out.

### The same actions through ssh

When you do not want a Docker socket proxy that allows `POST` and `EXEC`, the five `docker` examples exist in a second form for an `ssh` executor on the Docker host, and `check-disk-space` in a form that reads the file systems of the host instead of the container volumes: [`examples/templates/ssh-host-root`](../examples/templates/ssh-host-root) with [`examples/config.container-ssh.yaml`](../examples/config.container-ssh.yaml). They are templates and are never installed, because they run as root on the host. What that means, how to set the host up, and what the backup (6 runs per hour, no rotation) and `restart-approk` (`restarts_approk`, a second confirmation) need to know is in [Actions for the approk container through ssh](ssh-executor.md#actions-for-the-approk-container-through-ssh-host-root).

Actions for your own containers, hosts, HTTP APIs and MCP servers are in [`examples/templates`](../examples/templates). They name executors and containers of the example configuration, so adapt them first. They are never installed.

## Backup

A backup that can be restored has **five** parts:

| What | Where | Why |
|---|---|---|
| Database | `approk backup <file>` (a consistent copy; do not copy `approk.db` while the server runs) | users, clients, runs, approvals, audit |
| Secret key | `APPROK_SECRET_KEY` / the file behind `APPROK_SECRET_KEY_FILE` | without exactly this key the encrypted secrets, TOTP secrets and callback secrets in the database are unreadable. **Store it separately from the database copy**: whoever has both can read the secrets. |
| Archive | `paths.archive` | the code and logs of every run; an open approval runs from its archived copy |
| Actions and configuration | `paths.actions`, `config.yaml`, key and `known_hosts` files of `ssh` executors | your definitions |
| VAPID key | `vapid.pem` in the data directory | a new key makes every device register for push again |

```sh
approk backup /data/backup/approk-$(date +%F).db
```

The copy is created with mode `0600` (it contains password hashes and encrypted secrets) and an existing file is never overwritten. The command works while approk runs and while it is stopped. It only reads the database: nothing is migrated, and the copy has the same schema version as the database, also when the command comes from a newer image. Without a database it exits with 1 and creates nothing. Copy the file, the archive and the other files off the host, and test a restore now and then.

## Restore

1. Stop approk.
2. Put the same `APPROK_SECRET_KEY` in place. A different key makes encrypted secrets unreadable.
3. Restore the files into the paths of the configuration: the database copy as `<data>/approk.db` (delete a leftover `approk.db-wal` and `approk.db-shm` next to it), `vapid.pem` into `<data>`, the archive into `paths.archive`, the actions, `config.yaml` and key files.
4. Start approk and open `/readyz`. Sign in and check the audit log for the last entries.

Runs that were active when the backup was taken are marked `interrupted` when the restored server starts; request them again. Approvals that were open are still open until they expire.

## Upgrade

1. Read the [CHANGELOG](../CHANGELOG.md) for the versions in between, especially "Security" and "Changed".
2. Take a [backup](#backup). The old and the new version can both do it: `approk backup` does not migrate the database.
3. Pull the new image tag or replace the binary and restart. Pin an exact version, or the major tag (`1`) if you want every compatible update; verify the image as described in [releasing.md](releasing.md).
4. Check the startup log and `approk doctor`. Open approvals whose sandbox configuration changed go stale and have to be requested again.

Database migrations are embedded in the binary, numbered and run automatically at start, inside the server process. They only go forward. A database written by a newer version is refused by an older binary ("database schema version … is newer than this binary"), so **downgrading means restoring the backup from before the upgrade**. See [stability.md](stability.md).

Only the start of the server (`approk serve`) migrates an existing database. `approk user` and `approk client` of a newer version refuse an older one ("database schema version … is older than this binary") and change nothing: start the server with the new version first, then run the command again.

### Dry runs are opt-in from 1.3.0 on

A part takes part in a dry run only with `dry_run: true`. Before 1.3.0 a part without the key did too. After the upgrade such actions show no plan any more: the request goes on without a dry run and carries a warning.

- **To keep the dry run**, add `dry_run: true` to each part whose `code` reads `APPROK_DRY_RUN` (or that uses the `docker`, `http` or `mcp` executor). Submit a saved action again as a new version; approk does not change stored definitions.
- `approk validate` warns about a script part with `dry_run: true` that never reads `APPROK_DRY_RUN`.
- Approved runs, runs that continue after the restart and open remaining reverts are not affected: their binding hash stays the same. A request that was open during the upgrade can be approved as before, but a new dry run of it needs a part with `dry_run: true`.

## Retention

A cleanup job removes old data. The periods are in the `retention` and `documents` sections of the configuration (defaults in [`examples/config.yaml`](../examples/config.yaml)):

| Setting | Default | What is removed |
|---|---|---|
| `retention.archive` | 4320 h (180 days) | the archived code and logs of finished runs (the run record stays in the database) |
| `retention.audit` | 8760 h (365 days) | audit log entries |
| `retention.workdir` | 168 h (7 days) | work directories that were kept for inspection after a reverted, halted or interrupted run |
| `documents.retention` | 4320 h (180 days) | shared documents, with their images |
| `auth.session_ttl` | 12 h | sign-in sessions, once they have expired (a user also keeps at most 20 sessions: the 21st sign-in ends the oldest, audit entry `sessions_ended`) |

Archived code and logs may contain sensitive content; shorten the periods if that matters to you.

### Document images from a directory

A bot can hand an image to a document or a decision by file name instead of
sending its bytes through the model (`attachments: [{"path": "run1/before.png"}]`,
see [Images in documents](api.md#images-in-documents)). That needs
`documents.import_dir`: a directory that **approk only reads**. Mount it into the
container read-only (`:ro`), for example a subtree of a file share that the bots
write to, with one sub-directory per API client, named like the client
(`<import_dir>/<client name>/...`). A client can only name files below its own
sub-directory, and only if it has the right `share_document`; approk reads
through `os.OpenRoot`, so `..`, absolute paths and links out of the directory
are refused. Leave `import_dir` empty (the default) and `path` is refused.
The limits are `documents.max_image_bytes` (2 MiB, 64 KiB to 16 MiB) and
`documents.max_images` (6, 1 to 20). `approk validate` fails when `import_dir` is
set but is no directory.

## Configuration

See [`examples/config.yaml`](../examples/config.yaml) for every option and its
default. `limits.parts.max_count` sets how many parts an action may have.
`approvals.min_approvals` (default 1) is how many different users must approve
a run or a storage review (the four-eyes principle, see
[Several approvals](api.md#several-approvals-four-eyes-principle)). Set it to 2
only when at least two users can approve (role `approver` or `admin`); approk
warns at start when fewer can. It counts accounts: give each person their own.
`review.hold_until_answered` (default true) holds a request that asked for reviews back from the inbox and the push notification until they are answered, at most `review.hold_timeout` (default 10m, 10s to 1h); `false` announces it at once. Without `review.required_for` and `review.reviewers` it does nothing (see [Reviews](api.md#reviews)).
`tickets.base_url` (default empty) is the address of your tracker to which a
ticket ID is appended, for example `https://tracker.example.com/tasks/`. A client
then sends only the ID as `ticket`, and the pages of approvals, runs and decisions
link it (see [Tickets](api.md#tickets)). It must be an absolute `https://` URL
without user info, query and fragment; a missing slash at the end is added. Links
are built when a page is shown, so after a move of the tracker the old IDs lead to
the new address. Remove the block before you go back to an approk older than
1.3.0, which does not know the key.
`limits.restart_wait` (default 5m) sets how long a run waits for approk to come
back when a part restarts approk itself; see
[A part that restarts approk](actions.md#a-part-that-restarts-approk).
`limits.queued_max_age` (default 3h, 1m to 720h, no "off") is how long a run may
stay `queued`, waiting for a slot or for the start after a restart of approk; a
run that waited longer ends as `queued_timeout` and has to be requested again
(the age counts from the decision, not from the request). A run whose target is
locked holds no slot while it waits, so the limit also applies whenever it needs
a slot for its next attempt; `locks.wait_timeout` counts only the time it waits
for the lock. Raise it when runs
hold the slots for longer than 3h (`limits.run_timeout_max` is 3h by default).
`limits.diff_max_lines` (default 200, 10 to 5000) and `limits.diff_max_bytes`
(default 16384, 1024 to 1048576) bound the diff in the hint about similar earlier
approvals. A diff above either limit is left out altogether and the hint gives a
short summary instead (a diff cut off would look complete); the approval is bound
to the full code either way.
`actions.install_examples` (default true) lets approk put the
[example actions](#example-actions) into an actions directory that has none.
