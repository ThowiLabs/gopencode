package tui

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/image"
)

// inboxItem is one queued message: the text plus any images
// attached to it (vision), delivered together as a new turn.
type inboxItem struct {
	text   string
	images []image.AttachedImage
}

// Inbox / steer queue (opencode's session inbox, phase 2 part 2).
//
// While a turn runs in a session the composer stays live: a
// message sent then is not lost and does not interrupt the turn —
// it is queued in the session's inbox (Session.inbox) and, when
// the turn ends cleanly (the "done" handler in agent.go), it is
// delivered as a steer: a new turn starts in the SAME session
// with that message, after the finished turn's footer and save.
// Cancelling the turn (esc twice) discards the queue with it.
//
// The queue is per session, in memory only: it holds input the
// user has not seen answered yet, not transcript — nothing in it
// is persisted, and a queued message that never gets a turn is
// simply gone when the app closes (like ocd's in-memory inbox).

// stage1EchoReply is the stage-1 answer for a message whose
// session model has no provider to call (submit() in model.go
// uses the same text for a first message).
const stage1EchoReply = "Stage 1 skeleton: no model is called. This message is only echoed into the conversation as a sample."

// enqueueInbox queues a message sent while a turn runs in the
// session. The caller clears the composer; the message is
// delivered by deliverInbox when the turn ends. Images attached
// to the message ride along with it.
func (m *Model) enqueueInbox(s *Session, text string, imgs []image.AttachedImage) {
	s.inbox = append(s.inbox, inboxItem{text: text, images: imgs})
}

// discardInbox drops a session's queued messages: cancelling a
// turn (esc twice) discards its queue with it.
func (m *Model) discardInbox(s *Session) {
	s.inbox = nil
}

// deliverInbox starts the next turn for a session whose inbox
// holds a queued message: the first queued message is appended
// as a user message and a new turn starts in the same session,
// so the finished turn keeps its footer and its save. It returns
// the command that waits for the new turn's events, or nil when
// the queue is empty or the session is already running.
//
// With no provider for the session's model the turn is answered
// by the stage-1 echo synchronously (like submit does), so the
// next queued message is delivered right away in the same call.
func (m *Model) deliverInbox(s *Session) tea.Cmd {
	for len(s.inbox) > 0 {
		if s.running {
			return nil
		}
		item := s.inbox[0]
		s.inbox = s.inbox[1:]
		m.appendToSession(s, Message{Role: "user", Body: item.text, Images: item.images})
		if cmd := m.startAgentLoopFor(s, m.permMode); cmd != nil {
			return cmd
		}
		m.appendToSession(s, Message{Role: "assistant", Body: stage1EchoReply})
		m.appendToSession(s, Message{Role: "footer", Body: m.modelNameFor(s)})
		m.persistSession(s)
	}
	return nil
}

// queuedLabel is the inbox indicator for the status strip ("1
// queued", "3 queued"), or "" when the active session has
// nothing queued.
func (m Model) queuedLabel() string {
	n := len(m.cur().inbox)
	if n == 0 {
		return ""
	}
	if n == 1 {
		return "1 queued"
	}
	return fmt.Sprintf("%d queued", n)
}
