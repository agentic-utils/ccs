package tui

import "testing"

func TestSideWindowKeepsSelectionAndClickTogether(t *testing.T) {
	items := sideItems([]string{"A", "A", "B", "B"})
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
