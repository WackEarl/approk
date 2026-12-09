# Stability and versioning

approk follows [Semantic Versioning](https://semver.org/). This page says what that means for the parts you depend on. The current line is `1.0.0-rc…`; a release candidate may still change in the ways listed under "Before 1.0.0".

## What is stable

From `1.0.0`, a minor or patch release does not break these without a deprecation first:

| Part | Compatible between `1.x` releases | May change in a minor release |
| --- | --- | --- |
| **Configuration** (`config.yaml`, environment variables) | Existing keys keep their name, meaning and default. A configuration that starts on `1.0` starts on `1.x`. | New keys, with a default that keeps the old behaviour. A default may become stricter only for a security reason, and the changelog says so. |
| **REST API** (`/api/v1`) | Paths, methods, request fields, response fields and status codes that exist. | New endpoints and new response fields. Clients must ignore fields they do not know. |
| **MCP tools** | Names, input schema and result fields of the tools in [docs/mcp.md](mcp.md). | New tools and new optional fields. |
| **Action YAML** | Existing fields and their meaning ([examples/actions](../examples/actions)). | New optional fields. |
| **Callbacks** | Event names, payload fields and the signature format ([docs/callbacks.md](callbacks.md)). | New events and new payload fields. |
| **Database** | Migrations are numbered, embedded in the binary and only go forward. Upgrading from any `1.x` to a later `1.x` works without manual steps. | New tables and columns. |

Unknown keys in `config.yaml` and in action files are rejected on purpose (typos must not turn a safety setting off), so an old binary does not start with a newer configuration that uses a new key.

## What is not covered

- The look of the web UI, its HTML structure, URLs of web pages (`/approvals/…`) and the text of messages. Use the API.
- Log lines and the audit text.
- Internal packages (`internal/…`); approk is not a Go library.
- The container's contents other than the entry point, the `/data`, `/actions`, `/archive` and `/config` paths and the port.
- Behaviour that is documented as not enforced, for example where a kernel offers no Landlock.

## Security fixes

A security fix may tighten behaviour in a minor or patch release even where that breaks a setup that was only working because of the weakness. The changelog says so under "Security" and, where it applies, how to opt out.

## Deprecation

A feature that will be removed is announced in the changelog and in the documentation, keeps working for at least one minor release, and is removed in the next major release. Where a warning is possible, the server logs it at startup.

## Upgrades and downgrades

- **Upgrade** by replacing the binary or image. Migrations run when the server starts. Take a backup first ([docs/deployment.md](deployment.md#backup)).
- **Downgrade is not supported.** A database written by a newer version is refused by an older binary ("database schema version … is newer than this binary"). To go back, restore the backup taken before the upgrade.
- Skipping minor versions is supported within `1.x`.

## Before 1.0.0

Release candidates (`1.0.0-rcN`) aim at the rules above, but anything in them may still change if testing finds a problem. Each change is in the [changelog](../CHANGELOG.md).
