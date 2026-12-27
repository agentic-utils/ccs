package tui

import (
	"github.com/agentic-utils/ccs/internal/github"
	"testing"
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
			if !stable && (m.prBatch != nil || m.prAsk != nil || len(m.prActing) > 0 || m.prMergesWait != nil) {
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
	a.CanResolve, b.CanResolve = true, true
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
	check(seen, false)
	fresh := snap()
	if v, ok := m.threadAt(sc.web); !ok || v.ID != "B" {
		t.Fatalf("expected B, got %q", v.ID)
	}
	check(fresh, true)
}
