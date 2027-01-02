package mcp

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/agentic-utils/ccs/internal/usage"
)

// The sessions page's needs-you list, which is ^Y's (needsyou.go: the same
// rule, order and words), and the "while you were away" page, which is ^T
// H's summary (away.go). Both come from this machine's sessions and ccs
// watch's saved state: a page never asks GitHub. Reading them changes
// nothing: only a use of ccs on the Mac ends a time away.

// serveLook is one look at everything the pages draw from.
type serveLook struct {
	now   time.Time
	convs []transcript.Conversation
	live  map[string]sessions.LiveSession
	board github.Board
	ended map[string]github.PRInfo
	saved bool // ccs watch has saved a state
	needs []Need
}

// heldElsewhere is the prompts another ccs on this Mac holds (HeldPrompts),
// for their text only; stubbed in tests.
var heldElsewhere = HeldPrompts

// savedBoard is github.SavedBoard; stubbed in tests.
var savedBoard = github.SavedBoard

func (s *server) look(ctx context.Context) (*serveLook, error) {
	convs, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	k := &serveLook{now: s.now(), convs: convs, live: liveSessions()}
	k.board, k.ended, k.saved = savedBoard()
	k.needs = s.needs(k)
	return k, nil
}

// needs is everything waiting on the user, in order.
func (s *server) needs(k *serveLook) []Need {
	held := map[string]HeldPrompt{}
	prompts := s.hold.List()
	if len(prompts) == 0 {
		prompts, _ = heldElsewhere() // none held anywhere is no news
	}
	for _, h := range prompts {
		if _, ok := held[h.Session]; !ok { // the first, as the list keeps one a session
			held[h.Session] = h
		}
	}
	starting := map[string]time.Time{}
	var tabs []transcript.Conversation // starting, with no transcript loaded
	loaded := map[string]bool{}
	for _, c := range k.convs {
		loaded[c.SessionID] = true
	}
	for _, t := range startingNamed(k.convs) {
		id := t.SessionID
		if id == "" {
			id = LaunchRowPrefix + t.Name
		}
		starting[id] = t.Since
		if !loaded[id] {
			tabs = append(tabs, transcript.Conversation{SessionID: id, Title: t.Name, IsCustomTitle: true, Cwd: t.Cwd})
		}
	}
	lapses := func() []sessions.LoginLapse {
		var running []transcript.Conversation
		for _, c := range k.convs {
			if _, ok := k.live[c.SessionID]; ok && c.Kind == "" {
				running = append(running, c)
			}
		}
		return sessions.LoginLapses(running)
	}
	var out []Need
	listed := map[string]bool{}
	for _, c := range slices.Concat(k.convs, tabs) {
		l, live := k.live[c.SessionID]
		since, start := starting[c.SessionID]
		if !live && !start {
			continue
		}
		listed[c.SessionID] = true
		n := NeedSession{Conv: c, Live: live, Stat: sessions.StatNow(l.Stat, &c), Start: processStart(l), Starting: since, Answered: s.answeredAt(c.SessionID, held[c.SessionID].ID)}
		n.Held, n.IsHeld = held[c.SessionID]
		if x, ok := n.Need(k.now, func() (int, int) { return runningCounts(c, n.Start, k.now) }, lapses); ok {
			out = append(out, x)
		}
	}
	for id, h := range held { // held for a session the scan missed: it still waits for an answer
		if !listed[id] {
			out = append(out, Need{ID: id, Group: NeedQuestion, Since: h.At, Name: shortID(id), Text: OneLine(heldText(h), 500)})
		}
	}
	repeats := github.RepeatedPRs(k.board.PRs, func(string) string { return "" })
	names := make(map[string]string, len(k.live))
	for id, l := range k.live {
		names[id] = l.Stat.Name
	}
	running := github.RunningIn(names)
	asides := github.LoadAsides()
	for i, pr := range k.board.PRs {
		if asides[pr.PR].Set != 0 || repeats[i] {
			continue
		}
		if x, ok := NeedPR(pr, pr.Info, running); ok {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, CompareNeeds)
	return out
}

// A session may still report its old wait just after a phone answer.
// Suppress that one briefly, as in the terminal. A different prompt can
// arrive on the same wait, even with the very same timestamp.
type phoneAnswer struct {
	prompt    string
	since, at time.Time
}

func (s *server) noteAnswered(id, prompt string, since time.Time) {
	s.answeredMu.Lock()
	defer s.answeredMu.Unlock()
	if s.answered == nil {
		s.answered = map[string]phoneAnswer{}
	}
	s.answered[id] = phoneAnswer{prompt: prompt, since: since, at: s.now()}
}

func (s *server) answeredAt(id, prompt string) time.Time {
	s.answeredMu.Lock()
	defer s.answeredMu.Unlock()
	a, ok := s.answered[id]
	if !ok {
		return time.Time{}
	}
	if s.now().Sub(a.at) >= 30*time.Second {
		delete(s.answered, id)
		return time.Time{}
	}
	if prompt != "" && prompt != a.prompt {
		return time.Time{}
	}
	return a.since
}

// needCard is a Need as the page draws it.
type needCard struct {
	Need
	Tag, Age string
	Do       string // what a tap leads to, "" for only reading
	Where    string // where to answer it, when that isn't here
	Session  bool   // it has a page of its own here
}

var needTags = map[int]string{
	NeedQuestion: "Question", NeedAsked: "Asked you", NeedLogin: "Login lapsed", NeedHalted: "Stuck",
	NeedMerge: "PR to merge", NeedNoOwner: "PR, no session on it",
}

func (s *server) needCards(k *serveLook) []needCard {
	var out []needCard
	for _, n := range k.needs {
		c := needCard{Need: n, Tag: needTags[n.Group], Session: n.URL == "" && !strings.HasPrefix(n.ID, LaunchRowPrefix)}
		if !n.Since.IsZero() {
			c.Age = shortAgo(max(k.now.Sub(n.Since), 0))
		}
		here := s.cfg.allowWrite && len(s.prompts.list(n.ID)) > 0
		switch {
		case n.URL != "":
			c.Do = "Open on GitHub"
		case n.Group == NeedQuestion && here:
			c.Do = "Answer it here"
		case n.Group == NeedQuestion:
			c.Where = "Answer it at the Mac"
		case n.Group == NeedLogin && n.Text != LoginWorks: // its text says what to do, at the Mac
		case s.cfg.allowWrite:
			c.Do = "Send it a message"
		}
		out = append(out, c)
	}
	return out
}

// homeView is the sessions page.
type homeView struct {
	Allowances []string
	look       *serveLook
	Needs      []needCard
	PRNote     string    // how old the PRs are, when that matters
	Away       *awayView // a time away worth a line
	Buckets    []bucketView
}

func (s *server) home(ctx context.Context) (homeView, error) {
	k, err := s.look(ctx)
	if err != nil {
		return homeView{}, err
	}
	v := homeView{look: k, Needs: s.needCards(k)}
	var newest *transcript.CodexLimits
	for _, c := range k.convs {
		if r := c.CodexLimits; r != nil && (newest == nil || r.At.After(newest.At)) {
			newest = r
		}
	}
	v.Allowances = append(newest.Lines(k.now), transcript.GeminiUnknown)
	if account := sessions.AccountKey(sessions.DefaultClaudeJSON()); account != "" {
		if h := usage.Readings(account); len(h) > 0 {
			r := h[len(h)-1]
			for i, l := range []usage.Limit{r.Session, r.Week} {
				if l.Resets.After(k.now) {
					v.Allowances = append(v.Allowances, fmt.Sprintf("Claude %s · %.0f%% used · resets %s", []string{"5h", "week"}[i], l.Percent, l.Resets.Local().Format("Mon 15:04")))
				}
			}
		}
	}
	above := map[string]bool{}
	for _, n := range k.needs {
		above[n.Key()] = true
	}
	var rest []TriageRow
	for _, r := range SavedTriageRows(k.convs, k.live, k.now, DefaultStallAfter) {
		id := r.Session
		if id == "" {
			id = LaunchRowPrefix + r.Name
		}
		if !above[id] {
			rest = append(rest, r)
		}
	}
	v.Buckets = buckets(rest)
	v.PRNote = k.prNote()
	if a := s.away(k); a != nil && a.Line != "" && (a.Now || k.now.Sub(a.To) < 24*time.Hour) {
		v.Away = a
	}
	return v, nil
}

func whenAt(t, now time.Time) string {
	if now.Sub(t) < 20*time.Hour {
		return "at " + t.Local().Format("15:04")
	}
	return "on " + t.Local().Format("Mon 2 Jan 15:04")
}

// awayView is a time away as the page draws it.
type awayView struct {
	AwaySummary
	Now   bool // it hasn't ended: ccs on the Mac is still unused
	Took  string
	Since string
	Line  string // what happened, counted; "" for nothing
	Gap   string // how long ccs watch wasn't running
}

// awayFresh is how long a summary of a time away that hasn't ended is kept:
// the sessions page reloads every few seconds, and it reads the events file.
const awayFresh = time.Minute

// away is the time away that hasn't ended, else the last one ccs kept, nil
// for neither.
func (s *server) away(k *serveLook) *awayView {
	f := LoadAway()
	if f.Used.IsZero() || k.now.Sub(f.Used) < AwayAfter {
		if f.Last == nil {
			return nil
		}
		return awayViewOf(*f.Last, false)
	}
	s.awayMu.Lock()
	defer s.awayMu.Unlock()
	if s.awayKept == nil || !s.awayKept.From.Equal(f.Used) || k.now.Sub(s.awayKept.To) >= awayFresh {
		spell := AwaySpell{From: f.Used, To: k.now}
		s.awayKept = awayViewOf(SummariseAway(spell, ReadAway(spell), k.awayLook()), true)
	}
	return s.awayKept
}

func awayViewOf(a AwaySummary, now bool) *awayView {
	v := &awayView{AwaySummary: a, Now: now, Took: AwayFor(a.To.Sub(a.From)), Since: a.From.Local().Format("Mon 2 Jan 15:04")}
	var parts []string
	stuck := 0
	for _, g := range a.Stuck {
		stuck += len(g.Names)
	}
	for _, p := range []struct {
		n    int
		what string
	}{{len(a.Works()), "done"}, {len(a.Merged), "merged"}, {stuck, "stuck"}} {
		if p.n > 0 {
			if p.what == "merged" {
				p.what = map[bool]string{true: "PR merged", false: "PRs merged"}[p.n == 1]
			}
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
		}
	}
	v.Line = strings.Join(parts, " · ")
	if a.Unwatched > 0 {
		v.Gap = AwayFor(a.Unwatched)
	}
	return v
}

// awayLook is what the summary asks, answered from this look.
func (k *serveLook) awayLook() AwayLook {
	at := map[string]int{}
	for i, c := range k.convs {
		at[c.SessionID] = i
	}
	prs := k.ended
	if prs == nil {
		prs = map[string]github.PRInfo{}
	}
	for _, r := range k.board.PRs {
		prs[r.PR] = r.Info
	}
	out := AwayLook{PR: func(u string) github.PRInfo { return prs[u] }}
	for id := range k.live {
		out.Live = append(out.Live, id)
	}
	out.Session = func(id string) (AwaySession, bool) {
		l, live := k.live[id]
		x := AwaySession{Name: id, Live: live, Status: l.Stat.Status}
		i, ok := at[id]
		if ok {
			x.Conv = k.convs[i]
			x.Status = sessions.StatNow(l.Stat, &x.Conv).Status
			x.Name = SessionLabel(x.Conv, l.Stat.Name)
		}
		return x, ok
	}
	return out
}

// awayPageView is what the away page draws besides the summary: what needs
// the user now, then what got done, the rest of each a tap away.
type awayPageView struct {
	Needs       []needCard
	More        int // needs not shown, on the sessions page
	Stuck       []AwayStuck
	Works       int
	Shown, Rest []AwayWork
}

const (
	awayPageNeeds = 4
	awayPageWorks = 8
)

func (s *server) awayPage(w http.ResponseWriter, r *http.Request) {
	k, err := s.look(r.Context())
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "couldn't read sessions: "+err.Error())
		return
	}
	a := s.away(k)
	body := map[string]any{"Away": a, "look": k}
	if a != nil {
		p := awayPageView{Needs: s.needCards(k)}
		p.More = max(len(p.Needs)-awayPageNeeds, 0)
		p.Needs = p.Needs[:len(p.Needs)-p.More]
		waiting := map[string]bool{}
		for _, n := range k.needs {
			waiting[n.Name] = true
		}
		for _, g := range a.Stuck { // but what needs you says already
			g.Names = slices.DeleteFunc(slices.Clone(g.Names), func(n string) bool { return waiting[n] })
			if len(g.Names) > 0 {
				p.Stuck = append(p.Stuck, g)
			}
		}
		listed := map[string]bool{}
		for _, c := range k.convs {
			listed[c.SessionID] = true
		}
		works := slices.Clone(a.Works())
		for i := range works {
			if !listed[works[i].ID] {
				works[i].ID = "" // no page to open
			}
		}
		p.Works = len(works)
		p.Shown, p.Rest = AwayPick(works, awayPageWorks)
		body["Page"] = p
	}
	s.render(w, r, "away", body)
}

