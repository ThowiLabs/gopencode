# Upstream watch — CommandCode module

Reference implementation to track for changes, so the module
stays in sync with the gateway. Check it on every review of
this module, and whenever a turn starts failing with 400/403.

## Reference repo

[yelixir-dev/commandcode-bridge](https://github.com/yelixir-dev/commandcode-bridge)
— the most actively maintained repo that still includes the
`/alpha/generate` tunnel (Go/GOAT/Pro have no Provider API
access; only the Provider plan and higher are entitled).
Plan-aware auto routing: Provider API first, `/alpha/generate`
fallback on `403 upgrade_required`, refusal remembered.

Ruled out (2026-12-16):

- patlux/pi-commandcode-provider (0.8.10) — newest overall, but
  removed the `/alpha/generate` fallback and requires Provider
  API access; a Go account answers `403 upgrade_required`.
- opensec-pi-commandcode — unpublished from npm 2026-10-17
  (all versions removed); dead.
- gonegirl07/commandcode-go-for-pi — small (8 commits), stale.
- safzanpirani/pi-commandcode-provider — the original port
  source (commit `8d59a6e`, CLI 0.52.1); superseded.

## Last sync (baseline for the next check)

- Date: 2026-12-16 (commit `1e31406`)
- Bridge version synced against: 1.74.0.d (CLI 1.74.0)
- `WireVersion` pinned: `1.98.1` (npm `command-code` latest,
  2026-12-16; the bridge pinned 1.74.0, patlux synced its
  catalog to `command-code@1.96.2` — newest verified wins)
- Embedded catalog: 70 open models, refreshed from the live
  anonymous `GET /provider/v1/models` list cross-checked with
  the bridge's 85-model table; premium closed models excluded,
  Beam (`reflection/beam-contributor:free`) is the default

## What to compare on each check

1. **CLI version** — npm `command-code` latest vs `WireVersion`
   in `module.go`. A bump means updating the pin (a stale
   `x-command-code-version` risks rejection) and the module
   README note.
2. **Bridge releases** — latest release/commit vs the baseline
   above. Look for routing or wire changes: new headers, new
   refusal codes, envelope changes, new endpoints.
3. **Catalog** — live `GET /provider/v1/models` vs
   `models.json` (70 models). Add new open models, drop retired
   ones, keep the open-models-only rule and the Beam default;
   the runtime refresh filters to server ids either way.

When something changed: update the module, refresh this
baseline (date, versions, catalog count), update the module
README in the same commit, and keep one verified commit per
change.
