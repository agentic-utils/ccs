package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
)

func TestPRDiffReadAcrossRefresh(t *testing.T) {
	for _, mode := range []string{"page first", "files first", "early failure", "old failure", "selected away", "same head", "new failure"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			m := openBoardKey(t, listModel(t))
			m.prDiffView = true
			u := m.prScr.sel
			old := fetchPRFiles
			t.Cleanup(func() { fetchPRFiles = old })
			reads := 0
			fetchPRFiles = func(target string) ([]github.PRFile, error) {
				reads++
				if target != u {
					t.Fatal("read a different PR")
				}
				if reads == 1 && (mode == "old failure" || mode == "early failure") || reads == 2 && mode == "new failure" {
					return nil, errors.New("offline")
				}
				file := "first.go"
				if reads > 1 {
					file = "second.go"
				}
				return []github.PRFile{{Path: file, Status: "modified", Patch: "@@ -1 +1 @@\n-old\n+new"}}, nil
			}
			read := m.filesCmd(u, true)
			if read == nil {
				t.Fatal("missing initial read")
			}
			if mode == "files first" || mode == "new failure" || mode == "early failure" {
				m = runAll(t, m, read)
				read = nil
			}
			page := m.prPages[u].page
			if mode != "same head" {
				page.Head = "updated"
			}
			page.Fetched = time.Now()
			info := m.prs[u]
			info.Head = page.Head
			m.prs[u] = info
			if mode == "selected away" {
				m.prScr.sel = boardWait
			}
			next := m.applyPRPage(prPageMsg{url: u, page: page})
			if read != nil {
				if next != nil {
					t.Fatal("two reads running for one PR")
				}
				result, cmd := m.Update(read())
				m, next = result.(model), cmd
			}
			if mode == "same head" {
				if next != nil || reads != 1 || m.prFiles[u].head != "abc123" {
					t.Fatal("reread unchanged head")
				}
				return
			}
			if mode == "selected away" {
				if next != nil || reads != 1 {
					t.Fatal("background retry after leaving PR")
				}
				m.prScr.sel = u
				next = m.filesCmd(u, false)
			}
			pending := m.prFiles[u]
			if !pending.at.IsZero() || len(pending.files) != 0 || pending.err != "" {
				t.Errorf("stale changes held as current: %+v", pending)
			}
			if _, ok := m.diffTargetAt(2); ok {
				t.Error("stale line remains commentable")
			}
			if next == nil {
				t.Fatal("no read at new commit")
			}
			m = runAll(t, m, next)
			final := m.prFiles[u]
			if mode == "new failure" {
				if !strings.Contains(final.err, "offline") || !final.at.IsZero() {
					t.Errorf("stale patch after failed replacement: %+v", final)
				}
				return
			}
			if final.head != "updated" || reads != 2 || len(final.files) != 1 || final.files[0].Path != "second.go" || final.busy {
				t.Fatalf("wrong files for new commit: %+v (%d reads)", final, reads)
			}
		})
	}
}

func TestPRDiffWaitsForFirstPage(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	calls := stubFiles(t)
	m := openBoardKey(t, listModel(t))
	m.prDiffView = true
	u := m.prScr.sel
	delete(m.prPages, u)
	info := m.prs[u]
	info.Head = ""
	info.Watched = nil
	m.prs[u] = info
	page := m.pageCmd(u, true)
	if cmd := m.filesCmd(u, true); cmd != nil {
		t.Fatal("read files before first commit was known")
	}
	m = runAll(t, m, page)
	if *calls != 1 || m.prFiles[u].head != "abc123" {
		t.Errorf("first page: %d reads, %+v", *calls, m.prFiles[u])
	}
}
