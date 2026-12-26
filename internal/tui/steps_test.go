package tui

import (
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// A finished turn and a running turn, both with prose before more tools.
func foldConv() transcript.Conversation {
	ts := "2026-10-01T10:00:00Z"
	return transcript.Conversation{SessionID: "fold", Title: "fix login",
		Messages: []transcript.Message{
			{Role: "user", Text: "fix the login flow", Ts: ts},
			{Role: "assistant", Text: "Looking at the code.", Ts: ts},
			{Role: "assistant", Text: "Found it, editing.", Ts: ts},
			{Role: "assistant", Text: "Done: the login flow works.", Ts: ts},
			{Role: "user", Text: "thanks, now the docs", Ts: ts},
			{Role: "assistant", Text: "Reading the docs.", Ts: ts},
		},
		Tools: []transcript.ToolUse{
			{At: 1, Name: "Bash", Arg: "ls src", Ts: ts},
			{At: 1, Name: "Read", Arg: "/src/login.go", Ts: ts},
			{At: 1, Name: "Edit", Arg: "/src/login.go", Ts: ts},
			{At: 4, Took: 6*time.Minute + 53*time.Second, Ts: ts},
			{At: 5, Name: "Shell", Arg: "pwd", Ts: ts},
			{At: 5, Name: "Bash", Arg: "grep -rn login docs", Ts: ts},
			{At: 6, Name: "Bash", Arg: "sed -n 1,10p README.md", Ts: ts},
		},
	}
}

func foldedText(conv transcript.Conversation, query string) string {
	return strip2(strings.Join(buildPreviewLines(conv, query, 80), "\n"))
}

func TestStepsFoldToPromptAndReply(t *testing.T) {
	conv := foldConv()
	all := foldedText(conv, "")
	for _, want := range []string{"Looking at the code.", "Bash(ls src)", "Reading the docs."} {
		if !strings.Contains(all, want) {
			t.Fatalf("unfolded, %q should show:\n%s", want, all)
		}
	}
	conv.FoldSteps = true
	got := foldedText(conv, "")
	for _, want := range []string{"❯ fix the login flow", "3 steps ›", "● Done: the login flow works.", "✻ 6m 53s",
		"❯ thanks, now the docs", "2 steps ›", "● Bash(sed -n 1,10p README.md)"} {
		if !strings.Contains(got, want) {
			t.Errorf("folded, %q should show:\n%s", want, got)
		}
	}
	for _, gone := range []string{"Bash(ls src)", "Read(", "Edit(", "grep -rn"} {
		if strings.Contains(got, gone) {
			t.Errorf("folded, %q should be hidden:\n%s", gone, got)
		}
	}
	for _, reply := range []string{"Looking at the code.", "Found it, editing.", "Reading the docs."} {
		if strings.Count(got, reply) != 1 {
			t.Errorf("expected %q once in %s", reply, got)
		}
	}
	if strings.Index(got, "3 steps ›") > strings.Index(got, "Done: the login") {
		t.Errorf("the fold line comes before the reply:\n%s", got)
	}
}

func TestOpeningOneFold(t *testing.T) {
	conv := foldConv()
	conv.FoldSteps = true
	var ids []int
	for _, l := range buildPreviewLines(conv, "", 80) {
		if id, ok := foldIn(l); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) != 2 {
		t.Fatalf("want a fold line per turn, got ids %v", ids)
	}
	conv.OpenSteps = map[int]bool{ids[0]: true}
	got := foldedText(conv, "")
	for _, want := range []string{"3 steps ⌄", "Looking at the code.", "Bash(ls src)", "2 steps ›"} {
		if !strings.Contains(got, want) {
			t.Errorf("first fold open: %q should show:\n%s", want, got)
		}
	}
	if strings.Contains(got, "grep -rn") {
		t.Errorf("only the opened fold shows its steps:\n%s", got)
	}
}

func TestSearchUnfoldsSteps(t *testing.T) {
	conv := foldConv()
	conv.FoldSteps = true
	got := foldedText(conv, "looking")
	if !strings.Contains(got, "Looking at the code.") || strings.Contains(got, "steps") {
		t.Errorf("a search shows its matches, unfolded:\n%s", got)
	}
}

func TestFoldKeepsTriggerAndSkipsSingleSteps(t *testing.T) {
	ts := "2026-10-01T10:00:00Z"
	conv := transcript.Conversation{SessionID: "n", FoldSteps: true,
		Messages: []transcript.Message{
			{Role: "user", Text: "one quick thing", Ts: ts},
			{Role: "assistant", Text: "Sure, checking.", Ts: ts},
			{Role: "assistant", Text: "It's fine.", Ts: ts},
			{Role: "user", Text: "<task-notification>build 42 finished</task-notification>", Ts: ts},
			{Role: "assistant", Text: "Checking the build.", Ts: ts},
			{Role: "assistant", Text: "Still checking.", Ts: ts},
			{Role: "assistant", Text: "The build passed.", Ts: ts},
		},
		Tools: []transcript.ToolUse{{At: 3, Took: time.Second, Ts: ts}, {At: 7, Took: time.Second, Ts: ts}},
	}
	got := foldedText(conv, "")
	if !strings.Contains(got, "Sure, checking.") || strings.Contains(got, "1 step ›") {
		t.Errorf("a single step isn't worth a fold line:\n%s", got)
	}
	for _, want := range []string{"build 42 finished", "Checking the build.", "Still checking.", "The build passed."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q should show (the note that started the turn stays):\n%s", want, got)
		}
	}
	if strings.Contains(got, " steps") {
		t.Errorf("prose alone should never fold:\n%s", got)
	}
}

