# MCP server

approk is an MCP server over Streamable HTTP at `server.mcp_path` (default
`/mcp`). Clients authenticate with their API token:
`Authorization: Bearer <token>`. User sessions cannot use MCP.

The tool list depends on the client's permissions:

| Tool | Needs | Purpose |
|---|---|---|
| `approk_list_actions` | – | fixed actions the client may request, with parameters, categories and approval mode |
| `action_<id>` | action allowed, `mcp.expose` not `false` | one tool per fixed or saved action with a typed parameter schema: `{params, reason, ticket, dry_run, approval_ttl, document_id, wait_seconds}` |
| `approk_run_action` | any allowed action | generic form: `{action, params, reason, ticket, dry_run, approval_ttl, document_id, wait_seconds}` (`document_id`: a shared document the approver reads with the approval) |
| `approk_submit_script` | `submit_adhoc` | submit an ad-hoc action (same JSON as `POST /api/v1/runs`, also `document_id`), optional `wait_seconds` |
| `approk_submit_action` | `submit_action` | submit an action definition for storage review: `{definition}` as JSON object or YAML string |
| `approk_get_action_submission` | `submit_action` | state of a submitted version |
| `approk_get_run` | – | run state, parts, exit codes, test results, `run_url` |
| `approk_get_logs` | – | run or part log: `{run_id, part, max_lines, dry_run}` |
| `approk_list_runs` | – | own runs (all runs with `read_all_runs`) |
| `approk_get_approval` | – | approval state of a run with the decision `comment` (and `deny_reason`, its old name; read only) |
| `approk_cancel_run` | `cancel` | cancel an own run |
| `approk_search_audit` | `read_audit` | search the audit log |
| `approk_share_document` | `share_document` | share a read-only document: `{title, format, content, mime, attachments}` |

Requests return at once with `run_id`, `state`, `approval_url` and
`run_url`. With `wait_seconds` (at most 90) the call waits for the run to
finish and then includes the finished run. A person approves in the web UI;
there is no MCP tool, elicitation or other MCP path that approves or denies.

Errors (validation, missing rights, rate limits) are returned as tool errors
with a `code: message` text so the model can correct the request.

The server is stateless: every request is authenticated on its own and the
tool list always reflects the current permissions and actions.
