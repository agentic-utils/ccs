package mcp

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// `ccs sessions` and the live part of list_sessions: what each session is
// doing right now, so an orchestrator needn't read tabs or message sessions
// to find the one that's stuck.

// liveSessions is the sessions running now. Stubbed in tests.
var liveSessions = func() map[string]sessions.LiveSession { return sessions.ScanSessions(nil) }

// LoadLive, set by ccs itself (UseLiveLoads) and never in tests, parses only
// the running sessions' transcripts for a question only about them
// (session_triage, list_sessions live_only, ccs sessions without --all):
// about 20 transcripts instead of every one, a few MB instead of ~640 MB.
var LoadLive func() ([]transcript.Conversation, error)

// UseLiveLoads turns LoadLive on.
func UseLiveLoads() {
	LoadLive = func() ([]transcript.Conversation, error) {
		var ids []string
		for id := range liveSessions() {
			ids = append(ids, id)
		}
		return recordClouds(transcript.GetConversationsFor(ids)), nil
	}
	LoadOne = loadOne
}

// recordClouds records the cloud sessions convs launched themselves
// (sessions.RecordTranscriptClouds), so the cloud rows of this very call
// show them, and returns convs.
func recordClouds(convs []transcript.Conversation) []transcript.Conversation {
	if _, err := sessions.RecordTranscriptClouds(convs); err != nil {
		state.LogActivity("cloud sessions: couldn't record those read from transcripts: %v", err)
	}
	return convs
}

// LoadOne, set by ccs itself (UseLiveLoads) and never in tests, parses only
// the session read_session asks for: one transcript instead of every one in
// the window, which took longer than a client waits for a tool call on a
// machine with a long history, or while other servers held the scan slots.
var LoadOne func(id string) ([]transcript.Conversation, error)

// loadOne is the session id names, by its whole id or a unique prefix,
// found by file name and parsed alone. Several ids with that prefix are
// returned unparsed (only their ids), which is all read_session needs to
// say it's ambiguous. Unlike a scan it reads a session older than the
// search window too.
func loadOne(id string) ([]transcript.Conversation, error) {
	if id == "" {
		return nil, nil
	}
	if convs := transcript.GetConversationsFor([]string{id}); len(convs) > 0 {
		return convs, nil
	}
	ids := transcript.SessionIDsWithPrefix(id)
	if len(ids) == 1 {
		return transcript.GetConversationsFor(ids), nil
	}
	convs := make([]transcript.Conversation, len(ids))
	for i, x := range ids {
		convs[i].SessionID = x
	}
	return convs, nil
}

// liveOr is LoadLive when it's on, else load.
func liveOr(load func() ([]transcript.Conversation, error)) func() ([]transcript.Conversation, error) {
	if LoadLive != nil {
		return LoadLive
	}
	return load
}

// watchedOpen is the PRs ccs watch last saw open, nil when it has kept no
// state: without it, which of a session's PRs are still open isn't known
// (asking GitHub per session is the watcher's job). The watcher follows one
// author's PRs, so another author's open PR is never in it. Read at most
// every few seconds; stubbed in tests.
var watchedOpen = func() map[string]bool {
	openCache.Lock()
	defer openCache.Unlock()
	if time.Since(openCache.at) < 5*time.Second {
		return openCache.open
	}
	openCache.at, openCache.open = time.Now(), nil
	if s, ok := github.LoadPRWatchState(); ok {
		openCache.open = map[string]bool{}
		for u, p := range s.PRs {
			if p.State == "open" {
				openCache.open[u] = true
			}
		}
	}
	return openCache.open
}

var openCache struct {
	sync.Mutex
	at   time.Time
	open map[string]bool
}

