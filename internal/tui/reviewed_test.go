package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
)

func TestFileReviewDiff(t *testing.T) {
	for _, web := range []bool{false, true} {
		for _, session := range []bool{false, true} {
			t.Run(map[bool]string{false: "board", true: "session"}[session]+map[bool]string{false: "Terminal", true: "Browser"}[web], func(t *testing.T) {
				old := state.SettingsPath
				state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
				t.Cleanup(func() { state.SettingsPath = old })
				files := []github.PRFile{{Path: "first.go", Patch: "@@ -0,0 +1 @@\n+hello"}, {Path: "second.go", Patch: "@@ -0,0 +1 @@\n+world"}}
				var m model
				if session {
					m = sessionPRsModel(t)
					before := fetchPRFiles
					fetchPRFiles = func(string) ([]github.PRFile, error) { return files, nil }
					defer func() { fetchPRFiles = before }()
					m = tap(t, m, runes("n"))
				} else {
					m = threadsDiff(t, 190, 54, files)
				}
				press := func(k string) {
					if !web {
						m = tap(t, m, runes(k))
						return
					}
					m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
					n, cmd := m.Update(webKeyMsg{key: runes(k), focus: m.webFocus(), size: webSize{170, 56, 112, 41}})
					m = runAll(t, n.(model), cmd)
				}
				check := func(want string, yes bool) {
					t.Helper()
					if got := diffText(m); strings.Contains(got, want) != yes {
						t.Fatalf("want %q present=%v: %s %s", want, yes, got, m.prActNote)
					}
				}
				press("v")
				check("✓ reviewed", true)
				press("V")
				check("first.go", false)
				check("second.go", true)
				press("v")
				check("All files reviewed", true)
				press("V")
				press("v")
				press("V")
				check("first.go", true)
				check("second.go", false)
				u := m.prScr.sel
				m.prPages[u].page.Head = "unrelated-push"
				m = runAll(t, m, m.filesCmd(u, true))
				check("second.go", false)
				files[1].Patch += "\n+new"
				m.prPages[u].page.Head = "new-head"
				m = runAll(t, m, m.filesCmd(u, true))
				check("changed", true)
			})
		}
	}
}

func TestFileReviewAnotherWindow(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	t.Cleanup(func() { state.SettingsPath = old })
	f := github.PRFile{Path: "shared.go", Patch: "@@ -0,0 +1 @@\n+hello"}
	m := threadsDiff(t, 100, 30, []github.PRFile{f})
	key := github.ReviewKey(m.prScr.sel, f.Path)
	if _, err := github.ToggleFileReview(key, f.ReviewID(), github.FileReview{}); err != nil {
		t.Fatal(err)
	}
	late := m.fileReviewsCmd()()
	m = runAll(t, m, m.fileReviewsCmd())
	if !strings.Contains(diffText(m), "✓ reviewed") {
		t.Fatal("missing another window's mark")
	}
	m = tap(t, m, runes("v"))
	m.applyFileReviews(late.(fileReviewsMsg))
	if strings.Contains(diffText(m), "✓ reviewed") {
		t.Fatal("stale read restored the mark")
	}
}
