package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
)

// needsOnPR is the needs-you screen on the first of three ready PRs (1, 6
// and 7), with 4 in trouble under them.
func needsOnPR(t *testing.T, at *time.Time) model {
	t.Helper()
	m, _ := needsModel(t, at)
	for i, n := range []string{"6", "7"} {
		p := m.prs[needsGH+"1"]
		p.Title, p.UpdatedAt = "fix: made-up change "+n, at.Add(-time.Duration(30-i)*time.Minute).UTC().Format(time.RFC3339)
		m.prs[needsGH+n] = p
		m.board = append(m.board, github.PRRow{PR: needsGH + n})
	}
	m, _ = chordT(m, "y")
	*at = at.Add(2 * time.Second)
	for range 4 {
		m = keyType(m, tea.KeyCtrlN)
	}
	if m.prRow() != needsGH+"1" {
		t.Fatalf("on %q, rows %v", m.needs.sel, needsKeys(m))
	}
	return m
}

// Space marks PRs on the needs-you screen and ^X M merges them after the one
// question ^O and ^G ask, with the whole list in it.
func TestNeedsMergesMarkedPRs(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	asked := stubPlan(t)
	ran := stubMergeGH(t, "")
	m, _ = key(m, spaceKey)
	m = keyType(m, tea.KeyCtrlN)
	m, _ = key(m, spaceKey)
	if v := strip2(m.View()); len(m.prMarks) != 2 || !strings.Contains(v, "(2 marked)") || !strings.Contains(v, "› * ✓") || !strings.Contains(prChordView(m), "merge 2 marked") {
		t.Fatalf("marks %v\n%s", m.prMarks, v)
	}
	m, cmd := chord(m, "m")
	if m.prBatch == nil || cmd == nil {
		t.Fatalf("^X M opened no question: %q", m.prActNote)
	}
	res, _ := m.Update(cmd())
	m = settled(res.(model))
	if want := []string{needsGH + "1", needsGH + "6"}; !slices.Equal(*asked, want) {
		t.Fatalf("asked about %v, want %v", *asked, want)
	}
	if v := strip2(m.View()); !strings.Contains(v, "Merge 2 PRs, each with a merge commit?") || !strings.Contains(v, "shop#1") || !strings.Contains(v, "shop#6") {
		t.Errorf("the question lists them:\n%s", v)
	}
	if len(ran()) != 0 {
		t.Fatal("something merged before the answer")
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	for i := 0; cmd != nil && i < 50 && m.prBatch.phase != batchDone; i++ {
		res, cmd = m.Update(cmd())
		m = res.(model)
	}
	if m.prBatch.phase != batchDone || len(ran()) != 2 {
		t.Fatalf("phase %v, ran %v", m.prBatch.phase, ran())
	}
	m = settled(m)
	m = keyType(m, tea.KeyEsc)
	if m.prBatch != nil || m.needs == nil || len(m.prMarks) != 0 {
		t.Errorf("closing the results: popup %v, screen %v, marks %v", m.prBatch != nil, m.needs != nil, m.prMarks)
	}
	if k := needsKeys(m); slices.Contains(k, "1") || slices.Contains(k, "6") || !slices.Contains(k, "7") {
		t.Errorf("what merged has left the list: %v", k)
	}
}

// ^X A marks every ready PR and none that isn't; the marks go with the screen.
func TestNeedsMarksAllReady(t *testing.T) {
	at := time.Now()
	m := needsOnPR(t, &at)
	m, _ = chord(m, "a")
	if len(m.prMarks) != 3 || m.prMarks[needsGH+"4"] {
		t.Fatalf("marks %v", m.prMarks)
	}
	for range 3 {
		m = keyType(m, tea.KeyCtrlN)
	}
	if m, _ = key(m, spaceKey); m.prMarks[needsGH+"4"] || !strings.Contains(m.prActNote, "can't be marked") {
		t.Errorf("one in trouble: marks %v, note %q", m.prMarks, m.prActNote)
	}
	m = keyType(m, tea.KeyEsc)
	if m.needs != nil || m.prMarks != nil {
		t.Errorf("closed %v, marks %v", m.needs == nil, m.prMarks)
	}
}

func TestNeedsMarksFit(t *testing.T) {
	for _, w := range []int{50, 80, 120, 200} {
		at := time.Now()
		m := needsOnPR(t, &at)
		m.width = w
		m, _ = chord(m, "a")
		mid, _ := key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
		v := mid.View()
		lines := strings.Split(v, "\n")
		if len(lines) > m.height {
			t.Errorf("%d columns: %d rows", w, len(lines))
		}
		for _, l := range lines {
			if ansi.StringWidth(l) > w {
				t.Errorf("%d columns: %q", w, strip2(l))
			}
		}
		if !strings.Contains(strip2(v), "merge 3 marked") {
			t.Errorf("%d columns: the merge key isn't shown", w)
		}
	}
}

// An unfiltered PR can stay ready while a title change moves the filtered selection.
// Inspect the command target only. No action command runs.
func TestNeedsGuardFilteredAction(t *testing.T) {
	for _, change := range []bool{true, false} {
		at := time.Now()
		m := needsOnPR(t, &at)
		stubPage(t)
		stubMerges(t, github.RepoMerges{Merge: true}, true, nil)
		stubPRActMethods(t, nil)
		m = press(m, "/")
		for _, r := range "made-up" {
			m = press(m, string(r))
		}
		m = keyType(m, tea.KeyEnter)
		if m.prRow() != needsGH+"6" || m.prScr.filtering {
			t.Fatalf("filtered to %q, editing %t", m.prRow(), m.prScr.filtering)
		}
		at = at.Add(4 * time.Second)
		p := m.prs[needsGH+"6"]
		p.Read = at.Add(time.Minute)
		if change {
			p.Title = "renamed"
		}
		b := github.Board{Watching: true}
		b.Updated, b.PRs = at, slices.Clone(m.board)
		for i := range b.PRs {
			if b.PRs[i].PR == needsGH+"6" {
				b.PRs[i].Info = p
			}
		}
		res, _ := m.Update(savedBoardMsg{prev: m.watchFile, b: b})
		m = res.(model)
		want := needsGH + "6"
		if change {
			want = needsGH + "7"
		}
		if m.prRow() != want {
			t.Fatalf("change %t, on %q, want %q", change, m.prRow(), want)
		}
		m, _ = chord(m, "m")
		if change {
			if len(m.prActing) > 0 || m.prAsk != nil || len(m.prMergeWaits) > 0 {
				t.Errorf("action followed replacement row: %v", m.prActing)
				continue
			}
			at = at.Add(4 * time.Second)
			m, _ = chord(m, "m")
		}
		if _, ok := m.prActing[want]; !ok {
			t.Errorf("fresh action lost on %s", want)
		}
	}
}
