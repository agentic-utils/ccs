package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// The preview draws markdown as Claude Code's terminal does (checked against
// Claude Code 2.1.340's own output).

func TestBlockquoteHasABarAndItalics(t *testing.T) {
	text := "Before.\n\n> Hello there,\n>\n> This quoted paragraph is long enough that it has to wrap at least once or twice here.\n>\n> > A nested line."
	lines := renderBody(text, "", 40)
	var quote []string
	for _, l := range lines {
		if strings.Contains(l, "▎") {
			quote = append(quote, l)
		}
	}
	if len(quote) < 6 {
		t.Fatalf("expected the quote and its wrapped lines, got:\n%s", strings.Join(lines, "\n"))
	}
	for i, l := range quote {
		if !strings.HasPrefix(l, "  "+quoteBar[:len(quoteBar)-1]) {
			t.Errorf("quote line %d should start with the dim bar: %q", i, l)
		}
		if w := ansi.StringWidth(l); w > 40 {
			t.Errorf("quote line %d is %d wide, over 40: %q", i, w, l)
		}
	}
	plain := strings.Split(strip2(strings.Join(quote, "\n")), "\n")
	if plain[0] != "  ▎ Hello there," || plain[1] != "  ▎" {
		t.Errorf("a quote's text sits after its bar and a blank > line keeps the bar alone: %q", plain[:2])
	}
	if last := plain[len(plain)-1]; last != "  ▎ ▎ A nested line." {
		t.Errorf("a nested quote gets a bar a level: %q", last)
	}
	wrapped := 0
	for _, l := range plain[2 : len(plain)-2] {
		if strings.HasPrefix(l, "  ▎ ") && !strings.HasPrefix(l, "  ▎ This") {
			wrapped++
		}
	}
	if wrapped == 0 {
		t.Errorf("the bar should carry on down a wrapped line:\n%s", strings.Join(plain, "\n"))
	}
	if !strings.Contains(quote[0], "\033[3mHello there,") {
		t.Errorf("quoted text is italic: %q", quote[0])
	}
	// Italics in a quote stay italic to the end of the quote.
	if l := renderBody("> one *two* three", "", 80)[0]; strings.Contains(l, "\033[23m three") {
		t.Errorf("emphasis inside a quote shouldn't end the quote's italics: %q", l)
	}
	// A search hit inside a quote is still marked.
	if l := renderBody("> find the needle here", "needle", 80)[0]; !strings.Contains(l, "\033[43;30mneedle") {
		t.Errorf("a hit in a quote should be highlighted: %q", l)
	}
}

func TestInlineEmphasis(t *testing.T) {
	for in, want := range map[string]string{
		"*star* and _under_":  "\033[3mstar\033[23m and \033[3munder\033[23m",
		"~~gone~~ now":        "\033[9mgone\033[29m now",
		"***both***":          "\033[3m\033[1mboth\033[22m\033[23m",
		"**Label:** the text": "\033[1mLabel:\033[22m the text",
		"*a* *b*":             "\033[3ma\033[23m \033[3mb\033[23m",
	} {
		if got := inlineMarkdown(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{
		"snake_case_name and other_one",
		"2 * 3 * 4",
		"https://example.com/_path_/x",
		"*.go and *.md",
		"a_b_",
	} {
		if got := inlineMarkdown(in); strings.Contains(got, "\033[3m") {
			t.Errorf("%q should keep its markers, got %q", in, got)
		}
	}
	if got := inlineMarkdown("`a*b*c` and `_x_`"); strings.Contains(got, "\033[3m") || ansi.Strip(got) != "a*b*c and _x_" {
		t.Errorf("code spans keep their markers: %q", got)
	}
	if got := inlineMarkdown("`code`"); got != "\033[38;5;153mcode\033[39m" {
		t.Errorf("a code span is Claude Code's light blue: %q", got)
	}
	if got := inlineMarkdown("[notes.txt](file:///tmp/notes.txt)"); !strings.HasPrefix(got, "\033[94;4m") {
		t.Errorf("a link is blue and underlined: %q", got)
	}
}

func TestHeadingLevels(t *testing.T) {
	if l := renderBody("# One", "", 80)[0]; !strings.Contains(l, "\033[1;3;4mOne") {
		t.Errorf("a top heading is bold, italic and underlined: %q", l)
	}
	for _, in := range []string{"## Two", "### Three", "#### Four"} {
		l := renderBody(in, "", 80)[0]
		if !strings.Contains(l, "\033[1m") || strings.Contains(l, "4m") || strings.Contains(l, "#") {
			t.Errorf("%q is bold only: %q", in, l)
		}
	}
}

func TestListMarkersAndNesting(t *testing.T) {
	text := "* a\n+ b\n  - nested\n1. x\n   1. y\n   2. z\n2. w\n\nAfter.\n1. fresh"
	got := strings.Split(strip2(strings.Join(renderBody(text, "", 80), "\n")), "\n")
	want := []string{"  - a", "  - b", "    - nested", "  1. x", "     a. y", "     b. z", "  2. w", "  ", "  After.", "  1. fresh"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A wrapped nested item lines up under its own text.
	lines := strings.Split(strip2(strings.Join(renderBody("1. x\n   1. "+strings.Repeat("word ", 20), "", 40), "\n")), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[2], "        word") {
		t.Errorf("a wrapped nested item should hang under its text:\n%s", strings.Join(lines, "\n"))
	}
}

func TestTablesWithoutEdgePipes(t *testing.T) {
	plain := strip2(strings.Join(renderBody("Name | Size\n--- | ---\nalpha | 1\nbeta | 2\n\nafter", "", 80), "\n"))
	for _, want := range []string{"Name  │ Size", "alpha │ 1", "beta  │ 2", "after"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "--- | ---") {
		t.Errorf("the separator row shouldn't show:\n%s", plain)
	}
	// Prose with a pipe over a plain rule isn't a table.
	if plain := strip2(strings.Join(renderBody("a | b\n---", "", 80), "\n")); !strings.Contains(plain, "a | b") {
		t.Errorf("not a table:\n%s", plain)
	}
}

func TestDrawingsAreNotFolded(t *testing.T) {
	box := "```\n┌──────┐\n│ api  │\n└──┬───┘\n   │\n   ▼\n┌──────┐\n│ db   │\n└──────┘\n   ok\n```"
	ascii := "```text\n+-----+\n| api |\n+-----+\n   |\n   v\n+-----+\n| db  |\n+-----+\n done\n```"
	mermaid := "```mermaid\ngraph TD\nA-->B\nB-->C\nC-->D\nD-->E\nE-->F\nF-->G\nG-->H\n```"
	code := "```go\n" + strings.Repeat("x := 1\n", 12) + "```"
	conv := transcript.Conversation{Messages: []transcript.Message{{Role: "assistant", Text: box + "\n" + ascii + "\n" + mermaid + "\n" + code}}}
	plain := strip2(strings.Join(buildPreviewLines(conv, "", 100), "\n"))
	for _, want := range []string{"│ db   │", "| db  |", "G-->H", "▸ go · 12 lines"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in:\n%s", want, plain)
		}
	}
}
