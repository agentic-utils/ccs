package mcp

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/agentic-utils/ccs/internal/usage"
)

// Where the Claude allowance goes: `ccs usage`, the session_usage tool and
// the list's ^T E, all from one UsageReport. The percentages of the limits
// are Claude's own. A session's part is an estimate: its share of the use
// ccs can see in this Mac's transcripts, worded so everywhere, since the
// allowance also pays for what ccs can't see (UsageUnseen).

// UsageUnseen is what the shares leave out.
const UsageUnseen = "ccs can't see claude.ai chats, cloud sessions, other computers or anyone else on the account."

// UsagePeriod is a stretch of time use is added up over.
type UsagePeriod int

const (
	UsageWeek   UsagePeriod = iota // since the weekly limit last reset
	UsageWindow                    // this 5-hour window
	UsageToday
	usagePeriods
)

// UsagePeriods is every period, in the order they're offered.
var UsagePeriods = []UsagePeriod{UsageWeek, UsageWindow, UsageToday}

func (p UsagePeriod) String() string {
	return [...]string{"this week", "in this 5-hour window", "today"}[p]
}

func (p UsagePeriod) key() string { return [...]string{"week", "window", "today"}[p] }

// UsageReport is where the use went.
type UsageReport struct {
	Codex   *transcript.CodexLimits
	At      time.Time
	ReadAt  time.Time                // when the transcripts were last added up
	Limits  []UsageLimit             // the weekly limit, then the 5-hour one; none when ccs has no figures
	From    [usagePeriods]time.Time  // when each period began
	Total   [usagePeriods]usage.Sums // everything ccs can see on this account
	Other   [usagePeriods]float64    // left out: known to be on another account
	Unknown [usagePeriods]float64    // part of Total that ccs can't tie to an account
	// All is every session with use in any period, Top those with no parent
	// here; each has its own below it.
	All, Top []*UsageSession
}

// UsageLimit is one real limit and where it is heading.
type UsageLimit struct {
	Period  UsagePeriod
	Percent float64
	Resets  time.Time
	At      time.Time // when Claude gave it
	Over    bool      // it has reset since, so Percent is history
	Paced   bool      // there's enough to tell a pace from
	Look    string    // what the pace is over
	Ahead   float64   // the percentage at the reset, at that pace
	RunsOut time.Time // when it reaches 100% before the reset, else zero
}

// UsageSession is one session's use. Sessions the user gave one name (a
// /clear starts a new conversation) are one.
type UsageSession struct {
	Key      string // tells it from the others
	Name     string
	IDs      []string // its conversations, the most used first
	Cwd      string
	Running  bool
	Status   string // when running: busy, idle, waiting
	Parent   *UsageSession
	Children []*UsageSession
	Own      [usagePeriods]usage.Sums
	Tree     [usagePeriods]usage.Sums // its own and everything below it
	Sub      [usagePeriods]float64    // of Own: its subagents'
	Notice   [usagePeriods]usage.Sums // of Own: turns a notice started
	models   [usagePeriods]map[string]float64
	named    bool // called what the user or a launch named it
	byID     map[string]usageContribution
	parentID string // recorded destination for a parent with no use of its own
}

type usageContribution struct {
	total float64 // preserve the existing order across periods
	cost  [usagePeriods]float64
}

// UsageOpts are BuildUsage's inputs, stubbed in tests.
type UsageOpts struct {
	Now     time.Time
	Record  usage.Record
	Reading usage.Reading // zero: none
	History []usage.Reading
	Parents sessions.ParentsFile
	Live    map[string]sessions.LiveSession
}

// LoadUsage reads what BuildUsage needs from ccs's files.
func LoadUsage(now time.Time, live map[string]sessions.LiveSession) (UsageOpts, error) {
	rec, err := usage.Load()
	if err != nil {
		return UsageOpts{}, err
	}
	o := UsageOpts{Now: now, Record: rec, Parents: sessions.LoadParents(), Live: live}
	if account := sessions.AccountKey(sessions.DefaultClaudeJSON()); account != "" {
		if h := usage.Readings(account); len(h) > 0 {
			o.History, o.Reading = h, h[len(h)-1]
		}
		o.Reading.Account = account
	}
	return o, nil
}

