# Web search module

Multi-engine web search with failover for the agent's
`websearch` tool, in FreeLLMAPI/gollm-api order:

1. **FreeLLMAPI / gollm relay** — searched first through its
   `POST /v1/search` with the unified key. Precedence: the
   relay saved in `/login-search`, then a configured provider
   that is a relay (id, name or host says `freellm`/`gollm`,
   or its key starts with `freellmapi-` — zero extra
   configuration), then `FREELLMAPI_BASE_URL` +
   `FREELLMAPI_API_KEY` or `GOLLM_BASE_URL` + `GOLLM_API_KEY`
   from the environment.
2. **Tavily** — `TAVILY_API_KEY`
3. **Exa** — `EXA_API_KEY`
4. **Firecrawl** — `FIRECRAWL_API_KEY`
5. **Linkup** — `LINKUP_API_KEY`
6. **Parallel** — `PARALLEL_API_KEY` optional; without a key
   the anonymous MCP endpoint answers.
7. **Keenable** — `KEENABLE_API_KEY` optional; without a key
   the public endpoint answers.
8. **Brave** — `BRAVE_API_KEY` (or `BRAVE_SEARCH_API_KEY`)
9. **SerpSearch** — `SERPSEARCH_API_KEY`
10. **TinyFish** — `TINYFISH_API_KEY`

Configure keys from the TUI with `/login-search`, like
provider keys in `/login`: Enter on an engine opens the masked
key prompt, ctrl+d/x deletes the saved key in two steps. Saved
keys live in `~/.gopencode/search.json` (mode 0600, atomic,
unknown keys preserved, a damaged file is a visible error)
and are only ever shown masked. A saved key wins over the
environment (`TAVILY_API_KEY` and friends), which stays as
the fallback. An engine with no key is skipped (except
Parallel/Keenable).
When an engine fails — rate limit, spent quota, bad key,
5xx, timeout — the next one answers inside the same call,
and the failed engine cools down in memory (Retry-After or
60 s for 429, 1 h for 401/403, 12 h for quota) so later
searches skip it. If every engine fails, the error names
each failure. Results name the engine that answered and stay
fenced as untrusted external content by the core.

`/settings` → Advanced → Modules → Web search shows the chain
and which engines are ready, and points to `/login-search`. Disabling the module in
`/modules` returns `websearch` to the core's built-in
Tavily/Exa handler.

Deleting this folder and its line in
`internal/modules/all.go` removes the module cleanly; the
core keeps only the generic search seam
(`internal/module/search.go`).
