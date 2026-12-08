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
- MCP server (Streamable HTTP) with one typed tool per fixed action, plus a
  REST API. Approvals are only possible in the web UI, never over MCP.
- Live run logs (Server-Sent Events) and signed webhook callbacks.
- Built-in login (local users with passwords, optional TOTP with recovery
  codes) and per-client API tokens with their own permissions.
- Read-only document view: clients share Markdown, text or images for people
  to read; Markdown is sanitized and nothing is executed.
- Searchable audit log and a per-run archive (code and logs) next to SQLite.
- Mobile-first web UI, installable as a PWA, embedded in the binary.

## Status

Stage 1 is implemented: fixed, saved and ad-hoc actions, approval UI,
`script` and `ssh` executors, archive, audit, REST API, MCP server, live log,
callbacks, TOTP and the document view. See [SPEC.md](SPEC.md) for the full
design.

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
- [MCP server](docs/mcp.md)
- [Callbacks](docs/callbacks.md)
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