// SessionRow is one session as `ccs sessions --json` gives it. The fields
// from Status down are only set for a session that's running.
type SessionRow struct {
	Name        string   `json:"name"` // its title, or what getTopic shows for it
	Session     string   `json:"session"`
	Kind        string   `json:"kind"`           // claude, codex, agy or cloud
	URL         string   `json:"url,omitempty"`  // a cloud session's claude.ai address
	Repo        string   `json:"repo,omitempty"` // a cloud session's GitHub repo (owner/repo)
	Cwd         string   `json:"cwd,omitempty"`
	Parent      string   `json:"parent,omitempty"` // its recorded parent's name, as list_sessions gives it
	Live        bool     `json:"live"`
	PID         int      `json:"pid,omitempty"`
	Status      string   `json:"status,omitempty"`      // busy, idle, waiting (on the user), shell, or starting (a launch with no session registered yet)
	TTY         string   `json:"tty,omitempty"`         // with starting: the tab its launcher runs in
	Since       string   `json:"since,omitempty"`       // when it entered that status (RFC3339)
	WaitingFor  string   `json:"waiting_for,omitempty"` // with waiting: "permission prompt", "input needed"
	Question    string   `json:"question,omitempty"`    // with waiting: the menu or the tool call it asks about
	Asked       bool     `json:"asked,omitempty"`       // idle, and its last message ends in a question
	Queued      []string `json:"queued,omitempty"`      // busy or waiting: messages it has queued and not taken in yet
	LastError   string   `json:"last_error,omitempty"`  // the latest API error, until a later reply succeeds
	LastErrorAt string   `json:"last_error_at,omitempty"`
	PRs         []string `json:"prs,omitempty"`          // every PR it or its subagents opened, merged or touched
	OpenPRs     []string `json:"open_prs,omitempty"`     // those ccs watch has as open; absent when no watcher state says
	Tasks       int      `json:"tasks,omitempty"`        // background commands and monitors running
	Subagents   int      `json:"subagents,omitempty"`    // subagents running
	LastMessage string   `json:"last_message,omitempty"` // when the last message was said (RFC3339)
	Messages    int      `json:"messages,omitempty"`
	// Account is the account it runs on, from what its agent records (a
	// Claude session's cswap slot and organisation, Codex's login and plan,
	// agy's project): sessions.AccountOf. Name "unknown" when it doesn't say.
	Account sessions.Account `json:"account"`
	// OtherPIDs is every other process running this same session, oldest
	// first, when it was resumed more than once: PID is the copy ccs uses
	// (the oldest, sessions.LiveSession.Copies), and these are the extras
	// to close. ccs closes none of them itself.
	OtherPIDs []int `json:"other_pids,omitempty"`
	// Slack is what a running Claude Code session is subscribed to through
	// the slack-inbox plugin (sessions.SlackSubsOf): ids and counts, never
	// message text. Absent when it holds nothing.
	Slack *sessions.SlackSubs `json:"slack,omitempty"`
	// asks is what a starting row's tab most likely asks, for startingWhy.
	asks sessions.StartQuestion

	TodosOpen    int `json:"todos_open,omitempty"`
	TodosBlocked int `json:"todos_blocked,omitempty"`
}

// sessionRow is conv as a row; l is its live session, ok false when it isn't
// running.
func sessionRow(conv transcript.Conversation, l sessions.LiveSession, ok bool, now time.Time) SessionRow {
	r := SessionRow{Name: transcript.ShortTopic(conv), Session: conv.SessionID, Kind: "claude", Cwd: conv.Cwd,
		LastError: conv.LastError, LastErrorAt: conv.LastErrorTs, PRs: github.PRsOf(conv),
		LastMessage: conv.LastTimestamp, Messages: len(conv.Messages), Account: sessions.AccountOf(conv)}
	switch conv.Kind {
	case transcript.KindCodex, transcript.KindAgy:
		r.Kind = conv.Kind
	}
	if open := watchedOpen(); open != nil {
		for _, u := range r.PRs {
			if open[u] {
				r.OpenPRs = append(r.OpenPRs, u)
			}
		}
	}
	if !ok {
		return r
	}
	st := sessions.StatNow(l.Stat, &conv) // busy left in the file after its turn ended reads idle
	r.Live, r.PID, r.Status, r.WaitingFor = true, l.PID, st.Status, st.WaitingFor
	r.OtherPIDs = slices.Clone(l.Copies)
	if l.Stat.Name != "" {
		r.Name = l.Stat.Name
	}
	if l.Stat.Cwd != "" && l.Stat.Cwd != r.Cwd && !transcript.DirExists(r.Cwd) && transcript.DirExists(l.Stat.Cwd) {
		r.Cwd = l.Stat.Cwd // its recorded folder moved: where the process runs now
	}
	statusAt := st.Since
	if st.Status == "busy" {
		statusAt = conv.TurnStart(statusAt) // the file's time can be turns old
	}
	if !statusAt.IsZero() {
		r.Since = statusAt.UTC().Format(time.RFC3339)
	}
	switch st.Status {
	case "waiting":
		r.Question = conv.PendingAsk()
	case "idle":
		r.Asked = conv.AskedLast()
	}
	if st.Status == "busy" || st.Status == "waiting" { // an idle session takes a message in as it arrives
		for _, q := range conv.QueuedNow() {
			r.Queued = append(r.Queued, q.Plain())
		}
	}
	since, _ := time.Parse(time.ANSIC, strings.Join(strings.Fields(l.Start), " "))
	r.Tasks, r.Subagents = runningCounts(conv, since, now)
	if r.Kind == "claude" {
		if s := sessions.SlackSubsOf(conv.SessionID); !s.Empty() {
			r.Slack = s
		}
	}
	return r
}

