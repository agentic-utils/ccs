package tui

import (
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/github"
)

// Inspect the returned model without ever running a merge or close command.
func TestWebPRActionMatchesWhatWasDrawn(t *testing.T) {
	for _, mode := range []string{"unmarked", "different marks", "close became reopen", "draft became ready", "same marks", "same PR"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, true)
			stubPage(t)
			stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
			stubPRActMethods(t, nil)
			m := openBoardKey(t, listModel(t))
			suffix := "m"
			switch mode {
			case "unmarked", "different marks", "same marks":
				m.prMarks = map[string]bool{boardReady: true}
			case "close became reopen", "draft became ready":
				m.selectPR(boardDraft)
				suffix = "c"
			}
			seen := m.webFocus()
			switch mode {
			case "unmarked":
				m.prMarks = nil
			case "different marks":
				m.prMarks = map[string]bool{boardFix: true}
			case "same marks":
				m.prMarks = map[string]bool{boardReady: true}
			case "close became reopen", "draft became ready":
				p := m.prs[boardDraft]
				if mode == "close became reopen" {
					p.State = "CLOSED"
				} else {
					p.Draft = false
					suffix = "d"
				}
				m.prs[boardDraft] = p
			}
			stable := mode == "same marks" || mode == "same PR"
			for i, name := range []string{"ctrl+x", suffix} {
				k, err := parseWebKey(name)
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan bool, 1)
				w := webKeyMsg{key: k, size: webSize{170, 50, 118, 42}, focus: seen, done: done}
				if i == 1 {
					w.after = "ctrl+x"
				}
				n, _ := m.Update(w)
				m = n.(model)
				select {
				case ok := <-done:
					if ok != stable {
						t.Errorf("accepted %s = %v, want %v", name, ok, stable)
					}
				default:
					t.Fatal("missing acknowledgement")
				}
			}
			if !stable && (m.prBatch != nil || m.prAsk != nil || len(m.prActing) > 0 || len(m.prMergeWaits) > 0) {
				t.Errorf("acted on a replacement: %v", m.prActing)
			}
			if mode == "same marks" && m.prBatch == nil {
				t.Error("lost the marked preview")
			}
			if mode == "same PR" && !acting(m, boardReady) {
				t.Error("lost the unchanged merge")
			}
		})
	}
}

func TestWebResolveOnTheSameThread(t *testing.T) {
	for _, mode := range []string{"resolved", "reopened", "other thread", "new permission", "unchanged", "terminal moved"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			sc := m.prScr
			sc.pane = true
			th := &m.prPages[sc.sel].page.Threads[0]
			th.ID, th.CanResolve, th.CanReopen = "T1", mode != "new permission", true
			th.Resolved = mode == "reopened"
			sc.cache = &prPageCache{}
			c := m.pageParts(m.prPaneWidth())
			sc.web.cache = c
			sc.web.actCur = c.starts[1]
			sc.actCur = c.starts[0]
			if sc.web.cache.targets[sc.web.actCur].thread != "T1" {
				t.Fatal("not on thread")
			}
			s := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
			seen := s.screen.focus
			if seen != m.webFocus() || sc.actCur != c.starts[0] {
				t.Fatal("render changed terminal selection or gave stale focus")
			}
			switch mode {
			case "resolved":
				th.Resolved = true
			case "reopened":
				th.Resolved = false
				th.CanResolve = true
			case "new permission":
				th.CanResolve = true
			case "terminal moved":
				sc.actCur = sc.web.actCur
			case "other thread":
				th.ID = "T2"
				pos := sc.web.actCur
				target := sc.web.cache.targets[pos]
				target.thread = "T2"
				sc.web.cache.targets[pos] = target
			}
			check := func(focus string) bool {
				done := make(chan bool, 1)
				n, _ := m.Update(webKeyMsg{reader: "page", key: runes("R"), size: webSize{170, 50, 118, 42}, focus: focus, done: done})
				if len(done) == 0 {
					t.Fatal("missing browser acknowledgement")
				}
				ok := <-done
				if ok != (n.(model).prPosting != "") {
					t.Errorf("accepted=%v but posting=%q", ok, n.(model).prPosting)
				}
				return ok
			}
			if check(seen) != (mode == "unchanged" || mode == "terminal moved") {
				t.Errorf("wrong action on browser selection")
			}
			if !check(m.webFocus()) {
				t.Error("current action blocked")
			}
		})
	}
}

func TestWebResolveAfterDiffLayout(t *testing.T) {
	stubReview(t, nil)
	a, b := said("A", "a.go", 2, "first"), said("B", "a.go", 2, "other")
	a.CanResolve, b.CanResolve, a.CanReply, b.CanReply = true, true, true, true
	m := threadsDiff(t, 190, 53, []github.PRFile{{Path: "a.go", Patch: threadPatch}}, a, b)
	sc := m.prScr
	snap := func() string {
		return m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}).screen.focus
	}
	snap()
	for i := range sc.web.diffCache.lines {
		if sc.web.diffCache.threads[i] == "A" {
			sc.web.diffCur = i
			break
		}
	}
	seen := snap()
	if v, ok := m.threadAt(sc.web); !ok || v.ID != "A" {
		t.Fatalf("expected A, got %q", v.ID)
	}
	// Incoming files and discussion change together, before the next snapshot.
	page := &m.prPages[sc.sel].page
	page.Threads = []github.PRThread{b, a}
	page.Fetched = page.Fetched.Add(1)
	st := m.prFiles[sc.sel]
	st.at = st.at.Add(1)
	check := func(focus string, want bool) {
		done := make(chan bool, 1)
		n, _ := m.Update(webKeyMsg{reader: "page", key: runes("R"), size: webSize{170, 50, 118, 42}, focus: focus, done: done})
		if len(done) != 1 || <-done != want || (n.(model).prPosting != "") != want {
			t.Errorf("after layout want action=%t, posting=%q", want, n.(model).prPosting)
		}
	}
	if m.webKeyMatches(webKeyMsg{reader: "page", key: runes("c"), focus: seen, size: webSize{170, 50, 118, 42}}) {
		t.Error("stale reply could open on another thread")
	}
	check(seen, false)
	fresh := snap()
	if v, ok := m.threadAt(sc.web); !ok || v.ID != "B" {
		t.Fatalf("expected B, got %q", v.ID)
	}
	if !m.webKeyMatches(webKeyMsg{reader: "page", key: runes("c"), focus: fresh, size: webSize{170, 50, 118, 42}}) {
		t.Error("fresh reply refused")
	}
	check(fresh, true)
}

