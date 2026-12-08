package tui

import (
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// fakeBorrower stands in for sessions.Borrower: it records what ccs asked.
type fakeBorrower struct {
	mu       sync.Mutex
	shown    []int // each Show's pid
	focused  int
	released int
	header   []string
	rows     int
	pane     string // what Show reports for a non-zero pid
}

func (f *fakeBorrower) Show(pid, rows int) (sessions.BorrowState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = append(f.shown, pid)
	if pid == 0 {
		return sessions.BorrowState{}, nil
	}
	return sessions.BorrowState{Pane: f.pane, HeaderTTY: "/dev/ttys999", HeaderCol: 90}, nil
}
func (f *fakeBorrower) SetHeaderRows(n int) error { f.mu.Lock(); f.rows = n; f.mu.Unlock(); return nil }
func (f *fakeBorrower) DrawHeader(l []string) error {
	f.mu.Lock()
	f.header = l
	f.mu.Unlock()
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
	m, _ = chordT(m, "p")
	if m.realPane {
		t.Fatal("^T P turned on outside tmux")
	}
	if !strings.Contains(m.errorMsg, "tmux") {
		t.Errorf("note = %q, want it to say tmux", m.errorMsg)
	}
}

func TestRealPaneBorrowsTheSelectedSession(t *testing.T) {
	m, f := realPaneModel(t)
	m, cmd := chordT(m, "p")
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
	m, cmd := chordT(m, "p")
	m = drive(m, cmd)
	if !m.listOnly() {
		t.Fatal("not borrowed")
	}
	m, cmd = chordT(m, "p")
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
	m.table = true
	if got := m.borrowTarget(); got != "" {
		t.Errorf("borrowTarget in the table = %q", got)
	}
}
