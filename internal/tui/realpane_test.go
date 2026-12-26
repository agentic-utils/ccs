package tui

import (
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// fakeBorrower stands in for sessions.Borrower: it records what ccs asked.
type fakeBorrower struct {
	mu       sync.Mutex
	shown    []int // each Show's pid
	focused  int
	released int
	header   []string
	band     []string
	rows     int
	bandRows int
	pane     string // what Show reports for a non-zero pid
}

func (f *fakeBorrower) Show(pid, bandRows, rows int) (sessions.BorrowState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = append(f.shown, pid)
	if pid == 0 {
		return sessions.BorrowState{}, nil
	}
	return sessions.BorrowState{Pane: f.pane, BandTTY: "/dev/ttys998", BandCol: 120, HeaderTTY: "/dev/ttys999", HeaderCol: 90}, nil
}
func (f *fakeBorrower) SetRows(part sessions.Part, n int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if part == sessions.Band {
		f.bandRows = n
	} else {
		f.rows = n
	}
	return nil
}
func (f *fakeBorrower) Draw(part sessions.Part, l []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if part == sessions.Band {
		f.band = l
	} else {
		f.header = l
	}
	return nil
}
func (f *fakeBorrower) Focus() error   { f.mu.Lock(); f.focused++; f.mu.Unlock(); return nil }
func (f *fakeBorrower) Release() error { f.mu.Lock(); f.released++; f.mu.Unlock(); return nil }

// realPaneModel is chatModel with the live session selected and a fake
// borrower, its pid known.
func realPaneModel(t *testing.T) (model, *fakeBorrower) {
	t.Helper()
	m := chatModel(t)
	for i, it := range m.filtered {
		if it.conv.SessionID == "live" {
			m.cursor = i
		}
	}
	f := &fakeBorrower{pane: "%7"}
	m.borrower = f
	old := liveSessionPIDs
	liveSessionPIDs = func() map[string]int { return map[string]int{"live": 4242} }
	t.Cleanup(func() { liveSessionPIDs = old })
	return m, f
}

// drive runs cmd and feeds every message it gives back into m, batches
// included, until none is left.
func drive(m model, cmd tea.Cmd) model {
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 && len(queue) < 50 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case nil:
		default:
			res, n := m.Update(msg)
			m = res.(model)
			queue = append(queue, n)
		}
	}
	return m
}

func TestRealPaneNeedsTmux(t *testing.T) {
	m := chatModel(t) // no borrower: not in tmux
	m, _ = useSetting(m, "p")
	if m.realPane {
		t.Fatal("^T P turned on outside tmux")
	}
	if !strings.Contains(m.errorMsg, "tmux") {
		t.Errorf("note = %q, want it to say tmux", m.errorMsg)
	}
}

func TestRealPaneBorrowsTheSelectedSession(t *testing.T) {
	m, f := realPaneModel(t)
	m, cmd := useSetting(m, "p")
	if !m.realPane {
		t.Fatal("^T P didn't turn the real pane on")
	}
	if s := loadSettings(); !s.RealPane {
		t.Error("real_pane wasn't saved")
	}
	m = drive(m, cmd)
	if len(f.shown) == 0 || f.shown[len(f.shown)-1] != 4242 {
		t.Fatalf("Show calls = %v, want the live session's pid 4242", f.shown)
	}
	if !m.paneShown() || !m.listOnly() {
		t.Fatalf("paneShown=%v listOnly=%v after the borrow", m.paneShown(), m.listOnly())
	}
	if m.chatRows() != 0 || m.chatFocus {
		t.Errorf("message box still there: rows %d focus %v", m.chatRows(), m.chatFocus)
	}
	if got := m.sidebarWidth(); got != m.width-1 {
		t.Errorf("sidebarWidth = %d, want the whole pane less the scrollbar, %d", got, m.width-1)
	}
	if strings.Contains(strip2(m.View()), "hello") || strings.Contains(strip2(m.View()), "❯ hi") {
		t.Error("ccs still draws the preview beside a borrowed pane")
	}
	f.mu.Lock()
	header := strings.Join(f.header, "\n")
	f.mu.Unlock()
	if !strings.Contains(strip2(header), "Busy one") {
		t.Errorf("header pane = %q, want the session's summary", strip2(header))
	}

	// Enter gives the session's own pane the keys.
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = drive(m, cmd)
	if f.focused != 1 {
		t.Errorf("Focus calls = %d, want 1", f.focused)
	}

	// A typed search goes back to ccs's own view.
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("busy")})
	m = drive(m, cmd)
	if f.shown[len(f.shown)-1] != 0 || m.listOnly() {
		t.Errorf("searching: Show calls %v, listOnly %v; want the pane given back", f.shown, m.listOnly())
	}
}

