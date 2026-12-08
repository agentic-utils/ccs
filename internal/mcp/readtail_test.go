package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// tailProjects points the projects folder at a temp one and makes every
// transcript over a few hundred bytes count as big, read from the end in
// small windows.
func tailProjects(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldMin, oldWin, oldHead := transcript.GetProjectsDir, tailMin, tailWindow, headBytes
	transcript.GetProjectsDir = func() string { return dir }
	tailMin, tailWindow, headBytes = 512, 1024, 4096
	t.Cleanup(func() { transcript.GetProjectsDir, tailMin, tailWindow, headBytes = oldDir, oldMin, oldWin, oldHead })
	return dir
}

// writeTailTranscript writes a made-up Claude Code transcript of turns
// turns, each a prompt, a Bash call with bulky output and a reply, with an
// AskUserQuestion and its answer in the last turn but one.
func writeTailTranscript(t *testing.T, dir, id string, turns int) string {
	t.Helper()
	var lines []string
	add := func(v map[string]any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	ts := func(turn, step int) string {
		return fmt.Sprintf("2026-11-%02dT10:%02d:%02dZ", 1+turn/50, turn%50, step)
	}
	bulk := strings.Repeat("made-up output line\n", 30)
	for i := range turns {
		add(map[string]any{"type": "user", "cwd": "/code/demo", "timestamp": ts(i, 0),
			"message": map[string]any{"role": "user", "content": fmt.Sprintf("prompt %d: tidy the widget module", i)}})
		add(map[string]any{"type": "assistant", "timestamp": ts(i, 1), "message": map[string]any{"id": fmt.Sprintf("m%d", i), "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("looking at part %d", i)},
				map[string]any{"type": "tool_use", "id": fmt.Sprintf("t%d", i), "name": "Bash", "input": map[string]any{"command": "ls"}}}}})
		add(map[string]any{"type": "user", "timestamp": ts(i, 2), "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprintf("t%d", i), "content": bulk}}}})
		if i == turns-2 {
			add(map[string]any{"type": "assistant", "timestamp": ts(i, 3), "message": map[string]any{"id": "mq", "role": "assistant",
				"content": []any{map[string]any{"type": "tool_use", "id": "q1", "name": "AskUserQuestion", "input": map[string]any{"questions": []any{
					map[string]any{"question": "Ship the widget?", "multiSelect": false, "options": []any{map[string]any{"label": "Ship"}, map[string]any{"label": "Hold"}}}}}}}}})
			add(map[string]any{"type": "user", "timestamp": ts(i, 4), "toolUseResult": map[string]any{"answers": map[string]any{"Ship the widget?": "Ship"}},
				"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "q1", "content": `User has answered your questions: "Ship the widget?"="Ship"`}}}})
		}
		add(map[string]any{"type": "assistant", "timestamp": ts(i, 5), "message": map[string]any{"id": fmt.Sprintf("r%d", i), "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("done with part %d", i)}}}})
	}
	proj := filepath.Join(dir, "-code-demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(proj, id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var entryNumber = regexp.MustCompile(`(?m)^\[-?\d+\] `)

// entriesOf is a read_session answer's entries with their numbers taken off.
func entriesOf(t *testing.T, text string) []string {
	t.Helper()
	parts := entryNumber.Split(text, -1)
	if len(parts) < 2 {
		t.Fatalf("no entries in:\n%s", text)
	}
	return parts[1:]
}

func TestReadTailMatchesWholeRead(t *testing.T) {
	dir := tailProjects(t)
	const id = "feed0000-1111-4222-8333-444455556666"
	p := writeTailTranscript(t, dir, id, 60)
	whole, err := transcript.ParseConversationFile(p, time.Time{}, 0)
	if err != nil || whole == nil {
		t.Fatalf("parse: %v", err)
	}
	for _, c := range []struct{ offset, limit int }{{-1, 40}, {-3, 40}, {-8, 3}, {-40, 40}, {-25, 10}} {
		text, ok, err := readTail(id, "", c.offset, c.limit)
		if err != nil || !ok {
			t.Fatalf("offset %d: ok %v err %v", c.offset, ok, err)
		}
		want, err := mcpRead([]transcript.Conversation{*whole}, id, "", c.offset, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		got, exp := entriesOf(t, text), entriesOf(t, want)
		if strings.Join(got, "") != strings.Join(exp, "") {
			t.Errorf("offset %d limit %d: from the end\n%s\nwhole\n%s", c.offset, c.limit, text, want)
		}
		if !strings.Contains(text, fmt.Sprintf("[%d] ", c.offset)) {
			t.Errorf("offset %d: entries should be numbered back from the end:\n%s", c.offset, text)
		}
		if !strings.Contains(text, fmt.Sprintf("older with offset=%d", c.offset-c.limit)) {
			t.Errorf("offset %d: should say how to read older entries:\n%s", c.offset, text)
		}
	}
	text, _, _ := readTail(id, "", -6, 40)
	for _, want := range []string{"Claude asks (AskUserQuestion)", "Ship the widget?", "User answered", "transcript ", "prompt 0: tidy the widget module"} {
		if !strings.Contains(text, want) {
			t.Errorf("read from the end lacks %q:\n%s", want, text)
		}
	}
	if text, _, _ := readTail(id, "", -6, 2); !strings.Contains(text, "newer with offset=-4") {
		t.Errorf("a page short of the newest should say how to read newer:\n%s", text)
	}
}

func TestReadTailOnlyWhenItApplies(t *testing.T) {
	dir := tailProjects(t)
	const id = "feed0000-1111-4222-8333-444455557777"
	writeTailTranscript(t, dir, id, 60)
	for name, c := range map[string]struct {
		query  string
		offset int
	}{"a query": {"widget", -5}, "from the start": {"", 0}, "past the start": {"", 5}} {
		if _, ok, _ := readTail(id, c.query, c.offset, 40); ok {
			t.Errorf("%s: should be read whole", name)
		}
	}
	if _, ok, _ := readTail(id, "", -100000, 40); ok {
		t.Error("a window that takes in the whole file should be read whole")
	}
	if _, ok, _ := readTail("feed0000-nope", "", -5, 40); ok {
		t.Error("an unknown session isn't read from the end")
	}
	tailMin = 1 << 30
	if _, ok, _ := readTail(id, "", -5, 40); ok {
		t.Error("a transcript under tailMin should be read whole")
	}
}

func TestReadTailByPrefix(t *testing.T) {
	dir := tailProjects(t)
	writeTailTranscript(t, dir, "feed0000-1111-4222-8333-444455558888", 40)
	if text, ok, err := readTail("feed0000-1111", "", -2, 40); !ok || err != nil || !strings.Contains(text, "done with part 39") {
		t.Errorf("a unique prefix should be read from the end: ok %v err %v\n%s", ok, err, text)
	}
}

func TestLoadOne(t *testing.T) {
	dir := tailProjects(t)
	writeTailTranscript(t, dir, "abcd0000-1111-4222-8333-444455556666", 3)
	writeTailTranscript(t, dir, "abce0000-1111-4222-8333-444455556666", 3)
	writeTailTranscript(t, dir, "abc", 2) // an id that's also a prefix of the others
	cases := map[string][]string{
		"abcd":                                 {"abcd0000-1111-4222-8333-444455556666"},
		"abcd0000-1111-4222-8333-444455556666": {"abcd0000-1111-4222-8333-444455556666"},
		"abc":                                  {"abc"},
		"ab":                                   {"abc", "abcd0000-1111-4222-8333-444455556666", "abce0000-1111-4222-8333-444455556666"},
		"zz":                                   nil,
	}
	for id, want := range cases {
		convs, err := loadOne(id)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range convs {
			got = append(got, c.SessionID)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("loadOne(%q) = %v, want %v", id, got, want)
		}
		if len(want) == 1 && len(convs[0].Messages) == 0 {
			t.Errorf("loadOne(%q) should parse its one session", id)
		}
	}
}

func TestCallReadSessionLoadsOne(t *testing.T) {
	dir := tailProjects(t)
	writeTailTranscript(t, dir, "beef0000-1111-4222-8333-444455556666", 60)
	writeTailTranscript(t, dir, "beef0001-1111-4222-8333-444455556666", 2)
	old := LoadOne
	LoadOne = loadOne
	t.Cleanup(func() { LoadOne = old })
	scanned := func() ([]transcript.Conversation, error) {
		t.Error("read_session shouldn't scan every session")
		return nil, nil
	}
	call := func(args string) (string, error) {
		return Call("read_session", json.RawMessage(args), scanned)
	}
	if text, err := call(`{"session_id":"beef0000","offset":-2}`); err != nil || !strings.Contains(text, "[-1] ") || !strings.Contains(text, "done with part 59") {
		t.Errorf("newest messages from the end: %v\n%s", err, text)
	}
	if text, err := call(`{"session_id":"beef0000","limit":2}`); err != nil || !strings.Contains(text, "messages 1-2 of ") || !strings.Contains(text, "prompt 0") {
		t.Errorf("from the start, parsed whole: %v\n%s", err, text)
	}
	if _, err := call(`{"session_id":"beef"}`); err == nil || !strings.Contains(err.Error(), "matches 2 sessions") {
		t.Errorf("an ambiguous prefix should say so, got %v", err)
	}
	if _, err := call(`{"session_id":"dead"}`); err == nil || !strings.Contains(err.Error(), `no session "dead"`) {
		t.Errorf("an unknown id should say so, got %v", err)
	}
}

func TestParseRangeStartsAtAWholeLine(t *testing.T) {
	dir := tailProjects(t)
	p := writeTailTranscript(t, dir, "cafe0000-1111-4222-8333-444455556666", 10)
	data, _ := os.ReadFile(p)
	whole, _ := transcript.ParseConversationFile(p, time.Time{}, 0)
	// Every cut point, inside a line or on its first byte, gives the
	// messages of the lines that start at or after it.
	for _, from := range []int64{1, 50, int64(len(data)) / 2, int64(strings.LastIndexByte(strings.TrimSuffix(string(data), "\n"), '\n')) - 5} {
		c, err := transcript.ParseRange(p, from, 0)
		if err != nil {
			t.Fatal(err)
		}
		if c == nil || len(c.Messages) == 0 {
			t.Fatalf("from %d: no messages", from)
		}
		last := c.Messages[len(c.Messages)-1]
		if last.Text != whole.Messages[len(whole.Messages)-1].Text {
			t.Errorf("from %d: last message %q", from, last.Text)
		}
		if len(c.Messages) >= len(whole.Messages) {
			t.Errorf("from %d: %d messages, the whole file has %d", from, len(c.Messages), len(whole.Messages))
		}
	}
	nl := int64(strings.IndexByte(string(data), '\n'))
	c, _ := transcript.ParseRange(p, nl+1, 0)
	if c == nil || c.Messages[0].Text != whole.Messages[1].Text {
		t.Errorf("a range starting on a line's first byte should keep that line")
	}
	head, _ := transcript.ParseRange(p, 0, nl+10)
	if head == nil || len(head.Messages) != 1 || head.Messages[0].Text != whole.Messages[0].Text {
		t.Errorf("a range ending inside a line shouldn't apply it")
	}
}
