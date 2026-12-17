package tui

// Tests for question multi-select (multiple: true): the handler
// accepts it and returns the picks joined with ", " in opencode's
// format, and the dock form toggles checkboxes with space/digits
// and submits the checked set with Enter. Single-select behaviour
// is covered by TestQuestionPanel / TestQuestionModelWiring; one
// regression here pins that space does nothing there.

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// runQuestionTool starts the question tool in a goroutine and
// returns the ask the handler sent through the session gate plus a
// wait func for the tool result.
func runQuestionTool(t *testing.T, session, args string) (*questionAsk, func() (ToolResult, error)) {
	t.Helper()
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession(session)
	done := make(chan struct{})
	var result ToolResult
	var runErr error
	go func() {
		defer close(done)
		result, runErr = exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: "question", Arguments: args},
		})
	}()
	gate := questionGateFor(session)
	select {
	case ask := <-gate.askCh:
		return ask, func() (ToolResult, error) {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("question handler did not return after the answer")
			}
			return result, runErr
		}
	case <-time.After(5 * time.Second):
		t.Fatal("question handler never asked through the gate")
		return nil, nil
	}
}

func TestQuestionMultiSelectGate(t *testing.T) {
	ask, wait := runQuestionTool(t, "sess-qm1",
		`{"questions":[{"question":"Which ones?","header":"Pick","multiple":true,"options":[{"label":"Alpha"},{"label":"Beta"},{"label":"Gamma"}]}]}`)
	if !ask.multiple {
		t.Error("ask.multiple = false, want true (the flag must reach the form)")
	}
	ask.reply <- questionAnswer{answer: "Alpha, Gamma"}
	result, err := wait()
	if err != nil {
		t.Fatalf("multi-select question Execute = error: %v", err)
	}
	want := `User has answered your questions: "Which ones?"="Alpha, Gamma". You can now continue with the user's answers in mind.`
	if result.Text != want {
		t.Errorf("question result = %q, want %q", result.Text, want)
	}
}

func TestQuestionMultiSelectDismissed(t *testing.T) {
	ask, wait := runQuestionTool(t, "sess-qm2",
		`{"questions":[{"question":"Which ones?","multiple":true,"options":[{"label":"Alpha"}]}]}`)
	ask.reply <- questionAnswer{dismissed: true}
	_, err := wait()
	if err == nil || !strings.Contains(err.Error(), "dismissed") {
		t.Errorf("dismissed multi-select question = %v, want a dismissal error", err)
	}
}

// openMultiForm opens a multi-select form through the model wiring
// and returns the model and the pending ask.
func openMultiForm(t *testing.T) (Model, *questionAsk) {
	t.Helper()
	m := sessionModel(t)
	ask := &questionAsk{
		header:   "Pick",
		question: "Which ones?",
		options:  []questionOption{{label: "Alpha"}, {label: "Beta"}, {label: "Gamma"}},
		multiple: true,
		reply:    make(chan questionAnswer, 1),
	}
	updated, _ := m.Update(questionAskMsg{ask: ask, sessionID: m.sessions[0].id})
	m = updated.(Model)
	if m.question == nil || !m.question.multiple {
		t.Fatal("questionAskMsg did not open a multi-select form")
	}
	return m, ask
}

func deliveredAnswer(t *testing.T, ask *questionAsk) questionAnswer {
	t.Helper()
	select {
	case ans := <-ask.reply:
		return ans
	case <-time.After(2 * time.Second):
		t.Fatal("no answer was delivered to the pending question ask")
		return questionAnswer{}
	}
}

func TestQuestionMultiSelectForm(t *testing.T) {
	m, ask := openMultiForm(t)
	view := render120x32(t, m)
	viewHas(t, view, "1. [ ] Alpha", "2. [ ] Beta", "3. [ ] Gamma",
		"4. [ ] Type your own answer", "space", "toggle", "submit", "dismiss")
	// Space checks Alpha, ↓↓ + space checks Gamma; neither submits.
	m = press(t, m, tea.KeySpace)
	if m.question == nil || !m.question.checked[0] {
		t.Fatal("space must check the highlighted option without submitting")
	}
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeySpace)
	view = render120x32(t, m)
	viewHas(t, view, "1. [✓] Alpha", "2. [ ] Beta", "3. [✓] Gamma")
	// Enter submits the checked set, joined in option order.
	m = press(t, m, tea.KeyEnter)
	if m.question != nil {
		t.Fatal("Enter must submit the checked set and close the form")
	}
	if ans := deliveredAnswer(t, ask); ans.dismissed || ans.answer != "Alpha, Gamma" {
		t.Errorf("delivered answer = %+v, want \"Alpha, Gamma\"", ans)
	}
}

