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
  ghcr.io/wackearl/approk:<VERSION>
```

The image is published for `linux/amd64` and `linux/arm64`. It contains
`bash`, `openssh-client`, `python3` and `shellcheck`, runs as an unprivileged
user and needs no Docker socket.

## Environment variables

| Variable | Purpose |
|---|---|
| `APPROK_CONFIG` | Path of the configuration file (default in the image: `/config/config.yaml`). |
| `APPROK_SECRET_KEY` / `APPROK_SECRET_KEY_FILE` | Key used to encrypt `secret` parameter values at rest. Without it, actions with secret parameters are refused. |
| `APPROK_BOOTSTRAP_USER`, `APPROK_BOOTSTRAP_PASSWORD` / `APPROK_BOOTSTRAP_PASSWORD_FILE` | Creates the first admin when the database has no users yet. |

## First steps

```sh
approk validate                                # check config and action files
approk user add alice approver < password.txt  # password is read from stdin
approk client add my-bot --actions 'restart-*,group:maintenance'
approk client add script-bot --submit-adhoc --submit-action
```

A client token is printed once. Clients send it as
`Authorization: Bearer <token>`.

## Backup

Back up the actions directory and a consistent copy of the database:

```sh
approk backup /data/backup/approk-$(date +%F).db
```

## Configuration

See [`examples/config.yaml`](../examples/config.yaml) for every option and its
default. `limits.parts.max_count` sets how many parts an action may have.
