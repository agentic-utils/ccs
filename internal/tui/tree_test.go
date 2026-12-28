package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// treeModel lists two orchestrators' trees and one unrelated session:
//
//	hub ─ worker (waiting) ─ sub ─ leaf (stalled)
//	    └ fresh (done)
//	ops ─ deploy
//	loner (no parent)
func treeModel(t *testing.T) model {
	t.Helper()
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	err := sessions.WithParents(func(f *sessions.ParentsFile) bool {
		for child, parent := range map[string]string{"worker": "hub", "fresh": "hub", "sub": "worker", "leaf": "sub", "deploy": "ops"} {
			f.Parents[child] = sessions.ParentRec{Child: child, Parent: parent}
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	conv := func(id string, ago time.Duration) transcript.Conversation {
		return transcript.Conversation{SessionID: id + "-id", Title: id, LastTimestamp: at(ago), Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	}
	convs := []transcript.Conversation{
		conv("hub", time.Minute), conv("worker", time.Minute), conv("sub", time.Minute), conv("leaf", time.Hour),
		conv("fresh", 90*time.Second), conv("ops", 2*time.Minute), conv("deploy", 2*time.Minute), conv("loner", time.Minute),
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 40
	m.marks = &sessionMarks{Since: now.Add(-30 * time.Minute), Seen: map[string]time.Time{"leaf-id": now, "hub-id": now, "worker-id": now, "sub-id": now, "ops-id": now, "deploy-id": now, "loner-id": now}}
	seedMarks(t, m.marks)
	m.live = map[string]bool{}
	m.chatStatus = map[string]sessions.SessionStat{}
	for _, c := range convs {
		m.live[c.SessionID] = true
		m.chatStatus[c.SessionID] = sessions.SessionStat{Status: "idle"}
	}
	m.chatStatus["worker-id"] = sessions.SessionStat{Status: "waiting"}
	m.launchLoaded = false
	m.refilter()
	return m
}

func order(m model) []string {
	var out []string
	for _, it := range m.filtered {
		out = append(out, strings.Repeat(" ", it.depth)+it.conv.Title)
	}
	return out
}

func TestOrchestratorTrees(t *testing.T) {
	m := treeModel(t)
	got := strings.Join(order(m), ",")
	if !strings.Contains(got, "hub, worker,  sub,   leaf, fresh") && !strings.Contains(got, "hub, fresh, worker,  sub,   leaf") {
		t.Errorf("hub's tree, nested at every depth: %s", got)
	}
	if !strings.Contains(got, "ops, deploy") {
		t.Errorf("a second orchestrator with its own tree: %s", got)
	}
	for _, it := range m.filtered { // no orchestrator set up: all in the ordinary list
		if it.familyState != restSec || it.tree != (it.conv.Title != "loner") {
			t.Errorf("%s: section %d, in a tree %v", it.conv.Title, it.familyState, it.tree)
		}
	}
	for _, it := range m.filtered {
		switch it.conv.Title {
		case "hub":
			if it.kids != 4 {
				t.Errorf("hub's tree: %d", it.kids)
			}
		case "worker":
			if it.kids != 2 {
				t.Errorf("a sub-orchestrator counts its own tree: %d", it.kids)
			}
		case "loner":
			if it.kids != 0 {
				t.Errorf("no tree: %d", it.kids)
			}
		}
	}
	v := strip2(m.View())
	if strings.Contains(v, "orchestrator") {
		t.Errorf("no heading over the trees\n%s", v)
	}
	if !strings.Contains(v, "✻ ○ hub") || strings.Contains(v, "●1 ◦1 ✓1") {
		t.Errorf("unfolded, the orchestrator's row has its fold mark and no counts (its sessions show their own)\n%s", v)
	}
}

// Rows in a tree have the shape of every other row, two lines each: a
// child's connector sits under its parent's agent glyph, its own glyph and
// name nest after it, │ runs on through the grey lines past a sub-tree
// while siblings follow and from a parent down to its first child, and
// every grey line starts under its name.
func TestTreeAlignment(t *testing.T) {
	m := treeModel(t)
	m.width, m.height = 110, 40
	rows := map[string]string{}
	var lines []string
	view := strings.Split(strip2(m.View()), "\n")
	div := -1 // the sidebar's divider column, from the ┬ under the search
	for _, l := range view {
		if i := slices.Index([]rune(l), '┬'); i >= 0 {
			div = i
			break
		}
	}
	for _, l := range view {
		r := []rune(l)
		left := string(r[:min(div, len(r))])
		lines = append(lines, left)
		for _, name := range []string{"hub", "worker", "sub", "leaf", "fresh", "ops", "deploy"} {
			if strings.HasSuffix(strings.TrimRight(left, " ?✗◦●✓0123456789"), " "+name) {
				rows[name] = strings.TrimRight(left, " ")
			}
		}
	}
	col := func(name string) int {
		r := []rune(rows[name])
		for i := range r {
			if strings.HasPrefix(string(r[i:]), " "+name) {
				return i + 1
			}
		}
		return -1
	}
	want := map[string]string{
		// the ! margin, the tree's lines, the agent's glyph, then the state's
		// symbol by the name (idle's ○ when nothing else, so names line up)
		"hub": " ✻ ○ hub", "worker": " ├ ✻ » worker", "sub": " │ └ ✻ ○ sub", "leaf": " │   └ ✻ ○ leaf",
		"fresh": " └ ✻ ✓ fresh", "ops": " ✻ ○ ops", "deploy": " └ ✻ ○ deploy",
	}
	for name, w := range want {
		if !strings.Contains(rows[name], w) {
			t.Errorf("%s: want %q in %q", name, w, rows[name])
		}
	}
	if col("worker") != col("fresh") || col("worker") != col("hub")+2 || col("sub") != col("worker")+2 || col("deploy") != col("worker") {
		t.Errorf("names at one depth share a column, two cells in per level:\n%s", strings.Join(lines, "\n"))
	}
	greys := map[string]string{ // each row's grey line: the tree's lines, then its age under its name
		"hub": " │   1m", "worker": " │ │   1m", "sub": " │   │   1m", "leaf": " │         1h", "fresh": "       1m",
	}
	for i, l := range lines {
		for name, g := range greys {
			if strings.TrimRight(l, " ") == rows[name] && i+1 < len(lines) {
				if grey := strings.TrimRight(lines[i+1], " ·"); !strings.HasPrefix(grey, g) || len([]rune(g))-2 != col(name) {
					t.Errorf("%s's grey line: want %q under its name (column %d), got %q", name, g, col(name), lines[i+1])
				}
			}
		}
	}
	if strings.Contains(strings.Join(lines, "\n"), "▾") {
		t.Error("no ▾ on an unfolded row")
	}
}

// The old global view (tree_view, one setting for every tree) isn't read:
// every fold starts closed, and the next save drops the key.
func TestOldGlobalViewIsDropped(t *testing.T) {
	treeModel(t)
	os.WriteFile(state.SettingsPath, []byte(`{"tree_view":1}`), 0o600)
	if s := loadSettings(); len(s.OpenClosed) != 0 {
		t.Errorf("no fold opened from the old view: %v", s.OpenClosed)
	}
	saveSettings(loadSettings())
	if b, _ := os.ReadFile(state.SettingsPath); strings.Contains(string(b), "tree_view") {
		t.Errorf("the old key goes on the next save: %s", b)
	}
}

func TestTreeFollowsAdoption(t *testing.T) {
	m := treeModel(t)
	sessions.WithParents(func(f *sessions.ParentsFile) bool {
		f.Parents["deploy"] = sessions.ParentRec{Child: "deploy", Parent: "hub"}
		return true
	})
	os.Chtimes(sessions.ParentsPath(), time.Now().Add(time.Second), time.Now().Add(time.Second))
	m.reloadParents()
	m.sortList()
	got := strings.Join(order(m), ",")
	if strings.Contains(got, "ops, deploy") || !strings.Contains(got, " deploy") {
		t.Errorf("deploy moved under hub: %s", got)
	}
	for _, it := range m.filtered {
		if it.conv.Title == "ops" && it.tree {
			t.Errorf("ops launched nothing now: an ordinary session again")
		}
	}
}

// A launched session whose tree has nothing running waits behind its
// parent's "▸ N closed" line, at the end of the parent's branch, so it isn't
// one click from being resumed. ^X C opens only the fold the selection sits
// in, nesting them under a ▾ line that ends the branch as if it were their
// parent, with no line after them, and again hides them. Only the line of
// the fold ^X C would change names it, and Esc on a closed session goes to its real parent. A search shows
// everything.
func TestClosedSessionsBehindALine(t *testing.T) {
	m := treeModel(t)
	m.width, m.height = 110, 40
	delete(m.live, "leaf-id")
	delete(m.live, "fresh-id")
	ageItem(&m, "fresh-id", time.Hour) // past the cooldown
	m.refilter()
	titles := func() string { return strings.Join(order(m), ",") }
	view := func() string { return strip2(m.View()) }
	if got := titles(); strings.Contains(got, "leaf") || strings.Contains(got, "fresh") {
		t.Fatalf("closed sessions are hidden: %s", got)
	}
	selectTitle(&m, "hub")
	if v := view(); !strings.Contains(v, "│   └ ▸ 1 closed") || strings.Contains(v, "│   └ ▸ 1 closed · ") || !strings.Contains(v, "\n └ ▸ 1 closed · ^X C") || strings.Count(v, "closed · ^X C") != 1 || !strings.Contains(v, "├ ✻ » worker") {
		t.Errorf("each parent's closed line ends its branch, its last live child a ├; only the selection's fold names ^X C:\n%s", v)
	}
	m, _ = chord(m, "c")
	if got := titles(); !strings.Contains(got, "fresh") || strings.Contains(got, "leaf") {
		t.Errorf("^X C on hub shows hub's closed sessions only: %s", got)
	}
	depth := map[string]int{}
	for _, it := range m.filtered {
		depth[it.conv.Title] = it.depth
	}
	if depth["fresh"] != depth["worker"] {
		t.Errorf("closed sessions sit at their live siblings' level: %v", depth)
	}
	if v := view(); !strings.Contains(v, "\n └ ▾ 1 closed · ^X C") || !strings.Contains(v, "\n   └ ✻ · fresh") || strings.Contains(v, "hide 1 closed") || !strings.Contains(v, "│   └ ▸ 1 closed") || !strings.Contains(v, "├ ✻ » worker") {
		t.Errorf("shown, the selection's ▾ line still names ^X C and ends hub's branch, they nest under it, nothing follows them; sub's fold stays closed:\n%s", v)
	}
	selectTitle(&m, "fresh")
	if p := m.parentRow(m.cursor); p < 0 || m.filtered[p].conv.Title != "hub" {
		t.Errorf("a closed session's parent row is its real parent, never the line: %d", p)
	}
	if !slices.Equal(loadSettings().OpenClosed, []string{"hub-id"}) {
		t.Errorf("the open fold is saved: %v", loadSettings().OpenClosed)
	}
	if !strings.Contains(m.errorMsg, "under hub shown") {
		t.Errorf("the note names the session: %q", m.errorMsg)
	}
	m, _ = chord(m, "c")
	if got := titles(); !strings.Contains(got, "worker") || strings.Contains(got, "fresh") || !strings.Contains(view(), "▸ 1 closed") {
		t.Errorf("^X C again hides them: %s", got)
	}
	if len(loadSettings().OpenClosed) != 0 || !strings.Contains(m.errorMsg, "under hub hidden; ^X C shows them") {
		t.Errorf("hiding is saved and the note says how to show them: %q", m.errorMsg)
	}
	m.textInput.SetValue("fresh")
	m.updateFilter()
	if got := titles(); !strings.Contains(got, "fresh") || strings.Contains(view(), "1 closed") {
		t.Errorf("a search shows a closed match where it is, no closed lines: %s", got)
	}
}

// selectTitle puts the cursor on the listed session with that title.
func selectTitle(m *model, title string) {
	for i, it := range m.filtered {
		if it.conv.Title == title {
			m.cursor = i
			return
		}
	}
}

// closedFixture is treeModel with closed sessions under two orchestrators
// and two levels: fresh under hub, leaf under sub (under worker, under hub),
// and a closed rollout under ops.
func closedFixture(t *testing.T) model {
	t.Helper()
	m := treeModel(t)
	sessions.WithParents(func(f *sessions.ParentsFile) bool {
		f.Parents["rollout"] = sessions.ParentRec{Child: "rollout", Parent: "ops"}
		return true
	})
	os.Chtimes(sessions.ParentsPath(), time.Now().Add(time.Second), time.Now().Add(time.Second))
	m.items = append(m.items, buildItems([]transcript.Conversation{{SessionID: "rollout-id", Title: "rollout", LastTimestamp: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}})...)
	m.width, m.height = 110, 40
	delete(m.live, "leaf-id")
	delete(m.live, "fresh-id")
	ageItem(&m, "fresh-id", time.Hour)
	ageItem(&m, "leaf-id", time.Hour)
	m.reloadParents()
	m.refilter()
	return m
}

func shownTitles(m model) map[string]bool {
	out := map[string]bool{}
	for _, it := range m.filtered {
		out[it.conv.Title] = true
	}
	return out
}

// ^X C opens one fold only: another orchestrator's stays closed, and so does
// a nested one; a child selected opens its parent's fold; the selection
// stays where it was; the open folds come back after a reload.
func TestClosedFoldsArePerSession(t *testing.T) {
	m := closedFixture(t)
	if got := shownTitles(m); got["fresh"] || got["leaf"] || got["rollout"] {
		t.Fatalf("every fold starts closed: %v", order(m))
	}
	selectTitle(&m, "deploy") // a child: its parent ops's fold
	m, _ = chord(m, "c")
	got := shownTitles(m)
	if !got["rollout"] || got["fresh"] || got["leaf"] {
		t.Errorf("a child selected opens its parent's fold only: %v", order(m))
	}
	if m.filtered[m.cursor].conv.Title != "deploy" {
		t.Errorf("the selection stays on deploy: %s", m.filtered[m.cursor].conv.Title)
	}
	selectTitle(&m, "worker") // no closed sessions of its own: hub's fold
	m, _ = chord(m, "c")
	if got := shownTitles(m); !got["fresh"] || got["leaf"] || !got["rollout"] {
		t.Errorf("hub's fold opens, sub's nested one doesn't, ops's stays open: %v", order(m))
	}
	selectTitle(&m, "sub")
	m, _ = chord(m, "c")
	if got := shownTitles(m); !got["leaf"] || !got["fresh"] {
		t.Errorf("sub's own fold opens: %v", order(m))
	}
	selectTitle(&m, "hub")
	m, _ = chord(m, "c")
	if got := shownTitles(m); got["fresh"] || !got["leaf"] || !got["rollout"] {
		t.Errorf("closing hub's fold leaves sub's and ops's as they were: %v", order(m))
	}

	reloaded := closedFixture(t) // a new run reads the saved folds
	for _, id := range loadSettings().OpenClosed {
		if reloaded.openClosed == nil {
			reloaded.openClosed = map[string]bool{}
		}
		reloaded.openClosed[id] = true
	}
	reloaded.refilter()
	if !slices.Equal(loadSettings().OpenClosed, []string{"ops-id", "sub-id"}) {
		t.Errorf("the open folds are saved: %v", loadSettings().OpenClosed)
	}
	if got := shownTitles(reloaded); !got["leaf"] || !got["rollout"] || got["fresh"] {
		t.Errorf("they come back after a reload: %v", order(reloaded))
	}
}

// Closing the fold the selected closed session sits in leaves the selection
// on the fold's owner, not on whatever slid into its place.
func TestClosingAFoldKeepsTheSelectionNear(t *testing.T) {
	m := closedFixture(t)
	selectTitle(&m, "ops")
	m, _ = chord(m, "c")
	selectTitle(&m, "rollout")
	m, _ = chord(m, "c") // rollout has no fold of its own: ops's closes
	if got := shownTitles(m); got["rollout"] {
		t.Fatalf("ops's fold closed: %v", order(m))
	}
	if m.filtered[m.cursor].conv.Title != "ops" {
		t.Errorf("the selection moves to the fold's owner: %s", m.filtered[m.cursor].conv.Title)
	}
	var help string
	for _, sc := range m.shortcuts() {
		if sc[0] == "^X C" {
			help = sc[1]
		}
	}
	if help != "show the closed sessions under ops" {
		t.Errorf("? help names the fold the key would open: %q", help)
	}
	selectTitle(&m, "loner")
	m, _ = chord(m, "c")
	if !strings.Contains(m.errorMsg, "no closed sessions under this one") {
		t.Errorf("a session with no fold above it says so: %q", m.errorMsg)
	}
}

// A click on a "▸ N closed" line opens that fold, as ^X C does.
func TestClickOnAClosedLineTogglesIt(t *testing.T) {
	m := closedFixture(t)
	selectTitle(&m, "loner")
	rows := m.listRows()
	listTop, listHeight, _ := m.listLayout()
	start := m.listStart(rows, listHeight)
	r := slices.IndexFunc(rows, func(row listRow) bool { return row.fold == "ops-id" })
	if r < start {
		t.Fatalf("ops's closed line is on screen: %d", r)
	}
	m = m.handleMouse(tea.MouseMsg{X: 4, Y: listTop + r - start, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if got := shownTitles(m); !got["rollout"] || got["fresh"] {
		t.Errorf("the click opens ops's fold only: %v", order(m))
	}
	if m.filtered[m.cursor].conv.Title != "loner" {
		t.Errorf("the click leaves the selection alone: %s", m.filtered[m.cursor].conv.Title)
	}
}

// Codex subagents of a headless codex exec (hidden) nest under the nearest
// session that's shown: the Claude session that ran the exec.
func TestSpawnedNestUnderNearestShownAncestor(t *testing.T) {
	os.Remove(sessions.ParentsPath())
	now := time.Now().UTC().Format(time.RFC3339)
	convs := []transcript.Conversation{
		{SessionID: "rev-id", Title: "review-keda", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "review it"}}},
		{SessionID: "exec-id", Kind: transcript.KindCodex, CodexExec: true, Spawned: true, LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "second opinion"}}},
		{SessionID: "sub1-id", Kind: transcript.KindCodex, Spawned: true, ParentID: "exec-id", Title: "Adversarial second opinion one", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "a"}}},
		{SessionID: "sub2-id", Kind: transcript.KindCodex, Spawned: true, ParentID: "exec-id", Title: "Adversarial second opinion two", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "b"}}},
		{SessionID: "lost-id", Kind: transcript.KindCodex, Spawned: true, ParentID: "gone-id", Title: "orphan", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "c"}}},
	}
	m := initialModel(buildItems(convs), "", nil)
	m.parents = map[string]string{"exec-id": "rev-id"}         // the exec was seen running under review-keda
	m.live = map[string]bool{"sub1-id": true, "sub2-id": true} // running, so not behind a closed line
	m.refilter()
	depth := map[string]int{}
	for _, it := range m.filtered {
		depth[it.conv.SessionID] = it.depth
	}
	if _, shown := depth["exec-id"]; shown {
		t.Fatal("the headless exec stays hidden")
	}
	if depth["sub1-id"] != 1 || depth["sub2-id"] != 1 || depth["rev-id"] != 0 || depth["lost-id"] != 0 {
		t.Errorf("both subagents under review-keda, an orphan stays flat: %v", depth)
	}
}

