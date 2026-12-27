package tui

import (
	"cmp"
	"errors"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// sendBack is ^X B on a decision (the ^T D screen's or the ^O tab's): what
// the user would rather have, typed while the popup shows who gets it and
// the message as they will read it. Enter sends, Esc drops it. Only once
// it's sent is it saved, and the old decision marked changed.
type sendBack struct {
	d       decisions.Decision
	box     textinput.Model
	to      string // the session id it goes to
	sending bool
	note    string // why it wasn't sent
}

// backDoneMsg is how sending one back went.
type backDoneMsg struct {
	id, name, wire string // who it went to, and the message
	note           string
	err            error // of the sending
	saveErr        error // sent, but not kept
	uncertain      *backCorrection
}

// An uncertain send remains attached to the same Codex attempt until
// its input arrives or the process exits. Only the UI changes these flags.
type backCorrection struct {
	old             decisions.Decision
	to              decisions.Recipient
	words, name     string
	arrived, saving bool
}

type backSavedMsg struct {
	id, name string
	err      error
	read     decisionsMsg
}

// A live tick can confirm several messages, even on other screens.
// Save outside Update and keep the resend guard through the write.
func (m *model) backSaveCmd() tea.Cmd {
	if len(m.backWaiting) == 0 {
		return nil
	}
	var work []tea.Cmd
	for id, c := range m.backWaiting {
		if !c.arrived || c.saving {
			continue
		}
		c.saving = true
		correction, read := *c, m.decisionsCmd()
		work = append(work, func() tea.Msg {
			err := decisions.SendBack(correction.old, correction.to, correction.words, time.Now())
			fresh, _ := read().(decisionsMsg)
			return backSavedMsg{id, correction.name, err, fresh}
		})
	}
	return tea.Batch(work...)
}

// deliverBack sends as the message box does, as the user; stubbed in tests.
// Decision corrections have their own delivery state. A receipt for one
// must never edit the session's chat status.
var deliverBack = func(kind string, target sessions.LiveSession, id, name, text string) (string, error) {
	return deliverTo(kind, target, id, name, text, "")
}

// startBack opens the popup on d, or says why it can't.
func (m *model) startBack(d decisions.Decision) string {
	if d.ChangedBy != "" {
		return "this one was changed already: send back the newer one"
	}
	if c := m.backWaiting[d.ID]; c != nil {
		if c.arrived {
			return "delivered to " + c.name + " · saving your decision"
		}
		return "waiting for delivery to " + c.name + " · check its tab"
	}
	to := m.backTo(d)
	if to == "" {
		return "nobody to send it to: " + cmp.Or(d.Session, "its session") + " isn't running, nor any above it"
	}
	in := newTextBox()
	in.Placeholder = "what you'd rather have"
	in.CharLimit = 1000
	in.Focus()
	m.formRevision++
	m.formTyping = webTyping{}
	m.back = &sendBack{d: d, box: in, to: to}
	return ""
}

// backTo is the running session a change to d goes to: the one that made it
// (after a /clear, the one with its name), else the nearest one above it,
// else the orchestrator; "" for none.
func (m *model) backTo(d decisions.Decision) string {
	if d.SessionID != "" && m.live[d.SessionID] {
		return d.SessionID
	}
	if d.Session != "" {
		for _, it := range m.items {
			if m.live[it.conv.SessionID] && it.conv.Kind != transcript.KindSubagent && m.sessionName(it.conv) == d.Session {
				return it.conv.SessionID
			}
		}
	}
	parents := m.launchParents()
	seen := map[string]bool{}
	for id := parents[d.SessionID]; id != "" && !seen[id]; id = parents[id] {
		if seen[id] = true; m.live[id] {
			return id
		}
	}
	if m.orchID != "" && m.live[m.orchID] {
		return m.orchID
	}
	return ""
}

// backName is session id's name, and whether it's the one that made d.
func (m model) backName(id string, d decisions.Decision) (name string, own bool) {
	if i, ok := m.itemAt(id); ok {
		name = m.sessionName(m.items[i].conv)
	}
	return name, id == d.SessionID || d.Session != "" && name == d.Session
}

// backText is the message, in one line so it can be typed: what was decided
// and what the user would rather have, in their words.
func backText(d decisions.Decision, words string, own bool) string {
	var s string
	if !own {
		s = cmp.Or(d.Session, "The session that asked") + " isn't running any more, so this is for you. "
	}
	switch {
	case d.By == decisions.ByUser:
		s += "I've changed my mind. I had decided: "
	case own:
		s += "You decided: "
	default:
		s += "It decided: "
	}
	line := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	what := `"` + line(d.Title) + `"`
	if d.Question != "" { // the title can be a few words of a long answer
		what = `"` + line(cmp.Or(strings.Join(d.Chosen(), "; "), d.Title)) + `", to the question "` + line(d.Question) + `"`
	}
	return s + what + ". I'd rather have this instead: " + line(words)
}

func (m model) backKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	b := m.back
	if k == "ctrl+c" && !b.sending {
		m.quitting = true
		return m, tea.Quit
	}
	if b.sending || isChord(k) {
		return m, nil // an outcome is on its way; or another chord
	}
	b.note = ""
	switch k {
	case "esc":
		m.back = nil
	case "enter":
		return m, m.sendItBack()
	default:
		var cmd tea.Cmd
		b.box, cmd = editKey(b.box, msg)
		return m, cmd
	}
	return m, nil
}