const (
	weekLong   = 7 * 24 * time.Hour
	windowLong = 5 * time.Hour
)

// BuildUsage works the report out.
func BuildUsage(o UsageOpts) UsageReport {
	r := UsageReport{At: o.Now, ReadAt: o.Record.ReadAt}
	y, m, d := o.Now.Local().Date()
	r.From = [usagePeriods]time.Time{
		periodStart(o.Reading.Week, weekLong, o.Now), periodStart(o.Reading.Session, windowLong, o.Now),
		time.Date(y, m, d, 0, 0, 0, 0, time.Local),
	}
	by := map[string]*UsageSession{}
	get := func(name string, named bool, id string) *UsageSession {
		k := id
		if named {
			k = "name:" + name
		}
		s := by[k]
		if s == nil {
			s = &UsageSession{Key: k, Name: cmp.Or(name, id), named: named, byID: make(map[string]usageContribution)}
			by[k] = s
		}
		return s
	}
	var mine []usage.Row
	for _, row := range o.Record.Rows {
		other := row.Account != "" && o.Reading.Account != "" && row.Account != o.Reading.Account
		if !other {
			mine = append(mine, row)
		}
		n := o.Record.Names[row.Session]
		live, running := o.Live[row.Session]
		if running && live.Stat.Name != "" {
			n.Name, n.Custom = live.Stat.Name, true
		}
		for _, p := range UsagePeriods {
			if row.At < r.From[p].Truncate(time.Minute).Unix() {
				continue
			}
			if other {
				r.Other[p] += row.Cost
				continue
			}
			r.Total[p].Add(row.Sums)
			if row.Account == "" {
				r.Unknown[p] += row.Cost
			}
			s := get(n.Name, n.Custom, row.Session)
			s.Own[p].Add(row.Sums)
			contributed := s.byID[row.Session]
			contributed.total += row.Cost
			contributed.cost[p] += row.Cost
			s.byID[row.Session] = contributed
			s.Cwd = cmp.Or(n.Cwd, s.Cwd)
			if running {
				s.Running, s.Status = true, live.Stat.Status
			}
			if row.Sub {
				s.Sub[p] += row.Cost
			}
			if row.Notice {
				s.Notice[p].Add(row.Sums)
			}
			if s.models[p] == nil {
				s.models[p] = map[string]float64{}
			}
			s.models[p][row.Model] += row.Cost
		}
	}
	for _, s := range by {
		for id := range s.byID {
			s.IDs = append(s.IDs, id)
		}
		slices.SortFunc(s.IDs, func(a, b string) int { return cmp.Or(cmp.Compare(s.byID[b].total, s.byID[a].total), cmp.Compare(a, b)) })
	}
	// Who is under whom, as launch-parents.json has it. A parent with no use
	// of its own in any period still heads its tree.
	list := make([]*UsageSession, 0, len(by))
	for _, s := range by {
		list = append(list, s)
	}
	for i := 0; i < len(list); i++ {
		s, id, name := list[i], "", ""
		if len(list[i].IDs) > 0 {
			id = s.IDs[0]
		}
		if s.named {
			name = s.Name
		}
		rec, ok := o.Parents.RecordFor(name, id)
		if !ok || rec.Parent == "" && rec.ParentID == "" {
			continue
		}
		var parent *UsageSession
		if rec.Parent != "" {
			parent = by["name:"+rec.Parent]
		}
		if parent == nil {
			parent = by[rec.ParentID]
		}
		if parent == nil && rec.Parent != "" {
			parent = get(rec.Parent, true, "")
			if live, ok := o.Live[rec.ParentID]; ok {
				parent.Running, parent.Status = true, live.Stat.Status
			}
			list = append(list, parent)
		}
		for up := parent; up != nil; up = up.Parent {
			if up == s { // two sessions above each other: neither is
				parent = nil
				break
			}
		}
		if parent != nil {
			s.Parent = parent
			s.parentID = rec.ParentID
			parent.Children = append(parent.Children, s)
		}
	}
	r.All = list
	for _, s := range list {
		for up := s; up != nil; up = up.Parent {
			for p := range s.Own {
				up.Tree[p].Add(s.Own[p])
			}
		}
		if s.Parent == nil {
			r.Top = append(r.Top, s)
		}
	}
	if !o.Reading.At.IsZero() {
		if o.Reading.Week.Known() {
			r.Limits = append(r.Limits, outlook(UsageWeek, o.Reading.Week, weekLong, 24*time.Hour, "the last 24 hours", o, mine))
		}
		if o.Reading.Session.Known() {
			r.Limits = append(r.Limits, outlook(UsageWindow, o.Reading.Session, windowLong, time.Hour, "the last hour", o, mine))
		}
	}
	return r
}

