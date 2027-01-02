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
		summary := m.sessionUsage(c)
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
