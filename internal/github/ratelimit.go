package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// GitHub's allowance is the user's, shared by every process that runs gh as
// them: ccs watch, each session's ccs prs and ccs mcp, and whatever else they
// run. Once a call is refused for the rate limit, nothing in ccs asks that
// resource again until it resets: the refusal is recorded in ghLimitPath, so
// every ccs process backs off, not only the one that was refused.

// RateLimitedError is a gh call refused (or not made) because the resource's
// allowance is spent until Until.
type RateLimitedError struct {
	Resource string
	Until    time.Time
	Err      error // GitHub's refusal; nil when the call wasn't made
}

func (e *RateLimitedError) Error() string {
	s := fmt.Sprintf("GitHub %s rate limit: not asking until %s", e.Resource, e.Until.UTC().Format("15:04:05 UTC"))
	if e.Err != nil {
		s += " (" + e.Err.Error() + ")"
	}
	return s
}

func (e *RateLimitedError) Unwrap() error { return e.Err }

// IsRateLimited says err is a rate-limit refusal or backoff.
func IsRateLimited(err error) bool {
	var rl *RateLimitedError
	return errors.As(err, &rl)
}

// ghLimitPath records, per resource, when ccs may ask GitHub again.
func ghLimitPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "gh-limit.json") }

const (
	// limitFallback is the backoff when GitHub's reset time can't be read,
	// or a secondary limit (which has none) was hit.
	limitFallback = time.Minute
	// limitMax caps a backoff: the primary limit resets within the hour.
	limitMax = time.Hour + time.Minute
)

// ghResource is the rate-limit bucket a gh command spends: search, graphql
// or core (the rest of the REST API).
func ghResource(args []string) string {
	if len(args) > 0 && args[0] == "search" {
		return "search"
	}
	if len(args) > 1 && args[0] == "api" {
		switch {
		case args[1] == "graphql":
			return "graphql"
		case strings.HasPrefix(args[1], "search/"):
			return "search"
		}
	}
	return "core"
}

func loadGHLimits() map[string]time.Time {
	var l map[string]time.Time
	b, err := os.ReadFile(ghLimitPath())
	if err != nil || json.Unmarshal(b, &l) != nil {
		return map[string]time.Time{}
	}
	return l
}

// limitedUntil is when resource may be asked again, if that's after now.
func limitedUntil(resource string, now time.Time) (time.Time, bool) {
	until, ok := loadGHLimits()[resource]
	// past, or beyond any real reset (a clock jump, a bad file): ignored, so
	// it can never hold for longer than limitMax
	if !ok || !until.After(now) || until.After(now.Add(limitMax)) {
		return time.Time{}, false
	}
	if !stillSpent(resource, until, now) {
		return time.Time{}, false
	}
	return until, true
}

// rateLimitRefusal says gh's error is GitHub refusing for a rate limit,
// primary ("API rate limit exceeded", GraphQL's "API rate limit already
// exceeded") or secondary.
func rateLimitRefusal(err error) bool {
	return rateLimitText(err.Error())
}

func rateLimitText(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "rate limit exceeded") || strings.Contains(s, "rate limit already exceeded") || strings.Contains(s, "secondary rate limit")
}

// graphqlRefusal is GitHub's message when a GraphQL answer (gh api graphql's
// stdout) is a rate-limit refusal: the top-level message of a refused
// request, or an error of type RATE_LIMITED. Only those fields are read,
// never the data, where a PR's title or a check's name could say anything.
func graphqlRefusal(raw []byte) string {
	var r struct {
		Message string `json:"message"`
		Errors  []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return ""
	}
	if rateLimitText(r.Message) {
		return r.Message
	}
	for _, e := range r.Errors {
		if e.Type == "RATE_LIMITED" || rateLimitText(e.Message) {
			return e.Message
		}
	}
	return ""
}

// allowance is one resource's line of GitHub's rate_limit answer.
type allowance struct {
	Limit     int   `json:"limit"`
	Remaining int   `json:"remaining"`
	Reset     int64 `json:"reset"`
}

// spent says the primary allowance is used up: nothing left, or so little
// (limitSpent of it) that the next query, which can cost more than one
// point, is refused. Anything more means the refusal was something else.
func (a allowance) spent() bool {
	return a.Remaining <= max(a.Limit/limitSpent, 0)
}

