package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/decisions"
)

func rowsText(rows []string) string { return strip2(strings.Join(rows, "\n")) }

func TestDecisionRows(t *testing.T) {
	now := time.Now()
	long := "hang on, " + strings.Repeat("the old printer goes back to the supplier ", 12)
	for _, c := range []struct {
		d    decisions.Decision
		want string
	}{
		{decisions.Decision{By: decisions.ByUser, At: now, Title: "Retries: 3", Question: "How many times should a failed import retry before it alerts anyone?", Options: []decisions.Option{{Label: "3", Chosen: true}, {Label: "5"}}},
			"  How many times should a failed import retry before it alerts anyone?\n    → 3"},
		{decisions.Decision{By: decisions.ByAgent, At: now, Session: "stock", Title: "Kept retries in the queue", Why: "It knows which failed"},
			"  Kept retries in the queue\n    It knows which failed · stock"},
		{decisions.Decision{By: decisions.ByAgent, At: now, Session: "stock", Title: "Kept retries in the queue", Options: []decisions.Option{{Label: "The queue", Chosen: true}, {Label: "The caller"}}},
			"  Kept retries in the queue\n    passed over: The caller · stock"},
		{decisions.Decision{By: decisions.ByAgent, At: now, Session: "stock", Title: "Kept for 30 days", Subject: "Checkout: how long carts are kept"},
			"  Checkout: how long carts are kept\n    → Kept for 30 days · stock"},
		{decisions.Decision{By: decisions.ByUser, At: now, Title: "Cache: Redis", ChangedBy: "x", Options: []decisions.Option{{Label: "Redis", Chosen: true}}},
			"  Cache: Redis\n    → changed · Redis"},
	} {
		if got := rowsText(decisionRows(c.d, drawDecision(c.d, 110), nil)); got != c.want {
			t.Errorf("got\n%s\nwant\n%s", got, c.want)
		}
	}
	for _, w := range []int{30, 72, 112} {
		d := decisions.Decision{By: decisions.ByUser, At: now, Title: "Printer", Question: "Which printer driver should the shops use from Monday, the old one or the new one that stops after a label?", Other: long}
		rows := decisionRows(d, drawDecision(d, w), nil)
		if r := drawDecision(d, w); len(r.answer) != 2 || !strings.HasSuffix(r.answer[1], "…") || len(r.subject) > 2 {
			t.Errorf("%d: a long answer takes two rows: %q", w, r)
		}
		for _, l := range rows {
			if ansi.StringWidth(l) > w {
				t.Errorf("%d: too wide: %q", w, strip2(l))
			}
		}
	}
}

// Days have a heading each, a group its own, and there's a gap between any
// two.
func TestDecLead(t *testing.T) {
	today, before := time.Now().Format("2006-01-02"), time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	for _, c := range []struct {
		got  []string
		want string
	}{
		{decLead(today, "", "", true), "Today|"},
		{decLead(today, today, "", false), ""},
		{decLead(before, today, "", false), "|Yesterday|"},
		{decLead(today, "", "worker · 2", false), "|worker · 2|Today|"},
	} {
		if got := strip2(strings.Join(c.got, "|")); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

// Every row of the layout belongs to one decision, over it or in it.
func TestDecLayoutItem(t *testing.T) {
	m := openDecs(t, decModel(t, decisions.Decision{ID: "old", Title: "An older choice", By: decisions.ByUser, At: time.Now().AddDate(0, 0, -3)}))
	m.decMove(1)
	l := m.decLayout()
	at := 0
	for i := range m.decs.shown {
		for line := -l.lead[i]; at < l.total && (i+1 == len(l.first) || at < l.first[i+1]-l.lead[i+1]); line++ {
			if gi, gl := l.item(at); gi != i || gl != line {
				t.Fatalf("row %d is %d's %d, not %d's %d", at, gi, gl, i, line)
			}
			at++
		}
	}
	if at != l.total {
		t.Errorf("%d rows of %d", at, l.total)
	}
}
