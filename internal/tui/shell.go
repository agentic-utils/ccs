package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// A ! command run in a session's tab, drawn in the preview as Claude Code's
// terminal draws it: "! cmd" on the user's grey row, its output under a dim
// ⎿. Longer output shows its first shellShown lines and a line saying how
// many more, which a click opens (as a fold of steps, steps.go) and ^T S
// opens everywhere.

// shellShown is how many lines of a command's output show until opened.
const shellShown = 3

// bashSGR is bashColour as an escape, for the ! inside a painted row.
const bashSGR = "\033[1;38;2;253;93;177m"

// shellCommand is a ! command's row; mark is ▶ on a search match.
func shellCommand(cmd, query, mark string, width int) []string {
	lead := bashSGR + "!\033[22;39m "
	if mark == "▶" {
		lead = "\033[1m▶\033[22m " + lead
	}
	return userRows(wrapHanging(highlight(cmd, query), lead, "  ", "", width), width)
}

// shellOutput is its output: all of it when open, else its start. foldID is
// its place for a click, -1 when nothing is hidden anywhere (^T S, a search).
func shellOutput(run transcript.ShellRun, query, mark string, width, foldID int, open bool) []string {
	const indent = "     "
	first := "  \033[90m⎿\033[0m  "
	if mark == "▶" {
		first = "\033[1m▶\033[22m \033[90m⎿\033[0m  "
	}
	total := 0
	for _, s := range []string{run.Out, run.Err} {
		if s != "" {
			total += strings.Count(s, "\n") + 1
		}
	}
	left := total
	folds := foldID >= 0 && total > shellShown+1 // the line saying so takes the place of one
	if folds && !open {
		left = shellShown
	}
	var out []string
	add := func(text, style string) {
		if text == "" || left == 0 {
			return
		}
		lines := strings.Split(text, "\n")
		lines = lines[:min(left, len(lines))]
		left -= len(lines)
		text = strings.Join(lines, "\n")
		if r := []rune(text); len(r) > transcript.MaxMessageRunes {
			text = string(r[:transcript.MaxMessageRunes]) + fmt.Sprintf("\n… (%d more characters)", len(r)-transcript.MaxMessageRunes)
		}
		lead := indent
		if len(out) == 0 {
			lead = first
		}
		out = append(out, wrapHanging(highlight(text, query), lead, indent, style, width)...)
	}
	add(run.Out, "")
	add(run.Err, "\033[31m")
	if total == 0 {
		out = append(out, first+"\033[90m(no output)\033[0m")
	}
	if folds {
		label := strconv.Itoa(total-shellShown) + " more lines ›"
		if open {
			label = "show less ⌄"
		}
		out = append(out, foldMarker(foldID)+indent+"\033[90m"+label+"\033[0m")
	}
	if run.Exit != 0 {
		out = append(out, indent+"\033[31mexit "+strconv.Itoa(run.Exit)+"\033[0m")
	}
	return out
}
