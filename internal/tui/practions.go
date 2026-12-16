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

// PR actions in the ^O popup and ^G: on a PR row, ^X then M merges it, D
// turns it to a draft or back to ready, C closes or reopens it, O opens it
// in the browser and S selects the session that owns it (prdetails.go).
// The popup's filter box takes letters and the Ctrl editing keys, so they're
// a chord of the popup's own (popChord), as ^X acts on the selected thing
// outside it. M is one key for every merge (mergeKind): a PR GitHub calls
// ready merges at once (a merge commit), one waiting on its checks or on
// GitHub turns on auto-merge at once, and one branch protection holds back
// (review required, failing checks, changes requested, unanswered threads,
// behind) asks y/n in red, saying why, before merging as admin past it.
// Conflicts refuse. Only that admin merge, close and a merge before what
// ccs depends says it waits on ask y/n first (prAsk). One runs at a time (prActing),
// off the UI goroutine through prActRun (github.ActOnPR: gh, then GitHub
// asked about the PR again, then each live session claiming it told over its
// socket), and its outcome shows in the popup (prActNote) until the next key,
// wrapped to the popup's width (prActLines).
//
// A merge is a merge commit whenever the PR's repo allows one. Before asking
// to merge, ccs reads which methods the repo allows (github.LookupRepoMerges,
// off the UI goroutine, once per repo per process: prMergesWait meanwhile);
// a repo with merge commits off gets a question offering only the methods it
// allows as keys (prAsk.methods: s squash, r rebase), never a silent
// fallback. When the settings can't be read, it asks as before and, if
// GitHub refuses the merge commit (github.MergeCommitsRefused), asks then.

// prActRun runs an action; stubbed in tests.
var prActRun = github.ActOnPR

// prMergesCached and prMergesLookup are a repo's merge settings, from what
// this process knows and from GitHub; stubbed in tests (TestMain).
var (
	prMergesCached = github.CachedRepoMerges
	prMergesLookup = github.LookupRepoMerges
)

// prAsk is a PR action waiting for an answer: y/n, or with methods (merge
// commits are off in its repo) one of their keys.
type prAsk struct {
	url     string
	act     github.PRAction
	text    string
	red     bool
	methods []github.MergeMethod
}

// prMethodKey is each method's key in a methods question.
var prMethodKey = map[github.MergeMethod]string{github.MethodSquash: "s", github.MethodRebase: "r"}

// prMergesWait is a merge key waiting for its repo's merge settings.
type prMergesWait struct {
	url string
	key string // prActKey's: merge or admin
}

// prMergesMsg is a repo's merge settings, read for a waiting key.
type prMergesMsg struct {
	url, key string
	merges   github.RepoMerges
	err      error
}

// prActDoneMsg is an action's outcome.
type prActDoneMsg struct {
	url    string
	act    github.PRAction
	method github.MergeMethod
	res    github.PRActResult
}

// prNoteMaxLines caps the outcome's lines in the popup; the whole of it is in
// the activity log.
const prNoteMaxLines = 6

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
	if m.prScr != nil {
		return m.prScr.sel
	}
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

// prKeys is what each of ^X M, D and C does to the PR p now, "" where
// that key does nothing: merge, auto-merge or admin merge (mergeKind),
// draft or ready, close or reopen.
func prKeys(p github.PRInfo) (merge, draft, closing string) {
	switch p.State {
	case "OPEN":
		closing = "close"
		if p.Draft {
			return "", "ready", closing
		}
		merge, _ = mergeKind(p)
		return merge, "draft", closing
	case "CLOSED":
		return "", "", "reopen"
	}
	return "", "", ""
}

// mergeKind is what ^X M does to the open, non-draft PR p, judged as if
// nothing it waits on (ccs depends) held it, and why: "merge" when GitHub
// calls it ready (or mergeable with only optional checks failing),
// "auto-merge" while it waits on its checks or on GitHub, "admin merge"
// when branch protection holds it back, "" with conflicts, which no merge
// gets past.
func mergeKind(p github.PRInfo) (kind, why string) {
	q := p
	q.BlockedBy, q.ClosedAfter = nil, nil
	g, why := q.Status()
	switch {
	case g == github.PRReady, strings.HasPrefix(why, "optional checks failing"):
		return "merge", why
	case why == "conflicts":
		return "", why
	case g == github.PRFix, why == "review required", why == github.StaleApproval, why == "blocked":
		return "admin merge", why
	}
	return "auto-merge", why
}