// A closed codex subagent nested under the session that ran its exec waits
// behind the closed line like a closed launched session; a running one shows.
func TestClosedSpawnedChildIsHidden(t *testing.T) {
	os.Remove(sessions.ParentsPath())
	now := time.Now().UTC().Format(time.RFC3339)
	convs := []transcript.Conversation{
		{SessionID: "rev-id", Title: "review-keda", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "review it"}}},
		{SessionID: "exec-id", Kind: transcript.KindCodex, CodexExec: true, Spawned: true, LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "second opinion"}}},
		{SessionID: "run-id", Kind: transcript.KindCodex, Spawned: true, ParentID: "exec-id", Title: "Adversarial review running", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "a"}}},
		{SessionID: "done-id", Kind: transcript.KindCodex, Spawned: true, ParentID: "exec-id", Title: "Adversarial review done", LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "b"}}},
	}
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	convs[3].LastTimestamp = old // done an hour ago; run-id wrote just now, inside its exec
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 110, 30
	m.parents = map[string]string{"exec-id": "rev-id"}
	m.live = map[string]bool{"rev-id": true}
	m.refilter()
	got := strings.Join(order(m), ",")
	if !strings.Contains(got, "running") || strings.Contains(got, "review done") {
		t.Fatalf("the closed codex child is hidden, the running one shows: %s", got)
	}
	if v := strip2(m.View()); !strings.Contains(v, "└ ▸ 1 closed") {
		t.Errorf("behind review-keda's closed line:\n%s", v)
	}
	selectTitle(&m, "review-keda")
	m, _ = chord(m, "c")
	if got := strings.Join(order(m), ","); !strings.Contains(got, "review done") {
		t.Errorf("^X C shows it: %s", got)
	}
}

