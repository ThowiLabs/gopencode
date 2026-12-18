# MCP server module

gopencode as an MCP server: other clients (ChatGPT, Muse,
Claude Code, ...) connect and their tasks run as ordinary turns
in visible tabs, one at a time in FIFO order, with full access
(the token is the only gate; see Full access below).

- `/start-mcp` starts the server and shows the short
  connection dialog (what it is, the URL, one full-access
  line, Copy/Close) with a Copy link button. Esc closes only
  the dialog. It takes no arguments. Ctrl+R in that dialog
  arms PIN regeneration — press Ctrl+R again to confirm;
  any other key disarms, and Esc disarms and closes. The
  dialog refreshes in place with the new URL.
- `/login-mcp` manages the clients, like `/login` manages
  providers but for MCP clients (ChatGPT web, Claude web,
  Muse web): created clients and linked agents in one list,
  distinguishable per row, Add MCP client last. Add prompts
  for a name, generates the client's PIN, starts the server
  when stopped and shows the connection dialog with the PIN
  URL (Copy link; Esc returns to the list, refreshed);
  Enter edits a name; `c` on a created client shows its
  connection URL again (starting the server first when
  stopped; a disabled module refuses); ctrl+d/x
  deletes/forgets in two steps. Opening the list starts
  nothing. It is the same list implementation as the
  settings Linked agents sub-list, so edit/delete behave
  identically in both. Typing `/login-mcp` in full, or
  picking it from the slash popup after typing `/login`,
  opens MCP clients — never the provider list. A client
  dialog shown while the tunnel is still starting says so
  and labels the loopback URL local; the public URL with
  that client's PIN lands in the same open dialog by itself
  when the tunnel comes up (a failure lands there too).
  Creating a client or pressing `c` against a running
  server reuses the public URL it already has — nothing
  restarts or re-raises the tunnel for a client dialog. The
  `/start-mcp` URL carries the global token; created clients
  have their own PIN and URL.
- `/stop-mcp` stops it. Disabling the module in `/modules` or
  quitting gopencode also stops it; queued/running remote tasks
  are cancelled then.
- Preferences live in `/settings` → Advanced → Modules → MCP
  server (the generic module-settings seam; the base
  `/settings` screen stays the 1:1 ocd copy): live status,
  Connection URL (starts the server first when stopped, then
  opens the same dialog as `/start-mcp`), public tunnel on/off,
  port (validated 0–65535 in the prompt; an invalid value shows
  the error there and is not persisted), Linked agents (below),
  Regenerate PIN (the global token; first Enter arms with a
  warning that global-token clients disconnect, second Enter
  executes, any other key/Esc disarms; works stopped or
  running, and running it opens the connection dialog with
  the new URL), idle timeout, and Restart/Stop while running. Port and tunnel are read only at
  start: while the server runs with different saved values the
  rows say "applies on restart" and the section note summarizes
  it; Restart applies them without leaving settings. The idle
  timeout applies at once. While the module is disabled the
  screen stays visible, muted and editable, but Connection URL
  refuses to start a disabled server. Edits persist into the
  `mcpServer` block of `settings.json`, preserving unknown keys;
  a damaged document is an error, never overwritten.
- Created clients and PINs: a registry entry made ahead of
  time under a chosen name carries its own generated PIN
  (`pin` in `mcpserver.json`, 0600 with the rest). The PIN
  authenticates as that entry directly (Bearer or
  `?token=`, constant-time, same rate limit), so the created
  name is the display name everywhere whatever the client
  reports (`reported_name` records that), its identity is a
  random `created:...` id that is also its tab origin key
  (live tabs bind only to it, never to a same-reporting
  global-token client or the reverse), and deleting the entry
  revokes the PIN for the very next request — live session
  included — while live tabs and tasks stay until closed. Entries without a PIN are linked agents on
  the global token; a legacy registry loads unchanged, and a
  damaged one (a PIN equal to the global token, two entries
  sharing a PIN, a PIN without a name) is a visible error,
  never overwritten.
