package tui

import (
	"maps"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// The command palette (^T F): every action that works right now, from the
// same list as ? help (shortcuts), filtered by the search's word rule.
// Enter closes it and replays the action's keys through Update, so the
// action runs exactly as its key would, y/n questions included; the palette
// has no action code of its own. The exception is a row that acts on one of
// ^O's PRs (palettePRs): it stops at the PRs tab, since replaying the rest
// would act on whichever PR came first, a merge included, without the user
// having seen which.

// paletteKey is the palette's own key, as shortcuts lists it.
const paletteKey = "^T F"

// historyKeys is the ? help line for back and forward through the
// selections (history.go), which the palette splits into two rows.
const historyKeys = "Alt+←→"

// paletteRecentMax is how many recently run actions the palette remembers
// (in memory only) to list first while its filter is empty.
const paletteRecentMax = 8

// popPRs starts the keys that act in ^O's PRs tab, as shortcuts lists them.
const popPRs = "^O ^X "

// palettePRs is each of those that acts on one PR: what its row says, and
// what its chord does as the PRs tab says it once there.
var palettePRs = map[string][2]string{
	popPRs + "M": {"choose it in ^O, then ^X M", "merges it"},
	popPRs + "D": {"choose it in ^O, then ^X D", "turns it to a draft, or back to ready"},
	popPRs + "C": {"choose it in ^O, then ^X C", "closes or reopens it"},
	popPRs + "O": {"choose it in ^O, then ^X O", "opens it in the browser"},
	popPRs + "S": {"choose it in ^O, then ^X S", "goes to the session that owns it"},
}

// paletteNameCols is the width of the palette's column of names, which every
// name fits.
const paletteNameCols = 21

// paletteNames is each action's short name and the other words people would
// type for it, by its key. TestPaletteNamesEveryAction wants one for every
// row the palette can list.
var paletteNames = map[string]struct{ name, words string }{
	keyTab:       {"next that needs you", "waiting attention question"},
	keyBackTab:   {"last that needs you", "previous waiting attention question"},
	"Alt+←":      {"back", "previous history"},
	"Alt+→":      {"forward", "next history"},
	"^C":         {"quit", "exit close ccs"},
	"^F":         {"fork session", "branch copy duplicate clone"},
	"^G":         {"PR screen", "pull requests review diff"},
	"^L":         {"changelog", "release notes whats new versions news"},
	"^O":         {"session's overview", "prs todos lists links artifacts decisions"},
	"^R":         {"refresh", "reload rescan"},
	"^S":         {"send command result", "output"},
	"^Y":         {"needs you", "inbox waiting questions attention"},
	"^Z":         {"undo", "revert take back"},
	"ctrl+b":     {"run in background", "task"},
	popPRs + "A": {"mark ready PRs", "select all batch merge"},
	popPRs + "C": {"close or reopen a PR", "pull request"},
	popPRs + "D": {"draft or ready a PR", "pull request mark"},
	popPRs + "M": {"merge a PR", "pull request auto-merge admin"},
	popPRs + "O": {"open a PR", "pull request github browser"},
	popPRs + "S": {"go to a PR's session", "pull request owner"},
	switchHint:   {"switch agent", "claude codex gemini agy model"},
	"^X C":       {"closed sessions", "show hide finished old"},
	"^X D":       {"delete session", "remove bin trash"},
	"^X E":       {"rename session", "edit name title"},
	"^X F":       {"session details", "info header model context"},
	"^X K":       {"close session", "kill stop end"},
	"^X N":       {"new session", "start launch create"},
	"^X O":       {"go to its tab", "open focus terminal window pane"},
	"^X P":       {"pin or unpin", "favourite top"},
	"^X R":       {"restart session", "resume reload"},
	"^X S":       {"send queued message", "now"},
	"^X W":       {"hand over and close", "wrap up parent"},
	"^X X":       {"shrink its file", "prune compact file size disk"},
	"^X ^C":      {"interrupt turn", "stop cancel escape"},

	"^T C": {"settings", "preferences"},
	"^X Y": {"copy last reply", "clipboard answer"},
	"^T D": {"decisions", "choices answers log why"},
	"^T E": {"usage", "quota tokens limit allowance cost spend"},
	"^T H": {"while you were away", "summary missed"},

	"^T J": {"sort tabs", "order arrange iterm tmux"},

	"^T M": {"sort into topics", "reorg organise group orchestrators"},
	"^T N": {"update ccs", "upgrade newest version install"},
	"^T O": {"orchestrator", "coordinator"},

	"^T Q": {"CPU profile", "slow performance debug"},

	"^T U": {"switch account", "login user cswap organisation"},

	"^T Z": {"bin", "trash deleted undelete restore recover"},
}

// paletteRow is one action: its key as ? help shows it, what it does, and
// the keys that run it.
type paletteRow struct {
	key, what   string
	action      string // separate recent actions that share a chord on different screens
	name, words string // its short name, and other words the filter finds it by (paletteNames)
	help        string // ? help's words for it, when what isn't them: the filter finds it by either
	seq         []tea.KeyMsg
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
		"^Y":       {Type: tea.KeyCtrlY},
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
	prs := m.needs == nil && len(m.filtered) > 0 && len(m.prLinks(m.filtered[m.cursor].conv)) > 0
	for _, s := range m.shortcuts() {
		if s[0] == "" || s[0] == paletteKey || strings.HasPrefix(s[0], popPRs) && !prs {
			continue
		}
		if pr, ok := palettePRs[s[0]]; ok {
			rows = append(rows, paletteRow{key: s[0], what: pr[0], help: s[1], seq: paletteSeq("^O")})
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
	// The PR screen and Needs You use the session chords for different
	// actions. Share the PR labels from the overview, but keep the direct
	// keys, descriptions and recent choices specific to this screen.
	prScreen := m.screenCovers()
	for i, r := range rows {
		n := paletteNames[r.key]
		action := r.key
		if prScreen {
			switch {
			case strings.HasPrefix(r.key, "^X "):
				n = paletteNames["^O "+r.key]
				action = "pr " + r.key
			case r.key == keyTab:
				n.name, n.words = "conversation or diff", "switch PR view"
				action = "pr " + r.key
			case r.key == "^O":
				n.name, n.words = "session PRs", "pull requests"
				action = "pr " + r.key
			case r.key == "^G" && m.needs == nil:
				n.name, n.words = "close PR screen", "back to sessions"
				action = "pr " + r.key
			}
		}
		if r.key == "^Y" && m.needs != nil {
			n.name, n.words = "close Needs You", "back"
			action = "needs " + r.key
		}
		rows[i].name, rows[i].words, rows[i].action = n.name, n.words, action
	}
	for _, p := range settingsRows {
		rows = append(rows, paletteRow{key: "^T C", name: p.name, what: p.tip, words: p.id})
	}
	rank := func(r paletteRow) int {
		if i := slices.Index(m.paletteRecent, r.action); i >= 0 {
			return i
		}
		return len(m.paletteRecent)
	}
	slices.SortStableFunc(rows, func(a, b paletteRow) int { return rank(a) - rank(b) })
	return rows
}

// paletteShown is paletteRows filtered by the search's word rule over what
// each is called, its other words, what it does and its key: found by its
// name first, then by those words, then by the rest.
func (m model) paletteShown() []paletteRow {
	rows := m.paletteRows()
	terms := strings.Fields(strings.ToLower(m.paletteInput.Value()))
	if len(terms) == 0 {
		return rows
	}
	rank := func(r paletteRow) int {
		for i, text := range []string{r.name, r.name + " " + r.words, r.name + " " + r.words + " " + r.what + " " + r.help + " " + r.key} {
			if transcript.QueryMatches(strings.ToLower(text), "", terms) {
				return i
			}
		}
		return -1
	}
	rows = slices.DeleteFunc(rows, func(r paletteRow) bool { return rank(r) < 0 })
	slices.SortStableFunc(rows, func(a, b paletteRow) int { return rank(a) - rank(b) })
	return rows
}

// openPalette opens the palette with an empty filter at its first row.
func (m *model) openPalette() {
	stats.Record("tui.palette", stats.Key)
	m.helpOpen = false
	m.paletteOpen, m.paletteCursor, m.paletteTop = true, 0, 0
	m.paletteInput.SetValue("")
	m.selectPalette(m.paletteShown(), 0)
}

// A live refresh can remove a row or change what a key does. Enter must
// follow the chosen action and target, even when its old slot still exists.
type paletteChoice struct {
	action, setting, what    string
	session, pr, head, marks string
	draft                    bool
	pid                      int
}

func (m model) paletteChoiceFor(r paletteRow) paletteChoice {
	c := paletteChoice{action: r.action, what: r.what}
	if r.key == "^T C" {
		c.setting = r.words
	} else if m.screenCovers() {
		c.pr = m.prRow()
		c.head = m.prs[c.pr].Head
		c.draft = m.prs[c.pr].Draft
		if r.key == "^X M" {
			c.marks = strings.Join(slices.Sorted(maps.Keys(m.prMarks)), "\n")
		}
	} else {
		c.session = m.selectedSession()
		c.pid = m.livePIDs[c.session]
	}
	return c
}

// paletteIndex returns -1 if a gesture is needed to select a new action.
func (m model) paletteIndex(shown []paletteRow) int {
	return slices.IndexFunc(shown, func(r paletteRow) bool {
		return r.action == m.palettePick.action && m.paletteChoiceFor(r) == m.palettePick
	})
}

func (m model) paletteStart(cur, total int) int {
	rows := m.paletteRowsShown()
	top := min(m.paletteTop, max(total-rows, 0))
	if cur < 0 {
		return top
	}
	return max(min(top, cur), cur-rows+1)
}

func (m *model) selectPalette(shown []paletteRow, index int) {
	if len(shown) == 0 {
		m.paletteCursor, m.paletteTop, m.palettePick = 0, 0, paletteChoice{}
		return
	}
	m.paletteCursor = min(max(index, 0), len(shown)-1)
	m.palettePick = m.paletteChoiceFor(shown[m.paletteCursor])
	m.paletteTop = m.paletteStart(m.paletteCursor, len(shown))
}

// paletteRowsShown is how many rows the palette shows at once: the screen
// less the title row, the border, the filter box, a blank and the footer.
func (m model) paletteRowsShown() int { return max(m.height-9, 3) }

// paletteWidth is the palette's text width.
func (m model) paletteWidth() int { return min(max(m.width-10, 30), linksMaxWidth) }

// paletteKeyMsg handles a key while the palette is open: it owns the
// keyboard. k is the key, "^t f" for the chord that opened it.
func (m model) paletteKeyMsg(k string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	move := func(by int) {
		shown := m.paletteShown()
		cur := m.paletteIndex(shown)
		if cur < 0 {
			// Choose the row in the vacant slot with Down, the one above with Up.
			cur = m.paletteCursor
			if by > 0 {
				cur--
			}
		}
		m.selectPalette(shown, cur+by)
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
		shown := m.paletteShown()
		cur := m.paletteIndex(shown)
		if cur < 0 {
			return m, nil
		}
		return m.runPaletteRow(shown[cur])
	default:
		if isChord(k) { // another chord: nothing in the palette
			return m, nil
		}
		before := m.paletteInput.Value()
		var cmd tea.Cmd
		m.paletteInput, cmd = editKey(m.paletteInput, msg)
		if m.paletteInput.Value() != before {
			m.selectPalette(m.paletteShown(), 0)
		}
		return m, cmd
	}
	return m, nil
}

// runPaletteRow closes the palette, remembers the action as recently run,
// and presses its keys through Update, as if typed.
func (m model) runPaletteRow(r paletteRow) (tea.Model, tea.Cmd) {
	stats.Record("tui.palette_run", stats.Key)
	m.paletteOpen = false
	if r.key == "^T C" {
		m.openPreferences(r.words)
		return m, nil
	}
	m.paletteRecent = append([]string{r.action}, slices.DeleteFunc(slices.Clone(m.paletteRecent), func(k string) bool { return k == r.action })...)
	if len(m.paletteRecent) > paletteRecentMax {
		m.paletteRecent = m.paletteRecent[:paletteRecentMax]
	}
	if strings.HasPrefix(r.key, popPRs) {
		m.popLast = tabPRs // not the tab ^O was last on
	}
	var cur tea.Model = m
	var cmds []tea.Cmd
	for _, km := range r.seq {
		var cmd tea.Cmd
		cur, cmd = cur.(model).Update(km)
		cmds = append(cmds, cmd)
	}
	if pr, ok := palettePRs[r.key]; ok {
		if m = cur.(model); m.linksOpen && m.linksTab == tabPRs {
			m.linksNavigating = true // a row is chosen: ↓ goes to the next
			m.prActNote = "nothing done yet: ↑↓ to the PR, then " + strings.TrimPrefix(r.key, "^O ") + " " + pr[1]
			cur = m
		}
	}
	return cur, tea.Batch(cmds...)
}

// paletteOn is what the session actions act on, for the title: the popup
// covers most of a small screen, the selected row with it. On the needs-you
// screen a PR's rows name it themselves.
func (m model) paletteOn() string {
	if m.screenCovers() {
		if u := m.prRow(); u != "" {
			return " · on " + github.PRName(u)
		}
		return ""
	}
	if len(m.filtered) == 0 || m.needs != nil && m.needsNoSession() {
		return ""
	}
	return " · on " + transcript.GetTopic(m.filtered[m.cursor].conv)
}

// palettePopup draws the palette: the filter box, then a row per action,
// its name, what it does and its key bold at the right, the cursor's row
// marked; it scrolls with the cursor, with a scrollbar on its
// right border when it doesn't fit.
func (m model) palettePopup() string {
	width, rows := m.paletteWidth(), m.paletteRowsShown()
	shown := m.paletteShown()
	cur := m.paletteIndex(shown)
	start := m.paletteStart(cur, len(shown))
	end := min(start+rows, len(shown))
	var b strings.Builder
	b.WriteString("\033[1mcommands\033[22m" + ansi.Truncate(m.paletteOn(), width-len("commands"), "…") + "\033[0m\n")
	in := fitBox(m.paletteInput, width-4)
	b.WriteString(in.View() + "\n\n")
	for i := start; i < end; i++ {
		r := shown[i]
		keyW := ansi.StringWidth(r.key)
		name := r.name + strings.Repeat(" ", max(paletteNameCols-ansi.StringWidth(r.name), 0)) + "  "
		what := ansi.Truncate(name+r.what, max(width-2-keyW-2, 4), "…")
		pad := max(width-2-ansi.StringWidth(what)-keyW, 1)
		row := what
		if len(what) > len(name) {
			row = name + "\033[90m" + what[len(name):] + "\033[39m"
		}
		row += strings.Repeat(" ", pad) + "\033[1;33m" + r.key + "\033[22;39m"
		if i == cur {
			row = cursorFill("› "+what+strings.Repeat(" ", pad)+r.key, width, true)
		} else {
			row = "  " + row
		}
		b.WriteString(row + "\033[0m\n")
	}
	if len(shown) == 0 {
		b.WriteString("\033[90mno action matches\033[0m\n")
	}
	footer := hints("↑↓", "move", keyEnter, "run", paletteKey+"/"+keyEsc, "close")
	if cur < 0 && len(shown) > 0 {
		footer = hints("↑↓", "reselect", keyEsc, "close") + " · actions changed"
	}
	b.WriteString("\n\033[90m" + ansi.Truncate(footer, width, "…") + "\033[0m")
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1).
		Render(b.String())
	return borderBar(box, 4, len(shown), start, end-start) // under the border, the title, the filter box and a blank
}
