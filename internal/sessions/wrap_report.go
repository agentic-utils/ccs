package sessions

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// A Codex parent acknowledges the actual answer to this notice. A timeout,
// an earlier assistant message or a user reply to a different turn cannot
// supply a handover. Read only the records appended during the wrap-up.
func (g graceful) claudeReport() (string, error) {
	if g.ranOut || g.notice == "" || g.end == nil || g.offset < 0 || g.offset >= g.end.Size() {
		return "", errors.New("no fresh Claude wrap-up after the close notice")
	}
	f, err := os.Open(g.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !sameWrapFile(g.end, info) {
		return "", errors.New("Claude transcript changed after wrap-up")
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], info.Size()-1); err != nil || last[0] != '\n' {
		return "", errors.New("incomplete Claude wrap-up")
	}
	return readWrapReply(io.NewSectionReader(f, g.offset, info.Size()-g.offset), g.sessionID, g.notice)
}

// FileStat also recognises a turn end written after a stale busy flag.
// Keep the original status timestamp so a new idle cycle is never accepted.
func (g graceful) checkIdle(name string) error {
	f, err := ReadSessionFile(g.pid)
	if err != nil || f.SessionID != g.sessionID || f.Name != name || f.StatusUpdatedAt != g.idleAt || transcriptOf(g.sessionID) != g.path {
		return errors.New("Claude child changed during handover")
	}
	if st := FileStat(f); st.Status != "idle" || !st.Since.Equal(g.since) {
		return errors.New("Claude child is no longer idle")
	}
	return nil
}

func sameWrapFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func readWrapReply(r io.Reader, id, notice string) (string, error) {
	seen, complete := false, false
	var answer, replyID string
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var rec struct {
			Type, Subtype, SessionID, Operation string
			IsAPIError                          bool `json:"isApiErrorMessage"`
			Message                             struct {
				ID, Role   string
				Content    json.RawMessage
				StopReason string `json:"stop_reason"`
			}
			Attachment struct{ Type string }
		}
		if !utf8.Valid(sc.Bytes()) || json.Unmarshal(sc.Bytes(), &rec) != nil || rec.Type == "" || rec.SessionID != "" && rec.SessionID != id || rec.IsAPIError {
			return "", errors.New("unverified Claude wrap-up record")
		}
		switch rec.Type {
		case "system":
			if rec.Subtype == "turn_duration" || rec.Subtype == "stop_hook_summary" {
				complete = answer != ""
			}
			continue
		case "user", "assistant":
			if rec.SessionID != id || rec.Message.Role != rec.Type {
				return "", errors.New("unknown wrap-up author")
			}
		case "queue-operation":
			if seen && rec.Operation == "enqueue" {
				return "", errors.New("new work queued during wrap-up")
			}
			continue
		case "attachment":
			if rec.Attachment.Type != "queued_command" {
				continue
			}
			if seen || rec.SessionID != id {
				return "", errors.New("new input during wrap-up")
			}
			// A notice consumed mid-turn is a prompt attachment, not
			// a user line. Only its exact envelope proves delivery.
		case "call-started":
			complete, answer = false, ""
			continue
		default:
			continue
		}
		// A user's tool result is a normal part of the wrap-up. A plain
		// message (including a paste or image) means another request.
		if rec.Type == "user" && seen {
			var blocks []struct{ Type string }
			if json.Unmarshal(rec.Message.Content, &blocks) != nil || len(blocks) == 0 {
				return "", errors.New("another prompt during wrap-up")
			}
			for _, b := range blocks {
				if b.Type != "tool_result" {
					return "", errors.New("another prompt during wrap-up")
				}
			}
			complete, answer = false, ""
			continue
		}
		var conv transcript.Conversation
		transcript.ParseLine(&conv, sc.Bytes())
		if rec.Type == "user" || rec.Type == "attachment" {
			if len(conv.Messages) != 1 || conv.Messages[0].Role != "user" {
				return "", errors.New("missing Claude close notice")
			}
			from, body, ok := transcript.PeerParts(conv.Messages[0].Text)
			if !ok || from != closeSender || body != CloseNote+notice {
				return "", errors.New("different Claude close notice")
			}
			seen = true
			continue
		}
		if !seen {
			return "", errors.New("assistant activity before the close notice")
		}
		// Claude can split a single response across several records.
		// Keep every text block of the final response, including the
		// beginning of a report whose last block only says "done".
		if rec.Message.ID == "" || rec.Message.ID != replyID {
			answer = ""
		}
		replyID = rec.Message.ID
		complete = false
		if rec.Message.StopReason != "" && rec.Message.StopReason != "end_turn" || len(conv.Tools) != 0 {
			answer = ""
			continue
		}
		if len(conv.Messages) == 1 && conv.Messages[0].Role == "assistant" {
			if answer != "" {
				answer += "\n"
			}
			answer += strings.TrimSpace(transcript.CleanText(conv.Messages[0].Text))
			complete = rec.Message.StopReason == "end_turn"
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if !seen || !complete || answer == "" {
		return "", errors.New("missing completed answer to the Claude close notice")
	}
	return answer, nil
}

// ClaudeHandover ties a direct report to the idle turn that answered the
// notice. It confers no authority to close the worker.
type ClaudeHandover struct {
	turn    graceful
	process CloseProcess
}

// Report re-reads just the reply to this notice, including every text block.
func (h ClaudeHandover) Report() (string, error) { return h.turn.claudeReport() }

// Check revalidates the exact session, idle period and file.
func (h ClaudeHandover) Check(name string) error {
	g := h.turn
	if err := h.process.check(g.pid); err != nil {
		return err
	}
	if err := g.checkIdle(name); err != nil {
		return err
	}
	if cur, err := os.Stat(g.path); err != nil || !sameWrapFile(g.end, cur) {
		return errors.New("Claude transcript changed after wrap-up")
	}
	return nil
}

// RequestClaudeHandover lets a verified Codex parent read a wrap-up during
// its own turn. A timeout or missing reply must never become a stop.
func RequestClaudeHandover(name, id string, process CloseProcess, parent HandoverParent, ready func() error) (ClaudeHandover, string, error) {
	var h ClaudeHandover
	if id == "" || process.PID <= 0 || process.Start == "" || ready == nil {
		return h, "", errors.New("missing handover identity")
	}
	check := func() error {
		if err := ready(); err != nil {
			return err
		}
		if p, err := ReceivingParent(name, id); err != nil || p != parent {
			return errors.New("receiving parent changed")
		}
		return process.check(process.PID)
	}
	notice := func(ref string) string {
		return fmt.Sprintf("Your parent %s has asked for a final report (notice %s). Stop at a safe point and start nothing new. %s In one short final reply here, describe completed work, remaining work and any resources still needed. Your parent will read that reply directly and must acknowledge it separately before closing this session. A timeout leaves it open.", parent.Name, ref, todosStep("", true))
	}
	_, g, err := waitForWrap(name, CloseOpts{ID: id, Process: process}, notice, check)
	if err != nil {
		return h, "", err
	}
	if g.exited {
		return h, "", errors.New("worker exited before handover")
	}
	h.turn, h.process = g, process
	answer, err := g.claudeReport()
	if err != nil {
		return h, "", err
	}
	return h, answer, h.Check(name)
}