func TestFoldedPreviewResumesAsItWouldBuild(t *testing.T) {
	parallelSeeds(t, 60, func(t *testing.T, seed uint64) {
		r := rand.New(rand.NewPCG(seed, 3))
		c := transcript.Conversation{SessionID: "s", FoldSteps: true}
		at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
		cache := &previewCache{}
		for step := range 40 {
			growing(r, &c, &at, 1+r.IntN(4))
			conv := c
			conv.Messages, conv.Tools, conv.PeerNotes = slices.Clone(c.Messages), slices.Clone(c.Tools), maps.Clone(c.PeerNotes)
			got := slices.Clone(cachedPreview(cache, conv, "", 80))
			want, stamps := buildPreview(conv, "", 80)
			if !slices.Equal(got, want) || !slices.Equal(cache.stamps, stamps) {
				t.Fatalf("seed %d step %d: resumed folded preview differs from a full build:\n%q\n%q", seed, step, got, want)
			}
		}
	})
}

func TestFoldedLazyPreviewMatchesWholeBuild(t *testing.T) {
	conv := lazyConv(1500, 7*time.Minute)
	conv.FoldSteps = true
	c := &previewCache{}
	cachedPreviewNeed(c, conv, "", 90, 10)
	if c.resume == nil || c.resume.from == 0 {
		t.Fatal("built whole, want a part at the end")
	}
	for need := 100; c.resume.from > 0; need += 300 {
		cachedPreviewNeed(c, conv, "", 90, need)
	}
	lines, stamps, _ := buildPreviewFrom(conv, "", 90, nil)
	if !slices.Equal(c.lines, lines) || !slices.Equal(c.stamps, stamps) {
		t.Fatalf("parts built back to the start differ from a whole build: %d lines, want %d", len(c.lines), len(lines))
	}
	if !strings.Contains(strings.Join(lines, "\n"), "steps") {
		t.Error("lazyConv's turns should fold")
	}
}

