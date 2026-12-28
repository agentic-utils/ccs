package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// addRows lists more sessions in m, those in live running, with parents by
// name, all made up.
func addRows(t *testing.T, m *model, live []string, parents map[string]string, convs ...transcript.Conversation) {
	t.Helper()
	if err := sessions.WithParents(func(f *sessions.ParentsFile) bool {
		for child, parent := range parents {
			f.Parents[child] = sessions.ParentRec{Child: child, Parent: parent}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	m.items = append(m.items, buildItems(convs)...)
	for _, name := range live {
		m.live[name+"-id"] = true
		m.chatStatus[name+"-id"] = sessions.SessionStat{Status: "idle"}
	}
	m.launchLoaded = false
	m.gen++
	m.refilter()
}

func madeUp(name string, ago time.Duration) transcript.Conversation {
	at := time.Now().UTC().Add(-ago).Format(time.RFC3339)
	return transcript.Conversation{SessionID: name + "-id", Title: name, FirstTimestamp: at, LastTimestamp: at, Messages: []transcript.Message{{Role: "user", Text: "x"}}}
}

// oneTree fails unless every row is in the tree of the session at the top:
// one section, nothing at the top level but it, no heading and no blank row.
func oneTree(t *testing.T, m model, what string) {
	t.Helper()
	if len(m.filtered) == 0 || m.filtered[0].conv.SessionID != m.orchID {
		t.Fatalf("%s: the orchestrator first: %v", what, order(m))
	}
	for i, it := range m.filtered {
		if i > 0 && it.depth == 0 || sectionOf(it.familyState) != orchestratorSec {
			t.Errorf("%s: %s is outside the tree (depth %d, section %d): %v", what, it.conv.Title, it.depth, sectionOf(it.familyState), order(m))
		}
	}
	if m.hasTopFold() {
		t.Errorf("%s: the list has a closed fold of its own", what)
	}
	for r, row := range m.listRows() {
		if row.item < 0 && row.fold == "" {
			t.Errorf("%s: row %d is a heading or a gap: %q", what, r, strip2(row.header))
		}
	}
	noDuplicates(t, m)
}

// Two old pins, closed for days under a sub-orchestrator that isn't running,
// with closed children of their own: they stay on show in the orchestrator's
// tree, under their parent, while their unpinned children fold away.
func TestClosedPinsStayInTheTree(t *testing.T) {
	m := underOrchestrator(t)
	day := 24 * time.Hour
	addRows(t, &m, nil, map[string]string{"lead": "main", "atlas": "lead", "birch": "lead", "atlas-kid": "atlas", "birch-kid": "birch"},
		madeUp("lead", 8*day), madeUp("atlas", 9*day), madeUp("birch", 9*day), madeUp("atlas-kid", 9*day), madeUp("birch-kid", 9*day))
	m.marks.Pinned = []string{"birch-id", "atlas-id"}
	m.refilter()
	oneTree(t, m, "folded")
	if got := strings.Join(order(m), ","); !strings.Contains(got, " lead,  birch,  atlas") {
		t.Errorf("the pins stay on show under their parent, in pin order: %s", got)
	}
	for _, name := range []string{"atlas-kid", "birch-kid"} {
		if shownTitles(m)[name] {
			t.Errorf("%s is closed and not pinned, so it folds away: %v", name, order(m))
		}
	}
	if v := strip2(m.View()); strings.Contains(v, "pinned") {
		t.Errorf("no pinned section:\n%s", v)
	}
	m.openClosed = map[string]bool{"main-id": true, "lead-id": true, "atlas-id": true}
	m.refilter()
	oneTree(t, m, "opened")
	if got := strings.Join(order(m), ","); !strings.Contains(got, " lead,  birch,  atlas,   atlas-kid") {
		t.Errorf("under their parent in pin order, their children with them: %s", got)
	}
	m.marks.Pinned, m.openClosed = nil, nil
	m.refilter()
	oneTree(t, m, "unpinned")
	for _, name := range []string{"lead", "atlas", "birch"} {
		if shownTitles(m)[name] {
			t.Errorf("%s is no longer pinned, so it folds away: %v", name, order(m))
		}
	}
}

// With an orchestrator listed, every row is under it, whatever is pinned,
// closed, orphaned, starting or in a loop, folds shut or open.
func TestEveryRowIsUnderTheOrchestrator(t *testing.T) {
	m := underOrchestrator(t)
	day := 24 * time.Hour
	headless := madeUp("headless", 2*day)
	headless.Spawned = true // nothing listed started it
	codex := madeUp("codex", 3*day)
	codex.Kind, codex.ParentID = transcript.KindCodex, "gone-id"
	launch := launchRowConv(sessions.StartingTab{Name: "starting", Since: time.Now()})
	cloud := cloudRowConv(sessions.CloudSession{ID: "session_x", Name: "cloudy", Started: time.Now().Add(-3 * day)})
	addRows(t, &m, []string{"grandkid", "loop-a"},
		map[string]string{"orphan": "never-listed", "grandkid": "orphan", "loop-a": "loop-b", "loop-b": "loop-a", "main": "orphan"},
		madeUp("orphan", 4*day), madeUp("grandkid", day), madeUp("loop-a", day), madeUp("loop-b", day), headless, codex, launch, cloud)
	var ids []string
	for _, it := range m.items {
		ids = append(ids, it.conv.SessionID)
	}
	reversed := slices.Clone(ids)
	slices.Reverse(reversed)
	pins := map[string][]string{"nothing": nil, "everything": ids, "everything reversed": reversed, "one that's gone": {"no-such-id"}}
	for _, id := range ids {
		pins[id] = []string{id}
	}
	open := map[string]bool{topFoldID: true}
	for _, id := range ids {
		open[id] = true
	}
	for what, p := range pins {
		for _, folds := range []map[string]bool{nil, open} {
			m.marks.Pinned, m.openClosed = p, folds
			m.refilter()
			oneTree(t, m, fmt.Sprintf("%s pinned, folds open %v", what, folds != nil))
			if folds != nil && len(m.filtered) != len(m.items) {
				t.Errorf("%s pinned: %d of %d listed with every fold open", what, len(m.filtered), len(m.items))
			}
		}
	}
}

// Pinning puts a session first among its siblings, in pin order, marked on
// its row; Alt+↑/↓ goes past the next pin beside it, not one elsewhere in
// the tree; the note and help say where it is.
func TestPinningUnderTheOrchestrator(t *testing.T) {
	m := underOrchestrator(t)
	addRows(t, &m, []string{"a", "b", "c", "far"}, map[string]string{"a": "boss", "b": "boss", "c": "boss", "far": "task"},
		madeUp("a", 1*time.Hour), madeUp("b", 2*time.Hour), madeUp("c", 3*time.Hour), madeUp("far", time.Hour))
	kids := func() string {
		var out []string
		for _, it := range m.filtered {
			if p := m.filtered[max(0, m.parentRow(slices.IndexFunc(m.filtered, func(o listItem) bool { return o.conv.SessionID == it.conv.SessionID })))]; p.conv.Title == "boss" {
				out = append(out, it.conv.Title)
			}
		}
		return strings.Join(out, ",")
	}
	if kids() != "a,b,c" {
		t.Fatalf("newest first: %s", kids())
	}
	pin := func(name string) {
		selectTitle(&m, name)
		m, _ = chord(m, "p")
		if m.selectedSession() != name+"-id" {
			t.Errorf("^X P on %s moved the selection to %s", name, m.selectedSession())
		}
		oneTree(t, m, "after ^X P on "+name)
	}
	selectTitle(&m, "c")
	if h := m.pinHelp(); !strings.Contains(h, "under boss") || strings.Contains(h, "section") {
		t.Errorf("help %q", h)
	}
	pin("c")
	if kids() != "c,a,b" || m.noteMsg != "pinned it, ahead of those under boss that aren't pinned · ^Z undo" {
		t.Errorf("%s, note %q", kids(), m.noteMsg)
	}
	row := m.sidebarRow(m.filtered[m.cursor], false, 40)
	if !strings.Contains(strip2(row[0]), pinGlyph) || strings.Contains(row[1], pinGlyph) || ansi.StringWidth(row[0]) > 40 {
		t.Errorf("only the title row should carry the flag: %q", row)
	}
	pin("far")
	pin("b")
	if kids() != "c,b,a" {
		t.Errorf("in pin order: %s", kids())
	}
	alt := func(k tea.KeyType) { m, _ = key(m, tea.KeyMsg{Type: k, Alt: true}) }
	alt(tea.KeyUp) // far is between them in pin order
	if kids() != "b,c,a" || m.selectedSession() != "b-id" || m.filtered[m.cursor].conv.Title != "b" {
		t.Errorf("alt+up goes past the pin above it: %s", kids())
	}
	alt(tea.KeyUp)
	if kids() != "b,c,a" || !strings.Contains(m.noteMsg, "no pinned session above it under boss") {
		t.Errorf("%s, note %q", kids(), m.noteMsg)
	}
	pin("b")
	if kids() != "c,a,b" || !strings.Contains(m.noteMsg, "unpinned it, back in its usual place under boss") {
		t.Errorf("unpinned: %s, note %q", kids(), m.noteMsg)
	}
	pin("now")
	if !strings.Contains(m.noteMsg, "under the orchestrator") || m.filtered[1].conv.Title != "pin" || m.filtered[2].conv.Title != "now" {
		t.Errorf("one with no parent of its own, after the closed pin before it: %v, note %q", order(m), m.noteMsg)
	}
}

// A closed session pinned leaves its fold, unpinned goes back into it, and
// keeps the selection either way, in a fold longer than a page too.
func TestPinningAClosedSession(t *testing.T) {
	m := underOrchestrator(t)
	var convs []transcript.Conversation
	for i := range foldPage + 10 {
		convs = append(convs, madeUp(fmt.Sprintf("old-%02d", i), time.Duration(100+i)*time.Hour))
	}
	addRows(t, &m, nil, nil, convs...)
	last := fmt.Sprintf("old-%02d", foldPage+9)
	m.selectSession(last + "-id")
	if m.selectedSession() != last+"-id" {
		t.Fatal("not selected")
	}
	m, _ = chord(m, "p")
	m.foldShown, m.openClosed = nil, nil // the fold shut
	m.sortList()
	if m.selectedSession() != last+"-id" || !strings.Contains(m.noteMsg, "ahead of those under the orchestrator that aren't pinned, and never folded away with the closed ones") {
		t.Errorf("selected %s, note %q", m.selectedSession(), m.noteMsg)
	}
	m, _ = chord(m, "p") // past the first page again
	if m.selectedSession() != last+"-id" {
		t.Errorf("unpinning moved the selection to %q", m.selectedSession())
	}
	oneTree(t, m, "unpinned")

	// Just stopped, it's still among the running ones for a while.
	selectTitle(&m, "cool")
	m, _ = chord(m, "p")
	if m.selectedSession() != "cool-id" || !strings.Contains(m.noteMsg, "never folded away with the closed ones") {
		t.Errorf("selected %s, note %q", m.selectedSession(), m.noteMsg)
	}
}

// With no orchestrator the note names the pinned section, and unpinning a
// closed session shows it where it went, in the list's own fold.
func TestPinNoteWithNoOrchestrator(t *testing.T) {
	m := topFoldModel(t, 0)
	selectTitle(&m, "pin")
	m, _ = chord(m, "p")
	if m.selectedSession() != "pin-id" || !strings.Contains(m.noteMsg, "unpinned it, back in its usual place") {
		t.Errorf("selected %s, note %q", m.selectedSession(), m.noteMsg)
	}
	m, _ = chord(m, "p")
	if m.selectedSession() != "pin-id" || !strings.Contains(m.noteMsg, "pinned it, in the pinned section at the top of the list · ") {
		t.Errorf("selected %s, note %q", m.selectedSession(), m.noteMsg)
	}
}
