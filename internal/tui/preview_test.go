package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"

	tea "github.com/charmbracelet/bubbletea"
)

func TestPadRight(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		length   int
		expected string
	}{
		{"short string", "hello", 10, "hello     "},
		{"exact length", "hello", 5, "hello"},
		{"needs truncation", "hello world", 8, "hello wo"},
		{"wide chars pad by screen width", "世界", 5, "世界 "},
		{"wide chars cut by screen width", "世界世界世界", 4, "世界"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := padRight(tt.input, tt.length)
			if result != tt.expected {
				t.Errorf("padRight(%q, %d) = %q, want %q", tt.input, tt.length, result, tt.expected)
			}
		})
	}
}

func TestRenderingNeverCorruptsUTF8(t *testing.T) {
	// These would emit invalid UTF-8 (mid-rune byte cuts) under byte-based slicing.
	multibyte := []string{"世界世界世界", "😀😀😀😀", "café résumé naïve", "İstanbul Kelvin K"}
	for _, s := range multibyte {
		for n := 0; n <= len([]rune(s))+2; n++ {
			if got := transcript.Truncate(s, n); !utf8.ValidString(got) {
				t.Errorf("truncate(%q, %d) = %q: invalid UTF-8", s, n, got)
			}
			if got := padRight(s, n); !utf8.ValidString(got) {
				t.Errorf("padRight(%q, %d) = %q: invalid UTF-8", s, n, got)
			}
		}
		for _, q := range []string{"世", "😀", "é", "i", "k"} {
			if got := highlight(s, q); !utf8.ValidString(got) {
				t.Errorf("highlight(%q, %q) = %q: invalid UTF-8", s, q, got)
			}
		}
	}
}

func TestHighlightMatchesMultibyte(t *testing.T) {
	got := highlight("héllo wörld héllo", "héllo")
	if n := strings.Count(got, "\033[43;30m"); n != 2 {
		t.Errorf("expected 2 highlights of multibyte query, got %d in %q", n, got)
	}
	// The visible text must be preserved exactly once ANSI codes are stripped.
	stripped := strings.NewReplacer("\033[43;30m", "", "\033[0m", "", "\033[49;39m", "").Replace(got)
	if stripped != "héllo wörld héllo" {
		t.Errorf("highlight altered visible text: %q", stripped)
	}
}

func TestHighlight(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		query    string
		contains string
	}{
		{"empty query", "hello world", "", "hello world"},
		{"matching query", "hello world", "world", "world"},
		{"case insensitive", "Hello World", "world", "World"},
		{"no match", "hello world", "foo", "hello world"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := highlight(tt.text, tt.query)
			if !strings.Contains(result, tt.contains) {
				t.Errorf("highlight(%q, %q) = %q, want to contain %q", tt.text, tt.query, result, tt.contains)
			}
		})
	}
}

func TestPreviewLinesCachedUntilSelectionOrQueryChanges(t *testing.T) {
	items := []listItem{
		{conv: transcript.Conversation{SessionID: "s1", Messages: []transcript.Message{{Role: "user", Text: "alpha"}}}},
		{conv: transcript.Conversation{SessionID: "s2", Messages: []transcript.Message{{Role: "user", Text: "beta"}}}},
	}
	m := initialModel(items, "", nil)

	_ = m.previewLines() // build + cache for s1
	// Poison the cache; a cached call must return it without rebuilding.
	m.preview.lines = []string{"CACHED"}
	if got := m.previewLines(); len(got) != 1 || got[0] != "CACHED" {
		t.Errorf("expected cached value, got %v", got)
	}

	// Changing the query invalidates the cache → rebuild (not the poison).
	m.textInput.SetValue("alpha")
	if got := m.previewLines(); len(got) == 1 && got[0] == "CACHED" {
		t.Error("changing query should rebuild the preview, not return stale cache")
	}

	// Moving the cursor to a different conversation also rebuilds.
	m.textInput.SetValue("")
	_ = m.previewLines()
	m.preview.lines = []string{"CACHED"}
	m.cursor = 1
	if got := m.previewLines(); len(got) == 1 && got[0] == "CACHED" {
		t.Error("moving the cursor should rebuild the preview")
	}
}

func TestHitCountCachedPerQuery(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s1", Messages: []transcript.Message{
		{Role: "user", Text: "alpha beta"},
		{Role: "assistant", Text: "beta gamma"},
	}}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "beta", nil)

	if got := m.hitCount(item); got != 2 {
		t.Fatalf("hitCount = %d, want 2", got)
	}
	// Poison the cache; a cached call must return it (no rescan).
	m.hits.byID["s1"] = 99
	if got := m.hitCount(item); got != 99 {
		t.Errorf("expected cached value 99, got %d", got)
	}
	// Changing the query invalidates the cache → recompute.
	m.textInput.SetValue("gamma")
	if got := m.hitCount(item); got != 1 {
		t.Errorf("query change should recompute hits: got %d, want 1", got)
	}
}

func TestRenderPreview(t *testing.T) {
	conv := transcript.Conversation{
		SessionID: "test-123",
		Cwd:       "/test/project",
		Messages: []transcript.Message{
			{Role: "user", Text: "first message", Ts: "2024-01-15T10:00:00Z"},
			{Role: "assistant", Text: "response", Ts: "2024-01-15T10:01:00Z"},
			{Role: "user", Text: "second message with query term", Ts: "2024-01-15T10:02:00Z"},
		},
	}

	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "query", nil)

	preview := m.renderPreview(item, 20)

	// Check preview contains key elements
	if !strings.Contains(preview, "Project:") {
		t.Error("preview should contain 'Project:' header")
	}
	if !strings.Contains(preview, "Session:") {
		t.Error("preview should contain 'Session:' header")
	}
	if !strings.Contains(preview, "/test/project") {
		t.Error("preview should contain project path")
	}
	if !strings.Contains(preview, "test-123") {
		t.Error("preview should contain session ID")
	}
}

func TestRenderPreviewLongMultibyteMessageStaysValidUTF8(t *testing.T) {
	// A message longer than the 500-char preview cap, all multibyte: byte
	// slicing would cut mid-rune at byte 500 and emit invalid UTF-8.
	conv := transcript.Conversation{
		SessionID: "s1",
		Cwd:       "/p",
		Messages:  []transcript.Message{{Role: "user", Text: strings.Repeat("世", 800), Ts: "2024-01-15T10:00:00Z"}},
	}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "", nil)

	if got := m.renderPreview(item, 40); !utf8.ValidString(got) {
		t.Error("preview of a long multibyte message produced invalid UTF-8")
	}
}
func TestPreviewScrollClampedToContent(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s1", Messages: []transcript.Message{
		{Role: "user", Text: "only message", Ts: "2024-01-15T10:00:00Z"},
	}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)

	maxScroll := m.maxPreviewScroll()

	// Hammer pgup (back through history) far past the start; previewScroll
	// must never exceed max.
	for i := 0; i < 100; i++ {
		result, _ := m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
		m = result.(model)
		if m.previewScroll > maxScroll {
			t.Fatalf("previewScroll %d exceeded max %d after pgup", m.previewScroll, maxScroll)
		}
	}
	if m.previewScroll != maxScroll {
		t.Errorf("previewScroll should settle at max %d, got %d", maxScroll, m.previewScroll)
	}

	// A single pgdown from the oldest end must visibly move (no dead zone).
	result, _ := m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	m = result.(model)
	if maxScroll > 0 && m.previewScroll >= maxScroll {
		t.Errorf("pgdown should move forward from max; stuck at %d", m.previewScroll)
	}
}

func TestApplyLiveKeepsUnrelatedCaches(t *testing.T) {
	sel := transcript.Conversation{SessionID: "sel", Size: 1, LastTimestamp: "2026-09-25T09:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "selected"}}}
	other := transcript.Conversation{SessionID: "other", Size: 1, LastTimestamp: "2026-09-25T08:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "other"}}}
	m := initialModel(buildItems([]transcript.Conversation{sel, other}), "", nil)
	lines := m.previewLines()
	grown := other
	grown.Size = 2
	grown.Messages = append(slices.Clone(other.Messages), transcript.Message{Role: "assistant", Text: "more"})
	m.applyLive([]transcript.Conversation{grown})
	if m.filtered[m.cursor].conv.SessionID != "sel" {
		t.Fatal("cursor moved")
	}
	if got := m.previewLines(); &got[0] != &lines[0] {
		t.Error("selected preview should not be rebuilt when another session changed")
	}
}

func TestPreviewShowsWholeConversationWithoutSearch(t *testing.T) {
	var conv transcript.Conversation
	for i := 0; i < 300; i++ {
		conv.Messages = append(conv.Messages, transcript.Message{Role: "user", Text: fmt.Sprint("msg-", i)})
	}
	all := strings.Join(buildPreviewLines(conv, "", 0), "\n")
	if strings.Contains(all, "messages ...") || !strings.Contains(all, "msg-150") {
		t.Error("without a search every message should be scrollable")
	}
	found := strings.Join(buildPreviewLines(conv, "msg-150", 0), "\n")
	if !strings.Contains(found, "messages ...") || strings.Contains(found, "msg-100\n") {
		t.Error("with a search the preview should collapse to matches in context")
	}
}

func BenchmarkFullPreview7500(b *testing.B) {
	var conv transcript.Conversation
	for i := 0; i < 7500; i++ {
		conv.Messages = append(conv.Messages, transcript.Message{Role: "assistant", Text: strings.Repeat("some reply text ", 30), Ts: "2026-09-29T10:00:00Z"})
	}
	for i := 0; i < b.N; i++ {
		buildPreviewLines(conv, "", 0)
	}
}

func TestPreviewOpensAtNewestAndScrollsBackToFirst(t *testing.T) {
	var conv transcript.Conversation
	conv.SessionID, conv.Cwd = "s", "/p"
	for i := 0; i < 60; i++ {
		conv.Messages = append(conv.Messages, transcript.Message{Role: "user", Text: fmt.Sprint("line-", i)})
	}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.width, m.height = 120, 40
	strip := regexp.MustCompile("\033\\[[0-9;]*m")
	screen := func() []string { return strings.Split(strip.ReplaceAllString(m.View(), ""), "\n") }

	// Opens with the newest message at the bottom.
	lines := screen()
	if len(lines) != m.height || !strings.Contains(strings.Join(lines[len(lines)-2:], "\n"), "line-59") {
		t.Fatalf("should open at the newest message; last rows:\n%s", strings.Join(lines[len(lines)-3:], "\n"))
	}
	// Scrolling back stops with the first message just under the header.
	_, _, previewTop := m.listLayout()
	for i := 0; i < 100; i++ {
		m = m.handleMouse(tea.MouseMsg{X: m.width - 10, Y: previewTop + 1, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	}
	if m.previewScroll != m.maxPreviewScroll() {
		t.Errorf("scroll %d should stop at the max %d", m.previewScroll, m.maxPreviewScroll())
	}
	if !regexp.MustCompile(`line-0\b`).MatchString(strings.Join(screen(), "\n")) {
		t.Error("scrolled all the way back, the first message should be visible")
	}
}

func TestPreviewReadable(t *testing.T) {
	long := strings.Repeat("word ", 60)
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: "user", Text: "<task-notification>\n<task-id>x</task-id>\n<summary>Monitor event: CI on #336</summary>\n<event>check build: fail</event>\n</task-notification>"},
		{Role: "assistant", Text: "## Result\nThe **build** failed in `docker build`.\n- " + long + "\n```\ncode line\n```\n" + strings.Repeat("x", 600)},
	}}
	lines := buildPreviewLines(conv, "", 80)
	plain := strip2(strings.Join(lines, "\n"))
	for i, l := range strings.Split(plain, "\n") {
		if w := utf8.RuneCountInString(l); w > 80 {
			t.Errorf("line %d is %d wide, over 80: %q", i, w, l)
		}
	}
	if !strings.Contains(plain, "▸ task-notification · Monitor event: CI on #336") || strings.Contains(plain, "<task-id>") {
		t.Errorf("harness message should collapse to one summary line:\n%s", plain)
	}
	if strings.Contains(plain, "**") || strings.Contains(plain, "`") || strings.Contains(plain, "## ") {
		t.Errorf("markdown markers should be rendered, not shown:\n%s", plain)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "\033[1mbuild\033[22m") || !strings.Contains(joined, "\033[38;5;153mdocker build\033[39m") {
		t.Error("bold and inline code should be styled")
	}
	// A wrapped bullet's continuation lines line up with its text.
	var bullet []string
	for _, l := range strings.Split(plain, "\n") {
		if strings.HasPrefix(l, "  - word") || (len(bullet) > 0 && strings.HasPrefix(l, "    word")) {
			bullet = append(bullet, l)
		}
	}
	if len(bullet) < 2 {
		t.Errorf("long bullet should wrap with a hanging indent:\n%s", plain)
	}
	// No more 500-character cut.
	if strings.Contains(plain, "(truncated)") || strings.Count(plain, "x") < 600 {
		t.Error("messages should be shown in full")
	}
}

func BenchmarkReadablePreview7500(b *testing.B) {
	var conv transcript.Conversation
	for i := 0; i < 7500; i++ {
		conv.Messages = append(conv.Messages, transcript.Message{Role: "assistant", Text: "Some **bold** reply with `code` and a long line " + strings.Repeat("of words ", 30), Ts: "2026-09-29T10:00:00Z"})
	}
	for i := 0; i < b.N; i++ {
		buildPreviewLines(conv, "", 160)
	}
}

func TestLongCodeBlocksCollapse(t *testing.T) {
	diff := "```diff\n" + strings.Repeat("+ added line\n", 40) + "- needle removed\n```"
	conv := transcript.Conversation{Messages: []transcript.Message{{Role: "assistant", Text: "Here's the change:\n" + diff + "\nShort one:\n```go\nx := 1\n```"}}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 100), "\n"))
	if !strings.Contains(plain, "▸ diff · 41 lines") || strings.Contains(plain, "+ added line") {
		t.Errorf("a long diff should collapse to one line:\n%s", plain)
	}
	if !strings.Contains(plain, "x := 1") {
		t.Error("short code blocks stay inline")
	}
	// A search that matches inside keeps it expanded.
	found := strip2(strings.Join(buildPreviewLines(conv, "needle", 100), "\n"))
	if !strings.Contains(found, "needle removed") {
		t.Error("a block containing the search match should stay expanded")
	}
}