// runningCounts is how many of conv's background tasks and subagents run,
// its process started at start.
func runningCounts(conv transcript.Conversation, start, now time.Time) (tasks, subagents int) {
	for _, s := range transcript.SubagentsOf(conv) {
		if transcript.SubagentRunning(s, start, now) {
			subagents++
		}
	}
	// A Codex thread's, from their own rollouts (none for Claude).
	return len(transcript.RunningTasks(conv, start, now)), subagents + transcript.CodexSubagentsRunning(conv, now)
}

// scriptRun: running session id, whose transcript isn't loaded, is a claude -p
// run that keeps none (--no-session-persistence): a script's, whatever its
// name, and left out wherever headless runs are.
func scriptRun(id string, l sessions.LiveSession) bool {
	return l.Entrypoint == "sdk-cli" && transcript.TranscriptPath(id) == ""
}

// freshSessions fills gaps in the transcript load from the live scan alone,
// a scriptRun only with headless.
func freshSessions(convs []transcript.Conversation, live map[string]sessions.LiveSession, headless bool) []transcript.Conversation {
	seen := map[string]bool{}
	for _, c := range convs {
		seen[c.SessionID] = true
	}
	// A running session with no transcript yet is known by its session
	// file's name, which is enough to find its parent record by.
	var fresh []transcript.Conversation
	for id, l := range live {
		if !seen[id] && (headless || !scriptRun(id, l)) {
			c := transcript.Conversation{SessionID: id, Title: l.Stat.Name, Cwd: l.Stat.Cwd}
			if l.Codex {
				c.Kind = transcript.KindCodex
			} else if l.Agy {
				c.Kind = transcript.KindAgy
			}
			fresh = append(fresh, c)
		}
	}
	return fresh
}

// SessionRows is the running sessions, those needing the user first (waiting,
// then asked, then with an error), then the most recently active; with all,
// the sessions that aren't running follow, newest first. A running session
// with no transcript yet (just started) has only what its session file says;
// a scriptRun shows only with all.
// Each row's Parent is its recorded parent's name, resolved as list_sessions
// resolves it (sessions.ParentNamesLoaded), else the session that started it
// (sessions.ExecParentNames).
func SessionRows(convs []transcript.Conversation, live map[string]sessions.LiveSession, all bool, now time.Time) []SessionRow {
	var rows []SessionRow
	fresh := freshSessions(convs, live, all)
	known, names := append(slices.Clip(convs), fresh...), sessions.LiveNames(live)
	parents := sessions.ParentNamesLoaded(known, names)
	sessions.ExecParentNames(parents, known, names)
	for _, c := range convs {
		l, ok := live[c.SessionID]
		if ok || all {
			r := sessionRow(c, l, ok, now)
			r.Parent = parents[c.SessionID]
			rows = append(rows, r)
		}
	}
	for _, c := range fresh {
		r := sessionRow(c, live[c.SessionID], true, now)
		r.Name, r.Parent = c.Title, parents[c.SessionID]
		rows = append(rows, r)
	}
	lists := sessions.LoadLists()
	for i := range rows {
		r := &rows[i]
		if r.Live {
			r.TodosOpen, r.TodosBlocked, _ = todoCounts(lists, r.Name, r.Session, names, now)
		}
	}
	sortSessionRows(rows, now)
	return rows
}

// A renamed session can have several todo lists. Count all of them for
// both the session list and triage, including the final check before a
// close. Keep the first blocked list for the explanation in allBlocked.
func todoCounts(lists sessions.ListsFile, name, id string, running map[string]string, now time.Time) (open, blocked int, first *sessions.List) {
	for _, owner := range lists.OwnedBy(name, id, running) {
		todos := owner.List(sessions.DefaultList)
		n, b := todos.OpenSplit(now)
		open += n
		blocked += b
		if b > 0 && first == nil {
			first = todos
		}
	}
	return
}