func TestRealPaneOffGivesItBack(t *testing.T) {
	m, f := realPaneModel(t)
	m, cmd := useSetting(m, "p")
	m = drive(m, cmd)
	if !m.listOnly() {
		t.Fatal("not borrowed")
	}
	m, cmd = useSetting(m, "p")
	m = drive(m, cmd)
	if m.realPane || m.listOnly() || f.shown[len(f.shown)-1] != 0 {
		t.Errorf("^T P off: realPane %v listOnly %v Show calls %v", m.realPane, m.listOnly(), f.shown)
	}
}

func TestRealPaneSkipsSessionsItCantBorrow(t *testing.T) {
	m, _ := realPaneModel(t)
	m.realPane = true
	for i, it := range m.filtered {
		if it.conv.SessionID == "idle" { // not running
			m.cursor = i
		}
	}
	if got := m.borrowTarget(); got != "" {
		t.Errorf("borrowTarget on a session not running = %q", got)
	}
}

// The borrowed layout reads as ccs's own screen: the band across the top has
// the title and search rows, ccs's pane the list alone, and the header pane
// the preview header with no rule of its own (tmux's border is the rule).
func TestRealPaneSplitsCCSsScreenAcrossThePanes(t *testing.T) {
	m, f := realPaneModel(t)
	m, cmd := useSetting(m, "p")
	m = drive(m, cmd)
	if !m.listOnly() {
		t.Fatal("not borrowed")
	}
	f.mu.Lock()
	band, header, bandRows, rows := strip2(strings.Join(f.band, "\n")), f.header, f.bandRows, f.rows
	f.mu.Unlock()
	if !strings.Contains(band, "ccs") || !strings.Contains(band, "coding cli sessions") {
		t.Errorf("band = %q, want ccs's title row", band)
	}
	if !strings.Contains(band, "/") || len(strings.Split(band, "\n")) < 2 {
		t.Errorf("band = %q, want the search row under the title", band)
	}
	if bandRows != len(f.band) || rows != len(header) {
		t.Errorf("rows set band %d header %d, drawn %d and %d", bandRows, rows, len(f.band), len(header))
	}
	for _, l := range header {
		if strings.Contains(l, "───") || strings.TrimSpace(strip2(l)) == "" {
			t.Errorf("header pane line %q: want no rule or blank line", strip2(l))
		}
	}
	view := strip2(m.drawView())
	if strings.Contains(view, "coding cli sessions") || strings.Contains(view, "──┬") {
		t.Errorf("ccs's pane = %q, want the list alone", view)
	}
	if !strings.Contains(view, "Busy one") {
		t.Errorf("ccs's pane = %q, want the list", view)
	}
	if top, h, _ := m.listLayout(); top != 0 || h != m.height {
		t.Errorf("listLayout = %d, %d; want the list from row 0, all %d rows", top, h, m.height)
	}
}

// A chord's hint beside a borrowed pane is wrapped to the band's width and
// drawn whole in the band, which grows for it and shrinks back after: ccs's
// own pane is only the narrow list, so nothing is drawn over it.
func TestRealPaneChordHintFillsTheBand(t *testing.T) {
	for _, c := range []struct {
		name  string
		key   tea.KeyType
		pairs []string
	}{{"^T", tea.KeyCtrlT, chordTPairs}, {"^X", tea.KeyCtrlX, chordXPairs}} {
		t.Run(c.name, func(t *testing.T) {
			m, f := realPaneModel(t)
			m, cmd := useSetting(m, "p")
			m = drive(m, cmd)
			if !m.paneShown() {
				t.Fatal("not borrowed")
			}
			m.width, m.bandCols = 34, 60 // the list's narrow pane under a band too narrow for the hint in two rows
			m, cmd = key(m, tea.KeyMsg{Type: c.key})
			m = drive(m, cmd)
			f.mu.Lock()
			band, rows := append([]string(nil), f.band...), f.bandRows
			f.mu.Unlock()
			if len(band) < 3 || rows != len(band) {
				t.Fatalf("band drawn %d rows, set to %d; want more than 2, one per row drawn", len(band), rows)
			}
			text := strip2(strings.Join(band, "\n"))
			for i := 0; i+1 < len(c.pairs); i += 2 {
				if want := c.pairs[i] + " " + c.pairs[i+1]; !strings.Contains(text, want) {
					t.Errorf("band = %q, want %q", text, want)
				}
			}
			for _, l := range band {
				if w := ansi.StringWidth(l); w > 60 {
					t.Errorf("band row %q is %d wide, want at most the band's 60", strip2(l), w)
				}
			}
			view := strip2(m.drawView())
			last := c.pairs[len(c.pairs)-1]
			if strings.Contains(view, last) || !strings.Contains(view, "Busy one") {
				t.Errorf("ccs's pane = %q, want the list alone, no hint rows over it", view)
			}
			m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // ends the chord
			m = drive(m, cmd)
			f.mu.Lock()
			after, text := f.bandRows, strip2(strings.Join(f.band, "\n"))
			f.mu.Unlock()
			if m.chording() || after >= rows || strings.Contains(text, last) {
				t.Errorf("after the chord: chording %v, band %d rows (was %d) = %q; want it back to the title and search rows", m.chording(), after, rows, text)
			}
		})
	}
}

