package tui

import (
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"
	"time"
)

func TestAgentAllowancePriority(t *testing.T) {
	now := time.Now()
	p := 100.
	r := &transcript.CodexLimits{At: now, Windows: []transcript.CodexWindow{{Used: &p, Minutes: 10080, Reset: now.Unix() + 600}}}
	m := model{account: "demo@example.org", allowance: []allowanceLimit{{Kind: "session", Percent: 7}, {Kind: "weekly_all", Percent: 92}}, readings: agentReadings{codex: r, recent: map[string]bool{"agy": true}}, launchAgents: launchAgents, launchAgentIdx: 1, width: 190, launchStep: 2}
	summary, _ := m.agentSummary(130)
	wide := strip2(summary)
	for _, s := range []string{"Claude demo@example.org week 92%", "Codex week 100% ends", "Gemini ?"} {
		if !strings.Contains(wide, s) {
			t.Fatal(wide)
		}
	}
	summary, _ = m.agentSummary(14)
	if got := strip2(summary); got != "Codex 100%" {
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

func TestClaudeGauge(t *testing.T) {
	m := chatModel(t)
	old := cswapPath
	cswapPath = func() string { return "fake-cswap" }
	t.Cleanup(func() { cswapPath = old })
	m.width = 190
	m.filtered[m.cursor].conv.Kind = transcript.KindCodex
	m.textInput.SetValue("東京")
	m.account = "demo@example.org [東京]"
	m.allowance = []allowanceLimit{{Kind: "weekly_all", Percent: 99}}
	p := 2.
	m.readings = agentReadings{codex: &transcript.CodexLimits{Windows: []transcript.CodexWindow{{Used: &p, Minutes: 10080, Reset: time.Now().Unix() + 600}}}, recent: map[string]bool{"agy": true}}
	snap := m.webSnapshot(webSnapReq{force: true, topCols: m.width})
	row := strip2(snap.top[1])
	if !strings.Contains(row, "Codex week 2% · Claude "+m.account+" week 99% · Gemini ?") {
		t.Fatal(row)
	}
	before, _, _ := strings.Cut(row, m.account)
	start := ansi.StringWidth(before)
	end := start + ansi.StringWidth(m.account)
	if snap.acct != [2]int{start, end} {
		t.Fatal(snap.acct, start, end)
	}
	for _, x := range []int{start - 1, start, end - 1, end} {
		if got := m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonLeft, Y: 1, X: x}).acctOpen; got != (x >= start && x < end) {
			t.Fatalf("column %d opened %v", x, got)
		}
	}
	for room, want := range map[int]string{45: "Codex week 2% · Claude week 99% · Gemini ?", 10: "Codex 2%"} {
		got, pos := m.agentSummary(room)
		if strip2(got) != want || pos != -1 {
			t.Fatal(got, pos)
		}
	}
	if s := m.webSnapshot(webSnapReq{force: true, topCols: 99}); s.acct != [2]int{} {
		t.Fatal(s.acct)
	}
	m.installedAgents = launchAgents[1:]
	if _, _, ok := m.accountSpan(); ok {
		t.Fatal("account without Claude")
	}
}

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
		summary, _ := m.agentSummary(160)
		popup := strip2(strings.Join(m.usageHead(116), "\n"))
		if !strings.Contains(strip2(summary), "Codex week "+pct) || !strings.Contains(strip2(m.agentRow()), "Codex "+pct) || strings.Contains(m.launchLine(), "allowance used up") != exhausted || !strings.Contains(popup, pct+" used") {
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