- Linked agents: every client that connects (`initialize`) is
  remembered in the `agents` key of `mcpserver.json` (reported
  name, version, first/last seen, task count; the identity is
  the stable client id — normalized name plus a truncated
  SHA-256 of the credential — and is never reported to a
  client). The Linked agents row (`N linked · M connected`)
  opens the list, like `/login`: one row per agent in
  first-seen order, green when connected, muted with its
  last-seen time otherwise, tab count and titles, version,
  auth method and task count in the selected row's info.
  Created clients read `created · own PIN` (delete revokes
  the PIN); linked agents read `linked · global token`
  (forget drops only the entry). With
  the server stopped it shows the persisted registry and says
  so, without starting anything; an agent links by connecting,
  there is no Add row, and nothing is auto-pruned. Forgetting
  (ctrl+d or x, two-step: the row arms as "Press ctrl+d again
  to confirm") deletes only the registry entry — live tabs and
  tasks are untouched, and reconnecting links the agent again
  as new. Enter on a row opens the rename prompt
  prefilled with the display name: a custom name is display
  only (identity, tabs and tasks never change), persists in
  the registry (also editable with the server stopped), and
  shows everywhere the reported name did — the list, the
  client's tab title, the green `Name · MCP` label, the
  strip, the traces. Clearing it (or typing the reported
  name) reverts; re-entering the agent's own name is a
  no-op. Names are unique on their normalized form (the
  identity normalization: case/spacing variants collide,
  printable ASCII, at most 64): taking a name another linked
  agent holds arms the prompt — `Name "X" is already used by
  <agent>. Press Enter again to confirm and replace it.` —
  and only the second Enter on the same text replaces (the
  displaced agent loses its custom name and falls back to
  its reported name, keeping its live tabs and tasks; a
  displaced created client — or a linked agent whose
  reported name is the taken name — is deleted instead, its
  PIN (if any) revoked, and the armed note says so);
  editing the text or Esc cancels the arming. A created
  client must keep a name (clearing is refused in the
  prompt), clearing a linked agent back to a reported name
  another entry displays is refused rather than duplicated,
  and a global-token client whose reported name is held
  links under a distinguishing name (`ChatGPT (linked)`),
  so no two entries ever display the same name.
  `get_status`/`list_sessions` report each connected client
  with `name` (the display name) and `reported_name`.
- The status strip shows the server while it runs; after
  `idleSeconds` (default 60) with no task and no authenticated
  request the row goes static and no tick stays armed. The
  server keeps listening until stopped.
- Client activity is fully visible: a client's messages render
  in its tab with a green bar and a `ChatGPT · MCP` label
  (white body; local messages in that tab keep the normal
  colour; the origin is display-only and never reaches the
  model), its tab shows a green spinner while it acts and a
  green dot for unseen activity until visited, and the strip
  names the client and its current action (`MCP server ·
  ChatGPT · Running shell… · <host>`), queued tasks included
  (`Claude · queued: <first line>`) without putting the queued
  prompt in the transcript early. Cancelling a task leaves a
  green system row in its tab, and so does every session
  control (below): opening a tab, changing its model or
  renaming it traces in that tab; closing one names itself on
  the strip and in another of the client's tabs when it has
  one. The origin (client name
  snapshot) marks the live tab and green rows left in a human
  session; exports of that human session name it
  (`## User (ChatGPT via MCP)`). Focus is never stolen.

## Endpoint and auth (localhost + token)

Streamable HTTP `POST /mcp`, legacy initialize dialect
(2025-03-26 / 2025-06-18 / 2025-11-25), loopback bind only.
Each `initialize` issues an `Mcp-Session-Id` for that
connection, but the client identity behind it is stable across
reconnects: normalized client name (trimmed, lower-cased,
whitespace collapsed) plus a fingerprint (truncated SHA-256)
of the credential presented — never the raw token, and the
same whether it arrived as a header or `?token=`. Session-less
callers get the same treatment from their User-Agent. So a web
client that reconnects per message reuses its default tab and
its tasks instead of piling up a new tab each time, and
connecting, `tools/list`, `get_status` or `list_sessions`
alone opens no tab — the first action that needs one
(`start_task`, `open_session`, a direct call, a share) creates or
reuses it. Sessions created for a client are temporary and
separate from the human's durable sessions: in memory only,
never written to `sessions.db` or `openTabs`, never listed in
`/sessions`, gone on close or gopencode exit, and capped at 10
open per client identity. Client-origin rows written by older
builds are hidden from restore/list, not deleted. Persistence
of client sessions is planned later; for now the origin
marking and restore machinery stay in place behind that
policy. Several clients connect at
once; different names (ChatGPT, Claude, ...) are different
clients with separate tabs, while two simultaneous
connections reporting the same name with the same credential
share one client's tabs until OAuth gives each its own
subject. Regenerating the PIN re-keys every auto-linked
identity to the new fingerprint (registry, live clients, task
ownership, tab ownership), so the same client reconnecting
with the new URL is the same agent — custom name, tabs and
tasks intact. Created clients never move.

An `Mcp-Session-Id` the server no longer knows — issued
before a restart, a tunnel reconnect or an idle cleanup — is
deliberately re-linked instead of rejected. Streamable HTTP
prescribes `404` there so the client re-initializes, but web
clients do not reliably do that and the conversation dies
("Session terminated") even though the credential is still
valid. So, after auth passes, the unknown id is bound to the
identity the credential on that very request resolves to —
the created client for a PIN, the linked agent for the
global token — and the call runs normally, keeping identity
and name; any temporary tabs from before a restart are gone
and recreate on first use. The session id is never a credential: a bad
credential is `401` exactly as before, and a session the
server knows but issued to a different credential is never
re-bound under the caller (that one stays `404`).

Auth is the persistent static token or a created client's
own PIN, as `Authorization: Bearer <credential>` or
`?token=<credential>` (`auth_method` reads `token-header`/
`token-query` or `pin-header`/`pin-query`). No or
invalid credential answers `401` with a `WWW-Authenticate`
challenge naming the protected-resource metadata, so OAuth
discovery can plug in later. Treat the token URL like a
password. Failed attempts are counted per source IP and
rate-limited: 10 failures inside 5 minutes block the IP for
5 minutes (`429` + `Retry-After`, correct token included; a
success clears the count). Through the tunnel every web
client arrives from loopback, so that block is shared — short
by design, and the PIN can be regenerated from the TUI
meanwhile (settings row or Ctrl+R in the dialog; the old
token dies at once, the tunnel keeps its host, created PINs
are unaffected, and a green trace names the rotation — the
new token only ever appears in the connection dialog). OAuth is a later phase on this same endpoint.

Tools: `start_task` (returns a `task_id` at once), `get_task`
(long-poll, max 20 s), `cancel_task`, `get_status`,
`list_sessions`, and session controls: `list_models`,
`set_model`, `open_session`,
`close_session`, `rename_session`. A client only ever sees
its own tasks. `get_status` also reports the tunnel
(`public_url`, `tunnel: up|starting|failed|disabled`); it
has no tunnels block — project tunnels report through
`tunnel_list`.

`tools/list` also carries the module tools the host offers:
tools another enabled module provides, collected and
dispatched through the host seam (`module.ToolProviderModule`)
so this module never imports the provider. Today that is the
tunnels module's `tunnel_start {port, label?}` /
`tunnel_list` / `tunnel_stop {id}` / `tunnel_status {id}`
(public Gradio tunnels for local projects; shared/global
ownership, green trace naming the client, cap 8, this
server's own listener port refused — see that module's
README). Disabling or deleting the provider removes its
tools from `tools/list` and dispatch alike; a module-tool
call creates no tab and does not queue FIFO with tasks.

## Session controls (full access to every session)

Each client holds a temporary default tab (created by the
first action that needs one, reused across reconnects while
gopencode stays running, recreated by the next task after it
closes) and may open more with `open_session {title?}`, up to
10 open per client identity; beyond the cap the call errors
and tells the client to reuse or close one. `start_task` takes an explicit
`session_id` to continue a specific tab; omit it for the
default. `list_sessions` marks the caller's tabs
`yours: true` — information, not a permission boundary:
full access covers every session, so a client may run tasks
and controls in any tab, including the local user's own
window and other clients' tabs, without opening a new
session first; work in the human's window persists with that
human session. `list_models` reports the selectable models
(`provider/model` + provider, no keys/URLs) and which model
each open session uses; `set_model` changes one session's
model, validated against that catalog (unknown id = error
with the valid list), never touching the user's
selected/recent preferences — a running turn keeps its model,
a queued task applies the new one at start. `close_session`
closes a tab and cancels its tasks: a client-created temporary
session and its history are discarded, while a human tab's
stored row persists. `rename_session` renames one. There is no focus
tool and no delete tool. Only a session that does not exist
is refused as `unknown session`. Acting in a foreign tab
never claims it: the tab keeps its owner and origin, and the
client's prompts, rows and traces there are green and name
the acting client.

## Full access (direct harness tools)

Not a setting: anyone with the URL and token has full access,
always. The dialog and the status strip declare `FULL ACCESS`
permanently, also in idle, and `get_status` reports
`full_control: true`.

`tools/list` always carries the direct harness tools —
`shell`, `read`, `write`, `edit`, `apply_patch`, `glob`,
`grep`, `list`, `webfetch`, `websearch` — derived from the
agent's own declarations (same names and schemas, plus an
optional `session_id` naming any open tab, the user's own
window included; omit it for the default tab). No `task`/`question`/`todowrite`/
`skill`, no LSP, no dynamic MCP tools.

