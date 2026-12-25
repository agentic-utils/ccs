package mcp

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// What happened while the user was away: the spell, its summary, and
// away.json, which keeps the last use of any ccs and the last summary. The
// list's ^T H (internal/tui/away.go) claims a spell and shows it; ccs
// serve's page only reads. No GitHub, no model call.

const (
	AwayAfter   = time.Hour
	awayReadMax = 32 << 20         // most of the events file read, from its end
	awayGapMin  = 10 * time.Minute // shorter gaps in ccs watch aren't worth a line
	awayTextMax = 400              // runes of a row's text kept
)

// AwaySpell is one time away.
type AwaySpell struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Version string    `json:"version,omitempty"` // the ccs last used before it
}

// AwaySummary is what happened in a spell; how much needs you now is worked
// out as it's drawn.
type AwaySummary struct {
	AwaySpell
	Merged    []AwayRow     `json:"merged,omitempty"`   // repo#N and its short title
	Finished  []AwayRow     `json:"finished,omitempty"` // a session and how it ended
	Stuck     []AwayStuck   `json:"stuck,omitempty"`
	Unwatched time.Duration `json:"unwatched,omitempty"` // how long ccs watch wasn't running
	Stopped   bool          `json:"stopped,omitempty"`   // it wasn't running at the end either
	Cut       bool          `json:"cut,omitempty"`       // the events file was too long to read back to From
}

type AwayRow struct {
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}

// AwayStuck is the sessions stuck for one reason.
type AwayStuck struct {
	Why   string   `json:"why"`
	Names []string `json:"names"`
}

// AwayFile is away.json: the last use of any ccs, with its version, and the
// last summary that had something to say, for ^T H.
type AwayFile struct {
	Used    time.Time    `json:"used"`
	Version string       `json:"version,omitempty"`
	Last    *AwaySummary `json:"last,omitempty"`
}

// AwayRaw is what a spell's summary is made from besides the loaded sessions.
type AwayRaw struct {
	Events  [][]byte
	Cut     bool
	Gap     time.Duration
	Stopped bool
	Watched bool // ccs watch is something this user runs: it ran in the day before the spell, or during it
}

func awayPath() string { return filepath.Join(filepath.Dir(state.SettingsPath), "away.json") }

// WithAway runs f on away.json under its lock, saving it when f says so.
func WithAway(f func(*AwayFile) bool) error {
	path := awayPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var a AwayFile
	if err := state.ReadRecord(path, &a); state.Unreadable(err) {
		return err
	}
	if !f(&a) {
		return nil
	}
	return state.SaveRecord(path, a)
}

func LoadAway() (a AwayFile) {
	state.ReadRecord(awayPath(), &a)
	return a
}

// ClaimAway writes down a use at now and returns the spell it ended, if any:
// only the first ccs to ask gets it. The first use ever ends none.
func ClaimAway(now time.Time) (*AwaySpell, error) {
	var s *AwaySpell
	err := WithAway(func(a *AwayFile) bool {
		if !a.Used.IsZero() && now.Sub(a.Used) >= AwayAfter {
			s = &AwaySpell{From: a.Used, To: now, Version: a.Version}
		}
		if now.After(a.Used) {
			a.Used = now
		}
		a.Version = state.Version
		return true
	})
	if err != nil {
		return nil, err // it couldn't be written down, so the next use would end it again
	}
	return s, nil
}

// awayEvents are the kinds of event a summary is made from.
var awayEvents = []string{"merged", "session_stalled", "session_done", "session_active", "session_ended", "session_reaped"}

func ReadAway(s AwaySpell) AwayRaw {
	path := github.PREventsPath()
	lines, cut, err := github.EventsSince(path, s.From, awayReadMax, awayEvents...)
	if err != nil {
		state.LogActivity("away: couldn't read %s: %v", path, err)
	}
	r := AwayRaw{Events: lines, Cut: cut, Stopped: !github.PRWatchRunning()}
	runs := github.LoadWatchRuns()
	r.Gap = runs.Unwatched(s.From, s.To, awayGapMin)
	for _, x := range runs.Runs {
		r.Watched = r.Watched || x.Last.After(s.From.Add(-24*time.Hour))
	}
	return r
}

// Updated: ccs is a newer one than was last used before the spell.
func (s AwaySummary) Updated() bool { return s.Version != "" && s.Version != state.Version }

// AwaySession is a session as the caller's list has it.
type AwaySession struct {
	Conv   transcript.Conversation
	Name   string
	Live   bool
	Status string
}

