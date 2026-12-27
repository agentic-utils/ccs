package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

var EventSlack = regexp.MustCompile(`^C[A-Z0-9]{2,30}:[0-9]{9,11}\.[0-9]{6}$`)

// EventRetry survives a restart if Codex may already have queued this
// event. Key is a digest, never the original event or message.
type EventRetry struct {
	Key      string
	Terminal string `json:",omitempty"`
	After    time.Time
	Delay    time.Duration
}

type EventCursor struct {
	Retry     *EventRetry `json:",omitempty"`
	Target    string
	Since     time.Time
	Offset    int64
	Anchor    string
	Skip      bool
	Seen      []string
	Failed    bool
	Delivered bool `json:"-"`
}
type EventBook struct {
	Restarted int64 `json:",omitempty"`
	Renewed   time.Time
	Subs      []*EventCursor
	Next      int
	Pending   []TerminalNotice `json:",omitempty"`
}

func PREventsPath() string {
	return filepath.Join(filepath.Dir(state.UpdateLogPath), "pr-events.jsonl")
}

func EventFile(id string) string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "events-"+id+".json")
}

func EditEvents(id string, renew bool, fn func(*EventBook) error, sync func(*EventBook)) error {
	path := EventFile(id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	flags := syscall.LOCK_EX
	if renew {
		flags |= syscall.LOCK_NB
	}
	if syscall.Flock(int(lock.Fd()), flags) != nil {
		return errors.New("busy")
	}
	var b EventBook
	data, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(data, &b) != nil {
			return errors.New("invalid state")
		}
	} else if !renew && os.IsNotExist(err) {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if renew && len(data) > 0 && time.Since(b.Renewed) >= 72*time.Hour && (len(b.Subs) > 0 || len(b.Pending) > 0) {
		b = EventBook{}
		if err := RegisterThreads(id, &b); err != nil {
			return err
		}
	}
	if err = fn(&b); err != nil {
		return err
	}
	now := time.Now()
	refresh := renew && len(b.Subs) > 0 && now.Sub(b.Renewed) >= time.Minute
	if refresh {
		b.Renewed = now
		for _, c := range b.Subs {
			if c.Since.IsZero() {
				c.Since = now.UTC()
			}
		}
	}
	out, err := json.Marshal(b)
	if err == nil && bytes.Equal(data, out) {
		if sync != nil {
			sync(&b)
		}
		return nil
	}
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".events-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(out)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	if sync != nil {
		sync(&b)
	} else if refresh {
		_ = RegisterThreads(id, &b)
	}
	return nil
}

// Only this verified thread owns the prefixed file. Listener readers see
// either complete snapshot, never a partially written conversation.
func RegisterThreads(id string, b *EventBook) error {
	var rows []SlackSub
	for _, c := range b.Subs {
		if EventSlack.MatchString(c.Target) {
			ch, ts, _ := strings.Cut(c.Target, ":")
			rows = append(rows, SlackSub{Conversation: ch, Thread: ts})
		}
	}
	root := SlackStateDir()
	dir := filepath.Join(root, "subscriptions")
	path := filepath.Join(dir, "ccs-codex-"+id+".json")
	if len(rows) > 0 && filepath.IsAbs(root) && proc.TrustedDir(root) == nil {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	if !filepath.IsAbs(root) || proc.TrustedDir(root) != nil || proc.TrustedDir(dir) != nil {
		if len(rows) == 0 {
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				return nil
			}
		}
		return errors.New("listener directory unavailable")
	}
	if len(rows) == 0 {
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	f, err := os.CreateTemp(dir, ".ccs-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(map[string]any{"inbox": false, "conversations": rows})
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// TerminalNotice survives removal from polling until the owner accepts delivery.
type TerminalNotice struct {
	// Drain unread comments through the terminal publication, even if
	// the merge line itself was appended first.
	Cursor    *EventCursor `json:",omitempty"`
	End       int64        `json:",omitempty"`
	Retry     *EventRetry  `json:",omitempty"`
	PR, Event string
	At        time.Time
}

// DropEvents waits out any in-flight queue/renewal and removes only this
// thread's files. Keep the lock inode so waiters still serialise.
func DropEvents(id string) { DropEndedEvents(id, time.Time{}) }

// DropEndedEvents ignores a scan whose last sighting predates the restart.
// An explicit close always removes the book.
func DropEndedEvents(id string, lastSeen time.Time) {
	if !transcript.CodexThreadID.MatchString(id) {
		return
	}
	path := EventFile(id)
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		state.LogActivity("event cleanup: %v", err)
		return
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		state.LogActivity("event cleanup: %v", err)
		return
	}
	if !lastSeen.IsZero() {
		var b EventBook
		if data, e := os.ReadFile(path); e == nil && json.Unmarshal(data, &b) == nil && b.Restarted >= lastSeen.Unix() {
			return
		}
	}
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		state.LogActivity("event cleanup: %v", err)
	}
	if err = RegisterThreads(id, &EventBook{}); err != nil {
		state.LogActivity("listener cleanup: %v", err)
	}
}

// FinishPRs edits the latest snapshot under the same lock as renewal.
// Watcher maintenance never extends another session's lease.
func FinishPRs(ended map[string]string, now time.Time) {
	if len(ended) == 0 {
		return
	}
	var end int64
	if info, err := os.Stat(PREventsPath()); err == nil {
		end = info.Size()
	}
	files, err := os.ReadDir(filepath.Dir(state.SettingsPath))
	if err != nil {
		state.LogActivity("event scan: %v", err)
		return
	}
	for _, f := range files {
		name := f.Name()
		id := strings.TrimSuffix(strings.TrimPrefix(name, "events-"), ".json")
		if !transcript.CodexThreadID.MatchString(id) || name != "events-"+id+".json" || !f.Type().IsRegular() {
			continue
		}
		err := EditEvents(id, false, func(b *EventBook) error {
			keep := b.Subs[:0]
			for _, c := range b.Subs {
				if c == nil {
					return errors.New("invalid cursor")
				}
				kind := ended[strings.ToLower(c.Target)]
				if kind != "merged" && kind != "closed" {
					keep = append(keep, c)
					continue
				}
				if now.Sub(b.Renewed) < 72*time.Hour {
					n := TerminalNotice{PR: c.Target, Event: kind, At: now}
					if c.Offset < end {
						n.Cursor = c
						n.End = end
					}
					if c.Retry != nil && c.Retry.Terminal == kind {
						n.Retry = c.Retry
					}
					b.Pending = append(b.Pending, n)
				}
			}
			if len(keep) != len(b.Subs) {
				b.Next = 0
				b.Subs = keep
			}
			return nil
		}, nil)
		if err != nil {
			state.LogActivity("PR event cleanup: %v", err)
		}
	}
}
