package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// RecentLimits reads bounded tails for the CLI, which has no loaded session list.
// A rollout may have started long before this week's token counts.
func RecentLimits(now time.Time) *CodexLimits {
	var c Conversation
	for _, path := range CodexRollouts() {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) > 7*24*time.Hour || c.CodexLimits != nil && info.ModTime().Before(c.CodexLimits.At) {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		buf := make([]byte, min(info.Size(), 256<<10))
		n, _ := f.ReadAt(buf, info.Size()-int64(len(buf)))
		f.Close()
		for line := range bytes.SplitSeq(buf[:n], []byte("\n")) {
			if !bytes.Contains(line, []byte(`"rate_limits"`)) {
				continue
			}
			var rec struct {
				Timestamp, Type string
				Payload         codexPayload
			}
			if json.Unmarshal(line, &rec) != nil || rec.Type != "event_msg" || rec.Payload.Type != "token_count" {
				continue
			}
			if r := rec.Payload.RateLimits; r != nil && (r.ID == "codex" || r.ID == "") {
				c.recordLimits(rec.Timestamp, &rec.Payload)
			}
		}
	}
	return c.CodexLimits
}

func (r *CodexLimits) Active(now time.Time) *CodexLimits {
	if r == nil {
		return nil
	}
	a := &CodexLimits{At: r.At, Plan: r.Plan, Credits: r.Credits}
	for _, w := range r.Windows {
		if w.Reset > now.Unix() {
			a.Windows = append(a.Windows, w)
		}
	}
	return a
}

const GeminiUnknown = "Gemini not known · agy usage requires sign-in and may refresh it"

func (w CodexWindow) Span() string {
	switch {
	case w.Minutes == 10080:
		return "week"
	case w.Minutes%60 == 0:
		return fmt.Sprintf("%dh", w.Minutes/60)
	}
	return fmt.Sprintf("%dm", w.Minutes)
}

func (r *CodexLimits) Lines(now time.Time) []string {
	var lines []string
	if a := r.Active(now); a != nil {
		for _, w := range a.Windows {
			reset := time.Unix(w.Reset, 0)
			elapsed := 100 * (1 - reset.Sub(a.At).Minutes()/float64(w.Minutes))
			pace := ""
			if elapsed >= 0 {
				pace = fmt.Sprintf(" · %.0f%% of time elapsed", elapsed)
			}
			lines = append(lines, fmt.Sprintf("Codex %s · %g%% used · resets %s · %dm ago%s", w.Span(), *w.Used, reset.Format("Mon 15:04"), max(0, int(now.Sub(a.At).Minutes())), pace))
		}
	}
	if len(lines) == 0 {
		return []string{"Codex not known · no current reading"}
	}
	if r.Credits != nil {
		lines = append(lines, fmt.Sprintf("Codex %s · %g credits recorded", r.Plan, *r.Credits))
	}
	return lines
}

func (c *Conversation) recordLimits(ts string, p *codexPayload) {
	old := c.CodexLimits
	r := p.RateLimits
	c.noteCodexLimits(ts, r.Primary, r.Secondary)
	a := c.CodexLimits
	if old == a {
		return
	}
	if planRE.MatchString(r.PlanType) {
		a.Plan = r.PlanType
	}
	if r.Credits != nil {
		var n json.Number
		if json.Unmarshal(r.Credits.Balance, &n) == nil {
			if x, e := n.Float64(); e == nil && x >= 0 {
				a.Credits = &x
			}
		}
	}
}
