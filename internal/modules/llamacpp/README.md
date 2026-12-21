# llama.cpp module

Makes a llama.cpp server a first-class provider in gopencode,
with nothing to configure. A custom provider whose endpoint
answers `GET /props` like llama.cpp is detected automatically
(probed when the provider is added and on every background
model-list refresh; the result persists in `providers.json`).

Every turn on a detected server gets, automatically:

- **Patient wait**: one request may take up to 3 hours,
  attempts and waits included, retrying any transient error
  with backoff capped at 60 s. Errors the identical request
  can never fix (auth, quota, content policy, invalid
  request, context overflow) fail at once. Esc cancels.
- **Prompt cache affinity**: `cache_prompt: true` on every
  request and a stable `id_slot` per session/tab (when the
  server's slot count is known from `/props`), so each tab
  reuses its slot's KV cache instead of reprocessing the
  whole context. The user's own `extraBody` overlay always
  wins over these defaults.
- **Exact token counting**: prompt size comes from the
  server's own `/tokenize` (cached by content), feeding the
  compaction threshold and the `max_tokens` room. Any failure
  falls back to the character estimate.
- **Loading state**: `/health` is probed sparingly while a
  turn waits, so the strip reads "Loading model on
  llama.cpp…" instead of a bare wait.

The core side is the generic provider-enhancer seam
(`internal/module/enhance.go`); this module owns everything
llama.cpp-specific about detection and request shaping. The
agent loop's llama.cpp treatment (whole context room as
`max_tokens`, 40% compaction reserve, progress-based
output-limit continuations) keys off the persisted detection
flag.

Golden rule: deleting this folder and its line in
`internal/modules/all.go` leaves the CLI compiling and
working — custom providers stay plain OpenAI-compatible
endpoints with the normal timeouts, and nothing is detected.
Disabling the module in `/modules` turns the shaping off
without a rebuild.