// periodStart is when a limit's stretch began: after its last known reset
// when that has passed, else a whole stretch ago.
func periodStart(l usage.Limit, long time.Duration, now time.Time) time.Time {
	switch {
	case l.Resets.IsZero():
		return now.Add(-long)
	case !l.Resets.After(now):
		return l.Resets
	}
	return l.Resets.Add(-long)
}

// outlook is where a limit is heading at the pace of the last look. The
// pace is from Claude's own percentages when ccs has kept enough of them.
// Else it's from the share of the use so far that came in that time.
func outlook(p UsagePeriod, l usage.Limit, long, look time.Duration, words string, o UsageOpts, rows []usage.Row) UsageLimit {
	at := o.Reading.At
	out := UsageLimit{Period: p, Percent: l.Percent, Resets: l.Resets, At: at, Look: words}
	if l.Resets.IsZero() {
		return out
	}
	if !l.Resets.After(o.Now) {
		out.Over = true
		return out
	}
	start := l.Resets.Add(-long)
	from := at.Add(-look)
	if from.Before(start) {
		from, out.Look = start, "this stretch so far"
	}
	span := at.Sub(from)
	if span < look/6 {
		return out // too soon to say
	}
	moved := -1.0
	for _, h := range o.History {
		was := h.Week
		if p == UsageWindow {
			was = h.Session
		}
		if h.At.Before(from.Add(-look/6)) || was.Resets.Sub(l.Resets).Abs() > time.Minute {
			continue
		}
		if at.Sub(h.At) >= span*2/3 {
			moved = (l.Percent - was.Percent) * float64(span) / float64(at.Sub(h.At))
		}
		break // the oldest in reach
	}
	if from.Equal(start) {
		moved = l.Percent
	}
	if moved < 0 {
		var all, late float64
		for _, r := range rows {
			if r.At < start.Unix() {
				continue
			}
			all += r.Cost
			if r.At >= from.Unix() {
				late += r.Cost
			}
		}
		if all == 0 {
			return out
		}
		moved = l.Percent * late / all
	}
	pace := moved / float64(span)
	out.Paced = true
	out.Ahead = l.Percent + pace*float64(l.Resets.Sub(at))
	if l.Percent < 100 && out.Ahead > 100 {
		out.RunsOut = at.Add(time.Duration((100 - l.Percent) / pace))
	}
	return out
}

// Text says how full the limit is and whether it lasts, in plain words.
func (l UsageLimit) Text(now time.Time) (used, ahead string) {
	name := map[UsagePeriod]string{UsageWeek: "Week", UsageWindow: "5 hours"}[l.Period]
	if l.Over {
		return name + ": reset " + usageWhen(l.Resets, now) + "; no figure since", ""
	}
	used = fmt.Sprintf("%s: %.0f%% used", name, l.Percent)
	if now.Sub(l.At) > 15*time.Minute {
		used += " as of " + usageWhen(l.At, now)
	}
	if l.Resets.IsZero() {
		return used, ""
	}
	used += ", resets " + usageWhen(l.Resets, now)
	switch {
	case l.Percent >= 100:
		return used, "Used up until then."
	case !l.Paced:
		return used, "Too soon to say whether it lasts."
	case !l.RunsOut.IsZero():
		return used, fmt.Sprintf("At the pace of %s it runs out about %s, %s before the reset.", l.Look, usageAbout(l.RunsOut, now), usageSpan(l.Resets.Sub(l.RunsOut)))
	}
	return used, fmt.Sprintf("At the pace of %s it lasts, reaching about %.0f%% by then.", l.Look, l.Ahead)
}

