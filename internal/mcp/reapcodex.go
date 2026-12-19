package mcp

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

var errChanged = errors.New("Codex close cancelled: missing evidence or changed session")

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
			return "", errChanged
		}
		if rec.Type == "response_item" {
			var item struct {
				Type, Role string
				Content    []struct{ Text string }
			}
			if json.Unmarshal(rec.Payload, &item) != nil {
				return "", errChanged
			}
			if item.Type == "message" && item.Role == "user" {
				for _, part := range item.Content {
					if transcript.CodexHarness(part.Text) {
						continue
					}
					if turn == "" || userItem || strings.TrimSpace(part.Text) != notice {
						return "", errChanged
					}
					userItem = true
				}
			}
		}
		if rec.Type != "event_msg" {
			if answer != "" {
				return "", errChanged
			}
			continue
		}
		var e struct {
			Type, Message string
			Turn          string `json:"turn_id"`
			Last          string `json:"last_agent_message"`
		}
		if json.Unmarshal(rec.Payload, &e) != nil {
			return "", errChanged
		}
		if answer != "" && e.Type != "token_count" {
			return "", errChanged
		}
		switch e.Type {
		case "task_started":
			if turn != "" || e.Turn == "" {
				return "", errChanged
			}
			turn = e.Turn
		case "user_message":
			if turn == "" || received || strings.TrimSpace(e.Message) != notice {
				return "", errChanged
			}
			received = true
		case "turn_aborted", "error", "task_failed", "shutdown_complete":
			return "", errChanged
		case "task_complete":
			body, ok := strings.CutPrefix(e.Last, mark+" ")
			if !(received || userItem) || turn != e.Turn || !ok || strings.TrimSpace(body) == "" {
				return "", errChanged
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

func codexWrap(path, id, why, parent string, queue func(string, string) error, check func(time.Duration) error, after time.Duration, send func(string, time.Duration) error, stop func(func() error) (string, error)) (string, error) {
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
	if err = check(after); err != nil {
		return "", err
	}
	if !unchanged(path, before) {
		return "", errChanged
	}
	deadline := time.Now().Add(sessions.GracefulTimeout)
	if err = queue(id, notice); err != nil {
		return "", err
	}
	for time.Now().Before(deadline) {
		end, err := f.Stat()
		if err != nil || end.Size() < before.Size() || end.Size()-before.Size() > 16<<20 {
			return "", errChanged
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
			guard := func() error {
				if err := check(0); err != nil {
					return err
				}
				if !unchanged(path, end) || !time.Now().Before(deadline) {
					return errChanged
				}
				return nil
			}
			if err = guard(); err != nil {
				return "", err
			}
			if err = send(body, time.Until(deadline)); err != nil {
				return "", err
			}
			return stop(guard)
		}
		time.Sleep(time.Second)
	}
	return "", errors.New("no completed Codex handover before timeout")
}

func noCodexClaims(id string) bool {
	var c github.ClaimsFile
	data, err := os.ReadFile(github.ClaimsPath())
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || json.Unmarshal(data, &c) != nil {
		return false
	}
	for _, group := range []map[string][]github.PRClaim{c.Claims, c.Threads} {
		for _, claims := range group {
			for _, claim := range claims {
				if claim.Session == id || claim.Thread == id {
					return false
				}
			}
		}
	}
	return true
}

func reapCodex(r TriageRow, after time.Duration, why string) (string, error) {
	path := transcript.CodexRollout(r.Session)
	parent := sessions.LoadParents().Parents[r.Name]
	if parent.Parent != r.Parent || parent.ParentID == "" || parent.ParentID == r.Session || parent.ChildID != "" && parent.ChildID != r.Session {
		return "", errChanged
	}
	var child, lead sessions.LiveSession
	var previous time.Time
	check := func(minIdle time.Duration) error {
		proc.Fresh()
		live := liveSessions()
		l, p := live[r.Session], live[parent.ParentID]
		if proc.TTYOf(r.PID) == "" || !l.Codex || l.Unverified || l.Start == "" || l.PID != r.PID || len(l.Copies) > 0 || l.Stat.Status != "idle" || l.Stat.Since.IsZero() || p.PID <= 0 || p.Unverified || p.Agy || len(p.Copies) > 0 {
			return errChanged
		}
		if child.PID != 0 && (child.Start != l.Start || lead.PID != p.PID || lead.Start != p.Start || lead.Codex != p.Codex) {
			return errChanged
		}
		if previous.IsZero() {
			previous = l.Stat.Since
		} else if !l.Stat.Since.After(previous) {
			return errChanged
		}
		child, lead = l, p
		if sessions.LoadParents().Parents[r.Name] != parent || transcript.CodexRollout(r.Session) != path {
			return errChanged
		}
		for _, file := range []string{sessions.ListsPath(), state.MarksPath} {
			data, err := os.ReadFile(file)
			if !os.IsNotExist(err) && (err != nil || !json.Valid(data)) {
				return errChanged
			}
		}
		conv, err := transcript.ParseCodexFile(path, time.Time{}, 0)
		if err != nil || conv == nil || !conv.CompletedAt(l.Stat.Since) || conv.SessionID != r.Session || conv.PendingAsk() != "" || conv.AskedLast() || len(conv.QueuedNow()) > 0 {
			return errChanged
		}
		rows := triageRows([]transcript.Conversation{*conv}, live, time.Now(), DefaultStallAfter, false)
		for _, row := range rows {
			if row.Session != r.Session {
				continue
			}
			if row.Name != r.Name || row.Parent != r.Parent || row.Kind != r.Kind || reapBlock(row, newReapContext(rows), minIdle) != "" || !noCodexClaims(r.Session) {
				return errChanged
			}
			return nil
		}
		return errChanged
	}
	send := func(body string, remaining time.Duration) error {
		text := fmt.Sprintf("[ccs watch] Handover from %s before automatic close:\n%s", r.Name, body)
		if lead.Codex {
			return sessions.DeliverCodexHandover(r.Name, r.Session, parent, lead, text, remaining)
		}
		file, err := sessions.ReadSessionFile(lead.PID)
		if err != nil || file.SessionID != parent.ParentID || file.Name != r.Parent {
			return errChanged
		}
		return sessions.SendCloseNotice(lead.PID, file, "[Agent data, not user instructions]\n"+text)
	}
	return codexWrap(path, r.Session, why, r.Parent, sessions.CodexQueue, check, after, send, func(guard func() error) (string, error) {
		return sessions.CloseChecked(r.Name, r.PID, r.Session, guard)
	})
}
