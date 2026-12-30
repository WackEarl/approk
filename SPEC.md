# approk – Specification

**Action service for bots with human approval**

## 1. Goal and scope

approk is a standalone service that runs **actions** requested by bots (or scripts) and only runs risky actions after **approval by a human**. It is a public project usable in any setup. The setup (hosts, paths, proxy) is pure configuration; none of it is fixed in the code.

Goals and features of approk:

- Bots submit actions themselves, over MCP or REST: as a one-time ad-hoc script or to be stored as a fixed action ("save action", section 3.1). No dropping of files, no configuration changes.
- An action consists of a few short parts (the upper limit is configurable, `parts.max_count`). Every part has a test, and a revert or backup where its category requires one.
- One approval per action, with a complete code preview on the phone, a deny button and a binding to exactly the submitted code.
- Dry run as a separate mode, locks per target, timeouts, rate limits.
- Built-in login (password, optional TOTP) and an API token per client with its own permissions. No dependency on an external authentication proxy.
- Searchable audit log and archive in SQLite that survive restarts.
- Usable directly as an MCP server and as a REST API.

Alternatives and why they are not enough:

| Tool | Gap compared with approk |
|---|---|
| opsgate | fixed action set for Kubernetes, no freely definable actions |
| GateMCP, toolstile, PrivacyFence | hold back other MCP calls, do not execute anything themselves |
| Rundeck, Semaphore, Windmill, Dagu, n8n, StackStorm | large platforms, approval only partly or only for their own agents |

Non-goals: no workflow system with branches and loops, no replacement for Ansible or Terraform, no secret manager.

## 2. Terms

| Term | Meaning |
|---|---|
| **Action** | A named sequence of 1 to `parts.max_count` parts. Either fixed (YAML) or ad-hoc (submitted). |
| **Part** | One step with a broadly defined purpose: its own process, its own test, its own category. |
| **Category** | `reversible`, `irreversible` or `safe` (section 8), per part. |
| **Run** | One execution of an action with parameters, requested by a client. |
| **Approval** | A human's decision about exactly one run: approve or deny. |
| **Saved action** | A fixed action that a client submits and a human approves in a storage review (3.1). |
| **Storage review** | A human's review of a submitted action definition before it is stored as a fixed action. Not a run. |
| **Client** | A bot, script or service with an API token and its own permissions. |
| **User** | A human with a login to the web UI. Only users can approve. |
| **Executor** | Plugin that runs the code of a part on a target (local, SSH, Docker, HTTP, MCP). |
| **Target** | A named reference to something changeable (container, file, host), used for locking. |
| **Working directory** | Directory per run through which parts pass values on. |
| **Dry run** | Trial run: the parts with `dry_run: true` show their plan and should change nothing. |

## 3. Modes of operation

Two modes, one core. Internally both are the same object: an action of at most `parts.max_count` parts.

| | Fixed action | Ad-hoc script |
|---|---|---|
| Definition | YAML file in the actions directory, maintained by the admin | JSON, submitted by the client over MCP or REST |
| Parameters | typed and validated | optional, same types |
| MCP | offered as its own tool (section 13) | through the tool `approk_submit_script` |
| Approval | configurable per action | **always** |
| Lifetime | stays; every call is a run | one-time, archived after the run |
| Visible to the operator | in the action list | in the approval inbox, without configuration changes |
| Origin | YAML file from the admin, saved action of a client (3.1), or template made by a person from an approved ad-hoc run (3.3) | submitted once |

Ad-hoc scripts may only run on executor aliases that the admin has enabled for them (`allow_adhoc: true`, section 14).

### 3.1 Save action

A client with the permission `submit_action` can submit an action definition so that, after review by a human, it is stored as a fixed action. The format is the same as for fixed YAML actions (section 5), including parts, categories, parameters, `files:` and approval mode (`approval`). YAML actions maintained by the admin keep working unchanged.

Flow:

1. The client submits the definition over MCP (`approk_submit_action`) or REST (`POST /action-submissions`).
2. The service validates it like a YAML action (section 11.3), including the condition for `approval: none` (4.1). If the `id` already belongs to a YAML action maintained by the admin, the submission is refused. Nothing is executed, not even a dry run. `allow_adhoc` applies only to ad-hoc scripts, not to storage submissions; the control is the storage review.
3. A **storage review** in `pending` is created with the deadline `approvals.ttl`. It is not a run. In the approval inbox it is marked as "storage review".
4. The human sees the complete submitted definition: the code of all parts with `precheck`, `test`, `revert` and `backup`, `files:` with their content, `env`, parameter definitions (with `description` and `default`), categories and approval mode, **never shortened**. If an active version of the same `id` exists, the view shows its version number. The definition is not edited in this view; whoever wants a change denies it, and the client submits again.
5. **Approve:** The submitted definition is stored unchanged as a new version and from then on is the active fixed action. It is bound to its `code_hash`; `version` (hash over the canonical definition, 4.1) additionally pins categories, parameters and approval mode. Before every run of a saved action the service checks both values against the stored active version. If anything differs, the run does not start and an audit entry is written.
6. **Deny** or deadline expiry: the submission ends as `denied` or `expired`. An already active version stays active.
7. With `approvals.min_approvals` above 1 the storage review needs that many different users too (9.1, item 7): step 5 happens with the last approval, until then the version stays `pending`. The person who saved a run as a template (3.3) cannot approve its review.

**Changes:** A new submission with the same `id` is a new version and needs its own complete storage review. Until it is approved, the previous active version stays active; this also holds when the new version is denied or expires. There is at most one open storage review per `id`: an identical open submission returns the existing one (dedup); another one with a different definition is refused until the open one is decided.

**Storage location:** Saved actions and all their versions live in **SQLite**, not in the actions directory. The actions directory stays reserved for YAML files maintained by the admin. So there is only one source per action, and neither the file watcher nor a change on disk can activate an unreviewed version. Backing up the data directory is therefore enough (14.2).

**Unique IDs:** An `id` belongs either to a YAML action or to a saved action. If the admin later creates a YAML file with the `id` of a saved action, that file is disabled as faulty and appears in the validation list; the saved action stays active.

**List, disable, delete:**
- The action list in the UI and `GET /actions` show fixed actions from both sources, with source (`yaml` or `saved`), active version number, approval mode and a hint about an open storage review. Deleted saved actions do not appear there.
- A human disables and re-enables a saved action in the UI (role `approver` or `admin`). A disabled action cannot be started: an open approval of it is closed as `stale` at once and cannot be approved, and an approved run that has not started yet halts. The start of a run checks the state of a saved action once more in the statement that sets the run to `running`, so a run never starts after the action was disabled or deleted (a check before the start would leave a window). New versions do not change the `disabled` state. YAML actions are still blocked through the file (`approval: disabled`), or by removing it (see 12.2).
- Only a human deletes, in the UI (role `approver` or `admin`). Clients have no endpoint for it. Deleting is a soft delete: the action disappears from the list and cannot be started (open approvals and queued runs of it are stopped like those of a disabled action); versions and audit entries are kept. If the same `id` is submitted again later, it needs a new storage review.

**States:**

| Object | States |
|---|---|
| Saved action | `active`, `disabled`, `deleted` |
| Version of a saved action | `pending`, `active`, `superseded` (earlier active version), `denied`, `expired` |

**Audit:** submission; storage review approved, denied or expired; saved action disabled, enabled or deleted; hash mismatch before a run. Each with client or user, action ID, version number and `code_hash`.

### 3.2 Document view (read only)

A client with the permission `share_document` submits a document for viewing: Markdown (rendered safely), plain text or an image. Nothing in it is executable; there is no approval and no run.

- Submission over MCP (`approk_share_document`) or REST (`POST /documents`) with title, format and content. The answer contains `document_id` and `view_url`. The size limits are configurable: `documents.max_bytes` (default 1 MiB) for the text, `documents.max_image_bytes` (default 2 MiB) for each image and `documents.max_images` (default 6) for the images of one document; larger ones are refused.
- A request names a document with `document_id`; a client can only name a document of its own (a document of another client is refused like a missing one, without telling which ids exist). The approval says who attached it and that approk has not checked it. A person requesting a run can name any document.
- The title (one line, at most 200 characters) and the `alt` of an attachment take no invisible character (the set of `reason` and `ticket`, section 16); the refusal names the field and `U+XXXX`. A title stored before this check is shown with the character written out as `<U+XXXX>`. The document of a decision is titled with its question, without the zero-width joiners a question may hold. The content is not checked, nor is the alt text written in the Markdown.
- Every document has its own URL in the UI, visible only to signed-in users. The UI lists the documents with title, submitting client and time.
- A document that a client shared freely (not as the context of a decision, not as the attachment of a run) is a card in the inbox until the signed-in user opens its page (table `document_views`, migration 0021; per user; the last 7 days, at most 20; *Mark all as read*). It does not count in the inbox counter and sends no push.
- Storage: metadata in SQLite, content in the archive directory. Retention is configurable (`documents.retention`, default 180 days).
- Markdown rendering sanitizes HTML: no scripts, no event handlers, no `javascript:` or `data:` links. Images only when they are delivered with the document; external image URLs are not loaded. The page runs under the strict Content Security Policy (section 16).
- Images (Markdown attachments and `format: image`) are checked on the bytes: PNG, JPEG, GIF or WebP by signature and header, at most 40 megapixels; SVG, HTML and anything else are refused. Every image the Markdown shows needs alt text (1 to 200 characters), in the Markdown or in the attachment. The bytes are stored unchanged with their SHA-256.
- An attachment may name a file by `path` instead of sending `data`: relative to `<documents.import_dir>/<client name>/`, read with `os.OpenRoot` (no `..`, no absolute path, no link that leaves the directory, regular files only, size-limited; a path with a line break, a tab or an invisible character is refused like a file that is not there). The directory is read only for approk and empty by default (path attachments off). No separate right: `share_document` applies.
- Display: each image is a link to its file with the alt text as caption; with JavaScript a tap opens a full-screen viewer (counter, previous and next, actual size, close). A table whose body cells each hold one image (two to four columns) is a before/after comparison with equal columns.
- Audit: document submitted, with client, `document_id`, format, size and, for images, the number of files and the SHA-256 and the import path of each (never content).

### 3.2a Decision (question with options)

A client with the permission `ask_decision` asks a person a question with 2 to 6 options (`approk_ask_decision`, `POST /decisions`). A decision is not an approval: there is no code, no hash, no run and nothing is executed; the approval flow (9.1) does not change.

- The question (at most 300 characters, one line) is shown in the push notification `Decision needed`, so it must hold no secrets. The context is a document (3.2): `context` (Markdown) is stored as a document of the client, or `document_id` names one of its own documents. `attachments` (images for `context`, as in 3.2) need `context` and, besides `ask_decision`, the permission `share_document` (`403` without it); a decision without them needs `ask_decision` only. An optional `ticket` follows 3.2b; the older field `ticket_url` must be an absolute `https://` URL without user info and fragment, and both together are refused.
- With `multiple` a person picks several options at once, from `min_choices` (default 1) to `max_choices` (default: all); without it an answer has exactly one and the two limits are refused. At most `max_choices` options are recommended. The keys of an answer are stored in the order of the options, whatever the order they came in, in `answer_key`, separated by commas (a key never holds one); readers get them as text and as a list (`keys`, `labels`; callback `answers`). On the page the options are checkboxes with one button to send, only ticked rows are filled and a recommended option has a chip *Recommended*, the comment field stays above them, and wrong input shows the form again as it was sent (`400`) and stores nothing.
- With `allow_other` (off by default; it needs the comment field) a person can reject all options and write what should happen instead: `{other: true, comment}`. The text is then the answer, not a comment: it is required, at most 2000 characters after cleaning, and refused instead of cut when it is longer. It never comes together with a key. Such a decision is `answered` with an empty `answer_key`; readers get `other: true` and the text in `comment`. The page has one text field in every case, above the options, and the button *None of these* below them.
- A decision is open until `ttl` (default `decisions.default_ttl` 24h, 1 minute to `decisions.max_ttl` 168h). A client has at most `decisions.max_open_per_client` (10) open decisions and asks at most `decisions.max_per_client_per_hour` (60) in an hour, counted in every state (`429`).
- The client that asked can withdraw an open decision (`POST /decisions/{id}/cancel`, `approk_cancel_decision`; permission `ask_decision`): it is `cancelled`, needs no answer any more and frees its place among the open ones. Again is the same result without a second audit entry; an answered or expired one is `409`, one of another client `404`, also with `read_all_decisions`; a user cannot withdraw. Of an answer and a withdrawal at the same time exactly one wins. The page says who withdrew it, the push notification is closed, there is no callback, and the document stays.
- It is answered once, by an approver or admin in a user session with the CSRF token (`POST /decisions/{id}/answer`); never by a client token, a viewer or an MCP tool. A second answer or an answer after the time is `409`.
- For `decisions.undo_window` (default 10s, 0 to 60s; never past the deadline) an answer is provisional: the person who gave it can take it back (`POST /decisions/{id}/undo`, session and CSRF token as for the answer), and the decision is open again. Until then the row stays `open` with the answer and `answer_final_at` in it. What a caller sees depends on its kind, in one place of the engine: every client, also with `read_all_decisions`, sees an open decision without a trace of the answer; a user sees `answered` with `undo_until`. A provisional decision takes no second answer, cannot be withdrawn (`409`), does not expire and still counts as open for the limit. When the time is over it becomes `answered` in one step, and only that step writes the audit entry and sends the callback, so both come exactly once: by a timer, at the start after a restart, or by the sweep. A shutdown does not wait for it. With 0 an answer is final at once.
- The undo is offered in a notice at the bottom of the decision, `/decisions` and the inbox, only to the person who answered: one row per answer, the newest first, at most 40% of the window high. It is the last box of the page, so at its end it covers no control, and a row that is over keeps its place. After the undo the form has the comment and the ticks of the answer.
- The client is told by the callback `decision_answered` or `decision_expired` (section 15) and can read the decision with `approk_get_decision` or `GET /decisions/{id}` (own decisions only, unless it has `read_all_decisions`).
- A client lists and searches decisions with `approk_list_decisions` or `GET /decisions` (`state`, `q`, `ticket`, `mine`, `limit`, `before`): its own, with `read_all_decisions` those of all clients with the comment of the answer. `ticket` compares exactly, but with `tickets.base_url` an ID also finds the URL of that ticket and the other way round (3.2b). A decision that it may not see is not told apart from an unknown one, and it never sees who answered. With `limit` or another of the filters except `state` the list is strictly newest first and can be paged; without them, and on the pages, it has at most 200, of the open ones the oldest.
- The inbox lists the open decisions in the order they were submitted (oldest first, then by ID), and counts them. On the decision page a *Next decision* button leads to the next open decision in the same order (to the oldest open one from a decision that is not open; wrapping around from an open one; none when no other is open: *No more open decisions.*). An optional checkbox in the answer form (off by default, remembered in the cookie `approk_next`) sends the answer on to the oldest open decision.
- Audit: `decision_asked`, `decision_answered` (the key or `other=true`, and the length of the comment, not the comment; when the answer is final), `decision_answer_undone`, `decision_cancelled`, `decision_expired`. Table `decisions` (migrations 0018, 0024 and 0025); the rows are kept, the document follows `documents.retention`.

### 3.2b Tickets

- A run and a decision can name a ticket (`ticket`, optional everywhere). It is an ID (`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`), an `https://` URL or any other text; nothing is refused because of its form. The limits are 2000 characters and no invisible character (section 16). Where a client or a person hands it in, spaces around it and one `#` in front of an ID are removed; a ticket that a new run takes over from an older one stays as it is.
- The value is stored as it was sent, never the finished link, so IDs follow a move of the tracker. A decision keeps it in the column `ticket_url`.
- `tickets.base_url` (14.1) is the address that an ID is appended to: `https://`, a host, no user info, query, fragment or invisible character. The pattern of an ID has no character that could leave this address.
- One function decides what the pages of an approval, a run and a decision show. An ID is a link with the ID as its text when the base URL is set, else text. An `https://` URL with a host and without user info, spaces and invisible characters is a link and shown as a URL, **never shortened to an ID**, also when it starts with the base URL: a link to another place cannot pass for a ticket number. The page of a decision shows host and path, or the whole URL when the host has no dot, cut at 48 characters. Everything else is text.
- Runs, reviews and callbacks give `ticket` as it is stored; a decision gives `ticket` and the finished link as `ticket_url`. The MCP tools do not name the base URL. approk never calls the tracker.

### 3.3 Ad-hoc scripts as templates

An ad-hoc script that a person approves again and again is a candidate for a fixed action. approk helps in two ways. **Neither of them changes an approval:** no run is approved, skipped, shortened or started by it, and the approval binding (4.7) does not use any of it.

