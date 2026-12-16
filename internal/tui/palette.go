package tui

import (
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The command palette (^T F): every action that works right now, from the
// same list as ? help (shortcuts), filtered by the search's word rule.
// Enter closes it and replays the action's keys through Update, so the
// action runs exactly as its key would, y/n questions included; the palette
// has no action code of its own.

// paletteKey is the palette's own key, as shortcuts lists it.
const paletteKey = "^T F"

// historyKeys is the ? help line for back and forward through the
// selections (history.go), which the palette splits into two rows.
const historyKeys = "Alt+←→"

// paletteRecentMax is how many recently run actions the palette remembers
// (in memory only) to list first while its filter is empty.
const paletteRecentMax = 8

// paletteRow is one action: its key as ? help shows it, what it does, and
// the keys that run it.
type paletteRow struct {
	key, what string
	seq       []tea.KeyMsg
}

// paletteSeq turns a key label from shortcuts into the key presses that run
// it, or nil when it isn't one action a replay can run (moving around,
// typing, a menu's keys, and ?, which after a search's text types a ?).
// A chord's letter may carry an alternative after a slash (^X D/esc),
// which is dropped.
func paletteSeq(label string) []tea.KeyMsg {
	named := map[string]tea.KeyMsg{
		"^X":       {Type: tea.KeyCtrlX},
		"^T":       {Type: tea.KeyCtrlT},
		"^C":       {Type: tea.KeyCtrlC},
		"^R":       {Type: tea.KeyCtrlR},
		"^L":       {Type: tea.KeyCtrlL},
		"^O":       {Type: tea.KeyCtrlO},
		"^G":       {Type: tea.KeyCtrlG},
		"^F":       {Type: tea.KeyCtrlF},
		"^S":       {Type: tea.KeyCtrlS},
		"ctrl+b":   {Type: tea.KeyCtrlB},
		"^Z":       {Type: tea.KeyCtrlZ},
		"Alt+←":    {Type: tea.KeyLeft, Alt: true},
		"Alt+→":    {Type: tea.KeyRight, Alt: true},
		keyTab:     {Type: tea.KeyTab},
		keyBackTab: {Type: tea.KeyShiftTab},
	}
	var seq []tea.KeyMsg
	for i, tok := range strings.Fields(label) {
		if before, _, ok := strings.Cut(tok, "/"); ok && i > 0 && before != "" {
			tok = before
		}
		if km, ok := named[tok]; ok {
			seq = append(seq, km)
			continue
		}
		r := []rune(tok)
		if i == 0 || len(r) != 1 || r[0] < 'A' || r[0] > 'Z' {
			return nil
		}
		seq = append(seq, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r[0] + 'a' - 'A'}})
	}
	return seq
}

// paletteRows is every action that works right now (shortcuts' entries a
// replay can run, the palette's own key left out), the recently run first.
func (m model) paletteRows() []paletteRow {
	var rows []paletteRow
	for _, s := range m.shortcuts() {
		if s[0] == "" || s[0] == paletteKey {
			continue
		}
		if s[0] == historyKeys { // two actions on one help line: a row each
			rows = append(rows,
				paletteRow{key: "Alt+←", what: "back to the session you selected before", seq: paletteSeq("Alt+←")},
				paletteRow{key: "Alt+→", what: "forward again through the sessions you selected", seq: paletteSeq("Alt+→")})
			continue
		}
		if seq := paletteSeq(s[0]); seq != nil {
			rows = append(rows, paletteRow{key: s[0], what: s[1], seq: seq})
		}
	}
	rank := func(r paletteRow) int {
		if i := slices.Index(m.paletteRecent, r.key); i >= 0 {
			return i
		}
		return len(m.paletteRecent)
	}
	slices.SortStableFunc(rows, func(a, b paletteRow) int { return rank(a) - rank(b) })
	return rows
}

// paletteShown is paletteRows filtered by the search's word rule over what
// each does and its key.
func (m model) paletteShown() []paletteRow {
	rows := m.paletteRows()
	terms := strings.Fields(strings.ToLower(m.paletteInput.Value()))
	if len(terms) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(r paletteRow) bool {
		return !transcript.QueryMatches(strings.ToLower(r.what+" "+r.key), "", terms)
	})
}

// openPalette opens the palette with an empty filter at its first row.
func (m *model) openPalette() {
	stats.Record("tui.palette", stats.Key)
	m.helpOpen = false
	m.paletteOpen, m.paletteCursor, m.paletteTop = true, 0, 0
	m.paletteInput.SetValue("")
}