// AwayLook is what a summary asks of its caller: the ids of the running
// sessions, a session by id (false when it isn't listed, its name then the
// id), and what is known of a PR.
type AwayLook struct {
	Live    []string
	Session func(id string) (AwaySession, bool)
	PR      func(url string) github.PRInfo
}

// awayEvent is a line of the events file, a PR's or a session's.
type awayEvent struct {
	At        time.Time `json:"at"`
	Event     string    `json:"event"`
	PR        string    `json:"pr"`
	Title     string    `json:"title"`
	Session   string    `json:"session"`
	SessionID string    `json:"session_id"`
	Reason    string    `json:"reason"`
}

// awaySession is where the events leave one session.
type awaySession struct {
	id, name    string
	at          time.Time
	stuck, said string // why it stalled; what it said on finishing
	ended, done bool
}

// SummariseAway is what the events and the loaded sessions say of s.
func SummariseAway(s AwaySpell, raw AwayRaw, look AwayLook) AwaySummary {
	created := func(u string) string { return look.PR(u).CreatedAt }
	out := AwaySummary{AwaySpell: s, Unwatched: raw.Gap, Cut: raw.Cut}
	out.Stopped = raw.Stopped && raw.Gap > 0
	var merged []awayEvent
	byID := map[string]*awaySession{}
	for _, line := range raw.Events { // in the order they were written
		var e awayEvent
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if e.Event == "merged" {
			if e.PR != "" && !slices.ContainsFunc(merged, func(o awayEvent) bool { return github.SamePR(o.PR, e.PR, created) }) {
				merged = append(merged, e)
			}
			continue
		}
		if e.SessionID == "" {
			continue
		}
		x := byID[e.SessionID]
		if x == nil {
			x = &awaySession{id: e.SessionID}
			byID[e.SessionID] = x
		}
		x.name, x.at = cmp.Or(e.Session, x.name), e.At
		switch e.Event {
		case "session_active":
			x.stuck, x.said, x.done, x.ended = "", "", false, false
		case "session_stalled":
			x.stuck, x.done = StuckWords(e.Reason), false
		case "session_done":
			x.stuck, x.done, x.said = "", true, strings.TrimPrefix(e.Reason, "says it's finished: ")
		case "session_ended", "session_reaped":
			x.ended = true
		}
	}

	running := map[string]bool{} // names: a session restarted or cleared isn't finished
	for _, id := range look.Live {
		c, _ := look.Session(id)
		running[c.Name] = true
	}
	var finished []*awaySession
	stuck := map[string][]string{}
	for id, x := range byID {
		c, listed := look.Session(id)
		conv, status := c.Conv, c.Status
		if listed && (conv.Headless() || conv.Kind == transcript.KindSubagent) || transcript.IsReorgRun(x.name) {
			continue
		}
		x.name = OneLine(cmp.Or(x.name, c.Name), 60)
		switch {
		case c.Live && x.stuck != "":
			if status == "waiting" || status == "busy" && x.stuck != stuckSilent || status == "idle" && conv.AskedLast() {
				continue // working again, or in "needs you now"
			}
			if conv.LastError == "" { // else counted below, by its error
				stuck[x.stuck] = append(stuck[x.stuck], x.name)
			}
		case x.ended && !c.Live && !running[x.name], x.done && c.Live && status != "busy" && status != "waiting":
			if x.said == "" && listed {
				x.said = outcomeOf(conv, x.name)
			}
			finished = append(finished, x)
		}
	}
	for _, id := range look.Live { // stopped by an error, whether or not ccs watch ran
		x, listed := look.Session(id)
		if !listed {
			continue
		}
		c := x.Conv
		at, err := time.Parse(time.RFC3339, c.LastErrorTs)
		if st := x.Status; err != nil || c.LastError == "" || at.Before(s.From) || at.After(s.To) || st == "busy" || st == "waiting" || c.Headless() || c.Kind == transcript.KindSubagent {
			continue
		}
		why := ErrorWords(c.LastError)
		stuck[why] = append(stuck[why], OneLine(x.Name, 60))
	}
	for why, names := range stuck {
		slices.Sort(names)
		out.Stuck = append(out.Stuck, AwayStuck{why, names})
	}
	slices.SortFunc(out.Stuck, func(a, b AwayStuck) int { // the vaguest reason last, then the most sessions first
		vague := func(x AwayStuck) int {
			if x.Why == stuckQuiet {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(vague(a), vague(b)), cmp.Compare(len(b.Names), len(a.Names)), strings.Compare(a.Why, b.Why))
	})

	slices.SortFunc(finished, func(a, b *awaySession) int { // the latest first
		return cmp.Or(b.at.Compare(a.at), strings.Compare(a.name, b.name))
	})
	for _, x := range finished {
		out.Finished = append(out.Finished, AwayRow{x.name, OneLine(plainText(x.said), awayTextMax)})
	}
	slices.SortStableFunc(merged, func(a, b awayEvent) int { // a repo's together, in number order
		return cmp.Or(strings.Compare(repoOf(a.PR), repoOf(b.PR)), cmp.Compare(len(a.PR), len(b.PR)), strings.Compare(a.PR, b.PR))
	})
	for _, e := range merged {
		title := cmp.Or(e.Title, look.PR(e.PR).Title)
		out.Merged = append(out.Merged, AwayRow{github.PRName(e.PR), OneLine(github.ShortTitle(github.PRInfo{Title: title}), awayTextMax)})
	}
	return out
}

func repoOf(url string) string {
	repo, _, _ := strings.Cut(github.PRName(url), "#")
	return strings.ToLower(repo)
}

// Why a session is stuck, in words, so sessions stuck alike share a line.
const (
	stuckSilent = "silent part way through a turn"
	stuckTodos  = "stopped with open todos"
	stuckQuiet  = "went quiet without saying it's finished"
)

var stallError = regexp.MustCompile(`ended on an API error \((.*)\) `)

// StuckWords is a session_stalled event's reason in a few words.
func StuckWords(reason string) string {
	if e := stallError.FindStringSubmatch(reason); e != nil {
		return ErrorWords(e[1])
	}
	switch {
	case strings.HasPrefix(reason, "mid-turn for "):
		return stuckSilent
	case strings.Contains(reason, "open todo"):
		return stuckTodos
	}
	// "idle 20m, app#3 checks failing; won't be closed automatically: ..."
	_, why, _ := strings.Cut(reason, ", ")
	why, _, _ = strings.Cut(why, ";")
	if why = strings.TrimSpace(why); why == "" || why == "nothing pending" {
		return stuckQuiet
	}
	return OneLine("stopped with "+why, 80)
}

// ErrorWords is an API error (Conversation.LastError) in words.
func ErrorWords(e string) string {
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(strings.ToLower(e), w) })
	}
	switch {
	case has("authentication", "oauth", "401", "login"):
		return "login expired"
	case has("rate_limit", "429", "usage limit"):
		return "hit the usage limit"
	case has("computer_slept"):
		return "cut off when the Mac slept"
	case has("overloaded", "529"):
		return "Claude was overloaded"
	case has("prompt_too_long", "too long"):
		return "ran out of context"
	case has("server_error", "500", "502", "503", "504"):
		return "Claude's API failed"
	}
	return OneLine("stopped by an error: "+e, 80)
}