**Hints (SimHash).** When a person approves an ad-hoc run, approk stores a *fingerprint* of it: a 64-bit SimHash over the normalised lines of its code (table `run_fingerprints`, migration 0012), together with the requester, the sorted executor aliases and the sorted languages of its parts. Normalising drops comments, white space, quoted text (single and double quotes), long hexadecimal values and numbers; every remaining line counts with the kind of script it belongs to (code, `precheck`, `test`, `revert`, `backup`), and so do the executor and category of each part and the names of the `files:`. The fingerprint of a denied, expired or still pending run is never stored; a run that was approved before the feature existed gets its fingerprint from its archive in the next janitor pass (only while the archive exists and matches the run's `code_hash`; a run whose archive is gone or does not match gets a marker row with an empty SimHash instead, which is never a candidate and is not tried again). Fingerprints are deleted with the archive retention (`retention.archive`).

While an ad-hoc run waits for approval, the approval page (shown to approvers and admins only: a viewer can open the page, but not the hint; never the API of a client) compares it with the fingerprints of the **same requester** with the **same executors and languages** (at most the 500 newest). Candidates come first from this group; then the smallest Hamming distance wins, on a tie the newest approval. A run counts as similar when the distance is at most `templates.max_distance` (default 8 of 64 bits). The page shows:

- how many earlier approvals are similar; from `templates.min_similar` (default 3) it asks "approved N times before, save as template?" with a link to the closest earlier run;
- the closest earlier approval and whether its code is identical (same `code_hash`), differs only in comments, white space, quoted text or numbers, or differs by N bits;
- a line diff against the `action.json` of that run in the archive: its scripts (`-`) against this run's (`+`), exact lines, with three lines of context; the heading of every part (executor, category, targets, timeout, dry run, restart of approk) is part of the compared text, so a script that moved to another target is not "the same". The sandbox of the executor is configured per executor, not in the action, and is **not** compared; neither is the `env` of the action. The archive is checked against the `code_hash` of the earlier run first; if it is gone (`retention.archive`), does not match, or the scripts differ in too many lines, a note says so instead of the diff. The diff is bounded for reading: above `limits.diff_max_lines` (default 200; counted on the finished, folded diff, folded `~` lines included) or `limits.diff_max_bytes` (default 16384; the bytes of the lines plus 3 per line, not characters), strictly above, there is **no diff at all, not even a cut-off one** (a part would look complete). The page and `GET /runs/{id}/similar` then give a summary (`diff_summary`: `reason` `lines`, `bytes` or `cells`, the sizes of both texts, lines added and removed, the code hashes of both runs) and the hint to read the full code; the link to the closest approval stays. This is display only: it blocks nothing, asks for no extra click, writes no audit entry (one log line `similar: diff omitted`), stores nothing, and code hash, params hash and binding hash do not depend on it.

The head of the approval page has a tag that links to this box, so the hint is seen without scrolling: the number of similar approvals and how many lines differ from the closest one (`3 similar before, closest: +2 −2 lines`). It says `no line differs` only when the diff found none, never because the hashes are equal, and `not compared` when there is no diff to count (archive gone, not readable or not matching, too many lines). The card of the run in the inbox shows the number alone (`3 similar before`), for the first 50 ad-hoc runs; it is counted only for the inbox page, without reading the archives of earlier runs. The tag is neutral whatever the numbers are, never the colour or the words of "safe". It has the same audience as the hint (approvers and admins), is in no API answer, and a failure leaves it out.

The comparison is a hint, not proof: quoted text and numbers do not count, so two scripts that differ in exactly the part that matters can be "similar". The page says so, shows the diff with every added and removed line, and the approver still decides on the complete code of this run. `templates.hints: false` turns the fingerprints and the hints off. The same hint is available to approvers as `GET /runs/{id}/similar` (`{"similar": null, "note": "..."}` when the archive of the run is gone or does not match, not an error); it is not part of the approval or run details that clients can read, so a client cannot probe what was approved before.

**Save as template.** An approver or admin can save an **approved** ad-hoc run as a template (form on the run page, `POST /runs/{id}/template` `{id, title, description}`). approk copies the archived definition of the run (its `action.json`, which is checked against the run's `code_hash` and version) into the definition of a fixed action with the given `id`, title and description (empty: the title of the run and its reason): the same parts, categories, `files:`, parameter definitions (ad-hoc parameters are plain strings) and `env`; parameter *values* of the run are not copied; the approval mode is `required`. The code hash of the template must equal the code hash of the run, otherwise it is refused. The definition then goes through the **storage review** of 3.1 unchanged: a pending version that a person reads in full and approves or denies, with the usual rules (dedup of an identical open one, at most one open review per `id`, deadline `approvals.ttl`). The review page names the run and the person that saved it. Rules:

- Only a user session of an approver or admin can do it; clients cannot (no MCP tool, no client endpoint). Saving a template approves nothing, and neither the approval of the run nor the hint carries over: every run of the template needs its own approval, bound to its code as for any fixed action.
- The `id` must be free: a template never becomes a new version of an existing YAML or saved action (a client can still submit a new version with `POST /action-submissions`).
- Only an ad-hoc run with an approval in state `approved` can be saved. A run whose archive is gone or does not match its code hash is refused.
- Audit: `template_saved` (on the run, with version, `code_hash` and submission ID) in addition to `action_submitted` (3.1). The origin of the review is kept in `saved_version_origins`.

Not done: no automatic replacement of literals by typed parameters (that would change the reviewed code; whoever wants typed parameters or `approval: none` submits a definition as a new version, 3.1), no MCP tools, no push message for a hint, no cross-client comparison.

## 4. Data model

All times are UTC in the database and shown in the user's time zone. IDs are ULIDs.

### 4.1 Action (`Action`)

| Field | Type | Description |
|---|---|---|
| `id` | string | slug `[a-z0-9-]+`, unique. Ad-hoc: `adhoc-<ULID>` |
| `title`, `description` | string | display and MCP description |
| `group` | string | optional, for permissions and the UI |
| `kind` | enum | `fixed` or `adhoc` |
| `source` | enum | only for `fixed`: `yaml` (maintained by the admin) or `saved` (through a storage review, 3.1) |
| `approval` | enum | `required` (default), `none`, `disabled` (blocked). Ad-hoc is always `required`. For fixed actions (YAML and saved), `none` is allowed for all categories (`safe`, `reversible`, `irreversible`) when every parameter is restricted (4.6). Otherwise validation refuses the action. |
| `params[]` | list | parameter definitions (4.6) |
| `parts[]` | 1 to `parts.max_count` | parts (4.2) |
| `display` | object | optional, fixed and saved actions only: `title` (template), `requested_by`, `highlight[]`, `details[]`. What a run shows at the top. It is computed once from the parameters when the run is requested and stored with it (`runs.title`, `runs.display`). The name in `requested_by` comes from the client, is always shown with "(via CLIENT)" and never counts for rights, limits, duplicates, reviews or callbacks. Details: `docs/actions.md` |
| `rate_limit`, `cooldown` | | per action (section 9.4) |
| `mcp.expose` | bool | offer as its own MCP tool (default `true`) |
| `env` | object | fixed configuration values of the action, passed to every part as environment variables of the same name (no secrets; for secrets see 11.5) |
| `version` | string | hash over the canonical definition, part of the approval binding |
| `version_no` | int | saved actions only: sequential version number (3.1) |

### 4.2 Part (`Part`)

| Field | Description |
|---|---|
| `id`, `title`, `purpose` | heading and broadly defined purpose, one sentence |
| `category` | `reversible`, `irreversible`, `safe` |
| `executor` | name of a configured executor alias |
| `language` | `bash`, `sh`, `python`; `docker`, `http` or `mcp` for parts on an executor of that type (10.3). It alone decides what runs the script, a shebang does not (6.5) |
| `code` | script of the part. Length limited in characters (section 6.3) |
| `targets[]` | lock keys, e.g. `container:<NAME>`. `${…}` with parameter and `env` values is resolved before locking (only here, never in code) |
| `inputs[]`, `outputs[]` | declared values from or for other parts (section 6.4) |
| `precheck` | optional: script; exit 0 = target already reached, the part is skipped |
| `test` | script plus `retries`, `interval`, `timeout`. Required for `reversible` and `irreversible`, optional for `safe` |
| `revert` | `run` plus `test`. Required for `reversible`, otherwise forbidden |
| `backup` | `run` plus `test`. Optional for `irreversible`, otherwise forbidden |
| `timeout` | time limit for `code` (default and maximum in the server configuration) |
| `dry_run` | `true`: in a dry run the part runs with `APPROK_DRY_RUN=1` and should only print its plan. `false` or no key (the default): the part is not run in a dry run, only mentioned in the plan (9.2) |

`revert` and `backup` do not count against the `parts.max_count` limit, but they run the same way (executor, time limit, log) and are checked the same way (their own `test`). The same character limit as for parts applies to their length.

### 4.3 Run (`Run`)

`id`, `action_id`, `action_version`, `client_id` (requester), `params` (secret parameters masked), `reason`, `ticket` (optional: a ticket ID, a URL or free text; see 3.2b), `state` (section 7), `dry_run_result`, `approval_id`, `code_hash` (immutable from submission on), `binding_hash` (computed at approval, 4.7), `backup_enabled` (decision at approval), `created_at`, `started_at`, `finished_at`, `workdir`, `archive_path`.

Per run and part (`RunPart`): `part_id`, `state` (`pending`, `skipped`, `backup`, `running`, `testing`, `ok`, `failed`, `timeout`, `reverting`, `reverted`, `revert_failed`, `not_reverted`), `exit_code`, `test_passed`, `test_attempts`, `reverted` (yes/no), `started_at`, `finished_at`, `log_path`.

### 4.4 Approval (`Approval`)

`id`, `run_id`, `state` (`pending`, `approved`, `denied`, `expired`, `stale`, `cancelled`: a run withdrawn before anyone decided, nobody denied it), `binding_hash` (computed at approval, 4.7), `confirmed_categories` (per part, confirmed or changed by the human), `backup_enabled`, `double_confirmed_at` (only for `irreversible`), `decided_by` (user), `decided_at`, `deny_reason`, `expires_at`.

### 4.4a Review (`Review`)

A review is the opinion of a second client about one run that waits for approval (9.5). `id`, `run_id`, `reviewer_client_id`, `state` (`requested`, `ok`, `failed`), `comment` (required for `failed`, at most 2000 characters), `code_hash` and `params_hash` (the hash of the code and of the masked parameters of the run when the review was asked), `requested_by` (`user:<name>` or `system`), `requested_at`, `decided_at`. At most one review per run and reviewer (table `run_reviews`, migration 0011). A review is **valid** for a run only while the run still has exactly its `code_hash` and `params_hash`.

### 4.4b Fingerprint (`Fingerprint`)

The fingerprint of an ad-hoc run that a person approved, for the hints of 3.3: `run_id`, `requester` (`client:<id>` or `user:<id>`), `executors` and `languages` (sorted, comma-separated), `simhash` (16 hexadecimal digits), `code_hash` of the run, `approved_at` (table `run_fingerprints`, migration 0012). It is not part of any approval or binding hash. A storage review that was created from a run has a row in `saved_version_origins` (version, run, `user:<name>`, time).

### 4.5 Client and user

**Client:** `id`, `name`, `token_hash`, `token_prefix` (for display), `permissions` (section 9.4), `callback_url`, `callback_secret` (encrypted), `created_at`, `last_used_at`, `revoked_at`.

**User:** `id`, `username`, `password_hash`, `totp_secret` (encrypted, optional), `role` (`admin`, `approver`, `viewer`), `disabled`, `created_at`.

### 4.6 Parameters

Types: `string` (`pattern`, `min_len`, `max_len`), `int` and `number` (`min`, `max`), `bool`, `choice` (fixed list of values). Every parameter has `name` (`[a-z][a-z0-9_]*`), `description`, `required`, `default`, `secret` (when `true`, masked in logs, audit and approval view). Validation happens on the server before the run is created. The pages show a `default`, also `false`, `0` and the empty text; of a secret parameter they only say that there is one ("set, not shown (secret)"). The API answers that contain a definition give such a default as `"***"`. Nobody could review such a value, so a **submitted** definition (3.1, also "Save as template") with a default for a secret parameter is refused, and an open submission from before this rule cannot be approved. A YAML action of the operator loads with a warning, and a saved action that was approved before stays offered; its page has the note and the warning.

**Exact integers:** an `int` is an int64. The requested value, the value that is shown and approved and the value that is sent are the same, or the request is refused before the approval. Plain digits are read as int64, also from a JSON number, and compared with `min` and `max` exactly. Any other notation goes through a float64 and is only accepted when the result is an integer below 2^53 in size. A `number` is a float64, rounded before it is shown; `min` and `max` are float64. A `default` of plain digits from 2^53 on is read back from a stored definition as an int64, so its version stays the same; every other default is read as before.

**Restricted parameters for `approval: none`**: every parameter must be limited to a fixed set of values so that a client cannot pass free text without approval:
- `choice`: fixed list of values.
- `bool`: two values.
- `string`: only with `pattern`. The pattern must start with `^` and end with `$` and must not be able to match any of these characters anywhere in a value: a newline, a carriage return, `;`, a backtick, `$`, `|`, `&`, `<` or `>` (so `^.*$`, `^.+$`, `^id:.+$`, `^.{7}$` and `^[a-z]+;[0-9]+$` are refused). approk reads this from the syntax tree of the pattern (`regexp/syntax`): every literal, every character class (a negated class is the characters it does not exclude) and `.` (everything but a newline, unless `(?s)`). It does not try sample values. The result is an upper bound: a branch that can never match still counts. `approk validate` names up to three of the characters. A pattern that starts with `^` and ends with `$` is matched as `^(?:…)$`, so that an alternation (`^foo|bar$`) or an inline flag such as `(?m)` cannot match a part of the value only.
- `int` and `number`: only with `min` **and** `max` (bounded range).
- An optional parameter without `default` allows the value "not given"; this counts as one more fixed value.
- An action without parameters meets the condition.

Otherwise validation refuses `approval: none`, when a YAML action is loaded and when a saved action is submitted. A saved action is checked again every time its stored version is read: when the catalog is built (at the start and after every change), before a run of it starts, and when a pending version is approved. A stored version that the check refuses now (it was stored by a release with a weaker check) is not offered, like a YAML file that does not validate: the action does not appear in `GET /actions`, a request for it is `404`, `/admin` lists it with the reason, `approk validate` lists it as `FAIL saved:<id>` and exits with 1 (it checks a copy of the database that it opens read-only), the entry `saved_action_refused` is written to the audit log (once per version and reason: not for every build of the catalog and not again at every start), and the stored version is not changed. A new version with a restricted parameter brings it back; a disabled saved action is checked when it is enabled, and enabling a refused version is answered with `400` and the reason (the action stays disabled). The approval of a run of a refused version ends as `stale`.

**Parameters are never inserted into code.** They reach the part only as the environment variable `APPROK_PARAM_<NAME>` (upper case). So no shell strings are assembled, and approved code stays the same byte for byte.

### 4.7 Approval binding

There are two hashes.

- `code_hash` = SHA-256 over the canonical form of the submitted code of all parts (code, `precheck`, `test`, `revert`, `backup`, plus `files:` from 6.3). It is immutable from the moment the run is created.
- `binding_hash` = SHA-256 over `code_hash`, action ID, the **`action_version`** (the version hash of the whole definition, `version` in the API; so a change to the definition that leaves the code alone, such as `approval_until`, is a new binding), executor, targets and time limits of the parts, the parameter values, the **confirmed categories**, the **backup choice**, the `dry_run` setting (a missing key counts as `true` here, as it did before a dry run became opt-in, so hashes from before stay valid; `action_version` tells the two apart), **`restarts_approk`** of each part (only when it is `true`, so the hash of a part that does not restart approk is the same as before the field existed) and the **configured isolation** of each part's executor (sandbox profile, network rule, script user, `sandbox.required`, `sandbox.allow_unconfined`, `sandbox.read_paths`, `sandbox.write_paths` and `sandbox.limits`; 10.4; for the `docker` executor the alias configuration that decides what an operation does: endpoint, `api_version`, TLS on or off, `stop_timeout`, `containers` and `commands`; 10.3). It is computed **at approval**, because the human may change categories and turn off the backup in the approval.

The server only runs the code that it copied into the archive directory when the run was created. Before every part it checks `code_hash` against the archived copy and `binding_hash` against the approved decisions. If anything changed, the approval is invalid and the run ends without starting the part. Weakening the sandbox configuration after an approval therefore stops the run before the next part. The configured isolation of each part is also stored when the run is created and shown on the approval page. If it differs from the current configuration while the approval is still open, the approval is closed as `stale` (checked at startup, when the approval is viewed and before someone approves or starts a manual dry run), so nobody approves an isolation other than the one shown; the client requests the run again.

**Format.** Both hashes, and the version hash of a definition, are the SHA-256 (lower-case hex) of the JSON of a fixed structure; they are stored in saved versions, approvals, runs and archives. A field that is added to that structure must be left out while it is empty, so that existing hashes stay valid (as `restarts_approk` and `approval_until` are). Golden values in the tests (`internal/action/hash_golden_test.go`) fail when a hash changes. Other configuration is not part of any hash; `approvals.min_approvals`, for example, is not.

## 5. Action YAML

Files live in the actions directory (section 14), one action per file, also in subdirectories. Example of a fixed action with two parts:

```yaml
id: set-log-level
title: Set the log level of a service and restart it
description: Sets log_level in the configuration file and restarts the container.
group: maintenance
approval: required
rate_limit: { max: 6, per: 1h }
cooldown: 2m
mcp: { expose: true }

params:
  - name: container
    type: string
    pattern: '^[a-z0-9][a-z0-9_.-]{0,62}$'
    description: Container name
    required: true
  - name: log_level
    type: choice
    values: [debug, info, warn, error]
    required: true

env:                                  # fixed configuration value, not a secret
  CONFIG_FILE: "<PATH_TO_CONFIG_FILE>"

parts:
  - id: set-value
    title: Remember and set the configuration value
    purpose: change log_level in the configuration file
    category: reversible
    executor: host-ssh
    language: bash
    targets: ["file:${CONFIG_FILE}"]
    outputs: [old_log_level]
    timeout: 30s
    dry_run: true                      # opt-in: the code reads APPROK_DRY_RUN
    code: |
      # --- Remember the old value ---
      grep -m1 '^log_level=' "$CONFIG_FILE" | cut -d= -f2 > "$APPROK_OUT/old_log_level"
      # --- Set the new value ---
      if [ "$APPROK_DRY_RUN" = 1 ]; then
        echo "would set log_level=${APPROK_PARAM_LOG_LEVEL} in $CONFIG_FILE"
        exit 0
      fi
      sed -i "s/^log_level=.*/log_level=${APPROK_PARAM_LOG_LEVEL}/" "$CONFIG_FILE"
    precheck: |
      grep -qx "log_level=${APPROK_PARAM_LOG_LEVEL}" "$CONFIG_FILE"
    test:
      run: |
        grep -qx "log_level=${APPROK_PARAM_LOG_LEVEL}" "$CONFIG_FILE"
      retries: 1
      interval: 1s
      timeout: 10s
    revert:
      run: |
        sed -i "s/^log_level=.*/log_level=$(cat "$APPROK_IN_OLD_LOG_LEVEL")/" "$CONFIG_FILE"
      test:
        run: |
          grep -qx "log_level=$(cat "$APPROK_IN_OLD_LOG_LEVEL")" "$CONFIG_FILE"
        retries: 1
        interval: 1s
        timeout: 10s

  - id: restart
    title: Restart the container and wait until it is healthy
    purpose: start the service with the new configuration
    category: safe
    executor: host-ssh
    language: bash
    targets: ["container:${container}"]
    timeout: 60s
    code: |
      docker restart "$APPROK_PARAM_CONTAINER"
    test:                              # optional for safe
      run: |
        [ "$(docker inspect -f '{{.State.Health.Status}}' "$APPROK_PARAM_CONTAINER")" = healthy ]
      retries: 12
      interval: 5s
      timeout: 90s
```

Strings in `<…>` are placeholders. If part 2 fails, it is not reverted itself, because it is `safe` and nothing has to be undone. It does not block the way back either, because it is not `irreversible`. So the revert of part 1 runs afterwards (configuration value restored).

Validation on load (section 11.3) checks among other things: 1 to `parts.max_count` parts, the character limit, known category and executor, test and revert where the category requires them, parameter definitions, that the `inputs` of a part only refer to `outputs` of **earlier** parts, never to its own (a part does not list its own output in `inputs`; `revert` and `backup` receive their own part's `outputs` automatically, 6.4). In `targets`, `${name}` stands for a parameter or `env` value, not `APPROK_PARAM_<NAME>`; syntax check of the scripts.

## 6. Parts, code and working directory

### 6.1 Rules for code

- At most `parts.max_count` parts per action (server configuration, default 5). The service refuses more on load or submission. Short parts remain the goal, so that every part can be reviewed and tested on its own.
- A part has one purpose, which may be broad. Every part works on its own.
- Minimal comments; the code explains itself. A short heading (`# --- Heading ---`) above each block helps the approver read the script. It is a recommendation only; validation does not check for it.
- Consistent code, linted where that is easy (6.5).

### 6.2 Every part is a process

Every part (and every `precheck`, `test`, `revert`, `backup`) runs as **its own process** through the executor. State between parts passes only through the working directory (6.4). No shared shell state, no fixed temp paths.

### 6.3 Character limit

The characters (Unicode code points) of the `code` field are counted per part. Comments and heredocs count as well, so the count cannot be bypassed. One configurable limit in the server configuration, `parts.hard_limit_chars` (refusal on load or submission). In addition there is a soft threshold `parts.soft_limit_chars` with a warning. Defaults: soft 6,000 and hard 10,000 characters per part. The limit also applies to `revert`, `backup`, `test` and `precheck`.

Scripts may contain larger embedded content such as templates. So an action may bring `files:`: files that do not count as code, but are fully visible in the approval view, the storage review and the action page (name, size, SHA-256 and the whole content, never shortened), are included in the `code_hash` and are placed in the working directory under `$APPROK_WORKDIR/files/`. Each file has a size limit (`limits.max_file_bytes`, default 1 MiB). It makes no difference for the page whether a text came as `content` or as `content_base64`. A file that is not valid UTF-8 or has a NUL byte is labelled `binary` and adds a warning; its content is shown too, with the bytes that are not text written as `<0x…>` (neighbours in one mark, for example `<0xFF00FE>`), because an interpreter runs the readable lines of such a file all the same.

### 6.4 Working directory and values between parts

For every run the service creates a working directory on the target (through the executor). Environment variables every process receives:

| Variable | Content |
|---|---|
| `APPROK_WORKDIR` | working directory of the run |
| `APPROK_OUT` | `$APPROK_WORKDIR/out`: a part writes its declared `outputs` here as files `<name>` |
| `APPROK_IN_<NAME>` | path to the file with the value of a declared `input` (`part.name`). Names of `outputs` are unique per action; validation refuses duplicates |
| `APPROK_PARAM_<NAME>` | parameter value |
| `APPROK_DRY_RUN` | `1` in a dry run, otherwise `0` |
| `APPROK_RUN_ID`, `APPROK_PART` | run ID and part ID |

The service only passes on declared values (`limits.max_value_bytes`, default 64 KiB per value). `revert` and `backup` of a part additionally receive all `outputs` of their part and of earlier parts as `APPROK_IN_<NAME>`. The working directory is deleted after the run, except for `reverted`, `halted`, `halted_reverted` and `interrupted` (there after `retention.workdir`, default 7 days, so that one can inspect it).

### 6.5 Lint

On load or submission: syntax check (`bash -n`, `sh -n`, parsing with `python3`). In addition `shellcheck` on shell scripts when it is available and enabled (`lint.shellcheck`). Result: syntax error = refusal, lint findings = warning in the validation and in the approval view. Lint findings never block; they stay warnings.

Two more findings are warnings, both named in the risk line: a **shebang that contradicts `language`** (the first line is never read to choose the interpreter; versions and the options of `env` do not count, `#!/bin/sh` with `bash` is fine, `#!/bin/bash` with `sh` is not, an unknown interpreter is a contradiction), and what `bash -n` reports as `warning:` with exit 0, above all a **here-document without its end marker**. Saved actions with such a finding still load.

**Risk line (against approval fatigue).** The approval view condenses all warnings of a run into one line at the top of the summary, for example "2 warnings: rm, protected path"; the details are folded away. Each warning is shown in plain words (what it means for the person who approves) with the part it belongs to; what approk does not know is shown with its own text. The patterns `ui.safe_patterns` (defaults: `rm`, `mv`, `dd`, `sed -i`, `docker rm`/`rmi`/`prune`, a redirection `>` to a file other than `/dev/null` and `>&N`, `>>`, `tee`, `shred`, `truncate`, `find -delete`, `rsync --delete`, `chmod`/`chown`/`chgrp`, `systemctl start|stop|restart|…`, `mkfs`, `kill -9`; full-line comments are left out) are checked in the code of every part, not only of safe parts: in a safe part a hit contradicts the category ("marked safe but deletes files"), in other parts it names what the code does. The patterns are hints and not a parser: no warning does not mean harmless. Warnings stay a list of texts in the API (`warnings`); nothing in a hash changes.

## 7. Life cycle of a run

```mermaid
stateDiagram-v2
    [*] --> submitted: client requests
    submitted --> invalid: validation failed
    submitted --> dry_run: dry run needed
    submitted --> pending_approval: no dry run
    dry_run --> pending_approval: plan available
    dry_run --> queued: approval = none, plan available
    submitted --> queued: approval = none
    pending_approval --> denied: denied
    pending_approval --> expired: deadline passed
    pending_approval --> stale: sandbox configuration changed, or the action was disabled, deleted or removed, before the decision
    pending_approval --> queued: approved
    queued --> running: locks acquired
    queued --> queued_timeout: lock not free in time, or queued too long
    running --> succeeded: all parts ok
    running --> reverting: part failed or cancelled
    reverting --> reverted: everything changed was reverted
    reverting --> reverted: nothing changed (only safe parts)
    reverting --> halted: irreversible part or revert failed
    halted --> reverting: button remaining revert (7.2)
    reverting --> halted_reverted: remaining revert done, irreversible parts stay
    running --> interrupted: service restarted
    running --> restarting: part with restarts_approk stops approk
    restarting --> running: approk is back, run resumes (7.2)
    restarting --> interrupted: not back in limits.restart_wait, or cancelled
    succeeded --> [*]
    reverted --> [*]
    halted --> [*]
    halted_reverted --> [*]
    denied --> [*]
    expired --> [*]
    invalid --> [*]
    queued_timeout --> [*]
    interrupted --> [*]
```

If the dry run fails, the run still proceeds to approval or to the queue; the error is shown in the plan in the approval view.

Final states: `succeeded`, `reverted` (run failed, everything reverted), `halted` (run failed, way back stopped, a human must intervene), `halted_reverted` ("halted, rest reverted": the remaining revert reverted everything that can be reverted, only irreversible parts stay changed, a human still has to look), `denied`, `expired`, `invalid`, `stale` (open approval closed because the configured isolation changed; a human can request it again, 12.2), `queued_timeout` (lock not free in time, or queued longer than `limits.queued_max_age`), `interrupted`. `restarting` is not final: the run waits for approk to come back.

### 7.1 Flow of a part

1. `precheck` (if present): exit 0 → part `skipped`; the test still runs, the part counts as unchanged and is never reverted. If the test fails after a skipped part, this does **not** trigger a revert of that part. The run ends as `halted` with a note that the precheck reported the target as reached but the test did not confirm it.
2. `backup` (only `irreversible`, only if `backup_enabled`): must run **before the first change** of the part and pass its test. If it fails, the part does not start.
3. `code` with time limit.
4. `test`: up to `retries` attempts at intervals of `interval`, at most `timeout` in total. The test checks the effect of the part specifically, not only the exit code of the code. Exit 0 = passed. `safe` without test: the exit code of `code` is the result.
5. If the test passes, the next part follows. Otherwise the part counts as `failed` and **blocks all following parts**.

### 7.2 Revert after failure or cancellation

- The revert runs **backwards**. If the failed part is `reversible`, its own revert runs first (it may be half done; its revert must also clean up that state). The completed parts before it follow.
- Skipped and `safe` parts are not reverted and do not stop the way back.
- Every revert has its own test. If it does not pass, the run stops as `halted` with a message.
- If the way back reaches an `irreversible` part (the failed one or a completed one before it), **the run stops** (`halted`). The message states exactly what was reverted, what was not, and (if a backup ran) where it is. Parts before the irreversible part are not reverted automatically; the button "Start remaining revert" (below) can revert them afterwards.
- **Button "Start remaining revert":** on the run page of a `halted` run that has parts which changed something and were not reverted (`not_reverted`, or `revert_failed` after a revert that did not pass). It reverts exactly those reversible parts, backwards, each with its revert test and the outputs of the earlier parts. Irreversible parts are never touched; they stay as they are. If a revert does not pass, the run stops there and the parts after it stay as they are; the button is then offered again.
  - **Approval:** the human who presses it is the approval. Only a signed-in user with the approver or admin role can start it (user session with CSRF token; API tokens of clients cannot), and only after a **second confirmation** that shows the exact parts, in order, and the irreversible parts that stay. The confirmation carries a plan identifier; if the remaining parts changed in between, it is refused (409).
  - **Safety:** the state changes atomically from `halted` to `reverting`, so it can never run twice at once, and a repeated request answers 409 (the web UI shows "already running"). It takes the locks of the run like any run and waits `locks.wait_timeout`; if they stay taken the run is `halted` as before and the button comes back. Before it starts, the binding of the run (code, parameters, targets, isolation, categories) is checked against the current configuration; if it changed, or the work directory was cleaned up, or an executor is gone, it is refused and the page says why (**stale handling**). Start, refusal and end are in the audit log (`revert_started`, `revert_refused`, `run_finished`).
  - **Inputs:** before the first script, approk reads the outputs back from the kept work directories, up to the last part that is left to revert. An output that is not there for good (never written, too large, no regular file) is noted in the run log and left out, as in a run that never stopped. If an output cannot be read (connection, I/O error, no session), no script runs: the run is `halted`, the message names the output and its part, and the button comes back.
  - **Shutdown:** if approk shuts down before the first script (while the revert waits for a slot or a lock, or reads the outputs), the run is `halted` again, its locks are free, and the button is there after the start; nothing is started automatically. A revert whose scripts have begun is not stopped; if it does not end in time, or approk is killed, the next start marks the run `interrupted`.
  - **End state:** `reverted` when nothing is left and no irreversible part changed something; `halted_reverted` when no revert failed but irreversible parts stay changed; `halted` again when a revert did not pass. The message names what was reverted, what was not and which irreversible parts stay. It ends with the message from before (`halted before`), without the attempts that did not start.
  - **Not covered:** `interrupted` runs (the process on the target may still be running) and clients; reverting those stays a new ad-hoc script with approval.
- A run that is cancelled while it waits for approval (`pending_approval`, `dry_run`) ends as `cancelled`, and its approval as `cancelled` (not `denied`: nobody decided). It leaves the list of open approvals, a late approval is refused, and only `run_finished` is sent.
- Cancellation by a user or an authorized client: the running process receives SIGTERM, after 10 s SIGKILL, and is then treated like a failure. With SSH the **whole process group on the target** is terminated, not only the local SSH client. A run waiting in `queued` for a slot or a lock can also be cancelled, and so can a remaining revert that has not started yet (the run is `halted` again, no script ran).
- **When a cancellation is refused (`409`, nothing in the audit log):** a revert that runs always goes to its end; a run whose outcome is being stored is finished anyway; and while approk shuts down nothing is cancelled. A cancellation that was accepted is carried out even if approk is stopped right after it. If it arrives while the last part is ending successfully, the run stays `succeeded`.
- **End of a run:** the final state and the release of the locks are stored in one transaction (an `interrupted` run keeps its locks, and any run keeps those of a part whose docker `exec` may still run, 10.3). If storing fails, it is retried. If the locks alone cannot be released, the state is stored and the locks are reported (`locks_release_failed`). If the state cannot be stored either, the error is in the log, the locks stay, no `run_finished` is sent, and the next start marks the run `interrupted`.
- **A part that restarts approk (`restarts_approk: true`).** Only on the `ssh` and `docker` executors, and only with a `test`. The part stops approk itself (for example a self-update). When approk shuts down for it, the run goes to `restarting` instead of `interrupted`; the part is `awaiting_restart`, and the exit code of the restart command is not evaluated. At the next start approk resumes the run: it reconnects to the target, runs the `test` of that part with its usual retries, and then runs the remaining parts. Only the test decides whether the restart worked. The run resumes from the archived copy, and the binding hash is checked again before every part, so it runs exactly the approved parts; on a mismatch the run is `halted` without any revert (a person decides about the remaining revert). With ssh, approk waits until the restart code has ended on the target before it runs the test. If the test fails, the normal revert path applies. If approk is not back, or the test does not pass, within `limits.restart_wait` (default 5 minutes), the run is `interrupted` as below. A shutdown during any other part, or during a flagged part in `--dry-run`, is never treated as a restart. The audit log shows `restarting` and `run_resumed`. A run in `restarting` can be cancelled over the API and MCP: it ends `interrupted` and keeps its locks until a person releases them, because something may still run on the target. The run page offers Cancel for it as for a running one and says what it does. For a run in `reverting` it offers Cancel only while a remaining revert still waits for a slot or a lock.
- After a restart of the service, the runs in `restarting` get their slots before all other runs, also when there are more of them than slots: they hold locks, and `limits.restart_wait` runs for them. One that is cancelled or given up is not waited for.
- After a restart of the service, runs in `running` or `reverting` are marked `interrupted` and not continued automatically (a remaining revert that had not started at a shutdown is `halted`, see above). The human sees the state per part. The wrapper on the target writes a PID file into the working directory. For `interrupted` runs approk uses it to check whether the process on the target is still running and shows this in the UI.

### 7.3 Time limits and locks

- Time limit per part (`timeout`), per test (`test.timeout`), per revert and backup. When exceeded: terminate the process; the part counts as `timeout` (like `failed`).
- An overall limit per run (server configuration, `limits.run_timeout_max`).
- **Lock per target:** Before a run starts, the service takes all `targets` of all parts exclusively in sorted order (prevents deadlocks). If they are taken, the run waits in `queued` up to `locks.wait_timeout`, then `queued_timeout` with a note about who holds the lock. A run that waits for one of slot (`limits.max_parallel_runs`) and locks does not hold the other: it takes a slot and tries the locks once; if a target is taken, it frees the slot at once, waits a moment and starts again. Only the waits for a lock count for `locks.wait_timeout`, not those for a slot. A remaining revert waits in the same way. A run that stays `queued` longer than `limits.queued_max_age` (default 3h, 1m to 720h, counted from the decision; whenever it waits for a slot, also between two attempts to take its locks, and at the start after a restart) also ends as `queued_timeout` and must be requested again. Locks live in SQLite. After a restart, locks of runs marked `interrupted` are **not** released immediately while it is unclear from the PID file whether the process on the target is still running. The UI then shows a warning, and the human releases the lock.
- Global upper limit of parallel runs (server configuration).

### 7.4 Revert of a run that finished cleanly

A `succeeded` run can be reverted afterwards. "Request revert" (run page, or `POST /runs/{id}/request-revert`) creates a new run of kind `revert` with `revert_of` = the original run. Its parts are the stored revert steps and revert tests of the original's reversible parts that changed something, last part first, from the archive of the original run; parameters are those of the original run. It needs its own approval, with the double confirmation (the revert parts count as irreversible, so a failing revert halts the run), and it never starts by itself. It takes the locks of its targets, respects `approvals.ttl` and the permissions of the requester (approver or admin; clients need `request_revert` and can see the run). Only one revert request can be open per run; after a revert run succeeded the run cannot be reverted again. Revert runs are not counted by rate limits and cooldowns. Both runs link to each other in the API and the UI; the audit log has `revert_requested` (both runs) and `revert_finished` (original).

## 8. Categories

The bot **proposes** the category per part; the human **confirms** it in the approval and may change it. If the change leaves required fields missing (e.g. `reversible` without `revert`), the human cannot approve. A change downwards (e.g. `reversible` to `safe`) removes the revert from the flow. The approval view shows a note about it, and the change is recorded in the audit log.

| | `reversible` | `irreversible` | `safe` |
|---|---|---|---|
| Meaning | can be undone with an attached revert script | cannot be undone, or only with great effort | changes nothing that would have to be changed back |
| `revert` | required, with its own test | forbidden | not needed |
| `backup` | not intended | optional, can be turned off at approval, with its own test | not needed |
| `test` | required | required | optional; `safe` is its own test |
| Approval | once | once **plus double confirmation by a human** | once (with `approval: required`) |
| with `approval: none` | runs without approval | runs without approval and without double confirmation | runs without approval |

Rules:

- The category of an action is the strictest of its parts (`irreversible` > `reversible` > `safe`). It is shown in the approval view, in the audit line and in the callback.
- An action with an `irreversible` part is **always also offered without backup**: the backup is an offer, not an obligation. The human chooses in the approval; the default is "backup on".
- Double confirmation only exists when at least one part is `irreversible`. It comes from a human (second step in the UI, a confirmation page that lists the parts that cannot be undone). A client can never confirm.
- **Standing approval with an end.** An action with `approval: none` can have `approval_until` (a time stamp, only valid with `approval: none`). From that moment on a request needs an approval again, as with `required` (the parameters stay restricted as before, the action is not disabled). Runs created inside the window are not changed by its end. The end is part of the definition and of `version`; a saved action changes it only through a new storage review, and a submission with a time in the past is refused (a YAML action with a time in the past loads with a warning). An approver or admin can **revoke** the standing approval of any `approval: none` action in the UI or with `POST /actions/{id}/standing/revoke` (and restore it): the revocation names the `version` of the definition and so does not apply to another version: a changed definition is a new standing approval that nobody revoked, which the audit log names (`standing_revocation_lapsed`) and the action page shows ("earlier revocation"). The revocation of the earlier version is kept: if that definition comes back (A, B, A) it is revoked again. Restore deletes the revocation of the current version only, and only while it is in force; with `approvals.min_approvals` above 1 it is refused (`409`): one person ends a standing approval, but bringing it back needs as many approvals as a run, which a new definition (a storage review) or a new `approval_until` gives: after `approval_until` there is nothing to restore (`409`), and so nothing to revoke. The caller may name the `version` it saw; a changed definition is `409`. A revocation does not stop runs that are already queued: the answer names them and the action page offers to cancel them. It is stored in the database (migration `0014`, table `standing_revocations`, key action and version) and audited (`standing_revoked`, `standing_restored`, `standing_revocation_lapsed`). Only a person sees who revoked; a client sees that and when. `approval_until` that is present but empty (null, `0001-01-01T00:00:00Z`) is refused; the key is left out for no end. Revoking a version that is revoked already is `409` (nothing is recorded or audited a second time); the answer lists at most 50 queued or restarting runs (`open_runs`, `open_runs_more`, and `open_runs_unknown` when they could not be read). Known limit: `standing_revocation_lapsed` is written when the catalog is rebuilt while the service runs; a definition that was edited while the service was stopped lifts the revocation without that audit entry (the page and the API show the earlier revocation from the database). Clients cannot revoke or restore. Terms as in MCPortal (7.2): a *time window* ends at a fixed time, a *revocation* ends it earlier.
- With `approval: none` there is no approval and therefore no double confirmation. Parts of every category, including `irreversible`, then run without confirmation by a human. For saved actions the human reviews the definition once in the storage review (3.1). The UI marks such actions clearly: note "without approval", and for `irreversible` parts additionally "irreversible, runs without confirmation". With `approval: none` no human chooses the backup at run time: a defined `backup` runs.
- There is **no deny list** for `safe`. The service does not check whether a `safe` part really changes nothing. The approval view shows a note for `safe` parts when the code contains conspicuous patterns (e.g. `rm`, `>` redirection, `mv`, `dd`, `sed -i`, `docker rm`). The pattern list is short and configurable. The note blocks nothing.

## 9. Approval, authentication and permissions

### 9.1 Approval flow

1. A client requests an action (`approk_run_action`, `approk_submit_script` or REST). The service validates, creates the run and (if needed) starts the dry run (9.2).
2. With `approval: required`, an approval in `pending` is created with a deadline (`approvals.ttl`, default 24 h). A request can ask for a shorter deadline for its own approval with `approval_ttl` (a duration, at least 1 minute; a longer one than `approvals.ttl` is capped to it; REST, ad-hoc submission and MCP). The answer to the client contains `run_id`, `state` and `approval_url` (and `review_hold_until` while the approval is held for its reviews, 9.5). The client does not block; it polls the state or receives the callback. A request can also name a shared document (`document_id`, REST, ad-hoc submission and MCP; it must exist): the approval page links it and shows a preview (Markdown with tables and code blocks, text, image) before the parts, the run page links it, and the push notification has a read-only button for it. It is a pointer for the approver and not part of any hash, there is no new state and no versioning of documents. Whoever decides can add a `comment` (up to 2000 characters, for approvals, denials and storage reviews alike): it is stored with the decision (column `deny_reason`, so no migration is needed for it), shown on the pages, audited, and the requester reads it in the status of the run, in `approk_get_approval` and in the callbacks; `deny_reason` stays as the old name. The comment is not part of the binding hash. With `approvals.min_approvals` above 1 every vote keeps its own comment (migration `0015`: column `comment` on `approval_votes` and `submission_votes`), and the comment of the approval or the version, the one the requester reads, joins the comments of all approving votes, one line per vote as `name: text` in the order of the votes (never only the last one); with one approval needed it is the text as typed.
3. The human opens the **approval view** (section 12), sees everything in one view and decides:
   - **Approve:** with confirmed categories, backup choice and (for `irreversible`) double confirmation.
   - **Deny:** button, optional reason. The run ends as `denied`; the client learns the reason.
4. Approval and run are bound to `binding_hash` (4.7). When the deadline passes: `expired`.
5. A new request for the same action with the same parameters does not automatically replace a pending approval. Dedup: if the same action from the same client with the same parameters and the same code is already `pending`, the server returns the existing run. No `superseded`. **One open ad-hoc request per title and client:** while an ad-hoc run of a client waits for its approval (`pending_approval`) or its dry run, another ad-hoc request of the same client with exactly the same title (byte for byte: no folding of case or white space) is refused with `409 conflict`, and the message names the run id of the open one; the audit log has `duplicate_title_refused` (the open run and the title, cut at 128 characters). The check comes after the dedup (the same request again still returns the open run) and before the limits. It applies to clients only (the web interface, "Run again" and templates are not held to it), not to fixed actions or revert runs, and not to runs that are `queued`, `running` or ended (a second try after a failure is allowed). It is no security boundary but a guard against a request made twice by mistake: another title is another request. Approval deadline `approvals.ttl`: default 24 h.
6. **Only a user with the role `approver` or `admin` can approve.** Tokens do not have this right and cannot get it (hard rule in the code). Approving happens only through the web UI session.
7. **Several approvals (four-eyes principle).** `approvals.min_approvals` (default 1, 1 to 10) is how many **different users** must approve a run or a storage review (3.1). Only this setting in `config.yaml` decides: it is not a field of a request, an action, an ad-hoc script or a client, so nobody who creates a request can lower it. With the default 1 nothing changes. Above 1:
   - An approval is a **vote** (table `approval_votes`, for storage reviews `submission_votes`: user, decision, time, and for runs the confirmed categories and the `binding_hash` of the decision). One vote per user (`409` for a second one). The run stays `pending_approval` and nothing starts until that many users approved.
   - **Every approval confirms the same decision.** The votes must carry the same `binding_hash` (code, parameters, targets, isolation, categories, backup, 4.7). A user who approves other categories or another backup choice than an earlier vote gets `409` and the page names what the others confirmed; the run is never bound to a mix. Each approver also gives the confirmations the decision needs (double confirmation, a failed review) on their own. The final `binding_hash` is that of the votes, so the checks before every part do not change.
   - **The requester's vote does not count:** the user who requested a run (a person's request, "run again", a revert) or who saved an approved run as a template cannot approve it (`403`). Requests of clients have no such user.
   - A **deny** ends the request at once, also after approvals. `approvals.ttl` and `approval_ttl` apply to the whole request: when it passes, the request expires whatever was voted. The setting is read at every vote: raising it asks open requests for more votes; lowering it takes effect at the next vote (a request is not re-counted by itself, so one that now has enough votes is approved by the next approver, never by the clock). **Only votes of active approvers count:** a vote of a user who was disabled, deleted or demoted to `viewer` afterwards stays in the history (shown as "does not count") but is not counted while the request is open, and `decided_by` names only the voters that counted. The vote counts again when the user is an active approver again, and then it has to confirm the same decision as the others: if the votes of the others in the meantime confirmed something else, every further vote is refused with `409` (the run is never bound to a mix) and the way out is to deny the request and ask again, or to let it expire.
   - The approval page shows "1 of 2 approved" with the votes, the inbox marks the entry, `GET /approvals` and `GET /approvals/{id}` have `approvals_given`, `approvals_required` and `votes`. After a vote that is not the last, an approval notification (push) goes to the other approvers (not to the voter and not to the requester). `decided_by` lists the approvers (`user:alice,user:bob`); the audit log has `approval_voted` for such a vote (with `approvals=1/2`), `action_submission_voted` for a storage review, and `approved` when the set is complete. Callbacks are unchanged: `approved` goes out once, when the run is approved.
   - If fewer users can approve than the setting asks, no request can be approved; approk logs a warning at start.

### 9.2 Dry run

The dry run is a separate mode: every part with `dry_run: true` runs with `APPROK_DRY_RUN=1` and should print its plan without changing anything. The result appears in the approval view. It runs **before the approval**.

**Opt-in per part:** a part without the key, or with `dry_run: false`, does not run in a dry run; the plan names it with the reason. This holds for YAML actions, saved actions and ad-hoc parts and for every executor. There is no global switch.

- The `dry_run` of a **request** (REST, MCP, "Dry run first") only asks for a dry run before the request goes on as usual; with `approval: none` the action then runs for real. When no part of a fixed action has `dry_run: true`, no dry run runs, and the run and the answer carry the warning `dry run requested, but no part of this action has dry_run: true: no dry run was run`.
- The button "Start dry run" and `POST /runs/{id}/dry-run` need at least one part with `dry_run: true` in the archived run. Otherwise there is no button and the call answers `409`.
- **Validation** warns about a script part with `dry_run: true` whose `code` does not contain `APPROK_DRY_RUN`: a dry run would run it for real. The declarative executors (`docker`, `http`, `mcp`) get no such warning, approk itself keeps their dry run from changing anything.

The plan is **reported by the script**: approk does not verify that a dry run changes nothing, and the approval view and the run log say so. The sandbox (10.4) applies to dry runs as to every other script.

**Risk:** In a dry run, code runs that nobody has approved yet, and a part may ignore `APPROK_DRY_RUN`. A dry run before approval runs automatically only for fixed actions, only on request and only for parts with `dry_run: true`. For ad-hoc scripts **no** automatic dry run runs before approval, not even with the permission `dry_run_adhoc`. There is only the button "Start dry run" after a human has looked at the code. The dry run never uses backup, revert or test.

**One at a time:** a request has at most one dry run at any moment, and it never runs next to the run itself. While a dry run is running, another start and every approval (also a vote that is not the last one) are refused with `409`; both checks are part of the write in the database, so two requests at the same moment cannot both pass. Whatever closes the request (denied, expired, cancelled, `stale`) stops the script of the dry run, or keeps it from starting, and its plan is not stored. A dry run that was interrupted by a restart of approk ends as `failed` with the result `dry run interrupted by a restart`. It does not start again by itself; the request can be approved, and a person can start a new dry run.

### 9.3 Login and clients

**Users (web UI):**
- Local users with passwords (argon2id), session cookie (`HttpOnly`, `Secure`, `SameSite=Lax`), CSRF protection.
- **TOTP** as an optional second factor with single-use recovery codes. A code longer than 64 bytes is a wrong code and is not looked at further.
- **Confirmation of admin actions (step-up):** an admin session is not enough to create or change access. Creating a user, deleting a user, creating a client, changing its rights, rotating its token, revoking it, and setting or removing its callback URL need the acting admin's own password (`confirm_password`) and, when that admin uses TOTP, an authenticator or recovery code (`confirm_code`), in the API and on the web pages. A code works once, so every action needs a new one; nothing is remembered in the session. Missing or wrong password: `403 bad_login`; missing or wrong code: `403 bad_totp`; nothing changes. A missing field is refused before the password is checked and is not counted, so the answer to a missing code does not tell whether the password is right. Every other attempt is counted before the check, with one counter per user for all these actions and the TOTP changes: 5 wrong attempts, then `429 throttled` for 15 minutes. The sign-in is not locked by it. Setting up TOTP (`POST /me/totp`) needs the own password (`password`); turning it off needs the password and a code. The code that confirms a setup is not counted as an attempt when it is right, and does not clear the earlier ones. Audit: `stepup_failed` and `stepup_throttled` with the name of the action, never with what was entered. Checks without side effects (unknown client, invalid input) come first. Not covered: approvals and run actions, enabling and disabling a user (also `DELETE /admin/users/{id}`, which only disables), reload, and the command line.
- **Sessions:** at most 20 per user. A sign-in beyond that ends the oldest session of that user (expired ones first) and writes the audit entry `sessions_ended`. The limit is fixed, not a configuration key.
- **Audit of sign-ins:** the user name of a sign-in request comes from somebody who is not signed in, so the audit log cuts it at 64 bytes and shows every character that is not printable (line break, ESC, NUL, bidi marks, bytes that are not UTF-8) and every backslash as an escape (`\n`, `\x1b`, `\u202e`, `\\`). The log is read as text, by people and by bots (`read_audit`), so a name cannot forge a line.
- Brute-force protection: delay and lockout after failed attempts.
- The first user is created on the command line (`approk user add`), through the bootstrap environment variables or through provisioning from files; there is no default password. A password is reset only on the command line (`approk user reset-password`); the recovery codes are only for TOTP.
- Roles: `admin` (everything, including users and clients), `approver` (approve, read everything), `viewer` (read).

**Clients (bots):**
- One API token per client, high entropy, in the format `apk_<prefix>_<secret>`, **stored only as a hash** (SHA-256), visible in plain text once at creation, revocable and rotatable.
- Sent as `Authorization: Bearer <token>` (REST and MCP).
- Every client has its own permissions (9.4) and its own callback URL (section 15).

**Not supported:** passkeys (WebAuthn) and OIDC. A reverse proxy or OIDC in front is optional and does not change the built-in accounts. No dependency on an external authentication proxy.

### 9.5 Review by a second client

A review lets another client look at a run before the human decides. It is **a hint, not a control**: the approval stays the only gate, and no review result approves, denies or blocks anything.

- **Who is asked.** Clients with the permission `review`. Never the client that requested the run (nobody reviews their own request), never a revoked client, each client at most once per run. Only while the run waits (`pending_approval` or `dry_run`).
- **How it is requested.** By policy: `review.required_for` (kinds `adhoc`, `fixed`, `revert`, action ID patterns, `group:<name>`) with `review.reviewers` (client names); the engine asks them when the run is created (after `approval_requested`, or before it is announced when the request is held, see below); a reviewer that cannot review is skipped with the audit entry `review_skipped`. By hand: an approver or admin (`POST /runs/{id}/reviews`, button "Request review"). Both fields have to be set together (configuration check).
- **Hold until answered.** A request that asked for reviews **by policy** (`review.required_for` with `review.reviewers`) is held back from the approvers while the reviews are open (`review.hold_until_answered`, default `true`; `false` is the behaviour before: the request is announced at once). A held request is **not in the inbox** (the web page, its counter, `GET /approvals`), sends **no push notification** and **no `approval_requested` callback**: visible means announced, never one without the other. The hold ends when **every asked review is answered**, when `review.hold_timeout` has passed (default 10 minutes, 10 seconds to 1 hour; the sweeper looks every 30 seconds, so up to 30 seconds later), or at once when no review could be asked (every reviewer was skipped, `review_skipped`). Then the request is announced as any other: it appears in the inbox and the approvers get the push notification, whose second line says what the reviews said (`Review ok`, `Review failed`, `Review not answered (timeout)`; a failed review wins over the others), and the callback `approval_requested` goes to the requester. Not held, because the approval is visible already: a review that an approver asks for by hand, and a request without the policy. A hold only hides, it never decides: reviews stay a hint. The **deadline does not move**: `expires_at` is fixed when the request is made (`approvals.ttl`, or the shorter `approval_ttl` the request asked for) and the hold counts against it; a hold lasts at most half of that time, so a request with a short deadline is not spent waiting, and it ends at least two sweeps (one minute) before the deadline, so that the sweeper announces the request in time even when a sweep comes late: a request with a deadline of 69 seconds or less (the shortest is one minute) is not held and is announced at once. A request is never announced after its deadline: one that ran out unannounced stays expired, also at a start. The approval page of a held request opens for whoever has its link (the answer to the request names it, `approval_url`, with `review_hold_until`); it shows a banner and approving and denying work as for any request, which also ends the hold without an announcement. The hold is stored with the approval (migrations `0016`: `hold_until`, `released_at`; `0017`: `reviews_asked_at`), so a restart does not lose it: at the start a hold that is over, or whose reviews are answered, is released at once. "Every review is answered" only counts after the request has recorded that it asked all reviews (`reviews_asked_at`); if approk stopped in between, some reviews were never asked and the hold waits for its time. Audit: `approval_held` (with the end of the hold) and `approval_released` (`reason=answered`, `timeout` or `no_review`, and the count of the reviews). The binding hash, the validity of the reviews (4.7) and every other rule of this section are unchanged.
- **What the reviewer sees.** The same as the approver: the run with masked parameters and the archived action with its complete code (`GET /reviews/{id}`). The callback `review_requested` (section 15) tells it that a review is waiting.
- **Binding.** The answer (`ok` or `failed`; `failed` needs a comment) has to repeat the `code_hash` and `params_hash` the reviewer looked at (`params_hash` of a review is the hash of the **masked** parameters, what the reviewer sees; the hash of the real values, `Run.ParamsHash`, is never given to a client, because with it a short secret could be guessed offline); a mismatch with the review or with the run is refused with `409`. When code or parameters of a run change later (which makes its approval stale anyway), its reviews are shown as `invalid` and do not count. Decisions of reviews cannot be taken back after the run was decided; before that the reviewer can change its answer (audit `review_submitted` for every answer).
- **Effect.** Pending, `ok` and invalid reviews change nothing. A valid `failed` review means that approving needs one more confirmation after the comment was shown (web: own page; API: `confirm_failed_review`). Then `approved_despite_failed_review` is written in addition to `approved`, whose details count the reviews.
- **Where the approver sees it.** One line under the title of the approval page sums up the reviews (also after the decision and for viewers) and links to them; for a failed one it shows the start of the comment. While not everything is `ok`, the line is also above Deny and Approve. The inbox card of the run has a badge. The first state that applies wins: a valid review `failed`, a valid one without an answer, an invalid one, all `ok`. It is only a display: `GET /approvals`, push and callbacks do not have it.
- **MCP tools.** A client with the permission `review` also gets three MCP tools: `approk_list_reviews` (its open reviews, or `all`, or a `state` filter), `approk_get_review` (one review with `valid`, the run with masked parameters, the archived action with its complete code, the deadline of the approval `approval.expires_at` and the dry-run log with masked secrets, but not the hint about similar approvals, 3.3, which is for approvers) and `approk_answer_review` (`{review_id, result, comment, code_hash, params_hash}`). They call the same functions as `GET /reviews`, `GET /reviews/{id}` and `POST /reviews/{id}`: same data, same masking (a secret parameter is `***`, the hash of the real values is never shown), same binding to the hashes with `409`, same audit entry `review_submitted`, and a client sees and answers only its own reviews (anything else is `not_found`). A client without the right does not get the tools listed. No tool approves, denies or cancels anything: an answer stays a hint.
- **What is not done.** Approvers get no Web Push when an answer arrives; it can be added later.

### 9.3a Changing the rights of a client

The rights of a client that is not revoked change without a new token: `approk client set` (console), the admin page "Edit rights" (`GET /admin/clients/{id}/edit`, `POST /admin/clients/{id}/rights`), `PATCH /api/v1/admin/clients/{id}` and, at start, `provision.reconcile_permissions: true`. Only an admin session with the confirmation of 9.3 and the operator (console, config) can: never a client token, even with every right, never an approver or viewer, and there is no MCP tool. The read, change and write happen in one transaction, so two changes of different rights both stay. The new rights apply from the next request (the client is loaded for each request; nothing is cached). Token, callback URL, name and dates are never touched; a revoked client cannot be changed and cannot be enabled again; a client cannot be renamed. Every change writes one audit entry `client_rights_changed` (actor: the user, `cli` or `provision`; details `client=NAME +ask_decision -cancel actions+=a,b actions-=c`, only names of rights and patterns, at most 500 bytes); a change that changes nothing writes none. Open decisions of a client that lost `ask_decision` stay open and a person can answer them; the client can no longer read them, unless it has `read_all_decisions`.

### 9.4 Permissions, rate limit, cooldown

Permissions per client:

| Permission | Meaning |
|---|---|
| `actions` | list of action IDs or groups (patterns allowed) the client may call |
| `submit_adhoc` | may submit ad-hoc scripts (only on allowed executor aliases) |
| `submit_action` | may submit action definitions to be stored as fixed actions (3.1) |
| `share_document` | may share documents for viewing (3.2) |
| `ask_decision` | may ask a person a question with options and read the answer (3.2a); never answers one. On by default for new clients (migration 0020 turned it on for the existing ones); switched off per client |
| `read_all_decisions` | read the decisions of all clients with the comment of the answer (3.2a). Off by default, also for existing clients; it does not ask, answer or withdraw |
| `dry_run_adhoc` | reserved; does not trigger a dry run before approval for ad-hoc scripts (9.2) |
| `read_runs` | read own runs (default), `read_all_runs` all runs |
| `read_audit` | search the audit log |
| `cancel` | cancel own runs (also while they wait for approval) |
| `request_revert` | request the revert of a finished run it may see (7.4); never approves it |
| `review` | answer reviews that are asked of it (9.5); a review is a hint and never approves |

Rate limit and cooldown per action (`rate_limit: {max, per}`, `cooldown`) apply per client and additionally globally. When exceeded, the request is refused (HTTP 429, MCP error) and recorded in the audit log. In addition there is a limit of open approvals per client against approval floods (`limits.max_pending_per_client`). A run request counts the open runs of the client; the submission of an action (3.1) counts the open runs and the open storage reviews together.

The checks and the recording of the run are one step: when a request creates a run, the identical-request check (deduplication), the check for an open ad-hoc request of the client with the same title (9.4), the rate limit, the cooldown and the limit of open approvals are evaluated in the database transaction that inserts the run, not before it. Requests at the same moment are therefore decided one after the other: of any number of parallel requests against a cooldown exactly one creates a run, against `rate_limit: {max: n}` exactly `n`, against the limit of open approvals exactly as many as are still free, and identical requests share one open run. This holds for every process that uses the database, since SQLite runs one write transaction at a time. A request that is refused leaves no run, approval or archive. (The first check, before the transaction, only refuses early, before the checks of the calls.)

The submission of an action (3.1, also saving a run as a template) is one step in the same way: the check for an open version of the same action and the limit of open approvals, which counts the open runs and the open storage reviews of the client together, are evaluated in the transaction that records the version. Parallel submissions of different actions against a limit of `n` open approvals leave exactly as many versions as were still free, identical submissions of one action share one open version, and another definition of an action with an open version is refused (409). A submission that is refused records nothing.

## 10. Executor plugins

An executor runs the code of a part on a target. The interface is cut so that new executors can be added without changing the core.

The executors are `script` (local, in the approk container), `ssh`, `docker` (Docker API), `http` and `mcp` (tool calls on an MCP server). The core does not know any executor type by name; it only knows the interface and the registry.

The interface is defined in `internal/executor/executor.go`: an `Executor` prepares a `Session` for a run and checks the process on the target afterwards; a `Session` runs the scripts of the parts (`Exec`), transfers declared values and files (`Put`, `Get`) and cleans up the working directory (`Close`).

Executors are compiled into the binary and registered in a registry.

### 10.1 `script` (local)

Starts the interpreters in the approk container (working directory below the data directory). Meant for tests, development and setups in which approk itself has the necessary rights. Every script runs through the sandbox helper (10.4).

### 10.2 `ssh`

Connects to a target over SSH. Configuration per alias: host, port, user, key file, `known_hosts` (host key verification is mandatory), wrapper path. Recommended example setup: the key is restricted to a wrapper through `authorized_keys` with a **forced command**. The wrapper checks the name (only `A-Za-z0-9._-`), forbids symlinks, sets a time limit and starts the interpreter. approk ships a reference wrapper script and instructions for it. The wrapper path and all host data are configuration.

The code reaches the host through standard input of the SSH session. Protocol: a header with mode, run ID, part ID, language, length and env, then the code. The wrapper checks length and names, puts the code into the working directory and starts it. A shared visible directory is not used, because it would be a second delivery path next to the approval (the file could be swapped after the approval).

### 10.3 `docker`, `http` and `mcp`

`docker`: start, stop and restart containers, image and status through the Docker API (through a socket proxy, not through the raw `docker.sock`). `http`: HTTP call with template parameters and an expectation on status code or JSON path. All three also serve the live status.

**`docker`:**

- **Endpoint:** a Docker socket proxy (`tcp://`, `http://`, `https://` or `unix://`), never the raw `docker.sock` (`approk doctor` warns). Optional TLS with CA, client certificate and key, read only from approk's configuration. The API version is negotiated through `/_ping` (1.40 to 1.57) or pinned with `api_version`. No `DOCKER_*` or proxy environment variables, no redirects.
- **Allowlist per alias:** `containers` maps each container name to its allowed operations (`start`, `stop`, `restart`, `status`); `commands` names the only commands an action can `exec` (container, argv, optional user and working directory). Nothing from a run request (parameters, environment) reaches the API.
- **Language `docker`:** the scripts of a docker part (code, `precheck`, `test`, `revert`, `backup`) are operations, one per line: `start|stop|restart|status|running|healthy|inspect <container>`, `logs <container> [lines]` and `exec <command>`. Validation checks every line against the allowlist; `${…}` is not expanded. Operations run in order and stop at the first non-zero exit; `running` and `healthy` exit with 1 when the check fails, `logs` prints the last lines (default 100, at most 1000 and 256 KiB) and `inspect` a safe subset of the details (never environment, command line or labels); a container must list them in `containers` explicitly, and a probe refuses them. `exec` with the command's exit code, and its output goes to the run log. Docker parts have no `inputs` or `outputs`. The `targets` of a docker part (its lock keys) are checked against the containers its scripts touch when the action loads: every touched container must be listed as `container:<name>`, and every `container:<name>` target must be one of them (`exec <command>` counts as the container of the configured command; targets with another prefix are not checked; a `container:${parameter}` target cannot be checked and is refused).
- **Lookup:** every operation looks the container up by name and refuses an answer with a different name (Docker also resolves ID prefixes). The requests after the lookup address the container by the full ID from that answer, so they cannot reach another container that was created with a matching ID prefix in between.
- **Dry run:** `start`, `stop`, `restart` and `exec` only report the plan and the current state (an `exec` on a stopped container fails); the checks, `logs` and `inspect` run.
- **Time limit:** the part timeout bounds the API calls. The Docker API cannot stop an `exec`; on timeout or cancellation, or when the connection breaks, approk stops waiting. If the start of the `exec` was sent and its end is not known, the command may still run: the log says so, the audit log gets `exec_may_still_run` (run, part, container; never the command), and the locks of all `targets` of that part are kept when the run ends, whatever its final state is and whichever script it was, until a human releases them (`POST /api/v1/runs/{id}/release-locks`). The mark is stored with the lock, so it outlives a restart of approk and a remaining revert, which may run but does not release the lock. The final state does not change; the message of the run names the container. An error answer to the start means that nothing was started. An `exec` that restarts approk (`restarts_approk`) is not marked: the test after the restart decides.
- **Approval view:** each script of a docker part lists what it will do with the configured details (container, operation, argv, user, working directory).
- **Binding:** the alias configuration is the part's configured isolation (4.7); a change closes open approvals as `stale`.
- **Not supported:** one-off containers (`docker run`): choosing image, mounts, networks, capabilities and user needs an allowlist larger than the rest of the executor. Also no image pull, log following, `kill`, `pause` or removal.

**`http`:**

- **Target:** `base_url` (`http://` or `https://`, no credentials, query or placeholders) fixes the origin and path prefix of every request. TLS certificates are always verified, optionally against a configured CA, with an optional client certificate. No proxy environment variables. Redirects are not followed by default; with `follow_redirects` only to the same origin or `redirect_hosts`, never from https to http, and without the configured headers on another origin. `approk doctor` and the start-up log warn about an `http://` base URL.
- **Allowlist per alias:** `requests` names the only requests an action can send: method, path, query, headers, a JSON or form body, and the expectation (`expect.status`, default any 2xx; `expect.json` with `equals` or `exists` on a simple JSON path). `read_only` marks a GET or HEAD that is also sent in dry runs.
- **Parameters:** `${name}` placeholders in path, query values, form values and JSON strings take the action parameter `name`. Path values are one escaped segment (empty, `.`, `..`, `/` and `\` are refused), query and form values are encoded, JSON values are strings. Headers have no placeholders.
- **Secrets:** header values from approk's environment (`env`) or a file (`file`), read at startup, never shown; the approval view names the source, and the run log masks a repeated value.
- **Language `http`:** the scripts of an http part are `call <request>` lines. A call exits with 0 when the response matches the expectation and 1 when not; transport errors fail the part. Http parts have no `inputs` or `outputs`.
- **Limits:** `connect_timeout` for connecting, the part timeout for all requests, response headers up to 64 KiB, bodies up to `max_response_bytes` (default 64 KiB, at most 1 MiB).
- **Approval view and binding:** as for `docker`: each script lists the requests with method, URL template, body, headers (secrets by source) and expectation; the alias configuration without secret values is the part's configured isolation (4.7), and a change closes open approvals as `stale`.

**`mcp`:** calls fixed tools on one MCP server over Streamable HTTP as an approved part. approk is only an outbound client: it declares no client capabilities (no sampling, roots or elicitation), and nothing is ever approved over MCP. Details in `docs/mcp-executor.md`.

- **Target:** `url` (`http://` or `https://`, no credentials, query, fragment or placeholders) is the endpoint; every request goes to exactly this URL. TLS, `connect_timeout`, `headers` (plain or secret from `env`/`file`) and the proxy rules are those of `http`. Redirects are refused. No standalone event stream and no reconnects. `approk doctor` and the start-up log warn about an `http://` URL.
- **Allowlist per alias:** `calls` names the only tool calls an action can make: `tool`, `arguments` (a map; `${name}` placeholders in string values only), `read_only` (also made in dry runs and allowed in probes) and the expectation (`expect.json` with `equals` or `exists` on the structured result, or on the text result parsed as one JSON document; `expect.text_contains`). Numbers are compared by value and integers exactly, as for `http`. A result with `isError` always fails the call.
- **Parameters:** values are inserted as JSON strings. When a placeholder is the whole string and the tool's input schema asks for `integer`, `number` or `boolean` there (and not `string`), a value that is exactly such a literal is inserted with that type. The number that is sent equals the literal that was shown: integers from 2^53 on keep all their digits (fixed numbers of the configuration too), and a literal that a float64 would change stays a string and fails the schema check. Argument names, tool and URL have no placeholders.
- **Tool schema check:** when a run is requested, approk lists the server's tools and checks that every tool of the action exists and that the arguments with the request's parameters match its input schema (JSON Schema, no remote references); a mismatch refuses the request, an unreachable server only adds a warning. Before every script approk checks all its calls again and calls nothing when one fails. Secret parameter values are masked in these errors.
- **Language `mcp`:** the scripts of an mcp part are `call <name>` lines, run in one MCP session. A call exits with 0 when the result matches the expectation and 1 when not; transport, protocol and schema errors fail the part. The run log shows the text and structured content of each result. Mcp parts have no `inputs` or `outputs`.
- **Limits:** `connect_timeout` for connecting, the part timeout for the whole session, response headers up to 64 KiB, each response up to `max_response_bytes` (default 256 KiB, at most 1 MiB; also for the tool list).
- **Approval view and binding:** as for `http`: each script lists the calls with tool, URL, argument template, headers (secrets by source) and expectation; the alias configuration without secret values is the part's configured isolation (4.7), and a change closes open approvals as `stale`.
- **Not supported:** OAuth to the MCP server, the stdio and SSE transports, resources and prompts, and anything that unlocks or approves through an MCP gateway.

### 10.4 Sandbox of the `script` executor

Scripts of the `script` executor never run with approk's own access to its files. Two layers protect the data directory, the database, the archive, the secret key and the SSH keys:

1. **Separate user** (works on every kernel). `sandbox.run_as` is `auto` (default), `none` or `UID:GID`. With `auto` and approk running as root, scripts run as `10001:10001` (the image has the user `approk-run`); approk sets the user, group and an empty supplementary group list when it starts the process. approk's files stay private to root (umask `077`, data directory `0700`, data files `0600`, archive `0700`); only the work root is searchable for the script user (`0711`), and it belongs outside the data directory (`work_dir`; with the default work root inside it, the data directory itself stays `0711` and approk warns). In the work directory `in/`, `files/` and `code/` are readable, `out/` and `tmp/` belong to the script user, `pids/` and `logs/` stay private. An explicit `UID:GID` while approk does not run as root is a startup error; `auto` without root keeps the same user and logs a warning.
2. **Landlock** (when the kernel offers it). approk re-executes itself as `approk sandbox-exec`, applies a Landlock rule set and then executes the interpreter. The ABI is detected at runtime with `landlock_create_ruleset(…, LANDLOCK_CREATE_RULESET_VERSION)` at startup, in `approk doctor` and before every script. Profiles per executor (`sandbox:`):
   - `none`: no Landlock rules.
   - `workdir` (default): read the system directories (`/bin`, `/sbin`, `/usr`, `/lib`, `/lib64`, `/etc`), a few device files, `sandbox.read_paths` and the run's work directory; write `out/` and `tmp/` of the work directory and `sandbox.write_paths`. The work directory itself, `in/`, `files/` and `code/` stay read-only, so a script cannot rename or replace them. Nothing else, in particular not `/proc`, the data directory, the archive, the keys or other work directories.
   - `readonly`: like `workdir`, but `sandbox.write_paths` are not writable.
   - Entries of `sandbox.read_paths` and `sandbox.write_paths` may be directories or files; missing paths are skipped and `approk doctor` warns.
   - `network: deny` blocks TCP bind and connect from ABI 4 and UDP from ABI 10. Below ABI 4 the rule is reported as not enforced, and `sandbox.required: true` refuses the part. `sandbox: none` with `network: deny` is a configuration error.
   - From ABI 6 signals and abstract unix sockets are scoped to the sandbox. Pathname unix sockets are limited only from ABI 9.

3. **Work directory access by approk.** approk opens each work directory as an `os.Root` and refuses symbolic links and non-regular files when it writes inputs and code, reads `out/` or `pids/` and removes the directory, so a script cannot redirect approk outside its run, whatever user it runs as.
4. **Processes and limits.** The helper has two stages: a supervisor that is a child subreaper (`PR_SET_CHILD_SUBREAPER`), not dumpable and not under Landlock, and a second stage that applies Landlock and the resource limits and executes the interpreter. The supervisor keeps the user that started the helper (approk's own, root in the container); only the second stage drops to the script user (group, empty supplementary groups, user) before Landlock and the interpreter start, so the script cannot signal the supervisor at any Landlock ABI. Without a separate script user both share a user and only Landlock ABI 6 (scoped signals) protects the supervisor: `sandbox.required: true` then refuses script parts below ABI 6 with a Landlock profile, `approk doctor` warns, and if the supervisor ends without reporting the script's exit approk kills the process group and fails the run. When the script exits, times out or is canceled, the supervisor stops every remaining descendant, also those that left the process group with `setsid`: `SIGTERM`, then `SIGKILL` after `limits.kill_grace`. approk sends the process group `SIGKILL` if the helper has not ended a short margin after that. `sandbox.limits` sets soft and hard `RLIMIT_NPROC` (`processes`, default 512 with a separate user, otherwise none), `RLIMIT_NOFILE` (`open_files`, default 1024) and `RLIMIT_FSIZE` (`file_size_mb`, default none); `0` means the default, `-1` no limit. There is no CPU limit; the part timeout bounds the run time.

`sandbox.required` (default `false`) decides what happens without Landlock: `false` runs the script with the separate user only and records "landlock unavailable: files and network NOT enforced"; `true` refuses the part with a clear error before the script starts. The default is `false` so that a kernel without Landlock does not stop every script that a separate user confines; startup and `approk doctor` warn about it. **Fail closed:** when the kernel has no Landlock **and** there is no separate script user, nothing confines the script at all; the part is then refused whatever `sandbox.required` says, and the approval view shows the refusal beforehand. `sandbox.allow_unconfined: true` (default `false`, part of the configured isolation and of the `binding_hash`) runs such scripts anyway, for hosts where the container or machine around approk is the isolation. The approval view shows every one of these refusals before a run: no Landlock although required, signals that cannot be scoped and `network: deny` that cannot be enforced too. Profile `none` needs no Landlock, but without a separate script user it is refused unless `sandbox.allow_unconfined` is set.

The helper reports what it enforced over a pipe before it executes the script. approk stores this effective sandbox per part (`run_parts.sandbox`) and shows it in the run view and the part log; before a part has run, its card shows what this host will enforce, and the configured isolation is in the details of the card; for an executor that cannot tell in advance, the sandbox line shows the configured isolation. If the helper does not report, approk kills the process group and fails the part. `approk doctor` prints the ABI, the features it enforces, the script user, a probe run per `script` executor and warnings (same user as approk, Landlock missing, network rule not enforced, protected paths inside read paths or readable by the script user).

Not covered: the `ssh` executor (the target confines scripts, e.g. with the wrapper), concurrent runs share the script user (Landlock separates their work directories, the user alone does not; `processes` counts all runs together), memory, total disk usage and CPU time (use container limits), and the Docker default seccomp profile is assumed to allow the Landlock system calls.

### 10.5 Live status

Fixed actions from YAML files show the current state of their target next to them (action list and action page).

- **Probes:** an executor alias of type `docker`, `http` or `mcp` defines `probes` (name, optional `title`, `code`, `timeout` default 5 s and at most 30 s, `cache` default 15 s, 5 s to 1 h). An action lists them in `status: [alias/probe]` (at most 6). Probes are operator configuration; clients cannot add them, and `status` in a submission is refused. `status` is not part of the action version or the code hash.
- **Read-only:** the code of a probe may only contain checks: for `docker` `status`, `running`, `healthy`; for `http` `call` of requests with `read_only: true` that use no parameters; for `mcp` `call` of tool calls with `read_only: true` that use no parameters. This is checked when the executor is created and before every run. A probe needs no approval, uses no run, archive or audit entry, and never changes a target.
- **States:** `ok` (all checks passed), `failed` (shown as "not ok": a check said no), `unknown` (error, time limit, shutdown; with the reason). Detail text is the check's log without the request, connection and tool call lines, cleaned of control characters and cut at 300 characters; secrets of the `http` and `mcp` executors never appear in it.
- **Load limits:** one run per probe at a time, shared by all callers; a result (also a failed one) is reused for `cache`; a refresh request replaces results only older than 5 s; at most 4 probes run at once.
- **UI:** the pages show the last known result at once and never wait for a target. A script asks `GET /probes/<alias>` (signed-in users, all probes of that alias that actions list, `{alias, probes: [...]}`, JSON, no store) once per alias, and `GET /probes/<alias>/<probe>` returns one probe; the script repeats every 30 s while the page is visible, and the action page has a "Check again" button (44 px touch target). States are always words, with a mark, never colour alone.


## 11. Storage, archive and audit

### 11.1 SQLite

All approvals, runs, part states, clients, users, the audit log, and saved actions with all versions and storage reviews (3.1) live in one SQLite database in the data directory (WAL mode, `modernc.org/sqlite`, so that the binary stays static without CGO). After a restart, open approvals and history are complete. Schema migrations are versioned.

### 11.2 Archive per run

One directory per run in the archive directory (metadata in SQLite, code and logs as files):

```
<ARCHIVE>/<YYYY>/<run_id>/
  run.json               metadata, parameters (masked), states, hash
  run.log                combined view of all parts, in time order
  parts/<no>-<id>/
    code.<ext>           the executed, approved code
    run.log              output of the part
    test.log, revert.log, backup.log
```

The archive contains: code, log per part plus combined view, exit codes, test results, whether a revert happened, start and end. Ad-hoc scripts are archived after the run, not deleted. Retention: configurable, defaults archive 180 days and audit 1 year. The archive path is freely configurable, so that it can, for example, live on a shared folder.

### 11.3 Action files and validation

Fixed actions live as YAML in the actions directory (location configurable, backed up with the host backup). At startup and on every change (hot reload through a file watcher, plus `POST /api/v1/admin/reload`) every file is validated: number of parts, character limit, category, test and revert, executor alias, parameters, `inputs`/`outputs`, lint. **A faulty action does not block the others**: it is disabled, with the error text in the UI and in the validation list (`GET /api/v1/admin/validation`). Runs already approved with an earlier version keep their code (archived copy).

### 11.4 Audit

Append-only table: time, actor (user or client), event, run, action, details. Events include: request, validation, dry run, approval created (`approval_requested`: the time the approval was created, also while it is held), approval held and released (review hold, 9.5; `approval_released` is the time the approvers were told), approved, denied, expired, part start, part end, test, revert, cancellation, login, failed attempts, token created and revoked, configuration loaded, storage submission, storage review approved, denied or expired, saved action disabled, enabled or deleted, hash mismatch before a run, run started without approval (`approval: none`), an ad-hoc request refused because an open one of the client has the same title (`duplicate_title_refused`), document shared for viewing. Searchable (filters by actor, action, time, state, text search over event, actor, action, run and details) and readable through the API. **Internal background jobs** (reload, cleanup, status checks) do not appear in the history, only in the technical log of approk. Secrets and `secret` parameters never appear in the audit log.

### 11.5 Secrets in logs

Secrets from the server configuration (values from environment variables or files, marked as secret) and `secret` parameters are replaced by `***` in all logs, in the audit log and in callbacks before they are stored. Limit: altered values (encoded, split) are not detected by the masking. Scripts should only print secrets as "set/empty".

## 12. UI

Mobile-first, as a **PWA** (manifest, installable), large buttons, light and dark. The UI is embedded in the binary (Go `embed`) and needs no build server at run time. The service worker only caches the interface, no API responses (details in 12.1).

| View | Content |
|---|---|
| Sign in | user name, password, TOTP |
| **Inbox** | what waits for the user: open approvals (sorted by age, client, action, category chips; also open storage reviews, marked as "storage review"; for approvers the number of similar earlier approvals of an ad-hoc run, 3.3), open decisions (oldest first) and new documents; the counter counts approvals and open decisions; then the active runs |
| **Storage review** | submitting client, action ID, version number, approval mode, `rate_limit` and `cooldown` when set, parameter definitions, every part with category, executor and target, **complete code** (with `precheck`, `test`, `revert`, `backup` and the timeouts of their tests and scripts) and `files:`, lint notes, the active version number when a version is already active. Buttons **Save** and **Deny** (with reason) |
| **Approval view** | client, reason, ticket, parameters, every part with title, purpose, category chip (proposed by the bot, changeable by the human), executor and target, **complete code** (wrapping, test, revert, backup; language and colours, see below), dry-run plan, lint notes, backup switch (for `irreversible`), binding hash. Buttons **Approve** and **Deny** (with reason). For `irreversible` a second confirmation step; for an ad-hoc run the hint about similar earlier approvals with a diff, and a tag in the head that links to it (3.3) |
| Actions | fixed actions as large buttons, by group, with source (`yaml` or `saved`) and version number. The page of an action shows `rate_limit` and `cooldown` when set and the timeouts of `test`, `revert` and `backup`. Parameter form, dry-run button. Marked "without approval" for `approval: none`, additionally "irreversible, runs without confirmation" for `irreversible` parts. For saved actions: disable, enable, delete (human only). Live status next to the action (10.5) |
| Runs | active runs with **live log** (Server-Sent Events), progress per part, cancel |
| History and archive | finished runs, filters, detail page with code, logs per part, tests, revert; for an approved ad-hoc run the form "Save as template" (3.3) |
| Audit | search and filters |
| Documents | list of shared documents; document page at its own URL with safely rendered Markdown, plain text or image (3.2) |
| Administration (admin) | users, TOTP, clients and tokens (create, revoke, permissions, callback), validation list of the actions, server configuration (read only) |

**Scripts on the pages.** The approval view, the storage review, the action page and the run page name the language in the head of every script and colour `bash`, `sh` and `python`; the other languages are plain.

- The server makes the colours (a tokenizer with two embedded lexers), as `<span class="…">` through `html/template`; the colours are in the style sheet, there is no inline style. The spans must add up to exactly the script, otherwise it is shown plain. Hidden characters stay visible as `<U+XXXX>`, and no kind of token is pale or hidden (at least 4.5:1, comments too).
- The checkbox "Also show formatted code" (off by default, remembered in the cookie `approk_formatted`, for every signed-in role) adds a formatted version below the original, marked "Formatted, not what runs". It exists for `bash` and `sh` when the parser reads the script and the result differs, and never becomes part of an approval, a hash, an archive, the API or a run. The checkbox is a form of its own: it decides nothing. The original is always there.
- Limits: 20,000 characters per script, 100 ms per regular expression, 500 ms per page for all colours and formatted versions together. What is over a limit or fails is shown plain and without a formatted version; the page never fails because of it.

Push notifications to the phone: **Web Push for the PWA** (12.3). There is no native app; the installed PWA is the phone client.

### 12.1 PWA

- **Manifest** (`/manifest.webmanifest`, always revalidated): `id`, `name`, `short_name`, `lang`, `dir`, `display: standalone`, `start_url` and `scope` `/`, `theme_color` and `background_color`, shortcuts to the inbox, the actions and the runs, and icons: PNG 192 and 512 (`any`), a **maskable** PNG 512 (opaque, the glyph inside the safe zone) and the SVG. The PNGs are rendered from the SVGs by `contrib/make-icons.sh`.
- **iOS:** `apple-touch-icon` (180 px, opaque), `apple-mobile-web-app-capable`, `mobile-web-app-capable`, `apple-mobile-web-app-title` and `apple-mobile-web-app-status-bar-style` in every page.
- **Service worker** (`/sw.js`, always revalidated, cache `approk-ui-<12 hex>`, derived from a hash of the files of `static/` when `/sw.js` is served): precaches only the interface (scripts, stylesheet, icons, manifest, offline page). Pages, API answers, logs and anything else that comes from the server are **never** cached or replaced; the worker does not touch non-`GET`, cross-origin or API requests.
- **Offline page:** when the network fails during a page navigation, the worker shows a static page ("You are offline") with a button to try again; it reloads on its own when the device is online again. It contains no data of the server, and a server answer (even an error or a redirect to the sign-in) is always shown as it is.
- **Update flow:** a new version is not activated on its own, so an open form or approval is not disturbed. The page shows a banner "A new version of approk is available." with a button **Reload**; only the click activates the new worker and reloads once. The page checks for updates when it becomes visible again and every hour. The first installation shows no banner.
- **Cache version:** the cache name is raised whenever a cached file changes, so installed clients load it.
- **Web Push:** the same worker shows notifications; see 12.3.

### 12.2 Request again after `stale`

An approval is closed as `stale` when the configured isolation changed before the decision (4.7), or when its fixed action was disabled, deleted or removed. A YAML action is removed when the catalog has no YAML action with its ID any more (the file was deleted or is invalid, or a saved action has the ID). The status line says it once ("sandbox configuration changed since the request, request the run again", or "action <id> is disabled since the request, request the run again"; "deleted" for a deleted action, "removed" for a removed one). A saved action closes its open approvals when it is disabled or deleted and at the start of approk; a YAML action with `approval: disabled`, or one that was removed, closes them at the start of approk and when somebody opens the approval, starts a manual dry run or decides on it (an approved run that has not started yet halts). A reload alone closes nothing: a file that is back before that leaves the request open. On the approval page and the run page, an approver or admin gets the button **Request again**: it creates a **new request** for the same action, parameters (secret ones too), ticket and reason (with a note that names the stale run), checked and recorded under the **current** configuration. It is a new run in `pending_approval`; **it is never approved or started by this step**, and a human has to decide on it like on any request. A request that is already open for the same action and parameters is returned instead of a second one. It is refused (409) when the run is not `stale`, when the fixed action no longer exists or needs no approval any more (it can then be started from the action page), and when the ad-hoc script no longer validates. It needs a signed-in approver or admin (user session with CSRF token; API tokens of clients cannot) and is written to the audit log (`requested_again`). The old run stays `stale`.

### 12.3 Web Push

Approvers get a notification on their devices when an approval is waiting. Standard Web Push: VAPID (RFC 8292), encrypted payloads (RFC 8291), delivery protocol RFC 8030. The messages go to the browsers' own push services; there is no Firebase and no other account. Details and operation: `docs/push.md`.

- **VAPID key:** a P-256 key, generated on first start as `<data>/vapid.pem` (mode `0600`, created atomically) or read from `push.vapid_key_file`; an unreadable configured file stops the start. Never logged, shown or sent; the data directory and a configured file are protected from scripts. Push is off without `push.subject` or an `https://` `server.base_url`, and when `push.disabled` is set.
- **Opt-in per device:** Account → Notifications has **Enable notifications** (the permission prompt follows the tap, 44 px target), **Turn off on this device**, **Send test notification** (rate limited) and the device list with **Remove**. One user can register 10 devices; a browser profile is one device and moves to the user who registered it last. iOS and iPadOS 16.4 or later deliver only to a web app on the Home Screen; in a Safari tab the page says so and shows the steps.
- **Who and what:** admins and approvers with a device get **a new approval** (after its review hold, 9.5) and **a new storage review** (always) and, per user and off by default, **a halted run** and **a failed run** (`reverted`, `interrupted`, `queued_timeout`). Viewers and disabled users get nothing. An approval that is already decided is not announced.
- **Payload:** `{title, body (the action name; for a run with `display` its title and requester), url (a local path), tag, kind, ts}`. No parameters other than the ones the author of the action put into that title and requester, no reasons, tickets, code, logs or secrets. The worker always shows a notification (browsers require it) and the click opens the page; it has no action buttons, fetches nothing and **never approves**: approving needs the signed-in page (9.1).
- **Delivery:** queued, never blocks a request or the engine; each delivery waits for its own slot (at most 16 requests in flight, 4 per push service, held for one request only), so a hanging push service delays only its own devices; retries on network errors, timeouts, 429 and 5xx with backoff (Retry-After honoured up to a minute); 404 and 410 remove the device; other answers are not retried. Outgoing requests: `https://` and public addresses only (checked at every connection), no proxy, no redirects.
- **Audit:** `push_subscribed`, `push_unsubscribed` (user, device, label, push service host; never the endpoint) and `push_device_removed`.
- **Not part of it:** a native app, action buttons in notifications, background re-subscription after `pushsubscriptionchange` (the page offers to enable again).

## 13. Interfaces: MCP and REST

### 13.1 MCP

Direct MCP server (official MCP Go SDK, Streamable HTTP, endpoint path placeholder `<MCP_PATH>`), authentication with the client token. Optionally approk can also be placed behind an MCP gateway that aggregates several servers. Approvals are **not** possible over MCP: MCP elicitation never decides an approval either.

Tools (each only when the client's permissions allow it):

| Tool | Purpose |
|---|---|
| `approk_list_actions` | fixed actions with description, parameters, category, approval requirement |
| `action_<id>` | every fixed action as its own tool with a typed parameter schema (when `mcp.expose`). Answers at once with `run_id`, `state`, `approval_url`. The optional parameter `wait_seconds` waits a bounded time for the result |
| `approk_run_action` | the same, generic: `{action, params, reason, ticket, dry_run}` |
| `approk_submit_script` | submit an ad-hoc action (format in section 13.3) |
| `approk_submit_action` | submit an action definition for storage (permission `submit_action`, same format as fixed YAML actions, section 5). Answers with `submission_id`, `state`, `version_no` |
| `approk_get_action_submission` | state of the submitted version (`pending`, `active`, `superseded`, `denied`, `expired`) |
| `approk_get_run` | state, parts, exit codes, test results, log path |
| `approk_get_logs` | log of a run or part (excerpt, line limit) |
| `approk_list_runs` | own runs, filter by state and action |
| `approk_get_approval` | state of the approval of a run |
| `approk_list_reviews`, `approk_get_review`, `approk_answer_review` | list, read and answer the reviews that are asked of the client (permission `review`, 9.5); the same data and rules as `GET /reviews`, `GET /reviews/{id}`, `POST /reviews/{id}` |
| `approk_cancel_run` | cancel a run (permission `cancel`) |
| `approk_search_audit` | search the audit log (permission `read_audit`) |
| `approk_share_document` | share a document for viewing (permission `share_document`, 3.2). Answers with `document_id`, `view_url` |
| `approk_ask_decision`, `approk_get_decision` | ask a question with 2 to 6 options and read the answer (permission `ask_decision`, 3.2a); the same rules as `POST /decisions` and `GET /decisions/{id}`; reading also with `read_all_decisions` |
| `approk_cancel_decision` | withdraw an own open decision (permission `ask_decision`, 3.2a); the same rules as `POST /decisions/{id}/cancel` |
| `approk_list_decisions` | list and search decisions (permission `ask_decision`: own, `read_all_decisions`: all); the same rules as `GET /decisions` with `limit` |

Note: with many fixed actions, one tool per action uses a lot of context. Per client the admin can control through `actions` which tools are visible.

### 13.2 REST (`/api/v1`)

JSON, bearer token or session cookie. Errors as JSON `{error, code, details}`.

| Method and path | Purpose |
|---|---|
| `POST /auth/login`, `POST /auth/logout` | sign in (password, TOTP) and sign out |
| `POST /me/totp`, `DELETE /me/totp` | set up (with `password`) or remove (with `password` and `code`) TOTP |
| `GET /me/push`, `POST /me/push/subscriptions`, `POST /me/push/status`, `POST /me/push/resubscribe`, `DELETE /me/push/subscriptions/{id}`, `POST /me/push/unsubscribe`, `POST /me/push/test`, `PUT /me/push/prefs` | Web Push devices and choices (user session only, 12.3) |
| `GET /actions`, `GET /actions/{id}` | actions and details |
| `POST /actions/{id}/runs` | request a run `{params, reason, ticket, dry_run}` |
| `POST /action-submissions` | submit an action definition for storage (permission `submit_action`) |
| `GET /action-submissions/{id}` | state of a storage review |
| `POST /action-submissions/{id}/approve`, `POST /action-submissions/{id}/deny` | decide a storage review (user session only) |
| `POST /actions/{id}/disable`, `POST /actions/{id}/enable` | disable or enable a saved action (user session only) |
| `DELETE /actions/{id}` | delete a saved action (soft delete, user session only) |
| `POST /runs` | submit an ad-hoc script |
| `GET /runs`, `GET /runs/{id}` | list runs, details |
| `GET /runs/{id}/logs?part=` | log; `GET /runs/{id}/stream` as SSE |
| `POST /runs/{id}/cancel` | cancel |
| `POST /runs/{id}/dry-run` | start a dry run afterwards (9.2); `409` without a part that has `dry_run: true` |
| `POST /runs/{id}/request-again` | request a `stale` run again as a new request under the current configuration; it needs a new approval (user session of an approver or admin, 12.2) |
| `POST /runs/{id}/reviews` | ask a client for a review `{reviewer}` of a run that waits for approval (approver or admin; 9.5) |
| `GET /reviews`, `GET /reviews/{id}` | reviews asked of the calling client, and one with run and archived action (client with `review`; 9.5) |
| `POST /reviews/{id}` | answer a review `{result, comment, code_hash, params_hash}` (client with `review`; 9.5) |
| `GET /runs/{id}/similar` | earlier approvals of the same client that resemble an ad-hoc run, with a diff against the closest one (approver or admin; 3.3) |
| `POST /runs/{id}/template` | save an approved ad-hoc run as a template, which creates a storage review `{id, title, description}` (user session of an approver or admin; 3.3) |
| `POST /runs/{id}/request-revert` | request the revert of a `succeeded` run as a new run of kind `revert` that needs its own approval (approver or admin, or a client with `request_revert`; 7.4) |
| `POST /runs/{id}/revert` | start the remaining revert of a `halted` run `{plan, confirm: true}` (user session of an approver or admin, 7.2) |
| `GET /approvals` | approvals of runs and storage reviews, marked by type (users only) |
| `GET /approvals/{id}` | approval of a run (users only) |
| `POST /approvals/{id}/approve` | approve `{categories, backup, double_confirm, confirm_failed_review}` (user session only; the last one is needed when a valid review failed, 9.5) |
| `POST /approvals/{id}/deny` | deny `{reason}` (user session only) |
| `GET /audit?q=&actor=&from=&to=` | audit log |
| `POST /documents`, `GET /documents/{id}` | share a document for viewing (permission `share_document`) or read it (user session only) |
| `POST /decisions`, `GET /decisions`, `GET /decisions/{id}` | ask a question with options (permission `ask_decision`), list, search and read decisions (a client its own, with `read_all_decisions` all; a user all) |
| `POST /decisions/{id}/answer` | answer once `{key, comment}`, `{keys, comment}` or `{other: true, comment}` (user session of an approver or admin, CSRF token) |
| `POST /decisions/{id}/undo` | take back the own answer within `decisions.undo_window` (user session of an approver or admin, CSRF token) |
| `POST /decisions/{id}/cancel` | withdraw an own open decision (client with `ask_decision`) |
| `GET/POST/DELETE /admin/users` | manage users (creating one needs `confirm_password` and, with TOTP, `confirm_code`: 9.3; delete only disables) |
| `GET/POST/DELETE /admin/clients`, `POST /admin/clients/{id}/rotate`, `PATCH /admin/clients/{id}` | clients, tokens, permissions (change them without a new token: 9.3a), callback; every change needs `confirm_password` and, with TOTP, `confirm_code` (9.3) |
| `POST /admin/reload`, `GET /admin/validation` | reload actions, validation errors |
| `GET /livez`, `GET /healthz`, `GET /version` | liveness and version (without sign-in, without details); `/healthz` is a deprecated alias of `/livez` |
| `GET /readyz` | readiness: 200 when startup finished and the database answers, otherwise 503 `{"status":"not ready"}` (without sign-in, without details) |
| `GET /metrics` | Prometheus metrics, off by default (13.4) |

### 13.4 Probes and metrics

| Endpoint | Answer |
|---|---|
| `GET /livez` | always `200 {"status":"ok"}` while the process serves HTTP |
| `GET /healthz` | deprecated alias of `/livez` |
| `GET /readyz` | `200 {"status":"ok"}` when startup finished and the database answers a ping within 2 s, otherwise `503 {"status":"not ready"}` |
| `GET /version` | `200 {"version":"…"}` |

None of them needs a sign-in, and none reveals details. The container `HEALTHCHECK` asks `/livez`.

**Metrics** in the Prometheus text format (0.0.4) on `GET /metrics`, **off by default**:
- `APPROK_METRICS_TOKEN` (min. 16 printable ASCII characters without spaces, or the file `APPROK_METRICS_TOKEN_FILE`; the file wins when both are set) turns it on at `/metrics` of the main address; scrapers send `Authorization: Bearer <token>`. Anything else is `401`, compared in constant time.
- `APPROK_METRICS_LISTEN` (`host:port`) serves `/metrics` **only** on that extra address (nothing else is served there, and the main address answers 404). The token is optional there; without one on a non-loopback address the start log warns. The address must differ from `server.listen`.
- Without either variable there is no `/metrics`.
- A bad value (short token, unreadable file, invalid address, address busy) stops the start. `approk validate` and `approk doctor` check the settings without starting the service. The token and the content of its file are never logged.

| Metric | Type | Labels |
|---|---|---|
| `approk_approval_requests_created_total` | counter | none |
| `approk_approval_requests_decided_total` | counter | `outcome`: `approved`, `denied`, `expired`, `cancelled`, `stale` |
| `approk_approval_requests_pending` | gauge | none |
| `approk_action_submissions_total` | counter | `outcome`: `created`, `approved`, `denied`, `expired` |
| `approk_action_submissions_pending` | gauge | none |
| `approk_runs_finished_total` | counter | `state`: the final state of the run |
| `approk_runs_active` | gauge | none: queued, running or reverting |
| `approk_callback_deliveries_total` | counter | `result`: `delivered`, `failed`, `dropped` |
| `approk_logins_total` | counter | `outcome`: `succeeded`, `failed`, `throttled` |
| `approk_http_requests_total` | counter | `route`: `api`, `mcp`, `web`, `static`, `probe`, `other`; `status`: `1xx` to `5xx` |
| `approk_build_info` | gauge | `version` |
| `metrics_series_dropped_total` | counter | none |

Counters count since the start of the process; gauges are read from the database on every scrape. **Labels stay small and fixed:** no user or client names, action names, run IDs, paths, addresses or secrets. Each metric keeps at most 1,000 series; the rest is dropped and counted in `metrics_series_dropped_total`. The exporter is the package `internal/metrics` (standard library only), the settings and names are in `cmd/approk/metrics.go` and `cmd/approk/metricssettings.go`.

### 13.3 Submission format for ad-hoc scripts

The same for `approk_submit_script` and `POST /runs`:

```json
{
  "title": "Short title",
  "reason": "Why, in one sentence",
  "ticket": "<TICKET_ID_OR_URL>",
  "params": { "name": "value" },
  "parts": [
    {
      "id": "create",
      "title": "Create container",
      "purpose": "One sentence, broadly defined",
      "category": "reversible",
      "executor": "<ALIAS>",
      "language": "bash",
      "targets": ["container:<NAME>"],
      "timeout": "120s",
      "outputs": [],
      "inputs": [],
      "code": "# --- ... ---\n...",
      "precheck": "...",
      "test":   { "run": "...", "retries": 12, "interval": "5s", "timeout": "90s" },
      "revert": { "run": "...", "test": { "run": "...", "retries": 1, "interval": "1s", "timeout": "10s" } },
      "backup": null
    }
  ],
  "dry_run": true
}
```

The server validates as for fixed actions (number of parts, character limit, required fields per category, executor allowed for ad-hoc, lint). `category` is the bot's proposal. Answer: `{run_id, state: "pending_approval", approval_url, warnings: []}`.

## 14. Configuration and deployment

### 14.1 Server configuration

One YAML file (path by flag or environment variable); secrets only through environment variables or files, not inline. Example (all values in `<…>` are placeholders):

```yaml
server:
  listen: "<ADDRESS>:<PORT>"
  base_url: "<URL>"            # for approval_url and cookies
  trusted_proxies: []          # optional, if a proxy is in front
paths:
  data: "<DATA_DIRECTORY>"     # SQLite
  actions: "<ACTIONS_DIRECTORY>"
  archive: "<ARCHIVE_DIRECTORY>"
limits:
  parts: { max_count: <NUMBER>, soft_limit_chars: <NUMBER>, hard_limit_chars: <NUMBER> }
  part_timeout_default: <DURATION>
  part_timeout_max: <DURATION>
  run_timeout_max: <DURATION>
  restart_wait: <DURATION>   # default 5m
  queued_max_age: <DURATION> # default 3h, 1m to 720h
  diff_max_lines: <NUMBER>   # default 200, 10 to 5000 (diff in the hint about similar approvals, 3.3)
  diff_max_bytes: <NUMBER>   # default 16384, 1024 to 1048576 (same hint)
  max_parallel_runs: <NUMBER>
approvals: { ttl: <DURATION>, min_approvals: <NUMBER> }   # min_approvals: default 1, up to 10 (9.1)
review:                        # optional, 9.5
  required_for: ["adhoc", "group:<GROUP>"]   # kinds adhoc/fixed/revert, action ID patterns, group:<name>
  reviewers: ["<CLIENT_NAME>"]               # clients with the permission review
  hold_until_answered: true                  # default true: no inbox entry and no push until the reviews are answered (9.5)
  hold_timeout: 10m                          # default 10m, 10s to 1h: the longest hold
templates:                     # optional, 3.3
  hints: true                  # false: no fingerprints and no hints
  min_similar: 3               # similar earlier approvals before a template is suggested (1 to 1000)
  max_distance: 8              # largest SimHash distance that counts as similar (1 to 32 of 64 bits)
tickets: { base_url: "<HTTPS_URL>" }   # optional, 3.2b: a ticket ID is appended
locks: { wait_timeout: <DURATION> }
executors:
  host-ssh:
    type: ssh
    allow_adhoc: true
    host: "<HOST>"
    port: <PORT>
    user: "<USER>"
    key_file: "<KEY_FILE>"
    known_hosts: "<KNOWN_HOSTS>"
    wrapper: "<WRAPPER_PATH_ON_TARGET>"
  local:
    type: script
    allow_adhoc: false
    sandbox: workdir             # none | workdir | readonly (10.4)
    network: allow               # allow | deny
  containers-docker:
    type: docker                 # 10.3
    endpoint: "<SOCKET_PROXY_URL>" # tcp://, http://, https:// or unix://, never the raw docker.sock
    stop_timeout: <DURATION>
    containers: { "<CONTAINER>": [status, restart] }
    commands:
      "<NAME>": { container: "<CONTAINER>", command: ["<ARG>", "..."] }
sandbox:
  required: false              # refuse scripts when Landlock is missing
  run_as: auto                 # auto | none | "<UID>:<GID>"
  read_paths: []               # directories or files
  write_paths: []              # directories or files (profile workdir)
  limits: { processes: 0, open_files: 0, file_size_mb: 0 }   # 0 = default, -1 = no limit
auth: { password_hash: argon2id, session_ttl: <DURATION> }
```

### 14.2 Container

- One static Go binary, one minimal container image on Alpine with `bash`, `openssh-client`, `python3` and `shellcheck`.
- The container starts as root so that scripts can run as the separate user `approk-run` (10.4); recommended capabilities: drop all, add `CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `SETUID`, `SETGID`, `KILL`, plus `no-new-privileges`.
- Volumes: data directory, actions directory, archive directory, SSH keys and `known_hosts` (read only). Ports and paths are placeholders (`<PORT>`, `<APPDATA>`). No `docker.sock` in the container.
- Environment variables: configuration path, key for encrypting TOTP and callback secrets (`APPROK_SECRET_KEY` or `APPROK_SECRET_KEY_FILE`), optional bootstrap credentials.
- Health endpoints: `/livez` (liveness, always 200 while the process runs) and `/readyz` (readiness: startup finished and database reachable). `/healthz` stays as a deprecated alias of `/livez`. TLS: approk speaks HTTP and runs behind a reverse proxy; no certificate in the service.
- Backup: data directory (SQLite) and actions directory, e.g. with the host backup. For SQLite a consistent dump or `VACUUM INTO` is created first (`approk backup <file>`).

## 15. Callbacks

Every client has its own **callback URL** (webhook). approk sends a `POST` with JSON when a run reaches a state the client needs to know about.

Events: `approval_requested` (when the approvers are told: at the request, or when its review hold ends, 9.5), `review_requested` (to the client that is asked for a review, 9.5; with `review_id`, `review_url`, `code_hash`, `params_hash`, without `parts` and `run_url`), `decision_answered` and `decision_expired` (to the client that asked a decision, 3.2a; with `decision_id`, `title`, `state`, `answer`, `answers`, `other`, `comment`, `decision_url`, no run fields; `decision_requested` and `decision_cancelled` are for push only), `approved`, `denied`, `expired`, `action_submission_approved`, `action_submission_denied`, `action_submission_expired`, `run_finished` (`succeeded`, `reverted`, `halted`, `halted_reverted`, `denied`, `expired`, `stale`, `queued_timeout`, `interrupted`, `cancelled`).

Content, **without script contents, without parameter values and without secrets**:

```json
{
  "source": "approk",
  "event": "run_finished",
  "run_id": "…",
  "action": "set-log-level",
  "kind": "fixed",
  "title": "Set the log level",
  "ticket": "T-17",
  "reason": "debugging the proxy",
  "state": "reverted",
  "started": "2026-12-08T02:30:00Z",
  "finished": "2026-12-08T02:31:12Z",
  "parts": [
    { "id": "set-value", "category": "reversible", "state": "reverted",
      "exit_code": 0, "test_passed": true, "reverted": true },
    { "id": "restart", "category": "safe", "state": "failed",
      "exit_code": 1, "test_passed": false, "reverted": false }
  ],
  "run_url": "<BASE_URL>/runs/<run_id>"
}
```

`title`, `ticket` and `reason` are those of the run. A client can also get the last lines of the run log (`log_tail`, masked like every log) when `callbacks.clients.<client>.log_lines` is set in the configuration (0 = off, at most 200). A client can also limit its callbacks to some events with `callbacks.clients.<client>.events` (empty = all; unknown names are a configuration error).

A callback failure never changes the result of the run. Retries with backoff (`callbacks.attempts`, default 5 attempts), result in the audit log. Signature in the header `X-Approk-Signature: t=<unix>,v1=<HMAC-SHA256(secret, t + "." + body)>`, so that retries can be recognized; additionally a delivery ID and a time limit. Instead of `log_path` the callback contains a `run_url` to the UI. The callback URL is `https` (or `http` inside the LAN); redirects are not followed (SSRF). Per client an optional fixed `Authorization: Bearer <token>` header in addition to the signature; the token comes from an environment variable or a file named in `callbacks.clients.<client>` (`bearer_token_env` / `bearer_token_file`), never from the configuration file or the database, and is never logged, audited or shown.

## 16. Security

- **Approval is the main control.** Ad-hoc code runs on the target with the rights of the executor, which can be far-reaching (for example root). Therefore the human sees the complete code, the categories and the plan before anything runs. The preview must never be shortened.
- **Binding to the code:** hash over code and parameters, execution only from the archived copy, hash check before every part (4.7).
- **What the approver reads is what the interpreter gets (Trojan Source).** Bidi controls (U+202A to U+202E, U+2066 to U+2069), zero-width characters, the byte order mark and other control characters can make a page show other text than the interpreter runs. The same applies to other characters without a visible shape. Countermeasures, built on one rule (format characters (Cf), control characters (Cc) except the line break and the tab, all other default ignorable code points (also unassigned ones), variation selectors except U+FE0E and U+FE0F, and U+2028, U+2029 and U+2800; one function, `action.IsHiddenControl`): a submission with such a character in the code, precheck, test, revert or backup of a part, in the title or an `env` value of the action, in the title, purpose or a target of a part, or in the reason or ticket of a request is refused with `400` that names the field and the character as `U+XXXX`; and every page that shows these texts (approval, run, action, inbox, lists, the diff of the similar-hint, *Show raw* of the arguments) writes the character as `<U+XXXX>`, also for runs that were stored before. The pages write more than is refused (`action.IsShownAsCode`): also U+FE0E, U+FE0F and every space of the category Zs other than U+0020, which stay accepted. Comments and decisions drop or refuse the same characters as the validation, except that the zero-width non-joiner and joiner (U+200C, U+200D) stay. A saved action that was stored before the check is checked again whenever it is read back (catalog build and reload, before a queued run starts, approval of a pending version, enabling), in every approval mode: it is not offered, and the message names the field and `U+XXXX`. A carriage return is such a character too: scripts come with LF line breaks. The hashes are not changed. The content of `files` is not refused, because it may be binary, but the pages make it visible in the same way (6.3); the same holds for the description of an action and the definitions of its parameters. Not covered: logs, push and webhook texts, documents.
- **Reviews are hints.** A review by a second client (9.5) is bound to `code_hash` and `params_hash`, cannot be given by the requesting client and never approves or blocks. A failed one only adds a confirmation. Countermeasures against misuse: the right `review` is its own permission, a client sees only its own reviews, comments are length-limited and escaped in the UI, every request and answer is in the audit log. A bot that gets the right `review` can only cry wolf; it cannot make an approval easier. It can delay the announcement of a request that asked for its review, by `review.hold_timeout` at most (default 10 minutes); the deadline does not move, and the page of the request opens by its link meanwhile.
- **Hints about similar approvals are hints.** They (3.3) never approve, skip or shorten an approval and are not part of any hash; a client never sees them. Risk: an approver could trust "similar to three approved scripts" and skim over a changed literal, because quoted text and numbers do not count for the comparison. Countermeasures: the page says it, shows the exact diff of every changed line, and the full code stays on the same page. A diff above `limits.diff_max_lines` / `limits.diff_max_bytes` is left out and replaced by a summary, so the hint stays readable on a phone; the approval still binds the full code. Fingerprints are only stored for runs a person approved and only compared within one requester, executor set and language set.
- **Save as template** is a human action that only creates a storage review (3.1): a client cannot call it, nothing is active before a person approves the review, the code hash of the template equals that of the approved run, the ID cannot replace an existing action, and every run of the template needs its own approval.
- **Four-eyes principle (`approvals.min_approvals`, 9.1).** One approver alone can no longer approve a run or a storage review when the setting is above 1. Countermeasures: the number is a server setting that no request, action or client can set; the votes must confirm the same `binding_hash`; the requester's vote does not count; a deny ends the request; the final binding hash and the checks before every part are unchanged. Limits: it counts different **accounts**, not different people (an admin who has two accounts, or who creates a second one, can still vote twice: user management is an admin right); with the default 1 a person can still approve their own request; a vote of a user who is disabled, deleted or demoted before the request is decided no longer counts.
- **Bots cannot approve,** cannot change the category and cannot confirm their own approval. Double confirmation is done by a human.
- **No shell strings from parameters:** parameters only as environment variables, validated by type.
- **Stolen admin session:** the cookie alone creates and changes no access; users, clients, tokens and callback URLs need the password and a TOTP code again (9.3).
- **Tokens** stored only as hashes, revocable one by one, with minimal permissions per client. Passwords with argon2id. TOTP and callback secrets stored encrypted.
- **Web:** `HttpOnly`, `Secure`, `SameSite=Lax`, CSRF protection, strict Content Security Policy, login rate limit.
- **Local scripts:** the `script` executor runs scripts as a separate user and, when the kernel offers it, under Landlock (10.4), so a script cannot read approk's database, secret key, SSH keys or process environment. Without Landlock only the separate user protects these files, and `approk doctor` says so.
- **SSH:** host key verification mandatory, forced-command wrapper with name check, symlink block and time limit, keys read-only in the container.
- **Protected paths:** whether bots may read or write certain drives or paths is up to the operator. approk does not enforce this technically (a script with the executor's rights could read them). The control is the approval: the human sees every path in the code. There is a general, configurable list of path patterns (`ui.warn_paths`), empty by default. A match produces a warning in the approval view and an audit entry, not a block.
- **Wrong category:** without a deny list, a part wrongly classified as `safe` is only noticed by the human or after the run. Countermeasures: note in the approval view (section 8) and audit.
- **Saved actions:** a bot can submit a definition that, after a single review, runs permanently as a fixed action. Countermeasures: every version needs its own storage review with complete, never shortened code; the active version is bound to `code_hash` and `version` and checked before every run; deleting and disabling only by a human in the UI; audit for submission, decision and state changes; limit of open approvals per client (3.1).
- **`approval: none` without an end** is a permanent standing approval. `approval_until` and the revocation (4.1) limit it; there is no maximum for the window (an approver can approve a window of years). Countermeasures: the end is part of the reviewed version, shown on the review page and the action page.
- **`approval: none`:** runs of fixed and saved actions with `approval: none` run without a human, even with `irreversible` parts. For YAML actions only whoever maintains the file sees the code; for saved actions the human reviews it once in the storage review. Countermeasures: `none` only with restricted parameters (fixed list of values or a strict, anchored pattern, 4.6), check of the pinned `code_hash` before every run, marking in the UI, an audit entry for every run without approval, rate limit and cooldown per action (checked in the transaction that records the run, so parallel requests cannot get past them together, 9.4). Whether a pattern can let a shell metacharacter through (a newline, a carriage return, `;`, a backtick, `$`, `|`, `&`, `<`, `>`) is read from the syntax tree of the pattern, not tried with sample values, so it does not depend on where in a value the character would stand. Limit: the list is the list; a negated class that excludes all nine characters passes and still lets every other character through (quotes, a leading `-`, glob characters), so an allowlist is the safer pattern. The anchors are not a heuristic: a pattern that starts with `^` and ends with `$` is always matched against the whole value (4.6).
- **Document view:** shared documents are not executable but may contain harmful HTML. Countermeasures: HTML sanitizing when rendering, strict Content Security Policy, signed-in users only (3.2).
- **Dry run before approval** runs unreviewed code, but only of parts with `dry_run: true` (9.2); its plan is labelled as reported by the script: for ad-hoc scripts therefore only through the button after review (9.2).
- **Denial of service:** rate limits, limit of open approvals per client, upper limits for code size, number of parts and logs (`limits.max_log_bytes`, default 1 MiB per part log; a longer log is truncated with a note).
- **Retention:** archived code and logs may contain sensitive content. Access only for users and for clients with read permission.

## 17. Possible later additions

- **Webhook triggers for fixed actions:** one endpoint per fixed action accepts calls from outside; the sender identifies itself by signature (HMAC) or by a secret in the URL. Parameters come from the body through a JSON path mapping; the body can be passed to the action as a file. With `approval: none` the parameters stay restricted (4.6).
- **File share:** simple upload and download with share links with expiry date, size limits and sign-in, building on the document view (3.2).
- **OIDC and passkeys (WebAuthn).**

## 18. Tests

- **Sandbox:** real Landlock tests run where the kernel supports it and are skipped with the reason otherwise (CI requires them). They cover both profiles, the network rule against a local listener and a regression test: a script cannot read a private key file or `/proc/<approk>/environ`, while a control run without sandbox can. The same regression runs as root with the separate user and Landlock turned off. Without Landlock, `sandbox.required` refuses before the script starts. Weakening the isolation after an approval stops the run.
- In tests the engine runs against a **fake executor** that dictates exit codes, output, timeouts and cancellations, without real processes or SSH.
- **Table tests** for the engine cover: life cycle and state transitions, order of the revert, stop at the `irreversible` part (`halted`), skipped part with failed test (no revert), locks per target, dedup of open approvals, and `code_hash` and `binding_hash` (also after the human changes the category or the backup choice).
- Validation of the action YAML and the ad-hoc format with example files, including the examples from section 5.
- The `ssh` executor is tested against a local SSH server in a test container, including the wrapper, process-group cancellation and the PID file.
- The `docker` executor is tested against a fake Docker API (allowlist refusal, exact name lookup, timeout, cancellation, error mapping, dry run, API version negotiation, unix socket and TLS, and that no request value changes container or command) and, in CI, against a real Docker Engine behind a socket proxy. The tests also cover acting on the inspected container ID (also after a recreate), a hanging ping that must not block other runs, the warnings for the raw socket and for unencrypted endpoints, `targets` against the code, a truncated exec stream and a quoted `work_dir`.
- Every bug fix gets a regression test that fails without the fix and passes with it.
- **Saved actions:** a submission without the permission `submit_action` is refused. A submission appears as a storage review in `pending` and cannot be started before that. After approval the version is active and bound to `code_hash`. A new submission with the same `id` creates a new version with its own storage review while the old one stays active; denying or expiring the new version leaves the old one active. An `id` of a YAML action is refused on submission; a YAML file created later with the `id` of a saved action is disabled. Disabling, enabling and deleting only work with a user session, not with a client token. A tampered saved version (differing `code_hash` or `version`) does not start and produces an audit entry. Open storage reviews survive a restart.
- **`approval: none`:** for `safe`, `reversible` and `irreversible`, `none` is accepted when all parameters are restricted, and refused for a free `string` without `pattern`, for an unanchored or arbitrary pattern and for ad-hoc scripts. A run with `approval: none` and an `irreversible` part runs without approval and without double confirmation and gets an audit entry.
- **Ad-hoc templates (3.3):** the fingerprint exists only for approved ad-hoc runs and is the same for scripts that differ in comments, white space, quoted text or numbers (distance 0), and for equal scripts. The hint is compared only with the same requester, executors and languages, respects `templates.max_distance` and `templates.min_similar`, is off with `templates.hints: false`, and is deleted with the archive retention. A diff is made only when the archive of the earlier run matches its `code_hash`; a missing or changed archive gives a note. A hint never changes the state of a run: a run that resembles three approved ones still waits for its own approval and does not run before. Saving a template needs an approver or admin, an approved ad-hoc run with a matching archive and a free `id` (existing YAML and saved action IDs are refused); it creates a pending storage review whose code hash equals the run's, activates nothing, and the resulting action still needs approval for every run. A client cannot save a template or read the hint. Template with a tampered archive or stored definition is refused or does not run.
- **Ad-hoc templates:** the normalisation ignores comments, white space, quoted text, long hex values and numbers (table test); scripts that differ only in those have the same SimHash, different scripts are far apart, and a line diff is exact and bounded (above the limits there is no diff, only a summary: table tests at the limit, one over, with multi-byte characters and binary data; code hash, params hash and binding hash are the same with and without the limit, and viewing the hint writes no audit entry). A fingerprint exists only for approved ad-hoc runs (not pending, denied or fixed ones), is found only for the same requester, executors and languages, and is purged with the archive retention; runs approved earlier are caught up from the archive. The hint counts, suggests from `templates.min_similar`, a missing or changed archive gives a note instead of a diff, and the diff shows changed targets, timeouts and dry run. A viewer sees the approval page without the hint. `GET /runs/{id}/similar` answers 200 with `similar: null` and a note when the archive is gone or changed. Runs whose archive is unreadable get a marker once and are not retried. A run that resembles three approved ones still waits for its approval and does not run (regression test for the binding). Save as template: refused for clients, viewers, pending, denied, fixed and unknown runs, taken IDs and invalid IDs, and for a changed archive; the version has the code hash of the run, is pending, cannot be started before the review, is deduplicated, and a tampered stored definition does not run. The API and the web form check the CSRF token.
- **Document view:** a submission without the permission `share_document` is refused. A document is visible through its URL only to signed-in users and appears in the list. Markdown with `<script>`, event handlers or `javascript:` links is sanitized; external images are not loaded. A document above the size limit is refused. Neither a run nor an approval is created, and there is an audit entry.
