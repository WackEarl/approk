## What

- Every page shows the running version in a small footer link to a new status page.
- New status page `/status` (behind the sign-in, any role): version, commit, build date, uptime since start, and a traffic light for the database (the same check as `/readyz`, now shared in one function) and for Web Push (on, or off when not configured).
- Optional update hint, off by default: `ui.update_check: true` lets the status page show that a newer stable GitHub release exists. The lookup runs in the background, is cached (6 h, 30 min after a failure) and never blocks a page; development builds and release candidates are not compared.
- Release builds carry the commit and its date: `main.commit` / `main.date` in `.goreleaser.yaml`, `COMMIT` / `DATE` build args in the Dockerfile and `release.yml`. A `go build` in a Git checkout falls back to the Go build information; otherwise the page shows "unknown".
- No paths, configuration or secrets are shown; all values are escaped by `html/template`.

## Tests

- Page tests: build values, lights (ok, failed after shutdown, push on/off), sign-in required, footer on every page including the sign-in page, escaping of build values, update hint states.
- Unit tests: update checker (non-blocking, cache, failure keeps the last value, drafts/pre-releases ignored), version comparison, formatting helpers.
- Browser test `TestStatusPageBrowser` at 1280 and 390 px (footer size and tap target, no horizontal scroll, link to the page, contents, update hint); `/status` added to the axe page list.
- `TestStatusPageBrowser` is added to the CI browser job.