// sendItBack sends the message, then saves the new decision.
func (m *model) sendItBack() tea.Cmd {
	b := m.back
	words := strings.TrimSpace(b.box.Value())
	if words == "" {
		b.note = "say what you'd rather have, or esc to drop it"
		return nil
	}
	if m.sending {
		b.note = "still sending the last message: enter again in a moment"
		return nil
	}
	if to := m.backTo(b.d); to != b.to { // it stopped, or came back, while they typed
		if b.to = to; to == "" {
			b.to, b.note = "", "nobody it could go to is running any more"
		} else {
			b.note = "it goes to another session now: check, then enter again"
		}
		return nil
	}
	i, ok := m.itemAt(b.to)
	if !ok {
		b.note = "that session isn't in the list any more"
		return nil
	}
	conv, d := m.items[i].conv, b.d
	name, own := m.backName(b.to, d)
	id, wire := b.to, backText(d, words, own)
	to := decisions.Recipient{Session: d.Session, SessionID: id, Agent: cmp.Or(conv.Kind, "claude"), Cwd: conv.Cwd}
	if !own {
		to.Session = name
	}
	target := m.messageTarget(id)
	m.beginSend(id, conv.Kind, wire)
	b.sending = true
	stats.Record("tui.decision_back", stats.Key)
	return func() (msg tea.Msg) {
		done := backDoneMsg{id: id, name: name, wire: wire}
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				done.note, done.err = "✗ Internal error, logged to "+transcript.WorkerPanicLog(), errors.New("panic")
				msg = done
			}
		}()
		if done.note, done.err = deliverBack(conv.Kind, target, id, name, wire); done.err == nil {
			done.saveErr = decisions.SendBack(d, to, words, time.Now())
		} else if conv.Kind == transcript.KindCodex && (errors.Is(done.err, sessions.ErrQueueUnconfirmed) || errors.Is(done.err, sessions.ErrTypingUnconfirmed)) {
			done.uncertain = &backCorrection{old: d, to: to, words: words, name: name}
		}
		return done
	}
}

// applyBack shows how it went: sent, on whatever it was sent from; not
// sent, in the popup, with what they typed still there.
func (m model) applyBack(msg backDoneMsg) (tea.Model, tea.Cmd) {
	// Attach before sendDoneMsg consumes a receipt that beat the command.
	if c, q := msg.uncertain, m.codexPending[msg.id]; c != nil && len(q) > 0 && !q[len(q)-1].finished {
		if m.backWaiting == nil {
			m.backWaiting = make(map[string]*backCorrection)
		}
		m.backWaiting[c.old.ID] = c
		q[len(q)-1].correction = c
		if m.back != nil && m.back.d.ID == c.old.ID {
			m.back = nil
			m.backNote = "delivery to " + msg.name + " unconfirmed · waiting for receipt"
		}
	}
	res, cmd := m.Update(sendDoneMsg{id: msg.id, note: msg.note, err: msg.err, text: msg.wire, keepDraft: true}) // its message box follows the delivery
	m = res.(model)
	if m.back == nil {
		return m, cmd
	}
	m.back.sending = false
	if msg.err != nil {
		m.back.note = msg.note
		state.LogActivity("decisions: one not sent back to %s: %v", msg.name, msg.err)
		return m, cmd
	}
	m.back = nil
	m.noteCorrection(msg.name, msg.saveErr)
	return m, tea.Batch(cmd, m.decisionsCmd())
}

func (m *model) noteCorrection(name string, err error) {
	m.backNote = "sent to " + name + ", and saved as your decision"
	if err != nil {
		m.backNote = "sent to " + name + ", but not saved: " + transcript.CleanText(err.Error())
	}
	state.LogActivity("decisions: one sent back to %s (saved: %v)", name, err == nil)
}

// backPopup is the popup: the decision, the box, who gets it and the
// message. The message is cut to the rows there are; the box above has the
// words in full.
func (m model) backPopup() string {
	b := m.back
	w := max(min(m.width-4, 96), 20)
	dim := func(s string) string { return "\033[90m" + s + "\033[0m" }
	lines := []string{"\033[1mmessage session\033[0m", ""}
	for _, l := range wrapPlain(b.d.Title, w) {
		lines = append(lines, l)
	}
	lines = append(lines, dim(ansi.Truncate("decided by "+b.d.Who(), w, "…")), "")
	lines = append(lines, fieldRows("› ", []rune(b.box.Value()), b.box.Position(), b.box.Placeholder, w, !b.sending)...)
	lines = append(lines, "")
	name, own := m.backName(b.to, b.d)
	to := "nobody: none of the sessions it could go to is running"
	if b.to != "" {
		to = name
		if !own {
			to += " (" + cmp.Or(b.d.Session, "the one that asked") + " isn't running)"
		}
	}
	for i, l := range wrapPlain(to, w-9) {
		lines = append(lines, dim(padRight([]string{"To", ""}[min(i, 1)], 9))+l)
	}
	foot := []string{"", dim(hints(keyEnter, "send", keyEsc, "drop it"))}
	if b.sending {
		foot[1] = dim("sending…")
	}
	if b.note != "" {
		var note []string
		for _, l := range wrapPlain(b.note, w) {
			note = append(note, "\033[33m"+l+"\033[0m")
		}
		foot = append(append([]string{""}, note...), foot...)
	}
	words := b.box.Value()
	if strings.TrimSpace(words) == "" {
		words = "…"
	}
	text := wrapPlain(backText(b.d, words, own), w-9)
	if room := max(m.height-2-len(lines)-len(foot), 1); len(text) > room {
		text = text[:room]
		text[room-1] = ansi.Truncate(text[room-1], w-10, "") + "…"
	}
	for i, l := range text {
		lines = append(lines, dim(padRight([]string{"Message", ""}[min(i, 1)], 9))+l)
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(palAccent).Padding(0, 1).Width(w + 2).
		Render(strings.Join(append(lines, foot...), "\n"))
}
