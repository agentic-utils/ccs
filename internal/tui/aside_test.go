package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	tea "github.com/charmbracelet/bubbletea"
)

func asideHome(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath = old })
}

func TestAsideNeedsAndUndo(t *testing.T) {
	for _, tab := range prViews {
		t.Run(tab, func(t *testing.T) { testAsideNeedsAndUndo(t, tab) })
	}
}

func testAsideNeedsAndUndo(t *testing.T, tab string) {
	asideHome(t)
	now := time.Now()
	m := needsOnPR(t, &now)
	m.showPRView(tab)
	u := m.prRow()
	before := m.needsPRs()
	m, _ = chord(m, "a")
	if !strings.Contains(prChordView(m), "put aside") {
		t.Fatal(prChordView(m))
	}
	m, _ = chord(m, "p")
	if slices.Contains(needsKeys(m), "1") || m.needsPRs() != before-1 || len(github.LoadAsides()) != 1 || m.asides[u].Set == 0 {
		t.Fatal(needsKeys(m), m.asides)
	}
	now = now.Add(2 * time.Second)
	m = keyType(m, tea.KeyCtrlZ)
	if !slices.Contains(needsKeys(m), "1") || len(github.LoadAsides()) != 0 {
		t.Fatal(needsKeys(m), m.asides, m.needs.note)
	}
}

func TestAsideBoard(t *testing.T) {
	for _, tab := range prViews {
		t.Run(tab, func(t *testing.T) { testAsideBoard(t, tab) })
	}
}

func testAsideBoard(t *testing.T, tab string) {
	asideHome(t)
	stubBoard(t, false)
	stubPage(t)
	m := openBoardKey(t, listModel(t))
	m.showPRView(tab)
	u := m.prRow()
	p := m.prs[u]
	p.Watched = nil
	p.HumanApproval = "approved, older commit"
	m.prs[u] = p
	m, _ = chord(m, "p")
	row, _ := m.boardRow(u)
	title, _ := m.boardLines(row, "", time.Now(), m.prListWidth())
	if !strings.Contains(strip2(title), "put aside · approved, older commit") {
		t.Fatal(strip2(m.View()))
	}
	if !strings.Contains(strip2(m.View()), "put aside") || !strings.Contains(prChordView(m), "bring back") || m.prRow() != u {
		t.Fatal(strip2(m.View()))
	}
	if len(m.asides) != 1 {
		t.Fatal(m.asides)
	}
	m, _ = chord(m, "p")
	if len(m.asides) != 0 {
		t.Fatal(m.asides)
	}
	m = keyType(m, tea.KeyCtrlZ)
	if len(m.asides) != 1 {
		t.Fatal(m.asides)
	}
}

func TestAsideNeverPinsInNeeds(t *testing.T) {
	asideHome(t)
	now := time.Now()
	m, _ := openedNeeds(t, &now)
	m.marks = loadMarks()
	id := m.selectedSession()
	m, _ = chord(m, "p")
	if !m.needsSession() || m.pinIndex(id) >= 0 || len(m.asides) != 0 {
		t.Fatal(id, m.asides)
	}
}

func TestWebAside(t *testing.T) {
	for _, tab := range prViews {
		for _, needs := range []bool{true, false} {
			t.Run(map[bool]string{true: "needs", false: "board"}[needs]+"/"+tab, func(t *testing.T) {
				asideHome(t)
				now := time.Now()
				var m model
				if needs {
					m = needsOnPR(t, &now)
				} else {
					stubBoard(t, false)
					stubPage(t)
					m = openBoardKey(t, listModel(t))
				}
				m.prTab = tab
				u := m.prRow()
				req := webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}
				label := func() string {
					for _, r := range m.webSnapshot(req).rows {
						if r.sel {
							return r.aside
						}
					}
					return ""
				}
				if label() != "put aside" {
					t.Fatal(label())
				}
				seen := m.webFocus()
				key := func(k, after, focus string) {
					km, err := parseWebKey(k)
					if err != nil {
						t.Fatal(err)
					}
					next, _ := m.Update(webKeyMsg{key: km, reader: "page", size: webSize{170, 50, 118, 42}, focus: focus, after: after, done: make(chan bool, 1)})
					m = next.(model)
				}
				key("ctrl+x", "", seen)
				key("p", "ctrl+x", seen)
				if m.asides[u].Set == 0 || m.webKeyMatches(webKeyMsg{focus: seen, key: runes("p")}) {
					t.Fatal("missing mark or stale focus accepted")
				}
				if needs {
					if slices.Contains(needsKeys(m), "1") {
						t.Fatal(needsKeys(m))
					}
					if _, err := github.ChangeAside(u, m.asides[u].Set, github.Aside{}); err != nil {
						t.Fatal(err)
					}
					req.force = false
					req.gen = m.viewGen
					n, _ := m.Update(m.asideCmd()())
					m = n.(model)
					if m.webSnapshot(req) == nil || !slices.Contains(needsKeys(m), "1") {
						t.Fatal("no live return")
					}
				} else {
					if label() != "bring back to ^Y" {
						t.Fatal(label())
					}
					key("ctrl+z", "", m.webFocus())
					if label() != "put aside" {
						t.Fatal(label())
					}
				}
			})
		}
	}
}