// limitSpent: an allowance with a limitSpent'th or less left counts as spent
// (50 of GraphQL's 5000).
const limitSpent = 100

// askAllowance is GitHub's rate_limit answer for resource. The endpoint
// costs nothing against the allowance. Its answer isn't always the same
// counter: two readings a minute apart have come back with different
// remaining counts and resets, so a long backoff is checked again
// (limitRecheck) rather than trusted for its whole length.
func askAllowance(resource string) (allowance, bool) {
	if resource == "graphql" {
		if a, ok := graphqlAllowance(); ok {
			return a, true
		}
	}
	out, err := RunGH("api", "rate_limit")
	var r struct {
		Resources map[string]allowance `json:"resources"`
	}
	if err != nil || json.Unmarshal(out, &r) != nil {
		return allowance{}, false
	}
	a, ok := r.Resources[resource]
	return a, ok
}

// graphqlProbe is the cheapest GraphQL request: a dry run of the rate
// limit, priced at most 1 point and nothing when refused.
var graphqlProbe = []string{"api", "-i", "graphql", "-f", "query=query{rateLimit(dryRun:true){cost}}"}

// graphqlAllowance reads GraphQL's allowance from the X-RateLimit headers
// of a GraphQL answer, the counter GitHub enforces. /rate_limit's graphql
// line has disagreed with it for minutes on end (0 used there while GraphQL
// answered 5000 used, 0 left), which made a spent allowance look like a
// secondary limit and retried every minute. gh exits non-zero on a refusal
// with the headers still on stdout, so they are read whatever the exit.
func graphqlAllowance() (allowance, bool) {
	out, _ := RunGH(graphqlProbe...)
	if !bytes.HasPrefix(out, []byte("HTTP/")) {
		return allowance{}, false
	}
	head, _, _ := bytes.Cut(bytes.ReplaceAll(out, []byte("\r\n"), []byte("\n")), []byte("\n\n"))
	var a allowance
	seen := 0
	for _, l := range strings.Split(string(head), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "x-ratelimit-limit":
			a.Limit, seen = int(n), seen+1
		case "x-ratelimit-remaining":
			a.Remaining, seen = int(n), seen+1
		case "x-ratelimit-reset":
			a.Reset, seen = n, seen+1
		}
	}
	return a, seen == 3
}

// limitReset asks GitHub when resource may be asked again, and says why. A
// spent primary allowance (spent) waits for its reset, at most limitMax; a
// secondary limit (allowance left) or no answer backs off limitFallback.
//
// GraphQL has two counters with their own resets, and GitHub answers from
// either: a probe right after a refusal can read the one with points left
// (17:13:46 on 11 Dec: "2976 of 5000 left", refused again 3s later). So a
// GraphQL refusal is probed up to limitProbes times, and any spent reading
// sets the backoff, until that counter's reset.
func limitReset(resource string, now time.Time) (time.Time, string) {
	probes := 1
	if resource == "graphql" {
		probes = limitProbes
	}
	var a allowance
	ok := false
	for range probes {
		if ghStopped() {
			break // stopping: no answer, so the fallback
		}
		r, got := askAllowance(resource)
		if !got {
			continue
		}
		a, ok = r, true
		if r.spent() && time.Unix(r.Reset, 0).After(now) {
			break
		}
	}
	noteChecked(resource, now)
	if !ok {
		return now.Add(limitFallback), "rate_limit unreadable"
	}
	reset := time.Unix(a.Reset, 0)
	why := fmt.Sprintf("%d of %d left", a.Remaining, a.Limit)
	if !a.spent() || !reset.After(now) {
		return now.Add(limitFallback), why + ": not the hourly allowance"
	}
	if reset.After(now.Add(limitMax)) {
		return now.Add(limitMax), why
	}
	return reset, why
}

// limitRecheck is how often, while a backoff longer than limitFallback
// stands, a process asks rate_limit whether the allowance is really spent.
const limitRecheck = time.Minute

var (
	checkedMu sync.Mutex
	checked   = map[string]time.Time{} // per resource, when this process last asked rate_limit
)

func noteChecked(resource string, now time.Time) {
	checkedMu.Lock()
	checked[resource] = now
	checkedMu.Unlock()
}

