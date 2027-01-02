package tui

import (
	"github.com/agentic-utils/ccs/internal/github"
	"strings"
	"testing"
)

const templateState = "<!-- codex-pull-request-review-summary -->\n<!-- codex-review-state:v1\n{\"privateState\":true}\n-->\n"

func TestPRPageHiddenMetadata(t *testing.T) {
	p := longPage(boardReady, 0, 1)
	p.Body = templateState + "A short change."
	p.Comments[0].Body = templateState + "<details>\n<summary>Checked</summary>\n\nWorks well.\n</details>"
	p.Reviews = []github.PRReview{{Author: "eve", State: "APPROVED", Body: templateState, At: "2026-01-01T10:00:00Z"}}
	raw := p.Comments[0].Body
	m := openPage(t, p, 190, 53)
	s := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	if s.screen == nil {
		t.Fatal("no PR view")
	}
	var web []string
	for _, part := range s.screen.page(webPartsSent{}).Parts {
		web = append(web, part.Lines...)
	}
	terminal := strip2(m.View())
	m = tap(t, m, runes("d"))
	s = m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
	for _, part := range s.screen.page(webPartsSent{}).Parts {
		web = append(web, part.Lines...)
	}
	terminal += strip2(m.View())
	m = tap(t, m, runes("d"))
	for _, v := range []string{terminal, strings.Join(web, "\n")} {
		for _, want := range []string{"A short change.", "Checked", "Works well.", "eve", "approved"} {
			if !strings.Contains(v, want) {
				t.Errorf("missing %q", want)
			}
		}
		for _, hidden := range []string{"privateState", "codex-review-state", "codex-pull-request", "<details>", "<summary>", "&lt;details", "&lt;summary"} {
			if strings.Contains(v, hidden) {
				t.Errorf("rendered metadata %q", hidden)
			}
		}
	}
	m.prScr.pane = true
	m.pageParts(m.prPaneWidth())
	m, _ = key(m, runes("c"))
	if r := m.prScr.review; r == nil || r.post.QuotePrefix != "> Checked Works well.\n\n@bob " {
		t.Errorf("wrong reply: %+v", r)
	}
	if p.Comments[0].Body != raw {
		t.Fatal("changed source")
	}
}

func TestPRThreadHiddenMetadata(t *testing.T) {
	th := said("one", "a.go", 2, templateState+"Rename this")
	th.Resolved = true
	m := threadsDiff(t, 190, 53, []github.PRFile{{Path: "a.go", Status: "modified", Patch: threadPatch}}, th)
	view := strip2(m.View())
	for _, v := range []string{view, strip2(strings.Join(commentLines(th, "", 90, true), "\n"))} {
		if !strings.Contains(v, "Rename this") || strings.Contains(v, "codex-") || strings.Contains(v, "privateState") {
			t.Error("metadata obscured thread")
		}
	}
}

func TestPRBodyTextLiterals(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"before<!-- hidden -->after", "beforeafter"},
		{"before <!-- a\nb -->after<!-- c -->", "before after"},
		{"<!-- a -->\r\n<!-- b -->\r\nvisible", "visible"},
		{"<!-- never finished\nstill relevant", "<!-- never finished\nstill relevant"},
		{"<details open>\n<summary>Results</summary>\n\nOne\n</details>", "Results\n\nOne"},
		{"`<!-- sample -->` <!-- hide -->", "`<!-- sample -->` "},
		{"``a ` <!-- sample -->``", "``a ` <!-- sample -->``"},
		{"\\<!-- literal -->", "\\<!-- literal -->"},
		{"    <!-- literal -->", "    <!-- literal -->"},
		{"\t<!-- literal -->", "\t<!-- literal -->"},
		{"hi <!--x-->héllo 世界", "hi héllo 世界"},
		{"<!-- only -->", ""},
		{"a\n\nb", "a\n\nb"},
		{"````html\n<!-- sample -->\n```\n<!-- example -->\n````\n<!-- hidden -->", "````html\n<!-- sample -->\n```\n<!-- example -->\n````"},
		{"~~~html\n<!-- sample -->\n~~~\n<!-- hidden -->", "~~~html\n<!-- sample -->\n~~~"},
	} {
		if got := prBodyText(tc.source); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.source, got, tc.want)
		}
	}
}