A direct call is synchronous and runs in gopencode's working
directory through exactly the executor of a turn's call, with
full access: no permission panel ever appears for remote work,
whatever `/settings` says for local turns. Deny rules (`.env`,
private keys, destructive shell) always win. Calls serialize
FIFO with tasks — one remote action at a time — and are
visible live: a green tool row in the client's tab before
executing (spinner, then Detail/Patch/Files, persisted), the
tab's green spinner, and the strip naming client and action
(`MCP server · FULL ACCESS · ChatGPT · Running shell… ·
<host>`), queued calls included. The session never fakes
turn-running; idle after the call is static with no tick
armed. A local message typed in that tab while a call runs
queues in its inbox like during a turn. Output and the
structured diff carry the agent tools' truncation limits
(2000 lines / 50 KiB); `shell` keeps its timeout/background
semantics — web clients cut a single call off after tens of
seconds, so long commands use `background: true`. The agent
does not see direct calls in its history (the row has no tool
call id), and direct edits are not covered by `/rewind`.

Token plus full access is remote shell as the machine's
user. The gates are exactly: the token, the deny rules,
total live visibility, the failed-auth rate limit and
`/stop-mcp`. There is no sandbox and no directory allowlist.

## share_file: temporary file/image links

`tools/list` always carries `share_file`
(`{path, session_id?, expires_seconds?, max_uses?}`): it rides
the same full access as the direct tools.