func usageWhen(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Format("2006-01-02") == now.Format("2006-01-02") {
		return t.Format("15:04")
	}
	if t.Sub(now).Abs() < 6*24*time.Hour {
		return t.Format("Mon 15:04")
	}
	return t.Format("2 Jan 15:04")
}

// usageAbout is a forecast's time, no finer than it can be trusted.
func usageAbout(t, now time.Time) string {
	if t.Sub(now) > 12*time.Hour {
		return usageWhen(t.Round(time.Hour), now)
	}
	return usageWhen(t.Round(10*time.Minute), now)
}

func usageSpan(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%.0f days", d.Hours()/24)
	case d >= 90*time.Minute:
		return fmt.Sprintf("%.0f hours", d.Hours())
	}
	return fmt.Sprintf("%.0f minutes", max(d.Minutes(), 1))
}

// Unseen is what the shares in p leave out or can't tell.
func (r UsageReport) Unseen(p UsagePeriod) string {
	if s := r.Share(p, r.Unknown[p]); s >= 10 {
		return UsageUnseen + fmt.Sprintf(" For about %.0f%% of what it sees, it doesn't know which account paid.", s)
	}
	return UsageUnseen
}

// Share is part of all ccs can see in p, as a percentage.
func (r UsageReport) Share(p UsagePeriod, cost float64) float64 {
	if r.Total[p].Cost == 0 {
		return 0
	}
	return 100 * cost / r.Total[p].Cost
}

// ShareText is Share to read: "18%", "under 1%", "" for nothing.
func (r UsageReport) ShareText(p UsagePeriod, cost float64) string {
	switch s := r.Share(p, cost); {
	case cost == 0:
		return ""
	case s < 0.95:
		return "<1%"
	default:
		return fmt.Sprintf("%.0f%%", s)
	}
}

// ConversationIDs returns the contributors in the displayed period, with
// live conversations first and then the most active. IDs retains the
// ordering across all periods used by the CLI and for grouping the tree.
func (s *UsageSession) ConversationIDs(p UsagePeriod, live map[string]bool) []string {
	var ids []string
	for _, id := range s.IDs {
		if s.byID[id].cost[p] > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		slices.SortStableFunc(ids, func(a, b string) int {
			if live[a] != live[b] {
				if live[a] {
					return -1
				}
				return 1
			}
			return cmp.Compare(s.byID[b].cost[p], s.byID[a].cost[p])
		})
		return ids
	}
	// A Codex parent can head a tree of Claude sessions without having
	// any Claude usage. Follow the recorded ID, never just a shared name.
	var parent string
	for _, child := range s.Children {
		if child.Tree[p].Cost <= 0 {
			continue
		}
		if child.parentID == "" || parent != "" && parent != child.parentID {
			return nil
		}
		parent = child.parentID
	}
	if parent != "" {
		return []string{parent}
	}
	return nil
}

