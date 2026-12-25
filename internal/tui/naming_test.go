package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// ^X E on an idle running session asks for the name and types /rename into
// its tab, since a running claude would undo a name written to its file.
func TestRenameTypesIntoAnIdleSession(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	log := fakeTerminal(t)
	m, _ = chord(m, "e")
	if !m.renaming || m.renameInput.Value() != "Busy one" {
		t.Fatalf("it asks for the name: renaming %v, %q", m.renaming, m.renameInput.Value())
	}
	m.renameInput.SetValue("paint-shed")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.renaming || !m.sending {
		t.Fatal("Enter types it")
	}
	m = update(m, work(t, cmd))
	calls := tmuxCalls(t, log)
	if len(calls) != 3 || !isClear(calls[0]) || !strings.Contains(calls[1], "|/rename paint-shed|") || !strings.HasSuffix(calls[2], "|Enter|") {
		t.Errorf("tmux calls: %q", calls)
	}
	if m.sending || !strings.Contains(m.noteMsg, "typed /rename paint-shed into Busy one's tab") {
		t.Errorf("sending %v, note %q", m.sending, m.noteMsg)
	}
}

// A session that can't take a command now says so, before asking for a name;
// one that starts a turn while the name is typed keeps the prompt and name.
func TestRenameSaysWhyItCannot(t *testing.T) {
	log := fakeTerminal(t)
	for status, want := range map[string]string{"busy": "it's busy", "waiting": "it's waiting on a menu", "shell": "it's shell"} {
		m := boxModel(t, status, t.TempDir())
		if m, _ = chord(m, "e"); m.renaming || !strings.Contains(m.noteMsg, want) {
			t.Errorf("%s: renaming %v, note %q", status, m.renaming, m.noteMsg)
		}
	}
	m := boxModel(t, "idle", t.TempDir())
	m, _ = chord(m, "e")
	m.renameInput.SetValue("paint-shed")
	m.chatStatus["live"] = sessions.SessionStat{Status: "busy"}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !m.renaming || m.renameInput.Value() != "paint-shed" || !strings.Contains(m.noteMsg, "it's busy") {
		t.Errorf("kept %q, renaming %v, note %q", m.renameInput.Value(), m.renaming, m.noteMsg)
	}
	if calls := tmuxCalls(t, log); calls[0] != "" {
		t.Errorf("typed: %q", calls)
	}
}

// A pinned session leaves the tree it's nested in for the pinned section,
// its own children with it; the note and help say where that is.
func TestPinningANestedSession(t *testing.T) {
	m := treeModel(t)
	m.live = map[string]bool{"hub-id": true, "worker-id": true, "sub-id": true, "fresh-id": true}
	m.sortList()
	m.selectSession("worker-id")
	if m.filtered[m.cursor].depth != 1 {
		t.Fatalf("nested at first: %v", order(m))
	}
	if h := m.pinHelp(); !strings.Contains(h, "at the top of the list") {
		t.Errorf("help %q", h)
	}
	m, _ = chord(m, "p")
	if m.filtered[0].conv.SessionID != "worker-id" || m.filtered[0].depth != 0 || m.filtered[1].conv.SessionID != "sub-id" || m.filtered[1].depth != 1 {
		t.Fatalf("first, its own child under it: %v", order(m))
	}
	if i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "hub-id" }); i < 2 || sectionOf(m.filtered[i].familyState) != restSec {
		t.Errorf("its parent stays where it was: %v", order(m))
	}
	if v := strip2(m.View()); !strings.Contains(v, "pinned 1") || !strings.Contains(m.noteMsg, "pinned it, at the top of the list") {
		t.Errorf("note %q:\n%s", m.noteMsg, v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlZ})
	if m.filtered[m.cursor].conv.SessionID != "worker-id" || m.filtered[m.cursor].depth != 1 {
		t.Errorf("^Z nests it again: %v", order(m))
	}

	// Under the orchestrator, the section is below its tree, and it can't be pinned.
	m.orchID = "hub-id"
	m.sortList()
	m, _ = chord(m, "p")
	at := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "worker-id" })
	if m.filtered[0].conv.SessionID != "hub-id" || m.filtered[at].depth != 0 || !strings.Contains(m.noteMsg, "below the orchestrator's tree") {
		t.Errorf("pinned below the tree: %v, note %q", order(m), m.noteMsg)
	}
	m.selectSession("hub-id")
	if m, _ = chord(m, "p"); slices.Contains(m.marks.Pinned, "hub-id") || !strings.Contains(m.noteMsg, "always comes first") {
		t.Errorf("pins %v, note %q", m.marks.Pinned, m.noteMsg)
	}
}

// ^O's position counts what the tab counts: the finished rows are apart.
func TestRowPlace(t *testing.T) {
	rows := []linkItem{{}, {}, {disclosure: true}, {}, {}, {}}
	var got []string
	for i := range rows {
		got = append(got, rowPlace(rows, i))
	}
	if want := []string{"1/2", "2/2", "", "1/3 finished", "2/3 finished", "3/3 finished"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := rowPlace(make([]linkItem, 4), 3); got != "4/4" {
		t.Errorf("no finished rows: %q", got)
	}
}

// The session named exactly what was typed is first, running or not, by its
// title or by its Claude Code name.
func TestSearchExactNameFirst(t *testing.T) {
	m := searchOrderModel(t)
	first := func(q string) string {
		m.textInput.SetValue(q)
		m.updateFilter()
		return m.filtered[0].conv.SessionID
	}
	if got := first("ops"); got != "parent" {
		t.Errorf("ops: %s", got)
	}
	m.items[slices.IndexFunc(m.items, func(it listItem) bool { return it.conv.SessionID == "closed-name" })].conv.Title = "deploy"
	if got := first("Deploy"); got != "closed-name" {
		t.Errorf("a closed one named exactly that: %s", got)
	}
	if got := first("deploy bot"); got != "live-tag" {
		t.Errorf("by its running name, dashes as spaces: %s", got)
	}
	if m.filtered[0].rank != transcript.RankExact {
		t.Errorf("rank %d", m.filtered[0].rank)
	}
}