// needsCount is how many things need the user, for the bar's badge: the
// page's own look when it has one, -1 when it can't be told.
func (s *server) needsCount(ctx context.Context, body any) int {
	var k *serveLook
	switch b := body.(type) {
	case homeView:
		k = b.look
	case map[string]any:
		k, _ = b["look"].(*serveLook)
	}
	if k == nil {
		var err error
		if k, err = s.look(ctx); err != nil {
			state.LogActivity("serve: counting what needs you: %v", err)
			return -1
		}
	}
	return len(k.needs)
}

func (k *serveLook) prNote() string {
	switch {
	case !k.saved:
		return "No PRs here: they come from ccs watch, which hasn't run on the Mac."
	case !k.board.Watching:
		return "PRs are as ccs watch last saw them, " + whenAt(k.board.Updated, k.now) + ": it isn't running."
	case k.now.Sub(k.board.Updated) > 15*time.Minute:
		return "PRs are as ccs watch last saw them, " + whenAt(k.board.Updated, k.now) + "."
	}
	return ""
}

type phonePRGroup struct {
	Name string
	Rows []github.PRRow
}

func (s *server) prsPage(w http.ResponseWriter, r *http.Request) {
	// PRs remain available if the session list can't be loaded for the badge.
	k, err := s.look(r.Context())
	if err != nil {
		k = &serveLook{now: s.now()}
		k.board, k.ended, k.saved = savedBoard()
	}
	var groups []phonePRGroup
	for _, g := range []struct {
		group int
		name  string
	}{
		{github.PRReady, "Ready"}, {github.PRFix, "Needs you"}, {github.PRWaiting, "Waiting"}, {github.PRDraft, "Draft"},
	} {
		group := phonePRGroup{Name: g.name}
		for _, row := range k.board.PRs {
			if github.PRGroup(row.Info) == g.group {
				group.Rows = append(group.Rows, row)
			}
		}
		if len(group.Rows) > 0 {
			groups = append(groups, group)
		}
	}
	note := k.prNote()
	if k.saved && len(groups) == 0 {
		note = "No open PRs. " + note
	}
	if err != nil {
		k = nil
	} // let needsCount report an unavailable count
	s.render(w, r, "prs", map[string]any{"look": k, "Groups": groups, "Note": note})
}