func TestWebCommentsAndClicksAfterDiffResize(t *testing.T) {
	for _, mode := range []string{"comment", "click", "second reader", "changed head"} {
		t.Run(mode, func(t *testing.T) {
			stubReview(t, nil)
			m := threadsDiff(t, 190, 53, []github.PRFile{{Path: "a.go", Patch: "@@ -0,0 +1,2 @@\n+" + strings.Repeat("x", 70) + "\n+second"}})
			draw := func(width int) string {
				return m.webSnapshot(webSnapReq{force: true, topCols: width + 51, listCols: 50, paneCols: width, rows: 42}).screen.focus
			}
			draw(118)
			sc := m.prScr
			sc.web.diffCur = 3
			seen := draw(118)
			if sc.web.diffCache.targets[3].line != 2 {
				t.Fatal("expected line 2")
			}
			size := webSize{100, 50, 49, 42}
			if mode == "second reader" {
				draw(49)
			}
			if mode == "changed head" {
				m.prPages[sc.sel].page.Head = "different"
				size = webSize{169, 50, 118, 42}
			}
			comment := func(focus string, want int) {
				t.Helper()
				done := make(chan bool, 1)
				n, _ := m.Update(webKeyMsg{key: runes("c"), focus: focus, size: size, reader: "page", done: done})
				r := n.(model).prScr.review
				if len(done) != 1 || <-done != (want > 0) || want == 0 && r != nil || want != 0 && (r == nil || r.post.Line != want) {
					t.Fatalf("wanted line %d (zero refuses), got %+v", want, r)
				}
			}
			click := func(focus string, want int) {
				t.Helper()
				sc.web.diffCur = 0
				n, _ := m.webScreenUpdate(webClickMsg{size: size, focus: focus, i: 1, part: partDiff, line: 3, col: 14})
				if cur := n.(model).prScr.web.diffCur; cur != want {
					t.Fatalf("click moved cursor to %d, want %d", cur, want)
				}
			}
			if mode == "click" {
				click(seen, 0)
			} else {
				if m.webKeyMatches(webKeyMsg{key: runes("i"), focus: seen, size: size}) {
					t.Fatal("accepted stale tell")
				}
				comment(seen, 0)
			}
			if mode == "changed head" {
				return
			}
			if sc.diffCur != 0 {
				t.Fatal("moved terminal cursor")
			}
			fresh := draw(49)
			if sc.web.diffCache.targets[3].line != 1 {
				t.Fatal("expected wrapped first line")
			}
			if mode == "click" {
				click(fresh, 3)
			} else {
				if !m.webKeyMatches(webKeyMsg{key: runes("i"), focus: fresh, size: size}) {
					t.Fatal("refused fresh tell")
				}
				comment(fresh, 2)
			}
		})
	}
}

func TestWebSessionCommentAfterRewrap(t *testing.T) {
	m := sessionPRsModel(t)
	stubReview(t, nil)
	fetchPRFiles = func(string) ([]github.PRFile, error) {
		return []github.PRFile{{Path: "file.go", Patch: "@@ -0,0 +1,2 @@\n+" + strings.Repeat("x", 70) + "\n+second"}}, nil
	}
	m = tap(t, m, runes("f"), runes("f"), runes("l"))
	snap := func(width int) string {
		return m.webSnapshot(webSnapReq{force: true, topCols: width + 51, listCols: 50, paneCols: width, rows: 42}).screen.focus
	}
	snap(118)
	m.prScr.web.diffCur = 3
	seen := snap(118)
	if m.prScr.web.diffCache.targets[3].line != 2 {
		t.Fatal("expected the second line before resizing")
	}
	press := func(focus string, k string, size int, want bool) {
		t.Helper()
		done := make(chan bool, 1)
		next, _ := m.Update(webKeyMsg{focus: focus, reader: "browser", size: webSize{size + 51, 50, size, 42}, key: runes(k), done: done})
		if len(done) != 1 || <-done != want {
			t.Fatalf("key %q acceptance, want %t", k, want)
		}
		m = next.(model)
	}
	press(seen, "c", 49, false)
	if m.prScr.review != nil {
		t.Fatal("opened on a different line")
	}
	press(snap(49), "c", 49, true)
	press(snap(49), "c", 118, true) // text, even while resizing
	press(snap(118), "R", 49, true)
	if r := m.prScr.review; r == nil || r.post.Line != 2 || r.box.Value() != "cR" {
		t.Fatal("lost resized edit or changed its target")
	}
}
