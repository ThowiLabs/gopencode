#!/usr/bin/env bash
# Build gopencode, optionally with a per-employee custom prompt
# embedded in the binary (see "Custom prompt builds" in README.md).
#
#   ./build.sh                          # default build, no custom prompt
#   ./build.sh --prompt prompts/ana.txt # variant build for one employee
#   ./build.sh --prompt prompts/ana.txt --out dist/gopencode-ana
#
# The prompt file is copied over internal/tui/custom_prompt.txt
# for the build only and restored afterwards (trap on EXIT), so
# the repo is left clean and a later plain build can never pick
# up a stale prompt. If custom_prompt.txt is non-empty and no
# --prompt was given, the script refuses to build instead of
# silently baking in whatever is there.
set -euo pipefail
cd "$(dirname "$0")"

PROMPT_FILE=""
OUT="gopencode"

while [ $# -gt 0 ]; do
	case "$1" in
		--prompt) PROMPT_FILE="${2:?missing value for --prompt}"; shift 2 ;;
		--out) OUT="${2:?missing value for --out}"; shift 2 ;;
		-h|--help)
			echo "usage: $0 [--prompt <file>] [--out <path>]"
			exit 0 ;;
		*) echo "unknown argument: $1" >&2; exit 1 ;;
	esac
done

TARGET="internal/tui/custom_prompt.txt"

if [ -n "$PROMPT_FILE" ]; then
	[ -f "$PROMPT_FILE" ] || { echo "prompt file not found: $PROMPT_FILE" >&2; exit 1; }
	ORIGINAL="$(cat "$TARGET" 2>/dev/null || true)"
	restore() {
		printf '%s' "$ORIGINAL" > "$TARGET"
		echo "restored $TARGET"
	}
	trap restore EXIT
	cp "$PROMPT_FILE" "$TARGET"
	echo "embedded custom prompt from $PROMPT_FILE ($(wc -c < "$PROMPT_FILE" | tr -d ' ') bytes)"
elif [ -s "$TARGET" ]; then
	echo "refusing to build: $TARGET is not empty but no --prompt was given." >&2
	echo "Restore it to empty (or build with --prompt <file>) and try again." >&2
	exit 1
else
	echo "default build (no custom prompt)"
fi

CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$OUT" ./cmd/gopencode
echo "built $OUT"