func TestStepsKeyAndClick(t *testing.T) {
	item := listItem{conv: foldConv()}
	m := initialModel([]listItem{item}, "", nil)
	m.width, m.height = 140, 40
	if strings.Contains(strip2(strings.Join(m.previewLines(), "\n")), "steps") {
		t.Fatal("initialModel shows every step")
	}
	m, _ = useSetting(m, "s")
	if !m.foldSteps || loadSettings().ShowSteps {
		t.Fatal("^T S should fold the steps and save it")
	}
	if !strings.Contains(strip2(strings.Join(m.previewLines(), "\n")), "3 steps ›") {
		t.Fatal("folded after ^T S")
	}
	for _, l := range m.visibleLinks() {
		if strings.HasPrefix(l.url, foldScheme) {
			t.Errorf("^O lists a fold line: %+v", l)
		}
	}

	// A click anywhere on a fold line opens it. The conversation fits the
	// pane, so its last line stays put and what opened pushes the line up.
	row := func() int {
		for i, l := range strings.Split(m.renderPreview(m.filtered[m.cursor], m.previewRenderHeight()), "\n") {
			if strings.Contains(strip2(l), "3 steps") {
				return i
			}
		}
		return -1
	}
	r := row()
	if r < 0 {
		t.Fatal("no fold line on screen")
	}
	_, _, top := m.listLayout()
	x := m.width - m.paneWidth() + 30 // past the line's text
	click := func() {
		m = m.handleMouse(tea.MouseMsg{X: x, Y: top + r, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		m = m.handleMouse(tea.MouseMsg{X: x, Y: top + r, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	}
	was := len(m.previewLines())
	click()
	got := strip2(strings.Join(m.previewLines(), "\n"))
	if !strings.Contains(got, "3 steps ⌄") || !strings.Contains(got, "Looking at the code.") {
		t.Fatalf("a click should open the fold:\n%s", got)
	}
	opened := len(m.previewLines()) - was
	if now := row(); now != r-opened {
		t.Errorf("the opened fold line went from row %d to %d, want up by %d", r, now, opened)
	}
	r = row()
	click()
	if strings.Contains(strip2(strings.Join(m.previewLines(), "\n")), "Bash(ls src)") {
		t.Error("a second click folds it again")
	}

	m, _ = useSetting(m, "s")
	if m.foldSteps || !loadSettings().ShowSteps {
		t.Error("^T S again shows every step, saved")
	}
}

func TestExpandedToolIndent(t *testing.T) {
	c := foldConv()
	c.FoldSteps = true
	c.Tools[0].Arg = strings.Repeat("x", 48)
	const width = 36
	closed := buildPreviewLines(c, "", width)
	for i, line := range closed {
		id, ok := foldIn(line)
		if !ok {
			continue
		}
		c.OpenSteps = map[int]bool{id: true}
		open := buildPreviewLines(c, "", width)
		if got, ok := foldIn(open[i]); !ok || got != id {
			t.Fatal("lost fold target")
		}
		body := strip2(strings.Join(open, "\n"))
		for _, want := range []string{"\n  3 steps ⌄", "\n    ● Bash(" + strings.Repeat("x", 24) + "\n      " + strings.Repeat("x", 24) + ")", "\n    ● Read(", "\n    ● Edit(", "\n● Looking at the code.", "\n● Done: the login flow works."} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q in %s", want, body)
			}
		}
		delete(c.OpenSteps, id)
		if !slices.Equal(closed, buildPreviewLines(c, "", width)) || strings.Contains(strings.Join(closed, ""), c.Tools[1].Arg) {
			t.Fatal("collapse did not restore hidden steps")
		}
		return
	}
	t.Fatal("missing fold")
}

func TestLiveToolIndent(t *testing.T) {
	c := foldConv()
	c.FoldSteps = true
	c.Tools[6].Arg = strings.Repeat("x", 48)
	const width = 36
	check := func() string {
		t.Helper()
		body := strip2(strings.Join(buildPreviewLines(c, "", width), "\n"))
		want := "\n    ● Bash(" + strings.Repeat("x", 24) + "\n      " + strings.Repeat("x", 24) + ")"
		if !strings.Contains(body, want) || !strings.Contains(body, "\n● Reading the docs.") {
			t.Fatalf("live tool or prose moved:\n%s", body)
		}
		return body
	}
	if !strings.Contains(check(), "2 steps ›") {
		t.Fatal("missing preceding fold")
	}
	c.Tools = c.Tools[6:]
	check() // first tool, below the fold threshold
	c.FoldSteps = false
	check()
}

func TestTimedSteps(t *testing.T) {
	c := foldConv()
	c.FoldSteps = true
	for i, sec := range []string{"10:00:10", "10:00:12", "16:00:10"} {
		c.Tools[i].Runtime = 10 * time.Second
		c.Tools[i].Ts = "2026-10-01T" + sec + "Z"
	}
	if got := foldedText(c, ""); !strings.Contains(got, "Worked for 22s over 3 steps ›") || !strings.Contains(got, "2 steps ›") {
		t.Fatal(got)
	}
	c.OpenSteps = map[int]bool{1: true}
	if got := foldedText(c, ""); !strings.Contains(got, "Worked for 22s over 3 steps ⌄") {
		t.Fatal(got)
	}
	for _, ts := range []string{"", "bad", "2026-10-01T09:00:00Z"} {
		c.Tools[1].Ts = ts
		if got := foldedText(c, ""); strings.Contains(got, "Worked for") {
			t.Fatal(got)
		}
	}
}
