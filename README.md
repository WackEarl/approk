<p align="center">
  <img src="assets/logo.svg" alt="approk logo" width="420">
</p>

# approk

**Action service for bots with human approval.**

approk is a standalone service, written in Go and shipped as a single static
binary and container image. Bots or scripts request **actions** over MCP or
REST, and risky actions only run after a **human approves** them in a
mobile-first web UI that shows the complete code.

Highlights:

- Fixed actions defined in YAML, saved actions submitted by clients and
  stored after a human review, and ad-hoc scripts.
- An action is split into a few short parts (the limit is configurable with
  `limits.parts.max_count`), each with its own test and, depending on its
  category (`safe`, `reversible`, `irreversible`), a revert or backup.
- One approval per run, bound to the exact submitted code (`code_hash`) and
  the approved decision (`binding_hash`); a second confirmation step for
  irreversible parts; deny with a reason.
- `approval: none` for fixed and saved actions whose parameters are all
  restricted (choices, booleans, bounded numbers, strict patterns).
- Dry runs, per-target locks, timeouts, retries, rate limits and cooldowns.
- Built-in login (local users with passwords) and per-client API tokens with
  their own permissions.
- Searchable audit log and a per-run archive (code and logs) next to SQLite.
- Mobile-first web UI, installable as a PWA, embedded in the binary.

## Status

Stage 1a is implemented: fixed, saved and ad-hoc actions, approval UI,
`script` and `ssh` executors, archive, audit, REST API and web UI. MCP tools,
live log streaming, callbacks and TOTP follow in later stages. See
[SPEC.md](SPEC.md) (written in German) for the full design.

## Quick start

```sh
go build -o approk ./cmd/approk
cp examples/config.yaml config.yaml        # adjust paths and executors
APPROK_BOOTSTRAP_USER=admin APPROK_BOOTSTRAP_PASSWORD='a long password' ./approk serve
```

Then open `server.base_url` in a browser. Create API clients in the admin
page or with `approk client add`.

- [Deployment and container image](docs/deployment.md)
- [ssh executor and wrapper setup](docs/ssh-executor.md)
- [REST API](docs/api.md)
- [Example action](examples/actions/set-log-level.yaml), [ad-hoc submission](examples/adhoc.json)

## Development

```sh
go vet ./...
go test -race ./...
```

The ssh executor tests start a throwaway `sshd` on `127.0.0.1` when one is
installed; set `APPROK_REQUIRE_SSHD=1` to make them mandatory.

## License

[MIT](LICENSE)