var (
	awaySentence = regexp.MustCompile(`[.!?](\s|$)`)
	markdown     = strings.NewReplacer("**", "", "`", "", "__", "")
	listLead     = regexp.MustCompile(`^(#+|[-*>]|\d+\.)\s+`)
	handedOver   = regexp.MustCompile(`(?i)\bhand(ed|ing)?[ -]?(it |this |everything )?(over|back)\b|\bhandover\b`)
)

// plainText is one line of a reply without its markdown marks.
func plainText(s string) string {
	return markdown.Replace(listLead.ReplaceAllString(strings.TrimSpace(s), ""))
}

// outcomeOf is how c ended in its own words: the first full sentence of its
// latest reply that has one and isn't only about handing over, else its
// topic when that isn't just its name.
func outcomeOf(c transcript.Conversation, name string) string {
	seen := 0
	for i := len(c.Messages) - 1; i >= 0 && seen < 4; i-- {
		if c.Messages[i].Role != "assistant" {
			continue
		}
		seen++
		s := plainText(FirstLine(c.Messages[i].Text))
		if at := awaySentence.FindStringIndex(s); at != nil {
			s = s[:at[0]+1]
		}
		if len([]rune(s)) >= 25 && !strings.HasSuffix(s, ":") && !handedOver.MatchString(s) {
			return s
		}
	}
	if t := transcript.GetTopic(c); t != name {
		return t
	}
	return ""
}

// AwayFor is a spell's length: "3h 10m", "2d 4h".
func AwayFor(d time.Duration) string {
	d = d.Round(time.Minute)
	h, mins := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h >= 48:
		return strings.TrimSuffix(fmt.Sprintf("%dd %dh", h/24, h%24), " 0h")
	case h > 0:
		return strings.TrimSuffix(fmt.Sprintf("%dh %dm", h, mins), " 0m")
	}
	return fmt.Sprintf("%dm", mins)
}
