package tui

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// parsedSession is a Claude transcript of lines run through parseLine.
func parsedSession(id string, lines ...string) transcript.Conversation {
	c := transcript.Conversation{SessionID: id}
	for _, l := range lines {
		transcript.ParseLine(&c, []byte(l))
	}
	transcript.FinishParse(&c)
	return c
}

func userLine(entry, prompt, text string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "user", "entrypoint": entry, "promptId": prompt, "timestamp": "2026-11-03T10:00:00Z", "cwd": "/w",
		"message": map[string]any{"role": "user", "content": text},
	})
	return string(b)
}

func headlessModel(convs ...transcript.Conversation) model {
	for i := range convs {
		convs[i].Messages = append(convs[i].Messages, transcript.Message{Role: "user", Text: "word " + convs[i].SessionID, Ts: "2026-11-03T10:00:00Z"})
		convs[i].LastTimestamp = "2026-11-03T10:00:00Z"
	}
	return initialModel(buildItems(convs), "", nil)
}

func ids(m model) []string {
	var out []string
	for _, it := range m.filtered {
		out = append(out, it.conv.SessionID)
	}
	slices.Sort(out)
	return out
}

func TestHeadlessHiddenFromList(t *testing.T) {
	run := parsedSession("run", userLine("sdk-cli", "p1", "grant"))
	kept := parsedSession("kept", userLine("cli", "p1", "hello"))
	m := headlessModel(run, kept)
	m.width, m.height = 160, 30
	if got := ids(m); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("a headless run is hidden: %v", got)
	}
	if v := strip2(m.View()); strings.Contains(v, "headless") {
		t.Errorf("nothing on screen mentions headless runs: %q", v)
	}
	m.textInput.SetValue("word")
	m.updateFilter()
	if got := ids(m); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("search doesn't find it either: %v", got)
	}

	m = headlessModel(run, kept)
	m.marks = &sessionMarks{Pinned: []string{"run"}}
	m.updateFilter()
	if got := ids(m); !slices.Contains(got, "run") {
		t.Errorf("a pinned run shows: %v", got)
	}

	m = headlessModel(run, kept)
	m.selectSession("run")
	if got := ids(m); !slices.Contains(got, "run") || m.filtered[m.cursor].conv.SessionID != "run" {
		t.Errorf("opening it from a link shows and selects it: %v", got)
	}

	showHeadless = true
	defer func() { showHeadless = false }()
	m = headlessModel(run, kept)
	if got := ids(m); !slices.Equal(got, []string{"kept", "run"}) {
		t.Errorf("--all shows everything: %v", got)
	}
}

func TestHeadlessChildHiddenUnderItsParent(t *testing.T) {
	parent := parsedSession("parent", userLine("cli", "p1", "start it"))
	child := parsedSession("child", userLine("sdk-cli", "p1", "do the thing"))
	orphan := parsedSession("orphan", userLine("sdk-cli", "p1", "do another"))
	m := headlessModel(parent, child, orphan)
	m.parents = map[string]string{"child": "parent"}
	m.noParent = map[string]int{"orphan": len(m.items)}
	m.updateFilter()
	if got := ids(m); !slices.Equal(got, []string{"parent"}) {
		t.Errorf("a headless run goes, nested under a shown session or not: %v", got)
	}
}

func TestMCPSkipsHeadless(t *testing.T) {
	convs := []transcript.Conversation{
		parsedSession("aaaa-run", userLine("sdk-cli", "p1", "backtest grant")),
		parsedSession("bbbb-chat", userLine("cli", "p1", "backtest by hand")),
	}
	call := func(req string) string {
		var out bytes.Buffer
		if err := mcp.RunMCP(strings.NewReader(req+"\n"), &out, func() ([]transcript.Conversation, error) { return slices.Clone(convs), nil }); err != nil {
			t.Fatal(err)
		}
		var r map[string]any
		json.Unmarshal(out.Bytes(), &r)
		return toolText(t, r)
	}
	list := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sessions","arguments":{}}}`)
	if strings.Contains(list, "aaaa-run") || !strings.Contains(list, "bbbb-chat") {
		t.Errorf("list_sessions leaves headless runs out: %s", list)
	}
	search := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_sessions","arguments":{"query":"backtest","include_headless":true}}}`)
	if !strings.Contains(search, "aaaa-run") {
		t.Errorf("include_headless brings them back: %s", search)
	}
	read := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_session","arguments":{"session_id":"aaaa"}}}`)
	if !strings.Contains(read, "backtest grant") {
		t.Errorf("read_session reads any session: %s", read)
	}
}