func TestLinksAndCollapsedIndent(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: "user", Text: "<task-notification><summary>CI done</summary></task-notification>", Ts: "2026-09-29T10:00:00Z"},
		{Role: "assistant", Text: "See [slack-bot#336](https://github.com/acme/slack-bot/pull/336) and [https://x.io/a](https://x.io/a)."},
	}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 120), "\n"))
	if !regexp.MustCompile(`(?m)^  ▸ task-notification · CI done$`).MatchString(plain) {
		t.Errorf("collapsed line should keep its indent:\n%s", plain)
	}
	if !strings.Contains(plain, "slack-bot#336 (github.com/acme/slack-bot/pull/336)") || strings.Contains(plain, "](") {
		t.Errorf("links should render as text plus a short address:\n%s", plain)
	}
	if !strings.Contains(plain, "and https://x.io/a.") || strings.Count(plain, "x.io/a") != 1 {
		t.Errorf("a link whose text is its URL shows once, in full:\n%s", plain)
	}
}

func TestPreviewDrawnAsClaudeCode(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: "user", Text: "merge it", Ts: "2026-09-29T10:00:00Z"},
		{Role: "assistant", Text: "Merged.", Ts: "2026-09-29T10:01:00Z"},
		{Role: "assistant", Text: "The reply didn't post.", Ts: "2026-09-29T10:02:00Z"},
	}}
	lines := buildPreviewLines(conv, "", 40)
	plain := strip2(strings.Join(lines, "\n"))
	when := transcript.FormatTimestamp("2026-09-29T10:00:00Z")
	if strings.Contains(plain, "Claude\n") || strings.Contains(plain, "User\n") || strings.Contains(plain, when[:10]) || strings.Contains(plain, when[11:]) {
		t.Errorf("no speaker headers, and no date or time among the messages:\n%s", plain)
	}
	for _, want := range []string{"\n● Merged.\n", "\n● The reply didn't post.\n", "❯ merge it"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q:\n%s", want, plain)
		}
	}
	// The user's row is painted the full width, background to the last cell.
	row := lines[slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "merge it") })]
	if !strings.HasPrefix(row, userBg) || ansi.StringWidth(row) != 40 {
		t.Errorf("user row should be painted 40 wide, got %d: %q", ansi.StringWidth(row), row)
	}
	// A search match is marked in place of its bullet, and stays findable.
	found := buildPreviewLines(conv, "reply", 40)
	if !strings.Contains(strip2(strings.Join(found, "\n")), "▶ The reply didn't post.") || len(hitLinesIn(found)) != 1 {
		t.Errorf("a match should be marked:\n%s", strip2(strings.Join(found, "\n")))
	}
	// A match in the user's row: findable, and the background survives the highlight.
	found = buildPreviewLines(conv, "merge it", 40)
	if len(hitLinesIn(found)) != 1 {
		t.Errorf("a user match should be a hit: %q", found)
	}
	if !strings.Contains(strings.Join(found, "\n"), "\033[49;39m"+userBg) {
		t.Errorf("the highlight should hand back to the row's background: %q", found)
	}
}

func TestUserRowWrapsWithBackground(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{{Role: "user", Text: strings.Repeat("word ", 30) + "\n\nsecond **bold** paragraph"}}}
	lines := buildPreviewLines(conv, "", 40)
	lines = lines[:len(lines)-1] // the blank after it
	if len(lines) < 4 {
		t.Fatalf("should wrap: %q", lines)
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, userBg) || ansi.StringWidth(l) != 40 {
			t.Errorf("line %d should be painted full width (%d): %q", i, ansi.StringWidth(l), l)
		}
	}
	if !strings.HasPrefix(strip2(lines[1]), "  word") {
		t.Errorf("wrapped text should hang under the first line's: %q", strip2(lines[1]))
	}
}

func TestToolCallsInPreview(t *testing.T) {
	conv := &transcript.Conversation{}
	line := func(content string) {
		transcript.ParseLine(conv, []byte(`{"type":"assistant","timestamp":"2026-09-29T10:00:00Z","message":{"content":`+content+`}}`))
	}
	line(`[{"type":"text","text":"Checking."}]`)
	line(`[{"type":"tool_use","id":"1","name":"Bash","input":{"command":"cd /x && ls\n  indented **stars**\n\tcat y","description":"list"}}]`)
	line(`[{"type":"tool_use","id":"2","name":"Write","input":{"file_path":"/a/b.go","content":"secret body"}}]`)
	line(`[{"type":"tool_use","id":"3","name":"mcp__ccs__list_prs","input":{}}]`)
	line(`[{"type":"tool_use","id":"4","name":"SendMessage","input":{"to":"uds:/tmp/9.sock","message":"hi there"}}]`)
	if len(conv.Messages) != 2 { // the text and the SendMessage: tool calls are never messages
		t.Fatalf("tool calls must stay out of Messages: %+v", conv.Messages)
	}
	plain := strip2(strings.Join(buildPreviewLines(*conv, "", 60), "\n"))
	for _, want := range []string{
		"● Checking.\n\n    ● Bash(cd /x && ls\n        indented **stars**\n          cat y)\n\n",
		"● Write(/a/b.go)\n",
		"● ccs - list_prs (MCP)\n",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "secret body") || strings.Count(plain, "hi there") != 1 {
		t.Errorf("a file's content isn't shown, and a SendMessage only as its message:\n%s", plain)
	}
	// A long command wraps inside the width; a search shows matches and context only.
	conv.Tools = append(conv.Tools, transcript.ToolUse{At: 2, Name: "Bash", Arg: strings.Repeat("longword ", 30), Ts: "2026-09-29T10:00:00Z"})
	for i, l := range strings.Split(strip2(strings.Join(buildPreviewLines(*conv, "", 60), "\n")), "\n") {
		if w := ansi.StringWidth(l); w > 60 {
			t.Errorf("line %d is %d wide: %q", i, w, l)
		}
	}
	if found := strip2(strings.Join(buildPreviewLines(*conv, "checking", 60), "\n")); strings.Contains(found, "Bash(") {
		t.Errorf("tool calls aren't search context:\n%s", found)
	}
	// One arriving redraws the cached preview.
	c := &previewCache{}
	before := len(cachedPreview(c, *conv, "", 60))
	transcript.NoteTool(conv, "Read", "/z", "2026-09-29T10:00:00Z")
	if len(cachedPreview(c, *conv, "", 60)) == before {
		t.Error("a new tool call should redraw the preview")
	}
}

func TestToolArgControlCodesCleaned(t *testing.T) {
	lines := renderTool(transcript.ToolUse{Name: "Bash", Arg: "echo \x1b[31mred\x1b[0m\rdone"}, 60)
	if strings.Contains(strings.Join(lines, ""), "\x1b[31m") || strings.Contains(strings.Join(lines, ""), "\r") {
		t.Errorf("a transcript's control codes must not reach the terminal: %q", lines)
	}
}

func TestMarkupStaysVisibleInPreview(t *testing.T) {
	const code = `<input name="search">`
	conv := transcript.Conversation{Kind: transcript.KindCodex, Messages: []transcript.Message{{Role: "user", Text: code}}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 80), "\n"))
	if !strings.Contains(plain, code) {
		t.Fatalf("missing markup: %s", plain)
	}
}

func TestHarnessNotesStack(t *testing.T) {
	note := "<task-notification>\n<summary>Monitor event: CI</summary>\n</task-notification>"
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: "assistant", Text: "watching", Ts: "2026-09-11T17:02:00Z"},
		{Role: "user", Text: note, Ts: "2026-09-11T17:03:00Z"},
		{Role: "user", Text: note, Ts: "2026-09-11T17:03:30Z"},
		{Role: "assistant", Text: "done", Ts: "2026-09-11T17:04:00Z"},
	}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 100), "\n"))
	if want := "  ▸ task-notification · Monitor event: CI\n  ▸ task-notification"; !strings.Contains(plain, want) {
		t.Errorf("notes should stack without a blank line:\n%s", plain)
	}
}

func TestHeaderCollapses(t *testing.T) {
	conv := transcript.Conversation{SessionID: "abc", Title: "fix login", Cwd: "/code/api", ActiveModel: "claude-opus-5-5", ContextTokens: 350000, Model1M: true, PeakContext: 350000, Size: 2048,
		Messages: []transcript.Message{{Role: "assistant", Text: "hello", Ts: "2026-09-11T10:00:00Z"}}}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "", nil)
	m.width, m.height = 140, 30
	m.headerCollapsed = false
	open := m.previewHeader(conv, "")

	// ^X F hides the details, leaving the summary line, and more rows for messages.
	rows := m.previewMessageRows(conv)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	if !m.headerCollapsed {
		t.Fatal("^X F should hide the details")
	}
	if loadSettings().HeaderOpen {
		t.Error("the choice should be saved")
	}
	head := m.previewHeader(conv, "")
	if len(head) != 2 || len(open) <= 2 || m.previewMessageRows(conv) <= rows {
		t.Errorf("should be one line and a blank row, got %d of %d", len(head), len(open))
	}
	s := strip2(head[0])
	for _, want := range []string{"fix login", "api", "35% ctx", "^X F details"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary should say %q: %q", want, s)
		}
	}
	if strings.Contains(strip2(m.renderPreview(item, 20)), "Session:") {
		t.Error("the details shouldn't show when hidden")
	}

	// A click anywhere on the summary line shows them, and again hides them;
	// clicks on the detail rows or the messages do neither.
	_, _, top := m.listLayout()
	click := func(x, y int) {
		m = m.handleMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		m = m.handleMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	}
	paneX := m.width - m.paneWidth()
	click(paneX, top) // the glyph
	if m.headerCollapsed {
		t.Error("a click on the glyph should show the details")
	}
	click(m.width-5, top+1)
	if m.headerCollapsed {
		t.Error("a click on a detail row shouldn't hide them")
	}
	click(paneX+10, top) // the middle of the line
	if !m.headerCollapsed {
		t.Error("a click on the summary line should hide them")
	}
	click(m.width-5, top+3)
	if !m.headerCollapsed {
		t.Error("a click below the header shouldn't toggle it")
	}
	if !slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^X F" }) {
		t.Error("^X F should be in the help popup")
	}
}

// headerTime is the top message's time at the end of the summary line.
var headerTime = regexp.MustCompile(` +\w{3} \d+ \w{3}( \d{4})? \d\d:\d\d$`)