// ^X F beside a borrowed pane opens and closes the details in the header
// pane, which grows and shrinks to fit, as the preview header does natively.
func TestRealPaneDetailsToggleResizesTheHeaderPane(t *testing.T) {
	m, f := realPaneModel(t)
	m.headerCollapsed = true
	m, cmd := useSetting(m, "p")
	m = drive(m, cmd)
	if !m.paneShown() {
		t.Fatal("not borrowed")
	}
	state := func() (int, string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.rows, strip2(strings.Join(f.header, "\n"))
	}
	closed, text := state()
	if strings.Contains(text, "Project:") || !strings.Contains(text, "^X F details") {
		t.Fatalf("details hidden: header pane = %q", text)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	m = drive(m, cmd)
	open, text := state()
	if m.headerCollapsed || !strings.Contains(text, "Project:") || !strings.Contains(text, "Session:") {
		t.Fatalf("^X F: collapsed %v, header pane = %q; want the details drawn", m.headerCollapsed, text)
	}
	if open <= closed || open != len(strings.Split(text, "\n")) {
		t.Errorf("header pane rows %d after opening (were %d), want one per line drawn", open, closed)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	m = drive(m, cmd)
	if again, text := state(); again != closed || strings.Contains(text, "Project:") {
		t.Errorf("^X F again: rows %d (want %d), header pane = %q", again, closed, text)
	}
	_ = m
}

// Beside a borrowed pane tmux's border is the divider: the list draws no │
// of its own, and only a scrollbar's thumb when it overflows.
func TestRealPaneListDrawsNoDivider(t *testing.T) {
	m, _ := realPaneModel(t)
	m, cmd := useSetting(m, "p")
	m = drive(m, cmd)
	if !m.listOnly() {
		t.Fatal("not borrowed")
	}
	if v := strip2(m.drawView()); strings.Contains(v, "│") {
		t.Errorf("ccs's pane beside a borrowed one draws a divider:\n%s", v)
	}
}

// With the real pane on, a session it can't show says why and what would
// show it, and one it does show says how to type in it.
func TestRealPaneSaysWhyThereIsNone(t *testing.T) {
	m, _ := realPaneModel(t)
	m, cmd := useSetting(m, "p")
	m = drive(m, cmd)
	band := strip2(strings.Join(m.borrowBandLines(190), "\n"))
	if !strings.Contains(band, "enter into its pane") || !strings.Contains(band, "^T C real pane on") {
		t.Errorf("shown: %q", band)
	}
	m.borrowShown = ""
	why := func() string { return strip2(strings.Join(m.previewHeader(m.filtered[m.cursor].conv, ""), "\n")) }
	if w := why(); strings.Contains(w, "can't show") {
		t.Errorf("one it can show: %q", w)
	}
	for i, it := range m.filtered {
		if it.conv.SessionID == "idle" { // not running
			m.cursor = i
		}
	}
	if w := why(); !strings.Contains(w, "Can't show the live session: it isn't running: enter resumes it") {
		t.Errorf("not running: %q", w)
	}
	m.filtered[m.cursor].conv.Kind = transcript.KindCodex
	if w := why(); !strings.Contains(w, "only a Claude Code session") {
		t.Errorf("Codex: %q", w)
	}
	m.realPane = false
	if w := why(); strings.Contains(w, "can't show") {
		t.Errorf("off: %q", w)
	}
}

func TestBorrowedListKeepsBadgeColumn(t *testing.T) {
	for _, width := range []int{80, 120, 190, 200} {
		m := model{width: width - 1}
		want := m.sidebarWidth()
		m.realPane, m.borrowShown = true, "synthetic"
		m.width = listColsFor(width) - 1
		if got := m.sidebarWidth(); got != want {
			t.Errorf("%d: counts end at %d, want %d", width, got, want)
		}
	}
}

func TestErrorFollowsTreeConnector(t *testing.T) {
	item := listItem{tree: true, depth: 1, conv: transcript.Conversation{SessionID: "example", Title: "Task", LastError: "429", Messages: []transcript.Message{{Role: "user", Text: "x"}}}}
	m := initialModel([]listItem{item}, "", nil)
	for _, selected := range []bool{false, true} {
		got := ansi.Strip(m.sidebarRow(item, selected, 48)[0])
		if !strings.HasPrefix(got, " ├!✻") || ansi.StringWidth(got) != 48 {
			t.Errorf("error row %q", got)
		}
	}
}
