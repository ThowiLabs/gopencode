# gopencode

A pure-Go terminal coding agent, built in stages. Stage 1 is the visual
skeleton only: it clones the opencode TUI layout, with sample data, and
calls no model.

## Stage 1 — visual skeleton

A 1:1 visual clone of the ocd/opencode TUI (verified cell by cell
against the real ocd capture; see `ocd-reference.png` and
`side-by-side-home.png`).

- Home screen: big centred block wordmark (`gopencode`, same block
  font as ocd's `opencode-d`), no top bar, no status bar.
- Composer: centred box, 75 cells wide, blue left bar `┃`, bottom
  cap `╹▀▀▀▀`, placeholder `Ask anything… "Fix a TODO in the codebase"`,
  metadata `Build · <model> <provider>` inside the box.
- Footer under the composer: current folder left, `shift+tab agents`
  and `ctrl+p commands` right; version bottom-right.
- Session view: tab strip (`New session` + ` + `), user messages as
  raised blocks with a blue left bar on `#141414`, assistant text
  plain, tool calls as single muted lines (`✱ Grep "…" (3 matches)`,
  `→ Read <path>`), shell calls as a block (`$ <cmd>`, blank, output),
  a `Build · <model>` footer after each assistant message, one blank
  line before every entry, a blank status strip above the composer
  (`⠹ Waiting for <model>… (Ns · esc to interrupt)` while a turn
  runs), and no placeholder in the session composer.
- Dark theme: background `#080808`, composer/tab panels `#202020`,
  message blocks `#141414`, muted `#808080`, single blue accent
  `#7699FE`.
- Commands in the TUI: `/help`, `/quit` (or Ctrl+C), `/clear`,
  `/plan`, `/build`, `/model <name>`, `/demo` (loads the sample
  conversation). No LLM call is made.
- Dialogs and menus (all 1:1 clones of ocd, verified cell by cell):
  command palette (ctrl+p), slash-command autocomplete (`/`, 43
  commands with fuzzy matching), `/help`, `/agents` (build/plan),
  `/models` (free models), `/theme` (10 themes), `/auth` (connect an
  integration), `/settings` (full registry), and the session list
  (ctrl+x l, `/sessions`, `/resume`, `/continue`). Dialogs are 60 cells
  wide, top row 8, background `#141414`, selected row `#23344B`,
  and dim the view behind them; the session list is ocd's Large
  dialog (88 cells wide). Shift+Tab cycles build/plan.
  No plugin UI, no web UI, no Bun, nothing depending on TypeScript.
- Mouse and sessions: the mouse is captured (Bubble Tea
  `WithMouseAllMotion`, on/off with the Mouse setting) and works
  like ocd — click a tab to switch, ` + ` for a new session,
  middle-click closes a tab, right-click opens the tab menu (New
  session / Rename / Copy session ID / Close, or the recently-closed
  list on the empty strip), click a dialog row or a `/` popup row to
  select it, click a tool call to expand/collapse it, click the
  composer to place the cursor, wheel scrolls the transcript.
  Several sessions at once, each with its own transcript, draft and
  scroll position; ctrl+x n creates one, ctrl+x l lists them, and
  `/new` / `/sessions` do the same. Switching tabs preserves what
  was typed and the scroll of each session.
- Footer shortcuts do what they say (ocd's keymap): in `/models`,
  ctrl+f toggles a favorite on the selected model (a `*` in
  `#7699FE` at the right, the footer flips to "unfavorite", the list
  stays put) and ctrl+a opens "Connect an integration"; favorites
  sort first when the dialog reopens and persist in
  `~/.config/gopencode/model.json` (ocd's format). In the session
  list, ctrl+a toggles the scope (current directory / all projects),
  ctrl+d arms a delete ("Press ctrl+d again to confirm", red row) and
  a second press deletes the session, ctrl+r renames it (a prompt
  prefilled with the session title). The tab menu's Rename opens the
  same prompt.

## Usage

```sh
gopencode            # open the TUI in the current directory
gopencode --help     # show help
gopencode --version  # show the version
```

No background server is started, no child processes are spawned,
no extra console windows open on Windows.

## Build (100% static, pure Go, no CGO)

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o gopencode.exe ./cmd/gopencode
```

Go only. No Visual Studio / MSVC, no MinGW, no Node, no TypeScript,
no Bun, no C compiler.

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

## Stage 2 (in progress)

Step 1 done (2026-12-02): OpenAI-compatible streaming client
(`internal/openai`, SSE with `data:` chunks, tool-call merging) plus
the minimal agent loop (`internal/tui/agent.go`): system prompt
(build/plan), the session's history, streamed text into the
transcript with the existing markdown render and busy spinner, tool
calls executed through `ToolExecutor` and fed back as tool messages
until the model answers with plain text. It runs against the
session model's saved custom provider (`/models` → connect a
provider); models with no provider keep the stage-1 echo. No real
tools yet — the loop's `Model.agentTools` is the hook where step 2
plugs read/bash in. Verified against a local fake server
(httptest + tmux captures `gopencode-real-reply.png`,
`gopencode-loop-busy.png`); no real provider or API key is used.

Still to do: agent loop tools (read, bash, edit, grep), sessions
in SQLite (pure Go), HTTP API, MCP client. Still pure Go, still
static.

### /rewind — undo a turn's file changes

Claude Code style. Every turn that changes files leaves a
checkpoint behind: the first time the turn is about to modify a
file (`write`, `edit`, `apply_patch` — including files a `task`
subagent changes), the file's previous content is snapshotted
copy-on-write to disk, under the config dir next to
`sessions.db` (`rewind/<sessionID>/<checkpointID>/`, `meta.json`
plus the pre-turn content), so checkpoints survive closing and
reopening. `/rewind` lists the session's checkpoints (time + the
user message that started the turn + the files it changed);
picking one shows a confirmation with exactly what will be
restored, created or deleted, and confirming restores the files
to their pre-turn state, truncates the conversation to just
after that turn's user message, and leaves a system message
("Rewound to …") as a trace. Checkpoints of turns already
rewound past are kept on disk but hidden; at most 20
checkpoints per session (older ones are pruned).

Limits, by design: shell commands are **not** covered — a shell
call can touch any file, and snapshotting the whole workdir
before every turn would be slow and fragile; the checkpoint
records that its turn ran shell commands and the confirmation
says so. Files outside the workdir are never touched; binaries
and files over 1 MiB are not snapshotted. When a file changed
on disk after the turn (by anything other than the agent), the
confirmation flags it as a conflict instead of overwriting it
blindly. Nothing is restored without the confirmation dialog.

## Layout

```
cmd/gopencode/        entrypoint: flags, TUI startup
internal/tui/         Bubble Tea model, styles, sample messages,
                      mouse handling, sessions/tabs
internal/version/     version constants
build.ps1 / build.sh  build, optionally embedding a per-employee
                      custom prompt (see "Custom prompt builds")
examples/custom-prompt-readonly.txt
                      example custom prompt (read-only variant)
```

## License

MIT.
