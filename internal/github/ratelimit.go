package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	// limitFallback is the first backoff when GitHub's reset time can't be
	// read, or a secondary limit (which has none) was hit. Each refusal in
	// a row doubles it (secondaryWait), up to secondaryMax.
	limitFallback = time.Minute
	// secondaryMax caps a secondary-limit backoff, Retry-After included:
	// GitHub has kept one in force for about 20 minutes.
	secondaryMax = 30 * time.Minute
	// strikeForget: a secondary-limit refusal this long after the last
	// starts the count again, as a success does.
	strikeForget = time.Hour
	// limitMax caps a backoff: the primary limit resets within the hour.
	limitMax = time.Hour + time.Minute
)

// secondaryWait is the backoff after the nth secondary-limit refusal in a
// row: limitFallback, doubled each time, at most secondaryMax.
func secondaryWait(n int) time.Duration {
	d := limitFallback
	for i := 1; i < n && d < secondaryMax; i++ {
		d *= 2
	}
	return min(d, secondaryMax)
}

// limitStrike is a run of secondary-limit refusals of one resource, shared
// by every ccs process through ghLimitPath.
type limitStrike struct {
	N     int       `json:"n"`     // refusals in a row
	At    time.Time `json:"at"`    // the last one
	Until time.Time `json:"until"` // the backoff it set
}

// strikesKey holds the strikes in ghLimitPath, beside each resource's
// backoff end; no resource has that name.
const strikesKey = "secondary"

// ghLimits is ghLimitPath's content: per resource, when ccs may ask again
// (until), and its run of secondary-limit refusals (strikes).
type ghLimits struct {
	until   map[string]time.Time
	strikes map[string]limitStrike
}

func (l ghLimits) MarshalJSON() ([]byte, error) {
	m := map[string]any{}
	for k, t := range l.until {
		m[k] = t
	}
	if len(l.strikes) > 0 {
		m[strikesKey] = l.strikes
	}
	return json.Marshal(m)
}

// UnmarshalJSON reads the file key by key, so a key it can't read (from
// another version) costs only that key.
func (l *ghLimits) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	l.until, l.strikes = map[string]time.Time{}, map[string]limitStrike{}
	for k, v := range raw {
		if k == strikesKey {
			json.Unmarshal(v, &l.strikes)
			continue
		}
		var t time.Time
		if json.Unmarshal(v, &t) == nil {
			l.until[k] = t
		}
	}
	if l.strikes == nil {
		l.strikes = map[string]limitStrike{}
	}
	return nil
}

// loadGHState reads ghLimitPath without the lock: it is only ever replaced
// whole, so a reader sees one version or the other.
func loadGHState() ghLimits {
	var l ghLimits
	b, err := os.ReadFile(ghLimitPath())
	if err != nil || json.Unmarshal(b, &l) != nil {
		return ghLimits{until: map[string]time.Time{}, strikes: map[string]limitStrike{}}
	}
	return l
}

// withGHLimits runs f on ghLimitPath under an exclusive flock (beside it,
// .lock) and saves it whole if f says it changed, so processes counting
// refusals at once never lose one. A lock that can't be taken goes on
// without it: one lost update costs one more refusal, never a stuck call.
func withGHLimits(f func(l *ghLimits) bool) {
	path := ghLimitPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		if lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600); err == nil {
			defer lock.Close()
			if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) == nil {
				defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
			}
		}
	}
	l := loadGHState()
	if !f(&l) {
		return
	}
	if err := WriteJSON(path, l); err != nil {
		state.LogActivity("gh rate limit: couldn't record the backoff: %v", err)
	}
}