// The summary line is the header's first line in both states: the same text
// in the same columns, only its glyph and hint saying which state it's in.
func TestHeaderFirstLineStaysPut(t *testing.T) {
	var msgs []transcript.Message
	for i := range 30 {
		msgs = append(msgs, transcript.Message{Role: "assistant", Text: fmt.Sprintf("reply %d", i), Ts: fmt.Sprintf("2026-09-11T10:%02d:00Z", i)})
	}
	conv := transcript.Conversation{SessionID: "abc", Title: "fix login", Cwd: "/code/api", ActiveModel: "claude-opus-5-5", ContextTokens: 90000, Size: 2048, Messages: msgs}
	item := listItem{conv: conv}
	for _, width := range []int{200, 120, 80, 60} {
		m := initialModel([]listItem{item}, "", nil)
		m.width, m.height = width, 40
		m.headerCollapsed = true
		folded := strings.Split(m.renderPreview(item, 30), "\n")
		m.headerCollapsed = false
		opened := strings.Split(m.renderPreview(item, 30), "\n")
		f, o := strip2(folded[0]), strip2(opened[0])
		if !strings.HasPrefix(f, "▸ ") || !strings.HasPrefix(o, "▾ ") {
			t.Errorf("width %d: the glyph should start the line: %q / %q", width, f, o)
		}
		if fh, oh := strings.Contains(f, "  ^X F details"), strings.Contains(o, "  ^X F hide details"); fh != oh || width == 200 && !fh {
			t.Errorf("width %d: the hint should say what ^X F does, in both states or neither: %q / %q", width, f, o)
		}
		// The facts end where the hint, or the top message's time, starts: one
		// space before the time when a date from another year leaves no more.
		fb, _, _ := strings.Cut(headerTime.ReplaceAllString(strings.TrimPrefix(f, "▸ "), ""), "  ")
		ob, _, _ := strings.Cut(headerTime.ReplaceAllString(strings.TrimPrefix(o, "▾ "), ""), "  ")
		if fb != ob {
			t.Errorf("width %d: the summary should read the same in both states:\n%q\n%q", width, fb, ob)
		}
		for _, l := range []string{folded[0], opened[0]} {
			if w := ansi.StringWidth(l); w > m.paneWidth()-1 {
				t.Errorf("width %d: the line is %d wide in a pane of %d: %q", width, w, m.paneWidth(), strip2(l))
			}
		}
		// Each ends with its own top message's time (more header rows can
		// mean a different one at the top), at the pane's edge; under 40
		// columns there's no room for it.
		for _, s := range []struct {
			collapsed bool
			lines     []string
		}{{true, folded}, {false, opened}} {
			if m.paneWidth() < 41 {
				break
			}
			m.headerCollapsed = s.collapsed
			n := len(m.previewHeader(conv, ""))
			// The first message row at or below the header ("● reply 16 │");
			// a spacer row on top belongs to the message above it.
			var whens []string
			for j := n; j < len(s.lines); j++ {
				if f := strings.Fields(strip2(s.lines[j])); len(f) > 2 && f[1] == "reply" {
					i, _ := strconv.Atoi(f[2])
					whens = append(whens, humanWhen(transcript.FormatTimestamp(msgs[i].Ts), "Mon 2 Jan 15:04"))
					if j > n && i > 0 {
						whens = append(whens, humanWhen(transcript.FormatTimestamp(msgs[i-1].Ts), "Mon 2 Jan 15:04"))
					}
					break
				}
			}
			first := strip2(s.lines[0])
			if len(whens) == 0 || !slices.ContainsFunc(whens, func(w string) bool { return strings.HasSuffix(first, " "+w) }) || ansi.StringWidth(s.lines[0]) != m.paneWidth()-1 {
				t.Errorf("width %d: the top message's time %v should end the line at the pane's edge: %q", width, whens, first)
			}
		}
		m.headerCollapsed = false
		// The details go beneath it, indented under its text, and repeat
		// neither the name nor the size when the summary has them.
		details := strip2(strings.Join(opened[1:len(m.previewHeader(conv, ""))], "\n"))
		for _, want := range []string{"  Project: /code/api", "  Session: abc", "  Account: claude · unknown", "  Model:"} {
			if !strings.Contains(details, want) {
				t.Errorf("width %d: details should have %q:\n%s", width, want, details)
			}
		}
		if strings.Contains(details, "Name:") || strings.Contains(details, "Size:") == strings.Contains(o, "30 msgs") {
			t.Errorf("width %d: the name is whole above, and the size is there or here, not both: %q\n%s", width, o, details)
		}
	}
}

func TestHeaderSummaryFitsAndCounts(t *testing.T) {
	conv := transcript.Conversation{SessionID: "abc", Cwd: "/code/" + strings.Repeat("long", 40), Size: 1, LastError: "529 overloaded",
		Messages: []transcript.Message{{Role: "assistant", Text: "x"}}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 60, 20
	m.headerCollapsed = true
	s := m.headerSummary(conv, "", "Wed 28 Oct 21:51")
	if w := ansi.StringWidth(s); w > m.paneWidth()-1 {
		t.Errorf("summary is %d wide in a pane of %d", w, m.paneWidth())
	}
	if plain := strip2(s); !strings.HasPrefix(plain, "▸ ") || strings.Contains(plain, "^X F") || strings.Contains(plain, "21:51") || !strings.Contains(plain, "…") {
		t.Errorf("a narrow pane drops the hint and the time and cuts the facts, never the glyph: %q", plain)
	}
	m.width = 200
	if !strings.Contains(strip2(m.headerSummary(conv, "", "")), "! 529 overloaded") {
		t.Errorf("an API error should show: %q", strip2(m.headerSummary(conv, "", "")))
	}
}

func TestHeaderSaysWhenTheTopMessageHappened(t *testing.T) {
	var msgs []transcript.Message
	for i := range 20 {
		msgs = append(msgs, transcript.Message{Role: "assistant", Text: fmt.Sprintf("reply %d", i), Ts: fmt.Sprintf("2026-09-11T10:%02d:00Z", i)})
	}
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: msgs}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "", nil)
	m.width, m.height = 100, 40
	m.headerCollapsed = true
	check := func() {
		t.Helper()
		lines := strings.Split(m.renderPreview(item, 12), "\n")
		n := len(m.previewHeader(conv, ""))
		// The window can start on the blank row between two messages, which
		// belongs to the message above it: its time is the one shown.
		above := 0
		for n < len(lines) && !strings.HasPrefix(strings.TrimSpace(strip2(lines[n])), "● reply") {
			n, above = n+1, 1
		}
		if n == len(lines) {
			t.Fatalf("no message in view:\n%s", strings.Join(lines, "\n"))
		}
		i, _ := strconv.Atoi(strings.Fields(strip2(lines[n]))[2]) // "● reply 16 │"
		i -= above
		want := humanWhen(transcript.FormatTimestamp(msgs[i].Ts), "Mon 2 Jan 15:04")
		if !strings.HasSuffix(strip2(lines[0]), " "+want) {
			t.Errorf("the top message's date and time should end the first line, want %q: %q", want, strip2(lines[0]))
		}
		if w := ansi.StringWidth(lines[0]); w != m.paneWidth()-1 {
			t.Errorf("the first line should reach the pane's edge, %d of %d: %q", w, m.paneWidth()-1, strip2(lines[0]))
		}
	}
	check() // at the newest
	m.previewScroll = 8
	check() // it follows the scroll
	m.headerCollapsed = false
	check() // and the shown details don't change it
}

func TestSummaryKeepsItsFactsBesideTheTime(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s", Title: strings.Repeat("a long topic ", 8), Cwd: "/code/api", ActiveModel: "claude-opus-5-5", ContextTokens: 90000, Size: 2048,
		Messages: []transcript.Message{{Role: "assistant", Text: "x", Ts: "2026-09-11T10:00:00Z"}}}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "", nil)
	m.width, m.height, m.headerCollapsed = 100, 30, true
	first := strip2(strings.Split(m.renderPreview(item, 20), "\n")[0])
	if strings.Contains(first, "^X F") {
		t.Errorf("the hint gives way before the facts: %q", first)
	}
	for _, want := range []string{"a long", "9% ctx", humanWhen(transcript.FormatTimestamp(conv.Messages[0].Ts), "Mon 2 Jan 15:04")} {
		if !strings.Contains(first, want) {
			t.Errorf("a %d-wide pane should keep %q: %q", m.paneWidth(), want, first)
		}
	}
}

func TestHumanWhen(t *testing.T) {
	this := time.Now().Year()
	if got, want := humanWhen(fmt.Sprintf("%d-10-28 21:51", this), "Jan 2 15:04"), "Oct 28 21:51"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := humanWhen("2020-10-28 21:51", "Mon 2 Jan 15:04"); got != "Wed 28 Oct 2020 21:51" {
		t.Errorf("another year says so: %q", got)
	}
	if got := humanWhen("2020-10-28", "Mon 2 Jan"); got != "Wed 28 Oct 2020" {
		t.Errorf("a date alone: %q", got)
	}
	if got := humanWhen("2020-10-28", "2 January"); got != "28 October 2020" {
		t.Errorf("a month in full, in another year: %q", got)
	}
	if got := humanWhen("not a date", "Mon 2 Jan"); got != "not a date" {
		t.Errorf("anything else is left as it is: %q", got)
	}
}

func TestTurnEndsAndNewDays(t *testing.T) {
	conv := &transcript.Conversation{}
	transcript.ParseLine(conv, []byte(`{"type":"user","timestamp":"2026-09-29T10:00:00Z","message":{"content":"go"}}`))
	transcript.ParseLine(conv, []byte(`{"type":"assistant","timestamp":"2026-09-29T10:01:00Z","message":{"content":[{"type":"text","text":"Done."}]}}`))
	transcript.ParseLine(conv, []byte(`{"type":"system","subtype":"turn_duration","durationMs":413185,"timestamp":"2026-09-29T10:07:00Z"}`))
	transcript.ParseLine(conv, []byte(`{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-09-29T10:07:01Z"}`))
	transcript.ParseLine(conv, []byte(`{"type":"system","subtype":"turn_duration","durationMs":0,"timestamp":"2026-09-29T10:07:02Z"}`))
	transcript.ParseLine(conv, []byte(`{"type":"user","timestamp":"2026-10-02T10:00:00Z","message":{"content":"again"}}`))
	if len(conv.Messages) != 3 {
		t.Fatalf("turn ends aren't messages: %+v", conv.Messages)
	}
	plain := strip2(strings.Join(buildPreviewLines(*conv, "", 60), "\n"))
	clock := transcript.FormatTimestamp("2026-09-29T10:07:00Z")[11:]
	if want := "● Done.\n\n  ✻ 6m 53s · " + clock + "\n\n"; !strings.Contains(plain, want) {
		t.Errorf("missing %q:\n%s", want, plain)
	}
	if strings.Count(plain, "✻") != 1 {
		t.Errorf("only recorded, non-zero durations make a line:\n%s", plain)
	}
	if day := humanWhen(transcript.FormatTimestamp("2026-10-02T10:00:00Z")[:10], "Mon 2 Jan"); !strings.Contains(plain, "  "+day+"\n\n") {
		t.Errorf("a new day gets a row saying so (%q):\n%s", day, plain)
	}
	if first := humanWhen(transcript.FormatTimestamp("2026-09-29T10:00:00Z")[:10], "Mon 2 Jan"); strings.Contains(plain, first) {
		t.Errorf("the first day is the header's to say:\n%s", plain)
	}
	if found := strip2(strings.Join(buildPreviewLines(*conv, "done", 60), "\n")); strings.Contains(found, "✻") {
		t.Errorf("a search shows matches and context, not turn ends:\n%s", found)
	}
}

func TestTurnEndFormats(t *testing.T) {
	for took, want := range map[time.Duration]string{400 * time.Millisecond: "1s", 42 * time.Second: "42s", 65 * time.Second: "1m 5s", 3900 * time.Second: "1h 5m"} {
		if got := strip2(turnEnd(transcript.Conversation{}, transcript.ToolUse{Took: took})); got != "  ✻ "+want {
			t.Errorf("%v: got %q", took, got)
		}
	}
}

func TestMarkdownTable(t *testing.T) {
	text := "Results:\n| PR | State | Note |\n|---|:---:|---|\n| #70 | **merged** | changelog popup |\n| #71 | open | " + strings.Repeat("long ", 30) + "|\nafter"
	plain := strip2(strings.Join(renderBody(text, "", 60), "\n"))
	for _, want := range []string{"PR  │ State  │ Note", "────┼────────┼", "#70 │ merged │ changelog popup", "│        │ long", "after"} {
		if !strings.Contains(plain, want) {
			t.Errorf("table should render as aligned columns, missing %q:\n%s", want, plain)
		}
	}
	for i, l := range strings.Split(plain, "\n") {
		if w := ansi.StringWidth(l); w > 60 {
			t.Errorf("line %d is %d wide, over 60: %q", i, w, l)
		}
	}
	if strings.Contains(plain, "|---") || strings.Contains(plain, "**") {
		t.Errorf("markdown table syntax should not show:\n%s", plain)
	}
}

