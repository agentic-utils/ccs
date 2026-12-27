package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
)

func TestWebReplyToDrawnActivity(t *testing.T) {
	for _, mode := range []string{"unchanged", "same comment", "terminal moved", "other comment", "edited", "redrawn"} {
		t.Run(mode, func(t *testing.T) {
			stubReview(t, nil)
			m := openPage(t, longPage(boardReady, 20, 15), 190, 53)
			m = tap(t, m, keyRight)
			sc := m.prScr
			req := webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}
			seen := m.webSnapshot(req).screen.focus
			c := sc.web.cache
			if got := c.targets[sc.web.actCur].body; got != "remark 15" {
				t.Fatalf("initial comment %q", got)
			}
			switch mode {
			case "same comment":
				sc.web.actCur++
			case "terminal moved":
				sc.actCur = c.starts[1]
			case "other comment":
				sc.web.actCur = c.starts[1]
			case "edited", "redrawn":
				p := &m.prPages[sc.sel].page
				p.Comments[14].Body = "someone changed the comment"
				p.Fetched = p.Fetched.Add(time.Second)
				if mode == "redrawn" {
					m.webSnapshot(req)
				}
			}
			ok := mode == "unchanged" || mode == "same comment" || mode == "terminal moved"
			accepted := make(chan bool, 1)
			n, _ := m.Update(webKeyMsg{key: runes("c"), reader: "page", size: webSize{170, 50, 118, 42}, focus: seen, done: accepted})
			r := n.(model).prScr.review
			if len(accepted) == 0 || <-accepted != ok || (r != nil) != ok {
				quote := ""
				if r != nil {
					quote = r.post.QuotePrefix
				}
				t.Fatalf("want accepted %v, editor %v quote %q", ok, r != nil, quote)
			}
			if ok && !strings.Contains(r.post.QuotePrefix, "remark 15") {
				t.Errorf("wrong comment %q", r.post.QuotePrefix)
			}
		})
	}
}

func TestWebClickOnDrawnActivity(t *testing.T) {
	for _, mode := range []string{"unchanged", "narrower", "redrawn", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			p := longPage(boardReady, 4, 15)
			p.Comments[14].Body = strings.Repeat("first ", 33)
			m := openPage(t, p, 190, 53)
			sc := m.prScr
			req := webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}
			s := m.webSnapshot(req)
			msg := webClickMsg{part: partAct, i: -1, line: sc.web.cache.starts[1], focus: s.screen.focus, size: webSize{170, 50, 118, 42}}
			for i, part := range s.screen.parts {
				if part.name == partAct {
					msg.i = i
				}
			}
			if msg.i < 0 || sc.pane {
				t.Fatal("fixture needs an unfocused activity pane")
			}
			switch mode {
			case "replaced":
				p := &m.prPages[sc.sel].page
				p.Comments[14].Body = strings.Repeat("first ", 80)
				p.Fetched = p.Fetched.Add(time.Second)
			case "narrower", "redrawn":
				msg.size = webSize{100, 49, 49, 42}
				if mode == "redrawn" {
					req.topCols, req.listCols, req.paneCols = 100, 49, 49
					m.webSnapshot(req)
					msg.size = webSize{170, 50, 118, 42}
				}
			}
			n, _ := m.Update(msg)
			sc = n.(model).prScr
			if mode == "unchanged" {
				if !sc.pane || sc.web.cache.targets[sc.web.actCur].body != "remark 14" {
					t.Fatal("missed the unchanged comment")
				}
			} else if sc.pane || sc.web.actCur != 0 {
				t.Fatalf("stale click selected row %d on a changed page", sc.web.actCur)
			}
		})
	}
}

func TestWebCommentStaysOnDrawnCode(t *testing.T) {
	stubReview(t, nil)
	m := threadsDiff(t, 190, 53, []github.PRFile{{Path: "a.go", Patch: "@@ -0,0 +1,2 @@\n+first\n+second"}})
	req := webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}
	m.webSnapshot(req)
	sc := m.prScr
	sc.web.diffCur = 2
	seen := m.webSnapshot(req).screen.focus
	sc.web.diffCur = 3
	if sc.web.diffCache.targets[2].line != 1 || sc.web.diffCache.targets[3].line != 2 {
		t.Fatal("expected two lines")
	}
	msg := webKeyMsg{key: runes("c"), size: webSize{170, 50, 118, 42}, reader: "page", focus: seen}
	if m.webKeyMatches(msg) {
		t.Error("accepted a comment on the next line")
	}
	msg.key = runes("j")
	if !m.webKeyMatches(msg) {
		t.Error("broke repeated navigation before redraw")
	}
	msg.key = runes("c")
	msg.focus = m.webSnapshot(req).screen.focus
	if !m.webKeyMatches(msg) {
		t.Error("refused the new line after redraw")
	}
}