// SortUsage orders sessions by use in p, the most first: their trees', or only
// their own. Those with none are left out.
func SortUsage(list []*UsageSession, p UsagePeriod, tree bool) []*UsageSession {
	of := func(s *UsageSession) float64 {
		if tree {
			return s.Tree[p].Cost
		}
		return s.Own[p].Cost
	}
	out := slices.DeleteFunc(slices.Clone(list), func(s *UsageSession) bool { return of(s) == 0 })
	slices.SortFunc(out, func(a, b *UsageSession) int {
		return cmp.Or(cmp.Compare(of(b), of(a)), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// Below is how many sessions under s had use in p, and how many run now.
func (s *UsageSession) Below(p UsagePeriod) (n, running int) {
	for _, c := range s.Children {
		if c.Own[p].Cost > 0 {
			n++
			if c.Running {
				running++
			}
		}
		cn, cr := c.Below(p)
		n, running = n+cn, running+cr
	}
	return n, running
}

// UsageWhy is one thing that makes a session expensive, and what would make
// it cheaper.
type UsageWhy struct {
	Short string `json:"short"` // for a row
	Text  string `json:"text"`
	Do    string `json:"do,omitempty"`
	part  float64
}

// Why says what made s's own use in p big, the largest part first. The
// parts overlap, so they don't add up. Nothing for a session that used
// little: any figure is noise there.
func (s *UsageSession) Why(p UsagePeriod) []UsageWhy {
	o := s.Own[p]
	if o.Cost == 0 || o.Replies < 10 {
		return nil
	}
	var out []UsageWhy
	add := func(cost, least float64, w UsageWhy) {
		if w.part = cost / o.Cost; w.part >= least {
			out = append(out, w)
		}
	}
	pc := func(cost float64) string { return fmt.Sprintf("%.0f%%", 100*cost/o.Cost) }
	if n := s.Notice[p]; n.Turns >= 5 {
		add(n.Cost, 0.4, UsageWhy{
			Short: "mostly woken by notices",
			Text:  fmt.Sprintf("%s of it was in turns started by notices and other sessions, not by you: %d came in.", pc(n.Cost), n.Turns),
			Do:    "Have it follow fewer PRs, threads and background tasks, or hear from fewer sessions.",
		})
	}
	if each := o.Context / int64(o.Replies); each >= 150_000 {
		add(o.Read, 0.4, UsageWhy{
			Short: fmt.Sprintf("long conversation, %s a step", transcript.FormatTokens(int(each))),
			Text:  fmt.Sprintf("%s of it was re-reading its own conversation, about %s tokens at every step.", pc(o.Read), transcript.FormatTokens(int(each))),
			Do:    "Run /compact in it, or carry on in a new session.",
		})
	}
	if o.Resends > 0 {
		again := "once"
		if o.Resends > 1 {
			again = fmt.Sprintf("%d times", o.Resends)
		}
		add(o.Resent, 0.15, UsageWhy{
			Short: "sent again after idling " + again,
			Text:  fmt.Sprintf("%s of it was sending the whole conversation again, %s, after an hour or more idle: Claude keeps it for an hour.", pc(o.Resent), again),
			Do:    "Run /compact before leaving it, or close it once it's done.",
		})
	}
	add(s.Sub[p], 0.25, UsageWhy{
		Short: "its subagents used " + pc(s.Sub[p]),
		Text:  pc(s.Sub[p]) + " of it was its subagents.",
		Do:    "Have it start fewer subagents, or run them on a cheaper model.",
	})
	var dear float64
	for m, c := range s.models[p] {
		if strings.Contains(m, "fable") || strings.Contains(m, "mythos") {
			dear += c
		}
	}
	add(dear, 0.25, UsageWhy{
		Short: "runs on Fable",
		Text:  pc(dear) + " of it was on Fable or Mythos, which cost about twice as much a token as Opus.",
		Do:    "Switch it to Opus or Sonnet with /model where that's enough.",
	})
	slices.SortStableFunc(out, func(a, b UsageWhy) int { return cmp.Compare(b.part, a.part) })
	return out
}

// Find is the session called name, or with that id.
func (r UsageReport) Find(name string) *UsageSession {
	for _, s := range r.All {
		if s.Name == name || slices.Contains(s.IDs, name) {
			return s
		}
	}
	return nil
}

// ---- ccs usage and session_usage ----

// readUsage brings the record up to date first. Stubbed in tests.
var readUsage = usage.Read

type usageJSON struct {
	Codex    *transcript.CodexLimits `json:"codex"`
	Gemini   string                  `json:"gemini"`
	At       time.Time               `json:"at"`
	ReadAt   time.Time               `json:"read_at"`
	Note     string                  `json:"note"`
	Limits   []usageLimitJSON        `json:"limits"`
	Periods  []usagePeriodJSON       `json:"periods"`
	Sessions []usageSessionJSON      `json:"sessions"`
}

type usageLimitJSON struct {
	Limit    string     `json:"limit"` // week or window
	Percent  float64    `json:"percent"`
	Resets   *time.Time `json:"resets,omitempty"`
	At       time.Time  `json:"at"`
	Ended    bool       `json:"ended,omitempty"`
	Forecast *float64   `json:"forecast_percent,omitempty"`
	RunsOut  *time.Time `json:"runs_out,omitempty"`
}

type usagePeriodJSON struct {
	Period         string    `json:"period"`
	From           time.Time `json:"from"`
	AccountUnknown float64   `json:"account_unknown_percent"`
}

type usageSessionJSON struct {
	Name        string             `json:"name"`
	IDs         []string           `json:"session_ids,omitempty"`
	Parent      string             `json:"parent,omitempty"`
	Running     bool               `json:"running"`
	Status      string             `json:"status,omitempty"`
	Cwd         string             `json:"cwd,omitempty"`
	OwnPercent  map[string]float64 `json:"own_percent"`
	TreePercent map[string]float64 `json:"tree_percent"`
	Why         []UsageWhy         `json:"why,omitempty"`
}

const usageNote = "Estimates. own_percent and tree_percent are shares of the use ccs can see on this computer, not of the allowance. " + UsageUnseen

func (r UsageReport) json(list []*UsageSession, p UsagePeriod) string {
	round := func(f float64) float64 { return math.Round(f*10) / 10 }
	out := usageJSON{Codex: r.Codex.Active(r.At), Gemini: transcript.GeminiUnknown, At: r.At, ReadAt: r.ReadAt, Note: usageNote, Limits: []usageLimitJSON{}, Sessions: []usageSessionJSON{}}
	for _, l := range r.Limits {
		j := usageLimitJSON{Limit: l.Period.key(), Percent: l.Percent, At: l.At, Ended: l.Over}
		if !l.Resets.IsZero() {
			j.Resets = &l.Resets
		}
		if l.Paced {
			ahead := round(l.Ahead)
			j.Forecast = &ahead
		}
		if !l.RunsOut.IsZero() {
			j.RunsOut = &l.RunsOut
		}
		out.Limits = append(out.Limits, j)
	}
	for _, q := range UsagePeriods {
		out.Periods = append(out.Periods, usagePeriodJSON{q.key(), r.From[q], round(r.Share(q, r.Unknown[q]))})
	}
	for _, s := range list {
		j := usageSessionJSON{Name: s.Name, IDs: s.IDs, Running: s.Running, Status: s.Status, Cwd: s.Cwd, Why: s.Why(p), OwnPercent: map[string]float64{}, TreePercent: map[string]float64{}}
		if s.Parent != nil {
			j.Parent = s.Parent.Name
		}
		for _, q := range UsagePeriods {
			j.OwnPercent[q.key()] = round(r.Share(q, s.Own[q].Cost))
			j.TreePercent[q.key()] = round(r.Share(q, s.Tree[q].Cost))
		}
		out.Sessions = append(out.Sessions, j)
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b)
}

// text is the report to read: the limits, then the sessions of list.
func (r UsageReport) text(list []*UsageSession, p UsagePeriod, tree bool, most int) string {
	var b strings.Builder
	for _, line := range r.Codex.Lines(r.At) {
		fmt.Fprintln(&b, line)
	}
	fmt.Fprintln(&b, transcript.GeminiUnknown)
	fmt.Fprintln(&b, "Claude")
	for _, l := range r.Limits {
		used, ahead := l.Text(r.At)
		fmt.Fprintln(&b, strings.TrimSpace(used+". "+ahead))
	}
	if len(r.Limits) == 0 {
		fmt.Fprintln(&b, "No figures for the limits yet: open ccs, which asks Claude for them each minute.")
	}
	fmt.Fprintf(&b, "\nWhat used the most %s, as rough shares of the use ccs can see (not of the allowance):\n\n", p)
	list = SortUsage(list, p, tree)
	if len(list) == 0 {
		fmt.Fprintln(&b, "  Nothing yet.")
	}
	for i, s := range list {
		if i == most {
			fmt.Fprintf(&b, "  and %d more\n", len(list)-most)
			break
		}
		cost := s.Own[p].Cost
		if tree {
			cost = s.Tree[p].Cost
		}
		facts := []string{"closed"}
		if s.Running {
			facts[0] = "running"
		}
		if n, _ := s.Below(p); tree && n > 0 {
			facts = append(facts, fmt.Sprintf("%s its own, the rest %s below it", cmp.Or(r.ShareText(p, s.Own[p].Cost), "0%"), plural(n, "session")))
		}
		if w := s.Why(p); len(w) > 0 {
			facts = append(facts, w[0].Short)
		}
		fmt.Fprintf(&b, "  %4s  %s (%s)\n", r.ShareText(p, cost), s.Name, strings.Join(facts, "; "))
	}
	fmt.Fprintf(&b, "\n%s\n", r.Unseen(p))
	return b.String()
}

// currentUsage reads what's new and builds the report. A read already going
// on in another ccs is as good: what it saved last is used.
func currentUsage() (UsageReport, error) { return CurrentUsage(liveSessions()) }

// CurrentUsage is currentUsage for a caller that knows what is running.
func CurrentUsage(live map[string]sessions.LiveSession) (UsageReport, error) {
	if _, err := readUsage(sessions.RunningAccounts, nil); err != nil {
		state.LogActivity("usage: %v", err)
	}
	o, err := LoadUsage(time.Now(), live)
	if err != nil {
		return UsageReport{}, err
	}
	r := BuildUsage(o)
	r.Codex = transcript.RecentLimits(o.Now).Active(o.Now)
	return r, nil
}

// below is s and every session under it.
func (s *UsageSession) below() []*UsageSession {
	out := []*UsageSession{s}
	for _, c := range s.Children {
		out = append(out, c.below()...)
	}
	return out
}

func usagePeriodOf(s string) (UsagePeriod, error) {
	for _, p := range UsagePeriods {
		if s == p.key() {
			return p, nil
		}
	}
	return 0, fmt.Errorf("the period is week, window (this 5-hour limit) or today, not %q", s)
}

// RunUsage is `ccs usage`. refresh, if given, asks Claude for the limits.
func RunUsage(args []string, refresh func(), stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	period := fs.String("period", "week", "week (since the weekly reset), window (this 5-hour limit) or today")
	name := fs.String("session", "", "only this session (its name or id) and those below it")
	tree := fs.Bool("trees", false, "add each orchestrator's sessions to its own")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccs usage [--period week|window|today] [--trees] [--session name] [--json]\n\nHow full Claude's weekly and 5-hour limits are, whether they last, and which sessions used the\nmost. The limits are Claude's own figures. Each session's share is an estimate.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return state.ParseExit(err)
	}
	p, err := usagePeriodOf(*period)
	if err != nil || fs.NArg() > 0 {
		if err == nil {
			err = fmt.Errorf("unexpected %q", fs.Arg(0))
		}
		fmt.Fprintln(stderr, "ccs usage:", err)
		return 2
	}
	if refresh != nil {
		refresh()
	}
	r, err := currentUsage()
	if err != nil {
		fmt.Fprintln(stderr, "ccs usage:", err)
		return 1
	}
	list := r.All
	if *name != "" {
		s := r.Find(*name)
		if s == nil {
			fmt.Fprintf(stderr, "ccs usage: no use found for a session called %s in the last two weeks\n", *name)
			return 1
		}
		list = s.below()
	}
	if *asJSON {
		fmt.Fprintln(stdout, r.json(SortUsage(list, p, true), p))
		return 0
	}
	fmt.Fprint(stdout, r.text(list, p, *tree, 20))
	return 0
}

// usageCall runs session_usage: by default the calling session's own tree.
func usageCall(args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
		All     bool   `json:"all"`
		Period  string `json:"period"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
	}
	p, err := usagePeriodOf(cmp.Or(a.Period, "week"))
	if err != nil {
		return "", err
	}
	r, err := currentUsage()
	if err != nil {
		return "", err
	}
	if a.All {
		return r.text(r.All, p, false, 40), nil
	}
	find := a.Session
	if find == "" {
		c, ok := sessions.CallingSession()
		if !ok {
			return "", fmt.Errorf("can't tell which session is asking: pass session, or all")
		}
		find = cmp.Or(c.Name, c.ID)
		if r.Find(find) == nil {
			find = c.ID
		}
	}
	s := r.Find(find)
	if s == nil {
		return "", fmt.Errorf("no use found for %s in the last two weeks", find)
	}
	head := fmt.Sprintf("%s and the sessions below it: about %s of the use ccs can see %s.\n", s.Name, cmp.Or(r.ShareText(p, s.Tree[p].Cost), "0%"), p)
	for _, w := range s.Why(p) {
		head += fmt.Sprintf("- Its own: %s %s\n", w.Text, w.Do)
	}
	return head + "\n" + r.text(s.below(), p, false, 40), nil
}

// Folder is the last part of a session's folder.
func (s *UsageSession) Folder() string {
	if s.Cwd == "" {
		return ""
	}
	return transcript.CleanText(filepath.Base(s.Cwd))
}