func TestLinksClickable(t *testing.T) {
	text := "See [the PR](https://github.com/a/b/pull/7) and https://example.com/x?y=1. Also a long [link text that wraps across lines](https://e.io/z)."
	joined := strings.Join(renderBody(text, "", 0), "\n")
	lines := renderBody(text, "", 30)
	for _, want := range []string{
		"\033]8;;https://github.com/a/b/pull/7\033\\the\033]8;;\033\\",
		"\033]8;;https://example.com/x?y=1\033\\https://example.com/x?y=1\033]8;;\033\\\033[24;39m.",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing clickable link %q in:\n%q", want, joined)
		}
	}
	for i, l := range lines {
		if strings.Count(l, "\033]8;;https") != strings.Count(l, "\033]8;;\033\\") {
			t.Errorf("line %d leaves a link open: %q", i, l)
		}
	}
	if plain := strip2(joined); !strings.Contains(plain, "the PR (github.com/a/b/pull/7)") {
		t.Errorf("links should still read as text plus a short address:\n%s", plain)
	}
}

func TestTeammateMessagesReadable(t *testing.T) {
	report := `{"type":"idle_notification","from":"sonnet-alerts-c","timestamp":"2026-09-30T09:33:22.836Z","result":"I only got part of this batch done.\n\n**Decision for you**: merge 189.","idleReason":"available"}`
	ping := `{"type":"idle_notification","from":"opus-x","timestamp":"2026-09-30T09:34:00Z","idleReason":"available"}`
	text := "Another Claude session sent a message:\n<teammate-message teammate_id=\"sonnet-alerts-c\" color=\"red\">\n" + report + "\n</teammate-message>\n\n" +
		"<teammate-message teammate_id=\"opus-x\" color=\"blue\">\n" + ping + "\n</teammate-message>\n\n" +
		"<teammate-message teammate_id=\"team-lead\" summary=\"Round 2\">\nPlease attack the revised proposal.\n</teammate-message>"
	conv := transcript.Conversation{Messages: []transcript.Message{{Role: "user", Text: text, Ts: "2026-09-30T09:34:00Z"}}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 100), "\n"))
	for _, want := range []string{
		"From sonnet-alerts-c · idle notification",
		"I only got part of this batch done.",
		"Decision for you: merge 189.",
		"▸ opus-x · idle notification · available",
		"From team-lead · Round 2",
		"Please attack the revised proposal.",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in:\n%s", want, plain)
		}
	}
	for _, bad := range []string{"<teammate-message", `{"type"`, `\n`, "Another Claude session"} {
		if strings.Contains(plain, bad) {
			t.Errorf("raw %q should not show:\n%s", bad, plain)
		}
	}
}

func TestWrappedLinkStaysContainedAndClickable(t *testing.T) {
	text := "The PR is still waiting for review: https://github.com/acme/infra/pull/4369"
	lines := renderBody(text, "", 50)
	if len(lines) < 2 {
		t.Fatalf("expected a wrap: %q", lines)
	}
	for i, l := range lines {
		if strings.Count(l, "\033]8;;https") != strings.Count(l, "\033]8;;\033\\") {
			t.Errorf("line %d leaves the link open: %q", i, l)
		}
		if strings.Contains(l, "\033[94;4m") && !strings.HasSuffix(l, "\033[0m") && !strings.HasSuffix(l, "\033[24;39m") {
			t.Errorf("line %d leaves the underline open: %q", i, l)
		}
	}
	last := lines[len(lines)-1]
	x := ansi.StringWidth(strings.TrimRight(ansiSeq.ReplaceAllString(last, ""), " ")) - 1
	if got := linkAt(last, x); got != "https://github.com/acme/infra/pull/4369" {
		t.Errorf("clicking the wrapped part should find the link, got %q in %q", got, last)
	}
	if got := linkAt(lines[0], 0); got != "" {
		t.Errorf("plain text isn't a link, got %q", got)
	}
}

func TestClickOpensLink(t *testing.T) {
	var opened string
	defer func(f func(string) error) { openURL = f }(openURL)
	openURL = func(u string) error { opened = u; return nil }
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{{Role: "assistant", Text: "see https://example.com/a", Ts: "2026-09-30T10:00:00Z"}}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 100, 40
	_, _, previewTop := m.listLayout()
	lines := strings.Split(m.renderPreview(m.filtered[0], m.previewRenderHeight()), "\n")
	for row, l := range lines {
		plain := ansiSeq.ReplaceAllString(l, "")
		if x := strings.Index(plain, "example.com"); x >= 0 {
			at := tea.MouseMsg{X: m.sidebarWidth() + 1 + ansi.StringWidth(plain[:x]) + 2, Y: previewTop + row, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
			nm, cmd := m.Update(at)
			m = nm.(model)
			if cmd != nil {
				t.Fatal("a link opens when the button comes up, not on the press")
			}
			at.Action = tea.MouseActionRelease
			nm, cmd = m.Update(at)
			m = nm.(model)
			if cmd == nil {
				t.Fatal("clicking a link should open it")
			}
			cmd()
			if opened != "https://example.com/a" {
				t.Errorf("opened %q", opened)
			}
			return
		}
	}
	t.Fatal("link not on screen")
}

func TestControlCodesStripped(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{{Role: "assistant", Text: "ok \x1b[1;35mcoloured\x1b[0m\rdone\x07", Ts: "2026-09-30T10:00:00Z"}}}
	joined := strings.Join(buildPreviewLines(conv, "", 80), "\n")
	if strings.Contains(joined, "\x1b[1;35m") || strings.Contains(joined, "\r") || strings.Contains(joined, "\x07") {
		t.Errorf("control codes from the transcript should be dropped: %q", joined)
	}
	if !strings.Contains(strip2(joined), "ok coloureddone") {
		t.Errorf("text should survive: %q", strip2(joined))
	}
}

func TestJumpBetweenSearchHits(t *testing.T) {
	var msgs []transcript.Message
	for i := range 40 {
		text := fmt.Sprintf("filler %d\nmore", i)
		if i == 5 || i == 20 || i == 38 {
			text = fmt.Sprintf("needle %d\nmore", i)
		}
		msgs = append(msgs, transcript.Message{Role: []string{"user", "assistant"}[i%2], Text: text, Ts: "2026-09-30T10:00:00Z"})
	}
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: msgs}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "needle", nil)
	// 18 rows: the preview gets the 15 rows below the title, search and
	// rule, short enough that the middle hit isn't in the final screen.
	m.width, m.height = 100, 18
	hits := m.hitLines()
	if len(hits) != 3 {
		t.Fatalf("want 3 hits, got %v", hits)
	}
	top := func() int {
		lines := m.previewLines()
		rows := m.previewMessageRows(m.filtered[m.cursor].conv)
		return max(0, len(lines)-rows-min(m.previewScroll, max(0, len(lines)-rows)))
	}
	// Opens at the bottom; previous goes back through the hits, then wraps.
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlBackslash})
	if top() != hits[1] {
		t.Errorf("previous from the bottom should reach the middle hit (%d), top=%d", hits[1], top())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlBackslash})
	if top() != hits[0] {
		t.Errorf("previous again should reach the first hit (%d), top=%d", hits[0], top())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlCloseBracket})
	if top() != hits[1] {
		t.Errorf("next should go to the middle hit, top=%d", top())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlCloseBracket}) // last hit sits in the final screen
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlCloseBracket})
	if top() != hits[0] {
		t.Errorf("next past the end should wrap to the first hit, top=%d", top())
	}
	if v := strip2(m.View()); !strings.Contains(v, "hit 1/3") {
		t.Errorf("preview should show the hit position:\n%s", v)
	}
	m.textInput.SetValue("")
	m.updateFilter()
	if v := strip2(m.View()); strings.Contains(v, "hit ") {
		t.Errorf("no hit position without a search:\n%s", v)
	}
}