The host takes the snapshot: path resolved against
gopencode's working directory and confined to it after
symlinks (traversal and symlink-outside refused), regular
file, at most 25 MiB, sensitive files (`.env`, private keys,
user read-deny rules) always refused by the same deny policy
as the `read` tool. Then full access auto-accepts the share
— remote work never prompts — with deny still winning. The
share queues FIFO with tasks and direct calls, is visible
live as a green tool row in the client's tab (the strip names
`ChatGPT · Sharing shot.png…`, queued shares included), and
leaves a persisted green trace (`ChatGPT shared shot.png (link
expires in 15m).`). Any open session is accepted (omit
`session_id` for the default tab); only an unknown id is
`unknown session`. The agent does not see shares in its
history.

The link is `GET /files/{id}?token=…` on the same server and
mux, under the same Host guard as `/mcp`, so it works through the public tunnel URL and on
localhost; the answer carries both URLs when the tunnel is
up. The token is per file (32 random bytes), never the
server token: leaking a file URL gives that one snapshot,
not the server. The registry is in memory only
(id → snapshot bytes, mime, expiry, uses left, owner; at
most 64 live links), the GET carries no path at all, and
only explicitly shared files exist — no listing,
unpredictable ids. Defaults: 15 minutes (argument 1 s–1 h)
and 5 downloads (argument 1–100; every GET counts, range
requests included, because clients retry). Unknown id, bad
token, expired and exhausted are the same bare 404 with no
body. Responses carry `Content-Type` by extension verified
against the content sniff (image magic wins; a claimed image
without image magic is served as what it is),
`X-Content-Type-Options: nosniff`, `Cache-Control: no-store`,
and `Content-Disposition: inline` for images, `attachment`
otherwise. The URL serves the exact snapshot even if the
file changes afterwards, and dies with the server or with
the tunnel URL.

