package tui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestCodeBlocksAreColouredByLanguage(t *testing.T) {
	text := "```go\nfunc main() {\n\treturn \"hi\" // a note\n}\n```"
	out := renderBody(text, "", 100)
	joined := strings.Join(out, "\n")
	for _, want := range []string{"\033[35mfunc", "\033[32m\"hi\"", "\033[90m// a note"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	got := strings.Split(ansi.Strip(joined), "\n")
	want := []string{"  func main() {", "          return \"hi\" // a note", "  }"} // the tab drawn as spaces to its stop
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("colouring changed the text:\n%q\nwant\n%q", got, want)
	}
}

func TestDiffBlocksAreGreenAndRed(t *testing.T) {
	joined := strings.Join(renderBody("```diff\n@@ -1 +1 @@\n-old line\n+new line\n same\n```", "", 100), "\n")
	for _, want := range []string{"\033[31m-old line", "\033[32m+new line"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
}

func TestUnknownOrNoLanguageStaysOneColour(t *testing.T) {
	for _, lang := range []string{"", "nosuchlanguage", "text"} {
		joined := strings.Join(renderBody("```"+lang+"\nfunc x() {}\n```", "", 100), "\n")
		if !strings.Contains(joined, "\033[36mfunc x() {}") {
			t.Errorf("%q: want the plain cyan block, got %q", lang, joined)
		}
	}
}

func TestSearchHitInsideColouredCode(t *testing.T) {
	joined := strings.Join(renderBody("```go\nvar needle = 1\n```", "needle", 100), "\n")
	if !strings.Contains(joined, "\033[43;30mneedle\033[49;39m") {
		t.Errorf("the hit should be highlighted: %q", joined)
	}
	if strings.Contains(ansi.Strip(joined), "\x1b") || !strings.Contains(ansi.Strip(joined), "var needle = 1") {
		t.Errorf("text changed: %q", ansi.Strip(joined))
	}
}

// Each drawn line ends with its colour closed, so nothing bleeds onto the
// next line or the rest of the screen, wrapped lines included.
func TestCodeColourNeverBleeds(t *testing.T) {
	long := "```python\nx = \"" + strings.Repeat("a long string ", 20) + "\"  # comment " + strings.Repeat("word ", 10) + "\ny = 2\n```"
	out := renderBody(long, "", 50)
	if len(out) < 3 {
		t.Fatalf("expected the long line to wrap: %q", out)
	}
	fg := regexp.MustCompile(`\x1b\[(3[0-79]|9[0-7]|0)?m`)
	for i, l := range out {
		codes := fg.FindAllString(l, -1)
		if len(codes) == 0 {
			continue
		}
		if last := codes[len(codes)-1]; last != "\033[39m" && last != "\033[0m" && last != "\033[m" {
			t.Errorf("line %d ends with %q open: %q", i, last, l)
		}
	}
}

func TestCodeSpansAreMemoised(t *testing.T) {
	body := []string{"package main", "func main() {}"}
	a := codeSpans("go", body)
	b := codeSpans("go", body)
	if a == nil || &a[0] != &b[0] {
		t.Error("the same block should be lexed once")
	}
	if codeSpans("nosuchlanguage", body) != nil {
		t.Error("an unknown language has no spans")
	}
}

func TestDiagramsAreCutNotWrapped(t *testing.T) {
	wide := "┌" + strings.Repeat("─", 80) + "┐"
	text := "```\n" + wide + "\n│ api" + strings.Repeat(" ", 77) + "│\n└" + strings.Repeat("─", 80) + "┘\n```"
	out := renderBody(text, "", 40)
	if len(out) != 3 {
		t.Fatalf("a diagram's lines shouldn't wrap, got %d lines:\n%s", len(out), strings.Join(out, "\n"))
	}
	for _, l := range out {
		if w := ansi.StringWidth(l); w > 40 {
			t.Errorf("line wider than the pane (%d): %q", w, l)
		}
		if !strings.HasSuffix(ansi.Strip(l), "…") {
			t.Errorf("a cut line should end with …: %q", ansi.Strip(l))
		}
	}
	// Code is still wrapped.
	if out := renderBody("```go\nx := \""+strings.Repeat("y", 80)+"\"\n```", "", 40); len(out) < 2 {
		t.Errorf("a long code line should wrap: %q", out)
	}
}

func TestLooksLikeDrawing(t *testing.T) {
	box := []string{"+-----+", "| api |", "+-----+", "   |", "   v", "+-----+", "| db  |", "+-----+"}
	cases := []struct {
		lang string
		body []string
		want bool
	}{
		{"", box, true},
		{"text", box, true},
		{"go", box, false},
		{"mermaid", []string{"graph TD", "A --> B"}, true},
		{"", []string{"one line → another", "a", "b", "c", "d", "e", "f"}, false},
		{"", []string{"plain", "log", "lines"}, false},
	}
	for _, c := range cases {
		if got := looksLikeDrawing(c.lang, c.body); got != c.want {
			t.Errorf("looksLikeDrawing(%q, %q) = %v, want %v", c.lang, c.body, got, c.want)
		}
	}
}
