# CommandCode module (Go, static)

A static Go port of
[safzanpirani/pi-commandcode-provider](https://github.com/safzanpirani/pi-commandcode-provider)
(MIT) as a gopencode module, with plan-aware routing after
[yelixir-dev/commandcode-bridge](https://github.com/yelixir-dev/commandcode-bridge)'s
auto mode: inference tries the documented Provider API
(`POST /provider/v1/chat/completions`) first and falls back to
the CLI's own `POST https://api.commandcode.ai/alpha/generate`
tunnel when the plan has no API access — Go ($1), GOAT and Pro
answer `403 upgrade_required`, only the Provider plan and
higher are entitled. The refusal is remembered for the
process (account-wide for `upgrade_required`, per model for
`MODEL_NOT_IN_PLAN`), so a Go account pays one doomed attempt
per run.

Pinned source: commit
`8d59a6ea4a95a452aeae433ca77e7e1c0f8c69de` (main, 7 commits),
verified against CLI **0.52.1**. `WireVersion` tracks the
current CLI release instead — `"1.98.1"` (npm `command-code`
latest, 2026-12-16; the bridge pins 1.74.0) — sent as the
`x-command-code-version` header, because a stale value risks
rejection. When the code and `docs/wire-protocol.md` differ,
the code wins.

## What it does

- `module.go` — the `ProviderModule`: id `commandcode`, name
  "Command Code", transport `plan-auto`.
- `routing.go` — the plan-aware transport: Provider API first
  (through `internal/openai`), `/alpha/generate` fallback on a
  plan refusal before any visible output, refusals remembered
  per process and account. The Anthropic `/messages` and
  `/responses` wires are not implemented (Claude models are
  excluded; every catalog model advertises
  `/chat/completions`).
- `catalog.go` + `models.json` — the embedded catalog: 70
  open models (refreshed 2026-12-16 from the live
  `GET /provider/v1/models` list and the bridge's table;
  premium closed models excluded) plus the three Go-plan
  free models first — **Beam 1.0 Contributor (go)**
  (`reflection/beam-contributor:free`, 1M context, 131072 max
  output), **Flint 1.1 (go)** (`recursive/flint-v1.1:free`,
  262K, 235929) and **Glyph Cluster (go)**
  (`stealth/glyph-cluster:free`, 256K, 256000) — all `$0` on
  Go, all with their own reasoning tiers in `models.json`
  (`efforts`: Beam low/medium/high/xhigh/max, Flint
  low/medium/high, Glyph low/medium/high/xhigh). Beam is the
  default model. Proprietary models (claude-*, gpt-*,
  google/gemini-*) are intentionally omitted, like pi. The
  context windows come from the official CommandCode model
  pages; the max-output caps from the model vendors (Reflection
  131072, OpenRouter 235929 for Flint, Vercel AI Gateway
  256000 for Glyph) — the refresh replaces them with the
  server's values at runtime. The dead Laguna S 2.1 free
  (`poolside/laguna-s-2.1-free`) was removed: its free tier
  ended 2026-11-04 ("No longer served / free tier has
  ended"). The ` (go)` suffix on the display name is also
  shown on the `/models` row and in the footer (dialog.go
  `modelLabel`): the dialog shows model ids, not display
  names, so the tag rides on the row label to be visible.
  Caveat, not shown in the UI: the three free models may keep
  prompts/outputs for training and do not run with `CMD_ZDR=1`
  — none is for sensitive/proprietary code.
- `alpha.go` — the /alpha/generate transport: the envelope
  `{config, memory, taste, skills, permissionMode, params}`,
  `stream: true` always, headers `Authorization: Bearer`,
  `User-Agent: cli`, `x-cli-environment: production`,
  `x-command-code-version`, `x-project-slug` (from the working
  directory), `x-taste-learning: false`, `x-session-id` (per
  session) and `x-cmd-zdr: 1` when ZDR is
  enabled (`CMD_ZDR=1` or the Advanced setting, phase 4). The
  reasoning effort is sent as `params.reasoning_effort`
  (`low/medium/high/xhigh/max`, phase 4) only when the model
  declares that tier — verified against the gateway by
  third-party providers (opencodex PR #1585,
  dsh-commandcode-provider); an undeclared tier is never sent,
  because the gateway rejects it with 400.
- `ndjson.go` — the NDJSON event parser: reasoning/text/tool-input
  deltas, `tool-call` fallback, doubled end-event dedupe,
  `finish-step`/`finish`, usage (inputTokens is the total input
  including cached), error events, no-terminal-event error.
- `translate.go` — `openai.Message` → Vercel AI SDK `ModelMessage`
  (system messages become `params.system`; reasoning is dropped on
  send, like pi; consecutive tool results merge into one
  `role:"tool"` message). Phase 2 declares no tools; phase 3
  translates them.
- `auth.go` — `GET /alpha/whoami` key verification (wired into the
  paste flow in phase 4).
- `login.go` — Studio browser login (phase 4): a one-shot
  callback server on `127.0.0.1` (first free port in 5959–5968,
  then any free port) serving `/callback`, then the Studio page
  `commandcode.ai/studio/auth/cli?callback=…&state=…`; Studio
  POSTs `{apiKey, state, userId, userName, keyName}` (JSON or
  form, all five required, wrong state rejected with 400), the
  key is verified with `GET /alpha/whoami` before it is saved,
  and the paste field in the same dialog is the fallback when
  the automatic transfer fails. The protocol was verified
  against four independent implementations (oh-my-pi-plugin-
  command-code, 1router's design doc, dsh-plugin-commandcode-
  provider, command-code-proxy) plus the CLI's own docs; no
  `command-code` CLI is installed and `~/.commandcode/auth.json`
  is never read.
- `billing.go` — the `/modules` usage view (phase 4): `GET
  /alpha/whoami?limits=1` (its org id scopes the rest), then
  `GET /alpha/billing/credits` + `/alpha/billing/subscriptions`
  concurrently, then `GET /alpha/usage/summary?since=<period
  start>`. Enter on the module row opens the view (ctrl+t
  toggles instead); losing the credits read loses the answer,
  losing the subscription or summary read is recorded, not
  fatal. The monthly row is labelled **estimated** when its
  denominator comes from the plan-grant table (Go $10, Provider
  $15, Pro $30/$80, GOAT $70, Max $150, Ultra $300, Teams Pro
  $40); the off-plan pool is drawn only when both halves were
  reported. The endpoint shapes come from the CLI bundle via
  two independent secondary sources and were not verified
  against a live account.
- `refresh.go` — catalog background refresh (phase 4): `GET
  /provider/v1/models` (readable with a `user_...` key) filters
  the embedded catalog to the ids the server returns and applies
  the server's limits and declared `reasoningEfforts`; Beam 1.0
  Contributor free is kept even when the server does not list
  it, and a failed fetch or an empty answer leaves the embedded
  catalog in place — the list is never emptied by a network
  failure. The TUI refreshes it in the background like the
  custom providers (TTL 5 min, on `/models` open and on model
  pick).

## Auth

A `user_...` key from Studio (commandcode.ai/settings). Three
ways, in this order: a key pasted in `/auth` (saved to
`~/.gopencode/modulekeys.json`, mode 0600, never shown back)
wins over the `COMMANDCODE_API_KEY` env var; or the Studio browser
login in `/auth` ("login with browser": Studio posts the key to a
one-shot callback on `127.0.0.1`, it is verified with `GET
/alpha/whoami` before it is saved, and the same dialog offers the
paste field as a fallback). No `command-code` CLI is installed,
`~/.commandcode/auth.json` is never read, no external binary runs,
no Node/Bun.

## Phases

- Phase 2 (done): catalog + auth (env + paste) + text turn with
  reasoning, fake NDJSON server in tests, tmux capture.
- Phase 3 (done): tool translation (`input_schema` per tool) +
  `onToolCall` live delivery (deduped across retries) +
  `IncompleteToolCalls` never executed (loop-level behaviour
  already in the agent loop) + retries (10, 2 s base, 10 s cap,
  jitter, Retry-After, `OnRetry` hook) + error classification
  returning `*openai.ProviderError` (401/402/403
  `MODEL_NOT_IN_PLAN`→quota/429/5xx, never retry auth/quota/
  plan) + stream timeouts (first token 300 s, idle 120 s).
  Verified with a fake NDJSON server in tmux: a read + shell
  tool round executed by the real executor, results fed back,
  final text.
- Phase 4 (done): ZDR and reasoning-effort selection
  (`CMD_ZDR=1` or the Advanced setting sends `x-cmd-zdr: 1`;
  the effort is a global Advanced setting,
  `settings.json` `commandcode.effort`, `default` = the
  gateway's own choice, sent as `params.reasoning_effort`
  only for a tier the model declares), catalog background
  refresh (`GET /provider/v1/models`, TTL 5 min, list never
  emptied on failure), the `/modules` usage view (Enter on the
  module row, ctrl+t toggles), and Studio browser login (local
  callback server, key verified with `/alpha/whoami` before
  saving, paste fallback in the same dialog).

## Honest risks (from pi's README/docs)

- **Undocumented endpoint.** `/alpha/generate` can change without
  notice; a schema drift shows up as 400s until the module is
  updated (the pinned wire version is the first thing to check).
- **Account risk.** This uses the CLI's internal endpoint with its
  headers. Command Code's published "API access" feature requires
  the Pro plan; using the internal endpoint may be considered
  outside it and could flag or rate-limit the account.
- **Cost is reported as $0** by pi. The Go plan applies per-model
  multipliers that do not map to per-token pricing; the real
  balance is `GET /alpha/billing/credits` (phase 4).
- **Reasoning is heavy.** Reasoning-heavy models can cost 10–30×
  the input on the Go plan.

## Testing

No API key exists in the VM, so no test here touches the real
gateway: `*_test.go` uses an `httptest` fake server, and the tmux
capture runs against a local fake NDJSON server with
`COMMANDCODE_BASE_URL=http://127.0.0.1:18080` (a testing hook that
mirrors the CLI's `--local`; only an explicit env var enables it).
A real-key turn can only be tested by the user on his PC: pick
Beam 1.0 Contributor (go) in `/models` and ask anything; a 401 means the
key is wrong, a 403 `MODEL_NOT_IN_PLAN` means the model is outside
the plan.

## Removal

- Runtime, no rebuild: disable in `/modules` or in `settings.json`
  (`modules.disabled: ["commandcode"]`) — the provider disappears
  from `/models` and `/auth`. Verified 2026-12-03 in tmux: the
  footer reads "Build · No model" and `/models` says "No models
  available — connect a provider to add models".
- Source, definitive: delete `internal/modules/commandcode/` + its
  import in `internal/modules/all.go` + rebuild. Verified
  2026-12-03 in a scratch copy under `/tmp` (phase 5): the
  CommandCode-specific TUI glue goes with it (the `commandcode`
  settings in `prefs.go`, the two Advanced rows, the `ccZDR` /
  `ccEffort` model fields and their transport passing) and the
  CommandCode-assuming tests are reverted to the pre-module
  expectations; the generic module machinery (registry,
  `/modules`, paste-key flow, browser-login dialog, usage view,
  catalog refresh) stays, since it is module-agnostic. After
  that `go vet` is clean, the full suite is green, the binary is
  ~792 KB smaller (21,328,755 → 20,536,709 bytes, Linux build),
  `grep -r commandcode internal/ cmd/` returns no module code
  (only doc comments and the id used as an example in the generic
  machinery's tests), and `/models` is identical to the
  pre-phase-1 baseline (the composer placeholder rotates between
  runs and is the only line that ever differs).