func TestLinksPopup(t *testing.T) {
	var opened []string
	defer func(f func(string) error) { openURL = f }(openURL)
	openURL = func(u string) error { opened = append(opened, u); return nil }
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{
		{Role: "assistant", Text: "See [the release notes](https://github.com/a/b/releases) and https://example.com/x.", Ts: "2026-09-30T10:00:00Z"},
		{Role: "assistant", Text: "Again https://example.com/x and a long [link text that wraps across more than one line here](https://e.io/z)", Ts: "2026-09-30T10:01:00Z"},
	}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 60, 40
	want := []linkItem{
		{url: "https://github.com/a/b/releases", text: "the release notes"},
		{url: "https://example.com/x", text: "https://example.com/x"},
		{url: "https://e.io/z", text: "link text that wraps across more than one line here"},
	}
	if got := m.visibleLinks(); !reflect.DeepEqual(got, want) {
		t.Errorf("visible links = %+v, want %+v", got, want)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if !m.linksOpen || m.linksTab != tabLinks {
		t.Fatalf("^O should open the popup on its links, the first tab with any: %q", m.linksTab)
	}
	if v := strip2(m.View()); !strings.Contains(v, "› the release notes github.com/a/b/releases") || !strings.Contains(v, "link text") {
		t.Errorf("popup should list the links:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown}) // focus the first result
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.linksOpen || cmd == nil {
		t.Fatal("enter should open the selected link and leave the popup open")
	}
	cmd()
	for _, r := range "wraps" {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if v := strip2(m.View()); strings.Contains(v, "› See the release notes") || !strings.Contains(v, "links 3") || !strings.Contains(v, "› link text") {
		t.Errorf("typing filters the links, cursor on the first match:\n%s", v)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	cmd()
	if want := []string{"https://example.com/x", "https://e.io/z"}; !reflect.DeepEqual(opened, want) {
		t.Errorf("opened %q, want %q", opened, want)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("zzz")})
	if v := strip2(m.View()); !strings.Contains(v, "no links match") {
		t.Errorf("nothing matching says so:\n%s", v)
	}
	if _, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Error("enter with nothing matching opens nothing")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO}) // closes it, filter and all
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if v := strip2(m.View()); !m.linksOpen || !strings.Contains(v, "release notes") {
		t.Errorf("reopening starts with an empty filter:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.linksOpen || m.textInput.Value() != "" {
		t.Error("esc should close the popup without touching the search")
	}
}

func TestLinksPopupEmpty(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{{Role: "assistant", Text: "no links here", Ts: "2026-09-30T10:00:00Z"}}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 100, 40
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	v := strip2(m.View())
	if !m.linksOpen || m.linksTab != tabListPrefix+"todos" || !strings.Contains(v, "todos 0") || !strings.Contains(v, "name it first") || strings.Contains(v, "links 0") || strings.Contains(v, "PRs") {
		t.Errorf("with nothing else, ^O opens on its todos alone, saying why an unnamed session has none:\n%s", v)
	}
}

func TestBoldAndCodeBesideLinks(t *testing.T) {
	for in, want := range map[string]string{
		"**[the PR #5](https://github.com/o/r/pull/5)** is approved": "the PR #5 (github.com/o/r/pull/5) is approved",
		"**Approved** see [x](https://a.io/b)":                       "Approved see x (a.io/b)",
		"`code` and [x](https://a.io/b)":                             "code and x (a.io/b)",
		"**see [x](https://a.io/b) now** ok":                         "see x (a.io/b) now ok",
		"[**bold**](https://a.io/b) y":                               "bold (a.io/b) y",
		"`[x](https://a.io/b)` z":                                    "x (a.io/b) z",
		"[x](https://a.io/b) and **b** and [y](https://a.io/c)":      "x (a.io/b) and b and y (a.io/c)",
		"[plain] then **b** [y](https://a.io/c)":                     "[plain] then b y (a.io/c)",
		"[a](https://a.io/1)[b](https://a.io/2)":                     "a (a.io/1)b (a.io/2)",
		"**bold** and `code`":                                        "bold and code",
	} {
		out := inlineMarkdown(in)
		if got := ansi.Strip(out); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		if strings.Contains(out, "\x02") || regexp.MustCompile(`\x1b[^\[\]\\]`).MatchString(out) {
			t.Errorf("%q: a broken escape in %q", in, out)
		}
	}
	// The link's own text is what ^O lists: nothing from before it.
	if out := inlineMarkdown("**Approved** see [x](https://a.io/b)"); strings.Contains(out, "\033]8;;https://a.io/b\033\\\033") || !strings.Contains(out, "\033[1mApproved\033[22m see ") {
		t.Errorf("%q", out)
	}
}

func TestFileLinksRenderAsTheirText(t *testing.T) {
	const target = "file:///Users/someone/Documents/Some%20Folder/report.pdf"
	out := inlineMarkdown("Saved to [report.pdf](" + target + ") just now")
	if got := ansi.Strip(out); got != "Saved to report.pdf just now" {
		t.Errorf("a file link should read as its text alone, got %q", got)
	}
	if !strings.Contains(out, "\033]8;;"+target+"\033\\report.pdf\033]8;;\033\\") {
		t.Errorf("a file link should be an OSC 8 link to its address: %q", out)
	}
	// Words with spaces, and a link wrapped by renderBody, stay one link each.
	lines := renderBody("See [the quarterly report for this year]("+target+").", "", 20)
	for i, l := range lines {
		if strings.Count(l, "\033]8;;file://") != strings.Count(l, "\033]8;;\033\\") {
			t.Errorf("line %d leaves a link open: %q", i, l)
		}
	}
	if plain := strip2(strings.Join(lines, " ")); strings.Contains(plain, "file://") || strings.Contains(plain, "](") {
		t.Errorf("the markdown source shouldn't show: %q", plain)
	}
}

func TestBareAddressesKeepTheirScheme(t *testing.T) {
	for in, want := range map[string]string{
		"open https://docs.example.com/d/abc/edit now": "open https://docs.example.com/d/abc/edit now",
		"see http://example.com/x.":                    "see http://example.com/x.",
		"[https://a.io/b](https://a.io/b)":             "https://a.io/b",
		"[a.io/b](https://a.io/b)":                     "a.io/b",
	} {
		if got := ansi.Strip(inlineMarkdown(in)); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestFileLinkPath(t *testing.T) {
	for in, want := range map[string]string{
		"file:///Users/someone/Documents/Some%20Folder/report.pdf": "/Users/someone/Documents/Some Folder/report.pdf",
		"file://localhost/tmp/a%2Cb.txt":                           "/tmp/a,b.txt",
		"file:///tmp/x/../y.txt":                                   "/tmp/y.txt",
	} {
		if got, err := fileLinkPath(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"file://otherhost/tmp/a", "file:relative/a", "https://example.com/a"} {
		if got, err := fileLinkPath(in); err == nil {
			t.Errorf("%q should be refused, got %q", in, got)
		}
	}
	if args := showItemsArgs("/tmp/Some Folder/a,b.txt"); args[len(args)-2] != "array:string:file:///tmp/Some%20Folder/a%2Cb.txt" {
		t.Errorf("ShowItems should get an escaped URI with no bare comma: %q", args)
	}
}

func TestOpeningAFileLinkOnlyRevealsIt(t *testing.T) {
	var revealed []string
	defer func(f func(string) error) { revealFile = f }(revealFile)
	revealFile = func(p string) error { revealed = append(revealed, p); return nil }
	if err := openURL("file:///Users/someone/Applications/Thing.app"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/Users/someone/Applications/Thing.app"}; !reflect.DeepEqual(revealed, want) {
		t.Errorf("revealed %q, want %q", revealed, want)
	}
	if err := openURL("file://otherhost/a"); err == nil || len(revealed) != 1 {
		t.Errorf("a file link to another host is refused: %v, %q", err, revealed)
	}
	if err := openURL("ftp://example.com/a"); err == nil {
		t.Error("other schemes stay refused")
	}
}

func TestLinksPopupShowsAFileLinksPath(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{
		{Role: "assistant", Text: "Wrote [the report](file:///Users/someone/Some%20Folder/report.pdf).", Ts: "2026-09-30T10:00:00Z"},
	}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 100, 40
	want := []linkItem{{url: "file:///Users/someone/Some%20Folder/report.pdf", text: "the report"}}
	if got := m.visibleLinks(); !reflect.DeepEqual(got, want) {
		t.Errorf("visible links = %+v, want %+v", got, want)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	if v := strip2(m.View()); !strings.Contains(v, "› the report /Users/someone/Some Folder/report.pdf") {
		t.Errorf("^O should list a file link with its decoded path:\n%s", v)
	}
}

func TestLinksNeverCarryStyleCodes(t *testing.T) {
	osc := regexp.MustCompile(`\x1b\]8;;([^\x1b]*)(\x1b.)`)
	for _, in := range []string{
		"**https://github.com/o/r/pull/144** (plugin 2.2.0)",
		"see **[the PR](https://github.com/o/r/pull/1)** and `https://example.com/x`",
		"**bold** https://example.com/a*b*, then `code`",
	} {
		out := inlineMarkdown(in)
		for _, m := range osc.FindAllStringSubmatch(out, -1) {
			if m[2] != "\x1b\\" {
				t.Errorf("%q: a link's sequence must hold only its address, got %q", in, m[0])
			}
		}
	}
	if out := ansi.Strip(inlineMarkdown("**https://github.com/o/r/pull/144**")); out != "https://github.com/o/r/pull/144" {
		t.Errorf("a bold bare address should show as the whole address, scheme and all, got %q", out)
	}
}

func TestPreviewWaitsForTheSelectionToRest(t *testing.T) {
	defer func(d time.Duration) { previewDebounce = d }(previewDebounce)
	previewDebounce = 50 * time.Millisecond
	var convs []transcript.Conversation
	for i := range 3 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("t", i),
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Messages:      []transcript.Message{{Role: "user", Text: fmt.Sprint("body of s", i)}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 30
	res, _ := m.Update(struct{}{}) // the first selection shows at once
	m = res.(model)
	if len(m.previewLines()) == 0 {
		t.Fatal("the first selection isn't scrolling past anything")
	}
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = res.(model)
	if len(m.previewLines()) != 0 || strings.Contains(strip2(m.View()), "body of s1") || cmd == nil {
		t.Error("just after moving, only the header: the conversation waits for the selection to rest")
	}
	time.Sleep(60 * time.Millisecond)
	if !strings.Contains(strip2(m.View()), "body of s1") {
		t.Error("once it has rested, the conversation shows")
	}
}

func TestLinksPopupFiltersPRsByStatus(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.prs = map[string]github.PRInfo{}
	var prs []string
	for i := 1; i <= 25; i++ {
		u := fmt.Sprintf("https://github.com/o/r/pull/%d", i)
		prs = append(prs, u)
		m.prs[u] = github.PRInfo{State: "MERGED", Title: strings.Repeat("a very long title ", 10)}
	}
	m.prs[prs[24]] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "go"}
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", PRs: prs, Messages: []transcript.Message{{Role: "assistant", Text: "hi", Ts: "2026-09-30T10:00:00Z"}}}
	m.items = []listItem{{conv: conv}}
	m.filtered = m.items
	m.width, m.height = 100, 20
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	v := strip2(m.View())
	if !strings.Contains(v, "─ done") || !strings.Contains(v, "r#25") || strings.Contains(v, "r#24 ") || !strings.Contains(v, "┃") {
		t.Fatalf("ready first, done below with a scrollbar:\n%s", v)
	}
	m.prScr.filter.SetValue("merged")
	if len(m.screenRows()) != 24 {
		t.Fatal("should find every merged PR")
	}
	m.prScr.filter.SetValue("ready")
	if rows := m.screenRows(); len(rows) != 1 || rows[0].url != prs[24] {
		t.Fatalf("ready filter: %v", rows)
	}
	m.prs[prs[24]] = github.PRInfo{State: "MERGED", Title: "go"}
	if len(m.screenRows()) != 0 {
		t.Fatal("filter must use latest status")
	}
}

const (
	channelPR    = "<channel source=\"plugin:agentic-utils-github:pr-events\" event=\"pull_request\" repo=\"two-inc/twoctl-cli\" pr=\"14\">\ntwo-inc/twoctl-cli#14: PR merged by brtkwr\nhttps://github.com/two-inc/twoctl-cli/pull/14\n(still watching for late comments)\n</channel>"
	channelSlack = "<channel source=\"plugin:agentic-utils-slack-inbox:slack-events\" event=\"message\" via=\"inbox\" trigger=\"dm\" channel=\"D02\" ts=\"1.2\">\ndm from sam (U01) in D02: limits api, thanks\nhttps://example.slack.com/archives/D02/p12\n</channel>"
)

func TestChannelParts(t *testing.T) {
	ev, ok := transcript.ChannelParts(channelPR)
	if !ok || ev.Line() != "← pr-events: two-inc/twoctl-cli#14: PR merged by brtkwr" ||
		ev.Link != "https://github.com/two-inc/twoctl-cli/pull/14" || ev.Detail != "(still watching for late comments)" {
		t.Errorf("got %+v, %v", ev, ok)
	}
	// the plugin's own name at the start of its text isn't said twice
	ev, _ = transcript.ChannelParts("<channel source=\"plugin:x:pr-events\" event=\"polling\">\npr-events: polling a/b#1 every 60s\n</channel>")
	if ev.Line() != "← pr-events: polling a/b#1 every 60s" || ev.Link != "" {
		t.Errorf("got %+v", ev)
	}
	// nothing but the event's name
	ev, _ = transcript.ChannelParts("<channel source=\"plugin:x:y\" event=\"ping\"></channel>")
	if ev.Line() != "← y: ping" {
		t.Errorf("got %q", ev.Line())
	}
	if _, ok := transcript.ChannelParts("<system-reminder>hello</system-reminder>"); ok {
		t.Error("only a channel tag is a channel event")
	}
}

// A meta channel line, or one queued mid-turn, is kept as an event; other meta
// lines stay dropped; neither end of the session's clock moves for one.
func TestParseKeepsChannelEvents(t *testing.T) {
	line := func(v map[string]any) string { b, _ := json.Marshal(v); return string(b) + "\n" }
	body := line(map[string]any{"type": "user", "timestamp": "2026-11-03T10:00:00Z", "message": map[string]any{"role": "user", "content": "hello"}}) +
		line(map[string]any{"type": "assistant", "timestamp": "2026-11-03T10:01:00Z", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "shall i merge?"}}}}) +
		line(map[string]any{"type": "user", "isMeta": true, "timestamp": "2026-11-03T10:02:00Z", "message": map[string]any{"role": "user", "content": "<system-reminder>not shown</system-reminder>"}}) +
		line(map[string]any{"type": "user", "isMeta": true, "timestamp": "2026-11-03T10:03:00Z", "message": map[string]any{"role": "user", "content": channelPR}}) +
		line(map[string]any{"type": "attachment", "timestamp": "2026-11-03T10:04:00Z", "attachment": map[string]any{"type": "queued_command", "commandMode": "prompt", "isMeta": true, "prompt": channelSlack}})
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range conv.Messages {
		roles = append(roles, m.Role)
	}
	if got := strings.Join(roles, " "); got != "user assistant channel channel" {
		t.Fatalf("roles: %s", got)
	}
	if conv.LastTimestamp != "2026-11-03T10:01:00Z" {
		t.Errorf("an event moved the session's last message time: %s", conv.LastTimestamp)
	}
	if n := lastSaid(conv.Messages); n != 1 {
		t.Errorf("an event hid the question it asked: lastSaid %d", n)
	}
	if !strings.Contains(transcript.SearchTextOf(*conv), "merged by brtkwr") {
		t.Error("events should be searchable")
	}
}

func TestChannelEventDrawnDim(t *testing.T) {
	conv := transcript.Conversation{Messages: []transcript.Message{
		{Role: "user", Text: "hello", Ts: "2026-11-03T10:00:00Z"},
		{Role: "channel", Text: channelPR, Ts: "2026-11-03T10:01:00Z"},
		{Role: "channel", Text: channelSlack, Ts: "2026-11-03T10:02:00Z"},
		{Role: "assistant", Text: "noted", Ts: "2026-11-03T10:03:00Z"},
	}}
	raw := strings.Join(buildPreviewLines(conv, "", 80), "\n")
	plain := strip2(raw)
	want := "  ← pr-events: two-inc/twoctl-cli#14: PR merged by brtkwr\n  ← slack-events: dm from sam (U01) in D02: limits api, thanks"
	if !strings.Contains(plain, want) {
		t.Errorf("want two stacked one-line events:\n%s", plain)
	}
	if strings.Contains(plain, "still watching") || strings.Contains(plain, "<channel") {
		t.Errorf("the body stays folded:\n%s", plain)
	}
	if !strings.Contains(raw, "\033[90m  \033]8;;https://github.com/two-inc/twoctl-cli/pull/14\033\\←") {
		t.Errorf("should be dim and link to the PR:\n%q", raw)
	}
	// A search that hits the body unfolds it, and the line is a hit to jump to.
	hit := buildPreviewLines(conv, "watching", 80)
	if !strings.Contains(strip2(strings.Join(hit, "\n")), "still watching") || len(hitLinesIn(hit)) != 1 {
		t.Errorf("a search hit should unfold it:\n%s", strip2(strings.Join(hit, "\n")))
	}
}

func TestArtifactsInHeaderAndLinksPopup(t *testing.T) {
	m := initialModel(nil, "", nil)
	older := "https://claude.ai/artifact/Older1"
	newer := "https://claude.ai/code/artifact/0b5e6c1a-1111-4222-8333-944455556666"
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p",
		Artifacts: []transcript.Artifact{
			{URL: older, Title: "Made-up Plan", Ts: "2026-10-01T09:00:00Z", Published: true},
			{URL: newer, Title: "Shared Notes", Ts: "2026-10-01T10:00:00Z"},
		},
		Messages: []transcript.Message{{Role: "assistant", Text: "hi", Ts: "2026-10-01T10:00:00Z"}}}
	lines := artifactLines(conv, 100)
	if len(lines) != 1 || strip2(lines[0]) != "Artifacts: Shared Notes · opened · 1 more · ^O all" {
		t.Errorf("the latest, whether it was only opened, and how many more: %q", lines)
	}
	if !strings.Contains(lines[0], "\033]8;;"+newer) {
		t.Errorf("the latest is a link: %q", lines[0])
	}
	if artifactLines(transcript.Conversation{}, 100) != nil {
		t.Error("no artifacts, no line")
	}
	m.items = []listItem{{conv: conv}}
	m.filtered = m.items
	m.width, m.height = 120, 30
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlO})
	links := m.linkTabs[tabArtifacts].items
	if len(links) != 2 || links[0].url != newer || links[1].url != older {
		t.Fatalf("its artifacts newest first, each once: %+v", links)
	}
	if slices.ContainsFunc(m.linkTabs[tabLinks].items, func(l linkItem) bool { return l.url == newer }) {
		t.Errorf("an artifact the preview links is on the artifacts tab only: %+v", m.linkTabs[tabLinks].items)
	}
	for range m.popTabs() {
		if m.linksTab == tabArtifacts {
			break
		}
		m, _ = key(m, keyTabbed)
	}
	if m.linksTab != tabArtifacts {
		t.Fatal("tab not reached")
	}
	v := strip2(m.View())
	if !strings.Contains(v, "› ◇ Shared Notes · opened") || !strings.Contains(v, "◇ Made-up Plan claude.ai/artifact/Older1") {
		t.Errorf("^O lists them by title, with their address:\n%s", v)
	}
}

// A busy session's queued messages show at the end of its preview as Claude
// Code draws them, the text then a dim "⎿ Queued", and become an ordinary
// message once taken in. An idle session shows none.
func TestPreviewShowsQueuedMessages(t *testing.T) {
	conv := transcript.Conversation{SessionID: "q1"}
	for _, l := range []string{
		`{"type":"user","timestamp":"2026-11-23T10:00:00Z","message":{"role":"user","content":"tidy the docs"}}`,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-11-23T10:00:05Z","content":"and the readme"}`,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-11-23T10:00:06Z","content":"<cross-session-message from-name=\"planner\">\nhold the release\n</cross-session-message>"}`,
	} {
		transcript.ParseLine(&conv, []byte(l))
	}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.width, m.height = 120, 40
	draw := func() string { return strip2(strings.Join(m.previewLines(), "\n")) }

	m.chatStatus = map[string]sessions.SessionStat{"q1": {Status: "busy"}}
	got := draw()
	if !strings.Contains(got, "❯ and the readme") || !strings.Contains(got, "From planner") || strings.Count(got, "⎿ Queued") != 2 {
		t.Fatalf("busy: %q", got)
	}
	if strings.Index(got, "tidy the docs") > strings.Index(got, "and the readme") {
		t.Errorf("queued messages come after the conversation: %q", got)
	}
	if m.items[0].conv.Queue == nil || len(m.items[0].conv.Messages) != 1 {
		t.Errorf("the queue isn't a message: %+v", m.items[0].conv.Messages)
	}

	m.chatStatus["q1"] = sessions.SessionStat{Status: "idle"}
	if got := draw(); strings.Contains(got, "Queued") {
		t.Errorf("idle: %q", got)
	}

	m.chatStatus["q1"] = sessions.SessionStat{Status: "busy"}
	for _, l := range []string{
		`{"type":"queue-operation","operation":"remove","timestamp":"2026-11-23T10:00:09Z","content":"and the readme","reason":"absorbed_mid_turn"}`,
		`{"type":"attachment","timestamp":"2026-11-23T10:00:05Z","attachment":{"type":"queued_command","prompt":"and the readme","commandMode":"prompt"}}`,
	} {
		transcript.ParseLine(&m.items[0].conv, []byte(l))
	}
	m.filtered[0].conv = m.items[0].conv
	got = draw()
	if strings.Count(got, "⎿ Queued") != 1 || !strings.Contains(got, "❯ and the readme") || strings.Index(got, "and the readme") > strings.Index(got, "From planner") {
		t.Errorf("taken in, the readme is a message above the queue: %q", got)
	}
}

// With the details hidden the open PRs still show under the summary line,
// capped for a short screen; with them shown the PRs come last.
func TestHeaderPRsCollapsedAndLast(t *testing.T) {
	var urls []string
	prs := map[string]github.PRInfo{}
	for i := 1; i <= 6; i++ {
		u := fmt.Sprintf("https://github.com/o/r/pull/%d", i)
		urls = append(urls, u)
		prs[u] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: fmt.Sprintf("pr%d", i)}
	}
	merged := "https://github.com/o/r/pull/9"
	urls = append(urls, merged)
	prs[merged] = github.PRInfo{State: "MERGED", Title: "old"}
	conv := transcript.Conversation{SessionID: "abc", Title: "fix login", Cwd: "/code/api", ActiveModel: "claude-opus-5-5", Size: 2048, PRs: urls,
		Messages: []transcript.Message{{Role: "assistant", Text: "hello", Ts: "2026-09-11T10:00:00Z"}}}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "", nil)
	m.prs = prs
	m.width, m.height, m.headerCollapsed = 140, 40, true

	head := m.previewHeader(conv, "")
	plain := strip2(strings.Join(head, "\n"))
	if len(head) != 1+collapsedPRMax+1+1 { // summary, PRs, "+N more open", blank
		t.Fatalf("hidden details should list %d PRs and a more line, got %d rows:\n%s", collapsedPRMax, len(head), plain)
	}
	for _, want := range []string{"  PRs:     ✓ r#1 pr1 · ready to merge", "r#3 pr3", "+3 more open · ^O all"} {
		if !strings.Contains(plain, want) {
			t.Errorf("hidden details should show %q:\n%s", want, plain)
		}
	}
	for _, gone := range []string{"r#4 pr4", "merged ·", "Session:"} {
		if strings.Contains(plain, gone) {
			t.Errorf("hidden details shouldn't show %q:\n%s", gone, plain)
		}
	}
	drawn := strings.Split(m.renderPreview(item, 30), "\n")
	for i := 1; i < len(head)-1; i++ { // the rows under the summary, as drawn
		if strip2(drawn[i]) != strip2(head[i]) {
			t.Errorf("row %d drawn %q, header %q", i, strip2(drawn[i]), strip2(head[i]))
		}
	}

	// A short screen lists one.
	m.height = 14
	if head := strip2(strings.Join(m.previewHeader(conv, ""), "\n")); strings.Contains(head, "r#2") || !strings.Contains(head, "+5 more open") {
		t.Errorf("a short screen lists one PR:\n%s", head)
	}
	m.height = 40

	// A click on a PR row's text (not its link) doesn't open the details.
	_, _, top := m.listLayout()
	m = m.handleMouse(tea.MouseMsg{X: m.width - 3, Y: top + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !m.headerCollapsed {
		t.Error("a click on a PR row shouldn't toggle the details")
	}

	// Shown, the PRs end the header, with the merged count.
	m.headerCollapsed = false
	open := m.previewHeader(conv, "")
	rows := strip2(strings.Join(open, "\n"))
	if p, s := strings.Index(rows, "PRs:"), strings.Index(rows, "Model:"); p < s || s < 0 {
		t.Errorf("the PRs should come after the other details:\n%s", rows)
	}
	if last := strip2(open[len(open)-2]); !strings.Contains(last, "1 merged") {
		t.Errorf("the PR count line should end the header: %q", last)
	}
}

// An AskUserQuestion draws as Claude Code's terminal shows it: nothing while
// the menu waits, then one "Answered Claude's questions:" entry where the
// answer arrived, so the cached preview carries on from what it drew.
func TestPreviewDrawsAskUserQuestion(t *testing.T) {
	conv := transcript.Conversation{SessionID: "ask1"}
	long := "What bothers you most about answering an AskUserQuestion in ccs's bottom pane today, all things considered?"
	for _, l := range []string{
		`{"type":"assistant","timestamp":"2026-11-24T10:00:00Z","message":{"id":"m1","content":[{"type":"text","text":"Two questions."}]}}`,
		`{"type":"assistant","timestamp":"2026-11-24T10:00:01Z","message":{"id":"m1","content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[` +
			`{"question":"` + long + `","header":"Pain points","multiSelect":true,"options":[{"label":"Too cramped","description":"the box is small"},{"label":"No previews","description":"can't compare"},{"label":"Hard to find"}]},` +
			`{"question":"Which layout?","header":"Layout","options":[{"label":"Listed"},{"label":"Inline"}]}]}}]}}`,
	} {
		transcript.ParseLine(&conv, []byte(l))
	}
	c := &previewCache{}
	const width = 60
	asked := cachedPreview(c, conv, "", width)
	plain := strip2(strings.Join(asked, "\n"))
	for _, no := range []string{"AskUserQuestion", "Too cramped", "Which layout?", "Answered", "Pain points"} {
		if strings.Contains(plain, no) {
			t.Errorf("a waiting menu draws nothing, found %q:\n%s", no, plain)
		}
	}

	// ccs answered it through the hook; then the answer: several picked,
	// your own text, a note.
	transcript.ParseLine(&conv, []byte(`{"type":"attachment","timestamp":"2026-11-24T10:01:59Z","attachment":{"type":"hook_permission_decision","decision":"allow","toolUseID":"q1","hookEvent":"PermissionRequest"}}`))
	transcript.ParseLine(&conv, []byte(`{"type":"user","timestamp":"2026-11-24T10:02:00Z","toolUseResult":{"answers":{"`+long+`":"Too cramped, No previews","Which layout?":"neither, a table"},"annotations":{"`+long+`":{"notes":"the box is too small on a laptop"}}},"message":{"content":[{"type":"tool_result","tool_use_id":"q1","content":"User has answered your questions."}]}}`))
	answered := cachedPreview(c, conv, "", width)
	if c.resume == nil || !slices.Equal(answered[:len(asked)-1], asked[:len(asked)-1]) {
		t.Error("the answer should be added below what was drawn, not change it")
	}
	got := strip2(strings.Join(unmarkAll(answered[len(asked)-1:]), "\n"))
	want := "● Answered Claude's questions:\n" +
		"  ⎿  · What bothers you most about answering an\n" +
		"       AskUserQuestion in ccs's bottom pane today, all\n" +
		"       things considered? → Too cramped, No previews ·\n" +
		"       notes: the box is too small on a laptop\n" +
		"     · Which layout? → neither, a table\n" +
		"  ⎿  Allowed by PermissionRequest hook"
	if !strings.Contains(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	for _, l := range answered[len(asked)-1:] {
		if s := strip2(l); strings.HasPrefix(s, "  ⎿") || strings.HasPrefix(s, "     ") {
			if !strings.Contains(l, askDim) {
				t.Errorf("the ⎿ lines are dim: %q", l)
			}
		}
	}
	if !slices.Equal(unmarkAll(slices.Clone(answered)), buildPreviewLines(conv, "", width)) {
		t.Error("carrying on should draw what a fresh build draws")
	}
	for i, l := range answered {
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("line %d is %d wide: %q", i, w, l)
		}
	}
	// A search is the matches and their context: no questions.
	if s := strip2(strings.Join(buildPreviewLines(conv, "questions", width), "\n")); strings.Contains(s, "Answered") {
		t.Errorf("a search shows no tool calls:\n%s", s)
	}
}

func TestPreviewAskOneQuestionAndDeclined(t *testing.T) {
	ask := transcript.Ask{Questions: []transcript.AskQuestion{{Question: "Ship it?", Header: "Ship", Options: []transcript.AskOption{{Label: "Yes"}, {Label: "No"}}}}}
	ask.Answered, ask.Answers = true, []transcript.AskAnswer{{Question: "Ship it?", Answer: "Yes"}}
	if got := strip2(strings.Join(renderAskAnswer(ask, 80), "\n")); got != "● Answered Claude's questions:\n  ⎿  · Ship it? → Yes" {
		t.Errorf("one answer, answered in its tab:\n%s", got)
	}
	ask.Answers = []transcript.AskAnswer{{Question: "Ship it?", Notes: "not sure"}}
	if got := strip2(strings.Join(renderAskAnswer(ask, 80), "\n")); got != "● Answered Claude's questions:\n  ⎿  · Ship it? → (no option selected) · notes: not sure" {
		t.Errorf("notes only:\n%s", got)
	}
	ask.Answers, ask.Failed, ask.Result = nil, true, "The user doesn't want to proceed with this tool use."
	if got := strip2(strings.Join(renderAskAnswer(ask, 80), "\n")); got != "● Declined to answer Claude's questions:\n  ⎿  · Ship it? (Yes / No)" {
		t.Errorf("declined:\n%s", got)
	}
	ask.Failed, ask.Result = false, "User has answered your questions: \"Ship it?\"=\"Yes\"."
	if got := strip2(strings.Join(renderAskAnswer(ask, 80), "\n")); got != "● Answered Claude's questions:\n  ⎿  User has answered your questions: \"Ship it?\"=\"Yes\"." {
		t.Errorf("a pruned result shows its text:\n%s", got)
	}
}

// agy's questions read as agy's, and one answered from ccs says so.
func TestPreviewAgyAskAnswer(t *testing.T) {
	ask := transcript.Ask{Questions: []transcript.AskQuestion{{Question: "Which pet?", Options: []transcript.AskOption{{Label: "Cat"}, {Label: "Dog"}}}}}
	ask.Answered, ask.InCCS, ask.Answers = true, true, []transcript.AskAnswer{{Question: "Which pet?", Answer: "Dog"}}
	conv := transcript.Conversation{Kind: transcript.KindAgy, Asks: []transcript.Ask{ask}}
	got := strip2(strings.Join(renderToolIn(conv, transcript.ToolUse{Ask: 1, Answer: true}, 80), "\n"))
	if got != "● Answered agy's questions:\n  ⎿  · Which pet? → Dog\n  ⎿  Answered in ccs, through its hook" {
		t.Errorf("agy, answered in ccs:\n%s", got)
	}
	if lines := renderToolIn(conv, transcript.ToolUse{Ask: 1}, 80); lines != nil {
		t.Errorf("the call itself draws nothing, as Claude's: %q", lines)
	}
	conv.Kind = transcript.KindCodex
	if got := strip2(strings.Join(renderToolIn(conv, transcript.ToolUse{Ask: 1, Answer: true}, 80), "\n")); !strings.HasPrefix(got, "● Answered Codex's questions:") {
		t.Errorf("Codex's:\n%s", got)
	}
}

// Only a PermissionRequest hook's allow, for that very call, marks an ask.
func TestAskHookDecision(t *testing.T) {
	conv := transcript.Conversation{}
	transcript.ParseLine(&conv, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"Ok?","options":[{"label":"Yes"}]}]}}]}}`))
	for _, a := range []string{
		`{"type":"hook_permission_decision","decision":"deny","toolUseID":"q1","hookEvent":"PermissionRequest"}`,
		`{"type":"hook_permission_decision","decision":"allow","toolUseID":"other","hookEvent":"PermissionRequest"}`,
		`{"type":"hook_permission_decision","decision":"allow","toolUseID":"q1","hookEvent":"PreToolUse"}`,
	} {
		transcript.ParseLine(&conv, []byte(`{"type":"attachment","attachment":`+a+`}`))
	}
	if conv.Asks[0].HookAllowed {
		t.Fatal("marked by another decision")
	}
	shared := conv
	transcript.ParseLine(&conv, []byte(`{"type":"attachment","attachment":{"type":"hook_permission_decision","decision":"allow","toolUseID":"q1","hookEvent":"PermissionRequest"}}`))
	if !conv.Asks[0].HookAllowed || shared.Asks[0].HookAllowed {
		t.Errorf("allowed: %v; the earlier copy should be untouched: %v", conv.Asks[0].HookAllowed, shared.Asks[0].HookAllowed)
	}
}

func TestToolArgSummarisesTodosAndMore(t *testing.T) {
	conv := transcript.Conversation{}
	transcript.ParseLine(&conv, []byte(`{"type":"assistant","timestamp":"2026-11-24T10:00:00Z","message":{"id":"m1","content":[`+
		`{"type":"tool_use","id":"a","name":"TodoWrite","input":{"todos":[{"content":"Write tests","status":"completed","activeForm":"Writing tests"},{"content":"Open the PR","status":"in_progress","activeForm":"Opening the PR"},{"content":"Watch CI","status":"pending","activeForm":"Watching CI"}]}},`+
		`{"type":"tool_use","id":"b","name":"ScheduleWakeup","input":{"delaySeconds":1200,"reason":"watching CI run","prompt":"check"}},`+
		`{"type":"tool_use","id":"c","name":"mcp__ccs__close_session","input":{"name":"worker-1","graceful":true}}]}}`))
	var args []string
	for _, tu := range conv.Tools {
		args = append(args, tu.Arg)
	}
	want := []string{"3 todos · 1 done · 1 in progress: Opening the PR", "watching CI run", "worker-1"}
	if !slices.Equal(args, want) {
		t.Errorf("got %q, want %q", args, want)
	}
}

// The mouse in the ^O popup is a shortcut for its keys, hit-tested against
// where the popup is drawn: positions here are found in the drawn screen.
func TestLinksPopupMouse(t *testing.T) {
	var opened []string
	defer func(f func(string) error) { openURL = f }(openURL)
	openURL = func(u string) error { opened = append(opened, u); return nil }
	conv := transcript.Conversation{SessionID: "s", Cwd: "/p", Messages: []transcript.Message{
		{Role: "assistant", Text: "hi", Ts: "2026-09-30T10:00:00Z"},
	}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 80, 24
	for i := range 50 {
		m.links = append(m.links, linkItem{url: fmt.Sprintf("https://e.io/%d", i), text: fmt.Sprintf("lnk%02d", i)})
	}
	m.linksOpen = true
	mouse := func(m model, b tea.MouseButton, x, y int) (model, tea.Cmd) {
		res, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionPress})
		return res.(model), cmd
	}
	// find is where text is drawn on screen: its row and column.
	find := func(m model, text string) (x, y int) {
		t.Helper()
		for y, l := range strings.Split(strip2(m.View()), "\n") {
			if i := strings.Index(l, text); i >= 0 {
				return ansi.StringWidth(l[:i]), y
			}
		}
		t.Fatalf("%q not on screen:\n%s", text, strip2(m.View()))
		return 0, 0
	}
	cx, cy := find(m, "lnk03")
	// The wheel moves the cursor a row a notch, as ↑/↓ do; the view follows
	// only once the cursor reaches its edge.
	rows := m.linksView().rows
	m, _ = mouse(m, tea.MouseButtonWheelDown, cx, cy)
	if v := strip2(m.View()); !strings.Contains(v, "lnk00") || !strings.Contains(v, "› lnk01") {
		t.Errorf("a notch down moves the cursor one row, the view staying put:\n%s", v)
	}
	for range rows - 1 {
		m, _ = mouse(m, tea.MouseButtonWheelDown, cx, cy)
	}
	if v := strip2(m.View()); strings.Contains(v, "lnk00") || !strings.Contains(v, fmt.Sprintf("› lnk%02d", rows)) || !strings.Contains(v, "lnk01") {
		t.Errorf("past the bottom edge the view follows the cursor by one row:\n%s", v)
	}
	m, _ = mouse(m, tea.MouseButtonWheelUp, cx, cy)
	if v := strip2(m.View()); strings.Contains(v, "lnk00") || !strings.Contains(v, fmt.Sprintf("› lnk%02d", rows-1)) {
		t.Errorf("a notch up moves the cursor back, the view staying put:\n%s", v)
	}
	for range rows - 1 {
		m, _ = mouse(m, tea.MouseButtonWheelUp, cx, cy)
	}
	if v := strip2(m.View()); !strings.Contains(v, "› lnk00") {
		t.Errorf("at the top edge the view follows the cursor back up:\n%s", v)
	}
	m, _ = mouse(m, tea.MouseButtonWheelUp, cx, cy)
	if m.linksCursor != 0 {
		t.Errorf("the wheel stops at the first link: cursor %d", m.linksCursor)
	}

	x, y := find(m, "lnk05")
	m, cmd := mouse(m, tea.MouseButtonLeft, x+1, y)
	if cmd == nil || !m.linksOpen {
		t.Fatal("a click on a link opens it as enter does, leaving the popup open")
	}
	cmd()
	if want := []string{"https://e.io/5"}; !reflect.DeepEqual(opened, want) || !strings.Contains(strip2(m.View()), "› lnk05") {
		t.Errorf("opened %q, want %q, the cursor on it", opened, want)
	}

	// The scrollbar is the popup's right border. Its last row scrolls to the
	// end, and a click just inside it does the same.
	rx, _ := find(m, "╮")
	_, hy := find(m, "move")
	near, cmd := mouse(m, tea.MouseButtonLeft, rx-1, hy-2)
	m, cmd2 := mouse(m, tea.MouseButtonLeft, rx, hy-2)
	if cmd != nil || strip2(near.View()) != strip2(m.View()) {
		t.Errorf("a click beside the scrollbar counts as one on it:\n%s", strip2(near.View()))
	}
	cmd = cmd2
	if v := strip2(m.View()); cmd != nil || !strings.Contains(v, "lnk49") || strings.Contains(v, "lnk05") {
		t.Errorf("a click on the scrollbar's end scrolls there and opens nothing:\n%s", v)
	}

	m.lastMouse = time.Time{} // a digit right after a mouse event reads as part of a mouse report
	for _, r := range "lnk4" {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	fx, fy := find(m, "> lnk4")
	m, _ = mouse(m, tea.MouseButtonLeft, fx+3, fy)
	if p := m.linksInput.Position(); p != 1 {
		t.Errorf("a click in the filter box puts its cursor there: at %d, want 1", p)
	}

	m, _ = mouse(m, tea.MouseButtonLeft, 0, m.height-1)
	if m.linksOpen || len(opened) != 1 {
		t.Error("a click outside the popup closes it, opening nothing")
	}
}

// stickyConv is two made-up turns, each reply far taller than the preview.
func stickyConv() transcript.Conversation {
	reply := func(tag string) string {
		var b strings.Builder
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&b, "%s reply line %d\n\n", tag, i)
		}
		return b.String()
	}
	return transcript.Conversation{SessionID: "sticky", Cwd: "/p", Messages: []transcript.Message{
		{Role: "user", Text: "first question about widgets\nwith a second line", Ts: "2026-09-30T10:00:00Z"},
		{Role: "assistant", Text: reply("alpha"), Ts: "2026-09-30T10:01:00Z"},
		{Role: "user", Text: "second question about gadgets", Ts: "2026-09-30T10:02:00Z"},
		{Role: "assistant", Text: reply("beta"), Ts: "2026-09-30T10:03:00Z"},
	}}
}

// messageRows is the drawn preview's rows under its header, without colours.
func messageRows(m model) []string {
	conv := m.filtered[m.cursor].conv
	rows := strings.Split(m.renderPreview(m.filtered[m.cursor], m.previewRenderHeight()), "\n")
	rows = rows[len(m.previewHeader(conv, m.searchQuery())):]
	for i, r := range rows {
		rows[i] = strip2(r)
	}
	return rows
}

func TestStickyPromptPinsTheMessageAboveTheView(t *testing.T) {
	m := selModel(stickyConv())
	lines := m.previewLines()
	prompts := promptStarts(lines)
	if len(prompts) != 2 {
		t.Fatalf("prompt rows %v, want 2", prompts)
	}
	rows := m.previewMessageRows(m.filtered[0].conv)
	top := prompts[0] + 5 // inside the first reply
	m.previewScroll = len(lines) - (rows - 1) - top
	start, _, sticky := m.previewWindow(lines, rows)
	if sticky != prompts[0] || start != top {
		t.Fatalf("window start %d sticky %d, want %d and %d", start, sticky, top, prompts[0])
	}
	drawn := messageRows(m)
	if !strings.HasPrefix(strings.TrimSpace(drawn[0]), "❯ first question about widgets …") {
		t.Errorf("pinned row %q, want the first question cut with …", drawn[0])
	}
	if want := strings.TrimRight(strip2(unmarkAll([]string{lines[top]})[0]), " "); strings.TrimRight(drawn[1], " │┃") != want {
		t.Errorf("row under the pin %q, want line %d %q: the pin must not cover it", drawn[1], top, want)
	}
	if len(drawn) != rows {
		t.Errorf("%d rows drawn, want %d", len(drawn), rows)
	}

	// Past the second question, it's the one pinned.
	m.previewScroll = len(lines) - (rows - 1) - (prompts[1] + 3)
	if drawn := messageRows(m); !strings.Contains(drawn[0], "❯ second question about gadgets") || strings.Contains(drawn[0], "…") {
		t.Errorf("pinned row %q, want the whole second question", drawn[0])
	}

	// With the question itself on screen, nothing is pinned.
	m.previewScroll = m.maxPreviewScroll()
	if _, _, s := m.previewWindow(lines, rows); s != -1 {
		t.Errorf("pinned line %d at the top of the conversation, want none", s)
	}
	m.previewScroll = len(lines) - rows - prompts[1] // the second question on the top row
	if _, _, s := m.previewWindow(lines, rows); s != -1 {
		t.Errorf("pinned line %d with its question on the top row, want none", s)
	}
	m.previewScroll = len(lines) - rows - prompts[1] + 1 // on the second row: the pin would push it off
	if _, _, s := m.previewWindow(lines, rows); s != -1 {
		t.Errorf("pinned line %d with a question on the second row, want none", s)
	}
}

func TestStickyPromptNeverWhileSearching(t *testing.T) {
	m := selModel(stickyConv())
	m.textInput.SetValue("reply")
	lines := m.previewLines()
	m.previewScroll = m.maxPreviewScroll() / 2
	if _, _, s := m.previewWindow(lines, m.previewMessageRows(m.filtered[0].conv)); s != -1 {
		t.Errorf("pinned line %d with a search typed, want none", s)
	}
}

func TestJumpToBottomBar(t *testing.T) {
	m := selModel(stickyConv())
	if rows := messageRows(m); strings.Contains(strings.Join(rows, "\n"), "Jump to bottom") {
		t.Fatal("Jump to bottom shown at the newest message")
	}
	m.previewScroll = 20
	rows := messageRows(m)
	if !strings.Contains(rows[len(rows)-1], strings.TrimSpace(jumpBarLong)) {
		t.Fatalf("bottom row %q, want the Jump to bottom bar", rows[len(rows)-1])
	}
	if a, b := m.View(), m.View(); a != b {
		t.Error("two idle frames differ")
	}

	// A click on it goes to the newest message.
	x, y := screenOf(t, m, "Jump to bottom")
	m, _ = mouse(m, x+2, y, tea.MouseActionPress)
	m, _ = mouse(m, x+2, y, tea.MouseActionRelease)
	if m.previewScroll != 0 {
		t.Errorf("previewScroll %d after a click on Jump to bottom, want 0", m.previewScroll)
	}

	// A click elsewhere on that row doesn't.
	m.previewScroll = 20
	_, y = screenOf(t, m, "Jump to bottom")
	_, _, paneX := m.msgArea()
	m, _ = mouse(m, paneX+1, y, tea.MouseActionPress)
	m, _ = mouse(m, paneX+1, y, tea.MouseActionRelease)
	if m.previewScroll != 20 {
		t.Errorf("previewScroll %d after a click beside the bar, want 20", m.previewScroll)
	}
}

func TestShiftArrowsJumpToTheEnds(t *testing.T) {
	m := selModel(stickyConv())
	r, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftUp})
	m = r.(model)
	if want := m.maxPreviewScroll(); want == 0 || m.previewScroll != want {
		t.Fatalf("previewScroll %d after Shift+↑, want the oldest message (%d)", m.previewScroll, want)
	}
	r, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftDown})
	m = r.(model)
	if m.previewScroll != 0 {
		t.Errorf("previewScroll %d after Shift+↓, want 0", m.previewScroll)
	}
	if !movesOnly(tea.KeyMsg{Type: tea.KeyShiftDown}) || !movesOnly(tea.KeyMsg{Type: tea.KeyShiftUp}) {
		t.Error("Shift+↑/↓ only scroll: they shouldn't re-sort the list")
	}
}

func TestJumpBarFitsThePane(t *testing.T) {
	for _, w := range []int{10, 20, 30, 80} {
		line := withJumpBar(strings.Repeat("x", w), w)
		if got := ansi.StringWidth(line); got != w {
			t.Errorf("width %d: bar line is %d wide", w, got)
		}
	}
	if jumpBarText(10) != "" {
		t.Error("a bar on a 10-column pane")
	}
}

// A tab drawn raw tears the screen: ansi.StringWidth counts it as no cell
// while the terminal jumps to the next tab stop, leaving stale text in the
// cells it skips and wrapping the row, which pushes every row under it down.
// Tool output pasted into a message (tab-separated columns) did exactly that.
func TestPreviewExpandsTabs(t *testing.T) {
	const width = 60
	text := "Ran it:\n    job-abc123\t1\t\t2026-01-02T03:04:05.678901Z\t2026-01-02T03:04:06.789012Z\n```\nfunc f() {\n\treturn\n}\n```"
	conv := transcript.Conversation{Messages: []transcript.Message{{Role: "assistant", Text: text}}}
	for _, l := range buildPreviewLines(conv, "", width) {
		if strings.Contains(l, "\t") {
			t.Errorf("preview line keeps a tab: %q", l)
		}
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("preview line is %d cells, wider than %d: %q", w, width, l)
		}
	}
	for _, l := range wrapUnder("a\tb", "  ", "", width) {
		if strings.Contains(l, "\t") {
			t.Errorf("wrapped line keeps a tab: %q", l)
		}
	}
}

func TestExpandTabs(t *testing.T) {
	for in, want := range map[string]string{
		"":            "",
		"no tabs":     "no tabs",
		"\tx":         "        x",
		"ab\tc":       "ab      c",
		"12345678\tc": "12345678        c",
		"a\n\tb":      "a\n        b",
		"日本\tx":       "日本    x", // wide runes take two cells each
		"a\t\tb":      "a               b",
	} {
		if got := expandTabs(in); got != want {
			t.Errorf("expandTabs(%q) = %q, want %q", in, got, want)
		}
	}
}

// clampFrame is the last line of defence: whatever drew a row, no tab
// reaches the terminal and no row is wider than it.
func TestClampFrameDropsTabs(t *testing.T) {
	out := clampFrame("ab\tcd\n"+strings.Repeat("x", 9)+"\ty", 10, 5)
	if strings.Contains(out, "\t") {
		t.Fatalf("a tab reached the frame: %q", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(l); w > 10 {
			t.Errorf("row is %d cells, wider than 10: %q", w, l)
		}
	}
}

func TestAccountLineOnlyForAnotherAccount(t *testing.T) {
	conv := transcript.Conversation{SessionID: "abc", Title: "fix login", Cwd: "/code/api", Size: 2048,
		Messages: []transcript.Message{{Role: "assistant", Text: "hello", Ts: "2026-09-11T10:00:00Z"}}}
	m := initialModel([]listItem{{conv: conv}}, "", nil)
	m.width, m.height = 140, 30
	m.headerCollapsed = false
	old := onDefaultLogin
	t.Cleanup(func() { onDefaultLogin = old })
	for _, onDefault := range []bool{true, false} {
		onDefaultLogin = func(transcript.Conversation) bool { return onDefault }
		got := strings.Contains(strip2(strings.Join(m.previewHeader(conv, ""), "\n")), "Account:")
		if got == onDefault {
			t.Errorf("on the default login %v: Account line shown %v", onDefault, got)
		}
	}
}

// A search that found a session by its name shows its whole conversation;
// one that found something said in it opens on the newest hit, and says so
// when you've scrolled it out of view.
func TestSearchShowsWhatItFound(t *testing.T) {
	var msgs []transcript.Message
	for i := range 60 {
		text := fmt.Sprintf("filler %d\nmore", i)
		if i == 10 || i == 30 {
			text = fmt.Sprintf("needle %d\nmore", i)
		}
		msgs = append(msgs, transcript.Message{Role: []string{"user", "assistant"}[i%2], Text: text, Ts: "2026-09-30T10:00:00Z"})
	}
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Cwd: "/p", Title: "prune-logs", Messages: msgs}}), "", nil)
	m.width, m.height = 100, 18
	search := func(q string) model {
		n := m
		n.textInput.SetValue("")
		for _, r := range q {
			n, _ = key(n, runes(string(r)))
		}
		return n
	}

	if joined := strip2(strings.Join(search("prune-logs").previewLines(), "\n")); strings.Contains(joined, "messages ...") || !strings.Contains(joined, "filler 25") {
		t.Errorf("found by its name, all of it is there:\n%s", joined)
	}

	n := search("needle")
	if v := strip2(n.View()); !strings.Contains(v, "▶ needle 30") || !strings.Contains(v, "hit 2/2") {
		t.Errorf("opens on the newest hit:\n%s", v)
	}
	n, _ = key(n, tea.KeyMsg{Type: tea.KeyShiftDown})
	if v := strip2(n.View()); !strings.Contains(v, "2 hits, none in view") {
		t.Errorf("scrolled away, it says no hit is in view, and stays there:\n%s", v)
	}
	n, _ = key(n, tea.KeyMsg{Type: tea.KeyCtrlBackslash})
	if v := strip2(n.View()); !strings.Contains(v, "▶ needle 30") {
		t.Errorf("^\\ goes to the one before:\n%s", v)
	}
}

// The name is the last thing the summary line cuts: the hint, the size and
// the model go first, and the details have what it had no room for.
func TestSummaryKeepsTheName(t *testing.T) {
	const name = "retry-policy-for-emails-that-bounce"
	conv := transcript.Conversation{SessionID: "s", Title: name, Cwd: "/code/payments-api", ActiveModel: "claude-opus-5-5", ContextTokens: 90000, Size: 2048,
		Messages: []transcript.Message{{Role: "assistant", Text: "x", Ts: "2026-09-11T10:00:00Z"}}}
	item := listItem{conv: conv}
	m := initialModel([]listItem{item}, "", nil)
	m.width, m.height, m.headerCollapsed = 120, 30, false
	first, rest, _ := strings.Cut(strip2(m.renderPreview(item, 20)), "\n")
	if !strings.Contains(first, name) || !strings.Contains(first, "9% ctx") || strings.Contains(first, "msgs") {
		t.Errorf("the whole name, the size giving way: %q", first)
	}
	if strings.Contains(rest, "Name:") || !strings.Contains(rest, "Size:    2KB · 1 msgs") {
		t.Errorf("the details have the size:\n%s", rest)
	}
	m.width = 80
	first, rest, _ = strings.Cut(strip2(m.renderPreview(item, 20)), "\n")
	if strings.Contains(first, name) || !strings.Contains(rest, "Name:    "+name) {
		t.Errorf("too narrow for the name, the details have it: %q\n%s", first, rest)
	}
}

func TestPreviewHitReuse(t *testing.T) {
	c := &previewCache{lines: []string{"▶ first", "second"}}
	first := c.hitsIn(c.lines)
	again := c.hitsIn(c.lines)
	if !slices.Equal(first, []int{0}) || &first[0] != &again[0] {
		t.Fatal("expected shared hit positions")
	}
	other := []string{"first", "▶ second"}
	if !slices.Equal(c.hitsIn(other), []int{1}) {
		t.Fatal("unrelated lines used cached hits")
	}
	c.drop("")
	c.lines = other
	if !slices.Equal(c.hitsIn(other), []int{1}) {
		t.Fatal("stale hits after drop")
	}
}

func BenchmarkPreviewHitReuse(b *testing.B) {
	c := &previewCache{lines: make([]string, 2000000)}
	for i := range c.lines {
		c.lines[i] = "     sample"
		if i%164 == 0 {
			c.lines[i] = "▶ sample"
		}
	}
	c.hitsIn(c.lines)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c.hitsIn(c.lines)
	}
}

func TestPlainPreviewAllocations(t *testing.T) {
	line := strings.Repeat("The server returned a response. ", 500)
	if n := testing.AllocsPerRun(10, func() {
		if inlineMarkdown(line) != line {
			t.Fatal("changed plain text")
		}
	}); n != 0 {
		t.Fatalf("plain text allocated %v times", n)
	}
}

func BenchmarkPlainPreview(b *testing.B) {
	line := strings.Repeat("The server returned a response. ", 500)
	b.ReportAllocs()
	for b.Loop() {
		bodyLines(line, "absent", 48)
	}
}

func TestPlainPreviewMatchesFormatter(t *testing.T) {
	for _, line := range []string{"", "A reply: [pending] 你好 🐦", "https://example.org", "[file](file:///demo)", "ccs://session/demo", "**bold**", "*italic*", "_word_", "~~strike~~", "`example`", "\033\x02"} {
		if got, want := inlineMarkdown(line), formatInlineMarkdown(line); got != want {
			t.Errorf("%q: got %q, want %q", line, got, want)
		}
	}
}

func TestMarkdownTableWideCells(t *testing.T) {
	rows := []string{"| Key | Value |", "|---|---|", "| 日本 | " + strings.Repeat("🐈", 40) + "END |"}
	lines := renderTable(rows, "", 24, "")
	var value strings.Builder
	for _, line := range lines[2:] {
		left, right, ok := strings.Cut(ansi.Strip(line), "│")
		value.WriteString(strings.TrimSpace(right))
		if !ok || ansi.StringWidth(left) != 5 || ansi.StringWidth(line) > 24 {
			t.Errorf("misaligned row %q", line)
		}
	}
	if value.String() != strings.Repeat("🐈", 40)+"END" {
		t.Fatalf("lost cell text: %s", value.String())
	}
}
