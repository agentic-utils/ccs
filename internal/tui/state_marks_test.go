package tui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/muesli/termenv"
)

// Each live state draws its symbol in the marks column, in the state's
// colour, in both layouts, while the title keeps that colour; idle and not
// running draw none.
func TestStateSymbols(t *testing.T) {
	conv := func(id, last string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id + " row", LastTimestamp: "2026-10-02T10:00:00Z", Messages: []transcript.Message{{Role: "assistant", Text: last}}}
	}
	convs := []transcript.Conversation{
		conv("waits", "go on."), conv("asks", "Want me to add that?"), conv("works", "on it."),
		conv("done", "finished."), conv("idle", "finished."), conv("gone", "finished."),
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 160, 40
	m.live = map[string]bool{"waits": true, "asks": true, "works": true, "done": true, "idle": true}
	m.chatStatus = map[string]sessions.SessionStat{"waits": {Status: "waiting"}, "asks": {Status: "idle"}, "works": {Status: "busy"}, "done": {Status: "idle"}, "idle": {Status: "idle"}}
	m.marks = &sessionMarks{
		Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Seen:  map[string]time.Time{"waits": time.Now(), "asks": time.Now(), "works": time.Now(), "idle": time.Now(), "gone": time.Now()},
	}
	item := func(id string) listItem {
		for _, it := range m.items {
			if it.conv.SessionID == id {
				return it
			}
		}
		t.Fatalf("%s not listed", id)
		return listItem{}
	}
	for _, c := range []struct{ id, glyph, colour string }{
		{"waits", waitGlyph, waitColour}, {"asks", askedGlyph, askedColour},
		{"works", busyGlyph, amber}, {"done", doneGlyph, doneColour},
	} {
		it := item(c.id)
		mark := "\033[" + c.colour + "m" + c.glyph + "\033[0m"
		title := "\033[" + c.colour + "m" + c.id + " row"
		if r := m.formatListItem(it, false); !strings.Contains(r, mark) || !strings.Contains(r, title) {
			t.Errorf("table, %s: %q and its title in %s: %q", c.id, c.glyph, c.colour, r)
		}
		if r := m.sidebarRow(it, false, 60)[0]; !strings.Contains(r, mark) || !strings.Contains(r, title) {
			t.Errorf("sidebar, %s: %q and its title in %s: %q", c.id, c.glyph, c.colour, r)
		}
		if r := strip2(m.sidebarRow(it, true, 60)[0]); !strings.Contains(r, "✻ "+c.glyph+" "+c.id) {
			t.Errorf("selected, %s: the symbol stays without colour: %q", c.id, r)
		}
	}
	for _, id := range []string{"idle", "gone"} {
		it := item(id)
		for _, r := range []string{strip2(m.formatListItem(it, false)), strip2(m.sidebarRow(it, false, 60)[0])} {
			if !strings.Contains(r, "✻   "+id) {
				t.Errorf("%s: no state symbol: %q", id, r)
			}
		}
	}
	if r := m.formatListItem(item("gone"), false); !strings.Contains(r, "\033[90mgone row") {
		t.Errorf("not running keeps its dim title: %q", r)
	}
}

// A subagent row has a symbol only while it works.
func TestSubagentStateSymbol(t *testing.T) {
	sub := transcript.Conversation{SessionID: "agent-a1", Kind: transcript.KindSubagent, ParentID: "p", Title: "helper"}
	m := initialModel(buildItems([]transcript.Conversation{sub}), "", nil)
	m.width = 160
	m.subagents = map[string]transcript.Subagent{"agent-a1": {LastWrite: time.Now()}}
	it := listItem{conv: sub}
	if g, c := m.stateMark(it); g != busyGlyph || c != amber {
		t.Errorf("a working subagent: ◐ in amber, got %q %q", g, c)
	}
	m.subagents["agent-a1"] = transcript.Subagent{LastWrite: time.Now().Add(-time.Hour)}
	if g, _ := m.stateMark(it); g != "" {
		t.Errorf("an idle subagent: none, got %q", g)
	}
	m.subagents["agent-a1"] = transcript.Subagent{Finished: true}
	if g, _ := m.stateMark(it); g != "" {
		t.Errorf("a finished subagent: none, got %q", g)
	}
}

