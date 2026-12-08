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
  -e APPROK_SECRET_KEY_FILE=/config/secret.key \
  -e APPROK_BOOTSTRAP_USER=admin \
  -e APPROK_BOOTSTRAP_PASSWORD_FILE=/config/bootstrap.password \
  ghcr.io/wackearl/approk:<VERSION>   # or your own build: approk
```

The image will be published for `linux/amd64` and `linux/arm64` with the first release; until then, build it from the repository (`docker build -t approk .`). It contains
`bash`, `openssh-client`, `python3` and `shellcheck`, runs as an unprivileged
user and needs no Docker socket.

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
