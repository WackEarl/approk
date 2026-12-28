# Security model

This is the short version. The full design is in [SPEC.md, section 16](../SPEC.md#16-security) and, for scripts, [section 10.4](../SPEC.md#104-sandbox-of-the-script-executor). To report a problem, see [SECURITY.md](../SECURITY.md).

## What approk is for

approk lets automated clients (bots, agents, scripts) ask for actions and lets a person decide. It does not make a dangerous action safe. It makes sure that a person has seen exactly what will run, and that nothing else runs.

## What approk protects against

| Threat | How approk deals with it |
| --- | --- |
| A bot runs something nobody reviewed | A run waits for a human decision. The approver sees the complete code, the parameters, the categories and the risk; the preview is never shortened. |
| The page shows other code than the interpreter runs (direction overrides, zero-width and control characters, "Trojan Source") | Invisible characters (format characters (Cf), control characters (Cc) except the line break and the tab, all other default ignorable code points (also unassigned ones), variation selectors except U+FE0E and U+FE0F, and U+2028, U+2029 and U+2800) are refused in code, titles, purposes, targets, reason and ticket (`400` with the field and `U+XXXX`) and shown as `<U+XXXX>` on every page that shows these texts, also for older runs (the pages also write U+FE0E, U+FE0F and spaces other than U+0020 this way); a saved action stored before is checked again when it is read back and not offered. Scripts must use LF line breaks. See SPEC 16. |
| Code changes after the approval | The approval is bound to a hash over code, parameters, decisions and the isolation (`binding_hash`). approk runs only the archived copy and checks the hash before every part. Any change makes the approval stale. |
| A second opinion is missing | A client with the right `review` can be asked for a review of exactly the code and parameters of a run (`review.required_for`, or by hand). It is bound to their hashes, so a review of other code is refused or marked invalid. A review is a hint only: it never approves or blocks, and a failed one needs one more confirmation. A request that asked for reviews is held back from the inbox and the push notification until they are answered or `review.hold_timeout` has passed (`review.hold_until_answered`); that only delays the announcement, the deadline does not move and the approval page still opens by its link. The requesting client is never its own reviewer, and the reviewer reads the code with the same masking as the approver. See [Reviews](api.md#reviews). |
| The same ad-hoc script is approved over and over (approval fatigue) | The approval page shows how often similar scripts of the same client were approved, with an exact diff against the closest one, and suggests a template (a diff above `limits.diff_max_lines` / `limits.diff_max_bytes` is replaced by a summary, so the complete code is what gets read): a person saves an approved run as a fixed action (`POST /runs/{id}/template`), which only creates a storage review that a person reads in full. Hints never approve, skip or shorten anything and are not part of the binding; only approvers and admins see them (not clients, not viewers), and only they can save templates. The comparison does not cover the sandbox of the executor, and quoted text and numbers do not count. Similar is not the same (quoted text and numbers do not count), so the diff and the complete code stay on the page. See [Ad-hoc scripts as templates](api.md#ad-hoc-scripts-as-templates). |
| A bot approves its own request | Only signed-in users with the role `approver` or `admin` can approve, in the web UI. Clients cannot approve or change the category. Irreversible parts need a second confirmation. |
| A request is mislabelled as harmless | The client only proposes the category per part. The approver confirms or changes it, and the approval view marks conspicuous patterns in parts labelled `safe`. approk does not check that a `safe` part really changes nothing. |
| Shell injection through parameters | Parameters are typed, validated and passed as environment variables, never spliced into code. |
| Stolen database or archive | Tokens are stored as hashes, passwords with argon2id, TOTP and callback secrets encrypted. Secrets are masked in logs. |
| Browser attacks on the approval UI | `HttpOnly`, `Secure` (when `base_url` is https, the request came over TLS, or a trusted proxy sends `X-Forwarded-Proto: https`), `SameSite=Lax` cookies (sent when an approval link is opened from another site, but not on requests that another site starts with POST), CSRF tokens, a strict Content Security Policy, login rate limit, sanitized document view. |
| A stolen admin session creates or changes access | Creating or deleting a user, creating, rotating or revoking a client, changing its rights and its callback URL need the password of the acting admin and, with TOTP, a code that works once. The session cookie alone is not enough. All these actions and the TOTP changes share one limit of 5 wrong attempts per user, counted before the check; refusals are audited (`stepup_failed`, `stepup_throttled`). Not covered: approvals, enabling or disabling a user, reloading the actions. |
| A script reads approk's own data | See the sandbox below. |
| Flooding | Rate limits, a limit of open approvals per client, size limits for code, parts and logs. |
| Silent changes | Every request, decision and state change is written to an audit log. |
| A client gives itself more rights, or an old token has to be replaced to change a right | Rights change without a new token (`approk client set`, the admin page, `PATCH /admin/clients/{id}`, `provision.reconcile_permissions`), but only by an admin who confirms it with the password (and a TOTP code) or the operator on the console: never by a client token, even one with every right, and there is no MCP tool for it. Every change is audited as `client_rights_changed` (names of rights only, no token), applies from the next request, and a revoked client cannot be changed. `ask_decision` is on by default: a question is no run and no code, only a person answers, and `decisions.max_open_per_client` bounds it; it is switched off per client. |
| Secrets copied out of a container | Accounts can be created at start from files (`provision`, `APPROK_BOOTSTRAP_PASSWORD_FILE`), so nobody has to run commands in the container or read a generated password. Provisioning only creates, never overwrites or re-enables, checks every file before it creates anything and never logs or prints a password, a token or a token prefix. Files that others can read, or the script user can, are reported by `approk doctor` and in the log. See [Provisioning from files](deployment.md#provisioning-from-files). |

## What the sandbox of local scripts does

The `script` executor starts every script as a child of a small helper. Two layers keep a script away from approk's database, secret key, archive and SSH keys:

1. **A separate unprivileged user** (`sandbox.run_as`). It works on every kernel when approk runs as root. The container image runs approk as the non-root user `65532:65532` by default; start it as root (`--user 0:0`) to use the separate user.
2. **Landlock**, where the kernel offers it: the script can read the system directories and its own work directory and write only its `out/` and `tmp/`, plus the paths the operator allows. Optionally it cannot open TCP connections.

What confines a script therefore depends on the kernel and the settings. `approk doctor` prints what is enforced and warns about gaps, and the run page shows what was enforced for each part. Read the [deployment guide](deployment.md#hardening) before you run approk on a host whose kernel has no Landlock.

## What approk does not protect against

- **An approved malicious script.** Approval is the main control. If an approver confirms code that does harm, approk runs it with the rights of its executor. Read the code, especially for `irreversible` parts.
- **A compromised approver account.** Whoever can sign in as an approver can approve. Use strong passwords and TOTP, and give the role only to people who review.
- **Targets that trust the executor too much.** For `ssh`, the target should confine what a script can do (the forced-command wrapper in `contrib/` helps). An `ssh` executor that logs in as root, such as `host-root` in `examples/config.container-ssh.yaml`, gives every approved part the whole host, and its key is as good as root ([what that means](ssh-executor.md#what-host-root-means)). The `docker` executor needs a socket proxy with minimal permissions; never give approk the raw Docker socket.
- **Exposing approk without TLS.** approk speaks plain HTTP and expects a reverse proxy with HTTPS in front of it.
- **Resource exhaustion by an approved script.** Memory, total disk usage and CPU time are not limited by approk; use container limits. The part timeout bounds the run time.
- **Concurrent runs of the `script` executor** share the script user. Landlock separates their work directories, the user alone does not.
- **A provisioning file that others can read.** Provisioned passwords and tokens are only as safe as their files and the container secrets or mounts that hold them. approk warns about readable files but does not change their permissions. A provisioned password stays valid until someone resets it, so use a one-time value and change it after the first sign-in where that matters.
- **A secret in another form.** approk masks the secrets it knows (`secret` parameters and the secret headers of `http` and `mcp` executors) in run logs, messages and the audit log, also as they are written inside JSON, in error texts, in shortened values and in very long lines. A value that a script or a server encodes in another way (base64, URL encoding) or splits is not recognized. Of a callback URL, a failed delivery records only the scheme, host and port.
- **Readable secret files.** `approk doctor` warns when the script user can read a configured secret file: keys, tokens, provisioning files, header values (`file`), TLS keys and callback bearer tokens. It does not change permissions.
- **Protected paths.** approk can warn about patterns (`ui.warn_paths`) but does not block them; a script with the executor's rights could read them. The control is the approval.

## Supply chain

- Release binaries, checksums and the container image are signed and come with an SBOM and a build provenance attestation ([releasing.md](releasing.md)).
- Dependabot keeps Go modules and GitHub Actions up to date; Actions are pinned to commit SHAs.
- CodeQL scans Go, the web UI's JavaScript and the workflows; CI also runs `govulncheck`.
