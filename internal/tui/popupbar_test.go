package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// thumbOnBorder checks box, a popup as drawn: every row as wide as its top
// one, its right border a line with no gap, and no bar inside it. It gives
// the rows whose border is a scrollbar's thumb.
func thumbOnBorder(t *testing.T, name, box string) (thumb []int) {
	t.Helper()
	lines := strings.Split(box, "\n")
	w := ansi.StringWidth(lines[0])
	for i, l := range lines {
		plain := ansi.Strip(l)
		if got := ansi.StringWidth(l); got != w {
			t.Errorf("%s: row %d is %d wide, the box %d: %q", name, i, got, w, plain)
		}
		if i == 0 || i == len(lines)-1 {
			continue
		}
		switch edge := ansi.Strip(ansi.Cut(l, w-1, w)); edge {
		case "┃":
			thumb = append(thumb, i)
		case "│":
		default:
			t.Errorf("%s: row %d's border is %q", name, i, edge)
		}
		if in := ansi.Strip(ansi.Cut(l, w-3, w-1)); strings.ContainsAny(in, "│┃") {
			t.Errorf("%s: row %d has a bar inside the border: %q", name, i, plain)
		}
		if ansi.Strip(ansi.Cut(l, w-2, w-1)) != " " {
			t.Errorf("%s: row %d's text touches the border: %q", name, i, plain)
		}
	}
	return thumb
}

// A popup that scrolls draws its scrollbar on its right border: the thumb
// beside the first row at the top and the last at the end, and an ordinary
// border when everything fits.
func TestPopupScrollbarIsTheBorder(t *testing.T) {
	links := func(m model, n int) model {
		for i := range n {
			m.links = append(m.links, linkItem{url: fmt.Sprintf("https://e.io/%d", i), text: strings.Repeat("a made-up link ", 12)})
		}
		m.linksOpen = true
		return m
	}
	for _, width := range []int{50, 80, 120, 200} {
		base := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s", Cwd: "/p"}}}, "", nil)
		base.width, base.height = width, 24
		tall := base
		tall.height = 2000
		for _, c := range []struct {
			name     string
			fits     string
			top, end string
			first    int // the first scrolling row, from the box's top
		}{
			{"^O", links(base, 3).linksPopup(), links(base, 60).linksPopup(),
				func() string { m := links(base, 60); m.moveLinks(99); return m.linksPopup() }(), 4},
			{"^T F", tall.palettePopup(), base.palettePopup(),
				func() string {
					m := base
					m.paletteCursor = len(m.paletteShown()) - 1
					m.paletteTop = len(m.paletteShown()) - m.paletteRowsShown()
					return m.palettePopup()
				}(), 4},
			{"?", tall.helpPopup(), base.helpPopup(),
				func() string { m := base; m.scrollHelp(999); return m.helpPopup() }(), 2},
		} {
			name := fmt.Sprintf("%s at %d", c.name, width)
			if thumb := thumbOnBorder(t, name+", all of it", c.fits); len(thumb) > 0 {
				t.Errorf("%s: everything fits, so no scrollbar: %v", name, thumb)
			}
			top, end := thumbOnBorder(t, name+", top", c.top), thumbOnBorder(t, name+", end", c.end)
			if len(top) == 0 || len(end) != len(top) {
				t.Fatalf("%s: a thumb at the top %v and at the end %v", name, top, end)
			}
			rows := base.linksView().rows
			switch c.name {
			case "^T F":
				rows = base.paletteRowsShown()
			case "?":
				rows = base.helpRows()
			}
			if top[0] != c.first || end[len(end)-1] != c.first+rows-1 {
				t.Errorf("%s: the thumb runs from row %d to row %d, the rows are %d to %d", name, top[0], end[len(end)-1], c.first, c.first+rows-1)
			}
		}
	}
}
