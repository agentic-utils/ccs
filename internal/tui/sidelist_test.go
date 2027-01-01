package tui

import "testing"

func TestSideWindowKeepsSelectionAndClickTogether(t *testing.T) {
	list := sideList{
		sections: []string{"A", "A", "B", "B"},
		mark:     func(int) string { return "" },
		lines:    func(int, int) (string, string) { return "✓ title", "status" },
	}
	items := list.layout(30).items
	for height := 1; height <= len(items); height++ {
		for cur := 0; cur < 4; cur++ {
			for top := -1; top <= len(items); top++ {
				v := listViewport{start: sideTop(items, cur, top, height), body: height}
				y := sideRowOf(items, cur) - v.start
				for part := 0; part < min(2, height); part++ {
					slot, at, ok := v.hit(y+part, height)
					if !ok || slot != slotRow || items[at] != cur {
						t.Fatalf("height %d, item %d, top %d: click on part %d missed", height, cur, top, part)
					}
				}
			}
		}
	}
}

func TestSidePageStep(t *testing.T) {
	l := sideList{sections: []string{"A", "A", "A", "A", "A"}, mark: func(int) string { return " " }, lines: func(i, w int) (string, string) {
		if i%2 == 1 {
			return "✓ one two three four five", "details"
		}
		return "✓ short", "details"
	}}
	d := l.layout(11)
	for _, dir := range []int{-1, 1} {
		cur := 0
		if dir < 0 {
			cur = 4
		}
		for _, tc := range []struct{ height, step int }{{3, 1}, {5, 1}, {6, 2}, {8, 2}, {10, 3}} {
			if got := d.pageStep(cur, dir, tc.height); got != dir*tc.step {
				t.Errorf("direction %d height %d moved %d, items %v", dir, tc.height, got, d.items)
			}
			if got := l.layout(60).pageStep(cur, dir, tc.height); got != dir*(tc.height/2) {
				t.Fatal(got)
			}
		}
	}
}
