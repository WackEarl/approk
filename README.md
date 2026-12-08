<p align="center">
  <img src="assets/logo.svg" alt="approk logo" width="420">
</p>

# approk

**Action service for bots with human approval.**

approk is a standalone service, written in Go and shipped as a single static
binary and container image. Bots or scripts request **actions** over MCP or
REST, and risky actions only run after a **human approves** them in a
mobile-first web UI that shows the complete code.

Planned highlights:

- Fixed actions defined in YAML and ad-hoc scripts submitted by clients.
- An action is split into a few short parts (the limit is configurable), each with its own test and, depending on its category (`reversible`, `irreversible`, `safe`), a revert or backup.
- One approval per run, with a deny button and binding to the exact submitted code.
- Dry-run mode, per-target locks, timeouts and rate limits.
- Built-in login (password, optional TOTP) and per-client API tokens with their own permissions.
- Searchable audit log and per-run archive in SQLite.

## Status

Early design stage. There is no implementation yet; the specification is being
reviewed. See [SPEC.md](SPEC.md) (written in German).

## License

[MIT](LICENSE)
