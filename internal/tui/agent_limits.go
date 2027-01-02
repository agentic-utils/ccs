package tui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

type agentReadings struct {
	codex *transcript.CodexLimits
}

func readingsOf(items []listItem) agentReadings {
	var a agentReadings
	for i := range items {
		c := &items[i].conv
		if r := c.CodexLimits; r != nil && (a.codex == nil || r.At.After(a.codex.At)) {
			a.codex = r
		}
	}
	return a
}

// Share the newest observation across session details, launcher and usage
// popup. A full usage report can include a rollout outside the search.
func (m model) codexReading() *transcript.CodexLimits {
	r := m.readings.codex
	if x := m.usage.report.Codex; x != nil && (r == nil || x.At.After(r.At)) {
		return x
	}
	return r
}

type agentGauge struct {
	p float64
}

func (m model) gauge(a launchAgent, now time.Time) agentGauge {
	g := agentGauge{p: -1}
	consider := func(p float64, end time.Time) {
		if p > g.p && (end.IsZero() || end.After(now)) {
			g.p = p
		}
	}
	switch a.id {
	case "claude":
		for _, l := range m.allowance {
			span := map[string]string{"session": "5h", "weekly_all": "week"}[l.Kind]
			if span != "" {
				end, _ := time.Parse(time.RFC3339, l.ResetsAt)
				consider(l.Percent, end)
			}
		}
	case transcript.KindCodex:
		if r := m.codexReading(); r != nil {
			for _, w := range r.Windows {
				if w.Used != nil {
					consider(*w.Used, time.Unix(w.Reset, 0))
				}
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

type usageLabels struct{ short, details string }

// Derive both labels from one account snapshot, including when the pane
// needs another layout pass to make room for the message time.
func (m model) sessionUsage(c transcript.Conversation) usageLabels {
	var labels usageLabels
	fullest := -1.0
	now := time.Now()
	var parts []string
	add := func(span string, p float64, end time.Time) {
		if span == "" || !end.IsZero() && !end.After(now) {
			return
		}
		pct := (agentGauge{p: p}).percent()
		if p > fullest {
			fullest = p
			labels.short = pct + " " + span
		}
		part := span + " " + pct
		if !end.IsZero() {
			part += " " + resetLabel(end.Format(time.RFC3339), now)
		}
		parts = append(parts, part)
	}
	switch c.Kind {
	case "", "claude":
		if m.allowanceKey == "" {
			return labels
		}
		o := sessions.ClaudeOwner(c)
		if !o.Known() || o.Account+"/"+o.Org != m.allowanceKey {
			return labels
		}
		if errors.Is(m.allowanceErr, errAllowanceLogin) {
			return usageLabels{details: "open Claude to see usage"}
		}
		for _, l := range m.allowance {
			end, _ := time.Parse(time.RFC3339, l.ResetsAt)
			add(map[string]string{"session": "5h", "weekly_all": "week"}[l.Kind], l.Percent, end)
		}
	case transcript.KindCodex:
		if r := m.codexReading(); r != nil {
			for _, w := range r.Windows {
				if w.Used != nil {
					add(w.Span(), *w.Used, time.Unix(w.Reset, 0))
				}
			}
		}
	}
	labels.details = strings.Join(parts, " · ")
	return labels
}
