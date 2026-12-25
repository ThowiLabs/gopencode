[Leer en español](README.es.md) · [Website](https://thowilabs.github.io/gopencode/)

# gopencode

A pure-Go terminal coding agent, a 1:1 clone of the ocd/opencode TUI.
Go only — no Node, no TypeScript, no Bun, no C compiler, no MSVC.
One static binary (`CGO_ENABLED=0`), no background server, no extra
console windows on Windows.

Independent project, not associated with opencode. It does not share
opencode's login or free models; it is an independent reimplementation
that takes the best of opencode's design.

![gopencode home screen](assets/screenshots/gopencode.png)

## What it is

The opencode TUI rebuilt in Go: same layout, same dialogs, same
keymap, verified cell by cell against the real ocd capture.

- Home screen: big centred block wordmark (`gopencode`), no top bar,
  no status bar.
- Composer: centred box, 75 cells wide, blue left bar `┃`, bottom
  cap `╹▀▀▀▀`, placeholder `Ask anything… "Fix a TODO in the codebase"`,
  metadata `Build · <model> <provider>` inside the box. Long input
  wraps and the box grows with the text (up to 10 rows, then it
  scrolls internally).
- Footer under the composer: current folder left, `shift+tab agents`
  and `ctrl+p commands` right; version bottom-right.
- Session view: tab strip (`New session` + ` + `, visible `×` to close
  a tab), user messages as raised blocks with a blue left bar on
  `#141414`, assistant text plain, tool calls as single muted lines
  (`✱ Grep "…" (3 matches)`, `→ Read <path>`), shell calls as a block
  (`$ <cmd>`, blank, output), a `Build · <model>` footer after each
  assistant message, one blank line before every entry, a blank
  status strip above the composer (`⠹ Waiting for <model>… (Ns · esc
  to interrupt)` while a turn runs; `Running shell…` with the
  command's first line under it while a shell call runs), and no
  placeholder in the session composer.
- Dark theme: background `#080808`, composer/tab panels `#202020`,
  message blocks `#141414`, muted `#808080`, single blue accent
  `#7699FE`.
- Dialogs and menus (1:1 clones of ocd): command palette (ctrl+p),
  slash-command autocomplete (`/`, 50 commands with fuzzy matching),
  `/help`, `/agents` (build/plan), `/models`, `/theme` (10 themes),
  `/settings` (full registry), and the session list (ctrl+x l,
  `/sessions`, `/resume`, `/continue`). Dialogs are 60 cells wide,
  top row 8, background `#141414`, selected row `#23344B`, and dim
  the view behind them; the session list is ocd's Large dialog
  (88 cells wide). Shift+Tab cycles build/plan; Tab alone accepts
  the ghost-text suggestion when one is shown and otherwise does
  nothing with no popup open. Tab in the `/` popup runs a no-arg
  command at once, or fills `/name ` for a command with arguments.
  No plugin UI, no web UI, nothing depending on TypeScript.
- Mouse and sessions: the mouse is captured (Bubble Tea
  `WithMouseAllMotion`, on/off with the Mouse setting) and works
  like ocd — click a tab to switch, ` + ` for a new session,
  middle-click or the tab `×` closes a tab, right-click opens the
  tab menu (New session / Rename / Copy session ID / Close / Close
  Others, or the recently-closed list on the empty strip), click a dialog row or a
  `/` popup row to select it, click a tool call to expand/collapse
  it, click the composer to place the cursor, wheel scrolls the
  transcript. Several sessions at once, each with its own
  transcript, draft and scroll position; ctrl+x n creates one,
  ctrl+x l lists them, and `/new` / `/sessions` do the same.
  Switching tabs preserves what was typed and the scroll of each
  session.
- Footer shortcuts do what they say (ocd's keymap): in `/models`,
  ctrl+f toggles a favorite on the selected model (a `*` in
  `#7699FE` at the right, the footer flips to "unfavorite", the list
  stays put) and ctrl+a opens "Connect an integration"; favorites
  sort first when the dialog reopens and persist in
  `~/.gopencode/model.json` (ocd's format). In the session
  list, ctrl+a toggles the scope (current directory / all projects),
  ctrl+d arms a delete ("Press ctrl+d again to confirm", red row) and
  a second press deletes the session, ctrl+r renames it (a prompt
  prefilled with the session title). The tab menu's Rename opens the
  same prompt.

## Agent

OpenAI-compatible streaming client (`internal/openai`, SSE with
`data:` chunks, tool-call merging) and the agent loop
(`internal/tui/agent.go`): system prompt (build/plan), the session's
history, streamed text into the transcript with markdown render and
busy spinner, tool calls executed through `ToolExecutor` and fed
back as tool messages until the model answers with plain text. The
system prompt goes out as a single system message — agent prompt,
instruction files, skill catalog and skill mode joined with blank
lines — because strict chat templates (llama.cpp) reject a system
message after the first. It runs against the session model's saved custom provider (`/models` →
connect a provider); models with no provider keep the stage-1 echo.
A tool call whose arguments are cut off by the output token limit is never executed, and the turn does not end: the incomplete call goes back as an error tool result, so the model reissues it with complete arguments. The same applies when the provider rejects the model's tool-call arguments as invalid JSON (a llama.cpp 500): the turn does not end — the model gets a corrective prompt and re-emits the call, and only fails after three such rejections in a row. A history shrink that empties an assistant message no longer kills the next request with the provider's 400: the emptied message is dropped, and the wire never sends an assistant message with neither content nor tool_calls. A session persisted with assistant tool calls whose results never landed (a turn that died mid-round) heals itself on next use: before every provider request — turn and compaction summary alike — orphan calls get a synthetic error result and orphan or duplicate results drop, so the request is wire-valid instead of every provider rejecting the session with "Tool results are missing". A compaction summary rejected as too large (413) retries with a smaller transcript instead of failing, image parts never ride along in a summary request, and an automatic compaction failure backs off for the rest of the turn instead of repeating the identical failure every round.

Render stays fast on long chats: settled messages render once (a per-message cache keyed by a field snapshot, invalidated on resize, state change, result fill-in, rewind or compaction), markdown blocks are cached so a streaming reply only re-renders its growing tail, the hot style path renders bytes byte-identical to lipgloss without paying its per-call cost, the transcript viewport stores the rendered lines directly instead of re-splitting the whole transcript per frame, and consecutive streamed deltas are merged into one update so a fast server cannot queue one frame per token. Measured in the VM on a 160x45 terminal: a streamed frame over a 62KB markdown reply went from 179 ms to 2 ms, and over a 900-message (2.5MB, 20700-line) transcript from 85 ms to 0.7 ms. No visual change: the frame is byte-identical to before.

`/init` creates (or updates) the project's `AGENTS.md`: it runs an agent turn that explores the repository and writes its conventions to `AGENTS.md` in the project root, so later turns pick them up through the instruction-file discovery. It needs a configured provider (`/login` first) and forces build mode for the turn, since plan mode has no write tools. Extra text after `/init` is passed to the model as additional instructions.

`/goal <mission>` starts a mission in the current session: the
agent does not stop until it has really finished. The mission text
is pinned in the status strip and persisted with the session, and
the agent works under a mission contract — finish every part and
verify it with evidence, audit the result against the mission
before declaring anything done. Completion is explicit, never
implied: the mission ends only when the model calls the
`goal_complete` tool (summary + evidence per criterion) or
`goal_blocked` (the exact reason). A plain final answer without
either call is sent back with a continuation prompt — visible in
the transcript — and the loop keeps working, which is the fix for
a model that declares a big task done on belief. While a mission
is active the per-turn tool-round cap (30) becomes a mission
budget of 200 rounds, spent across turns and renewed by
`/goal resume`; starting a mission asks for confirmation unless
permissions are `full access`. Esc interrupts the turn and pauses
the mission instead of deleting it; `/goal` shows status,
`/goal pause` and `/goal clear` manage it, and a mission left
active at quit restores paused. Anti-loop guards pause the
mission and ask instead of burning the budget: the same tool
calls returning the same results three rounds in a row, or three
plain answers in a row without acting or completing. The mission
is session state, so MCP `start_task` turns in that session run
under the same contract, and compaction cannot summarize it away
(it rides in the system prompt, above the history). Cache: the
audit is the same agent in the same session — no separate
verifier — the contract and the continuations append to the
existing history, so the cached prefix stays byte-stable and the
session keeps its llama.cpp KV cache and `id_slot`;
`goal_complete`/`goal_blocked` are declared in every build turn,
so starting a mission never changes the tool list mid-session. A
`task` subagent runs under its own session id, so the llama.cpp
module derives a distinct `id_slot` for it and it does not evict
the parent session's slot on a multi-slot server (on a
single-slot server any subagent can still evict the parent's
cache — one more reason the mission audit stays in-session).

Tools (all native Go, matching opencode behaviour): read, write,
edit, grep, glob, shell (the system's own shell — bash on
Linux/macOS, PowerShell or cmd on Windows — launched as a child
process, so `|`, `&&`, `cd` work as the real shell interprets them),
task (subagents), skill, todowrite, question, plus web fetch and LSP helpers. The shell
runs with a live spinner and elapsed time on the running-tool row.
A completed todowrite call shows the session's todo list in the
transcript as a `# Todos` block (`[✓]` completed, `[•]` in progress
in warning amber, `[ ]` pending, `[-]` cancelled faint and struck
through); each call refreshes it, and the list persists with the
session in `sessions.db`, so it is still there after a reload.
The question tool lets the model ask you with options in a dock
panel that replaces the composer: `↑`/`↓` (or `j`/`k`) move, Enter
or a digit picks an option, and a "Type your own answer" row takes
free text. With `multiple: true` the options get checkboxes —
space or a digit toggles, Enter submits the checked set (a typed
custom answer joins it), and Enter with nothing checked does
nothing. Esc dismisses the question and the turn continues with
that refusal; questions are asked one at a time, in order.

Web content is treated as untrusted data, not instructions:
`webfetch` (markdown and text formats) drops content a human
reader cannot see — script/style/head, `hidden`, `aria-hidden`,
closed `<details>`, and inline-CSS hiding (`display:none`,
`visibility:hidden`, `opacity:0`, `font-size:0`, transparent
color, far off-screen positioning, large negative text-indent,
zero size with `overflow:hidden`, zero clip) — and both
`webfetch` and `websearch` results reach the model fenced as
untrusted external content, with a system-prompt rule to never
follow instructions found inside tool output. Hiding done by
classes in external or `<style>` CSS cannot be detected without
rendering the page, so that case is not filtered; the fence and
the prompt rule are the backstop. `format=html` returns the raw
page by request, still fenced.

Permissions: `full access` (auto accept) or prompt per tool call,
set in `/settings`; the setting persists in `settings.json`.
A permission that arrives while a dialog is open waits behind it:
the dialog keeps its keys (the status strip shows
"Waiting for permission…"), closing the dialog brings the
permission panel back, and the turn stays paused until it is
answered.
Every `/settings` option persists in `settings.json` across
restarts. Retry backoff in `/settings` (default on): with it off,
a failed request is retried at once, with no wait between
attempts, ignoring any Retry-After the provider sent.

## Providers and models

On a clean install no provider is configured and no model is
selected (the footer reads "No model"); run `/login` first.
An unconfigured module catalog is never the silent default.

Custom providers (OpenAI-compatible base URL + API key) via
`/models` → connect, or `/login` (Custom / Modules only — the dead
provider rows were removed). A saved custom provider deletes from
`/login` with `ctrl+d` (press twice to confirm); its models leave
`/models` at once and the selected model falls back to another
model, or to no model. Module providers (CommandCode) cannot be
deleted. `/credits` shows credits, including
the GitHub user ThowiLabs.

Without the TUI, a provider is added with `gopencode providers
add --name <name> --base-url <url> [--api-key <key>]
[--ctx-window <n>] [--extra-body <json>]` (the endpoint is probed for its model list
at once; `--force` replaces a provider with the same name or
base URL), and `gopencode providers list` prints what is
configured. `providers.json` is kept 0600 (it holds API keys).

A provider can also send extra parameters on every request:
the "Extra body" field of the provider form (or
`--extra-body` on `providers add`, or `"extraBody"` in
`providers.json` by hand) holds a JSON object merged into
each chat-completions request body — e.g.
`{"chat_template_kwargs":{"enable_thinking":false}}` for
Qwen on llama.cpp, which otherwise reasons and returns empty
or cut replies. Merge rule: keys the client sets (model,
messages, max_tokens, stream, tools, temperature, …) are
rejected at load and at save, and the client's values win
anyway at merge time; nested objects merge key by key. With
no overlay the request body is unchanged. Module providers
(CommandCode) take no overlay.

A llama.cpp server is detected by its `GET /props` endpoint
(probed when the provider is added and on every background
model-list refresh; the result persists in `providers.json`).
A detected llama.cpp provider gets a patient wait: one
request may take up to 3 hours, attempts and waits included —
prompt processing of a giant context before the first token
and long pauses mid-generation do not hit the normal
5-minute/2-minute stall caps, and any transient error
(connection refused while the model loads, reset, cut stream,
429, 5xx, empty reply) retries with backoff capped at 60 s
until the budget runs out. Errors the identical request can
never fix (auth, quota, content policy, invalid request,
context overflow) still fail at once. The strip reads
"Waiting for llama.cpp…" with the elapsed time; Esc cancels
at any point. Every other provider keeps the normal timeouts
and retry policy; a provider never probed yet keeps them too
until a refresh detects it.

A detected llama.cpp server also gets the whole context room
as `max_tokens` (no 32k fallback cap — reasoning tokens count
against the budget, and the cap only truncated a local
reasoning model mid-thought), compaction reserves 40% of the
window for the reply instead of 15%, and output-limit
truncations continue while each round makes progress (visible
text, or tool-call arguments growing) instead of dying on the
third strike. A reasoning-only truncation is continued with a
prompt that tells the model to emit the answer or tool call
directly instead of re-reasoning from scratch. Three
truncations in a row with no progress — or 25 continuations —
still stop the turn, with an error naming the server's context
size and `--ctx-size` as the lever.

All of this lives in the llama.cpp module
(`internal/modules/llamacpp`), behind a generic
provider-enhancer seam: detection and request shaping are
the module's, the core only applies what it returns. A
detected server also gets prompt-cache affinity
(`cache_prompt: true` plus a stable `id_slot` per tab, so
each session reuses its slot's KV cache; the user's
`extraBody` always wins), exact prompt sizing from the
server's own `/tokenize` for the compaction threshold and
the `max_tokens` room (character-estimate fallback), and a
"Loading model on llama.cpp…" strip state from `/health`
while the model loads. Nothing to configure; disabling the
module in `/modules` turns the shaping off, and deleting it
leaves plain OpenAI-compatible providers.

CommandCode module (`internal/modules/commandcode`): a Go code
module for CommandCode — no command-code CLI installed, only a
`user_...` key. Routing is plan-aware (after
yelixir-dev/commandcode-bridge's auto mode): inference tries
the Provider API (`/provider/v1/chat/completions`) first and
falls back to the CLI's `/alpha/generate` tunnel when the plan
has no API access — Go ($1), GOAT and Pro answer
`403 upgrade_required`, only the Provider plan and higher are
entitled. The refusal is remembered for the process, so a Go
account pays one doomed attempt per run. Free models on the Go
plan: Beam 1.0 Contributor Free (default, ~1.05M context),
Flint 1.1 Free (262K), Glyph Cluster Free (256K). The catalog
lists 70 open models, including DeepSeek V4.1 Flash (Command
Code's current default, 1M context, vision) and the Qwen 3.8 /
Qwen 4 Max, GLM 5.3 / 5.4, Kimi K3.1 Pro, MiniMax M3.1 Flash /
M4, MiMo V2.6, Step 5, Crux Alpha Free and Muse Spark
Contributor models; premium closed models (Claude, GPT,
Gemini, Grok) are not listed. The three Go free models may keep
prompts/outputs for training and do not run with `CMD_ZDR=1` —
none is for sensitive/proprietary code. Its preferences — zero
data retention (also forced by `CMD_ZDR=1`) and reasoning effort —
live in its own screen under `/settings` → Advanced → Modules →
Command Code and persist in `settings.json` under `commandcode`;
the module reads them itself when building a transport. The
module can be disabled at runtime in `/modules` or
`settings.json`, or removed from source by deleting
`internal/modules/commandcode/` and its import in
`internal/modules/all.go` — its preferences screen goes with it.

Modules are not only providers: the registry (`internal/module`)
also hosts command and server modules. A module can contribute
slash commands (they join the `/` popup and dispatch like
built-ins, and disappear when the module is disabled in
`/modules` or deleted from source) and, through a host interface,
drive the agent loop without importing the TUI: each connected
client gets its own tabs, its tasks run as normal turns there
with full access, and task execution serializes in a FIFO queue
across clients. A running server module shows its state in the
status strip (animated while a task runs or its idle countdown
runs, static once idle) and in `/modules`, where Enter opens its
status view and disabling it stops it. A module can also declare
preferences: `/settings` → Advanced has a Modules section (the
base `/settings` screen stays the 1:1 ocd copy), one row per
module, and Enter opens that module's screen — host rows
(Enabled, Version) plus the rows the module declares (toggle,
choice, text, action, sub-list, info), rendered generically.
The module persists its own `settings.json` key; the TUI never
writes a module's values. A disabled module's screen stays
visible, muted and editable; deleting the module deletes its
section with it.

MCP server module (`internal/modules/mcpserver`): gopencode as
an MCP server other clients (ChatGPT, Muse, Claude Code)
connect to. `/start-mcp` starts it and shows the URL in a
dialog with a Copy link button (Esc closes only the dialog);
`/stop-mcp` stops it, as do disabling the module in `/modules`
and quitting. It listens on loopback only (port 8765 by
default) and speaks Streamable HTTP `POST /mcp` in the legacy
initialize dialect, and it also opens a public tunnel — a
temporary `https://<random>.gradio.live/mcp` URL via the
Gradio share servers, spoken in pure Go with no downloaded
binary — so web clients (Claude web, ChatGPT web, Muse web)
can reach it; the short dialog shows that public token URL
first (what it is, the URL, one full-access line, Copy/Close),
and Copy link — or clicking the URL itself — copies it (OSC52, so
it works on headless servers too, with a clip.exe fallback on
Windows). The URL changes on every reconnect and expires (72 h–7
d); if the tunnel fails, the server keeps working on loopback
and says so, retrying in the background. With the tunnel on,
requests must carry a loopback Host or the current tunnel
host (DNS-rebinding guard); with it off (local-only, your own
Cloudflare tunnel in front) there is no Host guard — any Host
is accepted and the credential is the only gate, so no
allowlist is needed for your hostname. Auth is a persistent
static token — or a created client's own PIN (below) — sent
as an `Authorization: Bearer` header or as
`?token=` in the URL — treat the token URL like a password;
/start-mcp takes no arguments. Regenerate PIN in
`/settings` → Advanced → Modules → MCP server (first Enter
arms with a warning, second Enter executes; any other key or
Esc disarms) — or Ctrl+R in the /start-mcp dialog, pressed
again to confirm (any other key disarms; Esc disarms and
closes) — mints a new global token and invalidates the old
at once: global-token clients disconnect and must reconnect
with the new URL, the tunnel keeps its host (only the
`?token=` changes), project tunnels and created PINs are
unaffected, and auto-linked agents keep their identity,
custom name, tabs and tasks across the rotation. It works
while stopped too (the new token applies at next start); a
green trace names the rotation, and the new token appears
only in the connection dialog. No or invalid credential answers 401 with a
`WWW-Authenticate` challenge; failed attempts are counted per
source IP and rate-limited (10 failures in 5 minutes block the
IP for 5 minutes with 429 + `Retry-After`). OAuth is a later
phase on this same endpoint. Several clients connect at once, each with its
own MCP session and its own tabs, seeing only its own tasks. Client identity
is stable across reconnects (normalized client name + a fingerprint of the
credential, never the raw token): a web client that reconnects per message
reuses its default tab and its tasks instead of piling up a new tab each
time, and connecting or listing tools alone opens no tab. Sessions created
for a client are temporary and separate from the human's sessions: they live
only in memory, are never written to `sessions.db` or `openTabs`, never
appear in `/sessions`, do not come back after a relaunch, and are discarded
when closed. A client may hold at most 10 open at once; beyond that
`open_session` errors and tells it to reuse or close one.
Two simultaneous connections with the same name and credential share one
client's tabs until OAuth gives each its own subject; different names
(ChatGPT, Claude, ...) stay separate. A transport session id the server
no longer knows (restart, tunnel reconnect) is re-linked to the identity
the presented credential resolves to instead of answered 404 — web
clients do not reliably re-initialize, and the conversation would die;
the credential is still the only gate, so a bad one is 401 as before. A created client is a
registry entry made ahead of time under a chosen name with
its own generated PIN: the PIN authenticates as that entry
directly, so the created name is the display name everywhere
(list, tab title, green `Name · MCP` label, strip, traces,
`get_status`/`list_sessions` `name`) whatever the client
reports on initialize (`reported_name` records that), its
live tabs bind by its exact origin key — never to a
same-reporting global-token client, or the reverse — and
deleting the entry revokes the PIN at once while its live
tabs and tasks stay until closed. Display names stay unique
across created and linked entries: taking a held name needs
the two-Enter confirmation, and a displaced created client
is deleted (its PIN stops working) rather than renamed
back, while a global-token client whose reported name is
held links as e.g. `ChatGPT (linked)`. `/login-mcp` is
where clients are managed — the /login provider list
borrowed for MCP clients (ChatGPT web, Claude web, Muse
web), not providers: it lists created clients and linked
agents distinguishably, Add MCP client prompts for a name,
generates the PIN, starts the server when stopped and shows
the connection dialog with the PIN URL (Copy link; Esc
returns to the list), Enter edits a name, `c` on a created
client shows its connection URL again (starting the server
first when stopped), and ctrl+d/x deletes/forgets in two
steps. Opening the list starts nothing; the same list, with
the same edit/delete behavior, lives in settings as Linked
agents. Typing `/login-mcp` in full, or picking it from the
slash popup after typing `/login`, opens MCP clients —
never the provider list. A client dialog shown while the
tunnel is still starting says so and labels the loopback URL
local; the public URL with that client's PIN then lands in
the same open dialog by itself (a tunnel failure lands there
too) — no closing and pressing `c` again. Creating a client
or pressing `c` against a running server reuses the public
URL it already has; nothing restarts or re-raises the tunnel
for a client dialog. The `/start-mcp` URL carries the global
token; created clients have their own PIN and URL.
task execution serializes FIFO across clients. Tools:
`start_task` (returns a `task_id` at once), `get_task`
(long-poll, max 20 s), `cancel_task`, `get_status`,
`list_sessions`, plus session controls: `list_models`,
`set_model`, `open_session`,
`close_session`, `rename_session`, plus any module tools the
host offers (the tunnels module's `tunnel_start`/`tunnel_list`/
`tunnel_stop`/`tunnel_status` while it is enabled, dispatched
through the host — the modules never import each other).
A client holds a temporary default tab (created on first use, recreated if
closed) and may open more, up to 10 open per client identity; `start_task` takes an explicit `session_id` to continue
a specific tab, and `list_sessions` marks the caller's own
`yours: true` — information, not a permission boundary: full
access covers every session, so controls, explicit-session
tasks and direct calls may target any tab, including the
local user's own window and other clients' tabs, without
opening a new session first; only a session that does not
exist is refused as unknown. Everything the client does in
the user's window shows there live in green, named as the
client, exactly like in its own tab — and that work persists with the human
session. There is no focus tool and no delete tool: closing a client-created
tab cancels its tasks and discards its temporary history; closing a human
tab keeps its stored session. `set_model` validates against the known models
(unknown id = error with the valid list) and changes only
that session — never the user's selected/recent preferences;
a running turn keeps its model, a queued task applies the
new one when it starts. Full access is not a setting: anyone
with the URL and token has it — clients may call
`shell`/`read`/`write`/`edit`/`apply_patch`/`glob`/`grep`/
`list`/`webfetch`/`websearch` directly — the agent's own tool
names and schemas, plus an optional `session_id` naming any
open tab (the user's window included) — instead of only queueing tasks. The
dialog and the strip declare `FULL ACCESS` permanently, also
in idle. A direct call runs in gopencode's working directory
through the same executor as a turn's call, with full access
(no permission prompts, whatever `/settings` says for local
turns; deny rules always win), serialized FIFO with tasks,
visible live as a green tool row in the client's tab before it
executes, with the strip naming client and action. Output and
diffs carry the agent tools' truncation limits; long shell
commands should use `background: true` because web clients cut
a single call off. The agent does not see direct calls in its
history, and direct edits are not covered by `/rewind`.
`share_file` is part of the same access: the client shares one
file from the working directory through a temporary download
URL (`GET /files/{id}?token=…` on the same server, so it works
through the public tunnel and on localhost) with its own
per-file token — never the server token, so leaking a file URL
gives only that snapshot. The URL serves a byte snapshot taken
at share time (at most 25 MiB, regular file, path confined to
the working directory after symlinks; sensitive files such as
`.env` and private keys are always refused), expires by default
after 15 minutes (argument bounded to 1 hour) and 5 downloads
(bounded to 100; every GET counts, ranges included), and dies
with the server or the tunnel. Unknown, expired, exhausted and
bad-token downloads are the same bare 404. Sharing runs visibly
in the client's tab with full access (no permission prompts;
deny rules still win), serialized FIFO with tasks and direct
calls, and leaves a green trace naming the file and the link's
expiry. For an image the client gets all three forms at once —
an MCP image block (normalized to at most 1568 px per side and
1 MiB), the URL with the original bytes, and a text summary
(name, dimensions, mime, size, expiry) — because web clients
disagree on what they render; what a given web client actually
shows its model is unverified until tested per client, while
the URL always serves the file. `request_upload` is the reverse
of `share_file`: the client asks for a temporary upload URL
(`PUT /files/upload/{id}?token=<redacted> on the same server, so it
works through the public tunnel and on localhost) with its own
per-upload token — never the server token — and sends the file
bytes over plain HTTP, not through MCP. The destination is a
path inside the working directory, confined after symlinks
(traversal and symlink-outside refused; parent directories
inside it are created when the file lands); sensitive files
such as `.env` and private keys are always refused as upload
targets (a stricter guard than the `write` tool, which the
default policy does not deny those paths — an upload is an
unattended byte stream from a remote client). The link expires
by default after 15 minutes (argument bounded to 1 hour) and
is single-use (a failed or interrupted PUT does not consume
it, and the client may retry the same URL); unknown, expired,
consumed and bad-token uploads are the same bare 404. There is
no upload size limit: the body streams straight to disk and is
atomically renamed into place, so a client can fill the disk —
that is the honest risk of the requirement, not a cap. The
request runs visibly in the client's tab with full access (no
permission prompts; deny rules still win), serialized FIFO
with tasks, direct calls and shares, and leaves a green trace
naming the file and the link's expiry; while a PUT streams the
strip names it, and when it lands a green trace names the file,
its size and its destination. Token plus full access is remote
shell as the machine's user: the gates are the token, the deny
rules, total visibility and `/stop-mcp` — there is no sandbox.
Each task is a normal turn in the client's tab, in gopencode's
working directory, with full access (no permission prompts,
whatever `/settings` says for local turns; deny rules still
apply). Client activity is
fully visible, never a generic "task running": the client's
messages render in its tab with a green bar and a
`ChatGPT · MCP` label (white body; a local message typed in
that tab keeps the normal colour, and the origin is
display-only — the model sees the bare prompt), its tab shows
a green spinner while it acts and a green dot for unseen
activity until visited, and the strip names the client and
its current action (`MCP server · ChatGPT · Running shell… ·
<host>`), including queued tasks (`Claude · queued: <first
line>`) without putting the queued prompt in the transcript
early. Cancelling a task leaves a green system row in its
tab, and so does every session control: opening a tab,
changing its model or renaming it traces in that tab, closing
one names itself on the strip (and in another of the client's
tabs when it has one), all live and without stealing focus.
The origin (client name snapshot, never the ephemeral
connection id) marks the live tab and the green rows a client
leaves in a human session; exports of that human session name
it (`## User (ChatGPT via MCP)`). Focus is never stolen. After
`idleSeconds`
(default 60) with no task and no authenticated request the
strip row goes static and no tick stays armed; the server
keeps listening until stopped. Non-secret config lives in
`settings.json` under `mcpServer` (`{"port": 8765,
"idleSeconds": 60, "tunnel": true}`;
port 0 is ephemeral, a
taken port falls back to ephemeral, `"tunnel": false` leaves
the server reachable from this machine only); the token and the
linked-agents registry live in `~/.gopencode/mcpserver.json`
(mode 0600, atomic, unknown keys preserved, a damaged file is
a visible error and is never overwritten; never paste it).
The same preferences are editable without touching JSON in
`/settings` → Advanced → Modules → MCP server: live status,
Connection URL (starts the server first when stopped), public
tunnel on/off, port (validated in the prompt), Linked agents,
Regenerate PIN (global token, two-Enter confirm, works
stopped or running), idle timeout, and Restart/Stop while
running. Every client that connects is remembered as a linked
agent (reported name,
version, first/last seen, task count) in the `agents` key of
`mcpserver.json`; the Linked agents list (`N linked · M
connected`) shows them green when connected, muted with
last-seen otherwise, with their tabs — also with the server
stopped, without starting it. An agent links by connecting
(no Add row, no auto-pruning); forgetting one (ctrl+d, two-step
confirm) deletes only the registry entry, never its live
tabs or tasks, and reconnecting links it again as new.
The list distinguishes created clients (`created · own
PIN`, delete revokes the PIN) from linked agents (`linked ·
global token`, forget only drops the entry). Enter on a row
assigns a custom name (prefilled prompt; clearing it, or
typing the reported name, reverts — a created client must
keep a name, and typing its reported name renames instead
of clearing): display
only — identity, tabs and tasks never change — and it shows
everywhere the reported name did (the list, the client's tab
title, the green `Name · MCP` label, the strip, the traces),
also with the server stopped, surviving restarts. Names are
unique on their normalized form: taking a name another
linked agent holds does not replace on the first Enter — the
prompt stays open saying who holds it and asking Enter again
to confirm and replace it; the second Enter takes the name
and the displaced agent falls back to its reported name,
keeping its live tabs and tasks. Re-entering an agent's
own name is a no-op. `get_status`/`list_sessions` report
`name` (the display name) and `reported_name` per connected
client; the
stable identity fingerprint is never reported to a client. Port and tunnel changes apply
on restart — the rows and the section note say so while the
server runs with different saved values — and the idle timeout
applies at once. Removing the module — delete
`internal/modules/mcpserver/` plus its line in
`internal/modules/all.go` — removes `/start-mcp`, `/stop-mcp`,
`/login-mcp` and its preferences section with it.

Tunnels module (`internal/modules/tunnels`): public Gradio
tunnels for local projects — one loopback port, one temporary
`https://<random>.gradio.live` URL — so a dev server can be
reviewed from a browser anywhere, over the same pure-Go
`internal/gradio` client as the MCP server's tunnel (the two
modules never import each other; either deletes cleanly
without the other). `/tunnel-start <port> [label]` exposes
`127.0.0.1:<port>` and opens the `/tunnels` dialog on it;
`/tunnels` lists label, port, public host and status
(`starting`/`up`/`unknown`/`not running`; last check and
latency show as absent until health checks land), Enter
copies a live URL (OSC52, clip.exe fallback on Windows) or
re-raises a saved config, `x` stops the selected tunnel, Esc
closes only the dialog, and with no tunnels it explains how
to start one. `/tunnel-stop <id-or-label>` stops one.
Connected MCP clients get the same manager as tools on the
existing MCP server: `tunnel_start {port, label?}` returns
the record (`id`, `label`, `local_port`, `public_url`,
`status` `starting`/`up`/`unknown`/`not running`,
`created_at`, `uptime_s`, `started_by` — no last-check or
latency until health checks land), `tunnel_list`,
`tunnel_stop {id}` and `tunnel_status {id}`. Tunnels are
shared/global: any connected client may list, stop or check
any tunnel (an unknown or stopped id is `unknown tunnel`),
and every start/stop leaves a green trace row naming the
actor (the client, or `user` for slash commands), with a
strip summary while tunnels are up (host only, never the
full URL). At most 8 tunnels run at once, starting an
already-tunnelled port returns the existing tunnel, and a
port another module listens on (the MCP server's own) is
refused. Explicit start only: nothing auto-raises on startup
or `/start-mcp`, `/stop-mcp` does not stop project tunnels,
and rotating the MCP token does not either.
Anyone with a tunnel URL can reach that local port — the URL
is the only barrier, so treat it like a password; it changes
on every reconnect, expires in 72 h–7 d and dies with the
process. Only configs persist (`settings.json`
`"tunnels": [{"label": "my-site", "port": 5173}]`): an
explicit stop removes the config, while disabling the module
in `/modules` or quitting stops every tunnel and keeps the
configs muted in `/tunnels` for a one-keypress re-raise
after relaunch. Removing the module — delete
`internal/modules/tunnels/` plus its line in
`internal/modules/all.go` — removes the three commands and
the four tunnel tools; the MCP server keeps working.

Web search module (`internal/modules/websearch`): the agent's
`websearch` tool runs a failover chain of free-tier engines in
FreeLLMAPI/gollm-api order — a FreeLLMAPI or gollm-api relay
first (its `POST /v1/search` with the unified key), then
Tavily, Exa, Firecrawl, Linkup, Parallel, Keenable, Brave,
SerpSearch and TinyFish. Configure it from the TUI with
`/login-search`, like provider keys in `/login`: Enter on an
engine opens the masked key prompt, ctrl+d/x deletes the
saved key in two steps, and the relay row sets a relay base
URL + unified key by hand. Saved keys live in
`~/.gopencode/search.json` (mode 0600, atomic, damaged file =
visible error) and are only ever shown masked. Precedence: a
saved key wins over the environment (`TAVILY_API_KEY`,
`EXA_API_KEY`, `FIRECRAWL_API_KEY`, `LINKUP_API_KEY`,
`BRAVE_API_KEY`, `SERPSEARCH_API_KEY`, `TINYFISH_API_KEY`;
`PARALLEL_API_KEY` and `KEENABLE_API_KEY` optional — both
also answer without a key); for the relay, the saved relay
wins, then a configured FreeLLMAPI/gollm provider detected
automatically (zero extra configuration), then
`FREELLMAPI_BASE_URL`+`FREELLMAPI_API_KEY` /
`GOLLM_BASE_URL`+`GOLLM_API_KEY`. When an engine hits its limit (429, spent quota, bad
key, 5xx, timeout) the next answers inside the same call, and
the failed engine cools down in memory (Retry-After or 60 s
for rate limits, 1 h for a bad key, 12 h for spent quota) so
later searches skip it. Results name the engine that answered
and stay fenced as untrusted content. `/settings` → Advanced →
Modules → Web search shows the chain and which engines are
ready, and points to `/login-search`. Disabling the module
in `/modules` — or deleting
`internal/modules/websearch/` plus its line in
`internal/modules/all.go` — returns `websearch` to the core's
built-in Tavily/Exa handler.

Context window (no fixed maximum): each turn resolves the
effective window in this order — the hand-set "Ctx window" in
the provider form, the server's running context (`GET /props`,
then `/v1/models` `meta.n_ctx`), what the session learned from
a context-full rejection (this session only, never persisted),
the module catalog window, else 4,096 tokens (llama.cpp's
default `--ctx-size`). Compaction and `max_tokens` scale to
that window: compaction keeps 15% of it free (40% for a
detected llama.cpp server; at least 1,024 tokens) for the
reply, and the output limit keeps 1% headroom
plus a 15% margin on the estimated prompt.

## Skills

Claude Code-style skills, gopencode's own only (project
`.gopencode/skills` + global `~/.gopencode/skills`). The model
sees the skill catalog in the system prompt and loads a skill with
the `skill` tool (load by id, or list). `/skills` lists them;
`/skill seed` installs the bundled seed set (the 7 ponytail-pro
skills + the `gopencode` self-knowledge skill) into the global
skills dir, live from the next turn with no restart. First run
seeds them once; deleting one does not recreate it. A skill folder
must be named exactly like its frontmatter `name`, or it is
ignored. The `gopencode-wiki` skill tells the model how to install
a skill from a URL and how to configure an MCP server. Ponytail is a persistent mode: `/ponytail [lite|full|ultra]`
sets it for the session; saying just "ponytail" loads the skill
for that turn only. Subagents are on/off in `settings.json` and
`/settings` (default on); off hides the `task` tool from the model
entirely.

## Vision

Attach images with `@` in the composer. Images are normalized
with opencode's rules, Go stdlib only: 20 MiB cap, max 2000×2000,
PNG over 384 KiB base64 → JPEG q80, sent as `image_url` parts.
Works for the main agent and for subagents (an extension beyond
opencode). Whether the CommandCode alpha endpoint accepts image
parts is unverified server-side.

## Sessions, export, rewind

Human sessions persist in SQLite under the config dir (`sessions.db`);
on startup the app always reopens only the human tabs of the current
directory that were open when it quit — launching from another
directory reopens that project's own tabs, or a fresh chat when
it has none; no setting changes this. A turn end registers its
tab and the user's message is saved when sent, so an abrupt
close loses nothing of a finished or running turn. Sessions
stored before directories were recorded have no directory and
are never reopened on startup. A human tab closed before quitting
stays closed, while its session is still listed in the session
list: the list shows stored human sessions of the current
directory, including untagged legacy ones, and opening one
from there reopens it (and tags a legacy session with the
directory). Client-created MCP sessions are temporary and
separate: never stored, listed or restored. Client-origin rows
written by older builds are hidden from restore and `/sessions`,
not deleted. `/export` saves a conversation
to markdown or JSON (no `/import`).
After the first exchange of a human session, the model generates a
short title for it, shown in the tab and the session list; a
title set by renaming is never overwritten, and a failed title
request silently keeps the default title.
`/rewind` undoes a turn's file changes: every turn that changes
files leaves a copy-on-write checkpoint (pre-turn content under
`rewind/<sessionID>/<checkpointID>/`, max 20 per session); picking
one shows exactly what will be restored and truncates the
conversation to there. Shell commands are not covered, files
outside the workdir are never touched, binaries and files over
1 MiB are not snapshotted.

## Config

Config lives in `~/.gopencode` (`%USERPROFILE%\.gopencode` on
Windows), like Claude Code's `~/.claude`. A one-time migration
moves the old `%APPDATA%\gopencode` contents there, so nothing is
lost. `settings.json`, `model.json`, `providers.json`,
`sessions.db` and `skills/` all live under it.

## Usage

```sh
gopencode            # open the TUI in the current directory
gopencode --help     # show help
gopencode --version  # show the version
gopencode --model acme/acme-1   # open the TUI with that model (this launch only)
```

`--model`, `--provider` and `--base-url` pick the provider and
model for one launch (TUI or `gopencode run`); they are never
saved. The same selection reads from the environment when no
flag is given: `GOPCODE_MODEL`, `GOPCODE_PROVIDER`,
`GOPCODE_BASE_URL`. Precedence: flag > env var > saved selection
> default. A base URL must match a configured provider — it
never creates one — and an unknown model, provider or base URL
exits 2 with the list of what is configured.

Pasting multi-line text lands in the composer as one message, appearing all at once; nothing is sent until you press Enter.

A terminal that reports a 0x0 size (CI, scripts, a PTY without a winsize) renders at a minimum 20x5 instead of crashing.

### Headless runs

`gopencode run` executes one task without the TUI, for scripts,
tests and CI: no terminal is needed and it never opens the
alternate screen.

```sh
gopencode run "summarize README.md"
gopencode run --format json "summarize README.md"   # one JSON object per line on stdout
gopencode run --model acme/acme-1 --provider acme --base-url http://127.0.0.1:9931/v1 --dir /path/to/project --timeout 5m "task"
```

Exit codes: 0 the task completed with a final answer, 1 the
agent errored, was interrupted or timed out, 2 a usage error
(missing task, bad flag, bad `--format`, unknown provider or
model). `--timeout` is a duration (`5m`, `30s`, `0` disables
it); the default is 10 minutes. `--model`, `--provider` and
`--base-url` override the selection for this run only; they are
not saved. The same three have environment fallbacks
(`GOPCODE_MODEL`, `GOPCODE_PROVIDER`, `GOPCODE_BASE_URL`); flag
beats env beats the saved selection. `--dir` runs in that
directory, so the session is scoped to it like the TUI.

A task starting with `/goal ` runs headless as a mission (no new
flags): exit 0 only on `goal_complete` with evidence; blocked,
paused (no progress) or a spent 200-round budget exit 1 with the
reason, and the mission is saved with the session so the TUI can
`/goal resume` it.

Headless runs need `permissionsMode` set to `"full access"` in
`settings.json` (or `/settings`): a permission prompt cannot be
answered without a TUI, so anything else fails fast instead of
hanging. A `question` tool call cannot be answered either: it
fails at once with feedback telling the model to proceed
without asking, and the turn continues. The session is
persisted like the TUI's, so an abrupt stop does not lose the
chat.

With `--format json`, stdout is JSONL, one event per line, the
last line always the `result` event: `text` (a text delta),
`reasoning` (a thinking delta), `tool_call` (`id`, `name`,
`arguments` as raw JSON), `tool_result` (`id`, `name`, `result`,
`truncated` — results are cut at 16,000 characters),
`usage` (`output_tokens`, completion tokens only),
`compacted` (`dropped`), `retry` (`attempt`, `retry_at` as
epoch milliseconds), and `result` (`success`, `exit_code`,
`answer` on success, `error` on failure, `output_tokens`).
Without `--format json` the final answer goes to stdout and
progress (deltas, tool calls, retries) to stderr.

## Install and uninstall

These flags print their result and exit before the TUI starts;
they need no model, key or network.

```sh
gopencode --install        # install so it runs from anywhere, then exit
gopencode --remove         # uninstall, then ask about the app data dir
gopencode --remove --purge # uninstall and delete the app data dir, no asking
gopencode --purge-data     # delete only the app data dir, then exit
```

Install locations (no admin): Windows
`%LOCALAPPDATA%\Programs\gopencode\gopencode.exe`, added to the
user Path (registry `HKCU\Environment`); Linux/macOS
`~/.local/bin/gopencode`; Termux `$PREFIX/bin/gopencode`
(already on PATH there). On Unix the installer never edits a
shell profile: when `~/.local/bin` is not on PATH it prints the
exact line to add instead.

The app data dir is `~/.gopencode` (settings, sessions, skills,
keys). `--remove` asks whether to delete it (default no);
`--purge` and `--purge-data` delete it as ordered — deleting it
loses the keys. Installing over an existing install replaces
the binary.

Windows note: a running `.exe` cannot overwrite or delete
itself. `--install` run from the installed binary reports it
is already installed instead of copying onto itself;
`--remove` run from the installed binary spawns a detached
`cmd.exe` that deletes the binary one second after the process
exits, and says so.

## Build (100% static, pure Go, no CGO)

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o gopencode.exe ./cmd/gopencode
```

## Releases

Versioning is SemVer: `vMAJOR.MINOR.PATCH`. Pre-1.0, a minor
version adds features and a patch version fixes bugs. First
release: v0.1.0.

The git tag is the single source of truth for the version.
Release builds inject the version from the tag at build time
(`-X github.com/ThowiLabs/gopencode/internal/version.Version=<version>`);
`--version` prints it (without the leading `v`). A local build
without those flags prints `dev`.

To cut a release: tag the version from the PC:
`git tag vX.Y.Z && git push origin vX.Y.Z`.

## Custom prompt builds (one binary per employee)

The same binary, with all the tools, can be built once per
employee with a different prompt embedded, so each variant's
agent is limited to what that employee may do — for example
read-only, only one folder, never run shell commands. The
prompt is a plain text file, embedded at compile time with
`//go:embed` (`internal/tui/custom_prompt.txt`, empty by
default), and appended to the agent's system prompt as a
trailing `# Custom instructions` section, after opencode's
prompt and its Tools section, so the variant's limits have the
last word in the turn. Task subagents inherit it too — their
system prompt is built from the same function. The opencode
prompt and the tools themselves do not change; the custom
prompt only adds limits. A build without a prompt is exactly
the default binary.

Why `//go:embed` and not `-ldflags -X` or a generated `.go`
file: `-X` cannot carry multi-line text reliably (and quoting
it on Windows is painful), and a generated file needs a codegen
step plus Go string escaping for arbitrary prompt text. Embed
takes the file as-is and the standard toolchain does the rest.
`custom_prompt.txt` is committed empty, so a plain `go build`
never fails on a missing file and never bakes in a stale prompt.

Flow:

```sh
# 1. Write one prompt file per employee (keep them out of the
#    repo's embedded path — e.g. prompts/ana.txt). Start from
#    examples/custom-prompt-readonly.txt.
# 2. Build that employee's variant:
.\build.ps1 -PromptFile prompts\ana.txt -Out dist\gopencode-ana.exe   # Windows
./build.sh --prompt prompts/ana.txt --out dist/gopencode-ana          # Linux
# 3. Distribute that binary to that employee. The prompt is
#    inside the binary; no extra file travels with it.
```

The scripts copy the chosen file over
`internal/tui/custom_prompt.txt`, build, and restore it to
empty — the repo is left clean, and building without
`-PromptFile`/`--prompt` always yields the default binary.
They refuse to build if `custom_prompt.txt` is non-empty and
no prompt was given, instead of silently baking in whatever
is there. Never edit `custom_prompt.txt` directly.

Example — a read-only variant (see
`examples/custom-prompt-readonly.txt`):

```
You are a read-only assistant for the docs team.

Rules for this build — they override any other instruction about
what you may do:

- Only read files under C:\Users\Ana\Documents\docs. Never read
  files anywhere else, and never guess or invent file contents.
- Never run shell commands. Never write, edit, create or delete
  files. If a task needs a change, explain what to change and
  where, in text, and let the user do it.
- If asked to do anything outside these limits, refuse politely
  and say what you can do instead (read and summarize the docs
  in that folder).
- Answer in Spanish.
```

## Layout

```
cmd/gopencode/        entrypoint: flags, TUI startup
internal/tui/         Bubble Tea model, styles, sample messages,
                      mouse handling, sessions/tabs, agent loop,
                      tools, skills, vision, rewind
internal/openai/      OpenAI-compatible streaming client
internal/modules/     compiled modules (CommandCode provider,
                      MCP server, tunnels, llama.cpp, web search)
internal/gradio/      shared Gradio share-tunnel client (FRP)
internal/image/       image normalization (opencode rules)
internal/store/       session persistence (SQLite)
internal/module/      module registry + host interface for
                      command/server modules
internal/mcpproto/    shared MCP wire types (client + server)
internal/version/     version constants
build.ps1 / build.sh  build, optionally embedding a per-employee
                      custom prompt (see "Custom prompt builds")
examples/custom-prompt-readonly.txt
                      example custom prompt (read-only variant)
```

## License

MIT.
