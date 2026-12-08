# Deployment

approk is a single static binary. It speaks plain HTTP and is meant to run
behind a reverse proxy that terminates TLS. Set `server.base_url` to the
public `https://` URL so approval links are correct and cookies are marked
`Secure`.

## Container

```sh
docker run -d --name approk \
  -p 8080:8080 \
  -v <APPDATA>/config:/config:ro \
  -v <APPDATA>/actions:/actions:ro \
  -v <APPDATA>/data:/data \
  -v <APPDATA>/archive:/archive \
  -v <APPDATA>/keys:/keys:ro \
  --cap-drop ALL \
  --cap-add CHOWN --cap-add DAC_OVERRIDE --cap-add FOWNER \
  --cap-add SETUID --cap-add SETGID --cap-add KILL \
  --security-opt no-new-privileges \
  -e APPROK_SECRET_KEY_FILE=/config/secret.key \
  -e APPROK_BOOTSTRAP_USER=admin \
  -e APPROK_BOOTSTRAP_PASSWORD_FILE=/config/bootstrap.password \
  ghcr.io/wackearl/approk:<VERSION>   # or your own build: approk
```

The image will be published for `linux/amd64` and `linux/arm64` with the first release; until then, build it from the repository (`docker build -t approk .`). It contains
`bash`, `openssh-client`, `python3` and `shellcheck` and needs no Docker
socket. The container starts approk as root, which lets approk run local
scripts as the separate, unprivileged user `approk-run` (`10001:10001`,
`sandbox.run_as: auto`, the default). If approk runs as a non-root user
(e.g. `--user`), scripts run as that same user unless `sandbox.run_as` says
otherwise. See [Hardening](#hardening).

## Environment variables

| Variable | Purpose |
|---|---|
| `APPROK_CONFIG` | Path of the configuration file (default in the image: `/config/config.yaml`). |
| `APPROK_SECRET_KEY` / `APPROK_SECRET_KEY_FILE` | Key used to encrypt `secret` parameter values, TOTP secrets and callback signing secrets at rest. Without it, actions with secret parameters, TOTP and callbacks are refused. Use random data of at least 32 characters, for example `openssl rand -hex 32`: the value is hashed once, not stretched, so a short passphrase can be guessed offline from a copy of the database (approk logs a warning below 16 characters). Keep it stable: changing it makes stored secrets unreadable. |
| `APPROK_BOOTSTRAP_USER`, `APPROK_BOOTSTRAP_PASSWORD` / `APPROK_BOOTSTRAP_PASSWORD_FILE` | Creates the first admin when the database has no users yet. |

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

Users turn on TOTP on their account page. If a user loses both the device
and the recovery codes, remove the second factor with
`approk user disable-totp <name>`. Passwords are reset only on the command
line: `approk user reset-password <name>`.

## Hardening

Run `approk doctor` after every change of host, kernel or configuration. It
prints the Landlock ABI of the kernel, what each `script` executor enforces
(from a real probe run) and warnings:

```sh
docker exec approk approk doctor
```

### Secrets

- Pass secrets as files: `APPROK_SECRET_KEY_FILE`,
  `APPROK_BOOTSTRAP_PASSWORD_FILE`. Values in `APPROK_SECRET_KEY` or
  `APPROK_BOOTSTRAP_PASSWORD` sit in approk's environment.
- Give the files and SSH keys mode `0600` (or `0400`), owned by root, in a
  directory that is not world-readable. `approk doctor` warns when the script
  user could read one of them.
- Scripts never inherit approk's environment: they get only `PATH`, `LANG`,
  `HOME`, `TMPDIR`, the `APPROK_*` variables of the run and the parameters.

### Local scripts: separate user

With `sandbox.run_as: auto` (default) and approk running as root, scripts of
the `script` executor run as `10001:10001` (`approk-run` in the image) with no
supplementary groups. approk keeps its database (`0600`), archive (`0700`) and
everything it creates (umask `077`) private to root; the data directory and
the work root are only searchable. Set `run_as: "UID:GID"` to use another
user, or `none` to run scripts as approk itself (not recommended).

This works on every kernel and needs these capabilities: `SETUID` and
`SETGID` (switch user), `CHOWN` and `FOWNER` (hand `out/` and `tmp/` to the
script user), `DAC_OVERRIDE` (clean up work directories) and `KILL` (stop
scripts on cancel or timeout). Drop all others.

If approk does not run as root (e.g. `--user`), `auto` keeps scripts on
approk's own user and approk logs a warning: such scripts can read approk's
files unless Landlock hides them.

### Local scripts: Landlock

When the kernel offers Landlock, scripts additionally run under a Landlock
rule set (profiles `workdir` and `readonly`, option `network: deny`; see
[`examples/config.yaml`](../examples/config.yaml)). A script can then read only
the system directories, `sandbox.read_paths` and its own work directory, and
not `/proc`, the data directory, the archive, the keys or other runs.

Landlock needs a kernel with `CONFIG_SECURITY_LANDLOCK` and `landlock` in the
active LSM list (for example `lsm=landlock,…` on the kernel command line);
check `cat /sys/kernel/security/lsm` on the host. Docker's default seccomp
profile allows the Landlock system calls; no extra capability is needed.

What is enforced depends on the ABI:

| ABI | Enforced |
|---|---|
| none | nothing from Landlock; only the separate user protects approk's files |
| 1–3 | file system rules |
| 4–5 | plus TCP bind and connect for `network: deny` |
| 6–8 | plus scoped signals and abstract unix sockets |
| 9 | plus pathname unix sockets |
| 10+ | plus UDP |

`sandbox.required: false` (default) runs scripts without Landlock when the
kernel lacks it and records "landlock unavailable: files and network NOT
enforced" for the part. Set `sandbox.required: true` to refuse script parts
instead. The run view shows the effective sandbox of every part.

Not covered by the sandbox: scripts on `ssh` targets (confine them with the
wrapper on the target), and concurrent local runs share the script user
(Landlock separates their work directories, the user alone does not).

## Reverse proxy

The live log (`GET /api/v1/runs/{id}/stream`) uses Server-Sent Events; turn
off response buffering for it (approk sends `X-Accel-Buffering: no`). The MCP
endpoint (`server.mcp_path`) rejects requests that reach approk on a loopback
address with a foreign `Host` header (DNS rebinding protection), so let the
proxy connect to the container address or keep the original host.

## Backup

Back up the actions directory and a consistent copy of the database:

```sh
approk backup /data/backup/approk-$(date +%F).db
```

## Configuration

See [`examples/config.yaml`](../examples/config.yaml) for every option and its
default. `limits.parts.max_count` sets how many parts an action may have.