// prActHints is the PR action line's keys for the highlighted row; while
// ^X waits for its letter, the letters alone.
func (m model) prActHints(u string) string {
	merge, draft, closing := prKeys(m.prs[u])
	pre := "^X "
	if m.popChord || (m.prScr != nil && m.chordX) {
		pre = ""
	}
	var pairs []string
	for _, k := range []struct{ key, what string }{{"M", merge}, {"D", draft}, {"C", closing}, {"O", "open"}, {"S", "its session"}} {
		if k.what != "" {
			pairs = append(pairs, pre+k.key, k.what)
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	return hints(pairs...)
}

// prActLine is the PR tab's lines over the hint row, joined: a question
// waiting for its answer, else the last action's outcome, else what the keys
// do to the highlighted PR. Empty off the PR tab.
func (m model) prActLine(width int) string {
	return strings.Join(m.prActLines(width), "\n")
}

// prActLines is prActLine's lines, each fitting width: a question or an
// outcome is wrapped, never cut, the outcome to at most prNoteMaxLines.
func (m model) prActLines(width int) []string {
	switch {
	case m.prAsk != nil:
		colour := "\033[1m"
		if m.prAsk.red {
			colour = "\033[1;31m"
		}
		lines := wrapIndent("", colour, m.prAsk.text, width)
		var keys []string
		for _, mt := range m.prAsk.methods {
			keys = append(keys, prMethodKey[mt], string(mt))
		}
		if len(keys) > 0 {
			keys = append(keys, "n", "cancel")
		} else {
			keys = []string{"y", "yes", "n", "no"}
		}
		h := "\033[90m" + hints(keys...) + "\033[0m"
		if last := lines[len(lines)-1]; ansi.StringWidth(last)+1+ansi.StringWidth(h) <= width {
			lines[len(lines)-1] = last + " " + h
		} else {
			lines = append(lines, h)
		}
		return lines
	case m.prActNote != "":
		colour := "\033[90m"
		if m.prActBad {
			colour = "\033[31m"
		}
		var lines []string
		for _, para := range strings.Split(m.prActNote, "\n") {
			lines = append(lines, wrapIndent("", colour, para, width)...)
		}
		if len(lines) > prNoteMaxLines {
			lines = append(lines[:prNoteMaxLines-1], "\033[90m"+ansi.Truncate("… the whole message is in the activity log", width, "…")+"\033[0m")
		}
		return lines
	case m.prMergesWait != nil:
		return []string{"\033[90m" + ansi.Truncate(github.PRName(m.prMergesWait.url)+": checking which merge methods "+github.RepoOf(m.prMergesWait.url)+" allows…", width, "…") + "\033[0m"}
	case m.prActing != "":
		return []string{"\033[90m" + ansi.Truncate(github.PRName(m.prActing)+": working…", width, "…") + "\033[0m"}
	}
	if u := m.prRow(); u != "" {
		return []string{"\033[90m" + ansi.Truncate(m.prActHints(u), width, "…") + "\033[0m"}
	}
	return nil
}

// prPopKey takes the popup's PR keys: a question's answer, ^X and its
// letter. handled is false for any other key, which goes on as before.
func (m model) prPopKey(k string) (model, tea.Cmd, bool) {
	if a := m.prAsk; a != nil {
		if len(a.methods) > 0 { // merge commits are off: one of its methods, or cancel
			for _, mt := range a.methods {
				if strings.ToLower(k) == prMethodKey[mt] {
					m.prAsk = nil
					cmd := m.startPRAct(a.url, a.act, mt)
					return m, cmd, true
				}
			}
			if k == "n" || k == "N" || k == "esc" {
				m.prAsk = nil
				m.prActNote, m.prActBad = "", false
			}
			return m, nil, true
		}
		switch k {
		case "y", "Y":
			m.prAsk = nil
			cmd := m.startPRAct(a.url, a.act, "")
			return m, cmd, true
		case "n", "N", "esc":
			m.prAsk = nil
			m.prActNote, m.prActBad = "", false
		}
		return m, nil, true // the question has the keys until answered
	}
	if m.prMergesWait != nil && k == "esc" { // stop waiting for the repo's settings
		m.prMergesWait = nil
		return m, nil, true
	}
	if m.popChord {
		m.popChord = false
		letter := strings.ToLower(strings.TrimPrefix(k, "ctrl+"))
		switch letter {
		case "o": // open it in the browser
			if u := m.prRow(); u != "" {
				stats.Record("tui.link_open", stats.Key)
				return m, openLinkCmd(u), true
			}
			return m, nil, true
		case "s": // select the session that owns it
			return m.prOwnerKey(), nil, true
		}
		key := map[string]string{"m": "merge", "d": "draft", "c": "close"}[letter]
		if key == "" {
			return m, nil, true // an unknown chord does nothing
		}
		m, cmd := m.prActKey(key)
		m, run := m.runUnasked()
		return m, tea.Batch(cmd, run), true
	}
	if k == "ctrl+x" {
		m.popChord = true
		m.prActNote, m.prActBad = "", false
		return m, nil, true
	}
	m.prActNote, m.prActBad = "", false // shown until the next key
	return m, nil, false
}

// runUnasked starts an action that needs no answer (prAsk with no text:
// draft, ready, and a merge or auto-merge nothing holds back) at once.
func (m model) runUnasked() (model, tea.Cmd) {
	a := m.prAsk
	if a == nil || a.text != "" {
		return m, nil
	}
	m.prAsk = nil
	cmd := m.startPRAct(a.url, a.act, "")
	return m, cmd
}

// applyPRMerges takes in a repo's merge settings for the key waiting on them:
// acts or asks now, unless the wait was dropped or the highlighted row has
// moved. A failed read goes on as before, with a merge commit.
func (m model) applyPRMerges(msg prMergesMsg) (model, tea.Cmd) {
	w := m.prMergesWait
	if w == nil || w.url != msg.url || w.key != msg.key {
		return m, nil
	}
	m.prMergesWait = nil
	if (!m.linksOpen && m.prScr == nil) || m.prRow() != msg.url {
		return m, nil
	}
	if msg.err != nil {
		state.LogActivity("pr action: merge settings of %s: %v; trying a merge commit", github.RepoOf(msg.url), msg.err)
	}
	m, _ = m.prActKeyWith(msg.key, &msg.merges, msg.err != nil)
	return m.runUnasked()
}

// prActKey works out what key (merge, draft, close) does to the
// highlighted PR and asks, or says why it does nothing. A row that isn't a
// PR ignores it. A merge first needs its repo's merge settings: the command
// reads them when this process doesn't know them yet.
func (m model) prActKey(key string) (model, tea.Cmd) {
	return m.prActKeyWith(key, nil, false)
}

// prActKeyWith is prActKey with the repo's merge settings given (read, nil
// for the cache), or unknown (the read failed: ask for a merge commit).
func (m model) prActKeyWith(key string, merges *github.RepoMerges, unknown bool) (model, tea.Cmd) {
	u := m.prRow()
	if u == "" {
		return m, nil
	}
	name := github.PRName(u)
	if m.prActing != "" {
		m.prActNote, m.prActBad = github.PRName(m.prActing)+" is still being acted on: wait for it", false
		return m, nil
	}
	p := m.prs[u]
	if p.State == "" || p.State == "GONE" {
		m.prActNote, m.prActBad = name+" hasn't been looked up: nothing to act on yet", false
		return m, nil
	}
	merge, draft, closing := prKeys(p)
	ask := func(act github.PRAction, text string, red bool) (model, tea.Cmd) {
		m.prAsk = &prAsk{url: u, act: act, text: text, red: red}
		return m, nil
	}
	why := func(s string) (model, tea.Cmd) {
		m.prActNote, m.prActBad = name+": "+s, false
		return m, nil
	}
	// askMerge asks for a merge: with a merge commit (text; "" starts it
	// with no question) when the repo allows one or its settings couldn't be
	// read, else among the methods it allows (offText), after reading the
	// settings if they aren't known.
	askMerge := func(act github.PRAction, text, offText string, red bool) (model, tea.Cmd) {
		r, ok := github.RepoMerges{}, false
		if merges != nil {
			r, ok = *merges, true
		} else if !unknown {
			r, ok = prMergesCached(u)
		}
		switch {
		case unknown, ok && r.Merge:
			return ask(act, text, red)
		case ok && len(r.Others()) == 0:
			return why(github.RepoOf(u) + " allows no merge method ccs can use")
		case ok:
			m.prAsk = &prAsk{url: u, act: act, text: "Merge commits are off in " + github.RepoOf(u) + ". " + offText, red: red, methods: r.Others()}
			return m, nil
		}
		m.prMergesWait = &prMergesWait{url: u, key: key}
		return m, func() tea.Msg {
			r, err := prMergesLookup(u)
			return prMergesMsg{url: u, key: key, merges: r, err: err}
		}
	}
	waits := ""
	if len(p.BlockedBy) > 0 {
		waits = " It must merge after " + prNames(p.BlockedBy) + " (ccs depends)."
	}
	switch key {
	case "merge":
		_, held := mergeKind(p)
		switch merge {
		case "merge": // GitHub allows it: no question, unless ccs depends says it waits
			text := ""
			if waits != "" {
				text = "Merge " + name + " with a merge commit?" + waits
			}
			return askMerge(github.ActMerge, text, "Merge "+name+" by which method?"+waits, false)
		case "auto-merge":
			text := ""
			if waits != "" {
				text = "Turn on auto-merge for " + name + " (" + held + "): GitHub merges it with a merge commit once it may?" + waits
			}
			return askMerge(github.ActAutoMerge, text,
				"Turn on auto-merge for "+name+" ("+held+"): GitHub merges it once it may, by which method?"+waits, false)
		case "admin merge":
			return askMerge(github.ActAdmin, name+" is held back: "+held+". Merge it as admin anyway? This bypasses its required checks and reviews."+waits,
				name+" is held back: "+held+". Merge it as admin anyway, bypassing its required checks and reviews, by which method?"+waits, true)
		}
		switch {
		case p.Draft:
			return why("a draft: ^X D marks it ready first")
		case held == "conflicts":
			return why("conflicts with its base: resolve them first")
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
	case "close":
		switch closing {
		case "close":
			return ask(github.ActClose, "Close "+name+" without merging?", false)
		case "reopen":
			return ask(github.ActReopen, "Reopen "+name+"?", false)
		}
		return why("already merged")
	}
	return m, nil
}

// startPRAct runs act on u off the UI goroutine, a merge landing by method
// ("" a merge commit).
func (m *model) startPRAct(u string, act github.PRAction, method github.MergeMethod) tea.Cmd {
	if m.prActing != "" {
		return nil
	}
	m.prActing = u
	m.prActNote, m.prActBad = "", false
	stats.Record(prActStat[act], stats.Key)
	how := ""
	if method != "" {
		how = " (" + string(method) + ")"
	}
	state.LogActivity("pr action: %s%s %s: started", act, how, u)
	return func() tea.Msg {
		return prActDoneMsg{url: u, act: act, method: method, res: prActRun(act, u, method)}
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
		state.LogActivity("pr action: %s %s: failed: %v", msg.act, msg.url, r.Err)
		if msg.act.IsMerge() && (msg.method == "" || msg.method == github.MethodMerge) && github.MergeCommitsRefused(r.Err) {
			// Its settings couldn't be read (or have changed): ask now, offering
			// what the repo is known to allow, else both.
			methods := []github.MergeMethod{github.MethodSquash, github.MethodRebase}
			if c, ok := prMergesCached(msg.url); ok && len(c.Others()) > 0 {
				methods = c.Others()
			}
			text := "GitHub refused a merge commit: they're off in " + github.RepoOf(msg.url) + ". Merge " + name + " by which method?"
			switch msg.act {
			case github.ActAutoMerge:
				text = "GitHub refused a merge commit: they're off in " + github.RepoOf(msg.url) + ". Turn on auto-merge for " + name + " by which method?"
			case github.ActAdmin:
				text = "GitHub refused a merge commit: they're off in " + github.RepoOf(msg.url) + ". Merge " + name + " as admin, bypassing its required checks and reviews, by which method?"
			}
			m.prAsk = &prAsk{url: msg.url, act: msg.act, text: text, red: msg.act == github.ActAdmin, methods: methods}
			return
		}
		m.prActNote, m.prActBad = "couldn't "+prActVerb[msg.act]+" "+name+": "+transcript.CleanText(strings.TrimSpace(r.Err.Error())), true
		return
	}
	note := name + " " + msg.act.Done()
	if msg.act.IsMerge() && msg.method != "" && msg.method != github.MethodMerge {
		note += " (" + string(msg.method) + ")"
	}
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
