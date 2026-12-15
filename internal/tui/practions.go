package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// PR actions in the ^O popup: on a PR row, ^X then M merges (a merge
// commit when GitHub says it's ready, else auto-merge), D turns it to a
// draft or back to ready, A merges as admin past checks and reviews, C
// closes or reopens it. The popup's filter box takes letters and the Ctrl
// editing keys, so they're a chord of the popup's own (popChord), as ^X
// acts on the selected thing outside it. Merge, admin merge and close ask
// y/n first (prAsk), the admin one in red. One runs at a time (prActing),
// off the UI goroutine through prActRun (github.ActOnPR: gh, then GitHub
// asked about the PR again, then each live session claiming it told over its
// socket), and its outcome shows in the popup (prActNote) until the next key.

// prActRun runs an action; stubbed in tests.
var prActRun = github.ActOnPR

// prAsk is a PR action waiting for y/n.
type prAsk struct {
	url  string
	act  github.PRAction
	text string
	red  bool
}

// prActDoneMsg is an action's outcome.
type prActDoneMsg struct {
	url string
	act github.PRAction
	res github.PRActResult
}

// prActStat is each action's stats id.
var prActStat = map[github.PRAction]stats.Feature{
	github.ActMerge:     "tui.pr_merge",
	github.ActAutoMerge: "tui.pr_auto_merge",
	github.ActAdmin:     "tui.pr_admin_merge",
	github.ActDraft:     "tui.pr_draft",
	github.ActReady:     "tui.pr_ready",
	github.ActClose:     "tui.pr_close",
	github.ActReopen:    "tui.pr_reopen",
}

// prActVerb is each action as "couldn't <verb> repo#N" says it.
var prActVerb = map[github.PRAction]string{
	github.ActMerge:     "merge",
	github.ActAutoMerge: "turn on auto-merge for",
	github.ActAdmin:     "admin merge",
	github.ActDraft:     "turn to a draft",
	github.ActReady:     "mark ready",
	github.ActClose:     "close",
	github.ActReopen:    "reopen",
}

// prRow is the highlighted row's PR address, "" when it isn't a PR.
func (m model) prRow() string {
	if isListTab(m.linksTab) {
		return ""
	}
	shown := m.linksShown()
	if len(shown) == 0 {
		return ""
	}
	u := shown[min(max(m.linksCursor, 0), len(shown)-1)].url
	if !transcript.PRURL.MatchString(u) {
		return ""
	}
	return u
}

// prKeys is what each of ^X M, D, A and C does to the PR p now, "" where
// that key does nothing: merge or auto-merge, draft or ready, admin merge,
// close or reopen.
func prKeys(p github.PRInfo) (merge, draft, admin, closing string) {
	switch p.State {
	case "OPEN":
		closing = "close"
		if p.Draft {
			return "", "ready", "", closing
		}
		merge = "auto-merge"
		if g, _ := p.Status(); g == github.PRReady {
			merge = "merge"
		}
		return merge, "draft", "admin merge", closing
	case "CLOSED":
		return "", "", "", "reopen"
	}
	return "", "", "", ""
}

