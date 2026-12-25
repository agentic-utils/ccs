package tui

import (
	"strings"
	"testing"
)

// A search that finds nothing says so, and why one that looks right may not.
func TestNoMatchSaysWhy(t *testing.T) {
	m := filterModel(t)
	m.width, m.height = 140, 40
	for _, tc := range []struct {
		q    string
		want []string
		not  string
	}{
		{"zebra crossing", []string{"Nothing matches zebra crossing", "search for zebra.*crossing", "esc clears"}, "isn't a filter"},
		{"zebra", []string{"Nothing matches zebra", "esc clears"}, "side by side"},
		{"zebra.*crossing now", []string{"Nothing matches"}, "side by side"}, // already a pattern
		{"is:stuck", []string{"is:stuck isn't a filter", "is: takes waiting, asked, busy"}, "side by side"},
		{"age:soon", []string{"age:soon isn't a filter", "such as <1d"}, "side by side"},
		{"in:nowhere", []string{"Nothing matches in:nowhere"}, "isn't a filter"},
	} {
		if got := search(&m, tc.q); len(got) != 0 {
			t.Fatalf("%q lists %q", tc.q, got)
		}
		v := strings.Join(strings.Fields(strip2(m.View())), " ")
		for _, want := range tc.want {
			if !strings.Contains(v, want) {
				t.Errorf("%q: no %q in\n%s", tc.q, want, strip2(m.View()))
			}
		}
		if strings.Contains(v, tc.not) {
			t.Errorf("%q: says %q", tc.q, tc.not)
		}
	}
	search(&m, "login")
	if strings.Contains(strip2(m.View()), "Nothing matches") {
		t.Error("a search with results says nothing of the sort")
	}
	for _, w := range []int{20, 40, 80} { // it never overflows a small screen
		m.width, m.height = w, 6
		search(&m, "zebra crossing")
		if n := strings.Count(m.View(), "\n") + 1; n > 6 {
			t.Errorf("%d wide: %d rows on a screen of 6", w, n)
		}
	}
}