// The symbols are drawn in palette colours, so a light theme repaints them
// with the titles, and with NO_COLOR every state still has its symbol.
func TestStateSymbolsUnderThemes(t *testing.T) {
	toLight := lightMap(termenv.TrueColor)
	glyphs := map[string]string{waitGlyph: waitColour, askedGlyph: askedColour, busyGlyph: amber, doneGlyph: "36"}
	seen := map[string]bool{}
	for g, c := range glyphs {
		if _, ok := toLight[c]; !ok {
			t.Errorf("%s's colour %s isn't in the palette, so a light theme wouldn't repaint it", g, c)
		}
		plain := repaint("\033["+c+"m"+g+"\033[0m\033[38;5;173m✻\033[0m", true, nil)
		if strings.Contains(plain, "38;") || strings.Contains(plain, "36m") || strip2(plain) != g+"✻" { // resets stay, colours go
			t.Errorf("NO_COLOR: %s keeps its symbol and loses its colour: %q", g, plain)
		}
		if seen[g] {
			t.Errorf("%s is used by two states", g)
		}
		seen[g] = true
	}
}

// The state's symbol sits by the title: after the margin (where a ! goes)
// and any tree connector, after the agent's glyph, right before the name,
// in both layouts, nested or not; a row with no state keeps the blank cell,
// so names at one depth line up.
func TestStateSymbolBesideTheTitle(t *testing.T) {
	m := treeModel(t)
	rowOf := func(title string, table bool) string {
		m.table = table
		for _, it := range m.filtered {
			if it.conv.Title == title {
				if table {
					return strip2(m.formatListItem(it, false))
				}
				return strip2(m.sidebarRow(it, false, 60)[0])
			}
		}
		t.Fatalf("%s not listed", title)
		return ""
	}
	for _, table := range []bool{false, true} {
		for title, want := range map[string]string{
			"hub": "✻   hub", "worker": "├ ✻ » worker", "sub": "│ └ ✻   sub", "fresh": "└ ✻ ● fresh",
		} {
			if r := rowOf(title, table); !strings.Contains(r, want) {
				t.Errorf("table=%v %s: want %q in %q", table, title, want, r)
			}
		}
		col := func(title string) int { // in cells: every glyph here is one
			r := rowOf(title, table)
			return utf8.RuneCountInString(r[:strings.Index(r, " "+title)])
		}
		if col("worker") != col("fresh") || col("worker") != col("hub")+2 {
			t.Errorf("table=%v: names at one depth line up, two cells in a level: hub %d, worker %d, fresh %d", table, col("hub"), col("worker"), col("fresh"))
		}
	}

	// Outside a tree: a spawned session's └ comes before the glyph too, and
	// the ! stays in the margin before it.
	conv := transcript.Conversation{SessionID: "kid", Title: "kid row", LastError: "429", LastTimestamp: "2026-10-02T10:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	k := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	k.width, k.height = 160, 40
	k.live = map[string]bool{"kid": true}
	k.chatStatus = map[string]sessions.SessionStat{"kid": {Status: "busy"}}
	it := listItem{conv: conv, depth: 1}
	if r := strip2(k.sidebarRow(it, false, 60)[0]); !strings.HasPrefix(r, "!└ ✻ ◐ kid row") {
		t.Errorf("sidebar, spawned: %q", r)
	}
	if r := strip2(k.formatListItem(it, false)); !strings.Contains(r, " !└ ✻ ◐ kid row") {
		t.Errorf("table, spawned: %q", r)
	}
	if r := strip2(k.sidebarRow(it, false, 60)[1]); !strings.HasPrefix(r, "       ") || strings.HasPrefix(r, "        ") {
		t.Errorf("its grey line starts under its name: %q", r)
	}
}
