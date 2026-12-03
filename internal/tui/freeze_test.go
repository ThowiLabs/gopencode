package tui

import (
	"strings"
	"testing"
	"time"
)

// Regression tests for the frozen UI the user reported on
// 2026-12-02: sending "Hola" to the local provider showed only
// "¡Hola" and stayed on "Thinking…" forever, while the diagnostic
// log proved the stream completed cleanly in ~1.3 s.
//
// Root cause (confirmed with a SIGQUIT goroutine dump of the stuck
// program): the markdown inline parser, parseInlineRange, spun
// forever on a lone '!' — the reply's "! Soy **gopencode**…"
// hit the plain-text scan with the '!' still at the cursor, and
// '!' is in the scan's stop set, so the cursor never advanced and
// the Bubble Tea event loop never ran another message (no ticks,
// no further deltas, no done). The same no-progress fall-through
// applied to a lone '~' and to a backslash not followed by
// punctuation. The fix makes the plain-text scan always consume
// at least one rune.
//
// Both tests run the code under test in a goroutine with a timeout
// so a regression fails the test instead of hanging the suite.

// TestMarkdownLonePunctuationTerminates: every trigger rune that
// used to spin the parser forever must render promptly, as literal
// text.
func TestMarkdownLonePunctuationTerminates(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string // plain-text fragments that must survive
	}{
		{"exclamation then bold", "¡Hola! Soy **gopencode**, tu agente.", []string{"¡Hola!", "gopencode"}},
		{"lone tilde", "Wait ~ what?", []string{"~"}},
		{"backslash before letter", `C:\path\to\file`, []string{`C:\path\to\file`}},
		{"trailing backslash", `ends with \`, []string{`\`}},
		{"bare bang", "Hello!", []string{"Hello!"}},
		{"bare tilde", "a ~ b", []string{"~"}},
		{"bang at end of bold", "**bold**!", []string{"bold", "!"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan []string, 1)
			go func() { done <- renderMarkdown(tc.text, 100) }()
			var lines []string
			select {
			case lines = <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("renderMarkdown(%q) did not return in 5s (parser loop?)", tc.text)
			}
			plain := stripANSI(strings.Join(lines, "\n"))
			for _, w := range tc.want {
				if !strings.Contains(plain, w) {
					t.Errorf("rendered %q, want it to contain %q", plain, w)
				}
			}
		})
	}
}

// TestFullReplyWithExclamationDoesNotFreeze: the exact response
// shape from the user's diagnostic log — three fast text chunks,
// an empty delta with finish_reason "stop", a usage-only event
// with empty choices, then [DONE] — must land whole in the
// transcript and end the turn. Before the fix the second delta
// ("! Soy **gopencode**…") froze the event loop inside the
// markdown render, so only "¡Hola" ever showed and the turn
// never ended.
func TestFullReplyWithExclamationDoesNotFreeze(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1796256231,"model":"gemini-3.1-flash-lite","choices":[{"index":0,"delta":{"content":"¡Hola"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1796256231,"model":"gemini-3.1-flash-lite","choices":[{"index":0,"delta":{"content":"! Soy **gopencode**, tu agente de programación en la terminal. Estoy"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1796256231,"model":"gemini-3.1-flash-lite","choices":[{"index":0,"delta":{"content":" listo para ayudarte con tu código, depurar errores o ejecutar comandos.\n\n¿En qué puedo ayudarte hoy?"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1796256231,"model":"gemini-3.1-flash-lite","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1796256231,"model":"gemini-3.1-flash-lite","choices":[],"usage":{"prompt_tokens":86,"completion_tokens":45,"total_tokens":131,"estimated":true}}`,
	})
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m = typeText(t, m, "Hola")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil {
		t.Fatal("submit with a provider model returned no command: the loop did not start")
	}
	ch := mm.agentChans["s1"]
	if ch == nil {
		t.Fatal("no agent event channel for the session")
	}
	// Pump the event channel the way Bubble Tea does (one Update
	// per event) until the turn ends. The pump runs in a
	// goroutine so a reintroduced render loop fails the test
	// on the timeout instead of hanging the suite.
	type pumpResult struct {
		m   Model
		err string
	}
	finished := make(chan pumpResult, 1)
	go func() {
		cur := mm
		for {
			select {
			case ev := <-ch:
				u, _ := cur.Update(agentEventMsg{ev: ev})
				cur = u.(Model)
				if ev.kind == "done" || ev.kind == "error" || ev.kind == "cancelled" {
					finished <- pumpResult{m: cur}
					return
				}
			case <-time.After(10 * time.Second):
				finished <- pumpResult{err: "no terminal event within 10s (event loop stuck?)"}
				return
			}
		}
	}()
	var final Model
	select {
	case r := <-finished:
		if r.err != "" {
			t.Fatal(r.err)
		}
		final = r.m
	case <-time.After(15 * time.Second):
		t.Fatal("pump did not finish within 15s")
	}
	if final.cur().running {
		t.Error("session is still running after the done event")
	}
	var body string
	for _, msg := range final.cur().messages {
		if msg.Role == "assistant" {
			body = msg.Body
		}
	}
	want := "¡Hola! Soy **gopencode**, tu agente de programación en la terminal. Estoy listo para ayudarte con tu código, depurar errores o ejecutar comandos.\n\n¿En qué puedo ayudarte hoy?"
	if body != want {
		t.Errorf("assistant body = %q, want the full reply %q", body, want)
	}
	if view := stripANSI(final.View()); strings.Contains(view, "Thinking") {
		t.Errorf("view still shows the busy strip after the turn ended:\n%s", view)
	}
	if view := stripANSI(final.View()); !strings.Contains(view, "¿En qué puedo ayudarte hoy?") {
		t.Errorf("view does not show the end of the reply:\n%s", view)
	}
}