// paletteRowsShown is how many rows the palette shows at once: the screen
// less the title row, the border, the filter box, a blank and the footer.
func (m model) paletteRowsShown() int { return max(m.height-9, 3) }

// paletteWidth is the palette's text width.
func (m model) paletteWidth() int { return min(max(m.width-10, 30), 100) }

// paletteKeyMsg handles a key while the palette is open: it owns the
// keyboard. k is the key, "^t f" for the chord that opened it.
func (m model) paletteKeyMsg(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	shown := m.paletteShown()
	move := func(by int) {
		if len(shown) == 0 {
			return
		}
		m.paletteCursor = min(max(m.paletteCursor+by, 0), len(shown)-1)
	}
	switch k {
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "esc", "^t f":
		m.paletteOpen = false
		return m, nil
	case "up", "ctrl+p":
		move(-1)
	case "down", "ctrl+n":
		move(1)
	case "pgup":
		move(-m.paletteRowsShown())
	case "pgdown":
		move(m.paletteRowsShown())
	case "enter":
		if len(shown) == 0 {
			return m, nil
		}
		return m.runPaletteRow(shown[min(m.paletteCursor, len(shown)-1)])
	default:
		if strings.HasPrefix(k, "^") { // another chord: nothing in the palette
			return m, nil
		}
		before := m.paletteInput.Value()
		var cmd tea.Cmd
		m.paletteInput, cmd = editKey(m.paletteInput, msg)
		if m.paletteInput.Value() != before {
			m.paletteCursor, m.paletteTop = 0, 0
		}
		return m, cmd
	}
	rows := m.paletteRowsShown()
	if m.paletteCursor < m.paletteTop {
		m.paletteTop = m.paletteCursor
	} else if m.paletteCursor >= m.paletteTop+rows {
		m.paletteTop = m.paletteCursor - rows + 1
	}
	return m, nil
}

// runPaletteRow closes the palette, remembers the action as recently run,
// and presses its keys through Update, as if typed.
func (m model) runPaletteRow(r paletteRow) (tea.Model, tea.Cmd) {
	stats.Record("tui.palette_run", stats.Key)
	m.paletteOpen = false
	m.paletteRecent = append([]string{r.key}, slices.DeleteFunc(slices.Clone(m.paletteRecent), func(k string) bool { return k == r.key })...)
	if len(m.paletteRecent) > paletteRecentMax {
		m.paletteRecent = m.paletteRecent[:paletteRecentMax]
	}
	var cur tea.Model = m
	var cmds []tea.Cmd
	for _, km := range r.seq {
		var cmd tea.Cmd
		cur, cmd = cur.(model).Update(km)
		cmds = append(cmds, cmd)
	}
	return cur, tea.Batch(cmds...)
}

// palettePopup draws the palette: the filter box, then a row per action,
// what it does on the left and its key bold at the right, the cursor's row
// marked; it scrolls with the cursor, with a scrollbar when it doesn't fit.
func (m model) palettePopup() string {
	width, rows := m.paletteWidth(), m.paletteRowsShown()
	shown := m.paletteShown()
	cur := min(m.paletteCursor, max(len(shown)-1, 0))
	start := min(m.paletteTop, max(len(shown)-rows, 0))
	end := min(start+rows, len(shown))
	top, size, bar := scrollThumb(len(shown), start, end-start)
	rowW := width
	if bar {
		rowW--
	}
	var b strings.Builder
	b.WriteString("\033[1mcommands\033[0m\n")
	in := m.paletteInput
	in.Width = width - 4
	b.WriteString(in.View() + "\n\n")
	for i := start; i < end; i++ {
		r := shown[i]
		keyW := ansi.StringWidth(r.key)
		what := ansi.Truncate(r.what, max(rowW-2-keyW-2, 4), "…")
		pad := max(rowW-2-ansi.StringWidth(what)-keyW, 1)
		row := what + strings.Repeat(" ", pad) + "\033[1;33m" + r.key + "\033[22;39m"
		if i == cur {
			row = "\033[1m› \033[22m\033[7m" + what + "\033[27m" + strings.Repeat(" ", pad) + "\033[1;33m" + r.key + "\033[0m"
		} else {
			row = "  " + row
		}
		if bar {
			row = withBar(row, width, barCell(i-start, top, size))
		}
		b.WriteString(row + "\033[0m\n")
	}
	if len(shown) == 0 {
		b.WriteString("\033[90mno action matches\033[0m\n")
	}
	b.WriteString("\n\033[90m" + ansi.Truncate(hints("↑↓", "move", keyEnter, "run", paletteKey+"/"+keyEsc, "close"), width, "…") + "\033[0m")
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1).
		Render(b.String())
}
