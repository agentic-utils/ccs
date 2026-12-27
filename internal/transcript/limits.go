package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"time"
)

const (
	limitBlock = 256 << 10
	// Cap the extra work across the whole history, even if no file has a
	// reading. Each candidate still gets its original fast tail.
	limitLookback = 8 << 20
)

// RecentLimits reads bounded tails for the CLI, which has no loaded session list.
// A rollout may have started long before this week's token counts.
func RecentLimits(now time.Time) *CodexLimits {
	type file struct {
		path string
		size int64
		mod  time.Time
	}
	var files []file
	for _, path := range CodexRollouts() {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) > 7*24*time.Hour {
			continue
		}
		files = append(files, file{path, info.Size(), info.ModTime()})
	}
	// A resumed session may have the oldest filename and the newest usage.
	sort.SliceStable(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	s := limitScan{left: limitLookback}
	var best *CodexLimits
	var unknown time.Time
	for _, v := range files {
		if best != nil && v.mod.Before(best.At) {
			break
		}
		f, err := os.Open(v.path)
		if err != nil {
			continue
		}
		got, ok := s.read(f, v.size)
		f.Close()
		if !ok && unknown.IsZero() {
			unknown = v.mod
		}
		if got != nil && (best == nil || !got.At.Before(best.At)) {
			best = got
		}
	}
	// Do not present an older percentage as current if a newer, truncated
	// file could still supersede it.
	if best != nil && !unknown.Before(best.At) {
		return nil
	}
	return best
}

type limitScan struct {
	buf  []byte
	left int64
}

// read returns the newest valid reading in the first block with any.
// The second half of buf keeps the head of a split line. Skip a tool
// result spanning a whole block without retaining it or parsing fragments.
// The bool is false when we ran out of data or budget before an answer.
func (s *limitScan) read(r io.ReaderAt, size int64) (*CodexLimits, bool) {
	if s.buf == nil {
		s.buf = make([]byte, 2*limitBlock)
	}
	tail, skip := 0, false
	for end := size; end > 0; {
		n := min(end, int64(limitBlock))
		if end < size {
			if n > s.left {
				return nil, false
			}
			s.left -= n
		}
		end -= n
		chunk := s.buf[limitBlock-n : limitBlock]
		if got, _ := r.ReadAt(chunk, end); got != len(chunk) {
			return nil, false
		}
		start := 0
		if end > 0 {
			start = bytes.IndexByte(chunk, '\n') + 1
			if start == 0 {
				skip = true
				tail = 0
				continue
			}
		}
		complete := chunk[start:]
		if skip {
			complete = complete[:bytes.LastIndexByte(complete, '\n')+1]
			skip = false
		} else {
			complete = complete[:len(complete)+tail]
		}
		if result := limitsInBlock(complete); result != nil {
			return result, true
		}
		tail = copy(s.buf[limitBlock:], chunk[:max(0, start-1)])
	}
	return nil, true
}

func limitsInBlock(buf []byte) *CodexLimits {
	var c Conversation
	for line := range bytes.SplitSeq(buf, []byte("\n")) {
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