// sortSessionRows puts rows in SessionRows' order: waiting on the user
// first (a launch stuck before registering among them), then asked, then
// with an error, then the rest running, then those not running; the most
// recently active first within each.
func sortSessionRows(rows []SessionRow, now time.Time) {
	rank := func(r SessionRow) int {
		switch {
		case !r.Live:
			return 4
		case r.Status == "waiting", r.Status == "starting" && r.stuck(now):
			return 0
		case r.Asked:
			return 1
		case r.LastError != "":
			return 2
		}
		return 3
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := rank(rows[i]), rank(rows[j]); a != b {
			return a < b
		}
		if rows[i].LastMessage != rows[j].LastMessage {
			return rows[i].LastMessage > rows[j].LastMessage
		}
		return rows[i].Session < rows[j].Session
	})
}

// stuck: a starting row has been starting past sessions.StartingGrace, so
// it waits on a question in its tab.
func (r SessionRow) stuck(now time.Time) bool {
	t, err := time.Parse(time.RFC3339, r.Since)
	return err == nil && state.AwakeFor(t, now, sessions.StartingGrace)
}

// startingConvs parses the conversations startingNamed names resumes from
// when the caller has none for them; transcript.GetConversationsFor,
// stubbed in tests.
var startingConvs = transcript.GetConversationsFor

// startingTab is a tab still starting and what it most likely asks.
type startingTab struct {
	sessions.StartingTab
	asks sessions.StartQuestion
}

// resumeAsks is sessions.ResumeAsks, stubbed in tests.
var resumeAsks = sessions.ResumeAsks

// startingNamed is startingTabs with each resume (a StartingTab with a
// SessionID and no name) named after its conversation, from convs or else
// parsed on its own (a live-only load has no transcript for a session not
// yet running), its folder from there too; its id when there's none. One
// stuck past the grace also gets what its tab most likely asks.
func startingNamed(convs []transcript.Conversation) []startingTab {
	var tabs []startingTab
	for _, t := range startingTabs() {
		tabs = append(tabs, startingTab{StartingTab: t})
	}
	byID := map[string]transcript.Conversation{}
	var missing []string
	for _, t := range tabs {
		if t.SessionID != "" && byID[t.SessionID].SessionID == "" {
			if i := slices.IndexFunc(convs, func(c transcript.Conversation) bool { return c.SessionID == t.SessionID }); i >= 0 {
				byID[t.SessionID] = convs[i]
			} else {
				missing = append(missing, t.SessionID)
			}
		}
	}
	if len(missing) > 0 {
		for _, c := range startingConvs(missing) {
			byID[c.SessionID] = c
		}
	}
	for i, t := range tabs {
		if t.SessionID == "" {
			continue
		}
		c, ok := byID[t.SessionID]
		if t.Name == "" {
			t.Name = t.SessionID
			if ok {
				t.Name = transcript.ShortTopic(c)
			}
		}
		if t.Cwd == "" && ok && c.Cwd != "unknown" {
			t.Cwd = c.Cwd
		}
		if t.Stuck(time.Now()) {
			c.SessionID = t.SessionID // c is empty when there's no transcript
			t.asks = resumeAsks(t.PID, c, t.Cwd)
		}
		tabs[i] = t
	}
	return tabs
}

// startingParent is the recorded parent's name, as it is now, of a session
// still starting.
func startingParent(f sessions.ParentsFile, name, id string) string {
	r, _ := f.RecordFor(name, id)
	parent, _ := f.ParentNow(sessions.RunningNames())(r)
	return parent
}

// startingRows is a row for each launch or resume still starting in its tab
// with no session registered from it (startingNamed, as session_triage adds
// them), leaving out any name in haveName and any session in haveID (both
// running): Status starting, its tab's tty, a resume's session id (none
// for a new launch).
func startingRows(haveName, haveID map[string]bool, convs []transcript.Conversation) []SessionRow {
	tabs := startingNamed(convs)
	if len(tabs) == 0 {
		return nil
	}
	parents := sessions.LoadParents()
	var rows []SessionRow
	for _, t := range tabs {
		if haveName[t.Name] || t.SessionID != "" && haveID[t.SessionID] {
			continue
		}
		rows = append(rows, SessionRow{Name: t.Name, Session: t.SessionID, Kind: t.Kind, Cwd: t.Cwd, Parent: startingParent(parents, t.Name, t.SessionID), Live: true,
			Status: "starting", TTY: t.TTY, Since: t.Since.UTC().Format(time.RFC3339), Account: sessions.Account{Agent: cmp.Or(t.Kind, "claude"), Name: "unknown"}, asks: t.asks})
	}
	return rows
}

