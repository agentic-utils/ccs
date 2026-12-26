package tui

import (
	"github.com/agentic-utils/ccs/internal/transcript"
	"strings"
	"testing"
	"time"
)

func TestAgentAllowancePriority(t *testing.T) {
	now := time.Now()
	p := 100.
	r := &transcript.CodexLimits{At: now, Windows: []transcript.CodexWindow{{Used: &p, Minutes: 10080, Reset: now.Unix() + 600}}}
	m := model{account: "demo@example.org", allowance: []allowanceLimit{{Kind: "session", Percent: 7}, {Kind: "weekly_all", Percent: 92}}, readings: agentReadings{codex: r, recent: map[string]bool{"agy": true}}, launchAgents: launchAgents, launchAgentIdx: 1, width: 190, launchStep: 2}
	wide := strip2(m.agentSummary(130))
	for _, s := range []string{"demo@example.org", "Claude week 92%", "Codex week 100% ends", "Gemini ?"} {
		if !strings.Contains(wide, s) {
			t.Fatal(wide)
		}
	}
	if got := strip2(m.agentSummary(14)); got != "Codex 100%" {
		t.Fatal(got)
	}
	if !strings.Contains(strip2(m.agentRow()), "Codex 100%") || !strings.Contains(m.launchLine(), "allowance used up") {
		t.Fatal(m.launchLine())
	}
	if r.Active(now.Add(time.Hour)).Windows != nil {
		t.Fatal("expired")
	}
}

func TestAllowanceBrowserRow(t *testing.T) {
	m := chatModel(t)
	m.account = "demo@example.org"
	m.allowance = []allowanceLimit{{Kind: "weekly_all", Percent: 99}}
	m.width = 80
	if _, _, ok := m.accountSpan(); ok {
		t.Fatal("hidden email remains clickable")
	}
	snap := m.webSnapshot(webSnapReq{force: true, topCols: 80})
	if !strings.Contains(strip2(strings.Join(snap.top, "\n")), "Claude week 99%") {
		t.Fatal(snap.top)
	}
}
