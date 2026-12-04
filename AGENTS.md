# AGENTS.md

Rules for working in this repo. No exceptions.

## Commits: code and text only

- Never commit screenshots (`.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`)
  or binaries (`.exe`, `.zip`, `.dll`, `.so`, `.db`, build artifacts).
  The only exception is the README hero image in
  `assets/screenshots/`, in its own commit, and only when the user
  asked for it explicitly.
- Verification screenshots are generated, read, then deleted. They
  live in `/tmp` or outside the repo. They never enter a commit,
  not even "temporarily".
- Before every commit, check `git status --short` and
  `git ls-files`. If a PNG outside `assets/screenshots/` or any
  binary shows up, do not commit: remove it from the index and fix
  the `.gitignore`.
- Never `git add -A` blindly or `git commit -a`. Add only the files
  of that change, one by one, checking the list.
- `.gitignore` must block what does not belong: `*.png` (except
  `!assets/screenshots/*.png`), `*.exe`, `*.zip`, `/dist/`, `/bin/`.

## One verified change, one commit

- One commit per verified change: `go vet` clean + test suite green
  (+ screenshot read if the change is visual, without committing it).
- Short imperative one-line message: `Add X`, `Fix Y`, `Remove Z`.
  No emojis, no marketing paragraphs.
- Do not accumulate uncommitted changes. Do not mix two changes in
  one commit.

## README: updated with every change

- Every change updates README.md accordingly, in the same work. If
  a change adds, removes or changes a feature, the README must
  reflect it: updated description, no obsolete text. Concise, no
  marketing, no unverified claims.

## Scope: only what was asked

- Do not widen the scope: no drive-by refactors, no extra files
  "just in case", no unrequested "improvements".
