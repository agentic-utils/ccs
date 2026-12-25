package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// When this Mac can't reach GitHub (asleep, in a dark wake, its network
// down) every gh call waits out its deadline, one PR after another. So a
// call whose connection failed asks whether GitHub answers at all
// (Reachable): if it does, a read is tried once more; if it doesn't, an
// outage is recorded in outagePath, and until GitHub answers again every
// ccs process's calls fail at once with ErrUnreachable. The process that
// finds GitHub back logs the outage in one line; what fails during one is
// never logged by itself (logUnlessOut).

// ErrUnreachable is a gh call that failed, or wasn't made, because this
// machine can't reach GitHub.
var ErrUnreachable = errors.New("GitHub can't be reached from this machine")

// offlineRecheck is how often, at most, GitHub is tried again during an
// outage, by all of ccs's processes together. A var for tests.
var offlineRecheck = 15 * time.Second

const (
	// offlineTrial: during an outage one real gh call goes ahead this often,
	// so a Reachable that is wrong (a proxy only gh knows) can't keep ccs
	// from GitHub for good.
	offlineTrial = 5 * time.Minute
	// reachTimeout bounds Reachable.
	reachTimeout = 10 * time.Second
)

// Reachable says GitHub's API answers at all: any status will do. It sends
// no token and opens its own connection. Stubbed in tests.
var Reachable = func() bool {
	ctx, cancel := context.WithTimeout(ghContext(), reachTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://api.github.com/", nil)
	if err != nil {
		return false
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	c := http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// ghOutage is the outage in force, shared by every ccs process.
type ghOutage struct {
	Since   time.Time `json:"since"`
	Checked time.Time `json:"checked"` // when GitHub was last tried
	Tried   time.Time `json:"tried"`   // when a real call last went ahead (offlineTrial)
	Err     string    `json:"err"`     // the failure that began it
	PRs     []string  `json:"prs,omitempty"`
	Passes  int       `json:"passes,omitempty"` // ccs watch passes cut short
}

func outagePath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "gh-outage.json") }

// loadOutage is the outage in force, nil when there's none. Read without
// the lock: the file is only ever replaced whole.
func loadOutage() *ghOutage {
	var o ghOutage
	b, err := os.ReadFile(outagePath())
	if err != nil || json.Unmarshal(b, &o) != nil || o.Since.IsZero() {
		return nil
	}
	return &o
}

// withOutage runs f on the outage in force (nil: none) under a flock and
// saves what it returns, nil ending the outage. A lock or a write that
// fails costs a check or a count, never a call.
func withOutage(f func(o *ghOutage) *ghOutage) {
	path := outagePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		if lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600); err == nil {
			defer lock.Close()
			if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) == nil {
				defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
			}
		}
	}
	if o := f(loadOutage()); o != nil {
		if err := WriteJSON(path, o); err != nil {
			state.LogActivity("github outage: couldn't record it: %v", err)
		}
	} else {
		os.Remove(path)
	}
}

// unreached counts this process's ErrUnreachable failures, so a pass can
// tell it met one.
var unreached atomic.Int64

func (o *ghOutage) error() error {
	unreached.Add(1)
	return fmt.Errorf("%w since %s (%s)", ErrUnreachable, o.Since.Local().Format("15:04:05"), o.Err)
}

// outageNow is the error for a call made during an outage, nil when it may
// go ahead: there's none, GitHub answers again (which ends it), or it's the
// real call let through every offlineTrial.
func outageNow() error {
	if !stillOut() {
		return nil
	}
	now := time.Now()
	trial := false
	var o *ghOutage
	withOutage(func(cur *ghOutage) *ghOutage {
		if o = cur; o != nil && o.trialDue(now) {
			trial, o.Tried = true, now
		}
		return o
	})
	if o == nil || trial {
		return nil
	}
	return o.error()
}

func (o *ghOutage) trialDue(now time.Time) bool {
	d := now.Sub(o.Tried)
	return d >= offlineTrial || d < 0 // ahead of now: a clock set back
}

// stillOut says an outage is in force, after trying GitHub again when
// that's due (offlineRecheck) and ending it if it answers.
func stillOut() bool {
	if loadOutage() == nil {
		return false
	}
	now := time.Now()
	out, due := false, false
	withOutage(func(o *ghOutage) *ghOutage {
		if o != nil {
			out = true
			// claimed before trying, so only one process tries
			if d := now.Sub(o.Checked); d >= offlineRecheck || d < 0 {
				due, o.Checked = true, now
			}
		}
		return o
	})
	if due && Reachable() {
		endOutage()
		return false
	}
	return out
}

