# Quick start with Compose

A complete, working setup: approk from the published image, one `script` executor and one example action. Nothing else is needed.

```sh
cd examples/quickstart
mkdir secrets
(umask 077
 openssl rand -hex 32 > secrets/secret.key
 printf '%s' 'choose a long password' > secrets/bootstrap.password)
sudo chown -R 65532:65532 secrets   # the image runs approk as user 65532
export APPROK_VERSION=1.0.0-rc8   # a tag from https://github.com/WackEarl/approk/releases
docker compose up -d
```

The image runs approk as the non-root user `65532:65532`, so that user has to be able to read the secret files. With the `umask 077` above they belong to you and carry mode `0600`, which the container could not read; the `chown` hands them over. Without `sudo`, use `chmod 0755 secrets && chmod 0644 secrets/*` instead (readable by every user of this host, so only on a machine that you alone use). The volumes for the data, the archive and the work directories get the right owner from the image.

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

- `compose.yaml`: the service and its volumes. The container runs as the non-root user `65532` with no capabilities (see [docs/deployment.md](../../docs/deployment.md#container)).
- `config.yaml`: the server configuration. Set `server.base_url` to your public `https://` URL when you put a reverse proxy in front.
- `actions/hello.yaml`: the example action. The reference for the format is [docs/actions.md](../../docs/actions.md).

Plain HTTP on `localhost` is for trying it out. For real use put approk behind a reverse proxy with HTTPS (see [docs/deployment.md](../../docs/deployment.md#reverse-proxy)).
