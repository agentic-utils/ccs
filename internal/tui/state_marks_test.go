package tui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// Each of the six states draws its own symbol in the marks column, in its
// own colour, in both layouts, while the title keeps its colour: idle a
// green ○ by a plain title, not running a grey · by a dim one.
func TestStateSymbols(t *testing.T) {
	conv := func(id, last string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id + " row", LastTimestamp: "2026-10-02T10:00:00Z", Messages: []transcript.Message{{Role: "assistant", Text: last}}}
	}
	convs := []transcript.Conversation{
		conv("waits", "go on."), conv("asks", "Want me to add that?"), conv("works", "on it."),
		conv("done", "finished."), conv("idle", "finished."), conv("gone", "finished."),
	}
	convs[2].LastTimestamp = time.Now().UTC().Format(time.RFC3339) // busy and silent for long is stuck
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
	colours := map[string]bool{}
	for _, c := range []struct{ id, glyph, colour, titleColour string }{
		{"waits", waitGlyph, waitColour, waitColour}, {"asks", askedGlyph, askedColour, askedColour},
		{"works", busyGlyph, amber, amber}, {"done", doneGlyph, doneColour, doneColour},
		{"idle", idleGlyph, idleColour, ""}, {"gone", closedGlyph, closedColour, closedColour},
	} {
		if colours[c.colour] {
			t.Errorf("%s: colour %s is another state's too", c.id, c.colour)
		}
		colours[c.colour] = true
		it := item(c.id)
		if g, col := m.stateMark(it); g != c.glyph || col != c.colour {
			t.Errorf("%s: want %q in %s, got %q in %s", c.id, c.glyph, c.colour, g, col)
		}
		mark := "\033[" + c.colour + "m" + c.glyph + "\033[0m"
		title := c.id + " row"
		if c.titleColour != "" {
			title = "\033[" + c.titleColour + "m" + title
		} else {
			title = mark + " " + title // a plain title, right after its symbol
		}
		if r := m.sidebarRow(it, false, 60)[0]; !strings.Contains(r, mark) || !strings.Contains(r, title) {
			t.Errorf("sidebar, %s: %q and its title in %s: %q", c.id, c.glyph, c.colour, r)
		}
		if r := strip2(m.sidebarRow(it, true, 60)[0]); !strings.Contains(r, "✻ "+c.glyph+" "+c.id) {
			t.Errorf("selected, %s: the symbol stays without colour: %q", c.id, r)
		}
	}
	// No row leaves a blank cell between the agent's glyph and the name.
	for _, it := range m.items {
		if r := strip2(m.sidebarRow(it, false, 60)[0]); strings.Contains(r, "✻   ") {
			t.Errorf("%s: a blank cell after the glyph: %q", it.conv.SessionID, r)
		}
	}
	if r := rowText(m, item("gone"), false); !strings.Contains(r, "\033[90mgone row") {
		t.Errorf("not running keeps its dim title: %q", r)
	}
}

// A subagent row has ◐ while it works, the idle ○ while it's alive and
// quiet, and the grey · once finished.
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
	if g, c := m.stateMark(it); g != idleGlyph || c != idleColour {
		t.Errorf("an idle subagent: a green ○, got %q %q", g, c)
	}
	m.subagents["agent-a1"] = transcript.Subagent{Finished: true}
	if g, c := m.stateMark(it); g != closedGlyph || c != closedColour {
		t.Errorf("a finished subagent: a grey ·, got %q %q", g, c)
	}
}

// The symbols are drawn in palette colours, so a light theme repaints them
// with the titles, and with NO_COLOR all seven states keep shapes that differ.
func TestStateSymbolsUnderThemes(t *testing.T) {
	toLight := lightMap(termenv.TrueColor)
	glyphs := map[string]string{waitGlyph: waitColour, askedGlyph: askedColour, stuckGlyph: "31", busyGlyph: amber, doneGlyph: "36", idleGlyph: idleColour, closedGlyph: closedColour}
	if len(glyphs) != 7 {
		t.Fatalf("seven states, seven shapes: %v", glyphs)
	}
	seen := map[string]bool{}
	for g, c := range glyphs {
		if _, ok := toLight[c]; !ok {
			t.Errorf("%s's colour %s isn't in the palette, so a light theme wouldn't repaint it", g, c)
		}
		plain := repaint("\033["+c+"m"+g+"\033[0m\033[38;5;173m✻\033[0m", true, nil)
		if strings.Contains(plain, "38;") || strings.Contains(plain, "\033["+c+"m") || strip2(plain) != g+"✻" { // resets stay, colours go
			t.Errorf("NO_COLOR: %s keeps its symbol and loses its colour: %q", g, plain)
		}
		if seen[g] {
			t.Errorf("%s is used by two states", g)
		}
		seen[g] = true
		if w := ansi.StringWidth(g); w != 1 {
			t.Errorf("%s is %d cells, want one", g, w)
		}
	}
}

// The state's symbol sits by the title: after the margin (where a ! goes)
// and any tree connector, after the agent's glyph, right before the name,
// nested or not; every row has one, so names at one depth line up with no
// blank cell.
func TestStateSymbolBesideTheTitle(t *testing.T) {
	m := treeModel(t)
	rowOf := func(title string) string {
		for _, it := range m.filtered {
			if it.conv.Title == title {
				return strip2(m.sidebarRow(it, false, 60)[0])
			}
		}
		t.Fatalf("%s not listed", title)
		return ""
	}
	for title, want := range map[string]string{
		"hub": "✻ ○ hub", "worker": "├ ✻ » worker", "sub": "│ └ ✻ ○ sub", "fresh": "└ ✻ ● fresh",
	} {
		if r := rowOf(title); !strings.Contains(r, want) {
			t.Errorf("%s: want %q in %q", title, want, r)
		}
	}
	col := func(title string) int { // in cells: every glyph here is one
		r := rowOf(title)
		return utf8.RuneCountInString(r[:strings.Index(r, " "+title)])
	}
	if col("worker") != col("fresh") || col("worker") != col("hub")+2 {
		t.Errorf("names at one depth line up, two cells in a level: hub %d, worker %d, fresh %d", col("hub"), col("worker"), col("fresh"))
	}

	// Outside a tree: a spawned session's └ comes before the glyph too, and
	// the ! stays in the margin before it.
	conv := transcript.Conversation{SessionID: "kid", Title: "kid row", LastError: "429", LastTimestamp: time.Now().UTC().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	k := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	k.width, k.height = 160, 40
	k.live = map[string]bool{"kid": true}
	k.chatStatus = map[string]sessions.SessionStat{"kid": {Status: "busy"}}
	it := listItem{conv: conv, depth: 1}
	if r := strip2(k.sidebarRow(it, false, 60)[0]); !strings.HasPrefix(r, "!└ ✻ ◐ kid row") {
		t.Errorf("sidebar, spawned: %q", r)
	}
	if r := strip2(k.sidebarRow(it, false, 60)[1]); !strings.HasPrefix(r, "       ") || strings.HasPrefix(r, "        ") {
		t.Errorf("its grey line starts under its name: %q", r)
	}
}
