# docker executor

The `docker` executor starts, stops and restarts containers and runs
configured commands in them, through the
[Docker Engine API](https://docs.docker.com/reference/api/engine/). It does
not run scripts: parts on a docker executor use the language `docker`, a
short list of operations on containers and commands that the executor
configuration allowlists. Nothing from a run request (parameters,
environment) can pick another container or command.

## Never mount the raw Docker socket

Access to `/var/run/docker.sock` is root on the host: whoever can talk to it
can start a privileged container that mounts `/`. Do not mount it into the
approk container. Put a **socket proxy** in between that only forwards the
API endpoints approk needs, and point the executor at the proxy.
`approk doctor` and the start-up log warn when an endpoint looks like the raw socket. They also warn when an endpoint is unencrypted (`tcp://` without `tls`, or `http://`). Such an endpoint stays allowed, because a socket proxy on an internal network is a normal setup.

Keep the proxy reachable only from approk: an internal Docker network
without published ports, or a unix socket in a volume that only the proxy
and approk share.

```yaml
# compose.yaml (excerpt)
services:
  docker-proxy:
    image: ghcr.io/tecnativa/docker-socket-proxy:latest
    environment:
      CONTAINERS: 1   # inspect; also start/stop/restart and exec create (see below)
      POST: 1         # any write; without it the proxy is read-only
      EXEC: 1         # only if an alias has commands
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    networks: [docker-api]
  approk:
    # ...
    networks: [default, docker-api]

networks:
  docker-api:
    internal: true
```

## Permissions per operation

Every operation first looks the container up by name. approk checks that the
answer has exactly that name, because Docker also resolves ID prefixes. The
requests that follow (`start`, `stop`, `restart`, `exec` and the lookup after
a change) address the container by the full ID from that answer, so they
reach exactly the container that was checked, even if it is removed or
renamed in between.

| Operation | Docker API requests | docker-socket-proxy variables |
|---|---|---|
| every operation | `GET /_ping` (skipped when `api_version` is set), `GET /containers/{name}/json` | `PING` (on by default), `CONTAINERS` |
| `status`, `running`, `healthy`, `inspect` | only the lookup | `CONTAINERS` |
| `logs` | `GET /containers/{id}/logs?stdout=1&stderr=1&timestamps=1&tail=N` | `CONTAINERS`, `LOGS` |
| `start` | `POST /containers/{id}/start` | `POST`, `CONTAINERS` (or `ALLOW_START`) |
| `stop` | `POST /containers/{id}/stop?t=…` | `POST`, `CONTAINERS` (or `ALLOW_STOP`) |
| `restart` | `POST /containers/{id}/restart?t=…` | `POST`, `CONTAINERS` (or `ALLOW_RESTARTS`) |
| `exec` | `POST /containers/{id}/exec`, `POST /exec/{id}/start`, `GET /exec/{id}/json` | `POST`, `CONTAINERS`, `EXEC` |
| dry run | only the lookup | `CONTAINERS` |

Proxies that filter by path prefix cannot tell a restart from a container
create once `CONTAINERS` and `POST` are on, and `EXEC` allows commands in
every container. approk's allowlist is then the layer that keeps actions to
the configured containers and commands. For a tighter proxy use one that
allows exact methods and paths per regular expression, for example:

```
GET  ^/(v1\.[0-9]+/)?(_ping|containers/(web|worker)/json|exec/[0-9a-f]{64}/json)$
POST ^/(v1\.[0-9]+/)?(containers/[0-9a-f]{64}/(start|stop|restart|exec)|exec/[0-9a-f]{64}/start)$
```

`{id}` is the full container ID, which changes when a container is
recreated, so a path filter cannot pin the containers of the requests after
the lookup by name; the `GET …/json` lookup itself still uses the name.

### Containers that are recreated

dockerMan and similar tools recreate a container on every update: the name
stays, the ID changes. approk never keeps an ID. Every operation looks the
container up by its exact name first and uses the full ID from that answer
for the one action that follows, so the first run after an update reaches the
new container and no run reaches the old one. If the container is replaced in
the short time between the lookup and the action, the action fails (the old
ID is gone) instead of reaching anything else; the run reports the error and
can be started again.

## Configuration

[`examples/config.container-docker.yaml`](../examples/config.container-docker.yaml) is the configuration of the image plus a docker executor for the [example actions](deployment.md#example-actions) that work on the approk container itself (`approk doctor`, `approk validate`, a database backup, a restart, the logs). Its fields are explained below. Without a socket proxy that allows `POST` and `EXEC`, the same five actions run through an `ssh` executor on the Docker host, see [Actions for the approk container through ssh](ssh-executor.md#actions-for-the-approk-container-through-ssh-host-root).

```yaml
executors:
  web-docker:
    type: docker
    endpoint: "tcp://docker-proxy:2375"   # tcp://, http://, https:// or unix:///path of the proxy
    api_version: ""                       # empty: negotiate (1.40 to 1.57); or pin, e.g. "1.47"
    connect_timeout: 10s
    stop_timeout: 30s                     # grace period for stop and restart, then Docker kills
    tls:                                  # optional; files stay on approk's side
      ca_file: "/certs/ca.pem"
      cert_file: "/certs/cert.pem"
      key_file: "/certs/key.pem"
    containers:                           # container name: allowed operations
      web: [status, restart]
      worker: [status, start, stop]
    commands:                             # the only commands an action can exec
      nginx-test:
        container: web
        command: ["timeout", "20", "nginx", "-t"]   # argv; no shell unless you name one
        user: "www-data"                  # optional, name or UID, optionally :group
        work_dir: "/etc/nginx"            # optional, absolute
```

| Field | Meaning |
|---|---|
| `endpoint` | Socket proxy address. `tcp://` means plain HTTP, or HTTPS when `tls` is set. No credentials in the URL. |
| `api_version` | Docker API version. Empty asks the daemon (`/_ping`) and uses the highest version both sides know. |
| `tls` | CA for the server certificate and an optional client certificate and key (both or neither). |
| `stop_timeout` | Seconds Docker waits after the stop signal before it kills the container (default 10s). |
| `containers` | Containers the alias may touch. Operations: `start`, `stop`, `restart`, `status` (also allows the checks `running` and `healthy`), `logs` and `inspect` (each must be named, they are not part of `status`). |
| `commands` | Named commands for `exec`, each with its container, argv, and optional user and working directory. A command's container does not need an entry in `containers`. |

There is no `env` for commands on purpose: put fixed values into the argv,
and keep secrets out of the configuration of commands, because the approval
view shows the argv.

## The `docker` language

A part on a docker executor uses `language: docker`. Its `code`, `precheck`,
`test`, `revert` and `backup` are lists of operations, one per line. Blank
lines and lines starting with `#` are ignored.

| Line | Does | Exit code |
|---|---|---|
| `start <container>` | starts the container (no-op if it runs) | 0 |
| `stop <container>` | stops it, killing it after `stop_timeout` (no-op if stopped) | 0 |
| `restart <container>` | restarts it | 0 |
| `status <container>` | prints state, image and health | 0 |
| `running <container>` | checks that it runs | 0 or 1 |
| `healthy <container>` | checks that it runs and its healthcheck reports `healthy` | 0 or 1 |
| `logs <container> [lines]` | prints the last `lines` log lines (default 100, at most 1000, together at most 256 KiB, with timestamps; stdout and stderr) to the run log | 0 |
| `inspect <container>` | prints a safe subset of the container details as JSON: state, health, restart count and policy, image, ports, networks and mounts | 0 |
| `exec <command>` | runs the configured command and copies its output to the run log | the command's |

The operations run in order and stop at the first one that does not exit
with 0. API failures (container not found, refused by the proxy, daemon
errors) fail the part with a message that names the operation and the HTTP
status; bodies that are not Docker's JSON error (for example a proxy's HTML
page) are not repeated.

Validation refuses a part when a line names a container or command that is
not allowlisted, an operation the container does not allow, or anything
that is not `<operation> <name>`.

It also checks the `targets` of a docker part (the lock keys) against the
containers its code touches, including the code, precheck, test, revert and
backup of the part. Every touched container must be listed as
`container:<name>`, and every `container:<name>` target must be a container
the code touches. `exec <command>` counts as the container of the configured
command. Targets with another prefix (for example `file:/etc/nginx`) are not
checked. A target `container:${parameter}` cannot be checked when the action
loads and is refused. This keeps two runs that act on the same container
from running at the same time, and keeps the lock from being taken on the
wrong target. Parameters and `${…}` are not expanded in
docker code; they still work in `targets` for locking, except
in `container:<name>` targets of docker parts, which must be written out
(see above). Docker parts cannot
have `inputs` or `outputs`.

```yaml
parts:
  - id: restart
    title: Restart the container and wait until it is healthy
    purpose: Start the web server with the new configuration
    category: irreversible
    # A restart briefly interrupts the service and cannot be undone.
    executor: web-docker
    language: docker
    targets: ["container:web"]
    timeout: 60s
    code: |
      restart web
    test:
      run: |
        healthy web
      retries: 12
      interval: 5s
      timeout: 90s
```

A complete action is in
[`examples/templates/restart-web.yaml`](../examples/templates/restart-web.yaml).

### Logs and details

`logs` and `inspect` only read, but they can show more than a status, so a
container has to list them in `containers` before an action may use them
(`status` does not allow them). They are meant for a read-only part that
gathers context for an approval, for example `logs web 50`, or for a
diagnosis after a failed restart.

- Log text goes to the run log, so it is masked and archived like any other
  output. Programs can print secrets that approk cannot recognize; allow
  `logs` only for containers whose logs you would show to everyone who can
  read run logs.
- `inspect` never prints the environment, the command line, the labels or the
  full container ID, because those commonly hold secrets. The health check
  output is cut to 200 characters.
- A probe (live status) does not accept `logs` or `inspect`, because a probe
  is shown to everyone who sees the action.
- The docker-socket-proxy needs `LOGS=1` for `logs`.

## Approval view

Every script of a docker part shows, above the code, what it will do with
the configured details, for example:

1. run command nginx-test in container web as user www-data in /etc/nginx: timeout 20 nginx -t
2. restart container web (killed after 30s if it does not stop)

The sandbox line of the part names the endpoint and a short hash of the
alias configuration.

## Dry run

Only a part with `dry_run: true` takes part in a dry run. In a dry run,
`start`, `stop`, `restart` and `exec` only look the container up and print what they would do and the current state; an `exec` on a
container that does not run fails, as it would in the real run. The checks
(`status`, `running`, `healthy`) and the reading operations (`logs`,
`inspect`) run as usual; they change nothing.

## Restarting approk from a part

A `docker` part with `restarts_approk: true` (see
[actions](actions.md#a-part-that-restarts-approk)) may restart the container
approk runs in. approk keeps the request alive while it shuts down and does
not run further steps of the part; whether the Docker daemon completes a
request whose client has gone is Docker's behaviour. If that matters, use the
`ssh` executor.

The usual case is that approk is stopped by the restart before it can record
anything (`docker restart` waits for the end of approk, and the container's
shutdown timeout ends it). The run is then recognised at the next start as a
run that restarted itself, and the audit entry `restarting` appears at that
time. The `docker` executor has no outputs of its own: a later part cannot
read what an earlier part wrote after the restart.

## Timeouts and cancellation

The timeout of a script (part, test, revert, backup) bounds all of its
operations together, including the time to connect.
When it expires or the run is cancelled, approk stops waiting and the part
ends as timed out or cancelled. The Docker API has no way to stop a running
`exec`, so the command may go on inside the container: bound long commands
yourself, for example with `timeout` in the argv.

The same is true when the connection to the Docker API breaks while a command
runs. Whenever approk has sent the start of an `exec` and does not know how it
ended, the run keeps the locks of all `targets` of that part, so that no other
run works on the container next to the command:

- The run goes on and ends as usual, including its revert, and its message says
  `the command may still run in container <name>; locks kept until released`.
  The locks of other parts are released.
- The audit log has an entry `exec_may_still_run` with the part and the
  container.
- Later runs on these targets wait, and end as `queued_timeout` after
  `locks.wait_timeout`. That includes a run that reverts this one. The
  remaining revert of the run itself can run; the locks stay after it.
- Look into the container, then release the locks: "Release locks" on the run
  page or `POST /api/v1/runs/{id}/release-locks`.

A command that exits, with any exit code, or whose start the Docker API refuses
with an error keeps nothing. Neither does an `exec` that restarts approk in a
part with `restarts_approk`: the test after the restart decides.

## Approval binding

The alias configuration that changes what an operation does (endpoint,
`api_version`, whether TLS is on, `stop_timeout`, `containers`, `commands`)
is part of the binding hash of every part on the alias. Changing it closes
open approvals as `stale`, and a run that is under way halts before its next
part.
Reordering the operations of a container does not count as a change, and
neither does replacing certificate files or changing `connect_timeout`.

## Credentials

TLS files are read from approk's configuration mount at startup. Clients
never see them, they are not part of logs, error messages or the approval
view, and a request cannot change them. approk does not read `DOCKER_HOST`,
`DOCKER_CERT_PATH` or proxy variables (`HTTP_PROXY`) for the Docker API, and
it does not follow redirects.

## Live status

`status`, `running` and `healthy` can also be defined as `probes` of the
alias, so that fixed actions show the state of a container next to them,
without an approval. See [Live status](live-status.md).

## Not in this version

- **One-off containers** (`docker run`): creating a container means choosing
  an image, mounts, networks, capabilities and the user, which is close to
  root on the host. A safe allowlist for that is larger than the rest of the
  executor, so it is left out; use an `exec` in a long-running container or a
  `start` of a prepared, stopped container instead.
- Pulling images, following logs (`logs` returns the last lines once), `kill`,
  `pause`, removing containers.