// ageItem makes a listed session's last message ago old.
func ageItem(m *model, id string, ago time.Duration) {
	for i := range m.items {
		if m.items[i].conv.SessionID == id {
			m.items[i].conv.LastTimestamp = time.Now().Add(-ago).UTC().Format(time.RFC3339)
		}
	}
}

// A nested session that just closed stays in view, dimmed and marked
// "closed", for closedCooldown after its last message, and isn't counted in
// the closed line until then.
func TestJustClosedSessionCoolsDown(t *testing.T) {
	m := treeModel(t)
	m.width, m.height = 110, 40
	delete(m.live, "fresh-id")
	ageItem(&m, "fresh-id", 12*time.Minute)
	m.refilter()
	v := strip2(m.View())
	if got := strings.Join(order(m), ","); !strings.Contains(got, "fresh") {
		t.Fatalf("closed 12 minutes ago: still shown: %s", got)
	}
	if !strings.Contains(v, "closed 12m") || strings.Contains(v, " └ ▸ 1 closed") {
		t.Errorf("marked closed, not yet behind hub's line:\n%s", v)
	}
	for _, it := range m.filtered {
		if it.conv.Title == "fresh" && (!it.cooling || m.titleColour(it) != "90") {
			t.Errorf("cooling, its title dim: %v %q", it.cooling, m.titleColour(it))
		}
		if it.conv.Title == "worker" && it.cooling {
			t.Error("a running session isn't cooling")
		}
	}
	ageItem(&m, "fresh-id", closedCooldown+time.Minute)
	m.refilter()
	if got := strings.Join(order(m), ","); strings.Contains(got, "fresh") || !strings.Contains(strip2(m.View()), " └ ▸ 1 closed") {
		t.Errorf("past the cooldown it goes behind the line: %s", got)
	}
}

// coolingFresh is treeModel with fresh stopped 5 minutes ago and not read:
// within closedCooldown, so still shown under hub.
func coolingFresh(t *testing.T) model {
	t.Helper()
	m := treeModel(t)
	delete(m.live, "fresh-id")
	ageItem(&m, "fresh-id", 5*time.Minute)
	m.refilter()
	return m
}

func listed(m model, id string) bool {
	return slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
}

// A closed nested session you haven't read cools down in view; one you have
// read goes behind its parent's closed line at once.
func TestReadClosedSessionFoldsAtOnce(t *testing.T) {
	m := coolingFresh(t)
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "fresh-id" })
	if i < 0 || !m.filtered[i].cooling {
		t.Fatalf("unread: shown and cooling: %s", strings.Join(order(m), ","))
	}
	m.marks.Seen["fresh-id"] = time.Now()
	m.refilter()
	if listed(m, "fresh-id") || !strings.Contains(strip2(m.View()), "▸ 1 closed") {
		t.Errorf("read: behind hub's closed line at once: %s", strings.Join(order(m), ","))
	}
}

