package tui

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ============================================================================
// Notifications (^T R, ring): when a live session starts waiting on a menu or
// prompt, or asks something, while you're away from ccs, the terminal is
// asked to notify you (OSC 9, which iTerm2 and others show as a system
// notification; in tmux wrapped for passthrough) and rings its bell, so tmux
// marks the window. Optionally a macOS notification as well. Once per wait,
// keyed as auto-focus is (the session and its statusUpdatedAt), and kept
// across restarts (notifyRecordPath).
// ============================================================================

// Notification modes, saved as settings.Notify.
const (
	notifyOff      = ""         // nothing
	notifyTerminal = "terminal" // OSC 9 and a bell
	notifyMac      = "mac"      // the terminal's, plus a macOS notification
)

// notifyModes is the order ^T R steps through.
var notifyModes = []string{notifyOff, notifyTerminal, notifyMac}

// notifyMaxRunes caps the question's line in a notification.
const notifyMaxRunes = 100

// notifyTimeout is how long osascript may take.
const notifyTimeout = 5 * time.Second

// notifyWrite sends a sequence to the terminal (stubbed in tests), as osc52
// does.
var notifyWrite = func(seq string) { os.Stdout.WriteString(seq) }

// notifyScript shows argv's title and text as a macOS notification. The text
// only ever reaches osascript as an argument, never inside the script.
var notifyScript = []string{
	"-e", "on run argv",
	"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
	"-e", "end run",
}

// notifyMacRun shows a macOS notification (stubbed in tests).
var notifyMacRun = func(title, text string) error {
	args := append(slices.Clone(notifyScript), title, text)
	_, err := proc.RunBounded(notifyTimeout, nil, "osascript", args...)
	return err
}

// osc9 is title and text as a terminal notification, wrapped for tmux's
// passthrough when in tmux, then a bell outside the wrapper so tmux itself
// sees it and marks the window. The text is one line with no control
// characters, so it can't end the sequence early; "ccs: " first keeps it
// from reading as OSC 9's "4;" progress form.
func osc9(title, text string) string {
	body := "ccs: " + title
	if text != "" {
		body += ": " + text
	}
	seq := "\033]9;" + body + "\a"
	if os.Getenv("TMUX") != "" {
		seq = "\033Ptmux;" + strings.ReplaceAll(seq, "\033", "\033\033") + "\033\\"
	}
	return seq + "\a"
}

// notifyLine is s cleaned, on one line, and cut to max runes.
func notifyLine(s string, max int) string {
	s = strings.Join(strings.Fields(transcript.CleanText(s)), " ")
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max-1])) + "…"
	}
	return s
}

// firstLine is s's first line that isn't blank.
func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// lastLine is s's last line that isn't blank: where an asked question is.
func lastLine(s string) string {
	ls := strings.Split(s, "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(ls[i]); l != "" {
			return l
		}
	}
	return ""
}

// notifyText is what a notification of id's wait says: the session's name
// and the question's first line.
func (m model) notifyText(id string, conv transcript.Conversation, signal int) (title, text string) {
	title = m.chatStatus[id].Name
	if title == "" {
		title = transcript.GetTopic(conv)
	}
	title = notifyLine(title, notifyMaxRunes/2) + " needs you"
	switch signal {
	case waitPrompt:
		text = firstLine(conv.PendingAsk())
		if text == "" {
			text = m.chatStatus[id].WaitingFor
			if text == sessions.ApprovalProbably {
				title = strings.TrimSuffix(title, " needs you") + " may need you"
			}
		}
	case waitAsked:
		if n := lastSaid(conv.Messages); n >= 0 {
			text = lastLine(conv.Messages[n].Text)
		}
	}
	return title, notifyLine(text, notifyMaxRunes)
}

// notifyAway: you're away from ccs, so a wait is news. ccs isn't the
// focused terminal, or no key has been pressed in it for autoFocusIdle.
func (m model) notifyAway() bool {
	return m.blurred || time.Since(m.lastKeyAt) >= autoFocusIdle
}

// notification is one to send.
type notification struct{ title, text string }