// withStartingRows adds startingRows to rows, in SessionRows' order. A
// resume's row stands for that session: its not-running row (--all) goes.
func withStartingRows(rows []SessionRow, convs []transcript.Conversation, now time.Time) []SessionRow {
	haveName, haveID := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if r.Live {
			haveName[r.Name], haveID[r.Session] = true, true
		}
	}
	add := startingRows(haveName, haveID, convs)
	if len(add) == 0 {
		return rows
	}
	resumed := map[string]bool{}
	for _, r := range add {
		if r.Session != "" {
			resumed[r.Session] = true
		}
	}
	rows = slices.DeleteFunc(rows, func(r SessionRow) bool { return !r.Live && resumed[r.Session] })
	rows = append(rows, add...)
	sortSessionRows(rows, now)
	return rows
}

// startingWhy is what a starting row waits on, for its state.
func (r SessionRow) startingWhy(now time.Time) string {
	if r.stuck(now) {
		return "no session registered yet, most likely " + r.asks.String() + ", in its tab (" + r.TTY + "): answer it there"
	}
	return "no session registered yet, in its tab (" + r.TTY + ")"
}

// state is the row's status in words: "idle 5m", "waiting 2m: input needed",
// "not running".
func (r SessionRow) state(now time.Time) string {
	if r.Kind == KindCloud {
		return r.cloudState(now)
	}
	if !r.Live {
		return "not running"
	}
	s := r.Status
	if s == "" {
		s = "running"
	}
	if r.Since != "" {
		s += " " + strings.TrimSuffix(transcript.FormatAgo(r.Since, now), " ago")
	}
	if r.WaitingFor != "" {
		s += ": " + r.WaitingFor
	}
	if r.Status == "starting" {
		s += ": " + r.startingWhy(now)
	}
	return s
}

// details is what's worth knowing about the row beyond its state, one item
// a line: its question, its error, its PRs, what it runs in the background.
func (r SessionRow) details(now time.Time) []string {
	var out []string
	if r.TodosOpen > 0 {
		line := fmt.Sprintf("todos: %d open", r.TodosOpen)
		if r.TodosBlocked > 0 {
			line += fmt.Sprintf(" (%d blocked)", r.TodosBlocked)
		}
		out = append(out, line)
	}
	if len(r.OtherPIDs) > 0 {
		out = append(out, CopiesText(r.PID, r.OtherPIDs))
	}
	if r.Question != "" {
		out = append(out, "asks: "+strings.ReplaceAll(r.Question, "\n", "\n  "))
	}
	if r.Asked {
		out = append(out, "its last message asks something")
	}
	for _, q := range r.Queued {
		out = append(out, "queued: "+strings.ReplaceAll(q, "\n", "\n  "))
	}
	if r.LastError != "" {
		at := ""
		if r.LastErrorAt != "" {
			at = " (" + transcript.FormatAgo(r.LastErrorAt, now) + ")"
		}
		out = append(out, "last error: "+r.LastError+at)
	}
	var bg []string
	if r.Tasks > 0 {
		bg = append(bg, fmt.Sprintf("%d background task(s)", r.Tasks))
	}
	if r.Subagents > 0 {
		bg = append(bg, fmt.Sprintf("%d subagent(s)", r.Subagents))
	}
	if len(bg) > 0 {
		out = append(out, "running: "+strings.Join(bg, ", "))
	}
	out = append(out, r.Slack.Lines()...)
	names := func(urls []string) string {
		out := make([]string, len(urls))
		for i, u := range urls {
			out[i] = github.PRName(u)
		}
		return strings.Join(out, ", ")
	}
	switch {
	case len(r.PRs) == 0:
	case watchedOpen() == nil: // nothing says which are open: all it touched
		out = append(out, "PRs: "+names(r.PRs))
	case len(r.OpenPRs) > 0:
		line := "open PRs: " + names(r.OpenPRs)
		if rest := len(r.PRs) - len(r.OpenPRs); rest > 0 {
			line += fmt.Sprintf(" (and %d merged, closed or not yours)", rest)
		}
		out = append(out, line)
	default:
		out = append(out, fmt.Sprintf("no open PRs (%d merged, closed or not yours)", len(r.PRs)))
	}
	return out
}