// ghResource is the rate-limit bucket a gh command spends: search, graphql
// or core (the rest of the REST API).
func ghResource(args []string) string {
	if len(args) > 1 && args[0] == "pr" {
		switch args[1] {
		case "ready", "close", "reopen":
			return "graphql"
		}
	}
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

// loadGHLimits is each resource's backoff end.
func loadGHLimits() map[string]time.Time { return loadGHState().until }

// limitedUntil is when resource may be asked again, if that's after now.
func limitedUntil(resource string, now time.Time) (time.Time, bool) {
	l := loadGHState()
	until, ok := l.until[resource]
	// past, or beyond any real reset (a clock jump, a bad file): ignored, so
	// it can never hold for longer than limitMax
	if !ok || !until.After(now) || until.After(now.Add(limitMax)) {
		return time.Time{}, false
	}
	// A secondary limit's backoff is never checked against rate_limit,
	// which shows allowance left all through one.
	if s, ok := l.strikes[resource]; ok && s.Until.Equal(until) {
		return until, true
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
	return rateLimitText(err.Error()) || strings.Contains(err.Error(), "(HTTP 429)")
}

func rateLimitText(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "rate limit exceeded") || strings.Contains(s, "rate limit already exceeded") || secondaryText(s)
}

// secondaryText says GitHub's message names its secondary (abuse) limit:
// "You have exceeded a secondary rate limit", or the older "You have
// triggered an abuse detection mechanism". s is lower case.
func secondaryText(s string) bool {
	return strings.Contains(s, "secondary rate limit") || strings.Contains(s, "abuse detection")
}

// refusalOf says a failed gh call was refused for a rate limit, and returns
// the error to record: gh's error, or, for gh api -i output whose status is
// 429 or a 403 whose message (never anything else in the body) says so,
// that error with GitHub's message added.
func refusalOf(out []byte, err error) (error, bool) {
	if err == nil {
		return nil, false
	}
	if rateLimitRefusal(err) {
		return err, true
	}
	if !bytes.HasPrefix(out, []byte("HTTP/")) {
		return nil, false
	}
	status, _, body := splitHTTP(out)
	msg := graphqlRefusal(body)
	switch {
	case status == 403 && msg != "":
		return fmt.Errorf("%w: %s", err, msg), true
	case status == 429:
		return fmt.Errorf("%w: HTTP 429 %s", err, msg), true
	}
	return nil, false
}

// retryAfterHeader is the wait gh api -i output's Retry-After header asks
// for, in seconds or as an HTTP date; 0 when there is none.
func retryAfterHeader(out []byte, now time.Time) time.Duration {
	v := httpHeader(out, "Retry-After")
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		return max(time.Duration(n)*time.Second, 0)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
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
	until, why, _ := allowanceReset(resource, now)
	return until, why
}

// allowanceReset is limitReset, also saying whether the allowance is spent
// (hourly): when it isn't, the refusal was a secondary limit or unknown, and
// refused backs off by secondaryWait instead of until.
func allowanceReset(resource string, now time.Time) (until time.Time, why string, hourly bool) {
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
		return now.Add(limitFallback), "rate_limit unreadable", false
	}
	reset := time.Unix(a.Reset, 0)
	why = fmt.Sprintf("%d of %d left", a.Remaining, a.Limit)
	if !a.spent() || !reset.After(now) {
		return now.Add(limitFallback), why + ": not the hourly allowance", false
	}
	if reset.After(now.Add(limitMax)) {
		return now.Add(limitMax), why, true
	}
	return reset, why, true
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
	withGHLimits(func(l *ghLimits) bool {
		if t, ok := l.until[resource]; !ok || !t.Equal(until) {
			return false
		}
		delete(l.until, resource)
		return true
	})
}

// refused records a rate-limit refusal of resource with no Retry-After
// known (refusedAfter).
func refused(resource, who string, err error) *RateLimitedError {
	return refusedAfter(resource, who, err, 0)
}

// refusedAfter records a rate-limit refusal of resource, shared through
// ghLimitPath, and logs the backoff once: how long and why. A spent hourly
// allowance waits for its reset (allowanceReset). Anything else (GitHub
// naming its secondary limit, which is never probed, or allowance left, or
// no answer) is a secondary limit: limitFallback doubled for each refusal
// in a row (secondaryWait), or GitHub's Retry-After when it gave one, at
// most secondaryMax.
func refusedAfter(resource, who string, err error, retry time.Duration) *RateLimitedError {
	now := time.Now()
	msg := transcript.Truncate(strings.TrimSpace(err.Error()), 200)
	var until time.Time
	why, hourly := "GitHub says secondary rate limit", false
	if !secondaryText(strings.ToLower(err.Error())) {
		until, why, hourly = allowanceReset(resource, now)
	}
	if hourly {
		noteRateLimit(resource, until)
		state.LogActivity("gh rate limit: %s refused %s (%s), backing off %s, not asking until %s: %s", resource, who, why, until.Sub(now).Round(time.Second), until.UTC().Format("15:04:05 UTC"), msg)
		return &RateLimitedError{Resource: resource, Until: until, Err: err}
	}
	s, fresh := noteSecondary(resource, now, retry)
	if fresh {
		how := fmt.Sprintf("refusal %d in a row", s.N)
		if retry > 0 {
			how = fmt.Sprintf("Retry-After %s, %s", retry, how)
		}
		state.LogActivity("gh rate limit: %s refused %s (%s; %s), backing off %s, not asking until %s: %s", resource, who, why, how, s.Until.Sub(now).Round(time.Second), s.Until.UTC().Format("15:04:05 UTC"), msg)
	}
	return &RateLimitedError{Resource: resource, Until: s.Until, Err: err}
}