// recheckDue says this process hasn't asked about resource within
// limitRecheck, and counts this as asking.
func recheckDue(resource string, now time.Time) bool {
	checkedMu.Lock()
	defer checkedMu.Unlock()
	if now.Sub(checked[resource]) < limitRecheck {
		return false
	}
	checked[resource] = now
	return true
}

// stillSpent checks a long backoff against GitHub, at most every
// limitRecheck per process: when rate_limit shows allowance left, the
// backoff is dropped (for every process) and false is returned. No answer
// keeps it.
func stillSpent(resource string, until, now time.Time) bool {
	if until.Sub(now) <= limitFallback || ghStopped() || !recheckDue(resource, now) {
		return true
	}
	a, ok := askAllowance(resource)
	if !ok || a.spent() {
		return true
	}
	// GraphQL's reading comes from its own headers, the counters it
	// enforces, so allowance left only drops the backoff when it is the
	// counter that set it (the same reset): the other counter having points
	// says nothing about the spent one. /rate_limit (every other resource)
	// has given readings that never matched, so any reading with allowance
	// left drops it, as before.
	if resource == "graphql" && !sameReset(a.Reset, until) {
		return true
	}
	clearRateLimit(resource, until)
	state.LogActivity("gh rate limit: %s has %d of %d left, dropping the backoff until %s", resource, a.Remaining, a.Limit, until.UTC().Format("15:04:05 UTC"))
	return false
}

// limitProbes is how many times a GraphQL refusal is probed for a spent
// counter (each probe is a dry run: at most 1 point, nothing when refused).
const limitProbes = 3

// sameReset says a reading's reset is the backoff's end: the backoff was
// set to that counter's reset (to the second, as the header gives it).
func sameReset(reset int64, until time.Time) bool {
	d := reset - until.Unix()
	return d >= -1 && d <= 1
}

// clearRateLimit drops resource's backoff if it still ends at until (a
// later one another process recorded stands).
func clearRateLimit(resource string, until time.Time) {
	l := loadGHLimits()
	if t, ok := l[resource]; !ok || !t.Equal(until) {
		return
	}
	delete(l, resource)
	if err := WriteJSON(ghLimitPath(), l); err != nil {
		state.LogActivity("gh rate limit: couldn't drop the backoff: %v", err)
	}
}

// refused records a rate-limit refusal of resource: the backoff limitReset
// chooses, shared through ghLimitPath, and a line in the activity log
// saying what GitHub said and why that long.
func refused(resource, who string, err error) *RateLimitedError {
	until, why := limitReset(resource, time.Now())
	noteRateLimit(resource, until)
	state.LogActivity("gh rate limit: %s refused %s (%s), not asking until %s: %s", resource, who, why, until.UTC().Format("15:04:05 UTC"), transcript.Truncate(strings.TrimSpace(err.Error()), 200))
	return &RateLimitedError{Resource: resource, Until: until, Err: err}
}

// noteRateLimit records that resource is limited until until, keeping a
// later time another process recorded. Written whole through a temp file;
// two processes racing can lose one entry, which costs one more refusal.
func noteRateLimit(resource string, until time.Time) {
	l := loadGHLimits()
	if l[resource].After(until) {
		return
	}
	l[resource] = until
	for k, t := range l {
		if !t.After(time.Now()) {
			delete(l, k)
		}
	}
	if err := WriteJSON(ghLimitPath(), l); err != nil {
		state.LogActivity("gh rate limit: couldn't record the backoff: %v", err)
	}
}

// ghCall is RunGH that honours the shared backoff: while the resource is
// limited it fails at once without running gh, and a rate-limit refusal
// starts a backoff until GitHub's reset time.
func ghCall(args ...string) ([]byte, error) {
	if ghStopped() {
		return nil, ErrStopped
	}
	resource := ghResource(args)
	if until, ok := limitedUntil(resource, time.Now()); ok {
		return nil, &RateLimitedError{Resource: resource, Until: until}
	}
	countCall(resource)
	out, err := RunGH(args...)
	if err != nil && rateLimitRefusal(err) {
		return out, refused(resource, "gh "+strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return out, err
}

// WriteJSON writes v to path whole, through a unique temp file.
func WriteJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
