## What

- The update hint on the status page is now **on by default**. `ui.update_check: false` switches it off.
- `ui.update_check` is a pointer, so an unset value (on) is told apart from an explicit `false` (off).
- The status page asks the GitHub releases API (`api.github.com`, no token) for the latest release at most every 6 hours, in the background and cached.
- Docs, the example configuration and the CHANGELOG (`[Unreleased]`) say so.

## Tests

- `TestUpdateCheckDefaultAndParsing`: unset and a `ui` section without the key are on, explicit `true` is on, explicit `false` is off, a non-boolean value is refused. With the old default (off when unset) the test fails.
- Tests never call the real GitHub API: the checker tests use local stub servers, and the server in the other tests does not enable the check (it is only enabled by `serve` from the configuration). The CI quick start only requests `/readyz` and the API, never `/status`, so it starts no lookup.
