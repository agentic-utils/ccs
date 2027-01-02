package tui

import (
	"fmt"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"slices"
	"strings"
	"testing"
)

func draftModel(t testing.TB) model {
	m := manySessionsModel(t, 2000, 20)
	m.chatFocus = true
	m.chatInput.Focus()
	m.sortList()
	return m
}
func draftUpdate(m model) model {
	n, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")})
	return n.(model)
}
func TestDraftOrder(t *testing.T) {
	m := draftModel(t)
	n := draftUpdate(m)
	if n.chatInput.Value() != "z" || n.sorts != m.sorts {
		t.Fatalf("draft %q sorts %d", n.chatInput.Value(), n.sorts-m.sorts)
	}
	want := append([]listItem(nil), n.filtered...)
	n.sortList()
	if len(want) != len(n.filtered) {
		t.Fatal("length")
	}
	for i := range want {
		if want[i].conv.SessionID != n.filtered[i].conv.SessionID {
			t.Fatal(i)
		}
	}
}
func BenchmarkDraftEdit(b *testing.B) {
	m := draftModel(b)
	for b.Loop() {
		draftUpdate(m)
	}
}
func BenchmarkNamedSort(b *testing.B) {
	m := manySessionsModel(b, 2000, 20)
	for i := range m.filtered {
		if i < 500 {
			m.filtered[i].conv.Kind = transcript.KindCodex
			m.filtered[i].conv.Title = fmt.Sprint(i)
		}
	}
	for b.Loop() {
		m.sortList()
	}
}
func linearLauncher(items []listItem, i int) int {
	c := items[i].conv
	if c.Kind != transcript.KindCodex || c.Title == "" {
		return -1
	}
	best := -1
	for j, it := range items {
		if j == i || !slices.Contains(it.conv.Launches, c.Title) || it.conv.FirstTimestamp > c.FirstTimestamp {
			continue
		}
		if best < 0 || it.conv.FirstTimestamp > items[best].conv.FirstTimestamp {
			best = j
		}
	}
	return best
}

func TestLauncherOrder(t *testing.T) {
	items := make([]listItem, 100)
	var index launchIndex
	for i := range items {
		items[i].conv = transcript.Conversation{Kind: transcript.KindCodex, Title: fmt.Sprint(i % 7), Launches: []string{fmt.Sprint(i % 5)}, FirstTimestamp: fmt.Sprint(i % 9)}
	}
	for i := range items {
		if index.codexLauncher(items, i) != linearLauncher(items, i) {
			t.Fatal(i)
		}
	}
}

func history() model {
	m := model{items: make([]listItem, 2000)}
	for i := range m.items {
		m.items[i].conv.SessionID = fmt.Sprint(i)
		m.items[i].searchLower = strings.Repeat("a", 16384)
	}
	m.items[7].searchLower = "needle"
	return m
}
func BenchmarkExtendSearch(b *testing.B) {
	m := history()
	m.filterItems(transcript.SplitQuery("need"))
	q := transcript.SplitQuery("needl")
	for b.Loop() {
		n := m
		n.filterItems(q)
	}
}
func TestExtendSearch(t *testing.T) {
	m := history()
	m.filterItems(transcript.SplitQuery("need"))
	q := transcript.SplitQuery("needl")
	if alloc := testing.AllocsPerRun(2, func() { n := m; n.filterItems(q) }); alloc > 500 {
		t.Fatalf("extension allocated %.0f times", alloc)
	}
	for _, raw := range []string{"needle", "needle absent", "nee.*", "n", "need", "needle"} {
		n := model{items: m.items}
		n.textInput.SetValue(raw)
		m.textInput.SetValue(raw)
		q := transcript.SplitQuery(raw)
		n.filterItems(q)
		m.filterItems(q)
		if !slices.EqualFunc(m.filtered, n.filtered, func(a, b listItem) bool { return a.conv.SessionID == b.conv.SessionID && a.rank == b.rank }) || m.apart != n.apart {
			t.Fatal(raw)
		}
	}
}