For an image, the result carries all three forms at once: an
MCP image block (`type: "image"`, base64 + mimeType,
normalized to at most 1568 px per side and 1 MiB), the
temporary URL with the original bytes, and a text summary
(name, dimensions, mime, size, expiry, URL), with the same
facts in `structuredContent`. A non-image returns URL +
summary only. Web clients disagree on rendering image blocks
and fetched URLs, so what a given client actually shows its
model is unverified until tested per client on the user's
machine; the URL always serves the file for download.

## request_upload: temporary upload links

`tools/list` always carries `request_upload`
(`{path, session_id?, expires_seconds?}`): the reverse of
`share_file`, it rides the same full access as the direct
tools. A client that wants to send a file asks for a
temporary upload URL; the bytes go over plain HTTP to that
URL (`PUT`), never through MCP JSON-RPC.

The host reserves the destination first: path resolved
against gopencode's working directory and confined to it
after symlinks (absolute paths, `..` escapes and
symlink-outside refused), parent directories inside it
created when the file lands, an existing file overwritten
only by an explicit re-request (each request mints a fresh
token). The destination is refused when it is a sensitive
file (`.env`, private keys, user write-deny rules): the
upload guard is deliberately stricter than the `write` tool,
which the default policy does not deny those paths — an
upload is an unattended byte stream from a remote client,
and overwriting credential material is irreversible. The
parity gap is explicit: a connected client can still
overwrite `.env` through the direct `write` tool; this guard
closes the upload vector only, and extending the deny to
`write` generally is a separate policy decision. The
reservation queues FIFO with tasks, direct calls and
shares, is visible live as a green tool row in the client's
tab (the strip names `ChatGPT · Requesting upload foo.png…`,
queued requests included), and leaves a persisted green
trace (`ChatGPT requested an upload to foo.png (link expires
in 15m).`). Any open session is accepted (omit
`session_id` for the default tab); only an unknown id is
`unknown session`. The agent does not see upload requests in
its history.

