package tui

// Tests for vision (image input): attaching an image with "@"
// in the composer, sending it with the turn as image_url parts,
// persisting it with the session, and handing images to a
// subagent through the task tool. The fake-server tests run
// against a local httptest server — no real provider, no API
// key, no network.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	gopimage "github.com/ThowiLabs/gopencode/internal/image"
	"github.com/ThowiLabs/gopencode/internal/openai"
	"github.com/ThowiLabs/gopencode/internal/store"
)

// writeTestPNG paints a w×h gradient PNG into dir/name.
func writeTestPNG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: uint8((x + y) % 256), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVisionAttachViaMentionAndSubmit(t *testing.T) {
	m := tempConfigModel(t)
	writeTestPNG(t, m.cwd, "shot.png", 320, 240)
	m.refreshMentionFiles()
	// "@shot" + Enter picks shot.png from the popup and attaches
	// it; the "@shot.png" token stays visible in the composer.
	m = typeText(t, m, "@shot")
	m = press(t, m, tea.KeyEnter)
	if m.textarea.Value() != "@shot.png" {
		t.Fatalf("composer = %q, want @shot.png after accepting the mention", m.textarea.Value())
	}
	if len(m.pendingImages) != 1 || m.pendingImages[0].img.Name != "shot.png" {
		t.Fatalf("pendingImages = %+v, want the attached shot.png", m.pendingImages)
	}
	m = typeText(t, m, " what is this?")
	updated, _ := m.submit()
	mm := updated.(Model)
	msgs := mm.cur().messages
	if len(msgs) < 1 || msgs[0].Role != "user" {
		t.Fatalf("messages = %+v, want a user message first", msgs)
	}
	user := msgs[0]
	if user.Body != "[Image 1] what is this?" {
		t.Errorf("user Body = %q, want the @shot.png token rewritten to the [Image 1] chip", user.Body)
	}
	if len(user.Images) != 1 || user.Images[0].MIME != "image/png" || user.Images[0].Width != 320 || user.Images[0].Height != 240 {
		t.Errorf("user Images = %+v, want the normalized 320x240 PNG", user.Images)
	}
	if len(mm.pendingImages) != 0 {
		t.Errorf("pendingImages = %v after submit, want it cleared", mm.pendingImages)
	}
	// The transcript shows the attachment line inside the user
	// block.
	lines := mm.renderMessage(user, 60, "build")
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "[Image 1] shot.png (320x240, image/png,") {
		t.Errorf("rendered user message =\n%s\nwant the [Image 1] line", joined)
	}
}

func TestVisionAttachDroppedWhenTokenDeleted(t *testing.T) {
	m := tempConfigModel(t)
	writeTestPNG(t, m.cwd, "shot.png", 64, 64)
	m.refreshMentionFiles()
	m = typeText(t, m, "@shot")
	m = press(t, m, tea.KeyEnter)
	if len(m.pendingImages) != 1 {
		t.Fatalf("pendingImages = %v, want 1", m.pendingImages)
	}
	// Delete the "@shot.png" token (backspace it away) and send
	// plain text: the image must not ride along.
	for i := 0; i < len("@shot.png"); i++ {
		m = press(t, m, tea.KeyBackspace)
	}
	m = typeText(t, m, "never mind the image")
	updated, _ := m.submit()
	mm := updated.(Model)
	user := mm.cur().messages[0]
	if user.Body != "never mind the image" {
		t.Errorf("user Body = %q", user.Body)
	}
	if len(user.Images) != 0 {
		t.Errorf("user Images = %+v, want none: the token was deleted before submit", user.Images)
	}
}

