package tui

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

func (m model) hasWebForm() bool { return m.launchStep > 0 || m.back != nil }

// The same form can open on the session list or in Needs You. Bind action
// keys to the text, cursor and recipient shown. A failed send also requires
// a fresh frame, even if the recipient and the message stayed the same.
func (m model) webFormFocus(base string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %d", base, m.formRevision)
	if b := m.back; b != nil {
		name, own := m.backName(b.to, b.d)
		target := m.messageTarget(b.to)
		fmt.Fprintf(h, " back %q %q %q %t %d %q %t %t %t %q %d", b.d.ID, b.to, name, own, target.PID, target.Start, target.Unverified, b.sending, m.sending, b.box.Value(), b.box.Position())
	} else {
		fmt.Fprintf(h, " launch %d %q %q %q %q %d", m.launchStep, m.launchAgentNow().id, m.launchCwd, m.launchName, m.launchInput.Value(), m.launchInput.Position())
	}
	prefix := m.formTyping.prefix
	if strings.HasPrefix(base, "list:") {
		prefix = "list:" + prefix
	}
	return fmt.Sprintf("%sform:%x", prefix, h.Sum(nil)[:16])
}

func (m model) formEditing() bool {
	return m.launchStep > 1 || m.back != nil && !m.back.sending
}

// Only edits from the same page may follow a previous edit before the
// next frame arrives. A terminal edit, a different reader or a changed
// target ends this sequence. An action always needs the current frame.
func (m *model) noteFormTyping(w webKeyMsg, before string) {
	b := &m.formTyping
	if !m.formEditing() || w.reader == "" || w.after != "" || before == "" || !webEditKey(w.key) {
		*b = webTyping{}
		return
	}
	if b.reader != w.reader || b.current != before {
		sum := sha256.Sum256([]byte(before))
		*b = webTyping{reader: w.reader, source: before, prefix: fmt.Sprintf("edit:%x:", sum[:16])}
	}
	if m.prScr != nil {
		b.current = m.webFocus()
	} else {
		b.current = m.webListFocus()
	}
}

func (m model) formContinues(w webKeyMsg, current string) bool {
	b := m.formTyping
	return m.formEditing() && w.reader != "" && w.reader == b.reader && w.after == "" && webEditKey(w.key) && b.current == current &&
		(w.focus == b.source || b.prefix != "" && strings.HasPrefix(strings.TrimPrefix(w.focus, "list:"), b.prefix))
}