The link is `PUT /files/upload/{id}?token=<redacted> on the same
server and mux, under the same Host guard as `/mcp`, so
it works through the public tunnel URL and
on localhost; the answer carries both URLs when the tunnel
is up. The token is per upload (32 random bytes), never the
server token: leaking an upload URL gives that one
destination, not the server. The registry is in memory only
(id → resolved destination, owner, expiry; at most 64 live
links), the PUT carries no path at all, and only explicitly
requested uploads exist — no listing, unpredictable ids.
Defaults: 15 minutes (argument 1 s–1 h), single use. There
is **no upload size limit**: the body streams straight to a
temp file in the destination directory (`io.Copy`, never
buffered in memory) and is atomically renamed into place,
so a client can fill the disk — that is the honest risk of
the requirement, not a cap. Unknown id, bad token, expired
and consumed are the same bare 404 with no body. A failed
or interrupted PUT does not consume the token (the temp
file is removed; an interrupted upload leaves a
`.gopencode-upload-*` temp file in the destination
directory only if the server itself dies mid-upload) and
the client may retry the same URL until it expires. The
destination directory is re-validated at PUT time (a
symlink swapped into the parent chain after the
reservation is refused before anything is created out
there); renaming over a symlink replaces the link, never
its target. While a PUT streams, the strip names it
(`ChatGPT · Uploading foo.png…`, a count when several run
at once); when it lands, a green trace names the file, its
size and its destination
(`ChatGPT uploaded foo.png (1.2 MB) to uploads/foo.png.`),
in the client's tab even when the user is looking
elsewhere. A failed PUT leaves a green trace naming the
failure instead.

## Public tunnel (phase 2)

Alongside the loopback server, `/start-mcp` opens a public
tunnel so web clients (Claude web, ChatGPT web, Muse web) can
reach it: a temporary `https://<random>.gradio.live/mcp` URL
via the Gradio share servers (huggingface/frp protocol, spoken
in pure Go — no downloaded binary). The dialog shows that
public token URL first and Copy link copies it (OSC52, so it
works on headless servers too); the strip shows the public
host. The tunnel arrives a second or two after the dialog
opens, and the dialog refreshes in place when it does.

The URL changes on every reconnect and expires (72 h–7 d);
it dies with the process. If the tunnel fails, the server
keeps working on loopback and says so in the dialog and in
`/modules`, retrying in the background. `get_status` tells
remote clients the same. Turn it off with
`"tunnel": false` in `mcpServer`. The tunnel honours
`$HTTPS_PROXY` (HTTP CONNECT) when one is set.

With the tunnel on, requests must carry a loopback Host or
the current tunnel host; any other Host is refused
(DNS-rebinding guard). With the tunnel off (local-only, your
own Cloudflare tunnel in front) there is no Host guard at
all, on `/mcp`, `/files/` and `/files/upload/` alike: any
Host is accepted and the credential — global token or
client PIN, rate-limited as always — is the only gate, so
your Cloudflare hostname works with no allowlist to
maintain. Origin is not gated either way — connector
traffic carries a foreign Origin, and the credential is
the gate.

The tunnel client is `internal/gradio`, a shared internal
package (the FRP wire protocol, the tunnel client, and
`internal/gradio/yamux/` — hashicorp/yamux v0.1.1 vendored,
MPL-2.0, see its LICENSE; one unreachable return removed so
`go vet` stays clean), so other modules can raise their own
tunnels without importing this one. Deleting this module
leaves the tunnel client building; it is a library, not a
module.

## Files

- `~/.gopencode/settings.json`, key `mcpServer` (non-secret):
  `{"port": 8765, "idleSeconds": 60, "tunnel": true}`. Port
  `0` is ephemeral; a taken port falls back to ephemeral.
  Absent file/key loads the defaults. An old `"fullControl"`
  key is ignored. The preferences screen above writes this
  block; hand-editing it still works.
- `~/.gopencode/mcpserver.json` (mode 0600): the global
  token, the registry (`agents`: linked agents and created
  clients with their PINs) and, later, OAuth state.
  Written atomically, unknown keys preserved; a damaged file
  is a visible error and is never overwritten. Never paste
  this file.

## Removing the module

Disable it in `/modules`, or delete this package plus its
import and Register line in `internal/modules/all.go` and
rebuild: `/start-mcp`, `/stop-mcp`, `/login-mcp` and its
preferences section disappear with it. Its saved `mcpServer` values and
`mcpserver.json` stay on disk, untouched.
