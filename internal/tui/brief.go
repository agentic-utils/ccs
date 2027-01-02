package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const briefLifetime = 5 * time.Second

type briefExpired uint64
type briefSource int

const (
	listBrief briefSource = iota + 1
	needsBrief
	actionBrief
)

type briefNote struct {
	source briefSource
	text   string
}

type briefClock struct {
	note       briefNote
	generation briefExpired
	started    time.Time
	left       time.Duration
}

var briefTick = func(d time.Duration, gen briefExpired) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return gen })
}

// The underlying message stays in its original slot until dismissed. A wider
// browser or band can make its own decision about where to draw it.
func (m model) briefCandidate() briefNote {
	if m.prefs != nil || m.chording() || m.resizing || m.prompting() {
		return briefNote{}
	}
	if sc := m.prScr; sc != nil {
		if sc.filtering || sc.jobs != nil || sc.review != nil || sc.parkedReview != nil || m.prAsk != nil || m.prPosting != "" || m.prTelling != "" {
			return briefNote{}
		}
		if m.needs != nil && m.needs.note != "" && !m.needs.noteBad {
			return briefNote{needsBrief, m.needs.note}
		}
		if m.prActNote != "" && !m.prActBad && !strings.HasSuffix(m.prActNote, "…") && m.prActNote != m.prActBusy(m.prRow()) {
			return briefNote{actionBrief, m.prActNote}
		}
		return briefNote{}
	}
	if m.noteMsg != "" && m.noteMsg == m.errorMsg {
		return briefNote{listBrief, m.noteMsg}
	}
	return briefNote{}
}

// A note replaces freshness, then help, then the version. Leave the name,
// counts and warnings intact, or keep the entire note on its own row.
func (m model) briefLine() (string, briefNote) {
	b := m.briefCandidate()
	if b.text == "" || strings.ContainsAny(b.text, "\r\n") {
		return "", briefNote{}
	}
	label := "\033[90m" + b.text + "\033[0m"
	if b.source == listBrief && m.textInput.Value() != "" {
		prefix, hint, count := m.searchRowParts()
		prefix = strings.TrimRight(prefix, " ")
		gap := m.width - ansi.StringWidth(prefix+label+hint+count) - 3
		if gap >= 1 {
			return prefix + strings.Repeat(" ", gap) + label + "   " + hint + "\033[90m" + count + "\033[0m", b
		}
		return "", briefNote{}
	}
	var title string
	var toggles []string
	switch {
	case b.source == listBrief:
		title, toggles = m.mainHeading()
	case m.sessionScreen():
		title = m.tabRow(m.width, linksLayout{}) + m.sortLabel()
	case m.prScr != nil:
		if len(ghBackoff(time.Now())) != 0 {
			return "", briefNote{}
		}
		if m.needs != nil {
			title = m.boardHeading("needs you", m.needsCounts())
			if cue := m.questionPR(frameNow()); cue != "" {
				title += " · " + cue
			}
		} else {
			title = m.boardHeading("all your open PRs", " "+m.prScreenCount())
		}
	}
	if m.prScr != nil && !m.sessionScreen() {
		if warning := m.boardWarning(frameNow()); warning != "" {
			title += "\033[0m · " + warning
		}
	}
	title += "\033[0m · " + label
	room := m.width - ansi.StringWidth(title)
	if room < 0 {
		return "", briefNote{}
	}
	if !m.sessionScreen() {
		prefix := titlePrefix(room)
		if prefix == "" {
			return "", briefNote{}
		}
		title = prefix + title
	}
	return headerLine(m.width, title, toggles), b
}

func (m *model) dismissBrief(b briefNote) {
	switch b.source {
	case listBrief:
		m.errorMsg, m.noteMsg = "", ""
		if m.heldNoteShown && m.heldNote == b.text {
			m.heldNote, m.heldNoteShown = "", false
		}
	case needsBrief:
		m.needs.note = ""
	case actionBrief:
		m.prActNote = ""
	}
}

// The band can be much wider than the terminal that holds just the list.
func (m model) timedBrief() briefNote {
	if m.listOnly() && m.bandCols > 0 {
		m.width = m.bandCols
	}
	if m.blurred && len(m.webViews) > 0 {
		m.width = 0
	}
	for _, v := range m.webViews {
		m.width = max(m.width, v.width)
	}
	_, b := m.briefLine()
	if strings.HasPrefix(b.text, "sending to ") {
		return briefNote{}
	}
	return b
}

// Only a transition starts a timer. Invalidate outstanding ticks when the
// terminal loses focus, preserving just the unspent part of the interval.
func (m *model) syncBrief(now time.Time) tea.Cmd {
	c := &m.brief
	b := m.timedBrief()
	if b != c.note {
		*c = briefClock{note: b, generation: c.generation + 1, left: briefLifetime}
	}
	if b.text == "" {
		return nil
	}
	if m.briefPaused() {
		if !c.started.IsZero() {
			c.left = max(0, c.left-now.Sub(c.started))
			c.started = time.Time{}
			c.generation++
		}
		return nil
	}
	if !c.started.IsZero() {
		return nil
	}
	c.started = now
	return briefTick(c.left, c.generation)
}
