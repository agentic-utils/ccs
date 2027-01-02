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

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const decPR = "https://github.com/example/shop/pull/12"

// decModel is listModel's boss with a worker, and a record of made-up
// decisions in a fresh folder.
func decModel(t testing.TB, more ...decisions.Decision) model {
	t.Helper()
	dir, was := t.TempDir(), decisions.Dir
	decisions.Dir = func() string { return dir }
	t.Cleanup(func() { decisions.Dir = was })
	m := listModel(t)
	now := time.Now().UTC()
	worker := transcript.Conversation{SessionID: "w", Title: "worker", IsCustomTitle: true, LastTimestamp: now.Add(-time.Minute).Format(time.RFC3339),
		Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	m.items = append(m.items, buildItems([]transcript.Conversation{worker})...)
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	if err := sessions.WithParents(func(f *sessions.ParentsFile) bool {
		f.Parents = map[string]sessions.ParentRec{"worker": {Child: "worker", ChildID: "w", Parent: "boss", ParentID: "o"}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	m.launchLoaded = false
	m.refilter()
	m.selectSession("o")
	// The newest is always today's, in the hour after midnight too.
	newest := now.Add(-time.Hour)
	if y, mo, d := now.Local().Date(); newest.Before(time.Date(y, mo, d, 0, 0, 0, 0, time.Local)) {
		newest = time.Date(y, mo, d, 0, 0, 0, 0, time.Local)
	}
	ds := append([]decisions.Decision{
		{ID: "queue", Title: "Merging: a merge queue", By: decisions.ByUser, Via: decisions.ViaCCS, At: newest, Session: "boss", SessionID: "o",
			Agent: "claude", Cwd: "/x/shop", Context: "Two changes broke main together.", Question: "How should changes merge?", Why: "Nothing to look after", Link: decPR,
			Options: []decisions.Option{{Label: "A merge queue", Description: "Tests them together", Chosen: true, Recommended: true}, {Label: "Leave it as it is"}}},
		{ID: "retry", Title: "Kept retries in the job queue", By: decisions.ByAgent, Via: decisions.ViaLogged, At: now.Add(-2 * time.Hour), Session: "worker", SessionID: "w",
			Agent: "codex", Options: []decisions.Option{{Label: "The job queue", Chosen: true}, {Label: "The caller"}}},
		{ID: "go", Title: "Merge now", By: decisions.ByUser, Via: decisions.ViaTab, At: now.Add(-3 * time.Hour), Session: "boss", SessionID: "o",
			Options: []decisions.Option{{Label: "Merge now", Chosen: true}, {Label: "Wait"}}},
		{ID: "gone", Title: "Cache: Redis", By: decisions.ByUser, Via: decisions.ViaTab, At: now.Add(-4 * time.Hour), Session: "long-gone", SessionID: "g",
			Options: []decisions.Option{{Label: "Redis", Chosen: true}, {Label: "Postgres"}}},
	}, more...)
	if n, err := decisions.Add(ds...); n != len(ds) || err != nil {
		t.Fatal(n, err)
	}
	return m
}

// ran is m after cmd's message, as the program would hand it over.
func ran(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("nothing reads the record")
	}
	msg := cmd()
	// Opening ^O loads decisions and documents independently.
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, read := range batch {
			m = ran(t, m, read)
		}
		return m
	}
	res, _ := m.Update(msg)
	return res.(model)
}

func openDecs(t *testing.T, m model) model {
	t.Helper()
	m, cmd := chordT(m, "d")
	if m.decs == nil || !strings.Contains(strip2(m.View()), "reading them") {
		t.Fatalf("^T D opens the screen at once:\n%s", strip2(m.View()))
	}
	return ran(t, m, cmd)
}

func decShown(m model) string {
	var ids []string
	for _, e := range m.decs.shown {
		ids = append(ids, e.ID)
	}
	return strings.Join(ids, " ")
}

func TestDecisionsScreen(t *testing.T) {
	m := openDecs(t, decModel(t))
	if got := decShown(m); got != "queue retry gone" {
		t.Fatalf("newest first, without the go-ahead: %s", got)
	}
	v := strip2(m.View())
	if !strings.Contains(v, "Today\n") && !strings.Contains(v, "Today ") {
		t.Errorf("no heading for the day:\n%s", v)
	}
	for _, want := range []string{"› Two changes broke main together. How should changes merge?", "● A merge queue · recommended", "Tests them together", "○ Leave it as it is",
		"Nothing to look after", "boss · Today ", decPR, "passed over: The caller · worker", "    → Redis · long-gone", "1 go-ahead not listed"} {
		if !strings.Contains(v, want) {
			t.Errorf("no %q in\n%s", want, v)
		}
	}
	// A word from an option nobody took finds it.
	if m = listType(m, "postgres"); decShown(m) != "gone" {
		t.Fatalf("postgres finds %q", decShown(m))
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if decShown(m) != "queue gone" {
		t.Errorf("tab: yours only: %s", decShown(m))
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
	if decShown(m) != "retry" {
		t.Errorf("tab again: agents' only: %s", decShown(m))
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.decs != nil || m.selectedSession() != "w" {
		t.Errorf("enter goes to its session: %q", m.selectedSession())
	}
}

func TestDecisionsScreenKeys(t *testing.T) {
	m := openDecs(t, decModel(t))
	var opened string
	wasOpen := openURL
	openURL = func(u string) error { opened = u; return nil }
	t.Cleanup(func() { openURL = wasOpen })
	m, cmd := chord(m, "o")
	if cmd == nil {
		t.Fatal("^X O does nothing")
	}
	cmd()
	if opened != decPR || m.decs == nil {
		t.Errorf("^X O opens its link, the screen staying: %q", opened)
	}
	for range 5 { // past the end
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter}) // on the one whose session has gone
	if m.decs == nil || !strings.Contains(strip2(m.View()), "long-gone isn't in the list") {
		t.Errorf("a session no longer listed is said:\n%s", strip2(m.View()))
	}
	if m, _ = chordT(m, "d"); m.decs != nil {
		t.Error("^T D again closes it")
	}
	m, cmd = chordT(m, "d")
	if cmd() != nil || decShown(m) != "queue retry gone" {
		t.Errorf("opened again it's there at once, nothing read again: %s", decShown(m))
	}
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}); m.decs != nil {
		t.Error("esc closes it")
	}
}

// One saved while the screen is open joins it, the cursor staying put.
func TestDecisionArrivesWhileOpen(t *testing.T) {
	m := openDecs(t, decModel(t))
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	decisions.Add(decisions.Decision{ID: "new", Title: "Newest", By: decisions.ByUser, At: time.Now(), Replaces: "queue"})
	m = ran(t, m, m.decisionsTick())
	if decShown(m) != "new queue retry gone" || m.decs.shown[m.decs.cur].ID != "retry" {
		t.Errorf("%s, on %d", decShown(m), m.decs.cur)
	}
	if v := strip2(m.View()); !strings.Contains(v, "changed · ") {
		t.Errorf("the old one is marked changed:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyUp})
	if v := strip2(m.View()); !strings.Contains(v, "Changed to: Newest") {
		t.Errorf("and names the new one:\n%s", v)
	}
	if m.decisionsTick()() != nil {
		t.Error("nothing changed: nothing to read")
	}
}

// Every width and height: no line past the screen, as tall whatever is
// found, the cursor's title in view, and a long one readable to its end.
func TestDecisionsScreenFits(t *testing.T) {
	long := decisions.Decision{ID: "long", Title: "A long one", By: decisions.ByUser, At: time.Now(), Question: strings.Repeat("many words ", 200) + "finale"}
	var more []decisions.Decision
	for i := range 60 {
		more = append(more, decisions.Decision{ID: fmt.Sprint("m", i), Title: fmt.Sprintf("Made-up choice %d", i), By: decisions.ByUser, At: time.Now().AddDate(0, 0, -i-1)})
	}
	m := openDecs(t, decModel(t, append(more, long)...))
	for _, w := range []int{50, 80, 120, 200} {
		for _, h := range []int{16, 30} {
			m.width, m.height = w, h
			m.decTab(0)
			tall := strings.Count(m.decPopup(), "\n")
			read := false
			for step := range 400 {
				p := m.decPopup()
				if n := strings.Count(p, "\n"); n != tall || n+1 > h {
					t.Fatalf("%dx%d step %d: %d rows, %d before", w, h, step, n+1, tall+1)
				}
				for _, l := range strings.Split(p, "\n") {
					if ansi.StringWidth(l) > w {
						t.Fatalf("%dx%d: too wide: %q", w, h, strip2(l))
					}
				}
				text := strip2(p)
				read = read || strings.Contains(text, "finale")
				if cur := m.decs.shown[m.decs.cur]; m.decs.sub == 0 && !strings.Contains(text, "› "+cur.About(40)[:10]) {
					t.Fatalf("%dx%d: the cursor's %q is out of view:\n%s", w, h, cur.Title, text)
				}
				if m.decs.cur == len(m.decs.shown)-1 {
					break
				}
				m.decMove(1)
			}
			if !read || m.decs.cur != len(m.decs.shown)-1 {
				t.Errorf("%dx%d: read to the end %v, last reached %d", w, h, read, m.decs.cur)
			}
			for range len(m.decs.shown) {
				m.decPage(-1)
			}
			if m.decs.cur != 0 {
				t.Errorf("%dx%d: page up stops at %d", w, h, m.decs.cur)
			}
		}
	}
	m.width = 80
	m = listType(m, "nothingatall")
	if v := strip2(m.View()); !strings.Contains(v, "nothing matches") {
		t.Errorf("an empty result says so:\n%s", v)
	}
}

func TestDecisionsScreenMouse(t *testing.T) {
	m := openDecs(t, decModel(t))
	find := func(s string) (x, y int) {
		for i, l := range strings.Split(strip2(m.View()), "\n") {
			if at := strings.Index(l, s); at >= 0 {
				return ansi.StringWidth(l[:at]), i
			}
		}
		t.Fatalf("no %q in\n%s", s, strip2(m.View()))
		return 0, 0
	}
	click := func(x, y int) {
		m = m.handleMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	}
	click(find(decPR))
	if m.linkPending != decPR {
		t.Errorf("its link opens: %q", m.linkPending)
	}
	click(find("Kept retries"))
	if m.decs.shown[m.decs.cur].ID != "retry" {
		t.Errorf("a click takes the cursor there: %d", m.decs.cur)
	}
	click(find("agents"))
	if decShown(m) != "retry" {
		t.Errorf("a click on whose: %s", decShown(m))
	}
	if click(0, 0); m.decs != nil {
		t.Error("a click outside closes it")
	}
}

// ^O's tab: the session's own, then its workers' under a heading, found by
// the same search; opened again on it, it waits for the record to be read.
func TestDecisionsTab(t *testing.T) {
	m := decModel(t, decisions.Decision{ID: "older", Title: "Before a clear", By: decisions.ByUser, At: time.Now().AddDate(0, 0, -9), Session: "boss", SessionID: "older-id"})
	m.popLast = tabDecisions
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if slices.Contains(m.popTabs(), tabDecisions) {
		t.Fatal("no tab before there's anything to show")
	}
	m = ran(t, m, cmd)
	if m.linksTab != tabDecisions {
		t.Fatalf("it was last here, so it opens here: %q", m.linksTab)
	}
	v := strip2(m.View())
	for _, want := range []string{"decisions 3", "› Two changes broke main together.", "Before a clear", "worker · 1", "Kept retries in the job queue", "1 go-ahead not listed"} {
		if !strings.Contains(v, want) {
			t.Errorf("no %q in\n%s", want, v)
		}
	}
	if strings.Contains(v, "Redis") {
		t.Errorf("another session's isn't here:\n%s", v)
	}
	m = listType(m, "caller")
	if shown := m.linksShown(); len(shown) != 1 || shown[0].dec.ID != "retry" {
		t.Fatalf("an option's word finds it: %d", len(shown))
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.linksOpen || m.selectedSession() != "w" {
		t.Errorf("enter on a worker's goes to it: open %v, %q", m.linksOpen, m.selectedSession())
	}
}

func TestNoDecisionsNoTab(t *testing.T) {
	m := decModel(t)
	m.selectSession("u")
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if m = ran(t, m, cmd); slices.Contains(m.popTabs(), tabDecisions) || !slices.Contains(m.popTabs(), tabListPrefix+sessions.DefaultList) {
		t.Errorf("tabs %v", m.popTabs())
	}
}

func TestMarkWords(t *testing.T) {
	on, off := "\033[43;30m", "\033[49;39m"
	for _, c := range []struct{ s, words, want string }{
		{"Use Postgres", "post", "Use " + on + "Post" + off + "gres"},
		{"compost", "post", "compost"},
		{"a a", "a", on + "a" + off + " " + on + "a" + off},
		{"café", "é", "café"},
	} {
		if got := markWords(c.s, strings.Fields(c.words)); got != c.want {
			t.Errorf("%q for %q: %q", c.s, c.words, got)
		}
	}
}

// The tab's groups go by who decided last, the session's own named as its
// workers' are, so today's are never under older ones.
func TestDecisionsTabNewestGroupFirst(t *testing.T) {
	order := func(m model) (froms, groups []string) {
		m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
		m = ran(t, m, cmd)
		for _, it := range m.linkTabs[tabDecisions].items {
			groups, froms = append(groups, it.group), append(froms, it.from)
		}
		return froms, groups
	}
	froms, groups := order(decModel(t))
	if len(groups) < 3 || groups[0] != "boss" || groups[len(groups)-1] != "worker" || froms[0] != "" {
		t.Errorf("its own is the newest: %q from %q", groups, froms)
	}
	_, groups = order(decModel(t, decisions.Decision{ID: "new", Title: "Newest", By: decisions.ByAgent, Via: decisions.ViaLogged, At: time.Now().Add(time.Minute), Session: "worker", SessionID: "w"}))
	if len(groups) < 4 || groups[0] != "worker" || groups[1] != "worker" || groups[2] != "boss" {
		t.Errorf("a worker's is the newest: %q", groups)
	}
}

func TestDecisionPasteUpdatesScreen(t *testing.T) {
	m := openDecs(t, decModel(t))
	m.decs.chord, m.decs.note = true, "previous"
	m = pasteText(t, m, "postgres")
	if got := decShown(m); got != "gone" || m.decs.chord || m.decs.note != "" {
		t.Fatalf("pasted filter left %q, chord=%v, note=%q", got, m.decs.chord, m.decs.note)
	}
}

func TestDecisionPasteUpdatesPopup(t *testing.T) {
	m := decModel(t)
	m.popLast = tabDecisions
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	m = ran(t, m, cmd)
	m.linksCursor, m.linksTop, m.linksSub = 1, 1, 1
	m.linksNavigating, m.popChord = true, true
	m = pasteText(t, m, "caller")
	if shown := m.linksShown(); len(shown) != 1 || shown[0].dec.ID != "retry" || m.linksCursor != 0 || m.linksSub != 0 || m.linksTop != 0 || m.linksNavigating || m.popChord {
		t.Fatalf("pasted filter: rows=%d, cursor=%d, top=%d, sub=%d, navigating=%v, chord=%v", len(shown), m.linksCursor, m.linksTop, m.linksSub, m.linksNavigating, m.popChord)
	}
	m = keyType(m, tea.KeyEnter)
	if m.linksOpen || m.selectedSession() != "w" {
		t.Fatalf("opened %q", m.selectedSession())
	}
}

func TestDecisionRefreshKeepsOwnerFromNeeds(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	for i, r := range m.board {
		if r.PR == needsGH+"1" {
			m.board[i].OwnersDetail = []github.PROwner{{Name: "busy", Session: "busy", Kind: "claude"}}
		}
	}
	m.selectSession("asked2")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if m.tabs == nil || m.tabs.id != "busy" || m.selectedSession() != "asked2" {
		t.Fatalf("popup=%+v selection=%q", m.tabs, m.selectedSession())
	}
	rec := &decRecord{all: decisions.Index([]decisions.Decision{
		{ID: "target", Title: "Release now", At: at, SessionID: "busy", Session: "busy", By: decisions.ByAgent},
		{ID: "unrelated", Title: "Cancel it", At: at, SessionID: "asked2", Session: "asked2", By: decisions.ByAgent},
	})}
	m.applyDecisions(decisionsMsg{rec})
	m.switchTab(tabDecisions)
	m.applyDecisions(decisionsMsg{rec})
	if rows := m.linksShown(); len(rows) != 1 || rows[0].dec.ID != "target" {
		t.Fatalf("wrong session on refresh: %+v", rows)
	}
	m.tabBack()
	if m.back == nil || m.back.to != "busy" || m.back.d.ID != "target" {
		t.Fatalf("sent back to %+v", m.back)
	}
	m.back = nil
	m.items = nil
	m.applyDecisions(decisionsMsg{rec})
	if len(m.linksShown()) != 0 {
		t.Fatal("missing owner fell back to another session")
	}
}

func TestDecisionBrowserFollowsSameDecision(t *testing.T) {
	m := openDecs(t, decModel(t))
	w := webKeyMsg{focus: m.webListFocus(), key: tea.KeyMsg{Type: tea.KeyEnter}}
	m = keyType(m, tea.KeyDown)
	if m.webListMatches(w) {
		t.Error("Enter reached another decision")
	}
	w.key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")}
	if !m.webListMatches(w) {
		t.Error("filter stopped accepting quick typing")
	}
}
