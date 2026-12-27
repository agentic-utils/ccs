package mcp

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Only the first turn appended after the snapshot can answer the notice.
// The final message is the handover itself. The watcher delivers it, so
// success doesn't depend on recognising an agent's claim to have sent it.
func wrapResult(data []byte, notice, mark string) (string, error) {
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return "", nil
	}
	var turn, answer string
	var received, userItem bool
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var rec transcript.CodexRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			return "", cancelled("malformed rollout record")
		}
		if rec.Type == "response_item" {
			var item struct {
				Type, Role string
				Content    []struct{ Text string }
			}
			if json.Unmarshal(rec.Payload, &item) != nil {
				return "", cancelled("malformed response item")
			}
			if item.Type == "message" && item.Role == "user" {
				for _, part := range item.Content {
					if transcript.CodexHarness(part.Text) {
						continue
					}
					if turn == "" || userItem || strings.TrimSpace(part.Text) != notice {
						return "", cancelled("unexpected user input")
					}
					userItem = true
				}
			}
		}
		if rec.Type != "event_msg" {
			if answer != "" {
				return "", cancelled("activity after completion")
			}
			continue
		}
		var e struct {
			Type, Message string
			Turn          string `json:"turn_id"`
			Last          string `json:"last_agent_message"`
		}
		if json.Unmarshal(rec.Payload, &e) != nil {
			return "", cancelled("malformed event")
		}
		if answer != "" && e.Type != "token_count" {
			return "", cancelled("event after completion")
		}
		switch e.Type {
		case "task_started":
			if turn != "" || e.Turn == "" {
				return "", cancelled("unexpected handover turn")
			}
			turn = e.Turn
		case "user_message":
			if turn == "" || received || strings.TrimSpace(e.Message) != notice {
				return "", cancelled("unexpected user message")
			}
			received = true
		case "turn_aborted", "error", "task_failed", "shutdown_complete":
			return "", cancelled("handover interrupted")
		case "task_complete":
			body, ok := strings.CutPrefix(e.Last, mark+" ")
			if !(received || userItem) || turn != e.Turn || !ok || strings.TrimSpace(body) == "" {
				return "", cancelled("unconfirmed handover reply")
			}
			answer = body
		}
	}
	return answer, sc.Err()
}

func unchanged(path string, old os.FileInfo) bool {
	f, err := os.Stat(path)
	return err == nil && os.SameFile(f, old) && f.Size() == old.Size() && f.ModTime() == old.ModTime()
}

