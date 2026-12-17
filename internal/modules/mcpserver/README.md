# MCP server module

gopencode as an MCP server: other clients (ChatGPT, Muse,
Claude Code, ...) connect and their tasks run as ordinary turns
in visible tabs, one at a time in FIFO order, under the
`/settings` permission mode exactly like local turns.

- `/start-mcp` starts the server and shows the URL in a dialog
  with a Copy link button. Esc closes only the dialog.
  `/start-mcp --rotate-token` mints a new token, invalidating
  the old one at once.
- `/stop-mcp` stops it. Disabling the module in `/modules` or
  quitting gopencode also stops it; queued/running remote tasks
  are cancelled then.
- The status strip shows the server while it runs; after
  `idleSeconds` (default 60) with no task and no authenticated
  request the row goes static and no tick stays armed. The
  server keeps listening until stopped.

## Endpoint and auth (phase 1: localhost + token)

Streamable HTTP `POST /mcp`, legacy initialize dialect
(2025-03-26 / 2025-06-18 / 2025-11-25), loopback bind only.
Each `initialize` issues an `Mcp-Session-Id`: one connected
client, one dedicated tab. Several clients connect at once.

Auth is the persistent static token, as
`Authorization: Bearer <token>` or `?token=<token>`. No or
invalid credential answers `401` with a `WWW-Authenticate`
challenge naming the protected-resource metadata, so OAuth
discovery can plug in later. Treat the token URL like a
password. A public tunnel URL and OAuth are later phases on
this same endpoint; phase 1 is reachable from this machine.

Tools: `start_task` (returns a `task_id` at once), `get_task`
(long-poll, max 20 s), `cancel_task`, `get_status`,
`list_sessions`. A client only ever sees its own tasks.

## Files

- `~/.gopencode/settings.json`, key `mcpServer` (non-secret):
  `{"port": 8765, "idleSeconds": 60}`. Port `0` is ephemeral;
  a taken port falls back to ephemeral. Absent file/key loads
  the defaults.
- `~/.gopencode/mcpserver.json` (mode 0600): the token and,
  later, OAuth state. Never paste this file.

## Removing the module

Disable it in `/modules`, or delete this package plus its
import and Register line in `internal/modules/all.go` and
rebuild: `/start-mcp` and `/stop-mcp` disappear with it.
