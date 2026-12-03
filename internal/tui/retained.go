package tui

// Global tool-result truncation, copied from opencode's
// packages/core/src/tool-output.ts (MAX_LINES, MAX_BYTES,
// RETENTION, DIRECTORY) and session/recent-text.ts
// (truncateToolOutput).
//
// Before the loop feeds a tool result back to the model, every
// result is cut to at most 2000 lines / 50 KiB — whichever comes
// first — so the history cannot grow without control no matter
// which tool produced the output. The hook is Execute in
// tools.go: it truncates whatever executeUntruncated returned,
// so read, shell, every registered tool and every MCP tool are
// covered by the same cap, including tools whose own output
// already carries a truncation note.
//
// The full output is not thrown away: it is saved to a retained
// file under <config>/tool-output (configDir: ~/.config/gopencode,
// %APPDATA%\gopencode on Windows), named tool_<12 hex chars>
// like opencode's fileName(), and the truncated result carries
// the path, so the model (or the user) can read the rest from
// disk. Files older than 7 days are removed whenever a new one
// is saved (opencode's FileRetention.cleanup with RETENTION).
// A save failure never fails the tool call: the marker says the
// full output could not be saved, and the truncated preview is
// returned anyway.
//
// Like opencode, a result the tool already paginated is not cut
// again: read pages carry their own "[Output truncated.
// Continue reading with offset: N]" trailer and stay within the
// same limits by construction (runRead reserves room for it),
// and a trailing metadata line — the read trailer or the shell's
// "(command exited with code N)" — is kept after the marker
// instead of being cut off with the content.

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// toolOutputMaxLines and toolOutputMaxBytes are opencode's
// ToolOutput limits (MAX_LINES = 2_000, MAX_BYTES = 50 KiB).
// bashMaxLines/bashMaxBytes and readMaxBytes in tools.go are
// defined from these, so the per-tool caps and the global cap
// can never drift apart.
const (
	toolOutputMaxLines = 2000
	toolOutputMaxBytes = 50 * 1024
)

// toolOutputRetention is opencode's ToolOutput RETENTION
// (Duration.days(7)): retained files older than this are
// removed when a new one is saved.
const toolOutputRetention = 7 * 24 * time.Hour

// toolOutputDirName is opencode's ToolOutput DIRECTORY
// ("tool-output"), under the global data dir; gopencode keeps
// its data next to its config (configDir), like model.json.
const toolOutputDirName = "tool-output"

// retainedDirOverride redirects the retained-output directory
// (tests only: TestMain points it at a temp dir so no test
// writes into the real ~/.config). Empty means the real dir.
var retainedDirOverride string

// toolOutputDir is where retained full outputs live.
func toolOutputDir() string {
	if retainedDirOverride != "" {
		return retainedDirOverride
	}
	if d := configDir(); d != "" {
		return filepath.Join(d, toolOutputDirName)
	}
	return ""
}

// retainedFilePattern matches only retained-output filenames
// (opencode's /^tool_[0-9a-f]{12}/): cleanup never touches
// anything else in the directory.
var retainedFilePattern = regexp.MustCompile(`^tool_[0-9a-f]{12}$`)

// retainedFileName is opencode's fileName(): "tool_" plus 12
// lowercase hex chars.
func retainedFileName() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("tool_%x", b[:])
}

// countToolOutputLines is opencode's countLines: how many lines
// text has, not counting an empty one after a final line break.
// It counts without splitting.
func countToolOutputLines(text string) int {
	if text == "" {
		return 0
	}
	count := 1
	for i := strings.Index(text, "\n"); i != -1 && i < len(text)-1; {
		count++
		j := strings.Index(text[i+1:], "\n")
		if j == -1 {
			break
		}
		i = i + 1 + j
	}
	return count
}

// afterToolOutputLines is opencode's afterLines: the byte index
// where the line after the first count lines starts, or the end
// of text.
func afterToolOutputLines(text string, count int) int {
	index := 0
	for line := 0; line < count; line++ {
		next := strings.Index(text[index:], "\n")
		if next == -1 {
			return len(text)
		}
		index += next + 1
	}
	return index
}

// utf8ByteBoundary is opencode's byteBoundary, simplified: the
// longest start of text that fits in budget UTF-8 bytes without
// splitting a character (a multi-byte rune at the cut is backed
// off whole, never half-written).
func utf8ByteBoundary(text string, budget int) int {
	if budget >= len(text) {
		return len(text)
	}
	end := budget
	for end > 0 && !utf8.ValidString(text[:end]) {
		end--
	}
	return end
}