// prActHints is the PR action line's keys for the highlighted row; while
// ^X waits for its letter, the letters alone.
func (m model) prActHints(u string) string {
	merge, draft, admin, closing := prKeys(m.prs[u])
	pre := "^X "
	if m.popChord {
		pre = ""
	}
	var pairs []string
	for _, k := range []struct{ key, what string }{{"M", merge}, {"D", draft}, {"A", admin}, {"C", closing}} {
		if k.what != "" {
			pairs = append(pairs, pre+k.key, k.what)
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	return hints(pairs...)
}

// prActLine is the PR tab's line over the hint row: a question waiting for
// y/n, else the last action's outcome, else what the keys do to the
// highlighted PR. Empty off the PR tab.
func (m model) prActLine(width int) string {
	switch {
	case m.prAsk != nil:
		colour := "1"
		if m.prAsk.red {
			colour = "1;31"
		}
		return "\033[" + colour + "m" + ansi.Truncate(m.prAsk.text, width-6, "…") + "\033[0m \033[90m" + hints("y", "yes", "n", "no") + "\033[0m"
	case m.prActNote != "":
		colour := "90"
		if m.prActBad {
			colour = "31"
		}
		return "\033[" + colour + "m" + ansi.Truncate(m.prActNote, width, "…") + "\033[0m"
	case m.prActing != "":
		return "\033[90m" + ansi.Truncate(github.PRName(m.prActing)+": working…", width, "…") + "\033[0m"
	}
	if u := m.prRow(); u != "" {
		return "\033[90m" + ansi.Truncate(m.prActHints(u), width, "…") + "\033[0m"
	}
	return ""
}

// prPopKey takes the popup's PR keys: the y/n of a question, ^X and its
// letter. handled is false for any other key, which goes on as before.
func (m model) prPopKey(k string) (model, tea.Cmd, bool) {
	if a := m.prAsk; a != nil {
		switch k {
		case "y", "Y":
			m.prAsk = nil
			cmd := m.startPRAct(a.url, a.act)
			return m, cmd, true
		case "n", "N", "esc":
			m.prAsk = nil
			m.prActNote, m.prActBad = "", false
		}
		return m, nil, true // the question has the keys until answered
	}
	if m.popChord {
		m.popChord = false
		key := map[string]string{"m": "merge", "d": "draft", "a": "admin", "c": "close"}[strings.ToLower(strings.TrimPrefix(k, "ctrl+"))]
		if key == "" {
			return m, nil, true // an unknown chord does nothing
		}
		m = m.prActKey(key)
		if a := m.prAsk; a != nil && a.text == "" { // draft and ready don't ask
			m.prAsk = nil
			cmd := m.startPRAct(a.url, a.act)
			return m, cmd, true
		}
		return m, nil, true
	}
	if k == "ctrl+x" {
		m.popChord = true
		m.prActNote, m.prActBad = "", false
		return m, nil, true
	}
	m.prActNote, m.prActBad = "", false // shown until the next key
	return m, nil, false
}

// prActKey works out what key (merge, draft, admin, close) does to the
// highlighted PR and asks, or says why it does nothing. A row that isn't a
// PR ignores it.
func (m model) prActKey(key string) model {
	u := m.prRow()
	if u == "" {
		return m
	}
	name := github.PRName(u)
	if m.prActing != "" {
		m.prActNote, m.prActBad = github.PRName(m.prActing)+" is still being acted on: wait for it", false
		return m
	}
	p := m.prs[u]
	if p.State == "" || p.State == "GONE" {
		m.prActNote, m.prActBad = name+" hasn't been looked up: nothing to act on yet", false
		return m
	}
	merge, draft, admin, closing := prKeys(p)
	ask := func(act github.PRAction, text string, red bool) model {
		m.prAsk = &prAsk{url: u, act: act, text: text, red: red}
		return m
	}
	why := func(s string) model {
		m.prActNote, m.prActBad = name+": "+s, false
		return m
	}
	waits := ""
	if len(p.BlockedBy) > 0 {
		waits = " It must merge after " + strings.Join(p.BlockedBy, ", ") + " (ccs depends)."
	}
	switch key {
	case "merge":
		switch merge {
		case "merge":
			return ask(github.ActMerge, "Merge "+name+" with a merge commit?"+waits, false)
		case "auto-merge":
			_, now := p.Status()
			return ask(github.ActAutoMerge, "Turn on auto-merge for "+name+" ("+now+"): GitHub merges it with a merge commit once it may?"+waits, false)
		}
		if p.Draft {
			return why("a draft: ^X D marks it ready first")
		}
		return why("already " + strings.ToLower(p.State))
	case "draft":
		switch draft {
		case "ready":
			return ask(github.ActReady, "", false)
		case "draft":
			return ask(github.ActDraft, "", false)
		}
		return why("already " + strings.ToLower(p.State))
	case "admin":
		if admin == "" {
			if p.Draft {
				return why("a draft: ^X D marks it ready first")
			}
			return why("already " + strings.ToLower(p.State))
		}
		return ask(github.ActAdmin, "Merge "+name+" as admin? This bypasses its required checks and reviews."+waits, true)
	case "close":
		switch closing {
		case "close":
			return ask(github.ActClose, "Close "+name+" without merging?", false)
		case "reopen":
			return ask(github.ActReopen, "Reopen "+name+"?", false)
		}
		return why("already merged")
	}
	return m
}

// startPRAct runs act on u off the UI goroutine.
func (m *model) startPRAct(u string, act github.PRAction) tea.Cmd {
	if m.prActing != "" {
		return nil
	}
	m.prActing = u
	m.prActNote, m.prActBad = "", false
	stats.Record(prActStat[act], stats.Key)
	state.LogActivity("pr action: %s %s: started", act, u)
	return func() tea.Msg {
		return prActDoneMsg{url: u, act: act, res: prActRun(act, u)}
	}
}

// applyPRAct takes in an action's outcome: the note in the popup, the PR's
// status as GitHub gave it straight after (kept over the watcher's record
// until that is newer, prActedAt), and the activity log.
func (m *model) applyPRAct(msg prActDoneMsg) {
	m.prActing = ""
	name := github.PRName(msg.url)
	r := msg.res
	if r.Err != nil {
		m.prActNote, m.prActBad = "couldn't "+prActVerb[msg.act]+" "+name+": "+firstLine(r.Err.Error()), true
		state.LogActivity("pr action: %s %s: failed: %v", msg.act, msg.url, r.Err)
		return
	}
	note := name + " " + msg.act.Done()
	if len(r.Told) > 0 {
		note += "; told " + strings.Join(r.Told, ", ")
	}
	if len(r.TellErr) > 0 {
		note += "; couldn't tell " + strings.Join(r.TellErr, "; ")
	}
	m.prActNote, m.prActBad = note, false
	state.LogActivity("pr action: %s %s: done; told %v; couldn't tell %v", msg.act, msg.url, r.Told, r.TellErr)
	if r.InfoOK {
		if m.prs == nil {
			m.prs = map[string]github.PRInfo{}
		}
		if m.prActedAt == nil {
			m.prActedAt = map[string]time.Time{}
		}
		r.Info.BlockedBy, r.Info.ClosedAfter = github.BlockedNow(msg.url)
		m.prs[msg.url] = r.Info
		m.prActedAt[msg.url] = time.Now()
		m.prsGen++
	}
}

// staleAfterAct: p, an answer for u, is older than what an action from
// here last saw: the watcher's record, or a last known status, from
// before it.
func (m model) staleAfterAct(u string, p github.PRInfo) bool {
	at, ok := m.prActedAt[u]
	if !ok {
		return false
	}
	switch {
	case p.Watched != nil:
		return p.Watched.FullAt.Before(at)
	case !p.AsOf.IsZero():
		return p.AsOf.Before(at)
	}
	return false
}
