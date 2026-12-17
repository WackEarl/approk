# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed

- A sign-in with a user name that cannot exist (for example one of several megabytes) is answered like an unknown user and recorded in the audit log in a shortened form, and it shares one throttle key instead of creating a new one per name.
- A successful sign-in no longer stays counted against the per-user-name and per-address limits: the 50th sign-in from one address (or for one user name) used to lock it for 15 minutes. The failures of other attempts stay counted, so a sign-in does not clear what guesses have built up.
- `approk validate`, `approk doctor` and the start log now also warn about a plain `http://` `server.base_url` on another machine: the sign-in cookie is then not marked `Secure`, no HSTS header is sent and passwords cross the network in clear text. The `docker run` and Compose examples publish the port on `127.0.0.1` only.
- Disabling or deleting a saved action, or setting `approval: disabled` on a YAML action, now also stops what is already open: a pending approval of the action can no longer be approved (it ends as `stale` and the run has to be requested again once the action is enabled), a manual dry run is refused, and an approved run that is still waiting for a slot or for its locks halts with the message "not started" instead of running. Before, such a run still ran. Ad-hoc scripts and reverts of finished runs are not affected.

## [1.1.0-rc1] - 2026-12-16

First release candidate of 1.1.0, the feature release after 1.0.5: four eyes (`approvals.min_approvals`), a standing approval with an end and a revocation (`approval_until`), a risk line in the approval view, a document link and an optional comment on approve, review by a second client, ad-hoc scripts as templates, parts that restart approk itself, example actions, and the limits of a run request and of a submission checked in one step with the insert (races fixed).

> **Upgrading from 1.0.5:** take a backup first (`approk backup <file>`). There are six database migrations (`0010` to `0015`); they run at the start and cannot be undone (see "Downgrading" below). Every new configuration key has a default that keeps the behaviour of 1.0.5: `approvals.min_approvals` (1), `templates`, `actions.install_examples`, `limits.restart_wait`, `review`. With the default `ui.safe_patterns`, existing safe parts can now show new warnings (see the note under "Safe patterns"); they still load and run. An instance that ran an intermediate build of the standing approval (commit `1e49013` or `ac586b0`) must be repaired by hand, see the note under migration `0014`. This is a release candidate: test it, do not promote it to production.

### Added

- A run request can name a document, `document_id` (`POST /actions/{id}/runs`, ad-hoc `POST /runs`, the MCP tools `action_<id>`, `approk_run_action` and `approk_submit_script`). A client can only name a document of its own: an id of another client is refused with the same message as an id that does not exist (a person requesting a run can name any). The approval page says which client attached it and that approk has not checked it, links it and shows a preview before the parts (Markdown with tables and code blocks, text or an image), the run page links it, and the push notification has a read-only "Document" button (`doc` in the push message). It is only a pointer for the approver: not part of any hash, no new state, no versioning. The same request with another document is a request of its own (no deduplication): an open request is only taken for a duplicate when the document is the same. "Request again" of a stale run keeps the document, or leaves it out if it was removed since. Database migration `0015`: column `runs.document_id`. The service worker cache is `approk-ui-v25`.
- Approve takes an optional `comment` like Deny, for approvals (`POST /approvals/{id}/approve`, the web form) and for storage reviews (`POST /action-submissions/{id}/approve`). Denials take `comment` too; `reason` stays as an alias. The comment is stored with the decision (up to 2000 characters), shown on the approval and run pages and audited. The requester gets it as `approval.comment` in `GET /runs/{id}` (for storage reviews `comment` of the submission), in `approk_get_approval`, and as `comment` in the callbacks `approved`, `denied`, `action_submission_approved` and `action_submission_denied`. With `approvals.min_approvals` above 1 every approver's comment is kept with the vote (`votes[].comment`, also for a denial): the comment of the approval or the version (the one the requester reads, also in `approk_get_approval` and the callbacks) joins the comments of all approving votes, one line per vote with the name of the voter (`alice: Draft A` and `carol: Draft B` on two lines, in the order of the votes, votes without a comment add nothing), never only the last one, and every vote keeps its own in the list of votes; with one approval needed the comment stays as typed; a vote of a user who is no longer an active approver is not part of it (it stays in the list of votes with `counts: false`, for information only), a comment with several lines is indented from its second line on so that it cannot look like the line of another voter, and every invisible format character (direction overrides, zero-width characters, tag characters; not the joiners U+200C and U+200D of emoji) is removed from a comment (the same migration adds the column `comment` to `approval_votes` and `submission_votes`). `deny_reason` stays in the responses as the old name for a decision that was not an approval. The web form has one comment field for both buttons. It does not change any hash.
- Risk line in the approval view (against approval fatigue): the warnings of a run are condensed into one line at the top of the summary, for example "2 warnings: rm, protected path", and are shown in plain words; the details are folded away. The patterns `ui.safe_patterns` are now checked in the code of every part, not only of safe parts (in a safe part as before a contradiction of the category, in other parts a note about what the code does). The `warnings` of the API are still a list of texts; some texts changed (`safe part contains "\brm\s"` is now `safe part contains rm (deletes files), but a safe part must change nothing`). Nothing in a hash changes. The service worker cache is `approk-ui-v24`.