// splitToolOutputTrailer detaches a trailing metadata line from
// a tool result, so truncation never cuts it off: the read
// page's "[Output truncated. Continue reading with offset: N]"
// trailer, or the shell's "(command exited with code N)" line.
// It returns the body and the trailer ("" when there is none).
func splitToolOutputTrailer(text string) (body, trailer string) {
	body = text
	if i := strings.LastIndex(text, "\n"); i >= 0 {
		last := text[i+1:]
		if strings.HasPrefix(last, "[Output truncated. Continue reading with offset: ") && strings.HasSuffix(last, "]") {
			if _, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(last, "[Output truncated. Continue reading with offset: "), "]")); err == nil {
				return text[:i], last
			}
		}
		if strings.HasPrefix(last, "(command exited with code ") && strings.HasSuffix(last, ")") {
			if _, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(last, "(command exited with code "), ")")); err == nil {
				return text[:i], last
			}
		}
	}
	return body, ""
}

// saveRetainedToolOutput writes the full text to a retained file
// in dir (creating it), cleaning up files older than the
// retention first, and returns the file's path. It never creates
// the directory when dir is "".
func saveRetainedToolOutput(text, dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("no retained-output directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	cleanupRetainedToolOutputs(dir)
	file := filepath.Join(dir, retainedFileName())
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return "", err
	}
	return file, nil
}

// cleanupRetainedToolOutputs removes retained files in dir
// older than toolOutputRetention (opencode's
// FileRetention.cleanup: mtime before now - retention).
// Anything that does not match the retained filename pattern
// is left alone, and every failure is ignored — cleanup must
// never break a tool call.
func cleanupRetainedToolOutputs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-toolOutputRetention)
	for _, en := range entries {
		if en.IsDir() || !retainedFilePattern.MatchString(en.Name()) {
			continue
		}
		info, err := en.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, en.Name()))
	}
}

// truncateToolOutputInDir cuts text to the global limits and,
// when it cuts, saves the full text to a retained file in dir
// and appends a marker with the path (opencode's ToolOutput
// truncate). Text within the limits is returned unchanged.
// A trailing metadata line (read next-cursor, shell exit code)
// survives the cut: it is re-appended after the marker.
func truncateToolOutputInDir(text, dir string) string {
	body, trailer := splitToolOutputTrailer(text)
	totalLines := countToolOutputLines(body)
	if totalLines <= toolOutputMaxLines && len(body) <= toolOutputMaxBytes {
		return text
	}
	// Cut once, at the line or byte limit, whichever comes
	// first, so a line too long for the space left shows its
	// start. The preview never ends on a line break.
	end := afterToolOutputLines(body, toolOutputMaxLines)
	if b := utf8ByteBoundary(body, toolOutputMaxBytes); b < end {
		end = b
	}
	shown := body[:end]
	shown = strings.TrimSuffix(shown, "\r\n")
	shown = strings.TrimSuffix(shown, "\n")
	// Counted before the final line break is stripped, so a
	// blank last line still counts.
	shownLines := countToolOutputLines(body[:end])
	// The cut is mid-line unless it falls exactly after a line
	// break (opencode: the cut text does not start with "\n"
	// right after the shown text — i.e. the byte before the
	// cut is not the newline ending the last shown line).
	lastLineCut := shownLines > 0 && end < len(body) && end > 0 && body[end-1] != '\n'
	rng := "0 lines"
	if shownLines > 0 {
		rng = fmt.Sprintf("lines 1-%d", shownLines)
	}
	var saved string
	var saveErr error
	if dir != "" {
		saved, saveErr = saveRetainedToolOutput(text, dir)
	} else {
		saveErr = fmt.Errorf("no retained-output directory")
	}
	var marker string
	if saveErr == nil {
		marker = fmt.Sprintf("[Output truncated: showing %s of %d%s; full output saved to %s]", rng, totalLines, lastLineCutSuffix(lastLineCut), saved)
	} else {
		marker = fmt.Sprintf("[Output truncated: showing %s of %d%s; full output could not be saved: %s]", rng, totalLines, lastLineCutSuffix(lastLineCut), firstLine(saveErr.Error()))
	}
	out := shown + "\n" + marker
	if trailer != "" {
		out += "\n" + trailer
	}
	return out
}

func lastLineCutSuffix(cut bool) string {
	if cut {
		return " (last line cut)"
	}
	return ""
}

// truncateToolOutput is the Execute hook: truncateToolOutputInDir
// against the real retained-output directory.
func truncateToolOutput(text string) string {
	return truncateToolOutputInDir(text, toolOutputDir())
}
