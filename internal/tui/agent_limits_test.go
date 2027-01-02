package tui

import (
	"github.com/agentic-utils/ccs/internal/transcript"
	"strings"
	"testing"
	"time"
)

func TestLiveCodexLimitsStayInSync(t *testing.T) {
	m := chatModel(t)
	m.launchAgents, m.launchAgentIdx, m.launchStep = launchAgents, 1, 2
	now := time.Now().UTC()
	reading := func(at time.Time, p float64) *transcript.CodexLimits {
		return &transcript.CodexLimits{At: at, Windows: []transcript.CodexWindow{{Used: &p, Minutes: 10080, Reset: now.Unix() + 600}}}
	}
	i, _ := m.itemAt("live")
	c := m.items[i].conv
	c.Kind, c.ReadAt, c.CodexLimits = transcript.KindCodex, now, reading(now, 20)
	m.items[i].conv = c
	m.readings = readingsOf(m.items)
	m.openUsage()
	check := func(label, pct string, exhausted bool) {
		t.Helper()
		summary := m.sessionUsage(c).details
		popup := strip2(strings.Join(m.usageHead(116), "\n"))
		if !strings.Contains(strip2(summary), "week "+pct) || !strings.Contains(strip2(m.agentRow()), "Codex "+pct) || strings.Contains(m.launchLine(), "allowance used up") != exhausted || !strings.Contains(popup, pct+" used") {
			t.Errorf("%s: summary %q picker %q launch %q usage %q", label, strip2(summary), strip2(m.agentRow()), strip2(m.launchLine()), popup)
		}
	}
	check("initial", "20%", false)
	c.ReadAt = now.Add(time.Second)
	c.CodexLimits = reading(c.ReadAt, 100)
	m.applyLive([]transcript.Conversation{c})
	check("open usage during a live update", "100%", true)
	c.ReadAt = now.Add(-time.Second)
	c.CodexLimits = reading(now.Add(-time.Second), 19)
	m.applyLive([]transcript.Conversation{c})
	check("stale live tick", "100%", true)
	m.openUsage()
	check("reopen", "100%", true)
	c.ReadAt = now.Add(3 * time.Second)
	c.CodexLimits = reading(c.ReadAt, 3)
	m.applyRefresh(refreshMsg{items: buildItems([]transcript.Conversation{c})})
	check("refresh", "3%", false)
	m.usage.report.Codex = reading(c.ReadAt.Add(-time.Second), 47)
	check("delayed report", "3%", false)
	m.usage.report.Codex = reading(c.ReadAt.Add(time.Second), 97)
	check("newest in report", "97%", false)
}

func TestSummaryUsage(t *testing.T) {
	now := time.Now()
	m, _ := needsModel(t, &now)
	m.width = 190
	m, _ = chordT(m, "y")
	if !m.needsSession() {
		t.Fatal("expected a session in ^Y")
	}
	c := &m.filtered[m.cursor].conv
	c.Owner = transcript.Owner{Account: "a", Org: "org"}
	c.ContextTokens = 43000
	c.ActiveModel = "claude-opus-5-5"
	m.allowanceKey = "a/org"
	end := now.Add(time.Hour).Format(time.RFC3339)
	m.allowance = []allowanceLimit{{"weekly_all", 88, end}, {"session", 61, end}}
	for _, collapsed := range []bool{true, false} {
		m.headerCollapsed = collapsed
		snap := m.webSnapshot(webSnapReq{force: true, topCols: 190, paneCols: 140, listCols: 49, rows: 40})
		for _, s := range []string{m.View(), m.borrowHeaderLines(140)[0], strings.Join(snap.head, "\n")} {
			if !strings.Contains(strip2(s), "ctx · 88% week") {
				t.Errorf("missing usage in %.200s", strip2(s))
			}
		}
	}
	m.allowance[0].ResetsAt = now.Add(-time.Minute).Format(time.RFC3339)
	if s := strip2(m.sessionUsage(*c).short); s != "61% 5h" {
		t.Fatal(s)
	}
	for w := 35; w < 140; w++ {
		m.paneCols = w
		full := strip2(m.headerSummary(*c, "", ""))
		if strings.Contains(full, " msgs") && !strings.Contains(full, "61% 5h") {
			if !strings.Contains(full, "opus") || !strings.Contains(full, "ctx") {
				t.Fatal(full)
			}
			break
		}
		if w == 139 {
			t.Fatal("never dropped usage first")
		}
	}
	m.allowanceErr = errAllowanceLogin
	if m.sessionUsage(*c).short != "" {
		t.Fatal("expired login")
	}
	m.allowanceErr = nil
	for _, owner := range []transcript.Owner{{}, {Account: "a", Org: "other"}, {Account: "other", Org: "org"}} {
		c.Owner = owner
		if m.sessionUsage(*c).short != "" {
			t.Fatal("unmatched account")
		}
	}
}

func TestSummaryCodexWindows(t *testing.T) {
	m := chatModel(t)
	p, q := 61., 88.
	end := time.Now().Unix() + 3600
	m.readings.codex = &transcript.CodexLimits{Windows: []transcript.CodexWindow{{Minutes: 300, Used: &p, Reset: end}, {Minutes: 10080, Used: &q, Reset: end}}}
	c := transcript.Conversation{Kind: transcript.KindCodex}
	if s := strip2(m.sessionUsage(c).short); s != "88% week" {
		t.Fatal(s)
	}
	m.readings.codex.Windows[1].Reset = 1
	if s := strip2(m.sessionUsage(c).short); s != "61% 5h" {
		t.Fatal(s)
	}
	c.Kind = transcript.KindAgy
	if m.sessionUsage(c).short != "" {
		t.Fatal("Gemini")
	}
}
