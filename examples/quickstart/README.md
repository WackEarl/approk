# Quick start with Compose

A complete, working setup: approk from the published image, one `script` executor and one example action. Nothing else is needed.

```sh
cd examples/quickstart
mkdir -p secrets
openssl rand -hex 32 > secrets/secret.key
printf '%s' 'choose a long password' > secrets/bootstrap.password
export APPROK_VERSION=1.0.0-rc3   # a tag from https://github.com/WackEarl/approk/releases
docker compose up -d
```

Open <http://localhost:8080>, sign in as `admin` with the password from `secrets/bootstrap.password`, and create a client for your bot:

```sh
docker compose exec approk approk client add my-bot --actions hello
```

The token is printed once. Request the example action with it and approve the run in the web UI:

```sh
curl -s -H "Authorization: Bearer <token>" -H 'Content-Type: application/json' \
  -d '{"reason": "try approk"}' http://localhost:8080/api/v1/actions/hello/runs
```

Files:

- `compose.yaml`: the service, the volumes and the capability set the image needs (see [docs/deployment.md](../../docs/deployment.md)).
- `config.yaml`: the server configuration. Set `server.base_url` to your public `https://` URL when you put a reverse proxy in front.
- `actions/hello.yaml`: the example action. The reference for the format is [docs/actions.md](../../docs/actions.md).

Plain HTTP on `localhost` is for trying it out. For real use put approk behind a reverse proxy with HTTPS (see [docs/deployment.md](../../docs/deployment.md#reverse-proxy)).