- Safe patterns (follow-up to the risk line, review of #119). The default `ui.safe_patterns` find more: `tee file`, `shred`, `truncate`, `find ... -delete`, `rsync --delete`, `chmod`/`chown`/`chgrp`, `systemctl start|stop|restart|reload|kill|enable|disable|mask`, `mkfs`, `kill -9`, `sed` with `-i` among other options or `--in-place`, and `docker rmi`/`prune`/`container rm`. The redirect `>` now also finds a write to an absolute path (`echo hi > /etc/passwd` was not found before) and `2> file`, `&> file`, `>| file`; `>&file` is found too; only `>&N` and `>&-` (when a blank, `;`, `&`, `|`, `)` or the end follows: `>&2x` writes the file `2x`) and `/dev/null` are exempt. Full-line comments (`# ...`) are left out before the patterns apply, except a line that has a quote, backtick or `$(` in it (it can be the middle of a quoted text that runs, so a comment such as `# don't rm files` is still read) and a line after one that ends with a backslash (bash joins the two lines); only blanks and tabs count as the indent: after a no-break space the `#` is no comment. An arrow `->` is a redirect like any `>` (`echo x ->file` writes `file`), so the text of `echo "a -> b"` is named as a false alarm. `rm` as part of a flag (`docker run --rm`) is no `rm`, and two patterns with the same name give one warning. A pattern is a hint and not a parser: a quoted `>` in a heredoc or a test `[[ a > b ]]` can still be named, and no warning does not mean harmless. Known limits: the patterns for `sed -i`, `find -delete` and `rsync --delete` look only up to the next `|`, `;` or `&` (`sed -e 's/a|b/c/' -i f` is not found) and `gsed -i` is not found. The risk line shortens the name of a long own pattern (the details keep it whole), and the second fold of the approval page is called "Warning details" for screen readers.
  > **Upgrading:** nothing to change; a configuration with its own `ui.safe_patterns` keeps it. With the default patterns, existing safe parts that use one of the new patterns (for example a safe part with `2> err.log` or `chmod`) now show a warning in the validation and on the approval page; they still load and run. Look at them with `approk validate`.
- A part can restart approk itself (`restarts_approk: true`, `ssh` and `docker` executors, a `test` is required). The approval view shows it, and it is part of the binding hash (existing hashes do not change). When approk shuts down for such a part, the run goes to the new state `restarting` (part state `awaiting_restart`) instead of `interrupted`. At the next start approk resumes the run: it reconnects, runs the test of that part with its usual retries, then the remaining parts. Only the test decides success; the exit code of the restart command is ignored. The resumed run executes exactly the approved parts (binding checked before every part). With ssh, approk waits until the restart code has ended on the target before it runs the test. If the approval no longer matches the configuration when the run continues, the run is halted without any revert. Audit entries `restarting` and `run_resumed`.
- `limits.restart_wait` (default 5m, between 1s and 24h): how long a run waits for approk to come back. When it passes, or the test does not pass in that time, the run ends `interrupted` with its locks, as before.
- Database migration `0010`: column `runs.restart_deadline`.
- Example actions: when the actions directory has no action file at start (it is missing or empty), approk writes the examples of `examples/actions`, which are built into the binary and the image. Only the examples that load with the configuration are installed, the others are listed in one log line. Existing actions are never touched, and a file is never overwritten. New: `check-disk-space` and `check-sandbox` (script executor, they work with `examples/config.container.yaml`), and `approk-doctor`, `validate-config`, `backup-database`, `restart-approk` and `approk-logs`, which act on the approk container through a docker executor (`examples/config.container-docker.yaml`). A test loads every example against the container configurations, so no example fails to load. See "Example actions" in `docs/deployment.md`.
- `actions.install_examples` (default `true`): `false` stops approk from installing the example actions.
- Review by a second client (a hint before the approval). A new client right `review` (`approk client add --review`, `review: true` in `provision`, checkbox on the admin page) lets a client answer reviews. A review is asked of one client per run that waits for approval (`pending_approval` or `dry_run`); the client that requested the run is never asked. It is requested by the policy `review.required_for` (`adhoc`, `fixed`, `revert`, action ID patterns or `group:name`) with `review.reviewers` (client names), or by hand: an approver or admin uses the button "Request review" on the approval page or `POST /api/v1/runs/{id}/reviews`. The reviewer reads the code and the parameters (masked) with `GET /api/v1/reviews` and `GET /api/v1/reviews/{id}` and answers with `POST /api/v1/reviews/{id}` (`result` `ok` or `failed`, a comment, required for `failed`, and the `code_hash` and `params_hash` it looked at). A review is bound to the code and to the parameters as the reviewer sees them (`params_hash` is the hash of the masked parameters, not of the real values, so it cannot be used to guess a secret): an answer with other hashes is refused (`409`), and a review whose hashes no longer match the run is shown as "invalid" and does not count. The answer can be changed while the run waits (every answer is audited). A review never blocks: pending, `ok` and invalid reviews change nothing; a valid `failed` review makes the approval ask for one more confirmation (web: a page of its own that shows the comment; API: `409` unless the body has `confirm_failed_review: true`). The audit log has `review_requested`, `review_submitted`, `review_skipped` and `approved_despite_failed_review`; `approved` lists how many reviews were ok, failed, pending or invalid.
- Callback event `review_requested`: delivered to the client that is asked (not to the one that requested the run), with `review_id`, `review_url`, `code_hash` and `params_hash`, signed with that client's secret. It can be named in `callbacks.clients.<name>.events`.
- Database migration `0011`: table `run_reviews`.
- Ad-hoc scripts as templates (against approval fatigue), see [Ad-hoc scripts as templates](docs/api.md#ad-hoc-scripts-as-templates) and SPEC 3.3. **Hints:** when a person approves an ad-hoc run, approk stores a 64-bit SimHash of the normalised lines of its code (comments, white space, quoted text and numbers are ignored). While a new ad-hoc run of the same client, executors and languages waits for approval, the approval page shows how many similar scripts were approved before, asks "approved N times before, save as template?" from `templates.min_similar` (default 3), and shows an exact line diff against the closest earlier approval (smallest Hamming distance, newest on a tie, at most `templates.max_distance` of 64 bits, default 8) from its archived `action.json`, as long as the archive exists (`retention.archive`) and matches its code hash. A hint never approves, skips or shortens an approval, is not part of any hash, and is not shown to clients; `GET /api/v1/runs/{id}/similar` gives it to approvers. **Save as template:** an approver or admin turns an approved ad-hoc run into a storage review for a new fixed action with exactly the code of the run (button on the run page, `POST /api/v1/runs/{id}/template`); a person still reads and approves it (3.1), and every run of the template needs its own approval. Clients cannot do this; the `id` must not belong to an existing action. Audit: `template_saved`.
- Configuration `templates` (`hints` default `true`, `min_similar` default 3, `max_distance` default 8): `hints: false` turns fingerprints and hints off.
- Database migration `0012`: tables `run_fingerprints` (deleted with the archive retention) and `saved_version_origins`. Approved ad-hoc runs from before get their fingerprint from the archive in the next janitor pass.

- Four-eyes principle: `approvals.min_approvals` (default 1, 1 to 10) sets how many different users must approve a run or a storage review. Only this setting decides; no request, action or client can set it, and with the default nothing changes. With 2 or more, an approval is a vote (new tables `approval_votes` and `submission_votes`): the run stays `pending_approval` until enough different users approved with the **same** decision (the votes carry the same binding hash, a vote for other categories or another backup choice is refused with `409`); the requester of a run (and the person who saved a run as a template) cannot add the approval (`403`); a deny ends the request at once; the deadline covers the whole request. The final binding hash and the checks before every part are unchanged. The approval page and the inbox show "1 of 2 approved", `GET /approvals` and `GET /approvals/{id}` have `approvals_given`, `approvals_required` and `votes`, the first approval sends the other approvers a push notification ("Another approval needed"), `decided_by` lists all approvers, and the audit log has `approval_voted` and `action_submission_voted`. approk warns at start when fewer users can approve than the setting asks. See [Several approvals](docs/api.md#several-approvals-four-eyes-principle), SPEC 9.1 and the limits in SPEC 16. Only votes of users who are still active approvers count: a vote of a user who was disabled, deleted or demoted afterwards stays in the history ("does not count") but is not counted while the request is open. Lowering the setting takes effect at the next vote.
- Database migration `0013`: tables `approval_votes` and `submission_votes`.
- Standing approval with an end and a revocation (`approval: none`). New field `approval_until` (a time stamp, only with `approval: none`): from then on a request needs an approval again, with the same restricted parameters. It is part of the definition and of its version, so a saved action changes it with a new storage review (a time in the past is refused when submitted; a YAML action with a past time loads with a warning). An approver or admin can revoke the standing approval of an action in the UI (action page) or with `POST /api/v1/actions/{id}/standing/revoke` and restore it with `.../restore`; the revocation names the version of the definition: another version is a new standing approval that nobody revoked (audit `standing_revocation_lapsed`, `earlier_revocation_at` and a note on the action page), and the revocation of the old version holds again if that definition comes back. Restore only works while the revocation is in force (`409` after `approval_until`) and not with `approvals.min_approvals` above 1 (`409`: one person ends a standing approval, a new definition brings it back) and can name the `version` it saw. The revocation does not stop queued runs: the answer lists the first 50 (`open_runs`, `open_runs_more` says there are more) and the action page offers to cancel them. Revoking twice is `409` and records and audits nothing again. `approval_until: null`, the zero time, a quoted date (`"2027-01-01"`) and a date in JSON are refused: write the time unquoted, in JSON as a full time stamp. Known limit: when an action file was edited while the service was stopped, the start writes no `standing_revocation_lapsed` (the action page and the API still show the "earlier revocation" note from the database). `GET /actions` has `standing_approval` (`active`, `expired`, `revoked`), `approval_until`, `revoked_by` (users only) and `revoked_at`; `no_approval` is true only while requests run without approval. Audit: `standing_revoked`, `standing_restored`, `standing_revocation_lapsed`. See [actions](docs/actions.md#standing-approval-with-an-end-approval_until).
- Database migration `0014`: table `standing_revocations`. Only for an instance that ran an intermediate build of this change (commit 1e49013 or ac586b0, where the table was migration `0013` with the key `action_id` alone): that `0013` counts as applied there, so the real `0013` (the vote tables) never ran, and the service does not start: it stops with `migration 0014…: table standing_revocations already exists`. Set such a database up new, or repair it by hand: stop the service, `DROP TABLE standing_revocations`, `DELETE FROM schema_migrations WHERE version >= 13`, start it (the revocations of that table are lost). A database that only ever ran released versions is not affected.

> **Downgrading:** a run in `restarting` is not known to older versions; let it finish or become `interrupted` first.
>
> **Downgrading:** older versions do not know the table `run_reviews`, the right `review` (they ignore it in the stored permissions) or the event name `review_requested` (a configuration that lists it does not start).
>
> **Downgrading:** an older version refuses a database with migration `0012` ("schema version is newer than this binary"); restore a backup from before the upgrade. Its configuration check also rejects the key `templates`.
>
> **Downgrading:** an older version refuses a database with migration `0013`; restore a backup from before the upgrade. Its configuration check also rejects `approvals.min_approvals`: remove it first. With `min_approvals` above 1 an older version would let one user approve alone.
>
> **Downgrading:** an older version refuses a database with migration `0014`; restore a backup from before the upgrade. An older version rejects the key `approval_until` of an action (that action does not load).
>
> **Downgrading:** an older version also refuses a database with migration `0015` (column `runs.document_id`, column `comment` of the votes); restore a backup from before the upgrade. An older version does not read the key `document_id` of a request (it refuses it as unknown) and shows no document in the approval.
>
> **Empty actions directory:** an installation whose actions directory has no action file gets the example actions at the first start, if approk can write to the directory (a read-only mount is skipped, with a log line). Set `actions.install_examples: false` to keep it empty, and also when the directory is filled later by `git clone` or configuration management (approk writes first, and a clone into a directory that is not empty fails). The installation is all or nothing: after a failed write no example is left behind.

### Changed

- Ad-hoc templates, follow-up to the review of the first version: `GET /api/v1/runs/{id}/similar` answers `200` with `{"similar": null, "note": ...}` instead of `500` when the archive of the run is gone (`retention.archive`) or does not match its code hash. The hint "Similar earlier approvals" on the approval page is shown to approvers and admins only (a viewer could see it before, which the documentation did not say). The diff against the closest earlier approval now includes executor, category, targets, timeout, dry run and restart of approk of every part, so a script that moved to another target is no longer "the same"; the sandbox of an executor is not compared, and the hint says so. "Save as template" uses the reason of the run as description when none is given. The janitor marks runs whose archive is gone or does not match (a row in `run_fingerprints` with an empty SimHash, never a candidate) and does not try them again, so they cannot keep older runs from getting their fingerprint.
- The four former example actions (`restart-web`, `set-log-level`, `pause-backups`, `enable-maintenance`) moved from `examples/actions` to `examples/templates`: they name executors and containers of `examples/config.yaml`, so they do not load with the container configuration and are no longer installed. `examples/actions` holds only actions that load.
- The pages of the web interface no longer have a footer with the running version. The version is shown on the status page only (`/status`).
- The navigation of every signed-in page has a visible "Status" link to the status page; on the status page it carries `aria-current="page"`. The sign-in page has neither the link nor the version.
- Internal, nothing changes for users: the hash formats are pinned by golden tests (`Version`, `CodeHash`, `BindingHash`; a new field in a hashed structure that is not left out when empty would invalidate every stored version, approval and archive) and are described in SPEC 4.7, which now also names `action_version` and `restarts_approk` as part of the binding hash. When the catalog cannot be rebuilt after a submission or an expiry, or an open approval's run cannot be loaded at start, that is logged instead of dropped. The lint exception for `noctx` in `internal/store` is gone (every store call takes a context).

### Fixed

- Safe patterns, follow-up to the review of #121: `>&2` followed by a carriage return or a form feed writes a file in bash (the file `2\r`), and so do `>` and `>&` followed by one; the redirect pattern is reported for them now. It named the blanks with `\s`, which RE2 reads as including CR and FF (they come in through JSON or an ad-hoc script, not through YAML); it names space, tab and newline itself now.
- Four eyes, follow-ups to the review of #117: the API answer of a storage review (`GET` and the approve and deny answers of `/action-submissions/{id}`) counted the vote of a user who is no longer an active approver in `approvals_given` (`votes[].counts` was right); it follows the page and the inbox now. The error of a vote that confirms another decision names the way out (deny the request and ask again), and SPEC 9.1 says what a vote of a user who is an approver again does. A storage review whose origin cannot be read refuses the vote, and a test holds it (before, a failed lookup was not tested).
- Revocation of a standing approval, follow-ups to the review of #118: the open runs it names include the runs that are restarting, not only the queued ones. When they cannot be listed the answer says so (`open_runs_unknown: true`, with `open_runs_more: true`) instead of an empty list that reads "none", and the action page says so and says when there are more than 50 (it swallowed the error before). The action page does not offer **Restore** while `approvals.min_approvals` is above 1 (the button always ended in `409`); the message names the way out for an action file (edit the file) and a saved action (a new storage review).
- The limits of a run request are now checked and the run is recorded in one step. Before, `rate_limit`, `cooldown`, `limits.max_pending_per_client` and the deduplication of identical open requests were checked first and the run was inserted later, so requests that arrived at the same moment all passed the check: against a cooldown of 1 h, 4 to 9 of 16 parallel requests got through instead of 1, and 16 identical requests made up to 15 separate runs instead of 1. For an action with `approval: none` that is more than one execution. The check now runs in the database transaction that inserts the run (SQLite allows one write transaction at a time, also between processes), so the first request wins and the others get the same answer as before (HTTP 429 and the audit entry `rate_limited`, or the open run for a duplicate). Messages and status codes are unchanged. See SPEC 9.4.
- The limit of open approvals is now checked and the version recorded in one step for the submission of an action too (`POST /api/v1/action-submissions`, `approk_submit_action`, saving a run as a template; follow-up to the change above, ticket #403). Before, `limits.max_pending_per_client` (open runs and open storage reviews together) and the check for an open version of the same action were evaluated first and the version was inserted later, so submissions that arrived at the same moment all passed: in 40 rounds of 16 parallel submissions of different actions against a limit of 3, 16 to 26 rounds (five measurements) accepted 4 to 8 instead of 3. Identical submissions of one action at the same moment now all get the one open version (before, the later ones could get a conflict). The check now runs in the database transaction that inserts the version, so the first submissions win and the others get the same answer as before (HTTP 429 and the audit entry `rate_limited`, or the open version of an identical submission, or 409 for another definition). Messages and status codes are unchanged. See SPEC 9.4.

## [1.0.5] - 2026-12-13

Feature release after 1.0.4: the running version in the footer, a status page with build information, checks and an update hint (on by default), and review fixes of the arguments view, the footer and the headings.

> **Upgrading from 1.0.4:** nothing to change. The update hint on the status page is on by default and asks the GitHub releases API at most every 6 hours; set ui.update_check: false to switch it off. There are no database migrations.

### Added

- Every page of the web interface shows the running version in a small footer link to the new status page.
- The status page (`/status`, behind the sign-in) shows the version, the commit, the build date and how long approk has been running, and a traffic light for the database (the same check as `/readyz`) and for Web Push (on, or off when it is not configured). It shows no paths and no secrets.
- Update hint: the status page tells when a newer stable release exists on GitHub. It is on by default. approk asks the GitHub releases API (`api.github.com`, no token) for the latest release at most every 6 hours, in the background and cached, so a page never waits for it; a failed lookup changes nothing. Set `ui.update_check: false` (also `0`, `no` or `off`, quoted or not) to switch it off; any other value stops the start with a message that names the setting.
- The release binaries and the container image carry the commit and its date (linker flags `main.commit` and `main.date`); a build from a Git checkout without them uses the build information of the Go toolchain.

### Changed

- The structured view of the arguments draws at most 2000 values; the rest of a long list or object is shown as JSON text.
- A JSON document that a call passed as a string is marked "Passed as JSON text", so it can be told apart from an object.
- Invisible and direction-changing characters in the parameters (bidi controls, zero-width characters, other control characters) are shown as <U+XXXX>.
- The link in the footer is at least 44 px high.
- The headings of the parameters and the arguments follow the page heading without skipping a level; the accessibility check treats a skipped level as a failure.

## [1.0.4] - 2026-12-13

Bugfix release after 1.0.3: a decided approval shows its status without repeating the word approval, long values of the arguments are open by default, and arguments that a call carries as JSON text are shown as a structure.

> **Upgrading from 1.0.3:** nothing to change; there are no database migrations and no configuration changes.

### Changed

- The status of a decided approval on the approval page reads "approved", "denied" or "expired" instead of "approval approved" and so on.
- Long values in the structured arguments are expanded by default. The toggle stays, says "Show less" while the value is open and "Show all (N lines)" while it is folded, so a value can still be folded away.
- A string value inside the arguments that is itself a JSON object or array, as when a call carries the arguments of another tool as JSON text, is shown with the same structure: every key on its own row, a `parts` list as cards with category badges, and code blocks for text with line breaks. The JSON text of such a value stays available under "JSON text". A string that is not a JSON object or array is shown as before. Everything is escaped.

## [1.0.3] - 2026-12-13

Feature release after 1.0.2: the arguments of a call are shown as a readable structure on the approval and run pages, and validation no longer warns about a missing block heading.

> **Upgrading from 1.0.2:** nothing to change; there are no database migrations and no configuration changes.

### Changed

- The "arguments" parameter of an approval and of a run is shown as a structure instead of one JSON line with escaped line breaks. A summary at the top gives server, tool, the number of parts and the size. Every key has its own row; a text with line breaks is a code block with real lines; every entry of a `parts` list is a card with its category badge and its code; nested objects and lists are indented. Long values show their first ten lines and fold the rest behind "Show all (N lines)", a native `details` element that works with touch and keyboard, so Approve and Deny are reached after a short scroll and nothing is left out. The original JSON text stays available under "Show raw". Everything is escaped, and arguments that are not a JSON object are shown as before.

### Removed

- `approk validate`, the action loader and the submission check no longer warn that the code of a script part has no block heading (`# --- heading ---`). Headings stay a recommendation for readability, described in `docs/actions.md`, but validation does not look for them.

## [1.0.2] - 2026-12-12

Bugfix release after 1.0.1: a push notification for an approval or a review is closed on all devices once the decision is made, and an approval that is already decided is no longer announced.

> **Upgrading from 1.0.1:** nothing to change; there are no database migrations and no configuration changes.

### Fixed

- Push notifications for an approval or an action review no longer stay on the screen after the decision. When an approval is approved, denied, expires, is cancelled by its requester or becomes stale, approk sends a close message with the same tag to the approvers' devices and the service worker closes the notification. A decision made in the browser, through the API or on another device therefore clears the notification everywhere. Browsers require every push to show something, so the close message is silent at most twice in a row (and never on Safari, which removes the subscription after three silent pushes); after that the worker replaces the notification with a quiet "Approval closed" one without sound or vibration.
- An approval or a review is announced only while it is still open: this is checked before every delivery attempt, including the retries, so an approval that is decided while a retry waits is no longer announced afterwards.
- Push messages carry a `Topic` header (RFC 8030) per approval, review and run. A push service that has not delivered the notification yet (the device is offline) replaces it with the close message instead of delivering both, so an offline approver does not get a notification for a decision that is already made.
- A second push message with the tag of a notification that is on screen, for example a retry, no longer alerts again with sound or vibration; only the test notification does.

## [1.0.1] - 2026-12-12

Bugfix release after 1.0.0: approval links opened from another site keep the session, and the web UI is compact on phones and no longer breaks words in the middle on wide screens.

> **Upgrading from 1.0.0:** nothing to change; there are no database migrations and no configuration changes.

### Fixed

- Narrow screens (phones): key/value lists such as Parameters, Target status and the run summary keep the name and the value side by side instead of putting every value on a line of its own. Parameter values keep their line breaks, wrap long lines and scroll inside the cell when they are very long.
- Narrow screens (phones): the audit log shows every entry as a compact card, with time, actor and event on the first line, the run or action below and the details after it. Words in the details wrap at spaces. The audit filters use a two-column grid, with the search field and the Search button across the full width. Below 60rem (tablets) the audit log also uses the cards, because the table would squeeze the details column there.
- Wide screens: tables no longer break words in the middle, for example "user:demo-" / "admin" or "approval_reque" / "sted" in the audit log, or client names and token prefixes on the admin page. In the audit table, time, actor, event and run / action stay on one line, the details take the remaining width, and the details wrap after ":", "_", "-", "=" and spaces; only long strings without such a boundary, such as hashes, break elsewhere. On the admin page, client names, token prefixes and the last-used time stay on one line, the callback field shrinks when space is short, and below 56rem the clients use the same blocks as on phones, so the page does not scroll sideways.
- Checkboxes keep the same size everywhere, also next to a label that wraps over several lines, and are aligned with the first line of their label.
- The session cookie `approk_session` is `SameSite=Lax` instead of `SameSite=Strict`. With `Strict`, a browser did not send the cookie when an approval link was opened from another site, for example a chat app, so a signed-in approver had to sign in again for every link. `Lax` sends the cookie on such top-level links. `HttpOnly` and `Secure` are unchanged, and every state-changing request still needs the CSRF token; browsers do not send `Lax` cookies on cross-site POST requests.

## [1.0.0] - 2026-12-12

First stable release. Compared with rc9: `approk validate`, `approk doctor` and the start log warn when `server.base_url` points at the approk host itself, and the "New user" form tells password managers that it creates an account.

> **Upgrading from rc9:** nothing to change; there are no database migrations and no configuration changes. If `approk validate` now warns about `server.base_url`, set it to the address that approvers open, otherwise approval links point at the approk host.

### Added

- `approk validate`, `approk doctor` and `approk serve` (start log) warn when `server.base_url` is left at the default `http://localhost:8080` or points at `localhost`, a loopback or an unspecified address. approk puts this address into every approval, run and document link, also those handed to clients and sent in callbacks, so such links only open on the approk host.

### Changed

- `approval_ttl` longer than `approvals.ttl` is now capped to `approvals.ttl` instead of refused, so a client can send its own deadline without knowing approk's configuration. Less than a minute is still refused.

### Fixed

- The "New user" form on `/admin` marks the username field with `autocomplete="username"` (the password field already had `new-password`), so password managers offer to save the new account instead of filling in the signed-in user.

## [1.0.0-rc9] - 2026-12-12

Ninth release candidate: Prometheus metrics, provisioning of users and API clients from files, and the removal of test mode and of the plain bootstrap password variable.

> **Upgrading from rc8:** this release has two breaking changes and a database migration. Take a backup first (`approk backup <file>`). `APPROK_BOOTSTRAP_PASSWORD` is gone: put the password of the first admin into a file and set `APPROK_BOOTSTRAP_PASSWORD_FILE`, otherwise `approk serve` stops with an error that says so. Test mode is gone too (`APPROK_TEST_MODE`, `--test-mode`); a leftover `APPROK_TEST_MODE` is ignored with a warning, and migration 9 removes the account that test mode created.

### Added

- **Prometheus metrics** on `GET /metrics`, off by default: set `APPROK_METRICS_TOKEN` or `APPROK_METRICS_TOKEN_FILE` (Bearer token, at least 16 characters, on the main address) or `APPROK_METRICS_LISTEN` (a separate address that serves only `/metrics`). The metrics are `approk_approval_requests_created_total`, `approk_approval_requests_decided_total{outcome}`, `approk_approval_requests_pending`, `approk_action_submissions_total{outcome}`, `approk_action_submissions_pending`, `approk_runs_finished_total{state}`, `approk_runs_active`, `approk_callback_deliveries_total{result}`, `approk_logins_total{outcome}`, `approk_http_requests_total{route,status}` and `approk_build_info{version}`. Labels come from small fixed sets; no user or client names, action names, run IDs or secrets. A bad setting stops the start, and `approk validate` and `approk doctor` check it.
- `approk client list` shows the callback URL of each client as a new last column. Clients without a callback URL show `-`.
- **Startup provisioning from files.** approk can create users and API clients when it starts, from files that the operator places in the container, so nobody has to run commands in the container or read a generated secret. The new `provision` block of `config.yaml` lists `users` (`role`, `password_file`) and `clients` (`token_file` and the rights of `approk client add` in snake_case, for example `actions`, `read_all_runs`), keyed by name. Only files are accepted, never a value. Provisioning only creates: an existing user or client (also a disabled, deleted or revoked one) is skipped, with a warning when its stored password or token differs from the file. All files are read and checked first; if one is missing, unreadable, malformed, too short or clashes with another client's token, the start stops with an error that lists every problem and nothing is created. Passwords, tokens and token prefixes are never logged or put in errors. Created accounts are audited with the actor `provision`. Files that every user, or the script user, can read produce warnings; the files are protected paths for scripts.
- `approk validate` and `approk doctor` check the provisioning files without touching the database (`FAIL provisioning: ...` and exit code 1 in `validate`; warnings in `doctor`).

### Changed

- The separate metrics server (`APPROK_METRICS_LISTEN`) uses the same read, write and idle timeouts as the main server, so slow or idle clients cannot hold its connections open.
- **`APPROK_BOOTSTRAP_PASSWORD_FILE` is read strictly:** one line, trailing line break removed, a regular file of at most 4096 bytes; an empty file, a file with only white space or with several lines, or a directory or pipe stops the start (only while the database has no users, as before). Leading and trailing spaces in the password are no longer trimmed. The password rules are unchanged (12 to 1024 bytes). The plain `APPROK_BOOTSTRAP_PASSWORD` is no longer accepted (see Removed). The first admin is still created only while the database has no users, so a restart never sets a changed password back.
- **Database migration 9** cleans up the account that test mode created (the disabled user `test-mode` with a password hash that matches nothing): its sessions, recovery codes and push subscriptions and settings are deleted, and the user is deleted. When that account requested a run, its row stays as a deleted user (like any deleted user), so the run still shows who asked. A user that is named `test-mode` but has a real password is not touched. Users and clients (tokens) that were created while test mode was on stay; review them on `/admin` and with `approk client list`, and revoke what you do not recognize. Migrations only go forward: take a backup (`approk backup <file>`) before upgrading.
- The browser checks of the web UI (`internal/server/a11y`) now sign in as a test user (`APPROK_UI_USER`, `APPROK_UI_PASSWORD`) instead of relying on test mode, and the approval guard tests (second confirmation, CSRF, expiry, stale approvals, code binding) run as a signed-in approver.
- The OpenAPI specification no longer lists `test_mode` and `warning` on the probe answers.

### Removed

- **Breaking: the plain `APPROK_BOOTSTRAP_PASSWORD` is gone.** The password of the first admin only comes from a file named by `APPROK_BOOTSTRAP_PASSWORD_FILE`. When `APPROK_BOOTSTRAP_PASSWORD` is still set (even empty), `approk serve`, `approk validate` and `approk doctor` stop with an error that says to use `APPROK_BOOTSTRAP_PASSWORD_FILE` instead; the value is never shown. Move the password into a file (one line, for example `printf '%s' 'a long password' > bootstrap.password`), set `APPROK_BOOTSTRAP_PASSWORD_FILE` to its path and remove `APPROK_BOOTSTRAP_PASSWORD` from the environment. An admin that the variable created earlier stays; the first admin is only created while the database has no users.
- **Test mode is gone.** The `APPROK_TEST_MODE` environment variable, the `--test-mode` flag of `approk serve` and `approk doctor`, the `APPROK_TEST_MODE_ALLOW_EXISTING` override, the start-up guard, the yellow test mode banner, the `test_mode` and `warning` fields of `/healthz`, `/livez`, `/readyz` and `/version`, and the reserved username `test-mode` no longer exist. Sign-in cannot be switched off any more; log in with a user or use a client token.
- `--test-mode` is now an unknown flag: `approk serve --test-mode` and `approk doctor --test-mode` fail with `flag provided but not defined: -test-mode` and exit code 2. A still set `APPROK_TEST_MODE` or `APPROK_TEST_MODE_ALLOW_EXISTING` is ignored, and `approk serve` (log) and `approk doctor` (output) warn that the variable was removed, so a leftover setting is not mistaken for a working one.
- The API no longer answers `409 push_unavailable` ("notifications are not available in test mode").

### Fixed

- `approk_runs_finished_total{state}` now also counts runs that end as `denied` or `expired`. Denying or expiring an approval ends the run without a `run_finished` event, so these runs were missing from the counter.
- `metrics_series_dropped_total` now also counts the samples of a gauge that are dropped because the gauge returned more than 1,000 samples.
- A gauge that returns more than 1,000 samples now keeps the first samples in label order, so the same samples stay on every scrape, and rendering no longer changes the slice that the gauge function returned.

### Documentation

- Internal design notes removed from the documentation: the draft header, the marker legend, the "Decided" and "Proposal" markers, the stage labels, the stage plan, the list of decisions, the success criterion and the proposed repository layout in `SPEC.md`, the stage lists in the README roadmap, and review finding labels in code comments. Where a marker stood for a proposed value, the text now names the configuration key and its default; the roadmap lists only possible later additions. `SPEC.md` now describes only the behaviour of approk.
- New section "Provisioning from files" in `docs/deployment.md`, entries in `docs/security.md` and the README.
- The test mode section of the README, the entry in `docs/security.md` and the variable in `docs/deployment.md` are removed.
- The README header shows the new banner (`assets/banner.svg`, dark version `assets/banner-dark.svg`) and an animated demo of a run from the request by a bot to the approval and the live log (`docs/assets/demo.gif`). It also shows the runs page and an action page as screenshots, each in a light and a dark version.
- `assets/` now also contains the icon, favicons and a 1280×640 social preview image for the GitHub repository. `assets/README.md` describes every brand asset, and `contrib/make-icons.sh` also renders the favicons and the social preview PNG. `contrib/record-demo.sh` re-records the demo GIF.

### Tests

- The race tests are about twice as fast: test binaries hash passwords with cheaper argon2id parameters (8 MiB, 1 iteration; production binaries never use them, and hashes with the production parameters still verify), and a test asserts the production defaults. Random failures of the `cmd/approk` tests (`signal: terminated`, `disk I/O error`) are fixed: services started by a test are stopped through their context instead of a signal, and `sandbox-exec` runs in a child process in its test. The CI jobs use the default `go test` timeout again.

## [1.0.0-rc8] - 2026-12-11

Eighth release candidate: a polish round after rc7. Misspelled configuration keys are reported readably, `--help` works like `help`, the log level and format can be set, and the container documentation, the quick start and the compose files now match the non-root image.

> **Upgrading from rc7:** nothing to change; there are no database migrations and no configuration changes. If you followed the old quick start or README with `umask 077` or mode `0600` secret files that belong to you, the container (user `65532`) cannot read them: `chown 65532:65532` them, as the updated documentation shows. The compose files no longer need `cap_add` for a non-root container.

### Added

- `APPROK_LOG_LEVEL` (`debug`, `info` by default, `warn`, `error`) and `APPROK_LOG_FORMAT` (`text` by default, or `json` with one object per line). An invalid value stops the command with an error that names the variable; `version`, `help` and `sandbox-exec` ignore them.
- `approk help [command]`, and `--help` / `-h` on every command, print the usage of that command to standard output and exit with 0. A real usage error still prints to standard error and exits with 2.
- The README has a command overview, an environment variable table and an "Upgrading" section, and links the CHANGELOG and the release documentation.
- CI starts the container image as the quick start documents it (non-root user, secret files handed to `65532`) and requests the example action.

### Changed

- A misspelled or unknown key in `config.yaml` or an action file is now reported with its line and its place (`line 7: unknown key "listne" in executors.local (did you mean "listen"?)`) instead of the Go type behind it. The same applies to action files.
- CI cancels a superseded run of the same pull request (`concurrency`), and the workflows no longer keep the checkout token (`persist-credentials: false`) where they do not push.

### Documentation

- The container documentation matches the image since rc6: approk runs as `65532:65532` and needs no capabilities; the secret files of the quick start and the README are handed to that user (`chown 65532:65532`, or `chmod` as the fallback), and the compose files drop all capabilities. The capability list and `--user 0:0` belong to the separate script user only. `docs/deployment.md` no longer says the secret files must be owned by root.
- The README summarises the sign-in throttle, `sandbox: none`, the client cancel API, per-request `approval_ttl`, the revert of a succeeded run, callback options, user deletion and the `provenance.intoto.jsonl` release asset, and no longer lists the Deployment page twice. Version examples no longer point at old release candidates.

### Tests

- More tests for the script sandbox helper and limits, the store (accounts, runs, saved scripts) and the admin pages. Statement coverage: sandbox 39.5% to 58.4%, store 60.5% to 85.2%, admin 62.9% to 93.3%.

## [1.0.0-rc7] - 2026-12-11

Seventh release candidate: the findings of the rc6 retest. The data directory owner is checked before the database is created, the login throttle no longer locks the real user out because of somebody else's guesses, and `approk validate` no longer says a bare `ok` for `sandbox: none` that would be refused. No database migration; rc7 opens an rc6 database.

> **Upgrading from rc6:** nothing to change. If a container that now runs as `65532:65532` (see the rc6 notes) points at a data directory of another user, approk refuses to start before it creates anything there and tells you to `chown -R 65532:65532` it (or to start the container with `--user 0:0`).

### Fixed

- The owner check of the data directory now runs before the database is opened, so approk no longer creates `approk.db` in a directory of another user before it refuses to start. When the data directory cannot be opened at all (for example it belongs to root after an upgrade of a container that ran as root), the error `unable to open database file` is followed by the `chown` hint (`65532:65532`, or `--user 0:0`). The message names which directory it is (data or archive).
- `approk listening` is logged only after the address is bound, and a prune that fails because the service is going down is no longer logged.
- The login throttle no longer locks the real user out for 15 minutes when somebody else guesses the password: the strict limit (5 attempts) is now per user name and client address together, a looser limit (50 attempts) per user name from all addresses stops guesses spread over many addresses, and the limit per address stays ([docs](docs/deployment.md#reverse-proxy)).
- `approk validate` now warns when an executor uses `sandbox: none` without a separate script user and without `sandbox.allow_unconfined: true`: its script parts are refused at run time, so a bare `ok` for the action files was misleading. `approk doctor` and the start-up log use the same words.
- The warning about a callback bearer token sent over plain http (not to the local machine) now also appears when the callback URL is set (`approk client callback`, the admin API) and once at start-up for URLs that are already stored, not only at the first delivery.

### Documentation

- Test mode in a container: publish the port on the loopback address of the host. Memory limit: Argon2 sign-in hashing needs about 256 MiB at peak.

## [1.0.0-rc6] - 2026-12-11

Sixth release candidate: the fixes of the rc5 review (login throttle, test mode, `sandbox: none`, data directory owner), the container image as a non-root user, a callback event filter, richer callbacks, per-request approval time and the revert of finished runs. The API for a client to cancel its own run (`POST /api/v1/runs/{id}/cancel`, permission `cancel`) is unchanged from rc5 and now documented and covered by tests, so a receiver can pin this version.

> **Upgrading from rc5** (database migrations 7 and 8 run automatically, and a database that was upgraded cannot be opened by rc5 again, so keep a backup):
>
> - **The container image runs as `65532:65532` now instead of root.** An install that ran approk as root has data directories that belong to root, and approk refuses to start until they are given to `65532:65532` (or the container keeps running as root with `--user 0:0`, which needs no change). See [Data directory owner](docs/deployment.md#data-directory-owner).
> - **`sandbox: none` needs a separate script user or `sandbox.allow_unconfined: true`.** Without either, script parts of such an executor are refused. `approk doctor` shows it.
> - **Test mode refuses a database with real users or runs**, and a `server.base_url` that is not a loopback address. `APPROK_TEST_MODE_ALLOW_EXISTING=1` lifts the check for a test instance.
> - **Behind a reverse proxy** keep `server.trusted_proxies` set: the login throttle now counts every attempt (user name and client address) before the password is checked.

### Added

- Docs: how a client cancels its own pending run with `POST /api/v1/runs/{id}/cancel`, and that a later approval of the cancelled run is refused ([API](docs/api.md#cancelling-a-run-from-a-client)). A test covers it. Tests also check that a client with `cancel` cannot cancel another client's run, that concurrent approve, deny, cancel and expiry decisions never conflict, and fuzz the callback signature header and the configuration parser. The CI runs the tests on arm64 as well.
- Releases also publish the build provenance attestation as the asset `provenance.intoto.jsonl`, so it can be verified offline and OpenSSF Scorecard counts it.
- README badges: latest release, test coverage (rendered by octocov in CI and stored on the `badges` branch), OpenSSF Scorecard and the container image on ghcr.io.
- The `docker` executor can read: `logs <container> [lines]` prints the last log lines (default 100, at most 1000 and 256 KiB) and `inspect <container>` prints state, health, restarts, image, ports, networks and mounts, never the environment, command line or labels. A container has to list `logs` or `inspect` in `containers` before an action may use them; a probe refuses them. Both run in a dry run. The socket proxy needs `LOGS=1` for `logs` ([docs](docs/docker-executor.md#logs-and-details)).
- Callbacks can be limited to some events per API client with `callbacks.clients.<client name>.events`, for example `[run_finished, denied, expired]`. Without the list the client gets every event; unknown or repeated names are a configuration error ([docs](docs/callbacks.md#event-filter)).
- Callbacks can carry a fixed `Authorization: Bearer <token>` header per API client, in addition to `X-Approk-Signature`, for receivers behind a gateway that requires it. Configure it under `callbacks.clients.<client name>` with `bearer_token_env` or `bearer_token_file`; the token never lives in the configuration file or the database, is never logged, audited or shown, and a missing or invalid source stops the start ([docs](docs/callbacks.md#bearer-token)).
- Callbacks of runs now carry `title`, `ticket` and `reason`, so a receiver such as a routine does not need a second request. With `log_lines` under `callbacks.clients.<client name>` (0 = off, at most 200) a client also gets the last lines of the run log as `log_tail` (masked like every log, lines cut at 1000 bytes, `log_truncated` when there is more). A client entry no longer needs a bearer token; `log_lines` alone is enough ([docs](docs/callbacks.md#log-excerpt)).
- Admins can delete users on the admin page: **Delete** (red) next to a user opens a confirmation page. In the users table **Disable** and **Enable** are neutral buttons. A deleted user disappears from the user list and can no longer sign in; its sessions end, and its second factor, recovery codes and push devices are removed. The row stays in the database, so runs, approvals and audit entries keep the name, and the username stays reserved. Nobody can delete their own account, the last admin that can still sign in, or the reserved user `test-mode`. The command line has `approk user delete <name>`, and the audit log records `user_deleted`. The database gets migration 7 (a `deleted` flag on users). `DELETE /api/v1/admin/users/{id}` still disables the user, as before.

- Revert of a run that finished cleanly. The run page of a `succeeded` run has **Request revert** (red, for approvers and admins); `POST /api/v1/runs/{id}/request-revert` does the same for the API. It creates a new run of kind `revert` (field `revert_of` on the run) from the stored revert steps and revert tests of the reversible parts, last part first, with the parameters of the original run. The revert run needs its own approval with the double confirmation and never starts by itself; it takes the locks of its targets and expires with `approvals.ttl`. Only one revert request can be open per run, and a run that was reverted successfully cannot be reverted again. Revert runs do not count against rate limits and cooldowns. Both runs link to each other in the UI and in `GET /runs/{id}` (`revert_plan`, `revert_runs`, `revert_of`), and the audit log has `revert_requested` and `revert_finished`. Clients need the new permission `request_revert` (`approk client add --request-revert`, a checkbox on the admin page, `permissions.request_revert` in the API) and can only ask for runs and actions they may use. The database gets migration 8 (`runs.revert_of`, built on migration 7 from the user-delete change).
- Docs: block headings (`# --- title ---`) in the code of a part are optional and only give a warning; `docs/deployment.md` lists all flags of `approk client add` and where to run it so that the token is not shown in a browser.
- A request can ask for a shorter time to live of its own approval with `approval_ttl` (for example `"15m"` for a risky run), in `POST /actions/{id}/runs`, in ad-hoc submissions and over MCP. It can only shorten `approvals.ttl` (at least one minute); anything else is a validation error ([docs](docs/api.md#shorter-approval-time-per-request)).

### Changed

- The theme dropdown in the header is now a sun/moon button: a moon in the light theme switches to dark, a sun in the dark theme switches to light. On the first visit the page follows the browser's colour scheme; a click stores the choice. A stored "system" from earlier versions keeps following the browser until the button is clicked. On narrow screens the button stays in the top row, next to the menu button; the UI cache is now `approk-ui-v21`.

- New look for the web UI ("soft" style): the accent is now the green of the approk logo (light `#1a7a30`, dark `#3fcf64`, both checked for WCAG AA contrast) on soft green-tinted surfaces, the header is a floating bar with the current section marked, and the lists are rows with rounded corners. Buttons and fields share one corner radius (8 px), cards and sections use 12 px and badges 6 px; nothing is pill-shaped. The status badges show an icon next to the text; `interrupted`, `stale`, `expired` and `queued_timeout` are amber now instead of red. The user state on the admin page is a badge as well, and the clients table has the same phone layout as the users table. Headings use Poppins, text DM Sans and code JetBrains Mono. The fonts are served from the app itself (`/static/fonts/`, SIL Open Font License 1.1, license texts next to the files), so the Content Security Policy stays unchanged; the UI cache is now `approk-ui-v22`.

### Fixed

- Callbacks warn (once per client) when a bearer token goes over plain `http://` to a target that is not on the local machine. `approk doctor` and the start-up log say that `network: deny` blocks TCP only below Landlock ABI 10 (UDP, for example DNS, stays possible), and the deployment guide says so too.
- The container image now runs approk as the fixed non-root user `65532:65532` instead of root. Scripts then run as that same user and rely on Landlock; to keep the separate script user, start the container as root (`--user 0:0`). **Existing installs that ran approk as root** have data directories that belong to root: give them to `65532:65532` or keep running as root, see [Data directory owner](docs/deployment.md#data-directory-owner).
- At start approk checks that its data and archive directories belong to the user it runs as, and not to the separate script user. Otherwise it stops with an error that names the directory and the `chown` command to fix it. File modes alone do not protect a directory whose owner is another user.
- `sandbox: none` without a separate script user no longer runs scripts unconfined: the part is refused unless `sandbox.allow_unconfined: true` is set, whatever `sandbox.required` says. Such a script runs as approk's own user and could read approk's database, keys and environment. `approk doctor` reports it. The approk process also makes itself non-dumpable, so a script of the same user cannot read its environment through `/proc`.
- The login throttle can no longer be bypassed with parallel requests: every attempt is counted before the password is checked, for the user name and the client address together. Passwords longer than 1024 bytes are refused without hashing, and at most 4 password checks (Argon2, 64 MiB each) run at the same time, so parallel logins can no longer use gigabytes of memory.
- Test mode no longer starts on an instance that does not look like a throw-away test instance: `approk serve --test-mode` refuses to start when the database has users other than the test account or has runs, or when `server.base_url` is not a loopback address. `APPROK_TEST_MODE_ALLOW_EXISTING=1` lifts the check.

- Users on the admin page at phone width (390 px): the Disable button was squeezed and its label broke in the middle ("Disabl/e"). On narrow screens each user is now a block with labelled lines and the actions in a row below, and button labels no longer break.
- Callback bearer token: the start-up warning for names under `callbacks.clients` that match no API client now reads correctly for one and for several names, and an unreadable token file keeps its cause (for example "permission denied") in the error. The error never contains the token.

## [1.0.0-rc5] - 2026-12-10

Fifth release candidate: the fixes for the rc4 test round (shutdown inside Docker's 10 s, private data directory, login throttle behind a proxy, log cap, run category, release-locks) and a calmer approval UI.

> **Upgrading from rc4** (no database migration):
>
> - **Script work root `/work`.** The image has a new `/work` volume (`0711`). To get the stricter setup, mount a volume or directory at `/work` and set `work_dir: /work` on your `script` executor (the container example, the quick start and the Compose snippets do it now). Without it approk keeps working as before, but it has to keep the data directory searchable (`0711`) and logs a warning at start: `a script work directory is inside the data directory`. Work directories of earlier runs stay where they are and are cleaned up as usual.
> - **The data directory is private now** (`0700`, files `0600`). approk tightens what is too open at every start and logs it (`permissions: restricted a path that was too open`). Anything else that reads `/data` as another user (a host backup job, a file browser) needs another way in, for example `approk backup`.
> - **Behind a reverse proxy set `server.trusted_proxies`** to the proxy, otherwise all clients share the proxy's address for the login throttle and the audit log.
> - **Stopping the container** now takes at most 7 s: Docker's default stop timeout of 10 s is enough and the exit code is 0. Runs that were executing become `interrupted` and keep their locks; use **Release locks** after you checked the targets.

### Changed

- Calmer approval list and decision bar: every label is the same chip (same height, radius and font size, a subtle tinted fill without an outline). On an approval card the kind ("ad-hoc", "storage review") is a neutral chip and sits in one row with the risk chips (safe, reversible, irreversible: subtle semantic colours) and the dry run chip, directly below the title. The action ID is smaller, monospace, muted and cut with an ellipsis (the full ID is in its tooltip and on the detail page); the line with requester and time is smaller and muted and no longer starts with a separator dot. In the decision bar **Approve** uses the brand green of the logo (with dark text for contrast) and **Deny** is a quiet neutral outline; the UI cache is now `approk-ui-v20`.

- The favicon, the PWA icons (192, 512 and maskable) and the `apple-touch-icon` show the green "ok" of the logo instead of the grey "a"; the UI cache is now `approk-ui-v18`.
- No white tile for the icons anymore, like the logo on GitHub: the browser favicon (`icon.svg`) is the green "ok" on a transparent background, and the app icons (PNG 192 and 512, maskable, `apple-touch-icon`) have an opaque near-black background (`#1f1f1f`); the UI cache is now `approk-ui-v19`.
- Toolchain and CI pins are current: golangci-lint v2.16.0, goreleaser v2.20.6, govulncheck v1.11.0, CodeQL action v4.39.6, `golang.org/x/crypto` v0.61.0.

### Fixed

- **Shutdown stays inside Docker's 10 s.** `SIGTERM` used to wait for open live-log streams (the HTTP shutdown ran into its 15 s timeout) and for running parts (up to 30 s), so Docker sent `SIGKILL` and the container exited with 137. Now the live log and `wait_seconds` MCP calls end first, other requests get 2 s, and executing runs are stopped (their scripts get the termination signal): the run ends as `interrupted` without a revert and **keeps its locks** until a person releases them (**Release locks**); runs that only wait for a slot or locks stay `queued` and continue after the next start. The whole shutdown takes at most 7 s (2 s HTTP, 3 s engine, 1 s each for callbacks and push) and exits with 0; the log line `service stopped` shows how long it took. A script that ignores the termination signal is killed too, together with everything it started (also processes that left its process group): after 1 s the sandbox supervisor stops all of them, after 1.5 s the process group gets `SIGKILL`, whatever `limits.kill_grace` says (that setting still applies when a run is cancelled or times out). Nothing of a `script` run outlives approk. Runs on remote targets (`ssh`, `docker`, `http`, `mcp`) are told to stop, but approk does not wait for them longer than the 3 s: if the run has not ended by then it stays `running` until the next start marks it `interrupted`, with its locks kept.
- A run without secrets no longer makes the revert path panic when it writes a status line to the run log.
- **The per-address login throttle now triggers.** Attempts that were refused only because the account was locked did not count against the client address, so a client that went on with one account after the other never reached the limit of 50 (130+ failed attempts were possible from one address). They count now, and a locked address is not extended further. **Behind a reverse proxy set `server.trusted_proxies`**: without it every client shares the proxy's address (documented in `docs/deployment.md`).
- The audit entries `login`, `login_failed` and `login_throttled` carry `client=<address>`: the address from `X-Forwarded-For` behind a trusted proxy, otherwise the TCP peer. A header from an untrusted peer is never used.
- approk's own status lines (for example `run exited with 0`) are always appended to the part log, the run log and the live tail, after the `log truncated` marker once the 1 MiB cap is reached. They were dropped before.
- `run.category` follows the categories the approver confirmed (the strictest of the parts) instead of staying at the proposed value.
- `POST /api/v1/runs/{id}/release-locks` and the **Release locks** button say `no locks to release` when the run holds none (still 200, `released` is empty, no audit entry); with locks the answer lists the released targets (`released`) and the audit entry names them.

### Security

- **The data directory belongs to approk alone.** It is created `0700`, files in it `0600`, subdirectories `0700` (umask `077` while the database is opened), and `approk backup` creates a missing directory `0700`. At every start approk restricts what is too open (data directory, database with `-wal` and `-shm`, `vapid.pem`, backups, the archive directory) and logs `permissions: restricted a path that was too open` per path; symbolic links are never followed. The script user could reach the data directory before.
- **Script work root outside the data directory.** The image creates `/work` (`0711`: searchable, not listable) and the container example, the quick start and the Compose snippets set `work_dir: /work`, so nothing in `/data` is reachable for the script user. With the default work root inside the data directory (existing configurations) the data directory has to stay `0711`: approk keeps working, restricts everything else in it and logs a warning that tells you to set `work_dir`. **Upgrading:** add `work_dir: /work` to the `local` executor and mount a volume at `/work` to get the stricter setup; kept work directories of earlier runs stay where they are.

## [1.0.0-rc4] - 2026-12-09

Fourth release candidate: new executors (http, mcp), Web Push, live status, the remaining revert and "Request again", and the fixes of the review rounds before 1.0.

> **Breaking since rc3:** stored secrets are now sealed with Argon2id and carry a `v2:` prefix. Values without it are rejected with `unsupported secret format: re-create secrets`. Existing instances cannot read their stored secrets (secret parameters, TOTP secrets, callback secrets) anymore: set the instance up fresh with a new database, or re-create the secrets.

> **New opt-in setting `server.trusted_proxies`:** behind a reverse proxy, the login throttle then counts the real client address from `X-Forwarded-For` (only for requests from these proxies). Without the setting the header is ignored as before.

### Added

- Community files: `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md` (Contributor Covenant 3.0), issue forms for bugs and feature requests, a pull request template and `docs/stability.md` (what stays compatible between versions, upgrades, no downgrades). (#33)
- Documentation: a Compose quick start with an example action (`examples/quickstart`, checked by a test), the action reference `docs/actions.md`, and in `docs/deployment.md` health checks (`/livez` vs `/readyz`), a complete backup list (database, secret key, archive, actions and configuration, VAPID key), restore, upgrade and downgrade, and retention. (#34)
- OpenAPI 3.1 description of the HTTP API (`api/openapi.yaml`, see [REST API](docs/api.md#openapi-description)): every endpoint of `/api/v1`, the probe, status and MCP endpoints, with parameters, request and response schemas, the error format and the authentication each operation needs (bearer token, session cookie and CSRF token; `x-approk-access` names the role). The server serves it at `GET /api/v1/openapi.yaml` for every caller that may use the API. Tests keep it in step with the code: every registered route must be in the description and the other way round, the document must validate, the access level of every operation must behave as described, and the answers of a run through the API must match the schemas. The checks use `github.com/getkin/kin-openapi` v0.154.0 (tests only; it is not linked into the binary). (#37)
- Web Push for the PWA (`docs/push.md`): approvers get a notification on their devices when an approval or a storage review is waiting, and optionally (per user, off by default) when a run halts or fails. Standard Web Push with VAPID and encrypted payloads, to the browsers' own push services (no Firebase, no extra account). Users opt in per device on Account → Notifications (**Enable notifications**, test notification, device list with **Remove**; iOS and iPadOS 16.4 or later need the app on the Home Screen, and the page says so). The payload is only a title, the action name and a path; the click opens the page and nothing is ever approved from a notification. The VAPID key is generated on first start as `<data>/vapid.pem` (mode 0600) or comes from `push.vapid_key_file`, and is never logged. Deliveries are queued (never block a request), retried with backoff on 429 and 5xx, devices are removed on 404 and 410, and the endpoints are reached over https and public addresses only. New audit entries `push_subscribed`, `push_unsubscribed` and `push_device_removed`; new config section `push`; new engine event for local listeners, `action_submission_requested`, which is not sent as a callback. The sender is `github.com/SherClockHolmes/webpush-go` v1.4.0. (#26)
- The `mcp` executor (`docs/mcp-executor.md`): parts with `language: mcp` call tools that the executor configuration defines (`call <name>`) on one MCP server over Streamable HTTP and check the result (`isError`, values of the structured or JSON text result, `text_contains`). Action parameters fill `${name}` placeholders in argument values as data. approk checks the tools and the arguments against the tool's input schema when a run is requested (a mismatch refuses the request, an unreachable server adds a warning) and again before every script. Same network limits as the `http` executor (only the configured URL, no redirects, no proxy, TLS verified, size and time limits, secret headers by reference). approk is only a client: it offers the server no sampling, roots or elicitation, and approvals never happen over MCP. Read-only calls serve as live status probes. Example: `examples/actions/pause-backups.yaml`. (#25)
- Docker executor: validation refuses a docker part whose `targets` do not match the containers its code touches (review finding D4). Every container that the code, precheck, test, revert or backup of the part touches must be listed as `container:<name>`, and every `container:<name>` target must be one of them. `exec <command>` counts as the container of the configured command. Targets with another prefix are not checked. The refusal names the container and the missing target. Existing docker parts without matching `targets` are refused when they load and need `container:<name>` added to `targets`. (#24)
- Docker executor: tests for the review findings that were only checked statically (D7). A truncated exec stream fails the part (D5), the start-up log warns about unencrypted endpoints as `approk doctor` does (D3), and an integration test against a real Docker Engine checks that an allowlisted name only reaches a container with exactly this name (D1). The existing tests for D1, D2, D6 and D8 stay. (#24)
- Live status next to fixed actions (`docs/live-status.md`): executors of type `docker` and `http` define read-only `probes`, and YAML actions list them in `status: [alias/probe]`. The action list and the action page show `ok`, `not ok` or `unknown` (with the reason) for each probe; the page does not wait for a target, a script fills in the current state (every 30 s while visible, and a "Check again" button). Results are cached (default 15 s), refreshed at most every 5 s, shared by all callers, and limited to 4 probes at a time. `GET /probes/<alias>/<probe>` returns the state as JSON for signed-in users. (#21)
- Validation refuses an action whose http code uses a `${parameter}` that the action does not define, and warns when such a parameter is optional without a default. Before, this only failed in the run. (#21)
- Button "Start remaining revert" on the run page of a `halted` run (`POST /runs/{id}/revert`, `remaining_revert` in `GET /runs/{id}`). It reverts, backwards, the reversible parts that were left changed, each with its revert test and the outputs of the earlier parts. It needs a signed-in approver or admin and a second confirmation that shows the exact parts; API tokens cannot use it. It cannot start twice, takes the locks of the run, is refused when the configuration changed since the run or the work directory is gone, and is written to the audit log. (#22)

- PWA polish (`docs/pwa.md`): the manifest is complete (`id`, `short_name`, `lang`, shortcuts, PNG icons 192 and 512, a maskable icon), pages carry the iOS meta tags and an `apple-touch-icon`, a static offline page replaces the browser error when the network fails during a navigation, and a new version of the interface is announced with a "Reload" banner instead of being activated under an open form. The service worker still caches only the interface, never pages or API answers. `contrib/make-icons.sh` renders the PNG icons from the SVGs. (#23)
- Button "Request again" on the approval page and run page of a `stale` run (`POST /runs/{id}/request-again`). It creates a new request for the same action, parameters, ticket and reason under the current configuration; the new run needs its own approval and is never started or approved by it. It needs a signed-in approver or admin, returns an already open identical request instead of a second one, refuses actions that no longer exist or need no approval, and is written to the audit log (`requested_again`). (#23)
- Release pipeline (`docs/releasing.md`): a version tag now builds and publishes the Linux binaries (amd64, arm64) with `SHA256SUMS`, an SPDX SBOM per binary and a keyless cosign signature of the checksums, plus the container image on ghcr.io (tags `x.y.z`, `x.y`, `x` and `latest` for final releases) signed with cosign and carrying SBOM and build provenance attestations. The release notes come from this file. Pull requests check the release configuration with a snapshot build. (#31)

### Security

- Login throttling behind a reverse proxy: the per-address limit (50 failures in 15 minutes) counted every client behind the proxy as one address, so anybody could lock out all sign-ins. The new opt-in setting `server.trusted_proxies` (IP addresses or CIDR ranges) makes approk take the client address from `X-Forwarded-For` for requests from those proxies: the rightmost entry that is not a trusted proxy, so entries a client writes itself are never used. Without the setting the header is ignored as before, and approk logs a warning once when sign-in requests carry it. See [Reverse proxy](docs/deployment.md#reverse-proxy). (#41)
- The login limiter keeps at most 10 000 keys and removes stale ones at most once a minute instead of on every failure, so failed logins for many different user names can no longer grow its memory without bound or make every failure scan all keys (1.3 ms per failure at 100 000 keys before, at most about 0.16 ms now; 0.2 µs in the normal case). When it is full, unlocked keys are dropped first. (#41)
- `ssh` executor: file transfers, output reads, status checks, kill and cleanup now end with their deadline (the run's cancel and `limits.run_timeout_max`, the request, or a fixed time) by closing the connection. Before, a target that stopped answering after the handshake (a hanging wrapper or a network black hole) blocked these calls forever, and cancel and the run timeout did not help. A kill request is bounded by the kill grace plus 5 s. Outputs are cut off at `limits.max_value_bytes` while they are read instead of after the whole answer was buffered, and the other wrapper answers and stderr are capped at 64 KiB. (#41)
- Outbound requests to callback and push endpoints (`netguard`): a NAT64 address (`64:ff9b::/96`) or a 6to4 address (`2002::/16`) is now judged by the IPv4 address it contains, so it can no longer reach a private, link-local (cloud metadata) or loopback target; the local-use NAT64 prefix, Teredo, `fec0::/10`, `192.0.0.0/24`, `198.18.0.0/15` and `240.0.0.0/4` (including `255.255.255.255`) are refused, and push endpoints no longer count them as public. A callback to one of these reserved ranges over plain HTTP is refused now too. (#40)
- Web Push: `POST /me/push/resubscribe` no longer deletes the device of another account that already has the new endpoint. It answers 409 `endpoint_in_use` and changes nothing; the account page's normal subscribe still moves an endpoint on purpose. (#40)
- Approvals: when the sandbox configuration changed and the approval cannot be loaded, users see a fixed message instead of the raw database error (UI and API); the error is written to the server log. (#40)
- Release pipeline: the container image of a release is built without the GitHub Actions cache, so it cannot depend on cache entries written by other workflow runs. (#40)
- The key from `APPROK_SECRET_KEY` is now stretched with Argon2id (1 pass, 64 MiB, 4 lanes) instead of a single SHA-256, so a short passphrase is much harder to guess from a copy of the database. **Breaking:** all sealed values (secret parameters, TOTP secrets, callback secrets) now carry a `v2:` prefix, and values without it are rejected with `unsupported secret format: re-create secrets`. Secrets stored by earlier versions can therefore no longer be read: existing installs must re-create their secret parameters, TOTP secrets and callback secrets, or start with a new database. (#39)
- Code-scanning findings (CodeQL) before 1.0: the archive writer and the log reader work through `os.Root`, and the archive writer checks part IDs, file names and file extensions again right before it writes, so a name from a definition cannot lead outside the run archive even if the validator is bypassed; the redirect check after sign-in names the second-character rule explicitly; the interpreter for the syntax check is chosen from fixed names; the secret-masking replacer is built without size arithmetic. (#39)
- Script executor: when the kernel has no Landlock and there is no separate script user, nothing would confine a script, so approk now refuses the part (fail closed) instead of running it unconfined. The approval view shows the refusal beforehand, the start-up log and `approk doctor` warn, and `approk doctor` exits with 1. The new `sandbox.allow_unconfined: true` runs such scripts anyway, for hosts where the surrounding container or machine is the isolation; it is part of the isolation that open approvals are bound to. A separate script user (`run_as`, root) or Landlock keeps working as before, and profile `none` is unaffected. Scripts of every profile except `none` now also run with `no_new_privs` (Landlock sets it itself; without Landlock the separate user is the only confinement, and a setuid program must not lift it). This matters for kernels without Landlock (for example Unraid), where scripts used to run unconfined with only a warning. (#28)
- Fuzz tests for the action parser, the validator, the hashes (`code_hash`, `version`, `binding_hash`), parameter checking and target resolution (`internal/action/fuzz_test.go`); CI runs each target for a short time. (#36)
- Accessibility: a skip link to the main content, a visible focus ring (`:focus-visible`) on everything that takes focus, `scope="col"` on all table headers, a name for the state filter, a labelled and keyboard-scrollable live log, and screen reader text for the approval counters. An automated axe-core check in a real browser (light and dark theme, main pages, focus and skip link) runs in CI (`internal/server/a11y`, `TestAccessibilityAxe`). The UI cache is now `approk-ui-v17`. (#35)
- Security basics: `SECURITY.md` (private reporting through GitHub), `docs/security.md` (what approk protects against and what it does not), Dependabot for Go modules, GitHub Actions and the Dockerfile, and CodeQL for Go, JavaScript and the workflows. (#32)

### Fixed

- `ssh` executor: the SSH handshake now also ends with the caller's context, not only with `connect_timeout`, so a target that accepts the TCP connection but never sends an SSH banner cannot hold a canceled call. (#41)
- `ssh` executor: when a request ended with its context, the connection was closed, so the cleanup of the remote work directory at the end of the run failed and left it behind. The cleanup now reconnects once. If it still cannot remove the work directory, the run gets a cleanup time and the janitor removes it later. (#41)
- Login throttling: IPv6 client addresses are counted per /64, so a client cannot reset its count by rotating within its /64. IPv4 addresses are unchanged. (#41)
- Releasing the locks of a finished run no longer waits for the pauses between retries while the service shuts down. (#41)

Fixes for the findings of the architecture review before 1.0:

- A manual reload of the actions (`POST /api/v1/admin/reload`, the admin page) raced with the background poll for changed files (data race on the stored directory signature). The signature is now only read and written under the catalog lock. (#41)
- Retention: kept work directories (after a reverted, halted or interrupted run) were never removed, because the cleanup did not load the parts of the run and so found no executor; it then cleared the due time as if it had succeeded. The cleanup now removes them, and the archive cleanup skips directories that are not runs (such as `documents`) explicitly. Errors of the retention job (reading the archive, removing a directory, database errors) are logged instead of being dropped. Expired sign-in sessions are deleted by the same job; before, every login left a row behind for good. (#41)
- Releasing the locks of a finished run is retried twice when the database fails (for example busy). If they still cannot be released, approk logs an error and writes the audit entry `locks_release_failed`, so the locks can be released by hand instead of later runs on the same targets timing out without a visible cause. Failed writes of a dry run result and of a work directory cleanup time are logged. The run page now offers **Release locks** for every finished run that still holds locks, not only for interrupted runs (the API already allowed it). (#41)
- A run resolves its lock targets once, with the error checked, instead of a second time with the error dropped; an attached file that cannot be decoded fails the part instead of being sent empty. (#41)
- Shared documents: the HTTP status of a rejected document no longer depends on the wording of the error. A document over the size limit answers 413 `too_large` (error class `docs.ErrTooLarge`), every other rejection 400; before, a bad attachment name that contained "the limit is" answered 413. The message of the size error is now `invalid document: too large: N bytes, the limit is M`. (#41)

Fixes for the known findings of the stage 2 review:

- Secret masking in `http` and `mcp` run logs: values are masked longest first, so a rotated token that starts with the old token is masked completely instead of leaving the end of the new token visible. (#40)
- Request again: if the action stops needing an approval while the new request is created, the request is refused with 409 instead of only writing a log line, so it can never start without a human decision. (#40)

- Web Push: a service worker `pushsubscriptionchange` handler re-subscribes when the browser replaces or expires a subscription and swaps the endpoint on the server (`POST /api/v1/me/push/resubscribe`, same device, label and age, audit entry `push_resubscribed`); the service worker cache is now `approk-ui-v16`. (#27)
- Web Push: a slow or hanging push service no longer delays other notifications. Deliveries run side by side with at most 16 in flight and 4 per push service host, a slot is held only while a request runs (not during a retry wait), and the queue is bounded. (#27)
- `mcp` executor: submitting a run no longer waits up to 15 s for an MCP server that is down. The submit-time check has a 4 s limit and skips the server for 30 s after it failed; the check before every call still decides (safety is unchanged), and the engine caps the whole check at 10 s. (#27)
- `mcp` executor: `read_only` is enforced with the tool's `readOnlyHint`. A call marked `read_only` on a tool that does not announce `readOnlyHint: true` is refused in the request check, in dry runs, in probes and before the run. The hint is the server's own claim; `docs/mcp-executor.md` says what that does and does not guarantee. (#27)
- `http` and `mcp` executors: a secret header from a file is read again when the file changes (modification time or size), so a rotated token needs no restart. A file that is gone or empty fails the request instead of using the old value; values are never logged, and earlier values stay masked. (#27)
- `http` executor: the TLS client certificate is only presented to the `base_url` host, not to `redirect_hosts`. (#27)
- Live status: `GET /probes/<alias>` returns all probes of one executor alias in one response, and the pages use it, so a page sends one request per alias instead of one per probe. `GET /probes/<alias>/<probe>` stays. (#27)
- A halted run whose remaining revert reverted everything that can be reverted now ends as `halted_reverted` ("halted, rest reverted") instead of `halted` again, so it can be told apart from a run that still has parts to revert. It still notifies like a halted run. (#27)
- Parameters: a string value with invalid UTF-8 is refused. JSON turns invalid bytes into U+FFFD, so two different values could have had the same binding hash (found by the new fuzz test; not reachable through the JSON API, which never delivers invalid UTF-8). (#36)
- Approval page: when the sandbox configuration changed and approk cannot save the approval as stale (database error), the page no longer offers Approve, Deny and Start dry run, which every click would refuse with 409. It says why instead, and `GET /api/v1/approvals/{id}` returns the reason as `blocked`. (#30)
- Docker executor: a test and documentation pin that names are looked up again on every run and every operation, so a container that dockerMan recreated (same name, new ID) is reached under its new ID and never under the old one. No behavior changed; the lookup already worked this way. (#29)
- Context handling: records of a change that is already made no longer depend on the request that made it. The audit entry (engine, web server, user administration), the archive `run.json` of an expired approval, the rebuild of the action catalog after a storage review, a saved-action change or a reload, and the removal of a document's database row now complete when the client has gone away or the service is shutting down; before, the entry could be lost or the catalog could stay stale until the next change. The cleanup of a status probe's work directory has a one minute limit, so a target that stops answering cannot hold a probe slot. A client that goes away is answered with `499` and logged quietly instead of `500` and an error. (#42)

### Changed

- Internals: `context.Context` is passed through the store, the engine and the services around them. Every store method takes a context and uses the `database/sql` `*Context` calls; HTTP handlers pass the request context and MCP tools their call context, so a client that goes away cancels its database queries and the tool check of a request (`mcp` executor) instead of the check running on for up to 10 s. Background jobs (expiry, retention, reload, callback and push delivery) run under the service lifetime and stop when it ends. Runs, dry-run results and remaining reverts are deliberately not tied to the request that started them: a client that disconnects after approving never stops a run, and store writes that record a run's outcome are detached from cancellation, so a cancelled or timed-out run is still recorded. No change to the HTTP API, the configuration or the database. (#42)
- Run logs: the last 64 KiB of a part's output (shown in summaries and dry run plans) are kept in a ring buffer instead of being copied on every line once the output passed 64 KiB, and the masker is skipped once the part log is truncated. Writing a 1 MiB log in 20-byte lines takes about 29 ms and 1.3 MB of allocations instead of 860 ms and 3.2 GB (200-byte lines: 3.9 ms instead of 69 ms). `BenchmarkLogWriter` measures it. (#41)
- Database: new indexes for the run list (newest first, and per client) and for the audit entries of a run (migration `0006_indexes.sql`), so these queries no longer scan and sort the whole table, which grows with every run. (#41)

- The `mcp` executor reports approk's real version in the MCP client info instead of `1`. (#26)
- The start-up warning about unencrypted executor targets (`http` and `mcp` executors) is logged with the prefix `plaintext:` instead of `http:`. (#26)
- The checks for outgoing requests to addresses that users choose moved into `internal/netguard`, shared by callbacks and Web Push. (#26)
- Errors of an executor in a part message are masked like the run log, so a secret parameter value that an error quotes does not show. (#25)
- `approk doctor` and the start-up log also warn about an `http://` URL of an `mcp` executor. (#25)
- `github.com/google/jsonschema-go` is updated to v0.4.4 and is now a direct dependency. (#25)
- Internal: `executor.ContainerUser.TouchedContainers` (was `Containers`) says what it returns: the containers the code of a part touches, not the containers an executor offers. (#27)
- The GitHub Actions in CI are pinned to full commit SHAs of their latest stable releases (with the version as a comment), and the base images of the `Dockerfile` and the test images in CI (`busybox`, `docker-socket-proxy`) are pinned by digest. The build image is `golang:1.27.5-alpine3.25`. (#24)
- The status text of a `stale` run is shorter and says the state once: "sandbox configuration changed since the request, request the run again". (#23)
- The UI cache version is raised from `approk-ui-v11` to `approk-ui-v16`, so installed clients load the new scripts and stylesheets. `/sw.js` and `/manifest.webmanifest` are always revalidated. (#27)
- http executor: reordering `expect.status` no longer counts as a change of the executor configuration (open approvals stay valid). (#21)

### Added

- The `http` executor: parts with `language: http` send requests that the executor configuration defines (`call <request>`) to the origin of its `base_url` and check the status code and values of a JSON response. Action parameters fill `${name}` placeholders in the path, query, form and JSON body as data; secret headers come from the environment or a file and are never shown. Redirects are refused unless configured, certificates are verified, response size is limited, and `approk doctor` warns about `http://` targets. Guide: `docs/http-executor.md`, example: `examples/actions/enable-maintenance.yaml`. (#20)

## [1.0.0-rc3] - 2026-12-08

Third release candidate: fixes the display findings of the rc2 test and warns about unencrypted docker endpoints.

### Changed

- Approval and run page: once an approval is approved, the category chips and the overall risk show the categories the approver confirmed. Before, both pages kept showing the categories of the archived action, while the change was only in the audit log. (#18)
- Approval and run page: before a part has run, its sandbox line adds what the script executor will enforce on this host, for example "landlock unavailable: files and network NOT enforced". (#18)
- Narrow screens (up to 40rem): the logo link in the header is a touch target of at least 44 px high. The logo looks as before. (#18)
- `approk doctor` and the start-up log also warn when a `docker` executor uses an unencrypted endpoint (`tcp://` without `tls`, or `http://`). Such endpoints stay allowed. (#18)
- The UI cache version is raised to `approk-ui-v11`, so installed clients load the new stylesheet. (#18)

### Documentation

- Test mode: the README and `docs/deployment.md` say that users and clients created while test mode was on stay in the database after it is turned off, and that `/admin` shows the disabled reserved user `test-mode`. (#18)

## [1.0.0-rc2] - 2026-12-08

Second release candidate: adds the `docker` executor (the first stage 2 feature), an opt-in test mode and a compact mobile header.

### Added

- Executor `docker`: starts, stops and restarts containers, checks their state (`status`, `running`, `healthy`) and runs fixed, named commands in them (`exec`) through the Docker Engine API. It is meant to talk to a Docker socket proxy and never needs the raw `docker.sock`. Each executor lists the allowed containers, operations and commands; anything else is refused when an action is validated and again at run time, and run parameters cannot change the container or the command. Parts use the language `docker` with one operation per line. The approval page shows a "Code will:" plan of what a declarative part does, and the whole executor configuration is part of the binding hash, so a configuration change closes open approvals as `stale`. `approk doctor` and the start-up log warn when an endpoint looks like the raw Docker socket. TLS and API version pinning are optional. See [docs/docker-executor.md](docs/docker-executor.md). (#10)
- Test mode for throw-away test instances: `APPROK_TEST_MODE=1` or `approk serve --test-mode` turns off sign-in, and requests without credentials act as a full-rights test user. It cannot be set in the configuration file or the UI. A permanent banner, `"test_mode": true` in `/healthz`, `/livez`, `/readyz` and `/version`, a warning in `approk doctor` and a start-up warning announce it. Approval rules are unchanged. See the README section "Test mode (never in production)". (#15)

### Changed

- Narrow screens (up to 40rem): the header is one row with the logo, the inbox count and a menu button. Navigation and the theme switch open below it. The menu button is a disclosure with `aria-expanded` and `aria-controls`, works with the keyboard (Enter, Space, Escape) and has touch targets of at least 44 px. Without JavaScript the header keeps the previous wrapped layout. On the sign-in page the theme switch stays in the row. Wide screens are unchanged. (#14)
- Approval page: the category of a part is shown once, as the chip in the card header. The "Category" select no longer repeats it in the card body; the control to change the category is now "Change category" in the card's Details. (#17)
- The UI cache version is raised, so installed clients load the new stylesheet and scripts. (#10, #14, #15, #17)

### Fixed

- Dark mode: the logo in the header is an inline SVG coloured by CSS instead of an inverted image, so "ok" keeps the brand green and "appr" turns light. This applies to the system dark preference and to the explicit dark theme, on every page including sign-in. (#14)

## [1.0.0-rc1] - 2026-12-08

First release candidate: version 1.0.0, stage 1 of the specification.

### Added

- Actions in parts: fixed actions from YAML files (reloaded automatically), saved actions submitted by clients with a storage review and versions, and ad-hoc scripts that always need approval. Parts are categorised as `safe`, `reversible` or `irreversible` and can have a precheck, test, revert and backup. Code is written in bash, sh or Python. (#1)
- Human approval: one approval per run, bound to the submitted code (`code_hash`) and the decisions (`binding_hash`), with a complete, never shortened code preview, a deny button with a reason, and a second confirmation for irreversible parts. Approvals expire after `approvals.ttl`. (#1)
- Executors `script` (local) and `ssh` (with mandatory `known_hosts`) and the reference wrapper `contrib/approk-wrapper.sh`. (#1)
- Safety rails: dry runs, locks per target, timeouts, retries, rate limits and cooldowns, shellcheck warnings and configurable path warnings in the approval view. (#1)
- Storage: SQLite database, a per-run archive with code and logs, and a searchable audit log. (#1)
- Accounts and clients: local users with the roles `admin`, `approver` and `viewer`, optional TOTP with single-use recovery codes, and per-client API tokens that are stored hashed and can be revoked. Clients can never approve. (#1, #2)
- Interfaces: REST API under `/api/v1`, an MCP server over Streamable HTTP with one typed tool per fixed or saved action, a live run log as Server-Sent Events, and signed webhook callbacks per client with retries and an SSRF guard. (#1, #2)
- Read-only document view for Markdown, text and images, with sanitized rendering. (#2)
- Mobile-first web UI, installable as a PWA, with a colour theme switch (system, light, dark). (#1, #5)
- Redesigned approval, run, saved-action and storage-review pages: a summary card with the overall risk, requester, reason and deadline, one card per part coloured by category with an icon and label, a "Details" disclosure for hashes and IDs, and a sticky decision bar on small screens. While a decision is open, every script is expanded. (#7)
- Sandbox for local scripts: with approk running as root, scripts run as a separate unprivileged user (`sandbox.run_as: auto`, `10001:10001` in the image). Where the kernel supports it, Landlock additionally limits the files a script can read and write (profiles `none`, `workdir`, `readonly`) and, from ABI 4, its TCP network access (`network: deny`). A supervisor ends leftover child processes when the script ends. Resource limits are set with `sandbox.limits`, and `sandbox.required: true` refuses scripts when Landlock is missing. (#6)
- `approk doctor` shows the Landlock ABI, the script user, what each `script` executor enforces and warnings about weak setups. The approval and run pages show the isolation of every part. (#6)
- Open approvals are closed as `stale` when the configured isolation of a part changes before the decision (checked at startup, when the approval page is opened and before approving or starting a manual dry run). The approval cannot be given any more; the run has to be requested again. (#6)
- Health endpoints: `GET /livez` (liveness, always 200 while the process runs) and `GET /readyz` (readiness, 200 when startup has finished and the database responds, otherwise 503). `GET /healthz` stays as a deprecated alias of `/livez`, and the container `HEALTHCHECK` uses `/livez`. (#9)
- CLI: `serve`, `validate`, `user`, `client`, `backup`, `doctor` and `version`.
- Container image based on Alpine for `linux/amd64` and `linux/arm64`. (#1)

### Fixed

- Relative paths such as `paths.data: ./data` made every run of the `script` executor exit with 127. Configured paths are now resolved to absolute paths. (#4)
- An open redirect after sign-in via control or white space characters in the `next` parameter. (#4)
- Multi-line secret parameters (for example private keys) were not masked in the output. (#4)
- The archived action definition is now also checked for environment and language. (#4)
- An SSH target that accepted the connection but never answered hung the run; the handshake is now bound by `connect_timeout`. (#4)
- Callbacks retried permanent failures; only network errors, timeouts, `408`, `429` and `5xx` are retried now. (#4)
- Confirming or disabling TOTP is now throttled like sign-in. (#4)
- When the executor fails (for example because the sandbox supervisor ended unexpectedly), the part message shows that error instead of "code exited with -1". (#9)
- Viewing an approval that is closed as `stale` no longer logs a warning. (#9)
- `stale` and `expired` use the same colour as the other final failure states. (#6)

### Security

- Local scripts can no longer read approk's own files (database, archive, secret key, SSH keys) or its process environment when they run as a separate user or under Landlock. (#6)
- A script cannot kill its sandbox supervisor, on any Landlock ABI, when it runs as a separate user. (#6)
- If the isolation check fails with a database error, approving and dry runs are refused. (#6)
- `TMPDIR` and `GODEBUG` are no longer allowed as action environment, and code, inputs and outputs are accessed without following symbolic links. (#6)

[Unreleased]: https://github.com/WackEarl/approk/compare/v1.1.0-rc1...HEAD
[1.1.0-rc1]: https://github.com/WackEarl/approk/compare/v1.0.5...v1.1.0-rc1
[1.0.5]: https://github.com/WackEarl/approk/compare/v1.0.4...v1.0.5
[1.0.4]: https://github.com/WackEarl/approk/compare/v1.0.3...v1.0.4
[1.0.3]: https://github.com/WackEarl/approk/compare/v1.0.2...v1.0.3
[1.0.2]: https://github.com/WackEarl/approk/compare/v1.0.1...v1.0.2
[1.0.1]: https://github.com/WackEarl/approk/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/WackEarl/approk/compare/v1.0.0-rc9...v1.0.0
[1.0.0-rc9]: https://github.com/WackEarl/approk/compare/v1.0.0-rc8...v1.0.0-rc9
[1.0.0-rc8]: https://github.com/WackEarl/approk/compare/v1.0.0-rc7...v1.0.0-rc8
[1.0.0-rc7]: https://github.com/WackEarl/approk/compare/v1.0.0-rc6...v1.0.0-rc7
[1.0.0-rc6]: https://github.com/WackEarl/approk/compare/v1.0.0-rc5...v1.0.0-rc6
[1.0.0-rc5]: https://github.com/WackEarl/approk/compare/v1.0.0-rc4...v1.0.0-rc5
[1.0.0-rc4]: https://github.com/WackEarl/approk/compare/v1.0.0-rc3...v1.0.0-rc4
[1.0.0-rc3]: https://github.com/WackEarl/approk/compare/v1.0.0-rc2...v1.0.0-rc3
[1.0.0-rc2]: https://github.com/WackEarl/approk/compare/v1.0.0-rc1...v1.0.0-rc2
[1.0.0-rc1]: https://github.com/WackEarl/approk/releases/tag/v1.0.0-rc1