// liveLine is list_sessions' extra lines for a running session, "" for one
// that isn't.
func (r SessionRow) liveLine(now time.Time) string {
	if !r.Live {
		return ""
	}
	s := "  live: " + r.state(now)
	for _, d := range r.details(now) {
		s += "\n  " + d
	}
	return s
}

// sessionsText is `ccs sessions` without --json.
func sessionsText(rows []SessionRow, now time.Time) string {
	if len(rows) == 0 {
		return "No sessions running.\n"
	}
	var b strings.Builder
	for _, r := range rows {
		last := ""
		if r.LastMessage != "" {
			last = " · last message " + transcript.FormatAgo(r.LastMessage, now)
		}
		under := ""
		if r.Parent != "" {
			under = " · under " + r.Parent
		}
		if r.Kind == KindCloud {
			b.WriteString(cloudText(r, now))
			continue
		}
		if r.Status == "starting" {
			resumes := ""
			if r.Session != "" {
				resumes = "resuming session " + r.Session + " · "
			}
			fmt.Fprintf(&b, "%s · %s%s\n  %s%s\n", r.Name, r.state(now), under, resumes, r.Cwd)
			continue
		}
		fmt.Fprintf(&b, "%s · %s%s%s\n  %s · session %s · %s\n", r.Name, r.state(now), last, under, r.Account, r.Session, r.Cwd)
		for _, d := range r.details(now) {
			b.WriteString("  " + d + "\n")
		}
	}
	return b.String()
}

// RunSessions is `ccs sessions`.
func RunSessions(args []string, stdout, stderr io.Writer, load func() ([]transcript.Conversation, error)) int {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON: {\"sessions\": [...]}; with --triage, {\"stall_after_seconds\": 900, \"sessions\": [...]}")
	all := fs.Bool("all", false, "also the sessions that aren't running (the last 60 days), and one-shot headless runs")
	triage := fs.Bool("triage", false, "put each running session in one bucket (waiting_on_user, working, waiting_on_external, done, stalled, idle) with a one-line reason, its open PRs and next wake-up")
	stallAfter := fs.Duration("stall-after", DefaultStallAfter, "with --triage: how long an idle session with nothing pending waits before it is stalled")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccs sessions [--json] [--all] [--triage [--stall-after 15m]]\n\nThe sessions running now and what each is doing: busy, idle or waiting on you and since when,\nthe question it asks, its last API error, its PRs, and the background tasks and subagents it runs.\nWith --triage, each running session in exactly one bucket with why: waiting_on_user, working,\nwaiting_on_external, done, stalled (idle past --stall-after with nothing pending) or idle.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return state.ParseExit(err)
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if *triage && *all {
		fmt.Fprintln(stderr, "ccs sessions: --triage is for running sessions only; drop --all")
		return 2
	}
	if !*all {
		load = liveOr(load)
	}
	convs, err := load()
	if err != nil {
		fmt.Fprintln(stderr, "ccs sessions: couldn't read sessions:", err)
		return 1
	}
	live := liveSessions()
	if !*all {
		// A headless run is left out unless it's running: then it's a session to know about.
		kept := convs[:0:0]
		for _, c := range convs {
			if _, ok := live[c.SessionID]; ok || !c.Headless() {
				kept = append(kept, c)
			}
		}
		convs = kept
	}
	if *triage {
		rows := TriageRows(convs, live, time.Now(), *stallAfter)
		if *asJSON {
			fmt.Fprintln(stdout, triageJSON(rows, *stallAfter))
		} else {
			fmt.Fprint(stdout, sessionWidth(triageText(rows), github.OutputWidth(stdout)))
		}
		return 0
	}
	now := time.Now()
	rows := withCloudRows(withStartingRows(SessionRows(convs, live, *all, now), convs, now), now)
	if *asJSON {
		if rows == nil {
			rows = []SessionRow{}
		}
		data, _ := json.MarshalIndent(map[string]any{"sessions": rows}, "", " ")
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	fmt.Fprint(stdout, sessionWidth(sessionsText(rows, now), github.OutputWidth(stdout)))
	return 0
}

// CopiesText says a session runs in more than one process: pid, the copy
// ccs uses, and the others, which the user should close.
func CopiesText(pid int, others []int) string {
	extra := make([]string, len(others))
	for i, o := range others {
		extra[i] = strconv.Itoa(o)
	}
	return fmt.Sprintf("running %d times: ccs uses pid %d (the oldest); close the others (pid %s)", len(others)+1, pid, strings.Join(extra, ", "))
}

func sessionWidth(text string, width int) string {
	if width <= 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}
