# Security policy

approk decides what runs on your systems, so security reports are taken seriously.

## Reporting a vulnerability

Please **do not open a public issue** for a security problem.

Use GitHub's private vulnerability reporting instead: open the [Security tab](https://github.com/WackEarl/approk/security) of the repository and choose **Report a vulnerability**. Only the maintainers can see the report.

Please include:

- the approk version (`approk version`) and how you run it (container or binary, executors in use),
- what you did, what you expected and what happened,
- a minimal way to reproduce it, if you have one.

You will get an answer within a few days. A confirmed problem is fixed in a new release; the report is published as a security advisory together with the fix, and you are credited unless you prefer not to be.

## Supported versions

Security fixes go into the latest release. There are no backports to older releases; upgrade to the latest version (see [docs/releasing.md](docs/releasing.md) for how to verify a release).

## What counts as a vulnerability

The security model is described in [docs/security.md](docs/security.md). In scope are, for example:

- running code that was not approved, or code that differs from what the approver saw (this includes a page that shows other code than the interpreter runs, for example through direction overrides or invisible characters that approk neither refuses nor shows as `<U+XXXX>`),
- a client (bot) approving, or changing the category of, its own request,
- reading or changing approk's data, keys or secrets from a script, the web UI or the API without permission,
- bypassing authentication, CSRF protection or the permission checks,
- cross-site scripting in the web UI or the document view.

Out of scope: problems that need an already approved malicious script (approval is the main control), and weaknesses of a deployment that ignores the [hardening guide](docs/deployment.md#hardening) (for example serving approk over plain HTTP to the internet).
