package tui

import (
	"fmt"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/charmbracelet/x/ansi"
	"slices"
	"strings"
	"time"
)

type agentReadings struct {
	codex  *transcript.CodexLimits
	recent map[string]bool
}

func readingsOf(items []listItem) agentReadings {
	a := agentReadings{recent: map[string]bool{}}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	for i := range items {
		c := &items[i].conv
		if r := c.CodexLimits; r != nil && (a.codex == nil || r.At.After(a.codex.At)) {
			a.codex = r
		}
		kind := c.Kind
		if kind == "" {
			kind = "claude"
		}
		if !a.recent[kind] {
			if at, e := time.Parse(time.RFC3339, c.LastTimestamp); e == nil && at.After(cutoff) {
				a.recent[kind] = true
			}
		}
	}
	return a
}

type agentGauge struct {
	name, span, reset string
	p                 float64
}

func (m model) gauge(a launchAgent, now time.Time) agentGauge {
	g := agentGauge{name: a.label, p: -1}
	consider := func(span string, p float64, end time.Time) {
		if p > g.p && (end.IsZero() || end.After(now)) {
			g.p, g.span = p, span
			if !end.IsZero() {
				g.reset = resetLabel(end.Format(time.RFC3339), now)
			} else {
				g.reset = ""
			}
		}
	}
	switch a.id {
	case "claude":
		for _, l := range m.allowance {
			span := map[string]string{"session": "5h", "weekly_all": "week"}[l.Kind]
			if span != "" {
				end, _ := time.Parse(time.RFC3339, l.ResetsAt)
				consider(span, l.Percent, end)
			}
		}
	case transcript.KindCodex:
		if r := m.readings.codex; r != nil {
			for _, w := range r.Windows {
				consider(w.Span(), *w.Used, time.Unix(w.Reset, 0))
			}
		}
	}
	return g
}
func (g agentGauge) percent() string {
	if g.p < 0 {
		return "?"
	}
	code, flash := gaugeColour(g.p)
	if flash && time.Now().Unix()%2 == 1 {
		code = "2;31"
	}
	return fmt.Sprintf("\033[%sm%d%%\033[0m", code, int(g.p))
}
func (m model) agentSummary(room int) string {
	now := time.Now()
	var gs []agentGauge
	selected := "claude"
	if it := m.selectedItem(); it != nil && it.conv.Kind != "" {
		selected = it.conv.Kind
	}
	agents := m.installedAgents
	if agents == nil {
		agents = launchAgents
	}
	for _, a := range agents {
		g := m.gauge(a, now)
		if g.p < 0 && !m.readings.recent[a.id] && !(a.id == "claude" && m.account != "") && !(a.id == "agy" && m.geminiLogin != "") {
			continue
		}
		if a.id == selected {
			gs = append([]agentGauge{g}, gs...)
		} else {
			gs = append(gs, g)
		}
	}
	for level := 0; len(gs) > 0; level++ {
		var parts []string
		if level == 0 && m.account != "" {
			parts = append(parts, m.account)
		}
		for _, g := range gs {
			label := g.name
			if level < 3 && g.span != "" {
				label += " " + g.span
			}
			label += " " + g.percent()
			if level < 2 && g.p > 70 && g.reset != "" {
				label += " " + g.reset
			}
			parts = append(parts, label)
		}
		s := strings.Join(parts, " · ")
		if ansi.StringWidth(s) <= room || level >= 3 && len(gs) == 1 {
			return s
		}
		if level >= 3 {
			drop := len(gs) - 1
			for i := drop - 1; i >= 0; i-- {
				if gs[i].p < gs[drop].p {
					drop = i
				}
			}
			gs = slices.Delete(gs, drop, drop+1)
		}
	}
	return ""
}