// ^T H no longer shows headless runs; is:headless is the way to see them.
func TestHeadlessShownOnlyByIsHeadless(t *testing.T) {
	run := parsedSession("run", userLine("sdk-cli", "p1", "grant word"))
	kept := parsedSession("kept", userLine("cli", "p1", "hello word"))
	m := headlessModel(run, kept)
	m.width, m.height = 170, 30
	m, _ = chordT(m, "h")
	if got := ids(m); showHeadless || !slices.Equal(got, []string{"kept"}) || m.textInput.Value() != "" {
		t.Errorf("^T H does nothing: %v, search %q", got, m.textInput.Value())
	}
	m.textInput.SetValue("is:headless")
	m.updateFilter()
	if got := ids(m); !slices.Equal(got, []string{"run"}) {
		t.Errorf("is:headless shows the hidden run: %v", got)
	}
	m.textInput.SetValue("")
	m.updateFilter()
	if got := ids(m); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("clearing the search hides it again: %v", got)
	}
}

// A restore state from a ccs with ^T H, ^T T and ^T G loads with those
// ignored: headless runs stay hidden.
func TestOldRestoreStateKeepsHeadlessHidden(t *testing.T) {
	defer func() { showHeadless = false }()
	var s uiState
	if err := json.Unmarshal([]byte(`{"screen":"list","selected":"kept","table":true,"grouped":true,"headless":true}`), &s); err != nil {
		t.Fatal(err)
	}
	m := headlessModel(parsedSession("run", userLine("sdk-cli", "p1", "grant")), parsedSession("kept", userLine("cli", "p1", "hello")))
	m.restore(s)
	if got := ids(m); showHeadless || !slices.Equal(got, []string{"kept"}) || m.filtered[m.cursor].conv.SessionID != "kept" {
		t.Errorf("an old restore state leaves headless runs hidden and selects its session: %v", got)
	}
}

// toolText is a copy of internal/mcp's test helper: the text of a tools/call reply.
func toolText(t *testing.T, r map[string]any) string {
	t.Helper()
	res, _ := r["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content in %v", r)
	}
	return content[0].(map[string]any)["text"].(string)
}

func TestEnterKeepsSelectedHeadlessSession(t *testing.T) {
	run := parsedSession("run", userLine("sdk-cli", "p1", "run me"))
	other := parsedSession("other", userLine("sdk-cli", "p2", "second run"))
	kept := parsedSession("kept", userLine("cli", "p3", "different conversation"))
	m := headlessModel(run, other, kept)
	m.width, m.height = 120, 36
	m.live = map[string]bool{"run": true, "kept": true}
	m.livePIDs = map[string]int{"run": 100, "kept": 101}
	m.chatDrafts = map[string]string{"kept": "unrelated draft"}
	m.textInput.SetValue("is:headless")
	m.updateFilter()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "run" })
	if m.cursor < 0 || len(m.filtered) != 2 {
		t.Fatalf("expected two runs: %v", ids(m))
	}
	m.syncChatDraft()
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.textInput.Value() != "" || !m.chatFocus || m.selectedSession() != "run" || m.chatFor != "run" || m.chatInput.Value() != "x" || m.chatDrafts["kept"] != "unrelated draft" || !slices.Equal(ids(m), []string{"kept", "run"}) {
		t.Fatalf("selected %q, typing for %q, text %q, drafts %v, rows %v", m.selectedSession(), m.chatFor, m.chatInput.Value(), m.chatDrafts, ids(m))
	}
}
