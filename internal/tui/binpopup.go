package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The bin (^T Z): what was deleted, and the originals of what was shrunk,
// while they are kept. Enter brings the highlighted one back, as ^Z does soon
// after. Nothing here deletes for good: ccs bin empty does.

// binPopup is the open popup.
type binPopup struct {
	entries     []transcript.BinEntry
	read        bool // entries (or err) are in
	err         error
	input       textinput.Model
	cursor, top int
}

type binReadMsg struct {
	entries []transcript.BinEntry
	err     error
}

// openBin opens the popup and reads the bin off the UI goroutine.
func (m *model) openBin() tea.Cmd {
	stats.Record("tui.bin", stats.Key)
	m.helpOpen = false
	in := newTextBox()
	in.Prompt = "› "
	in.Placeholder = "type to filter"
	in.Cursor.SetMode(cursor.CursorStatic)
	in.Focus()
	m.binPop = &binPopup{input: in}
	return func() tea.Msg {
		entries, err := transcript.Bin()
		return binReadMsg{entries, err}
	}
}

func (m *model) applyBinRead(msg binReadMsg) {
	if m.binPop != nil {
		m.binPop.entries, m.binPop.err, m.binPop.read = msg.entries, msg.err, true
	}
}

// shown is the entries the filter leaves, by the search's word rule.
func (b *binPopup) shown() []transcript.BinEntry {
	terms := strings.Fields(strings.ToLower(b.input.Value()))
	if len(terms) == 0 {
		return b.entries
	}
	return slices.DeleteFunc(slices.Clone(b.entries), func(e transcript.BinEntry) bool {
		return !transcript.QueryMatches(strings.ToLower(e.Topic+" "+e.Cwd+" "+e.SessionID), "", terms)
	})
}

// binRows is how many entries show at once: the screen less the border, the
// title, the filter box, two blanks, the highlighted one's lines and the hints.
func (m model) binRows() int { return max(m.height-12, 3) }

// binKey handles a key while the popup is open: it owns the keyboard.
func (m model) binKey(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	b := *m.binPop
	m.binPop = &b
	shown := b.shown()
	switch k {
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "esc", "^t z":
		m.binPop = nil
		return m, nil
	case "up", "ctrl+p":
		b.move(-1, m.binRows())
	case "down", "ctrl+n":
		b.move(1, m.binRows())
	case "pgup":
		b.move(-m.binRows(), m.binRows())
	case "pgdown":
		b.move(m.binRows(), m.binRows())
	case "enter":
		if len(shown) == 0 {
			return m, nil
		}
		m.binPop = nil
		return m, m.bringBack(shown[min(b.cursor, len(shown)-1)])
	default:
		if isChord(k) { // another chord: nothing here
			return m, nil
		}
		before := b.input.Value()
		var cmd tea.Cmd
		if b.input, cmd = editKey(b.input, msg); b.input.Value() != before {
			b.cursor, b.top = 0, 0
		}
		return m, cmd
	}
	return m, nil
}

// move moves the highlight, the view of rows following.
func (b *binPopup) move(by, rows int) {
	b.cursor = max(min(b.cursor+by, len(b.shown())-1), 0)
	b.top = max(min(b.top, b.cursor), b.cursor-rows+1)
}

// binMouse is the wheel over the popup, which moves the highlight as ↑↓ do.
func (m model) binMouse(msg tea.MouseMsg) model {
	b := *m.binPop
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		b.move(-1, m.binRows())
	case tea.MouseButtonWheelDown:
		b.move(1, m.binRows())
	}
	m.binPop = &b
	return m
}

func (m model) binWindow(n int) (cur, start, end int) {
	b, rows := m.binPop, m.binRows()
	cur = min(b.cursor, max(n-1, 0))
	// A resize can change the visible rows without a cursor movement.
	start = max(min(b.top, n-rows, cur), cur-rows+1, 0)
	return cur, start, min(start+rows, n)
}

// binPopupView draws it: a row each, the latest first, then what the
// highlighted one is and how long it stays.
func (m model) binPopupView() string {
	b, width := m.binPop, m.paletteWidth()
	shown := b.shown()
	cur, start, end := m.binWindow(len(shown))
	var s strings.Builder
	s.WriteString(ansi.Truncate("\033[1mbin\033[0m \033[90m· deleted conversations, and the originals of shrunk ones", width, "…") + "\033[0m\n")
	in := fitBox(b.input, width-4)
	s.WriteString(in.View() + "\n\n")
	for i := start; i < end; i++ {
		e := shown[i]
		right := transcript.FormatAgo(e.Deleted.Format(time.RFC3339), time.Now())
		if e.Shrunk != nil {
			right = "original · " + right
		}
		topic := ansi.Truncate(strings.Join(strings.Fields(e.Topic), " "), max(width-4-ansi.StringWidth(right), 4), "…")
		pad := strings.Repeat(" ", max(width-2-ansi.StringWidth(topic)-ansi.StringWidth(right), 1))
		if i == cur {
			s.WriteString(cursorFill("› "+topic+pad+right, width, true) + "\n")
		} else {
			s.WriteString("  " + topic + pad + "\033[90m" + right + "\033[0m\n")
		}
	}
	switch {
	case b.err != nil:
		s.WriteString(strings.Join(wrapIndent("", "\033[31m", "The bin can't be read: "+transcript.CleanText(b.err.Error()), width), "\n") + "\n")
	case !b.read:
		s.WriteString("\033[90mreading…\033[0m\n")
	case len(b.entries) == 0:
		s.WriteString("\033[90mThe bin is empty\033[0m\n")
	case len(shown) == 0:
		s.WriteString("\033[90mnothing matches\033[0m\n")
	default:
		s.WriteString("\n")
		for _, l := range binDetail(shown[cur], time.Now()) {
			s.WriteString("\033[90m" + ansi.Truncate(l, width, "…") + "\033[0m\n")
		}
	}
	pairs := []string{keyEsc, "close"}
	if len(shown) > 0 {
		back := "bring it back"
		if shown[cur].Shrunk != nil {
			back = "put the original back"
		}
		pairs = []string{"↑↓", "move", keyEnter, back, keyEsc, "close"}
	}
	s.WriteString("\n" + strings.Join(wrapHints(width, pairs...), "\n"))
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1).
		Render(s.String())
	return borderBar(box, 4, len(shown), start, end-start) // under the border, the title, the filter box and a blank
}

// binDetail is where e was and how big, then how long it stays.
func binDetail(e transcript.BinEntry, now time.Time) []string {
	where := transcript.FormatBytes(e.Size)
	if e.Cwd != "" {
		where += " · " + e.Cwd
	}
	left := e.Expires().Sub(now)
	stays := fmt.Sprintf("gone for good in %d days", int(math.Ceil(left.Hours()/24)))
	if left <= 24*time.Hour {
		stays = "gone for good within a day"
	}
	if e.Shrunk != nil {
		stays += ", or sooner to save space"
	}
	return []string{where, stays}
}
