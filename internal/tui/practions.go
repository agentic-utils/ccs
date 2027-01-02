package tui

import (
	"cmp"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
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
// Conflicts refuse. Only that admin merge and a merge before what ccs depends
// says it waits on ask y/n first (prAsk): a merge can't be taken back. Closing,
// reopening and draft or ready happen at once, and ^Z does the opposite
// (prOpposite, history.go). Actions on different
// PRs run at once, at most prActMax of them (prActing, by PR; past that, and
// for a second action on a PR one is running on, a note says to wait, and
// nothing is queued), each off the UI goroutine through prActRun
// (github.ActOnPR: gh, then GitHub asked about the PR again, then each live
// session claiming it told over its socket). While one runs its PR's row
// says what it's doing (prWhyFor), and its outcome is its PR's (prDone):
// shown, wrapped to the popup's width (prActLines), while that PR's row is
// highlighted, until the next key pressed there, so one finishing never
// wipes another's.
//
// A merge is a merge commit whenever the PR's repo allows one. Before asking
// to merge, ccs reads which methods the repo allows (github.LookupRepoMerges,
// off the UI goroutine, once per repo per process: prMergeWaits meanwhile, one
// a PR, which moving to another row or closing the screen doesn't end);
// a repo with merge commits off gets a question offering only the methods it
// allows as keys (prAsk.methods: s squash, r rebase), never a silent
// fallback. When the settings can't be read, it asks as before and, if
// GitHub refuses the merge commit (github.MergeCommitsRefused), asks then.

// prActRun runs an action; stubbed in tests.
var prActRun = github.ActOnPR

// prActMax caps the PR actions running at once, so a key held down can't
// start dozens of gh calls.
const prActMax = 4

// prRun is an action running on a PR.
type prRun struct {
	below  []github.StackMember
	target mergeTarget
	act    github.PRAction
	method github.MergeMethod
	undo   int  // beginUndoable's id, 0 when ^Z can't take it back
	undoes bool // it is ^Z taking an earlier one back
}

// prOpposite is the action that takes each one back. A merge has none.
var prOpposite = map[github.PRAction]github.PRAction{
	github.ActClose:  github.ActReopen,
	github.ActReopen: github.ActClose,
	github.ActDraft:  github.ActReady,
	github.ActReady:  github.ActDraft,
}

// prActDid and prActIng are each of those as "^Z undo: ..." names it, done and
// still running.
var (
	prActDid = map[github.PRAction]string{github.ActClose: "closed ", github.ActReopen: "reopened ", github.ActDraft: "drafted ", github.ActReady: "readied "}
	prActIng = map[github.PRAction]string{github.ActClose: "closing ", github.ActReopen: "reopening ", github.ActDraft: "drafting ", github.ActReady: "readying "}
)

// prOutcome is an action's outcome, kept for its PR until seen.
type prOutcome struct {
	note string
	bad  bool
	undo string // the change ^Z takes back, as undoStep.what; "" for none
}

// prMergesCached and prMergesLookup are a repo's merge settings, from what
// this process knows and from GitHub; stubbed in tests (TestMain).
var (
	prMergesCached = github.CachedRepoMerges
	prMergesLookup = github.LookupRepoMerges
)

// prAsk is a PR action waiting for an answer: y/n, or with methods (merge
// commits are off in its repo) one of their keys.
type prAsk struct {
	below   []github.StackMember
	method  github.MergeMethod
	target  mergeTarget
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
	filter  *prScreen // only when the merge key was pressed while filtering
	editRev uint64
	target  mergeTarget
	url     string
	key     string // prActKey's: merge or admin
}

// prMergesMsg is a repo's merge settings, read for a waiting key.
type prMergesMsg struct {
	*prMergesWait
	merges github.RepoMerges
	err    error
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

// prActDoing is each action as its PR's row says it while it runs.
var prActDoing = map[github.PRAction]string{
	github.ActMerge:     "merging…",
	github.ActAutoMerge: "turning on auto-merge…",
	github.ActAdmin:     "admin merging…",
	github.ActDraft:     "turning to a draft…",
	github.ActReady:     "marking ready…",
	github.ActClose:     "closing…",
	github.ActReopen:    "reopening…",
}

// prMergeChecking is a row whose merge waits for its repo's settings.
const prMergeChecking = "about to merge…"

// prWhyFor is prWhy for u's row: what an action running on it is doing, or,
// while a failure's note waits to be seen, that it failed first.
func (m model) prWhyFor(u string, p github.PRInfo) string {
	if r, ok := m.prActing[u]; ok {
		return prActDoing[r.act]
	}
	if m.prMergeWaits[u] != nil {
		return prMergeChecking
	}
	why := m.prWhy(p)
	if o, ok := m.prDone[u]; ok && o.bad {
		return "action failed · " + why
	}
	return why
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
	if m.onScreen() {
		return m.prScr.sel
	}
	if readOnlyTab(m.linksTab) {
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
// calls it ready (with only optional checks failing too, which it names),
// "auto-merge" while it waits on its checks or on GitHub, "admin merge"
// when branch protection holds it back, "" with conflicts or in a merge
// queue, which no merge gets past. One the queue dropped can be tried again.
func mergeKind(p github.PRInfo) (kind, why string) {
	g, why := p.ByHand().Status()
	why = github.StatusBase(why)
	switch {
	case g == github.PRReady, strings.HasPrefix(why, github.LeftQueue):
		return "merge", why
	case why == "conflicts", why == github.QueuedToMerge, why == github.QueueStuck:
		return "", why
	// Answering every thread leaves it to the reviewer to resolve. GitHub
	// can still require those resolutions before allowing a normal merge.
	case strings.HasSuffix(why, "answered") && (p.MergeState == "BLOCKED" || p.Watched != nil && p.Watched.MergeState == "BLOCKED"):
		return "admin merge", why
	case g == github.PRFix, why == "review required", why == github.StaleApproval, why == "blocked":
		return "admin merge", why
	}
	return "auto-merge", why
}

// prActHints is the PR action line's keys for the highlighted row; while
// ^X waits for its letter, the letters alone.
func (m model) prActHints(u string) string {
	merge, draft, closing := prKeys(m.prs[u])
	if len(m.prMarks) > 0 { // M merges the marked ones: markHints says so
		merge = ""
	}
	pre := "^X "
	if m.popChord || m.onScreen() && m.chordX {
		pre = ""
	}
	var pairs []string
	if u := m.undoHint(); u != "" && pre != "" {
		pairs = append(pairs, "^Z", u)
	}
	session := ""
	if m.prOwnerSession(u) != "" {
		session = "its session"
	}
	for _, k := range []struct{ key, what string }{{"M", merge}, {"D", draft}, {"C", closing}, {"O", "open"}, {"S", session}} {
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
	case m.chordX && m.onScreen() && m.prRow() != "" && m.mergeWaitHere() == nil:
		return m.prActionKeys(m.prRow(), m.markHints(), width)
	case m.prActNote != "":
		return noteLines(m.prActNote, m.prActBad, width)
	case m.mergeWaitHere() != nil:
		u := m.prRow()
		return []string{"\033[90m" + ansi.Truncate(github.PRName(u)+": checking which merge methods "+github.RepoOf(u)+" allows…", width, "…") + "\033[0m"}
	}
	u := m.prRow()
	marks := m.markHints()
	if u == "" {
		if marks != "" { // as tall as on a PR's row
			return []string{ansi.Truncate(marks, width, "…"), ""}
		}
		return nil
	}
	if o, ok := m.prDone[u]; ok {
		note := o.note
		if u := m.undoHint(); u != "" { // what ^Z is about now, which may be another change
			if o.undo != "" && u == undoText(o.undo) {
				u = "undo"
			}
			note += " · ^Z " + u
		}
		return noteLines(note, o.bad, width)
	}
	if r, ok := m.prActing[u]; ok {
		return []string{"\033[90m" + ansi.Truncate(github.PRName(u)+": "+prActDoing[r.act], width, "…") + "\033[0m"}
	}
	return m.prActionKeys(u, marks, width)
}

func (m model) prActionKeys(u, marks string, width int) []string {
	keys := []string{"\033[90m" + ansi.Truncate(m.prActHints(u), width, "…") + "\033[0m"}
	if marks != "" {
		keys = append([]string{ansi.Truncate(marks, width, "…")}, keys...)
	}
	return keys
}

// noteLines is an outcome's lines, each paragraph wrapped to width, red when
// bad, at most prNoteMaxLines.
func noteLines(note string, bad bool, width int) []string {
	colour := "\033[90m"
	if bad {
		colour = "\033[31m"
	}
	var lines []string
	for _, para := range strings.Split(note, "\n") {
		lines = append(lines, wrapIndent("", colour, para, width)...)
	}
	if len(lines) > prNoteMaxLines {
		lines = append(lines[:prNoteMaxLines-1], "\033[90m"+ansi.Truncate("… the whole message is in the activity log", width, "…")+"\033[0m")
	}
	return lines
}

// shownOutcome is the PR whose outcome prActLines draws now, "" for none.
func (m model) shownOutcome() string {
	if m.prAsk != nil || m.prActNote != "" || m.mergeWaitHere() != nil {
		return ""
	}
	u := m.prRow()
	if _, ok := m.prDone[u]; !ok {
		return ""
	}
	return u
}

// keySeen clears what a key press ends: the popup's note and the outcome
// on show, each shown until the next key.
func (m *model) keySeen() {
	if u := m.shownOutcome(); u != "" {
		delete(m.prDone, u)
	}
	m.prActNote, m.prActBad = "", false
}

// prPopKey takes the popup's PR keys: a question's answer, ^X and its
// letter. handled is false for any other key, which goes on as before.
func (m model) prPopKey(k string) (model, tea.Cmd, bool) {
	if a := m.prAsk; a != nil {
		if len(a.methods) > 0 { // merge commits are off: one of its methods, or cancel
			for _, mt := range a.methods {
				if strings.ToLower(k) == prMethodKey[mt] {
					m.prAsk = nil
					cmd := m.startPRAct(a, mt)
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
			cmd := m.startPRAct(a, a.method)
			return m, cmd, true
		case "n", "N", "esc":
			m.prAsk = nil
			m.prActNote, m.prActBad = "", false
		}
		return m, nil, true // the question has the keys until answered
	}
	if w := m.mergeWaitHere(); w != nil && k == "esc" { // stop waiting for the repo's settings
		delete(m.prMergeWaits, w.url)
		return m, nil, true
	}
	if m.popChord {
		m.popChord = false
		letter := strings.ToLower(strings.TrimPrefix(k, "ctrl+"))
		if letter == "m" && len(m.prMarks) > 0 && m.canMark() { // the marked ones (prbatch.go)
			cmd := m.startBatch()
			return m, cmd, true
		}
		switch letter {
		case " ", "a": // mark it, also while the filter has text, or every ready one
			if !m.onScreen() && m.canMark() {
				if letter == "a" {
					m.keySeen()
					m.markAllReady()
				} else {
					m.markPR()
				}
			}
			return m, nil, true
		case "o": // open it in the browser
			if u := cmp.Or(m.prRow(), m.decisionTabLink()); u != "" {
				stats.Record("tui.link_open", stats.Key)
				return m, openLinkCmd(u), true
			}
			return m, nil, true
		case "b": // send a decision back
			m.tabBack()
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
		m.keySeen()
		return m, nil, true
	}
	m.keySeen() // shown until the next key
	if k == "ctrl+z" && m.linksOpen && m.linksTab == tabPRs {
		return m, m.prUndo(), true
	}
	if k == " " && m.linksOpen && m.linksTab == tabPRs && m.linksInput.Value() == "" { // no filter starts with a space
		m.markPR()
		return m, nil, true
	}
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
	cmd := m.startPRAct(a, "")
	return m, cmd
}

// A late choice of merge method must never take s or r away from a
// text editor. An explicit merge chord inside an untouched filter can
// still get the methods it asked for.
func (m model) canOfferMethods(w *prMergesWait) bool {
	sc := m.prScr
	if sc == nil {
		return true
	}
	if sc.jobs != nil || sc.review != nil {
		return false
	}
	return !sc.filtering || w != nil && w.filter == sc && w.editRev == sc.editRev
}

// applyPRMerges takes in a repo's merge settings for the key waiting on them.
// With its PR still highlighted and the keys free it acts or asks now;
// otherwise the merge carries on without you (mergeAway). A failed read goes
// on as before, with a merge commit.
func (m model) applyPRMerges(msg prMergesMsg) (model, tea.Cmd) {
	w := msg.prMergesWait
	if w == nil || m.prMergeWaits[w.url] != w { // Esc dropped it
		return m, nil
	}
	delete(m.prMergeWaits, w.url)
	if msg.err != nil {
		state.LogActivity("pr action: merge settings of %s: %v; trying a merge commit", github.RepoOf(w.url), msg.err)
	}
	here := (m.linksOpen || m.prScr != nil) && m.prRow() == w.url && m.prAsk == nil && m.prBatch == nil &&
		m.canOfferMethods(w) && (len(m.prMarks) == 0 || m.prMarks[w.url])
	if !here {
		cmd := m.mergeAway(w, msg)
		return m, cmd
	}
	if !m.checkMergeTarget(w.url, w.target) {
		return m, nil
	}
	m, _ = m.prActKeyWith(w.url, w.key, &msg.merges, msg.err != nil)
	return m.runUnasked()
}

// mergeAway carries on with a merge whose PR you have left, or while the keys
// are busy with something else: it starts when the PR is as it was at the key
// press and nothing needs asking. Otherwise why it didn't is the PR's
// outcome, shown on its row: a question never takes the keys from elsewhere.
func (m *model) mergeAway(w *prMergesWait, msg prMergesMsg) tea.Cmd {
	left := func(why string) tea.Cmd {
		note := github.PRName(w.url) + " wasn't merged: " + why
		state.LogActivity("pr action: %s", note)
		if m.prDone == nil {
			m.prDone = map[string]prOutcome{}
		}
		m.prDone[w.url] = prOutcome{note: note, bad: true}
		if !m.linksOpen && m.prScr == nil { // no row shows it
			m.note(note)
		}
		return nil
	}
	if m.mergeTarget(w.url) != w.target {
		return left("it changed while ccs was checking, look at it and try again")
	}
	try := *m // works out the action without touching what's on screen
	try.prAsk, try.prActNote = nil, ""
	try, _ = try.prActKeyWith(w.url, w.key, &msg.merges, msg.err != nil)
	switch a := try.prAsk; {
	case a == nil:
		return left(strings.TrimPrefix(try.prActNote, github.PRName(w.url)+": "))
	case a.text != "":
		return left("it needs your answer, press ^X M on it again")
	default:
		note, bad := m.prActNote, m.prActBad
		cmd := m.runPRAct(w.url, prRun{act: a.act, target: w.target})
		m.prActNote, m.prActBad = note, bad // another row's
		return cmd
	}
}

// mergeWaitHere is the highlighted PR's wait for its repo's merge settings,
// nil when it has none.
func (m model) mergeWaitHere() *prMergesWait {
	if len(m.prMergeWaits) == 0 {
		return nil
	}
	return m.prMergeWaits[m.prRow()]
}

// prActKey works out what key (merge, draft, close) does to the
// highlighted PR and asks, or says why it does nothing. A row that isn't a
// PR ignores it. A merge first needs its repo's merge settings: the command
// reads them when this process doesn't know them yet.
func (m model) prActKey(key string) (model, tea.Cmd) {
	return m.prActKeyWith(m.prRow(), key, nil, false)
}

// prActKeyWith is prActKey on the PR u with the repo's merge settings given (read, nil
// for the cache), or unknown (the read failed: ask for a merge commit).
func (m model) prActKeyWith(u, key string, merges *github.RepoMerges, unknown bool) (model, tea.Cmd) {
	if u == "" {
		return m, nil
	}
	name := github.PRName(u)
	if busy := m.prActBusy(u); busy != "" {
		m.prActNote, m.prActBad = busy, false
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
		if act.IsMerge() {
			m.prAsk.target = m.mergeTarget(u)
		}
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
		target := m.mergeTarget(u)
		if target.head == "" {
			return why("commit unknown or out of date, refresh before merging")
		}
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
			m.prAsk = &prAsk{target: target, url: u, act: act, text: "Merge commits are off in " + github.RepoOf(u) + ". " + offText, red: red, methods: r.Others()}
			return m, nil
		}
		w := &prMergesWait{url: u, key: key, target: target}
		if sc := m.prScr; sc != nil && sc.filtering {
			w.filter, w.editRev = sc, sc.editRev
		}
		if m.prMergeWaits == nil {
			m.prMergeWaits = map[string]*prMergesWait{}
		}
		m.prMergeWaits[u] = w
		return m, func() tea.Msg {
			r, err := prMergesLookup(u)
			return prMergesMsg{prMergesWait: w, merges: r, err: err}
		}
	}
	waits := ""
	if len(p.BlockedBy) > 0 {
		waits = " It must merge after " + prNames(p.BlockedBy) + " (ccs depends)."
	}
	if names := p.OptionalFailing(); len(names) > 0 { // never merged without being told which
		waits = " Optional checks failing: " + transcript.CleanText(strings.Join(names, ", ")) + "." + waits
	}
	switch key {
	case "merge":
		_, held := mergeKind(p)
		switch merge {
		case "merge": // GitHub allows it: no question, unless optional checks fail or ccs depends says it waits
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
		case held == github.QueueStuck:
			return why("in the merge queue, which can't merge it: rebase it on its base, then queue it again")
		case held == github.QueuedToMerge:
			return why("already queued to merge: GitHub merges it once the queue's checks pass")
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
			return ask(github.ActClose, "", false)
		case "reopen":
			return ask(github.ActReopen, "", false)
		}
		return why("already merged")
	}
	return m, nil
}

// prActBusy says why no action can start on u now: one is running on it or
// waiting for its repo's merge settings, or prActMax are. "" when one can.
func (m model) prActBusy(u string) string {
	if _, ok := m.prActing[u]; ok || m.prMergeWaits[u] != nil {
		return github.PRName(u) + " is still being acted on: wait for it"
	}
	if n := len(m.prActing) + len(m.prMergeWaits); n >= prActMax { // a waiting merge keeps its place
		return strconv.Itoa(n) + " PR actions are running, the most at once: wait for one to finish"
	}
	return ""
}

// A status refresh can replace a merge with another action even when
// the URL stays the same. Keep the commit and action from the key
// press through the asynchronous settings lookup and any questions.
type mergeTarget struct{ head, base, kind, reason, waits string }

func (m model) mergeTarget(u string) mergeTarget {
	p := m.prs[u]
	head := p.MergeHead()
	if p.State != "OPEN" || p.Draft || head == "" {
		return mergeTarget{}
	}
	if w := p.Watched; w != nil && w.Head != "" && w.Head != head {
		return mergeTarget{}
	}
	if page := m.prPages[u]; page != nil && page.page.Head != "" && page.page.Head != head {
		return mergeTarget{}
	}
	if f := m.prFiles[u]; f != nil && !f.at.IsZero() && f.head != head {
		return mergeTarget{}
	}
	kind, reason := mergeKind(p)
	return mergeTarget{head: head, base: p.BaseRef, kind: kind, reason: reason, waits: strings.Join(p.BlockedBy, "\n")}
}

func (m model) sameMergeTarget(u string, t mergeTarget) bool {
	return t.head != "" && (m.linksOpen || m.prScr != nil) && m.prRow() == u && m.prAsk == nil && m.prBatch == nil &&
		(!m.canMark() || len(m.prMarks) == 0) && (m.prScr == nil || m.prScr.review == nil) && m.mergeTarget(u) == t
}

func (m *model) checkMergeTarget(u string, t mergeTarget) bool {
	if m.sameMergeTarget(u, t) {
		return true
	}
	m.prActNote, m.prActBad = github.PRName(u)+" changed, check the PR and try again", true
	return false
}

// startPRAct runs the selected action off the UI goroutine.
func (m *model) startPRAct(a *prAsk, method github.MergeMethod) tea.Cmd {
	if a.act.IsMerge() && !m.checkMergeTarget(a.url, a.target) {
		return nil
	}
	return m.runPRAct(a.url, prRun{below: a.below, act: a.act, method: method, target: a.target})
}

// undoPRAct is ^Z on an action done on u: the opposite one.
func (m *model) undoPRAct(u string, act github.PRAction) tea.Cmd {
	name := github.PRName(u)
	if busy := m.prActBusy(u); busy != "" {
		m.didUndoable(prActDid[act]+name, func(m *model) tea.Cmd { return m.undoPRAct(u, act) }) // still to be undone
		m.note(busy)
		return nil
	}
	cmd := m.runPRAct(u, prRun{act: prOpposite[act], undoes: true})
	m.note("undoing: " + prActIng[prOpposite[act]] + name)
	return cmd
}

// prUndo is ^Z in the popup or on the PR screen, whose own line shows what it
// says.
func (m *model) prUndo() tea.Cmd {
	cmd := m.undoKey()
	if m.errorMsg != "" {
		m.prActNote, m.prActBad = m.errorMsg, m.errorMsg != m.noteMsg
		m.errorMsg, m.noteMsg = "", ""
	}
	return cmd
}

func (m *model) runPRAct(u string, run prRun) tea.Cmd {
	act, method := run.act, run.method
	if busy := m.prActBusy(u); busy != "" {
		m.prActNote, m.prActBad = busy, false
		return nil
	}
	if m.prActing == nil {
		m.prActing = map[string]prRun{}
	}
	if prOpposite[act] != "" && !run.undoes {
		run.undo = m.beginUndoable(prActIng[act] + github.PRName(u))
	}
	m.prActing[u] = run
	delete(m.prDone, u)
	m.prActNote, m.prActBad = "", false
	stats.Record(prActStat[act], stats.Key)
	how := ""
	if method != "" {
		how = " (" + string(method) + ")"
	}
	state.LogActivity("pr action: %s%s %s: started", act, how, u)
	return prSeenThrough(func() (tea.Msg, string) {
		msg := prActDoneMsg{url: u, act: act, method: method}
		if run.below != nil {
			msg.res = github.ActWithStack(act, u, method, run.target.head, run.below)
		} else {
			msg.res = prActRun(act, u, method, run.target.head)
		}
		if err := msg.res.Err; err != nil {
			return msg, "couldn't " + prActVerb[act] + " " + github.PRName(u) + ": " + transcript.CleanText(strings.TrimSpace(err.Error()))
		}
		return msg, prActNoteFor(msg)
	})
}

// prActionBlocker is why a restart into an update must wait for an action or
// a review GitHub hasn't answered, "" when none is out: the restart would
// lose its outcome.
func (m model) prActionBlocker() string {
	switch {
	case len(m.prActing)+len(m.prMergeWaits) > 0:
		return "a PR action running"
	case m.prPosting != "":
		return "a PR review being posted"
	case m.prTelling != "":
		return "a message about a PR being sent"
	case m.prScr != nil && m.prScr.review != nil:
		return "a PR review being edited"
	}
	return ""
}

// prOut is the PR actions and reviews on their way to GitHub, for ccs's
// exit (finishPRActions).
var prOut struct {
	sync.Mutex
	n       int
	exiting bool
	idle    chan struct{} // closed once n is 0, made by the exit that waits
	said    []string      // the outcomes of those that ended while it waited
}

// prSeenThrough is do as a command ccs's exit waits for; do also gives its
// outcome in words, said and logged only when ccs is already exiting and
// Update will never hear of it.
func prSeenThrough(do func() (tea.Msg, string)) tea.Cmd {
	return func() tea.Msg {
		prOut.Lock()
		prOut.n++
		prOut.Unlock()
		said := "it ended without an answer"
		defer func() { // a panic must not hang the exit
			prOut.Lock()
			defer prOut.Unlock()
			prOut.n--
			if !prOut.exiting {
				return
			}
			prOut.said = append(prOut.said, said)
			if prOut.n == 0 {
				close(prOut.idle)
				prOut.exiting = false
			}
		}()
		msg, words := do()
		said = words
		return msg
	}
}

// finishPRActions, as ccs exits for whatever reason, waits for the PR
// actions and reviews already on their way to GitHub (each has gh's own
// deadline), so none is cut off before the PR's owners are told, and says
// how each went.
func finishPRActions(w io.Writer) {
	prOut.Lock()
	if prOut.n == 0 {
		prOut.Unlock()
		return
	}
	prOut.exiting, prOut.idle, prOut.said = true, make(chan struct{}), nil
	idle := prOut.idle
	prOut.Unlock()
	fmt.Fprintln(w, "Finishing what GitHub was asked to do...")
	<-idle
	prOut.Lock()
	defer prOut.Unlock()
	for _, s := range prOut.said {
		state.LogActivity("pr action: finished as ccs exited: %s", s)
		fmt.Fprintln(w, s)
	}
}

// applyPRAct takes in an action's outcome: its PR's note (prDone), the PR's
// status as GitHub gave it straight after (kept over the watcher's record
// until that is newer, prActedAt), and the activity log. Other PRs' actions
// and notes are left as they are.
func (m *model) applyPRAct(msg prActDoneMsg) tea.Cmd {
	run := m.prActing[msg.url]
	delete(m.prActing, msg.url)
	name := github.PRName(msg.url)
	if run.undoes { // its "undoing" note gives way to the outcome
		m.prActNote, m.prActBad = "", false
	}
	done := func(note string, bad bool) {
		if (run.undo != 0 || run.undoes) && !m.linksOpen && m.prScr == nil { // nothing else shows it
			if m.note(note); bad {
				m.noteMsg = ""
			} else if run.undo != 0 {
				m.note(note + " · ^Z undo")
			}
		}
		if m.prDone == nil {
			m.prDone = map[string]prOutcome{}
		}
		o := prOutcome{note: note, bad: bad}
		if run.undo != 0 && !bad {
			o.undo = prActDid[msg.act] + name
		}
		m.prDone[msg.url] = o
	}
	r := msg.res
	if r.Err != nil {
		state.LogActivity("pr action: %s %s: failed: %v", msg.act, msg.url, r.Err)
		m.failUndoable(run.undo)
		if len(r.Below) > 0 && m.canOfferMethods(nil) && m.sameMergeTarget(msg.url, run.target) {
			names := []string{}
			for _, p := range r.Below {
				names = append(names, github.PRName(p.URL))
			}
			verb := "Merge "
			if msg.act == github.ActAdmin {
				verb = "Admin merge "
			}
			m.prAsk = &prAsk{target: run.target, url: msg.url, act: msg.act, red: msg.act == github.ActAdmin, method: msg.method, below: r.Below, text: verb + name + " together with " + strings.Join(names, ", ") + "?"}
			return nil
		}
		if msg.act.IsMerge() && (msg.method == "" || msg.method == github.MethodMerge) && github.MergeCommitsRefused(r.Err) && m.canOfferMethods(nil) && m.sameMergeTarget(msg.url, run.target) {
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
			m.prAsk = &prAsk{target: run.target, url: msg.url, act: msg.act, text: text, red: msg.act == github.ActAdmin, methods: methods}
			return nil
		}
		// Another question has the keys (or it's no merge commit refusal):
		// the failure is its PR's note; ^X M again asks then.
		done("couldn't "+prActVerb[msg.act]+" "+name+": "+transcript.CleanText(strings.TrimSpace(r.Err.Error())), true)
		return nil
	}
	done(prActNoteFor(msg), false)
	state.LogActivity("pr action: %s %s: done (%s); told %v; couldn't tell %v", msg.act, msg.url, landingLog[r.Landing], r.Told, r.TellErr)
	if r.InfoOK {
		m.takeActInfo(msg.url, r.Info)
	}
	if run.undo == 0 {
		return nil
	}
	cmd, _ := m.finishUndoable(run.undo, prActDid[msg.act]+name, func(m *model) tea.Cmd { return m.undoPRAct(msg.url, msg.act) })
	return cmd
}

// prActNoteFor is how an action that worked reads.
func prActNoteFor(msg prActDoneMsg) string {
	r, name := msg.res, github.PRName(msg.url)
	note := name + " " + msg.act.Done()
	switch r.Landing {
	case github.LandingQueued:
		note = name + " " + github.QueuedToMerge + ": GitHub merges it once the queue's checks pass"
	case github.LandingUnseen:
		note = name + ": gh accepted the merge, but GitHub hasn't shown it merged yet"
	}
	if msg.act.IsMerge() && r.Landing == github.Landed && msg.method != "" && msg.method != github.MethodMerge {
		note += " (" + string(msg.method) + ")"
	}
	if len(r.Told) > 0 {
		note += "; told " + strings.Join(r.Told, ", ")
	}
	if len(r.TellErr) > 0 {
		note += "; couldn't tell " + strings.Join(r.TellErr, "; ")
	}
	return note
}

// landingLog is how far a merge got, for the activity log.
var landingLog = map[github.Landing]string{github.Landed: "as asked", github.LandingQueued: github.QueuedToMerge, github.LandingUnseen: "not seen merged yet"}

// takeActInfo stores u's state as GitHub gave it straight after an action
// here, kept over older answers (staleAfterAct); a PR that has ended loses
// its mark.
func (m *model) takeActInfo(u string, info github.PRInfo) {
	if m.prs == nil {
		m.prs = map[string]github.PRInfo{}
	}
	if m.prActedAt == nil {
		m.prActedAt = map[string]time.Time{}
	}
	info.BlockedBy, info.ClosedAfter = github.BlockedNow(u)
	m.prs[u] = info
	m.prActedAt[u] = time.Now()
	m.prsGen++
	if info.Final() {
		if old := m.asides[u]; old.Set != 0 {
			m.setAside(u, old, github.Aside{})
		}
		delete(m.prMarks, u)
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
