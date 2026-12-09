# Contributing to approk

Thank you for helping. Bug reports, ideas, documentation fixes and code are all welcome.

By taking part you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md). To report a security problem, **do not open an issue**; see [SECURITY.md](SECURITY.md).

## Ask first for larger changes

For anything bigger than a small fix, please open an issue first and describe the problem and the idea. approk makes security decisions, so design questions (approval flow, sandbox, permissions) are better settled before code is written. [SPEC.md](SPEC.md) describes the design and the decisions made so far.

## Build and test

You need Go (the version in `go.mod`).

```sh
go build ./cmd/approk
gofmt -l .                 # must print nothing
go vet ./...
golangci-lint run          # golangci-lint v2, config in .golangci.yml
go test -race -count=1 ./...
```

Some tests need external programs and skip when they are missing. CI makes them mandatory, and you can too:

```sh
APPROK_REQUIRE_NODE=1 APPROK_REQUIRE_SSHD=1 go test -race -count=1 ./...
```

- `node` runs the JavaScript tests of the web UI (`internal/server/testdata`).
- `sshd` and `ssh` run the `ssh` executor tests against a throw-away server on `127.0.0.1`.
- `APPROK_REQUIRE_LANDLOCK=1` makes the Landlock tests mandatory (needs a kernel with Landlock).
- `shellcheck` checks `contrib/*.sh`.

The `docker` executor runs against a fake Docker API in the unit tests. `TestDockerIntegration` needs a real engine behind a socket proxy; see the README and `.github/workflows/ci.yml`.

## Style

- `gofmt` and `go vet` are clean, and `golangci-lint` reports nothing.
- Keep it simple: standard library first, a new dependency needs a reason.
- Errors are returned with context; user-facing messages are plain English.
- Comments explain *why*, not what.
- Anything that changes what runs, who may approve or what a script can reach needs a test that fails without the change.

## Tests

Every change needs tests. For a bug fix, write the regression test first and check that it fails without the fix. For a new feature, test the normal path and the refusal paths (wrong permission, stale approval, bad input).

## Pull requests

1. Fork the repository and create a branch from `main`.
2. Make one coherent change per pull request, with tests and documentation (`README.md`, `docs/`, `SPEC.md` when the design changes, `examples/config.yaml` for new options).
3. Add a line to the `Unreleased` section of [CHANGELOG.md](CHANGELOG.md) for anything a user would notice.
4. Make sure the checks above pass; CI runs them too and must be green.
5. Open the pull request and fill in the template. Describe the problem, the change and how you tested it.

Commit messages are short and in the imperative ("Fix stale approval after restart"). Write issues, pull requests, comments and code comments in English.

## Stability

What stays compatible between versions is written down in [docs/stability.md](docs/stability.md). Please read it before changing configuration keys, the REST or MCP API, database migrations or the action YAML format.

## Licence

By contributing you agree that your contribution is licensed under the [MIT licence](LICENSE) of the project.
