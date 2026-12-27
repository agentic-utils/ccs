package mcp

import (
	"context"
	"maps"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A short gap between two Codex turns can fit entirely between ordinary
// watcher ticks. Look for it without running the event, nudge or scorecard
// passes early. In particular an extra miss must not end a session.
func watchReap(rows []TriageRow, convs []transcript.Conversation, o github.SessionTickOpts) {
	waiting := make(map[string]string)
	reapScan{waiting: waiting, stopping: o.Stopping}.start(rows, o.ReapAfter, o.Now)
	if len(waiting) == 0 || o.Stopping() {
		return
	}
	probe := reapWake(rows, convs, waiting, func(ctx context.Context, only map[string]string) {
		if o.Stopping() {
			return
		}
		live := freshReapSessions()
		convs := liveConversations(live)
		now := time.Now()
		fresh := triageRows(convs, live, now, o.StallAfter, false)
		if ctx.Err() != nil || o.Stopping() {
			return
		}
		reapScan{only: only, stopping: func() bool { return ctx.Err() != nil || o.Stopping() }}.start(fresh, o.ReapAfter, now)
	})
	if probe != nil {
		o.ArmReap(probe)
	}
}

const reapProbeBatch = 8

// One entry per busy parent. Keep only ids and paths from the original
// scan. CodexStat reads appended records and avoids a rollout search.
// An idle hint never authorises a close. Recheck each parent once using
// a fresh scan, even if several of its children were waiting.
func reapWake(rows []TriageRow, convs []transcript.Conversation, waiting map[string]string, recheck func(context.Context, map[string]string)) github.ReapProbe {
	type parent struct {
		path     string
		children map[string]string
	}
	busy := map[string]*parent{}
	for _, r := range rows {
		if r.Kind == transcript.KindCodex && r.Status == "busy" && r.Session != "" && !r.copies {
			busy[r.Session] = &parent{}
		}
	}
	for child, id := range waiting {
		if p := busy[id]; p != nil {
			if p.children == nil {
				p.children = make(map[string]string)
			}
			p.children[child] = id
		}
	}
	var pending []*parent
	for _, c := range convs {
		p := busy[c.SessionID]
		if p != nil && p.children != nil && p.path == "" && c.FilePath != "" && c.Kind == transcript.KindCodex {
			p.path = c.FilePath
			pending = append(pending, p)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	return func(ctx context.Context) bool {
		var awake map[string]string
		for range min(reapProbeBatch, len(pending)) {
			if ctx.Err() != nil {
				return false
			}
			p := pending[0]
			pending = pending[1:]
			if sessions.CodexStat(p.path).Status != "idle" {
				pending = append(pending, p)
				continue
			}
			if awake == nil {
				awake = make(map[string]string)
			}
			maps.Copy(awake, p.children)
		}
		if len(awake) > 0 && ctx.Err() == nil {
			recheck(ctx, awake)
		}
		return len(pending) > 0 && ctx.Err() == nil
	}
}
