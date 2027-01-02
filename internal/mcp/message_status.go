package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Writers replace the inbox atomically. Share its immutable decoded
// snapshot across live ticks and repeated status calls until it changes.
var statusCache struct {
	sync.Mutex
	info  os.FileInfo
	store msgStore
}

func statusInbox() msgStore {
	f, err := os.Open(messagesPath())
	if err != nil {
		return msgStore{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return msgStore{}
	}
	statusCache.Lock()
	defer statusCache.Unlock()
	if old := statusCache.info; old != nil && os.SameFile(old, info) && old.Size() == info.Size() && old.ModTime() == info.ModTime() {
		return statusCache.store
	}
	var s msgStore
	if !statusRecord(f, 128<<20, &s) {
		return msgStore{}
	}
	statusCache.info, statusCache.store = info, s
	return s
}

func statusRecord(f *os.File, limit int64, v any) bool {
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	return err == nil && int64(len(b)) <= limit && json.Unmarshal(b, v) == nil
}

func messageStatus(ids []string) (string, error) {
	if len(ids) == 0 || len(ids) > 8 {
		return "", errors.New("supply one to eight message IDs")
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || len(id) > 64 {
			return "", errors.New("invalid message ID")
		}
		wanted[id] = true
	}
	me, ok := sessions.SenderSession()
	if !ok || me.ID == "" {
		return "", errors.New("cannot identify caller")
	}
	if me.Kind == "" {
		me.Kind = "claude"
	}
	// The ordinary name-based ancestry check allows successors. Inbox
	// evidence belongs only to the original IDs, even after a rename.
	var parents *sessions.ParentsFile
	labels := statusInbox().statusLabels(func(m storedMsg) bool {
		if !wanted[m.ID] {
			return false
		}
		if m.From.ID == me.ID {
			return m.From.Kind == me.Kind
		}
		if parents == nil {
			parents = new(sessions.ParentsFile)
			if f, err := os.Open(sessions.ParentsPath()); err == nil {
				if !statusRecord(f, 8<<20, parents) {
					parents = new(sessions.ParentsFile)
				}
				f.Close()
			}
		}
		child := m.From.ID
		for range len(parents.Parents) {
			r, ok := parents.RecordFor("", child)
			if !ok || r.ParentID == "" || r.ChildID != "" && r.ChildID != child {
				return false
			}
			if r.ParentID == me.ID {
				return true
			}
			child = r.ParentID
		}
		return false
	}, false)
	var lines []string
	for _, id := range ids {
		label := labels[id]
		if label == "" {
			label = "unknown"
		}
		lines = append(lines, transcript.CleanText(id)+" · "+label)
	}
	return strings.Join(lines, "\n"), nil
}

// SentLabels runs on the live worker. Only recent sends need fresh tail
// observations. Older sends can still have retained inbox evidence.
func SentLabels(sender string) map[string]string {
	if sender == "" {
		return nil
	}
	return statusInbox().statusLabels(func(m storedMsg) bool { return m.From.ID == sender }, true)
}

func (s msgStore) statusLabels(include func(storedMsg) bool, preview bool) map[string]string {
	now := time.Now()
	replies := map[string][]storedMsg{}
	for _, r := range s.Messages {
		if r.ReplyTo != "" && now.Sub(r.At) < msgKeep {
			replies[r.ReplyTo] = append(replies[r.ReplyTo], r)
		}
	}
	labels := map[string]string{}
	tails := map[msgParty]map[string][]byte{}
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := s.Messages[i]
		if m.From.ID == "" || now.Sub(m.At) >= msgKeep || !include(m) {
			continue
		}
		var steps []string
		add := func(name, short string, t time.Time) {
			// Steps are visited in evidence order, even when timestamps overlap.
			if preview {
				labels[m.ID] = short
				if !t.IsZero() {
					labels[m.ID] += " " + t.Local().Format("15:04")
				}
				return
			}
			stamp := "time unknown"
			if !t.IsZero() {
				stamp = t.Local().Format(time.RFC3339Nano)
			}
			steps = append(steps, name+" "+stamp)
		}
		add("inbox", "queued", m.At)
		if m.Pushed != "" {
			add(m.Pushed, "queued", m.PushedAt)
		}
		at := m.QueueArrived
		if at.IsZero() && (m.queuedInput() || m.Pushed == "socket") {
			b, ok := tails[m.To]
			if !ok && len(tails) < 8 {
				b = indexTail(statusTail(m.To))
				tails[m.To] = b
			}
			at = m.arrivalIn(b[m.ID])
		}
		if !at.IsZero() {
			add("✓ arrived", "✓ arrived", at)
		}
		if !m.Read.IsZero() {
			add("read_messages", "read", m.Read)
		}
		for _, r := range replies[m.ID] {
			if r.From.same(m.To) && r.To.same(m.From) && !r.At.Before(m.At) {
				add("answered "+r.ID, "answered", r.At)
				break
			}
		}
		if !preview {
			labels[m.ID] = transcript.CleanText(strings.Join(steps, " · "))
		}
	}
	return labels
}

// As in completedReport, skip partial records at either boundary.
func statusTail(to msgParty) []byte {
	var path string
	if to.Kind == "codex" {
		path = transcript.CodexRollout(to.ID)
	} else {
		path = transcript.TranscriptPath(to.ID)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	start := max(0, info.Size()-(512<<10))
	data, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return nil
	}
	if start > 0 {
		_, data, _ = bytes.Cut(data, []byte("\n"))
	}
	return data[:bytes.LastIndexByte(data, '\n')+1]
}

// Index each bounded tail once, including when many sends went to one worker.
// The marker narrows candidates only. The user record must still match.
func indexTail(data []byte) map[string][]byte {
	lines := map[string][]byte{}
	for line := range bytes.Lines(data) {
		_, rest, ok := bytes.Cut(line, []byte("[Message "))
		if ok && len(rest) >= 12 && bytes.HasPrefix(rest, []byte("m-")) {
			id := string(rest[:12])
			lines[id] = append(lines[id], line...)
		}
	}
	return lines
}

func (m storedMsg) arrivalIn(data []byte) time.Time {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(m.ID)) {
			continue
		}
		if m.queuedInput() {
			text, at, _, ok := transcript.CodexUserText(line)
			if ok && !at.Before(m.At) && bytes.Equal(transcript.CodexInputDigest(text), m.QueueDigest) {
				return at
			}
			continue
		}
		var rec struct {
			Type, SessionID string
			Timestamp       time.Time
			Message         struct {
				Role    string
				Content json.RawMessage
			}
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "user" || rec.Message.Role != "user" || rec.SessionID != m.To.ID || rec.Timestamp.Before(m.At) {
			continue
		}
		_, body, ok := transcript.PeerPartsForModel(transcript.ResultText(rec.Message.Content))
		if ok && strings.HasPrefix(body, "[Message "+m.ID+" from ") && strings.HasSuffix(body, "\n\n"+m.Text) {
			return rec.Timestamp
		}
	}
	return time.Time{}
}
