package tui

import (
	"encoding/json"
	"fmt"
	"github.com/agentic-utils/ccs/internal/sessions"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Return both the transport completion and a receipt parser for the actual
// message sent to our private test socket. Deliver either to Update first.
func socketAttemptForTest(t *testing.T, m *model, draft string) (sendDoneMsg, func(string) sessions.ReceiptMsg) {
	t.Helper()
	path, got := fakeSocket(t)
	t.Cleanup(sessions.CloseInboxes)
	pid := os.Getpid()
	file := filepath.Join(sessions.GetSessionsDir(), fmt.Sprintf("%d.json", pid))
	if err := os.WriteFile(file, []byte(fmt.Sprintf("{\"sessionId\":\"live\",\"status\":\"waiting\",\"messagingSocketPath\":%q}", path)), 0600); err != nil {
		t.Fatal(err)
	}
	m.selectSession("live")
	m.syncChatDraft()
	m.chatInput.SetValue(draft)
	cmd := m.sendLine(m.filtered[m.cursor].conv, draft, strings.TrimPrefix(draft, "!"))
	if cmd == nil {
		t.Fatal("no send")
	}
	done := cmd().(sendDoneMsg)
	if done.err != nil {
		t.Fatal(done.err)
	}
	var packet struct {
		ID string `json:"msg_id"`
	}
	if err := json.Unmarshal([]byte(<-got), &packet); err != nil || packet.ID == "" {
		t.Fatal("no outgoing ID", err)
	}
	t.Cleanup(func() { sessions.SentMsgs.Delete(packet.ID) })
	return done, func(status string) sessions.ReceiptMsg {
		r, ok := sessions.ParseReceipt([]byte(fmt.Sprintf("{\"type\":\"control\",\"action\":\"peer_message_status\",\"orig_msg_id\":%q,\"status\":%q}", packet.ID, status)))
		if !ok {
			t.Fatal("unrecognised receipt", status)
		}
		return r
	}
}

func TestSocketReceiptLateRefusalKeepsNewSend(t *testing.T) {
	m := chatModel(t)
	const id = "live"
	img := pastedImage{n: 1, path: "/tmp/synthetic.png"}
	m.pasted = map[string]*sessionImages{id: {next: 2, images: []pastedImage{img}}}
	const old = "!!earlier [Image #1]"
	a, receipt := socketAttemptForTest(t, &m, old)
	n, _ := m.Update(a)
	m = n.(model)
	m.applyReceipt(receipt("held"))
	b, _ := socketAttemptForTest(t, &m, "later")
	n, _ = m.Update(b)
	m = n.(model)
	if m.held[id] {
		t.Error("older held receipt attached to a new send")
	}
	before := m.sendNote[id]
	m.chatInput.SetValue("third")
	late := receipt("denied")
	m.applyReceipt(late)
	m.applyReceipt(late)
	if m.pending[id] != "later" || m.sendNote[id] != before || m.chatInput.Value() != "third" {
		t.Error("older denial replaced a newer message")
	}
	if !slices.Equal(m.returnedDrafts[id], []string{old}) || !slices.Contains(m.pasted[id].images, img) {
		t.Error("did not recover exactly one escaped draft with its own image")
	}
}

func TestSocketReceiptBeforeSendReturns(t *testing.T) {
	m := chatModel(t)
	a, receipt := socketAttemptForTest(t, &m, "one")
	m.applyReceipt(receipt("refused"))
	n, _ := m.Update(a)
	m = n.(model)
	if m.sending || m.chatInput.Value() != "one" || !strings.Contains(m.sendNote["live"], "didn't take it") {
		t.Error("transport completion overwrote an early refusal")
	}
}

func TestSocketReceiptOldCopyCannotConfirmNewSend(t *testing.T) {
	m := chatModel(t)
	a, _ := socketAttemptForTest(t, &m, "hi")
	n, _ := m.Update(a)
	m = n.(model)
	if m.pending["live"] != "hi" {
		t.Error("old history confirmed a new send with identical text")
	}
}

func TestSocketReceiptTerminalAndGenerated(t *testing.T) {
	for _, status := range []string{"delivered", "denied", "expired", "dropped"} {
		t.Run(status, func(t *testing.T) {
			m := chatModel(t)
			a, receipt := socketAttemptForTest(t, &m, "generated result")
			a.keepDraft = true
			decision, late := receipt(status), receipt("held")
			m.applyReceipt(decision)
			m.applyReceipt(late)
			n, _ := m.Update(a)
			m = n.(model)
			m.applyReceipt(late)
			if _, found := sessions.SentMsgs.Load(a.msgID); found || m.held["live"] || m.pending["live"] != "" || len(m.returnedDrafts) != 0 || m.chatInput.Value() != "" {
				t.Fatal("replayed terminal receipt or restored generated output")
			}
			if strings.Contains(m.sendNote["live"], "Delivered") != (status == "delivered") {
				t.Errorf("wrong outcome: %s", m.sendNote["live"])
			}
		})
	}
}

func TestSocketReceiptFollowsIdenticalSends(t *testing.T) {
	m := chatModel(t)
	a, old := socketAttemptForTest(t, &m, "repeat")
	n, _ := m.Update(a)
	m = n.(model)
	b, current := socketAttemptForTest(t, &m, "repeat")
	n, _ = m.Update(b)
	m = n.(model)
	m.applyReceipt(current("held"))
	m.applyReceipt(old("delivered"))
	if !m.held["live"] || m.pending["live"] != "repeat" || m.latestSocket["live"] != b.msgID {
		t.Fatal("first acknowledgement cleared the second message")
	}
	m.applyReceipt(current("delivered"))
	if m.held["live"] || m.pending["live"] != "" || len(m.socketSends) != 0 {
		t.Fatal("delivery did not settle")
	}
}

func TestSocketReceiptLateAfterCommand(t *testing.T) {
	m := chatModel(t)
	a, old := socketAttemptForTest(t, &m, "earlier")
	n, _ := m.Update(a)
	m = n.(model)
	m.leaveSocketStatus("live")
	m.sendNote["live"] = "typed a command"
	m.applyReceipt(old("refused"))
	if m.sendNote["live"] != "typed a command" || m.chatInput.Value() != "earlier" {
		t.Fatal("lost either the command status or the earlier draft")
	}
}