// beginOutage records that err was GitHub out of reach, and returns the
// error for it.
func beginOutage(err error) error {
	now := time.Now()
	var o *ghOutage
	withOutage(func(cur *ghOutage) *ghOutage {
		if o = cur; o == nil {
			o = &ghOutage{Since: now, Tried: now, Err: transcript.Truncate(transcript.CleanText(err.Error()), 200)}
		}
		o.Checked = now
		return o
	})
	return o.error()
}

// endOutage forgets the outage and logs it, once however many processes
// find GitHub back.
func endOutage() {
	var o *ghOutage
	withOutage(func(cur *ghOutage) *ghOutage { o = cur; return nil })
	if o != nil {
		state.LogActivity("%s", o.line(time.Now()))
	}
}

// line is the outage's one line in the log.
func (o *ghOutage) line(now time.Time) string {
	s := fmt.Sprintf("github outage: GitHub couldn't be reached for %s, from %s to %s", now.Round(0).Sub(o.Since).Round(time.Second), o.Since.Local().Format("2 Jan 15:04:05"), now.Local().Format("2 Jan 15:04:05"))
	if len(o.PRs) > 0 || o.Passes > 0 {
		s += fmt.Sprintf("; %d PR(s) not read, %d ccs watch pass(es) cut short", len(o.PRs), o.Passes)
	}
	return s + "; it began with: " + o.Err
}

// noteMissed adds to the outage's line the PRs that couldn't be read for it
// and the passes it cut short.
func noteMissed(prs []string, passes int) {
	if len(prs) == 0 && passes == 0 || loadOutage() == nil {
		return
	}
	withOutage(func(o *ghOutage) *ghOutage {
		if o != nil {
			o.PRs = append(o.PRs, prs...)
			slices.Sort(o.PRs)
			o.PRs = slices.Compact(o.PRs)
			o.Passes += passes
		}
		return o
	})
}

// logUnlessOut is state.LogActivity for a failure whose cause is err, but
// for one that is only the outage, which has its own line.
func logUnlessOut(err error, format string, args ...any) {
	if !errors.Is(err, ErrUnreachable) {
		state.LogActivity(format, args...)
	}
}

// transportTexts are how gh (Go's HTTP client) words a connection that
// failed, as opposed to an answer it didn't like.
var transportTexts = []string{"error connecting to", "dial tcp", "no such host", "handshake timeout", "i/o timeout", "operation timed out",
	"connection reset", "connection refused", "network is unreachable", "no route to host", "unexpected eof", "client connection lost", "client.timeout exceeded"}

// transportFailed says a gh call got no answer from GitHub: it timed out or
// its connection failed.
func transportFailed(out []byte, err error) bool {
	if err == nil || errors.Is(err, ErrStopped) || bytes.HasPrefix(out, []byte("HTTP/")) {
		return false
	}
	if errors.Is(err, proc.ErrTimedOut) {
		return true
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "(http ") { // GitHub's status: an answer
		return false
	}
	return strings.HasSuffix(s, `": eof`) || slices.ContainsFunc(transportTexts, func(t string) bool { return strings.Contains(s, t) })
}

// isRead says a gh call changes nothing, so it can be made again when its
// answer never came.
func isRead(args []string) bool {
	return len(args) > 0 && (args[0] == "search" || args[0] == "api") &&
		!slices.ContainsFunc(args, func(a string) bool {
			return a == "-X" || strings.HasPrefix(a, "--method") || strings.HasPrefix(a, "query=mutation")
		})
}

// reaching runs a gh call, honouring the outage: during one it fails at
// once; a call whose connection failed begins one when GitHub doesn't
// answer at all, and otherwise (the Mac slept through it, a blip) is made
// once more if it's a read.
func reaching(read bool, run func() ([]byte, error)) ([]byte, error) {
	out := loadOutage() != nil
	if err := outageNow(); err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		raw, err := run()
		if !transportFailed(raw, err) {
			if out && !errors.Is(err, ErrStopped) {
				endOutage() // the call let through was answered
			}
			return raw, err
		}
		if ghStopped() {
			return raw, err
		}
		if loadOutage() != nil || !Reachable() {
			if ghStopped() { // Reachable was cut short
				return raw, err
			}
			return nil, beginOutage(err)
		}
		if !read || try == 2 {
			return raw, err
		}
	}
}

// waitReachable waits, during an outage, until GitHub answers or a real
// call is due anyway (left for the caller's to claim); false when ctx ends
// first.
func waitReachable(ctx context.Context) bool {
	for stillOut() {
		if o := loadOutage(); o != nil && o.trialDue(time.Now()) {
			break
		}
		if !sleepCtx(ctx, offlineRecheck) {
			return false
		}
	}
	return ctx.Err() == nil
}