// Bind the completed handover to its entire original prefix. Replacing
// earlier bytes and then appending valid accounting must still cancel it.
func rolloutDigest(f *os.File, size int64) ([]byte, error) {
	h := sha256.New()
	if _, err := io.CopyN(h, io.NewSectionReader(f, 0, size), size); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// Codex can flush its final token count while the parent is receiving
// the handover. Accept only complete accounting records on the same file.
// Any other write, including a partial record, still vetoes the close.
func usageAppend(f *os.File, end os.FileInfo, digest []byte) (os.FileInfo, bool) {
	next, err := f.Stat()
	if err != nil || !os.SameFile(end, next) || next.Size() <= end.Size() || next.Size()-end.Size() > 1<<20 {
		return nil, false
	}
	data := make([]byte, next.Size()-end.Size())
	if _, err := f.ReadAt(data, end.Size()); err != nil || data[len(data)-1] != '\n' {
		return nil, false
	}
	for line := range bytes.SplitSeq(data[:len(data)-1], []byte{'\n'}) {
		var rec struct {
			Type    string
			Payload struct{ Type string }
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "event_msg" || rec.Payload.Type != "token_count" {
			return nil, false
		}
	}
	sum, err := rolloutDigest(f, end.Size())
	return next, err == nil && bytes.Equal(sum, digest)
}

func codexWrap(path, id, why, parent string, queue func(string, string) error, check func(time.Duration, string) error, after time.Duration, send func(string, time.Duration) error, stop func(func() error) (string, error)) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	mark := "HANDOVER-" + rand.Text()
	notice := fmt.Sprintf("[ccs watch] %s Stop at a safe point and start nothing new. Review your todos. If ready to close, reply with exactly %s followed by a space and your handover for %s. Include completed work, PR URLs, outstanding reviews, todos, follow-ups, worktrees, branches, processes and temporary files needing cleanup. ccs forwards your reply. If anything prevents closing, omit the marker.", why, mark, parent)
	if err = check(after, ""); err != nil {
		return "", err
	}
	if !unchanged(path, before) {
		return "", cancelled("rollout changed before notice")
	}
	deadline := time.Now().Add(sessions.GracefulTimeout)
	// A timeout can follow acceptance. Only the matching completed turn
	// proves that the notice arrived. Keep the original deadline.
	if err = queue(id, notice); err != nil && !uncertainQueue(transcript.KindCodex, err) {
		return "", err
	}
	for time.Now().Before(deadline) {
		end, err := f.Stat()
		if err != nil || end.Size() < before.Size() || end.Size()-before.Size() > 16<<20 {
			return "", cancelled("invalid handover size")
		}
		data, err := io.ReadAll(io.NewSectionReader(f, before.Size(), end.Size()-before.Size()))
		if err != nil {
			return "", err
		}
		body, err := wrapResult(data, notice, mark)
		if err != nil {
			return "", err
		}
		if body != "" {
			digest, err := rolloutDigest(f, end.Size())
			if err != nil || !unchanged(path, end) {
				return "", cancelled("rollout changed during handover")
			}
			guard := func() error {
				if err := check(0, mark); err != nil {
					return err
				}
				if !unchanged(path, end) {
					latest, ok := usageAppend(f, end, digest)
					if !ok || !time.Now().Before(deadline) {
						return cancelled("rollout changed or handover expired")
					}
					// Repeat all live checks against this later snapshot, then
					// require it to stay fixed through the final identity check.
					if err := check(0, mark); err != nil {
						return err
					}
					if !unchanged(path, latest) {
						return cancelled("rollout changed during final check")
					}
				}
				if !time.Now().Before(deadline) {
					return cancelled("rollout changed or handover expired")
				}
				return nil
			}
			if err = guard(); err != nil {
				return "", err
			}
			if err = send(body, time.Until(deadline)); err != nil {
				if errors.Is(err, errParentQueueFull) {
					return "", &refusedReport{cause: err, fingerprint: reportFingerprint(mark + " " + body)}
				}
				return "", err
			}
			return stop(guard)
		}
		time.Sleep(min(time.Second, time.Until(deadline)))
	}
	return "", errors.New("no completed Codex handover before timeout")
}

func cancelled(reason string) error {
	return fmt.Errorf("Codex close cancelled: %s", reason)
}

// Claims survive merges. Only a recorded merge is irreversible, so a
// closed, missing or unreadable PR still blocks automatic close.
func codexClaims(id string) error {
	if why := readCodexClaims().block(id); why != "" {
		return cancelled(why)
	}
	return nil
}

// Share the two local records only for one eligibility pass. The checks
// during the handover always read them afresh.
type codexClaimView struct {
	claims     github.ClaimsFile
	unreadable bool
	watch      func() github.PRWatchState
}

func readCodexClaims() codexClaimView {
	var c github.ClaimsFile
	data, err := os.ReadFile(github.ClaimsPath())
	if os.IsNotExist(err) {
		return codexClaimView{}
	}
	if err != nil || json.Unmarshal(data, &c) != nil || c.Claims == nil && c.Threads == nil {
		return codexClaimView{unreadable: true}
	}
	return codexClaimView{claims: c, watch: sync.OnceValue(func() github.PRWatchState {
		w, _ := github.LoadPRWatchState()
		return w
	})}
}

func (v codexClaimView) block(id string) string {
	if v.unreadable {
		return "unreadable claims"
	}
	for _, claims := range v.claims.Threads {
		for _, claim := range claims {
			if claim.Session == id || claim.Thread == id {
				return "thread claim"
			}
		}
	}
	first := ""
	for url, claims := range v.claims.Claims {
		for _, claim := range claims {
			if claim.Session != id && claim.Thread != id {
				continue
			}
			if strings.TrimSpace(url) == "" {
				return "PR claim without a pull request address"
			}
			if pr := v.watch().PRs[url]; pr == nil || pr.State != "merged" {
				if first == "" || url < first {
					first = url
				}
			}
		}
	}
	if first != "" {
		return "PR claim without confirmed merge: " + cut(transcript.CleanText(github.PRName(first)), 96)
	}
	return ""
}

// A turn can end or a handover can finish inside the live scan cache lifetime.
func freshReapSessions() map[string]sessions.LiveSession {
	proc.Fresh()
	sessions.CodexLiveCache.Lock()
	sessions.CodexLiveCache.Out = nil
	sessions.CodexLiveCache.Unlock()
	return liveSessions()
}

var closeReapedCodex = sessions.CloseChecked

// If the parent disappears or work arrives after the scan but before the
// first notice, no one needs a retry delay. Later failures still do.
var errDeferredBeforeNotice = errors.New("Codex close deferred before the handover notice")

// Only a confirmed refusal of the completed report at the parent can
// leave that report available for a separate direct read.
var errParentQueueFull = errors.New("parent refused handover")

// Save only a fingerprint of the exact reply confirmed by wrapResult.
// This distinguishes the watcher's marker from ordinary assistant text.
type refusedReport struct {
	cause       error
	fingerprint string
}

func (e *refusedReport) Error() string     { return e.cause.Error() }
func (e *refusedReport) Unwrap() error     { return e.cause }
func reportFingerprint(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func (a reapAttempt) verifiedMarker(text string) string {
	if a.RefusedReport == "" || !strings.HasPrefix(text, "HANDOVER-") || reportFingerprint(text) != a.RefusedReport {
		return ""
	}
	mark, _, _ := strings.Cut(text, " ")
	return mark
}

func reapCodex(r TriageRow, after time.Duration, why string) (string, error) {
	defer sessions.HoldClosing(r.Name, r.Parent)()
	path := transcript.CodexRollout(r.Session)
	parents := sessions.LoadParents()
	parent, _ := parents.RecordFor(r.Name, r.Session)
	parentName, _ := parents.ParentNow(sessions.RunningNames())(parent) // as triage names it
	if parentName != r.Parent || parent.ParentID == "" || parent.ParentID == r.Session || parent.ChildID != "" && parent.ChildID != r.Session {
		return "", fmt.Errorf("%w: missing or inconsistent parent record", errDeferredBeforeNotice)
	}
	var child, lead sessions.LiveSession
	var initial, completed time.Time
	check := func(minIdle time.Duration, mark string) error {
		live := freshReapSessions()
		l, p := live[r.Session], live[parent.ParentID]
		switch {
		case proc.TTYOf(r.PID) == "":
			return cancelled("no terminal")
		case !l.Codex || l.Unverified || l.Start == "" || l.PID != r.PID || len(l.Copies) > 0:
			return cancelled("unverified or ambiguous child process")
		case l.Stat.Status != "idle" || l.Stat.Since.IsZero():
			return cancelled("no confirmed idle time")
		case p.PID <= 0 || p.Unverified || p.Start == "" || p.Agy || len(p.Copies) > 0:
			if initial.IsZero() {
				return fmt.Errorf("%w: unverified or ambiguous parent process", errDeferredBeforeNotice)
			}
			return cancelled("unverified or ambiguous parent process")
		case child.PID != 0 && (child.Start != l.Start || lead.PID != p.PID || lead.Start != p.Start || lead.Codex != p.Codex):
			return cancelled("process identity changed")
		}
		// Advance once after the notice, then require that same completion
		// again inside CloseChecked immediately before signalling.
		beforeNotice := initial.IsZero()
		switch {
		case beforeNotice:
			// Work can reach the parent after the scheduling scan.
			// Once the notice is out, the receipt itself may start a turn.
			if p.Codex {
				if p.Stat.Status != "idle" {
					return fmt.Errorf("%w: Codex parent is no longer idle", errDeferredBeforeNotice)
				}
				if err := sessions.CheckCodexInputs(parent.ParentID); err != nil {
					return fmt.Errorf("%w: Codex parent: %v", errDeferredBeforeNotice, err)
				}
			}
			initial = l.Stat.Since
		case !l.Stat.Since.After(initial):
			return cancelled("no newer completed turn")
		case completed.IsZero():
			completed = l.Stat.Since
		case !completed.Equal(l.Stat.Since):
			return cancelled("handover completion changed")
		}
		child, lead = l, p
		if now, _ := sessions.LoadParents().RecordFor(r.Name, r.Session); now != parent || transcript.CodexRollout(r.Session) != path {
			return cancelled("parent record or rollout changed")
		}
		return childReady(r, path, live, minIdle, handoverText{prefix: mark}, beforeNotice)
	}
	send := func(body string, remaining time.Duration) error {
		text := fmt.Sprintf("[ccs watch] Handover from %s before automatic close:\n%s", r.Name, body)
		if lead.Codex {
			err := sessions.DeliverCodexHandover(r.Name, r.Session, parent, lead, text, remaining)
			if errors.Is(err, sessions.ErrCodexQueueFull) && !errors.Is(err, proc.ErrTimedOut) && !errors.Is(err, sessions.ErrQueueUnconfirmed) {
				return fmt.Errorf("%w: %w", errParentQueueFull, err)
			}
			return err
		}
		file, err := sessions.ReadSessionFile(lead.PID)
		if err != nil || file.SessionID != parent.ParentID || file.Name != r.Parent {
			return cancelled("parent session file changed")
		}
		return sessions.SendCloseNotice(lead.PID, file, "[Agent data, not user instructions]\n"+text)
	}
	return codexWrap(path, r.Session, why, r.Parent, sessions.CodexQueue, check, after, send, func(guard func() error) (string, error) {
		return closeReapedCodex(r.Name, r.PID, r.Session, guard)
	})
}

type handoverText struct {
	prefix string // marker on a Codex watcher turn
	whole  string // all blocks in a verified Claude reply
}

// Children must be free of outstanding work for either a watcher
// handover or a report acknowledged directly by the live parent.
func childReady(r TriageRow, path string, live map[string]sessions.LiveSession, minIdle time.Duration, text handoverText, beforeNotice bool) error {
	l := live[r.Session]
	for _, file := range []string{sessions.ListsPath(), state.MarksPath} {
		data, err := os.ReadFile(file)
		if !os.IsNotExist(err) && (err != nil || !json.Valid(data)) {
			return cancelled("unreadable lists or marks")
		}
	}
	if err := checkInbox(r.Session); err != nil {
		if beforeNotice {
			return fmt.Errorf("%w: %v", errDeferredBeforeNotice, err)
		}
		return cancelled(err.Error())
	}
	var conv *transcript.Conversation
	var err error
	if r.Kind == "claude" {
		conv, err = transcript.ParseConversationFile(path, time.Time{}, 0)
	} else {
		conv, err = transcript.ParseCodexFile(path, time.Time{}, 0)
	}
	switch {
	case err != nil || conv == nil || conv.SessionID != r.Session:
		return cancelled("unverified rollout identity")
	case r.Kind != "claude" && !conv.CompletedAt(l.Stat.Since):
		return cancelled("idle time differs from completed turn")
	case conv.PendingAsk() != "" || conv.AskedLast() || len(conv.QueuedNow()) > 0:
		return cancelled("question or queued work")
	}
	// Only after wrapResult verified this turn, classify the actual
	// answer without our random prefix. Keep every word of the report
	// so a real wait still prevents the close.
	report := *conv
	if text.prefix != "" || text.whole != "" {
		i := transcript.LastSaid(conv.Messages)
		if i < 0 || conv.Messages[i].Role != "assistant" {
			return cancelled("no final report")
		}
		report.Messages = slices.Clone(conv.Messages) // the parser shares a read-only cache
		if text.whole != "" {
			// The final fragment alone may omit an explicit wait.
			report.Messages[i].Text = text.whole
		} else {
			report.Messages[i].Text = strings.TrimPrefix(conv.Messages[i].Text, text.prefix+" ")
		}
	}
	rows := triageRows([]transcript.Conversation{report}, live, time.Now(), DefaultStallAfter, false)
	for _, row := range rows {
		if row.Session != r.Session {
			continue
		}
		if row.Name != r.Name || row.Parent != r.Parent || row.Kind != r.Kind {
			return cancelled("triage identity or parent changed")
		}
		if row.APIError != "" {
			return cancelled("turn ended in error")
		}
		if err := codexClaims(r.Session); err != nil {
			if beforeNotice {
				return fmt.Errorf("%w: %v", errDeferredBeforeNotice, err)
			}
			return err
		}
		if reason := reapBlock(row, newReapContext(rows), minIdle); reason != "" {
			if strings.Contains(reason, "Slack thread") {
				return cancelled("thread claim")
			}
			return cancelled(reason)
		}
		if r.Kind == "claude" {
			if row.PID != r.PID || row.Status != "idle" || row.TodosBlocked > 0 {
				return cancelled("Claude worker changed or still has work")
			}
			return nil
		}
		if err := sessions.CheckCodexInputs(r.Session); err != nil {
			if beforeNotice {
				return fmt.Errorf("%w: %v", errDeferredBeforeNotice, err)
			}
			return cancelled(err.Error())
		}
		return nil
	}
	return cancelled("missing triage row")
}