// noteSecondary counts a secondary-limit refusal of resource and records
// its backoff, under the lock. A refusal while another process's backoff
// from the same run still stands (both asked before it was written) is the
// same refusal: it counts once, and fresh is false. A run whose last
// refusal is over strikeForget old starts again.
func noteSecondary(resource string, now time.Time, retry time.Duration) (s limitStrike, fresh bool) {
	withGHLimits(func(l *ghLimits) bool {
		s = l.strikes[resource]
		if s.Until.After(now) {
			return false
		}
		if now.Sub(s.At) > strikeForget {
			s.N = 0
		}
		s.N++
		wait := secondaryWait(s.N)
		if retry > 0 {
			wait = min(retry, secondaryMax)
		}
		s.At, s.Until, fresh = now, now.Add(wait), true
		l.strikes[resource] = s
		if !l.until[resource].After(s.Until) {
			l.until[resource] = s.Until
		}
		prune(l, now)
		return true
	})
	return s, fresh
}

// noteAnswered ends resource's run of secondary-limit refusals after a call
// that began at start (once that run's backoff was over) was answered, so
// the next refusal backs off limitFallback again. Read without the lock
// first: the usual case, no run, costs one small read and no write.
func noteAnswered(resource string, start time.Time) {
	if s, ok := loadGHState().strikes[resource]; !ok || s.Until.After(start) {
		return
	}
	var n int
	withGHLimits(func(l *ghLimits) bool {
		s, ok := l.strikes[resource]
		if !ok || s.Until.After(start) {
			return false
		}
		n = s.N
		delete(l.strikes, resource)
		return true
	})
	if n > 0 {
		state.LogActivity("gh rate limit: %s answered again after %d secondary-limit refusal(s) in a row; the next backs off %s", resource, n, limitFallback)
	}
}

// noteRateLimit records that resource is limited until until, keeping a
// later time another process recorded.
func noteRateLimit(resource string, until time.Time) {
	withGHLimits(func(l *ghLimits) bool {
		if l.until[resource].After(until) {
			return false
		}
		l.until[resource] = until
		prune(l, time.Now())
		return true
	})
}

// prune drops backoffs that have ended and runs of refusals past
// strikeForget.
func prune(l *ghLimits, now time.Time) {
	for k, t := range l.until {
		if !t.After(now) {
			delete(l.until, k)
		}
	}
	for k, s := range l.strikes {
		if now.Sub(s.At) > strikeForget {
			delete(l.strikes, k)
		}
	}
}

// ghCall is RunGH that honours the shared backoff: while the resource is
// limited it fails at once without running gh, and a rate-limit refusal
// starts a backoff (refusedAfter, with gh api -i's Retry-After when the
// output carries it). An answered call ends a run of secondary-limit
// refusals (noteAnswered); a 304 from ghGet counts as answered. While this
// machine can't reach GitHub it fails at once too (reaching, offline.go).
func ghCall(args ...string) ([]byte, error) {
	if ghStopped() {
		return nil, ErrStopped
	}
	resource := ghResource(args)
	start := time.Now()
	if until, ok := limitedUntil(resource, start); ok {
		return nil, &RateLimitedError{Resource: resource, Until: until}
	}
	out, err := reaching(isRead(args), func() ([]byte, error) {
		countCall(resource)
		return RunGH(args...)
	})
	if rerr, ok := refusalOf(out, err); ok {
		return out, refusedAfter(resource, "gh "+strings.Join(args[:min(len(args), 2)], " "), rerr, retryAfterHeader(out, time.Now()))
	}
	if status, _, _ := splitHTTP(out); err == nil || status == 304 && bytes.HasPrefix(out, []byte("HTTP/")) {
		noteAnswered(resource, start)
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