// Selected, a closed session stays in view even once read; moving off it
// marks it read and puts it behind the closed line straight away, with the
// cursor on the row moved to.
func TestSelectedClosedSessionFoldsWhenLeft(t *testing.T) {
	m := coolingFresh(t)
	selectTitle(&m, "fresh")
	if m.cursor == 0 {
		t.Fatal("fresh has a row above it")
	}
	above := m.filtered[m.cursor-1].conv.SessionID
	m.cursor--
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // onto fresh: being read
	if m.selectedSession() != "fresh-id" || m.viewing != "fresh-id" {
		t.Fatalf("on fresh and reading it: %q viewing %q", m.selectedSession(), m.viewing)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
	if listed(m, "fresh-id") {
		t.Errorf("read and left: behind the closed line: %s", strings.Join(order(m), ","))
	}
	if !m.marks.Seen["fresh-id"].After(time.Now().Add(-time.Minute)) {
		t.Error("leaving it marked it read")
	}
	if m.selectedSession() != above {
		t.Errorf("the cursor stays on the row moved to: %q, want %q", m.selectedSession(), above)
	}

	// Read already and selected: a sort keeps it until the selection leaves.
	m = coolingFresh(t)
	selectTitle(&m, "fresh")
	above = m.filtered[m.cursor-1].conv.SessionID
	m.marks.Seen["fresh-id"] = time.Now()
	m.refilter()
	if !listed(m, "fresh-id") || m.selectedSession() != "fresh-id" {
		t.Fatalf("read but selected: kept: %s", strings.Join(order(m), ","))
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
	if listed(m, "fresh-id") || m.selectedSession() != above {
		t.Errorf("left: folded, cursor on %q (want %q): %s", m.selectedSession(), above, strings.Join(order(m), ","))
	}
}

// A selected session whose cooldown passes goes behind the closed line, and
// the cursor goes to its parent, never off to another family.
func TestFoldedSelectionMovesToItsParent(t *testing.T) {
	m := coolingFresh(t)
	selectTitle(&m, "fresh")
	ageItem(&m, "fresh-id", closedCooldown+time.Minute)
	m.refilter()
	if listed(m, "fresh-id") || m.selectedSession() != "hub-id" {
		t.Errorf("folded: cursor on its parent, got %q: %s", m.selectedSession(), strings.Join(order(m), ","))
	}
}

// A named Codex session (no SessionStart hook to record its parent) nests
// under the session whose transcript started it.
func TestCodexSessionNestsUnderItsLauncher(t *testing.T) {
	os.Remove(sessions.ParentsPath())
	now := time.Now().UTC()
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	convs := []transcript.Conversation{
		{SessionID: "lead-id", Title: "lead", FirstTimestamp: at(time.Hour), LastTimestamp: at(0), Launches: []string{"codex-fix"}, Messages: []transcript.Message{{Role: "user", Text: "a"}}},
		{SessionID: "cx-id", Title: "codex-fix", Kind: transcript.KindCodex, FirstTimestamp: at(time.Minute), LastTimestamp: at(0), Messages: []transcript.Message{{Role: "user", Text: "b"}}},
		{SessionID: "late-id", Title: "late", FirstTimestamp: at(0), LastTimestamp: at(0), Launches: []string{"codex-fix"}, Messages: []transcript.Message{{Role: "user", Text: "c"}}},
	}
	m := initialModel(buildItems(convs), "", nil)
	m.live = map[string]bool{"lead-id": true, "cx-id": true, "late-id": true}
	m.refilter()
	depth := map[string]int{}
	var order []string
	for _, it := range m.filtered {
		depth[it.conv.SessionID] = it.depth
		order = append(order, it.conv.SessionID)
	}
	if depth["cx-id"] != 1 || slices.Index(order, "cx-id") != slices.Index(order, "lead-id")+1 {
		t.Errorf("under lead, which launched it before it began (late began after): %v %v", depth, order)
	}
}

// escFamily lists grandparent ─ parent ─ child, spawned sessions nested by
// the parent each names, plus an unrelated top-level session, all running.
func escFamily(t *testing.T) model {
	t.Helper()
	os.Remove(sessions.ParentsPath())
	now := time.Now().UTC().Format(time.RFC3339)
	conv := func(id, title, parent string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: title, ParentID: parent, Spawned: parent != "",
			LastTimestamp: now, Messages: []transcript.Message{{Role: "user", Text: "work on " + title}}}
	}
	m := initialModel(buildItems([]transcript.Conversation{
		conv("other-id", "other", ""), conv("gp-id", "grandparent", ""),
		conv("p-id", "parent", "gp-id"), conv("c-id", "child", "p-id"),
	}), "", nil)
	m.width, m.height = 120, 30
	m.live = map[string]bool{"other-id": true, "gp-id": true, "p-id": true, "c-id": true}
	m.refilter()
	depth := map[string]int{}
	for _, it := range m.filtered {
		depth[it.conv.SessionID] = it.depth
	}
	if depth["gp-id"] != 0 || depth["p-id"] != 1 || depth["c-id"] != 2 {
		t.Fatalf("the family should nest three deep: %v", depth)
	}
	return m
}

// Esc walks up the family a level a press, then does what it always did at
// the top: go back to the top of the list. A search lists the family flat,
// so there Esc clears the search at once, staying on the session found.
func TestEscWalksUpToTheParentThenTheSearch(t *testing.T) {
	m := moveTo(t, escFamily(t), "c-id")
	m.chatFocus = false // as after a first Esc out of its message box
	esc := tea.KeyMsg{Type: tea.KeyEsc}
	m, _ = key(m, esc)
	if selected(m) != "p-id" || m.chatFocus {
		t.Fatalf("Esc on the child selects its parent and stays out of its box: %s, focus %v", selected(m), m.chatFocus)
	}
	m, _ = key(m, esc)
	if selected(m) != "gp-id" {
		t.Fatalf("Esc again selects the grandparent: %s", selected(m))
	}
	m, _ = key(m, esc)
	if m.cursor != 0 || m.chatFocus {
		t.Errorf("at the top Esc goes back to the top: cursor %d", m.cursor)
	}

	m.textInput.SetValue("work") // matches all four, listed flat
	m.updateFilter()
	m = moveTo(t, m, "c-id")
	m.chatFocus = false
	if d := m.filtered[m.cursor].depth; d != 0 {
		t.Fatalf("a search lists the child flat: depth %d", d)
	}
	m, _ = key(m, esc)
	if m.textInput.Value() != "" || selected(m) != "c-id" || m.chatFocus {
		t.Errorf("Esc on a flat match clears the search and stays on it: %q, on %s", m.textInput.Value(), selected(m))
	}
}

// In the message box, the first Esc only leaves the box; the next walks up.
func TestEscLeavesTheMessageBoxBeforeWalkingUp(t *testing.T) {
	m := moveTo(t, escFamily(t), "c-id")
	m.chatFocus = true
	esc := tea.KeyMsg{Type: tea.KeyEsc}
	m, _ = key(m, esc)
	if m.chatFocus || selected(m) != "c-id" {
		t.Fatalf("the first Esc leaves the box, the child still selected: focus %v, %s", m.chatFocus, selected(m))
	}
	m, _ = key(m, esc)
	if selected(m) != "p-id" {
		t.Errorf("the next Esc selects the parent: %s", selected(m))
	}
}

// A popup that owns the keyboard keeps its own Esc: it closes, and the
// selection stays where it was.
func TestEscInAPopupLeavesTheSelection(t *testing.T) {
	m := moveTo(t, escFamily(t), "c-id")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	if !m.helpOpen {
		t.Fatal("? on an empty search opens help")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.helpOpen || selected(m) != "c-id" {
		t.Errorf("Esc closes help and leaves the child selected: open %v, %s", m.helpOpen, selected(m))
	}
}

// bigFoldModel is an orchestrator, boss, with one running child and 50
// closed ones, the first of which, nest, has 30 closed children of its own:
// enough that an open fold runs off the screen, with one fold inside another.
func bigFoldModel(t *testing.T) model {
	t.Helper()
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	now := time.Now().UTC()
	conv := func(id string, ago time.Duration) transcript.Conversation {
		return transcript.Conversation{SessionID: id + "-id", Title: id, LastTimestamp: now.Add(-ago).Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	}
	convs := []transcript.Conversation{conv("boss", time.Minute), conv("busy", time.Minute), conv("nest", 2*time.Hour)}
	recs := map[string]string{"busy": "boss", "nest": "boss"}
	for i := range 49 {
		name := fmt.Sprintf("old-%02d", i)
		convs = append(convs, conv(name, time.Hour+time.Duration(i)*time.Minute))
		recs[name] = "boss"
	}
	for i := range 30 {
		name := fmt.Sprintf("inner-%02d", i)
		convs = append(convs, conv(name, 3*time.Hour+time.Duration(i)*time.Minute))
		recs[name] = "nest"
	}
	if err := sessions.WithParents(func(f *sessions.ParentsFile) bool {
		for child, parent := range recs {
			f.Parents[child] = sessions.ParentRec{Child: child, Parent: parent}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 110, 40
	m.marks = &sessionMarks{Since: now.Add(-30 * time.Minute), Seen: map[string]time.Time{}}
	seedMarks(t, m.marks)
	m.live = map[string]bool{"boss-id": true, "busy-id": true}
	m.chatStatus = map[string]sessions.SessionStat{"boss-id": {Status: "idle"}, "busy-id": {Status: "idle"}}
	m.launchLoaded = false
	m.refilter()
	return m
}

func countPrefix(m model, prefix string) int {
	n := 0
	for _, it := range m.filtered {
		if strings.HasPrefix(it.conv.Title, prefix) {
			n++
		}
	}
	return n
}

// foldRow is the row of a fold's heading (or with footer, its footer).
func foldRow(rows []listRow, id string, footer bool) int {
	return slices.IndexFunc(rows, func(r listRow) bool { return r.fold == id && r.line.open && r.line.footer == footer })
}

// foldEnd is the last row listed in the open fold id, -1 if none is.
func foldEnd(rows []listRow, id string) int {
	end := -1
	for r, row := range rows {
		for f := row.in; f != nil; f = f.in {
			if f.id == id {
				end = r
			}
		}
	}
	return end
}

// An open fold lists foldPage closed sessions, its heading saying more are
// behind it, with no footer, and lists more each time its last row listed
// scrolls into view.
func TestOpenFoldListsMoreAsItScrolls(t *testing.T) {
	m := bigFoldModel(t)
	if n := countPrefix(m, "old-"); n != 0 {
		t.Fatalf("the fold starts closed: %d listed", n)
	}
	selectTitle(&m, "boss")
	m, _ = chord(m, "c")
	if n := countPrefix(m, "old-") + countPrefix(m, "nest"); n != foldPage {
		t.Errorf("opening lists one page: %d", n)
	}
	rows := m.listRows()
	h := foldRow(rows, "boss-id", false)
	if h < 0 || !strings.Contains(strip2(rows[h].header), "└ ▾ 50 closed") || !strings.Contains(strip2(rows[h].header), " · 20 listed so far") {
		t.Fatalf("the heading counts all 50 and says more are behind it: %v", h)
	}
	if f := foldRow(rows, "boss-id", true); f >= 0 {
		t.Errorf("no footer ends a tree's fold: %d", f)
	}
	for range 200 { // down to the end of the list
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if n := countPrefix(m, "old-") + countPrefix(m, "nest"); n != 50 {
		t.Errorf("scrolling to the fold's end lists the rest: %d", n)
	}
	rows = m.listRows()
	if h := foldRow(rows, "boss-id", false); h < 0 || strings.Contains(rows[h].header, "listed") || !strings.Contains(strip2(rows[h].header), "└ ▾ 50 closed") {
		t.Errorf("all listed, the heading just counts them")
	}
	selectTitle(&m, "old-05")
	m, _ = chord(m, "c") // closed and opened again: back to the first page
	selectTitle(&m, "boss")
	m, _ = chord(m, "c")
	if n := countPrefix(m, "old-") + countPrefix(m, "nest"); n != foldPage {
		t.Errorf("opened again, one page: %d", n)
	}
}

// stickyFold pins a fold's heading only while the view starts inside the
// fold with the heading above it: not on the heading, not past its last
// row; the innermost of two nested folds.
func TestStickyFoldBoundaries(t *testing.T) {
	m := bigFoldModel(t)
	m.openClosed = map[string]bool{"boss-id": true, "nest-id": true}
	m.foldShown = map[string]int{"boss-id": 50, "nest-id": 30}
	m.refilter()
	rows := m.listRows()
	h, f := foldRow(rows, "boss-id", false), foldEnd(rows, "boss-id")
	ih, iff := foldRow(rows, "nest-id", false), foldEnd(rows, "nest-id")
	if h < 0 || f < 0 || ih < 0 || iff < 0 || !(h < ih && ih < iff && iff <= f) {
		t.Fatalf("nest's fold sits inside boss's: %d %d %d %d", h, ih, iff, f)
	}
	if got := strip2(rows[ih].header); !strings.Contains(got, "     └ ▾ 30 closed") || !strings.HasPrefix(strings.TrimLeft(strip2(rows[h].header), " "), "└ ▾ 50 closed") {
		t.Errorf("nest's own fold nests under nest, inside boss's: %q under %q", got, strip2(rows[h].header))
	}
	at := func(start int) string {
		l, ok := stickyFold(rows, start)
		if !ok {
			return ""
		}
		return l.id
	}
	type want struct {
		start int
		want  string
	}
	cases := []want{
		{h, ""}, {h + 1, "boss-id"}, {ih - 1, "boss-id"}, {ih, "boss-id"}, {ih + 1, "nest-id"}, {iff, "nest-id"}, {f + 1, ""},
	}
	if iff < f { // nest is not the last of boss's closed sessions
		cases = append(cases, want{iff + 1, "boss-id"}, want{f, "boss-id"})
	}
	for _, c := range cases {
		if got := at(c.start); got != c.want {
			t.Errorf("view starting at %d (heading %d, inner %d-%d, end %d): pinned %q, want %q", c.start, h, ih, iff, f, got, c.want)
		}
	}
}

// Scrolled into an open fold, its heading is pinned on the list's top row in
// both layouts, the rows below it are where a click lands, and a click on
// the heading, pinned or in its place, closes the fold.
func TestPinnedFoldHeadingAndClicks(t *testing.T) {
	open := func() model { // a fresh model each time: a click closes the fold in the maps it shares
		m := bigFoldModel(t)
		m.openClosed = map[string]bool{"boss-id": true}
		m.foldShown = map[string]int{"boss-id": 50}
		m.refilter()
		return m
	}
	m := open()
	selectTitle(&m, "old-30")
	m.noteListTop()
	listTop, listHeight, _ := m.listLayout()
	rows := m.listRows()
	vp := m.listView(rows, listHeight)
	start, pin, body := vp.start, vp.fold, vp.body
	if pin == nil || pin.id != "boss-id" || body != listHeight-1 || start <= foldRow(rows, "boss-id", false) {
		t.Fatalf("boss's heading is pinned (start %d): %v", start, pin)
	}
	lines := strings.Split(strip2(m.View()), "\n")
	if !strings.Contains(lines[listTop], "└ ▾ 50 closed · ^X C hide") {
		t.Errorf("the top list row is the pinned heading: %q", lines[listTop])
	}
	if rows[start].item >= 0 && !strings.Contains(lines[listTop+1], m.filtered[rows[start].item].conv.Title) {
		t.Errorf("the row under the pin is the view's first: %q", lines[listTop+1])
	}
	// a click on the row under the pin selects what's drawn there
	r := start
	for rows[r].item < 0 {
		r++
	}
	clicked := m.handleMouse(tea.MouseMsg{X: 4, Y: listTop + 1 + r - start, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if clicked.cursor != rows[r].item {
		t.Errorf("a click under the pin selects that row: %d, want %d", clicked.cursor, rows[r].item)
	}
	closed := m.handleMouse(tea.MouseMsg{X: 4, Y: listTop, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if countPrefix(closed, "old-") != 0 || closed.filtered[closed.cursor].conv.Title != "boss" {
		t.Errorf("a click on the pin closes the fold, the selection on its owner")
	}

	m = open()
	selectTitle(&m, "boss") // the top: the heading in its own place
	m.noteListTop()
	rows = m.listRows()
	vp = m.listView(rows, listHeight)
	start, pin = vp.start, vp.fold
	h := foldRow(rows, "boss-id", false)
	if pin != nil || h < start || h >= start+listHeight {
		t.Fatalf("the heading is in view, unpinned: %d from %d", h, start)
	}
	closed = m.handleMouse(tea.MouseMsg{X: 4, Y: listTop + h - start, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if countPrefix(closed, "old-") != 0 {
		t.Errorf("a click on the heading closes the fold")
	}
}

// topFoldModel turns the list's own fold on and lists, all made up:
//
//	boss (running) ─ kid (closed, behind boss's own fold)
//	pin  (pinned, closed)
//	now  (running), cool (stopped 10 minutes ago)
//	old-claude, old-agy, older-agy (closed for days: Claude and agy)
//
// plus extra closed sessions named extra-NN, oldest last.
func topFoldModel(t *testing.T, extra int) model {
	t.Helper()
	foldsTop = true
	t.Cleanup(func() { foldsTop = false })
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	if err := sessions.WithParents(func(f *sessions.ParentsFile) bool {
		f.Parents["kid"] = sessions.ParentRec{Child: "kid", Parent: "boss"}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	conv := func(id string, ago time.Duration, kind string) transcript.Conversation {
		return transcript.Conversation{SessionID: id + "-id", Title: id, Kind: kind, LastTimestamp: now.Add(-ago).Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	}
	day := 24 * time.Hour
	convs := []transcript.Conversation{
		conv("boss", time.Minute, ""), conv("kid", 2*day, ""), conv("pin", 5*day, ""),
		conv("now", time.Minute, ""), conv("cool", 10*time.Minute, ""),
		conv("old-claude", day, ""), conv("old-agy", 3*day, transcript.KindAgy), conv("older-agy", 4*day, transcript.KindAgy),
	}
	for i := range extra {
		convs = append(convs, conv(fmt.Sprintf("extra-%02d", i), 5*day+time.Duration(i)*time.Minute, ""))
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 110, 40
	m.marks = &sessionMarks{Since: now.Add(-30 * time.Minute), Seen: map[string]time.Time{}, Pinned: []string{"pin-id"}}
	seedMarks(t, m.marks)
	m.live = map[string]bool{"boss-id": true, "now-id": true}
	m.chatStatus = map[string]sessions.SessionStat{"boss-id": {Status: "idle"}, "now-id": {Status: "idle"}}
	m.launchLoaded = false
	m.refilter()
	return m
}

// With every session closed the fold is all there is: ^X C still opens it,
// and so does going to one of them.
func TestFoldOpensWhenEverySessionIsClosed(t *testing.T) {
	closed := func() model {
		m := topFoldModel(t, 0)
		m.items = slices.DeleteFunc(m.items, func(it listItem) bool { return !strings.HasPrefix(it.conv.Title, "old") })
		m.live = nil
		m.refilter()
		if len(m.filtered) != 0 || !strings.Contains(strip2(m.View()), "▸ 3 closed") {
			t.Fatalf("all three are folded away: %v\n%s", order(m), strip2(m.View()))
		}
		return m
	}
	m, _ := chord(closed(), "c")
	if got := strings.Join(order(m), ","); got != "old-claude,old-agy,older-agy" {
		t.Errorf("^X C lists them: %q", got)
	}
	m = closed()
	m.selectSession("old-agy-id")
	if m.selectedSession() != "old-agy-id" {
		t.Errorf("going to one selects it: %q, %s", m.selectedSession(), m.errorMsg)
	}
}

// Closed top-level sessions with no parent, agy ones too, wait behind one
// "▸ N closed" line at the end of the list, closed by default; running,
// just-stopped and pinned sessions stay, and an orchestrator's closed child
// stays behind its parent's own fold.
func TestClosedTopLevelSessionsFold(t *testing.T) {
	m := topFoldModel(t, 0)
	got := shownTitles(m)
	for _, title := range []string{"boss", "pin", "now", "cool"} {
		if !got[title] {
			t.Errorf("%s stays listed: %v", title, got)
		}
	}
	for _, title := range []string{"old-claude", "old-agy", "older-agy", "kid"} {
		if got[title] {
			t.Errorf("%s is folded away: %v", title, got)
		}
	}
	v := strip2(m.View())
	if !strings.Contains(v, "▸ 3 closed") {
		t.Errorf("the list's own fold counts the three:\n%s", v)
	}
	if !strings.Contains(v, "└ ▸ 1 closed") {
		t.Errorf("boss's own fold is unchanged:\n%s", v)
	}
	rows := m.listRows()
	top := slices.IndexFunc(rows, func(r listRow) bool { return r.fold == topFoldID })
	if top < 0 || top != len(rows)-1 {
		t.Fatalf("the list's own line ends the list: row %d of %d", top, len(rows))
	}
	if strings.Contains(strip2(rows[top].header), "└") {
		t.Errorf("no tree connector at the top level: %q", strip2(rows[top].header))
	}
	last := rows[top-2] // the line follows the rest section's last session
	if last.item < 0 || m.filtered[last.item].conv.Title != "cool" {
		t.Errorf("the line sits after the rest's open sessions")
	}

	// ^X C from a rest row opens it: heading, the closed ones after the
	// open ones, newest first, then a footer.
	selectTitle(&m, "now")
	m, _ = chord(m, "c")
	if got := strings.Join(order(m)[len(order(m))-4:], ","); got != "cool,old-claude,old-agy,older-agy" {
		t.Errorf("opened, the closed ones follow the open ones: %s", got)
	}
	v = strip2(m.View())
	if !strings.Contains(v, "▾ 3 closed") || !strings.Contains(v, "▴ hide 3 closed") {
		t.Errorf("heading and footer:\n%s", v)
	}
	if m.filtered[m.cursor].conv.Title != "now" {
		t.Errorf("the selection stays put")
	}
	if id, _, ok := m.foldOwner(m.cursor); !ok || id != topFoldID {
		t.Errorf("^X C from a rest row is the list's own fold: %q %v", id, ok)
	}
	selectTitle(&m, "old-agy")
	m, _ = chord(m, "c") // closed from inside: the selection lands nearby
	if shownTitles(m)["old-agy"] || !strings.Contains(strip2(m.View()), "▸ 3 closed") {
		t.Errorf("^X C from a closed row hides them again")
	}

	// A search shows every match, folded or not.
	m.textInput.SetValue("agy")
	m.updateFilter()
	if got := shownTitles(m); !got["old-agy"] || !got["older-agy"] {
		t.Errorf("a search shows the folded sessions: %v", got)
	}
	if m.hasTopFold() {
		t.Errorf("a search draws no fold line")
	}
}

// With no orchestrator set up, a closed tree goes behind the list's own fold
// whole, and shows there with its connectors and its own fold inside it.
func TestTopFoldHoldsAClosedTree(t *testing.T) {
	m := topFoldModel(t, 0)
	delete(m.live, "boss-id")
	ageItem(&m, "boss-id", 2*time.Hour)
	m.refilter()
	if got := shownTitles(m); got["boss"] || got["kid"] || !got["now"] {
		t.Fatalf("boss's tree is folded away: %v", order(m))
	}
	m.openClosed = map[string]bool{topFoldID: true, "boss-id": true}
	m.refilter()
	v := strip2(m.View())
	if !strings.Contains(v, "▾ 4 closed") || !strings.Contains(v, "└ ▾ 1 closed") || !strings.Contains(v, "└ ✻ · kid") {
		t.Errorf("both folds open, one inside the other:\n%s", v)
	}
	for _, it := range m.filtered {
		if it.conv.Title == "kid" && (it.fold == nil || it.fold.id != "boss-id" || it.fold.in == nil || it.fold.in.id != topFoldID) {
			t.Errorf("kid's fold sits inside the list's own: %+v", it.fold)
		}
	}
	noDuplicates(t, m)
}

// With nothing open in the rest section, the line still ends the list,
// parted from the pins by a blank row, and ^X C from a pinned row opens it.
func TestTopFoldWithNoOpenRestSession(t *testing.T) {
	m := topFoldModel(t, 0)
	m.live = map[string]bool{}
	ageItem(&m, "boss-id", 2*time.Hour)
	ageItem(&m, "cool-id", 2*time.Hour)
	ageItem(&m, "now-id", 2*time.Hour)
	m.refilter()
	rows := m.listRows()
	n := len(rows)
	if rows[n-1].fold != topFoldID || rows[n-2].item >= 0 || rows[n-2].header != "" {
		t.Fatalf("a blank row then the line: %+v", rows[n-2:])
	}
	if !strings.Contains(strip2(rows[n-1].header), "▸ 6 closed") {
		t.Errorf("all six top-level sessions are behind it: %q", strip2(rows[n-1].header))
	}
	selectTitle(&m, "pin")
	m, _ = chord(m, "c")
	if !shownTitles(m)["now"] {
		t.Errorf("^X C from the pins opens the list's own fold when the rest is all behind it")
	}
	rows = m.listRows()
	h := foldRow(rows, topFoldID, false)
	if h < 1 || rows[h-1].header != "" || rows[h-1].item >= 0 {
		t.Errorf("opened, its heading leads the rest after the blank row: %d", h)
	}
}

// An open top fold lists foldPage sessions at a time, as a parent's does,
// and Tab or a link to a session behind it opens it.
func TestTopFoldPagesAndOpensForASelection(t *testing.T) {
	m := topFoldModel(t, 40)
	m.openClosed = map[string]bool{topFoldID: true}
	m.refilter()
	if n := countPrefix(m, "old") + countPrefix(m, "extra-"); n != foldPage {
		t.Errorf("one page listed: %d", n)
	}
	rows := m.listRows()
	f := foldRow(rows, topFoldID, true)
	if f < 0 || !strings.Contains(strip2(rows[f].header), "▴ hide 43 closed") || !strings.Contains(strip2(rows[f].header), " · 20 listed so far") {
		t.Fatalf("the footer says how many are behind it")
	}

	m = topFoldModel(t, 40)
	m.selectSession("extra-39-id")
	if m.filtered[m.cursor].conv.Title != "extra-39" || !m.openClosed[topFoldID] {
		t.Errorf("selecting a folded session opens its fold far enough to list it")
	}
	m = topFoldModel(t, 0)
	m.selectSession("kid-id")
	if m.filtered[m.cursor].conv.Title != "kid" || !m.openClosed["boss-id"] {
		t.Errorf("selecting a parent's closed session opens the parent's fold")
	}
}

// A closed line colours only its label (▸ N closed and the like) in
// foldColour: the tree's connectors are the grey every row's connectors are,
// and a hint (" · ^X C", only on the selection's fold) is dim, as key hints are. Every kind of closed line, in both
// layouts.
func TestClosedLineColoursOnlyItsLabel(t *testing.T) {
	const grey, accent = "\033[90m", "\033[" + foldColour + "m"
	cases := []struct {
		name        string
		line        closedLine
		sticky      bool
		conn, label string
		hint        string
	}{
		{"closed", closedLine{n: 148, guides: "│ "}, false, "│ └ ", "▸ 148 closed", ""},
		{"open", closedLine{n: 3, open: true, shown: 3, guides: "│ "}, false, "│ └ ", "▾ 3 closed", ""},
		{"open, partly listed", closedLine{n: 50, open: true, shown: 20, guides: "│ "}, false, "│ └ ", "▾ 50 closed", " · 20 listed so far"},
		{"top footer", closedLine{n: 50, open: true, footer: true, shown: 20, top: true}, false, "", "▴ hide 50 closed", " · 20 listed so far"},
		{"sticky", closedLine{n: 50, open: true, shown: 20, guides: "│ "}, true, "│ └ ", "▾ 50 closed", " · ^X C hide"},
		{"top", closedLine{n: 5, top: true}, false, "", "▸ 5 closed", ""},
		{"top sticky", closedLine{n: 5, open: true, top: true}, true, "", "▾ 5 closed", " · ^X C hide"},
	}
	for _, c := range cases {
		m := model{}
		got := m.closedLineText(c.line)
		if c.sticky {
			got = m.stickyText(c.line)
		}
		want := accent + c.label + "\033[0m"
		if c.hint != "" {
			want += grey + c.hint + "\033[0m"
		}
		if c.conn != "" {
			want = grey + c.conn + "\033[0m" + want
		}
		if !strings.HasSuffix(got, want) {
			t.Errorf("%s: got %q, want it to end %q", c.name, got, want)
		}
		if strings.Count(got, accent) != 1 {
			t.Errorf("%s: the accent should colour the label alone: %q", c.name, got)
		}
	}
}

// foldFixtures are lists that fold sessions away: the list's own fold with
// an orchestrator's fold inside it, closed and open (a page shown), and
// nested orchestrator folds.
var foldFixtures = map[string]func(*testing.T) model{
	"top fold closed": func(t *testing.T) model { return topFoldModel(t, 30) },
	"top fold open": func(t *testing.T) model {
		m := topFoldModel(t, 30)
		m.openClosed = map[string]bool{topFoldID: true}
		m.refilter()
		return m
	},
	"top fold open on a closed tree": func(t *testing.T) model {
		m := topFoldModel(t, 30)
		delete(m.live, "boss-id")
		ageItem(&m, "boss-id", 2*time.Hour)
		m.openClosed = map[string]bool{topFoldID: true, "boss-id": true}
		m.refilter()
		return m
	},
	"under the orchestrator": func(t *testing.T) model { return underOrchestrator(t) },
	"under the orchestrator, fold open": func(t *testing.T) model {
		m := underOrchestrator(t)
		m.openClosed = map[string]bool{"main-id": true}
		m.refilter()
		return m
	},
	"tree folds": closedFixture,
	"big open fold": func(t *testing.T) model {
		m := bigFoldModel(t)
		m.openClosed = map[string]bool{"boss-id": true}
		m.refilter()
		return m
	},
}

// listShape is everything sortList decides about the list, row by row
// (order, nesting, sections, folds and their lines), then what it folded away.
func listShape(m model) []string {
	line := func(l *closedLine) string {
		if l == nil {
			return "-"
		}
		return fmt.Sprintf("%s/%d/%v/%v/%d/%v/%q", l.id, l.n, l.open, l.footer, l.shown, l.top, l.guides)
	}
	var out []string
	for _, it := range m.filtered {
		var after []string
		for _, l := range it.linesAfter {
			after = append(after, line(&l))
		}
		out = append(out, fmt.Sprintf("%s depth=%d family=%d tree=%v kids=%d guides=%q last=%v cooling=%v closedKids=%d hide=%v fold=%s foldDepth=%d before=%s after=%v",
			it.conv.SessionID, it.depth, it.familyState, it.tree, it.kids, it.guides, it.lastKid, it.cooling, it.closedKids, it.hideClosed,
			line(it.fold), it.foldDepth, line(it.lineBefore), after))
	}
	return append(out, fmt.Sprintf("away=%v end=%s", slices.Sorted(slices.Values(m.foldedAway)), line(m.topFoldEnd)))
}

// noDuplicates fails when a session is listed twice, or listed and folded away.
func noDuplicates(t *testing.T, m model) {
	t.Helper()
	seen := map[string]bool{}
	for _, it := range m.filtered {
		if seen[it.conv.SessionID] {
			t.Errorf("%s is listed twice", it.conv.SessionID)
		}
		seen[it.conv.SessionID] = true
	}
	for _, id := range m.foldedAway {
		if seen[id] {
			t.Errorf("%s is listed and folded away", id)
		}
		seen[id] = true
	}
}

// Sorting again puts the folded sessions back and takes them out again
// without changing anything: after any number of sorts, and after a live
// tick changes a folded-away session, the list is what a fresh sort of the
// same sessions gives, with the selection kept; a search still shows every
// match, folding nothing.
func TestSortingAgainMatchesAFreshSort(t *testing.T) {
	for name, build := range foldFixtures {
		t.Run(name, func(t *testing.T) {
			m := build(t)
			if len(m.foldedAway) == 0 {
				t.Fatal("the fixture folds sessions away")
			}
			want := listShape(m)
			m.cursor = len(m.filtered) / 2
			sel := m.filtered[m.cursor].conv.SessionID
			for range 3 {
				m.sortList()
			}
			if got := listShape(m); !slices.Equal(got, want) {
				t.Errorf("sorting again changes the list:\ngot  %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
			}
			if got := m.filtered[m.cursor].conv.SessionID; got != sel {
				t.Errorf("the selection moved: %s, want %s", got, sel)
			}
			noDuplicates(t, m)

			// A live tick brings a folded-away session back into the list
			// itself, still closed: sorting mustn't add it a second time.
			away := m.foldedAway[len(m.foldedAway)/2]
			i, ok := m.itemAt(away)
			if !ok {
				t.Fatalf("%s isn't in the items", away)
			}
			c := m.items[i].conv
			c.Messages = append(slices.Clone(c.Messages), transcript.Message{Role: "assistant", Text: "y", Ts: c.LastTimestamp})
			c.ReadAt = time.Now()
			m.applyLive([]transcript.Conversation{c})
			m.sortList()
			noDuplicates(t, m)
			fresh := m
			fresh.refilter()
			if got, want := listShape(m), listShape(fresh); !slices.Equal(got, want) {
				t.Errorf("after a live tick the list isn't a fresh sort's:\ngot  %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
			}
			if got := m.filtered[m.cursor].conv.SessionID; got != sel {
				t.Errorf("the live tick moved the selection: %s, want %s", got, sel)
			}

			m.textInput.SetValue(c.Title) // not m.items[i]: the live tick re-sorted m.items
			m.updateFilter()
			if len(m.foldedAway) != 0 || !slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == away }) {
				t.Errorf("a search folds nothing and lists %s: %d folded away", away, len(m.foldedAway))
			}
		})
	}
}

// A sort keeps m.filtered's array: the folds take sessions out in place and
// putting them back appends into the room they left, so no sort copies the
// whole list (each sort did, through foldTop's slices.Concat, about 17% of
// the TUI's allocations; BenchmarkSortListFolded measures it).
func TestSortListKeepsItsArray(t *testing.T) {
	for name, build := range foldFixtures {
		t.Run(name, func(t *testing.T) {
			m := build(t)
			if len(m.foldedAway) == 0 {
				t.Fatal("the fixture folds sessions away")
			}
			array := &m.filtered[0]
			for range 3 {
				m.sortList()
				if &m.filtered[0] != array {
					t.Fatal("a sort copied the list into a new array")
				}
			}
		})
	}
}

func TestLiveLaunchIdentity(t *testing.T) {
	row := func(id, name, at string) transcript.Conversation {
		return transcript.Conversation{Kind: transcript.KindCodex, SessionID: id, Title: name, LastTimestamp: at}
	}
	m := model{launchLoaded: true, live: map[string]bool{}, items: buildItems([]transcript.Conversation{
		row("a", "tower", "1"), row("b", "tower", "4"), row("w", "scout", "2"), row("a", "tower", "3"),
	})}
	m.launchRecs.Parents = map[string]sessions.ParentRec{"scout": {Child: "scout", ChildID: "w", Parent: "tower", ParentID: "a"}}
	if len(m.items) != 3 || m.items[2].conv.LastTimestamp != "3" {
		t.Fatal("expected latest rollout per thread")
	}
	check := func(want string) {
		t.Helper()
		if got := m.launchParents()["w"]; got != want {
			t.Fatalf("parent %q, want %q", got, want)
		}
	}
	check("b")
	m.live["a"] = true
	check("a")
	m.items[2].conv.Title = "renamed"
	m.gen++
	check("a")
	delete(m.live, "a")
	m.live["b"] = true
	check("b")
	m.items[0].conv.Title = "other"
	m.listGen++
	check("a")
}

// underOrchestrator is topFoldModel's list with an orchestrator set up, main,
// started before them all. Only task is recorded as launched by it.
func underOrchestrator(t *testing.T) model {
	t.Helper()
	m := topFoldModel(t, 0)
	sessions.WithParents(func(f *sessions.ParentsFile) bool {
		f.Parents["task"] = sessions.ParentRec{Child: "task", Parent: "main"}
		return true
	})
	at := time.Now().UTC().Format(time.RFC3339)
	for _, name := range []string{"main", "task"} {
		m.items = append(m.items, buildItems([]transcript.Conversation{{SessionID: name + "-id", Title: name, IsCustomTitle: true, FirstTimestamp: "2026-01-02T03:04:05Z", LastTimestamp: at,
			Messages: []transcript.Message{{Role: "user", Text: "x"}}}})...)
		m.live[name+"-id"] = true
		m.chatStatus[name+"-id"] = sessions.SessionStat{Status: "idle"}
	}
	m.orchID = "main-id"
	m.launchLoaded = false
	m.gen++
	m.refilter()
	return m
}

// With an orchestrator set up, every session with no parent is drawn under
// it, another parent's tree whole: one tree, no heading, no list and no
// closed fold of its own below it, and no pinned section.
func TestEverythingSitsUnderTheOrchestrator(t *testing.T) {
	m := underOrchestrator(t)
	if m.filtered[0].conv.Title != "main" {
		t.Fatalf("the orchestrator first: %v", order(m))
	}
	depth := map[string]int{}
	for _, it := range m.filtered {
		depth[it.conv.Title] = it.depth
		if sectionOf(it.familyState) != orchestratorSec {
			t.Errorf("%s in section %d", it.conv.Title, sectionOf(it.familyState))
		}
	}
	for title, want := range map[string]int{"main": 0, "task": 1, "boss": 1, "now": 1, "cool": 1, "pin": 1} {
		if d, ok := depth[title]; !ok || d != want {
			t.Errorf("%s at depth %d (listed %v), want %d", title, d, ok, want)
		}
	}
	for _, title := range []string{"old-claude", "old-agy", "older-agy", "kid"} {
		if _, ok := depth[title]; ok {
			t.Errorf("%s waits behind a fold: %v", title, order(m))
		}
	}
	if m.hasTopFold() {
		t.Error("the list has no closed fold of its own")
	}
	v := strip2(m.View())
	if strings.Contains(v, "orchestrator") || !strings.Contains(v, "└ ▸ 3 closed") || !strings.Contains(v, "└ ▸ 1 closed") || strings.Contains(v, "pinned") {
		t.Errorf("no heading, the closed ones but the pin in the orchestrator's own fold, boss's kid in boss's:\n%s", v)
	}

	selectTitle(&m, "main")
	m, _ = chord(m, "c")
	if got := shownTitles(m); !got["old-claude"] || !got["old-agy"] || !got["older-agy"] || got["kid"] {
		t.Errorf("^X C on the orchestrator shows them: %v", order(m))
	}
	selectTitle(&m, "old-agy")
	if p := m.parentRow(m.cursor); p != 0 {
		t.Errorf("Esc goes up to the row it's drawn under: %d", p)
	}

	// A search is one flat list.
	m.textInput.SetValue("old")
	m.updateFilter()
	for _, it := range m.filtered {
		if it.depth != 0 || it.familyState != restSec || it.tree {
			t.Errorf("%s: depth %d, section %d, tree %v in a search", it.conv.Title, it.depth, it.familyState, it.tree)
		}
	}
}

// An orchestrator that isn't listed draws nothing under it: the ordinary
// list, its pinned section and its own fold, as with none set up.
func TestOrchestratorNotListedChangesNothing(t *testing.T) {
	m := underOrchestrator(t)
	m.orchID = "gone-id"
	m.refilter()
	if !m.hasTopFold() || slices.ContainsFunc(m.filtered, func(it listItem) bool { return sectionOf(it.familyState) == orchestratorSec }) {
		t.Errorf("not listed: the ordinary list: %v", order(m))
	}
}

// The orchestrator never goes under anything, and parents that name each
// other (each other's child by the records) still list every session once.
func TestOrchestratorNestingSurvivesALoop(t *testing.T) {
	m := underOrchestrator(t)
	m.reloadParents()
	m.launchRes = map[string]string{"main-id": "now-id", "now-id": "cool-id", "cool-id": "now-id"}
	m.launchListGen, m.launchEditGen = m.listGen, m.gen
	m.sortList()
	if m.filtered[0].conv.Title != "main" || m.filtered[0].depth != 0 {
		t.Errorf("the orchestrator stays on top: %v", order(m))
	}
	noDuplicates(t, m)
	if n := len(m.filtered) + len(m.foldedAway); n != len(m.items) {
		t.Errorf("%d listed or folded away of %d: %v", n, len(m.items), order(m))
	}
}

// Sitting under the orchestrator is only how the list is drawn: no parent is
// recorded, and nothing that follows a session's real parent or children
// sees one. A recorded parent would let ccs watch close a session the user
// started, and resuming one would open the orchestrator too.
func TestSittingUnderTheOrchestratorIsDrawingOnly(t *testing.T) {
	m := underOrchestrator(t)
	before, _ := os.ReadFile(sessions.ParentsPath())
	m.sortList()
	if after, _ := os.ReadFile(sessions.ParentsPath()); string(after) != string(before) {
		t.Errorf("the records changed:\n%s\nwas\n%s", after, before)
	}
	parents := m.launchParents()
	for _, id := range []string{"now-id", "boss-id", "old-claude-id"} {
		if p, ok := parents[id]; ok {
			t.Errorf("%s has a parent: %s", id, p)
		}
	}
	if got := m.launchKids["main-id"]; !slices.Equal(got, []string{"task-id"}) {
		t.Errorf("the orchestrator's children are the ones it launched: %v", got)
	}

	delete(m.live, "main-id") // a closed orchestrator isn't reopened with them
	m.sortList()
	for _, id := range []string{"old-claude-id", "task-id"} {
		i, ok := m.itemAt(id)
		if !ok {
			t.Fatalf("%s isn't in the items", id)
		}
		has := m.closedParent(m.items[i].conv) != nil
		if want := id == "task-id"; has != want {
			t.Errorf("%s: resuming it resumes the orchestrator: %v, want %v", id, has, want)
		}
	}
}

// A branched session is drawn under its original's parent, not straight
// under the orchestrator as a session with no parent is.
func TestBranchIsDrawnUnderItsOriginalsParent(t *testing.T) {
	m := underOrchestrator(t)
	sessions.WithParents(func(f *sessions.ParentsFile) bool {
		f.Parents["origin"] = sessions.ParentRec{Child: "origin", ChildID: "origin-id", Parent: "task", ParentID: "task-id"}
		return true
	})
	at := time.Now().UTC().Format(time.RFC3339)
	items := buildItems([]transcript.Conversation{
		{SessionID: "branch-id", Title: "carry on (Branch)", IsCustomTitle: true, ForkedFrom: "origin-id", LastTimestamp: at, Messages: []transcript.Message{{Role: "user", Text: "x"}}},
		{SessionID: "stray-id", Title: "stray (Branch)", IsCustomTitle: true, ForkedFrom: "unknown-id", LastTimestamp: at, Messages: []transcript.Message{{Role: "user", Text: "x"}}},
	})
	recordBranchParents(items)
	m.items = append(m.items, items...)
	m.live["branch-id"], m.live["stray-id"] = true, true
	m.launchLoaded = false
	m.gen++
	m.refilter()
	for id, want := range map[string]string{"branch-id": "task", "stray-id": "main"} {
		i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
		if i < 0 {
			t.Fatalf("%s isn't listed: %v", id, order(m))
		}
		if p := m.parentRow(i); p < 0 || m.filtered[p].conv.Title != want {
			t.Errorf("%s under row %d, want %s: %v", id, p, want, order(m))
		}
	}
}

// The open closed-sessions line fits the list at the size ccs is mostly used
// at, and is cut with … on a list too narrow for it.
func TestClosedLineFitsTheList(t *testing.T) {
	m := bigFoldModel(t)
	selectTitle(&m, "boss")
	m, _ = chord(m, "c")
	m.height = 40
	for _, w := range []int{190, 80} {
		m.width = w
		sw := m.sidebarWidth()
		var line string
		for _, l := range strings.Split(strip2(m.View()), "\n") {
			if strings.Contains(l, "▾ ") && strings.Contains(l, " closed") {
				line = strings.TrimRight(ansi.Truncate(l, sw, ""), " ")
			}
		}
		if whole := strings.HasSuffix(line, "20 listed so far"); line == "" || !whole && !strings.HasSuffix(line, "…") || w == 190 && !whole {
			t.Errorf("%d wide, a list of %d: %q", w, sw, line)
		}
	}
}
