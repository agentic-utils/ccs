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

// Share the newest observation across the header, launcher and usage
// popup. A full usage report can include a rollout outside the search.
func (m model) codexReading() *transcript.CodexLimits {
	r := m.readings.codex
	if x := m.usage.report.Codex; x != nil && (r == nil || x.At.After(r.At)) {
		return x
	}
	return r
}

type agentGauge struct {
	name, span, reset, account string
	p                          float64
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
		g.account = m.account
		for _, l := range m.allowance {
			span := map[string]string{"session": "5h", "weekly_all": "week"}[l.Kind]
			if span != "" {
				end, _ := time.Parse(time.RFC3339, l.ResetsAt)
				consider(span, l.Percent, end)
			}
		}
	case transcript.KindCodex:
		if r := m.codexReading(); r != nil {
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

// agentSummary returns the rendered gauges and the Claude account's first
// cell within them (-1 when hidden).
func (m model) agentSummary(room int) (string, int) {
	now := time.Now()
	var gs []agentGauge
	firstDroppable := 0
	selected := "claude"
	it := m.selectedItem()
	if it != nil && it.conv.Kind != "" {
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
			if it != nil {
				firstDroppable = 1
			}
			gs = append([]agentGauge{g}, gs...)
		} else {
			gs = append(gs, g)
		}
	}
	for level := 0; len(gs) > 0; level++ {
		var parts []string
		offset := -1
		const sep = " · "
		for _, g := range gs {
			label := g.name
			if level == 0 && g.account != "" {
				offset = ansi.StringWidth(label + " ")
				if len(parts) > 0 {
					offset += ansi.StringWidth(strings.Join(parts, sep) + sep)
				}
				label += " " + g.account
			}
			if level < 3 && g.span != "" {
				label += " " + g.span
			}
			label += " " + g.percent()
			if level < 2 && g.p > 70 && g.reset != "" {
				label += " " + g.reset
			}
			parts = append(parts, label)
		}
		s := strings.Join(parts, sep)
		if ansi.StringWidth(s) <= room || level >= 3 && len(gs) == 1 {
			return s, offset
		}
		if level >= 3 {
			drop := len(gs) - 1 // keep the first gauge when it belongs to the selection
			for i := drop - 1; i >= firstDroppable; i-- {
				if gs[i].p < gs[drop].p {
					drop = i
				}
			}
			gs = slices.Delete(gs, drop, drop+1)
		}
	}
	return "", -1
}
