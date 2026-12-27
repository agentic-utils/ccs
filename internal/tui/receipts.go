package tui

import (
	"slices"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// An acknowledgement names one send, even after the session has started
// a second one. Only the latest send owns the status line. Refused text
// and attachments still belong to the original session.
type socketSend struct {
	session  string
	prior    int
	started  time.Time
	finished bool
	early    sessions.ReceiptMsg
	draft    string
	images   []pastedImage
}

func (m *model) startSocketSend(id, kind string) string {
	if kind != "" {
		return ""
	}
	if m.socketSends == nil {
		m.socketSends = make(map[string]*socketSend)
		m.latestSocket = make(map[string]string)
	}
	// A session can accept a message silently, without ever replying. Bound
	// the history retained for late receipts even if the transcript is gone.
	const maxAttempts = 128
	if len(m.socketSends) >= maxAttempts {
		var oldest string
		for key, a := range m.socketSends {
			if oldest == "" || a.started.Before(m.socketSends[oldest].started) {
				oldest = key
			}
		}
		m.forgetSocket(oldest)
	}
	at := 0
	for i := range m.items {
		if c := &m.items[i].conv; c.SessionID == id {
			at = len(c.Messages)
			break
		}
	}
	key := sessions.NewMessageID()
	m.socketSends[key] = &socketSend{session: id, prior: at, started: time.Now()}
	m.latestSocket[id] = key
	return key
}

// Slash and shell commands have their own status. A late socket refusal
// can still return text, but it must not overwrite that status.
func (m *model) leaveSocketStatus(id string) {
	if m.latestSocket[id] != "" {
		delete(m.latestSocket, id)
		delete(m.held, id)
		delete(m.pending, id)
		delete(m.sentAt, id)
	}
}

func (m *model) forgetSocket(key string) {
	if a := m.socketSends[key]; a != nil {
		if m.latestSocket[a.session] == key {
			delete(m.latestSocket, a.session)
		}
		delete(m.socketSends, key)
		sessions.SentMsgs.Delete(key)
	}
}

func (m *model) finishSocketSend(done sendDoneMsg) {
	a := m.socketSends[done.msgID]
	if a == nil || a.session != done.id {
		return
	}
	// Typed text, a failed dial or a missing inbox cannot have a receipt.
	if _, registered := sessions.SentMsgs.Load(done.msgID); !registered {
		m.forgetSocket(done.msgID)
		return
	}
	if !done.keepDraft {
		a.draft = done.text
		a.images = done.images
	}
	a.finished = true
	if a.early.Status != "" {
		m.applyReceipt(a.early)
	}
}

func (m *model) recoverSocketDraft(a *socketSend) string {
	if a.draft == "" {
		return ""
	}
	if len(a.images) > 0 {
		if m.pasted == nil {
			m.pasted = map[string]*sessionImages{}
		}
		box := m.pasted[a.session]
		if box == nil {
			box = &sessionImages{}
			m.pasted[a.session] = box
		}
		for _, img := range a.images {
			if !slices.Contains(box.images, img) {
				box.images = append(box.images, img)
			}
			box.next = max(box.next, img.n+1)
		}
	}
	return m.giveBack(a.session, a.draft)
}
