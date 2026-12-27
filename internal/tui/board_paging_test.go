package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/decisions"
	"github.com/agentic-utils/ccs/internal/sessions"
)

// A short screen can fit three ordinary blocked tasks or just the last
// one with notes. Landing on the last task too soon hides the two above it.
func TestTaskPageShowsEveryLine(t *testing.T) {
	for _, client := range []string{"terminal", "browser"} {
		for _, height := range []int{4, 14, 30} {
			t.Run(fmt.Sprintf("%s/%d", client, height), func(t *testing.T) {
				m := listModel(t)
				for i := 1; i <= 7; i++ {
					addAs(t, "boss", "", fmt.Sprintf("work%02d", i), "", "")
					setItem(t, todosKey, i, func(it *sessions.Item) {
						it.BlockedBy = []sessions.Blocker{{Text: fmt.Sprintf("wait%02d", i), At: time.Now()}}
						if i == 7 || i == 3 && height > 4 {
							var notes []string
							for j := range height {
								notes = append(notes, fmt.Sprintf("line%d_%02d", i, j))
							}
							it.Notes = strings.Join(notes, "\n")
						}
					})
				}
				m.width, m.height = 80, 16
				if client == "browser" {
					m.width, m.height = 160, 60
				}
				m = openPop(m)
				m.switchTab(tabListPrefix + blockedKey)
				if len(m.linksShown()) != 7 {
					t.Fatal("need all seven tasks")
				}
				for _, k := range []tea.KeyType{tea.KeyPgDown, tea.KeyPgUp} {
					var frames []string
					for range 24 {
						var focus string
						if client == "browser" {
							frame := m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 48, rows: 16})
							frames = append(frames, strip2(strings.Join(frame.modal, "\n")))
							focus = frame.focus
						} else {
							frames = append(frames, strip2(m.View()))
						}
						before, sub := m.linksCursor, m.linksSub
						if client == "browser" {
							m = update(m, webKeyMsg{key: tea.KeyMsg{Type: k}, focus: focus, size: webSize{width: 80, rows: 16, list: 30, pane: 48}})
						} else {
							m = pressKey(m, k)
						}
						if before == m.linksCursor && sub == m.linksSub {
							break
						}
						if k == tea.KeyPgDown && (m.linksCursor < before || (m.linksCursor == before && m.linksSub < sub)) {
							t.Fatalf("page down wrapped from task %d line %d to %d", before+1, sub, m.linksSub)
						}
					}
					want := 6
					if k == tea.KeyPgUp {
						want = 0
					}
					if m.linksCursor != want {
						t.Fatalf("%v stopped on task %d", k, m.linksCursor+1)
					}
					all := strings.Join(frames, "\n")
					for i := 1; i <= 7; i++ {
						for _, label := range []string{"work", "wait"} {
							if !strings.Contains(all, fmt.Sprintf("%s%02d", label, i)) {
								t.Errorf("%v skipped %s %d", k, label, i)
							}
						}
						if i == 7 || i == 3 && height > 4 {
							for j := range height {
								if !strings.Contains(all, fmt.Sprintf("line%d_%02d", i, j)) {
									t.Errorf("%v skipped task %d note line %d", k, i, j)
									break
								}
							}
						}
					}
				}
			})
		}
	}
}

func TestPageThroughChangingRowHeights(t *testing.T) {
	for _, tab := range []string{tabDecisions, tabListPrefix + progressKey, tabListPrefix + todosKey} {
		t.Run(tab, func(t *testing.T) {
			var m model
			if tab == tabDecisions {
				var more []decisions.Decision
				for i := 1; i <= 8; i++ {
					more = append(more, decisions.Decision{ID: fmt.Sprintf("choice%d", i), Title: fmt.Sprintf("Choose item %d", i), Why: words(15 * i), By: decisions.ByUser, Session: "boss", SessionID: "o", At: time.Now().AddDate(0, 0, -i)})
				}
				m = decModel(t, more...)
				m.popLast = tab
				var cmd tea.Cmd
				m, cmd = key(m, keyO)
				m = ran(t, m, cmd)
			} else {
				m = listModel(t)
				for i := 1; i <= 10; i++ {
					addAs(t, "boss", "", fmt.Sprintf("task %d", i), "", "")
					setItem(t, todosKey, i, func(it *sessions.Item) { it.InProgress = tab == tabListPrefix+progressKey; it.Notes = words(15 * i) })
				}
				m = openPop(m)
				m.switchTab(tab)
			}
			if m.linksTab != tab || len(m.linksShown()) < 8 {
				t.Fatal("expected a long list")
			}
			for _, height := range []int{13, 16, 21, 30} {
				m.width, m.height = 68, height
				for _, dir := range []int{1, -1} {
					seen := map[int]bool{}
					for range 180 {
						l := m.linksView()
						for _, id := range l.disp[l.start:l.end] {
							if id >= 0 {
								seen[id] = true
							}
						}
						sub := m.linksSub
						m.pageLinks(dir)
						if m.linksCursor == l.cur && m.linksSub == sub {
							break
						}
					}
					if len(seen) != len(m.linksShown()) {
						t.Fatalf("height %d direction %d saw only %v", height, dir, seen)
					}
				}
			}
		})
	}
}