func TestVisionAttachCorruptReportsAndSkips(t *testing.T) {
	m := tempConfigModel(t)
	if err := os.WriteFile(filepath.Join(m.cwd, "bad.png"), []byte("not an image at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.refreshMentionFiles()
	m = typeText(t, m, "@bad")
	m = press(t, m, tea.KeyEnter)
	if len(m.pendingImages) != 0 {
		t.Errorf("pendingImages = %v, want none for a corrupt image", m.pendingImages)
	}
	found := false
	for _, msg := range m.cur().messages {
		if msg.Role == "system" && strings.Contains(msg.Body, "Could not attach image bad.png") {
			found = true
		}
	}
	if !found {
		t.Errorf("messages = %+v, want a system message reporting the failed attach", m.cur().messages)
	}
}

func TestVisionAttachNonImageIsIgnored(t *testing.T) {
	m := tempConfigModel(t)
	if err := os.WriteFile(filepath.Join(m.cwd, "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.refreshMentionFiles()
	m = typeText(t, m, "@notes")
	m = press(t, m, tea.KeyEnter)
	if len(m.pendingImages) != 0 {
		t.Errorf("pendingImages = %v, want none for a text file", m.pendingImages)
	}
	if m.textarea.Value() != "@notes.txt" {
		t.Errorf("composer = %q, want the plain @notes.txt mention left alone", m.textarea.Value())
	}
}

func TestAgentHistoryWithImages(t *testing.T) {
	m := tempConfigModel(t)
	img, err := gopimage.LoadBytes("shot.png", "/work/shot.png", mustTestPNG(t, 64, 64))
	if err != nil {
		t.Fatal(err)
	}
	m.cur().messages = []Message{{
		Role:   "user",
		Body:   "look at this [Image 1]",
		Images: []gopimage.AttachedImage{img},
	}}
	history := m.agentHistory(m.cur())
	if len(history) != 1 {
		t.Fatalf("history = %+v, want one message", history)
	}
	msg := history[0]
	if msg.Role != "user" || msg.Content != "" || len(msg.Parts) != 3 {
		t.Fatalf("history message = %+v, want a parts message [text, Attached file, image_url]", msg)
	}
	if msg.Parts[0].Type != "text" || msg.Parts[0].Text != "look at this [Image 1]" {
		t.Errorf("part 0 = %+v", msg.Parts[0])
	}
	if msg.Parts[1].Type != "text" || msg.Parts[1].Text != "Attached file: /work/shot.png" {
		t.Errorf("part 1 = %+v, want the opencode Attached file: text part", msg.Parts[1])
	}
	if msg.Parts[2].Type != "image_url" || msg.Parts[2].ImageURL == nil || msg.Parts[2].ImageURL.URL != img.DataURL() {
		t.Errorf("part 2 = %+v, want the image_url part with the data URL", msg.Parts[2])
	}
	if got := msg.TextContent(); got != "look at this [Image 1]Attached file: /work/shot.png" {
		t.Errorf("TextContent = %q", got)
	}
}

func mustTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestVisionLoopSendsResizedImage is the fake-server payload
// proof at the loop level: a 4000×3000 PNG attached to the turn
// goes out resized to opencode's 2000px limit (as JPEG, since
// the PNG is large and opaque), with the exact normalized bytes
// in the image_url part — verified against the raw request the
// fake server received.
func TestVisionLoopSendsResizedImage(t *testing.T) {
	workdir := t.TempDir()
	path := writeTestPNG(t, workdir, "huge.png", 4000, 3000)
	img, err := gopimage.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if img.Width != 2000 || img.Height != 1500 {
		t.Fatalf("LoadFile normalized to %dx%d, want 2000x1500", img.Width, img.Height)
	}
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"a gradient"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	history := []openai.Message{{
		Role: "user",
		Parts: []openai.ContentPart{
			openai.TextPart("describe this [Image 1]"),
			openai.TextPart("Attached file: " + path),
			openai.ImagePart(img.DataURL()),
		},
	}}
	events := collectLoop(t, client, "test-model", "build", history, &stubExecutor{result: "unused"})
	done := false
	for _, ev := range events {
		if ev.kind == "done" {
			done = true
			if ev.text != "a gradient" {
				t.Errorf("done text = %q", ev.text)
			}
		}
	}
	if !done {
		t.Fatalf("events = %v, want a done event", events)
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	var user *openai.Message
	for i := range reqs[0].Messages {
		if reqs[0].Messages[i].Role == "user" {
			user = &reqs[0].Messages[i]
		}
	}
	if user == nil {
		t.Fatalf("request messages = %+v, want a user message", reqs[0].Messages)
	}
	if len(user.Parts) != 3 {
		t.Fatalf("user parts = %+v, want [text, Attached file, image_url]", user.Parts)
	}
	part := user.Parts[2]
	if part.Type != "image_url" || part.ImageURL == nil {
		t.Fatalf("image part = %+v", part)
	}
	// The data URL is exactly the normalized bytes: decode it
	// and check the dimensions and mime match opencode's rules.
	raw, ok := strings.CutPrefix(part.ImageURL.URL, "data:image/jpeg;base64,")
	if !ok {
		t.Fatalf("image URL = %.60q, want a data:image/jpeg;base64, URL (resized opaque PNG becomes JPEG)", part.ImageURL.URL)
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := gopimage.LoadBytes("x.jpg", "", decoded)
	if err != nil {
		t.Fatalf("sent bytes are not a decodable JPEG: %v", err)
	}
	if got.Width != 2000 || got.Height != 1500 {
		t.Errorf("sent image is %dx%d, want the 2000x1500 resize", got.Width, got.Height)
	}
	if got.MIME != "image/jpeg" {
		t.Errorf("sent mime = %s, want image/jpeg", got.MIME)
	}
}

// TestVisionPersistRoundTrip proves an attached image survives a
// save/reopen of the session with the same normalized bytes, so
// the next turn re-sends the same image.
func TestVisionPersistRoundTrip(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	img, err := gopimage.LoadBytes("shot.png", "/work/shot.png", mustTestPNG(t, 80, 60))
	if err != nil {
		t.Fatal(err)
	}
	s := Session{
		id:    NewDurableSessionID(),
		title: "vision",
		model: "fake/test-model",
		mode:  "build",
		messages: []Message{{
			Role:   "user",
			Body:   "look [Image 1]",
			Images: []gopimage.AttachedImage{img},
		}},
	}
	if err := PersistSession(st, s); err != nil {
		t.Fatalf("PersistSession: %v", err)
	}
	loaded, err := LoadPersistedSession(st, s.id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v", err)
	}
	if len(loaded.messages) != 1 || len(loaded.messages[0].Images) != 1 {
		t.Fatalf("loaded messages = %+v, want one user message with one image", loaded.messages)
	}
	back := loaded.messages[0].Images[0]
	if back.Data != img.Data || back.MIME != img.MIME || back.Width != 80 || back.Height != 60 || back.Name != "shot.png" || back.Path != "/work/shot.png" {
		t.Errorf("loaded image = %+v, want %+v", back, img)
	}
	// The reloaded history still carries the image part.
	history := loaded.messages[0]
	_ = history
	m := tempConfigModel(t)
	m.sessions[0] = loaded
	h := m.agentHistory(m.cur())
	if len(h) != 1 || len(h[0].Parts) != 3 || h[0].Parts[2].Type != "image_url" {
		t.Errorf("reloaded history = %+v, want the image_url part back", h)
	}
}

// TestTaskWithImages proves the task tool hands an image to the
// subagent: the subagent's first request carries the image part,
// and its answer still comes back as the background-result report.
func TestTaskWithImages(t *testing.T) {
	workdir := t.TempDir()
	path := writeTestPNG(t, workdir, "shot.png", 200, 150)
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"It is a gradient."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := newRealToolExecutor(workdir, nil)
	exec.setClient(client, "auto")
	exec.setSession("sess-task-image")
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{
			Name:      "task",
			Arguments: `{"description":"look at the shot","prompt":"Describe this image.","images":["shot.png"]}`,
		},
	})
	if err != nil {
		t.Fatalf("task Execute = error: %v", err)
	}
	if !strings.Contains(result.Text, "It is a gradient.") {
		t.Errorf("task result = %q, want the subagent's answer", result.Text)
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	var user *openai.Message
	for i := range reqs[0].Messages {
		if reqs[0].Messages[i].Role == "user" {
			user = &reqs[0].Messages[i]
		}
	}
	if user == nil || len(user.Parts) != 3 {
		t.Fatalf("subagent first message = %+v, want [text, Attached file, image_url]", user)
	}
	if user.Parts[0].Text != "Describe this image." {
		t.Errorf("part 0 = %+v", user.Parts[0])
	}
	raw, ok := strings.CutPrefix(user.Parts[2].ImageURL.URL, "data:image/png;base64,")
	if !ok {
		t.Fatalf("image part = %+v, want the PNG data URL", user.Parts[2])
	}
	orig, _ := os.ReadFile(path)
	if dec, _ := base64.StdEncoding.DecodeString(raw); !bytes.Equal(dec, orig) {
		t.Error("small PNG must reach the subagent byte-identical (it fits, so no resize)")
	}
	// A bad image path fails the call before the subagent starts.
	if _, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{
			Name:      "task",
			Arguments: `{"description":"look","prompt":"Describe it.","images":["missing.png"]}`,
		},
	}); err == nil || !strings.Contains(err.Error(), "could not attach image") {
		t.Errorf("task with a missing image must fail with the attach error, got %v", err)
	}
}

// TestTaskToolDeclaresImages checks the model can see the images
// parameter in the task tool's schema.
func TestTaskToolDeclaresImages(t *testing.T) {
	decls := registeredToolsForMode("build")
	for _, d := range decls {
		if d.Function.Name != "task" {
			continue
		}
		params, _ := json.Marshal(d.Function.Parameters)
		if !strings.Contains(string(params), `"images"`) {
			t.Errorf("task parameters = %s, want an images array", params)
		}
		return
	}
	t.Error("task tool is not in the build declarations")
}