// notifyCmd, from each live tick, notifies of each session that started
// waiting on you since the last: once per wait, only while you're away (a
// wait that comes up while you type is notified once you stop, if it's still
// there). Never headless runs or subagents.
func (m *model) notifyCmd() tea.Cmd {
	if m.notify == notifyOff || !m.notifyAway() {
		return nil
	}
	if m.notifyHandled == nil {
		m.notifyHandled = map[string]time.Time{}
	}
	ids := make([]string, 0, len(m.chatStatus))
	for id := range m.chatStatus {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []notification
	for _, id := range ids {
		st := m.chatStatus[id]
		if h, ok := m.notifyHandled[id]; ok && h.Equal(st.Since) {
			continue
		}
		i, ok := m.itemAt(id)
		if !ok {
			continue // not listed yet, so neither headless nor a subagent can be ruled out
		}
		conv := m.items[i].conv
		if conv.Headless() || conv.Kind == transcript.KindSubagent {
			continue
		}
		signal := m.waitSignal(conv)
		if signal == waitNone {
			continue
		}
		m.notifyHandled[id] = st.Since
		title, text := m.notifyText(id, conv, signal)
		out = append(out, notification{title, text})
		stats.Record("tui.notify_sent", stats.Auto)
		state.LogActivity("notify: %s: %s", title, text)
	}
	if len(out) == 0 {
		return nil
	}
	m.saveNotifyRecord()
	mac := m.notify == notifyMac
	return func() tea.Msg {
		for _, n := range out {
			notifyWrite(osc9(n.title, n.text))
			if mac {
				if err := notifyMacRun(n.title, n.text); err != nil {
					state.LogActivity("notify: macOS notification failed: %v", err)
				}
			}
		}
		return nil
	}
}

// markNotified records every wait now on screen as dealt with, so turning
// notifications on doesn't announce what you can already see.
func (m *model) markNotified() {
	m.notifyHandled = map[string]time.Time{}
	for id, st := range m.chatStatus {
		m.notifyHandled[id] = st.Since
	}
	m.saveNotifyRecord()
}

// notifyKey (^T R) steps off → terminal → terminal and macOS → off.
func (m *model) notifyKey() {
	i := slices.Index(notifyModes, m.notify)
	m.notify = notifyModes[(i+1)%len(notifyModes)]
	saveSettings(m.settings())
	state.LogActivity("notify: %s", cmp.Or(m.notify, "off"))
	switch m.notify {
	case notifyOff:
		stats.Record("tui.notify_off", stats.Key)
		m.note("Notifications off (^T R turns them on)")
	case notifyTerminal:
		stats.Record("tui.notify_terminal", stats.Key)
		m.markNotified()
		m.note("Notifications on: the terminal's own, when a session waits on you while you're away (^T R again adds macOS's)")
	case notifyMac:
		stats.Record("tui.notify_mac", stats.Key)
		m.note("Notifications on: the terminal's and macOS's (^T R again turns them off)")
	}
}

// notifyToggle is the header's ^T R toggle, shown while it's on.
func (m model) notifyToggle() string {
	switch m.notify {
	case notifyTerminal:
		return "\033[1m^T R\033[22m notify: \033[32mterminal\033[90m"
	case notifyMac:
		return "\033[1m^T R\033[22m notify: \033[32mterminal+mac\033[90m"
	}
	return toggleHint("^T R", "notify", false)
}

// notifyRecordPath keeps the waits notified of, so a restart (an update, a
// crash) doesn't notify of them again.
var notifyRecordPath = func() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "ccs", "notify.json")
}()

// loadNotifyRecord reads it; nil when there's none.
func loadNotifyRecord() map[string]time.Time {
	var handled map[string]time.Time
	data, err := os.ReadFile(notifyRecordPath)
	if err != nil || json.Unmarshal(data, &handled) != nil {
		return nil
	}
	return handled
}

// saveNotifyRecord writes the waits still open that were notified of (a new
// wait has a new statusUpdatedAt, so the rest can't come back).
func (m *model) saveNotifyRecord() {
	open := map[string]time.Time{}
	for id, since := range m.notifyHandled {
		if st, ok := m.chatStatus[id]; ok && st.Since.Equal(since) {
			open[id] = since
		}
	}
	data, _ := json.Marshal(open)
	if os.MkdirAll(filepath.Dir(notifyRecordPath), 0o700) != nil {
		return
	}
	tmp := notifyRecordPath + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		os.Rename(tmp, notifyRecordPath)
	}
}