func TestQuestionMultiSelectDigitsAndEmpty(t *testing.T) {
	m, ask := openMultiForm(t)
	// Enter with nothing checked does nothing: the form stays open
	// and nothing is delivered.
	m = press(t, m, tea.KeyEnter)
	if m.question == nil {
		t.Fatal("Enter with an empty set must not close the form")
	}
	select {
	case ans := <-ask.reply:
		t.Fatalf("empty-set Enter delivered %+v, want nothing", ans)
	default:
	}
	// A digit moves to that option and toggles it, no submit.
	m = typeText(t, m, "2")
	if m.question == nil || m.question.row != 1 || !m.question.checked[1] {
		t.Fatal("digit 2 must move to Beta and check it without submitting")
	}
	// The same digit again unchecks it; Enter is a no-op again.
	m = typeText(t, m, "2")
	if m.question.checked[1] {
		t.Fatal("digit 2 again must uncheck Beta")
	}
	m = press(t, m, tea.KeyEnter)
	if m.question == nil {
		t.Fatal("Enter after unchecking everything must not close the form")
	}
	m = typeText(t, m, "1")
	m = press(t, m, tea.KeyEnter)
	if ans := deliveredAnswer(t, ask); ans.dismissed || ans.answer != "Alpha" {
		t.Errorf("delivered answer = %+v, want \"Alpha\"", ans)
	}
}

func TestQuestionMultiSelectCustom(t *testing.T) {
	m, ask := openMultiForm(t)
	m = press(t, m, tea.KeySpace) // check Alpha
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown) // custom row
	m = press(t, m, tea.KeyEnter)
	if !m.question.editing {
		t.Fatal("Enter on the custom row must start editing")
	}
	m = typeText(t, m, "Delta")
	// Enter while editing commits the text into the set; the form
	// stays open with the custom row checked.
	m = press(t, m, tea.KeyEnter)
	if m.question == nil || m.question.editing || !m.question.customIn {
		t.Fatal("Enter while editing must commit the custom text and stay open")
	}
	view := render120x32(t, m)
	viewHas(t, view, "1. [✓] Alpha", "4. [✓] Delta")
	// Enter on an option row submits checked options + custom text.
	m = press(t, m, tea.KeyUp)
	m = press(t, m, tea.KeyEnter)
	if m.question != nil {
		t.Fatal("Enter must submit and close the form")
	}
	if ans := deliveredAnswer(t, ask); ans.dismissed || ans.answer != "Alpha, Delta" {
		t.Errorf("delivered answer = %+v, want \"Alpha, Delta\"", ans)
	}
}

func TestQuestionMultiSelectEscDismiss(t *testing.T) {
	m, ask := openMultiForm(t)
	m = press(t, m, tea.KeySpace)
	m = press(t, m, tea.KeyEsc)
	if m.question != nil {
		t.Fatal("esc must close the multi-select form")
	}
	if ans := deliveredAnswer(t, ask); !ans.dismissed {
		t.Errorf("delivered answer = %+v, want a dismissal", ans)
	}
}

// TestQuestionSingleSelectSpaceIgnored pins the single-select
// regression: space neither checks nor submits there.
func TestQuestionSingleSelectSpaceIgnored(t *testing.T) {
	m := sessionModel(t)
	ask := &questionAsk{
		question: "Which?",
		options:  []questionOption{{label: "Alpha"}, {label: "Beta"}},
		reply:    make(chan questionAnswer, 1),
	}
	updated, _ := m.Update(questionAskMsg{ask: ask, sessionID: m.sessions[0].id})
	m = updated.(Model)
	m = press(t, m, tea.KeySpace)
	if m.question == nil || m.question.row != 0 {
		t.Fatal("space in single-select must do nothing")
	}
	view := render120x32(t, m)
	if strings.Contains(stripANSI(view), "[ ]") || strings.Contains(stripANSI(view), "toggle") {
		t.Error("single-select form must not render checkboxes or the toggle hint")
	}
	m = press(t, m, tea.KeyEnter)
	if ans := deliveredAnswer(t, ask); ans.dismissed || ans.answer != "Alpha" {
		t.Errorf("delivered answer = %+v, want \"Alpha\"", ans)
	}
}
