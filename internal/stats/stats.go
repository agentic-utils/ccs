// Package stats counts which ccs features get used, on this machine only, so
// the ones nobody reaches can be made easier to find or dropped.
//
// A use is counted by the feature's id from the registry below, the day, its
// context (tui, cli, mcp, watch, bg) and, in the TUI, whether a key, the mouse
// or ccs itself reached it, with the first and last time and the version at
// the last use. Nothing else can be written: Record drops any id not in the
// registry and any via not in its enum, and Count has no other field, so no
// session name, prompt, path, repo, PR or message text can get in. Counts go
// to one file a month beside settings.json; this package never touches the
// network.
//
// The bg context is ccs's own machinery (hooks, ccs serve, helpers, a status
// line asking for one session's PRs): counted, but reported apart, since
// nobody chose a feature.
//
// On by default. Off with "feature_stats": false in settings.json (ccs stats
// --off) or CCS_NO_STATS=1.
package stats

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Feature is a registry id: "<context>.<name>".
type Feature string

// Via says how a TUI feature was reached.
type Via string

const (
	Key   Via = "key"
	Mouse Via = "mouse"
	Auto  Via = "auto" // ccs did it on its own (auto-focus, auto-update)
)

var vias = map[Via]bool{"": true, Key: true, Mouse: true, Auto: true}

// Event is one line of a month's file as releases before counts wrote it,
// read for the history they kept.
type Event struct {
	T   int64   `json:"t"`
	F   Feature `json:"f"`
	C   string  `json:"c"`
	V   string  `json:"v"`
	Via Via     `json:"via,omitempty"`
}

// Info describes a registered feature for the report.
type Info struct {
	ID   Feature
	What string
}

// Registry is every feature ccs counts, in the order the report lists them.
var Registry = []Info{
	// TUI: actions, never navigation or typing.
	{"tui.open", "Enter: resume a session, or go to its tab"},
	{"tui.box", "Enter/^S/click on a live session: type in its message box"},
	{"tui.held_pane", "Enter on a session whose prompt ccs serve holds: answer it in the bottom pane"},
	{"tui.send", "send a message from the message box"},
	{"tui.run_command", "run a ! command from the message box, in ccs, in the session's folder"},
	{"tui.slash_command", "type a / slash command from the message box into the session's terminal"},
	{"tui.run_send_ask", "^S on a finished ! command's box: offer to send its result to the session"},
	{"tui.run_send", "send a ! command's result (with its output, or the exit code only) to the session it ran for"},
	{"tui.paste_image", "^V paste a screenshot into a message"},
	{"tui.fork", "^F fork a session"},
	{"tui.search", "type a search"},
	{"tui.hit_jump", "^] / ^\\ jump to the next or previous search hit"},
	{"tui.jump_bottom", "Shift+↓ or click Jump to bottom: the preview's newest message"},
	{"tui.jump_top", "Shift+↑: the preview's oldest message"},
	{"tui.links", "^O: open the session's popup (PRs, lists, links, artifacts)"},
	{"tui.popup_tab", "^O then Tab, ←/→ or a click: switch tab"},
	{"tui.all_prs", "^G: open the PR screen, every open PR of yours by readiness"},
	{"tui.pr_page", "the PR screen: Tab to a PR's conversation (description and comments)"},
	{"tui.pr_description", "the PR screen: open the description tab"},
	{"tui.pr_reviewed", "toggle a local file review mark"},
	{"tui.pr_remaining", "toggle remaining files in the diff"},
	{"tui.pr_diff", "the PR screen: Tab (or n, ]) to a PR's diff, every file in one stream"},
	{"tui.pr_next_thread", "the PR screen: } or {, the next or previous unresolved review thread"},
	{"tui.pr_screen_refresh", "the PR screen: r, read from GitHub again"},
	{"tui.pr_approve", "the PR screen: a, enter then y, approve the PR on GitHub"},
	{"tui.pr_request_changes", "the PR screen: x, request changes on the PR on GitHub"},
	{"tui.pr_comment", "the PR screen: c, comment on the PR's conversation on GitHub"},
	{"tui.pr_line_comment", "the PR screen: c on a diff line, a review comment on that line"},
	{"tui.pr_tell", "the PR screen: i, tell the PR's session what's wrong with it, reopening or starting one if none runs"},
	{"tui.all_prs_owner", "^G or ^O then ^X S: select the PR's owning session"},
	{"tui.pr_details", "^O then Enter or a click on a PR: show its details"},
	{"tui.link_open", "open a link (from ^O or a click)"},
	{"tui.pr_merge", "^O ^X M on a ready PR: merge it (a merge commit)"},
	{"tui.pr_mark", "^O space, or m on the PR screen: mark a ready PR to merge with others"},
	{"tui.pr_screen_sort", "s on the PR screen: the longest open first, or the usual order"},
	{"tui.pr_mark_all", "^O ^X A, or M on the PR screen: mark every ready PR shown"},
	{"tui.pr_merge_marked", "^X M with marks, then y: merge the marked PRs"},
	{"tui.pr_auto_merge", "^O ^X M on a PR not ready: turn on auto-merge"},
	{"tui.pr_admin_merge", "^O ^X M on a PR branch protection holds back, then y: merge it as admin"},
	{"tui.pr_draft", "^O ^X D: turn a PR to a draft"},
	{"tui.pr_ready", "^O ^X D on a draft: mark it ready"},
	{"tui.pr_close", "^O ^X C: close a PR"},
	{"tui.pr_reopen", "^O ^X C on a closed PR: reopen it"},
	{"tui.details", "^X F or click the summary line: preview details"},
	{"tui.copy_selection", "drag in the preview or its details: copy the selected text"},
	{"tui.copy_reply", "^T C: copy the selected session's last reply"},
	{"tui.palette", "^T F: open the command palette"},
	{"tui.palette_run", "run an action from the command palette (Enter)"},
	{"tui.refresh", "^R refresh now"},
	{"tui.decisions", "^T D: open the decisions screen"},
	{"tui.decision_back", "^X B: send a decision back"},
	{"tui.decision_session", "go to a decision's session (Enter on it)"},
	{"tui.needs_you", "^Y: open the needs-you screen, everything waiting on you in one list"},
	{"tui.usage", "^T E: open the usage popup, where the Claude allowance goes"},
	{"tui.next_waiting", "Tab while something waits: select the next session waiting on you"},
	{"tui.next_pr", "Tab with nothing waiting: select the next session with a PR ready to merge, else an open PR"},
	{"tui.prev_waiting", "Shift+Tab while something waits: select the previous session waiting on you"},
	{"tui.prev_pr", "Shift+Tab with nothing waiting: select the previous session with a PR ready to merge, else an open PR"},
	{"tui.esc_parent", "Esc on a nested session: select the session it's nested under"},
	{"tui.changelog", "^L changelog"},
	{"tui.help", "? help"},
	{"tui.pin", "^X P pin or unpin"},
	{"tui.pin_move", "Alt+Up/Down move a pinned session"},
	{"tui.lists", "^O: show one of the session's lists (its tab)"},
	{"tui.bin", "^T Z: open the bin"},
	{"tui.undo", "^Z undo the last change made without asking"},
	{"tui.history_back", "Alt+Left on an empty box: back to the session selected before"},
	{"tui.history_forward", "Alt+Right on an empty box: forward again after going back"},
	{"tui.rename", "^X E rename"},
	{"tui.prune", "^X X prune a transcript"},
	{"tui.kill", "^X K stop a session and close its tab"},
	{"tui.open_tab", "^X O go to a session's tab, even while its question has the keys"},
	{"tui.restart", "^X R restart a session"},
	{"tui.turn_interrupt", "^X ^C interrupt the selected session's turn (Esc in its tab)"},
	{"tui.turn_send_now", "^X S send its queued message now (Ctrl+X Ctrl+S in its tab)"},
	{"tui.turn_background", "^X B move its running command to the background (Ctrl+B in its tab)"},
	{"tui.message_back", "^X B go back through messaged sessions"},
	{"tui.handover", "^X W hand a session over to its parent and close it"},
	{"tui.switch", "^X A switch a session to another agent"},
	{"tui.delete", "^X D move a conversation to the bin"},
	{"tui.new_session", "^X N start a new session"},
	{"tui.orchestrator", "^T O open the orchestrator"},
	{"tui.order_tabs", "^T J put terminal tabs in list order"},
	{"tui.orchestrator_setup", "accept the offer to set up an orchestrator"},
	{"tui.tree_view", "^X C cycle closed sessions / folded trees"},
	{"tui.reorg", "^T M plan a reorg into topics"},
	{"tui.reorg_apply", "apply a reorg plan"},
	{"tui.show_steps", "^T S show or fold each turn's steps in the preview"},
	{"tui.open_steps", "click a fold line: open or close one turn's steps"},
	{"tui.hide_list", "^T L hide the session list"},
	{"tui.sidebar_width", "^T W or the divider: resize the session list"},
	{"tui.real_pane", "^T P show the real session pane beside the list"},
	{"tui.real_pane_focus", "Enter on a session shown beside the list"},
	{"tui.auto_focus", "^T A open the auto-focus picker"},
	{"tui.auto_focus_ccs", "^T A turn auto-focus on, selecting in ccs"},
	{"tui.auto_focus_tab", "^T A turn auto-focus on, switching tabs"},
	{"tui.auto_focus_both", "^T A turn auto-focus on, both"},
	{"tui.auto_focus_off", "^T A turn auto-focus off from its picker"},
	{"tui.auto_focus_switch", "auto-focus switched to a waiting session's tab"},
	{"tui.auto_update", "^T I toggle automatic updates"},
	{"tui.keep_current", "^T K toggle auto-restart: idle sessions onto a newer Claude Code"},
	{"tui.keep_current_restart", "auto-restart restarted an idle session onto a newer Claude Code"},
	{"tui.notify_terminal", "^T R notify with the terminal's notification and bell"},
	{"tui.notify_mac", "^T R notify with macOS's notification too"},
	{"tui.away_shown", "what happened while you were away opened by itself"},
	{"tui.away_open", "^T H: open what happened while you were away"},
	{"tui.away_auto", "s in ^T H: whether it opens by itself"},
	{"tui.notify_off", "^T R turn notifications off"},
	{"tui.notify_sent", "notified that a session waits on you"},
	{"tui.web", "^T B open the web UI menu"},
	{"tui.web_open", "^T B open the web UI in the browser, turning it on if off"},
	{"tui.web_on", "^T B turn the web UI on without opening it"},
	{"tui.web_off", "^T B turn the web UI off"},
	{"tui.remote_control", "^T V then v: toggle Remote Control for sessions ccs starts"},
	{"tui.remote_control_popup", "^T V open the Remote Control popup"},
	{"tui.remote_control_now", "^T V then t: turn Remote Control on in the selected running session"},
	{"tui.remote_control_all", "^T V then a: turn Remote Control on in every running session that can take it"},
	{"tui.update_install", "install an offered update"},
	{"tui.update_auto", "an update installed itself while away"},
	{"tui.update_now", "^T N look for the newest ccs and install it now"},
	{"tui.reopen", "reopen sessions after a restart"},
	{"tui.profile", "^T Q record a CPU profile"},
	{"tui.serve", "^T V W start or stop ccs serve (its launchd agent)"},
	{"tui.account", "^T U or click: the account switcher"},
	{"tui.account_switch", "switch Claude account"},
	{"tui.account_add", "add a Claude account"},

	// CLI subcommands and flags (never their values).
	{"cli.tui", "ccs: the list"},
	{"cli.all", "ccs --all"},
	{"cli.max_age", "ccs --max-age"},
	{"cli.claude_args", "ccs -- <claude flags>"},
	{"cli.dump", "ccs --dump"},
	{"cli.help", "ccs --help"},
	{"cli.version", "ccs --version"},
	{"cli.prune", "ccs prune"},
	{"cli.bin", "ccs bin"},
	{"cli.launch", "ccs launch"},
	{"cli.orchestrator", "ccs orchestrator"},
	{"cli.reorg", "ccs reorg"},
	{"cli.adopt", "ccs adopt"},
	{"cli.close", "ccs close"},
	{"cli.restart", "ccs restart"},
	{"cli.switch", "ccs switch"},
	{"cli.link", "ccs link"},
	{"cli.watch", "ccs watch"},
	{"cli.claim", "ccs claim"},
	{"cli.claims", "ccs claims"},
	{"cli.review", "ccs review (gone)"},
	{"cli.prs", "ccs prs"},
	{"cli.orchestrator_report", "ccs orchestrator-report"},
	{"cli.decisions", "ccs decisions"},
	{"cli.depends", "ccs depends"},
	{"cli.tree_stats", "ccs tree-stats"},
	{"cli.sessions", "ccs sessions"},
	{"cli.usage", "ccs usage"},
	{"cli.wait_until", "ccs wait-until"},
	{"cli.mcp", "ccs mcp"},
	{"cli.mcp_install", "ccs mcp install"},
	{"cli.stats", "ccs stats"},
	{"cli.profile", "ccs profile"},
	{"cli.list_notices", "ccs list-notices (counted as bg.list_notices since)"},
	{"cli.hook", "ccs hook install, uninstall, status or child-notices"},
	{"cli.serve", "ccs serve install, uninstall, start, stop, status or qr"},

	// MCP tools.
	{"mcp.search_sessions", "search_sessions"},
	{"mcp.list_sessions", "list_sessions"},
	{"mcp.session_triage", "session_triage"},
	{"mcp.read_session", "read_session"},
	{"mcp.launch_session", "launch_session"},
	{"mcp.close_session", "close_session"},
	{"mcp.receive_handover", "receive_handover"},
	{"mcp.adopt_session", "adopt_session"},
	{"mcp.restart_session", "restart_session"},
	{"mcp.switch_session", "switch_session"},
	{"mcp.list_prs", "list_prs"},
	{"mcp.claim_pr", "claim_pr"},
	{"mcp.list_claims", "list_claims"},
	{"hook.owner_warning", "ccs hook pre-tool warned a session acting on a PR or Slack thread another session owns"},
	{"mcp.depends", "depends"},
	{"mcp.orchestrator_report", "orchestrator_report"},
	{"mcp.session_usage", "session_usage"},
	{"mcp.child_notices", "child_notices"},
	{"mcp.wait_until", "wait_until"},
	{"mcp.profile_ccs", "profile_ccs"},
	{"mcp.subscribe_events", "subscribe_events"},
	{"mcp.unsubscribe_events", "unsubscribe_events"},
	{"mcp.list_events", "list_events"},
	{"mcp.send_message", "send_message"},
	{"mcp.message_status", "message_status"},
	{"mcp.read_messages", "read_messages"},
	{"mcp.list_items", "list_items"},
	{"mcp.list_add", "list_add"},
	{"mcp.list_done", "list_done"},
	{"mcp.list_cancel", "list_cancel"},
	{"mcp.list_edit", "list_edit"},
	{"mcp.list_drop", "list_drop"},
	{"mcp.document_add", "document_add"},
	{"mcp.document_drop", "document_drop"},
	{"tui.document_open", "^O: open a document"},
	{"mcp.log_decision", "log_decision"},
	{"mcp.search_decisions", "search_decisions"},
	{"mcp.list_notice", "a session told its list (or its item on another's) changed"},
	{"mcp.todo_list", "todo_list (now list_items)"},
	{"mcp.todo_add", "todo_add (now list_add)"},
	{"mcp.todo_done", "todo_done (now list_done)"},
	{"mcp.todo_edit", "todo_edit (now list_edit)"},
	{"mcp.todo_drop", "todo_drop (now list_drop)"},

	// ccs watch events and nudges.
	{"watch.watch_started", "watch started"},
	{"watch.new", "a new PR"},
	{"watch.ready", "a PR ready to merge"},
	{"watch.needs_review", "a PR needs review"},
	{"watch.review_not_needed", "a PR stopped needing review"},
	{"watch.checks_failing", "checks failing"},
	{"watch.checks_passed", "checks passed"},
	{"watch.conflicts", "merge conflicts"},
	{"watch.draft", "a PR converted to draft"},
	{"watch.ready_for_review", "a draft PR marked ready for review"},
	{"watch.approved", "approved"},
	{"watch.changes_requested", "changes requested"},
	{"watch.threads_unresolved", "unresolved review threads"},
	{"watch.threads_resolved", "review threads resolved"},
	{"watch.threads_unanswered", "unanswered review threads"},
	{"watch.blocked", "blocked by a dependency (ccs depends)"},
	{"watch.unblocked", "unblocked"},
	{"watch.blocked_automerge", "auto-merge on while blocked"},
	{"watch.merged_early", "merged before its dependency"},
	{"watch.dependency_dropped", "a dependency on a PR closed unmerged dropped"},
	{"watch.waits_on_closed", "waits on a PR closed unmerged"},
	{"watch.merged", "merged"},
	{"watch.closed", "closed"},
	{"watch.claimed", "a PR claimed"},
	{"watch.claim_taken", "a PR or Slack thread claim taken from a running owner (ccs claim --take, or its orchestrator)"},
	{"watch.session_stalled", "a session stalled"},
	{"watch.session_done", "a session done"},
	{"watch.session_active", "a session active again"},
	{"watch.session_started", "a session started"},
	{"watch.session_ended", "a session ended"},
	{"watch.session_reaped", "an idle session with nothing open closed by ccs watch"},
	{"watch.session_nudged", "an idle session with open unblocked todos nudged by ccs watch"},
	{"watch.session_nudge_unconfirmed", "a todo nudge whose Codex queue outcome is unknown"},
	{"watch.session_nudge_failed", "a nudge about open todos couldn't be sent"},
	{"watch.session_reap_failed", "ccs watch tried to close an idle session and it stayed running (open todos turned up in its turn, say)"},
	{"watch.scorecard_sent", "an orchestrator sent its daily scorecard by ccs watch"},
	{"watch.scorecard_failed", "a daily scorecard couldn't be sent"},
	{"watch.child_turn", "a child's finished turn decided: told to its orchestrator or skipped"},
	{"watch.nudged", "a session nudged about its PR"},
	{"watch.nudge_failed", "a nudge failed"},

	// Background: ccs's own machinery, which nobody chooses; reported apart.
	{"bg.hook_permission", "ccs hook permission: a Claude Code permission prompt or question"},
	{"bg.hook_pre_tool", "ccs hook pre-tool: a Claude Code tool call"},
	{"bg.hook_stop", "ccs hook stop: a Claude Code turn ended"},
	{"bg.hook_stop_failure", "ccs hook stop-failure: a Claude Code turn ended on an API error"},
	{"bg.hook_session_start", "ccs hook session-start: a Claude Code session started"},
	{"bg.hook_config_change", "ccs hook config-change: Claude Code's settings changed"},
	{"bg.hook_agy_question", "ccs hook agy-question: an agy question"},
	{"bg.hook_agy_inbox", "ccs hook agy-inbox: agy told of its inbox"},
	{"bg.hook_codex_question", "ccs hook codex-question: a Codex question"},
	{"bg.serve", "ccs serve started (its launchd agent or ^T B's preview)"},
	{"bg.mcp", "ccs mcp started (one per Claude Code session)"},
	{"bg.pane_keeper", "ccs pane-keeper, the placeholder ^T P starts in tmux"},
	{"bg.list_notices", "ccs list-notices, the helper a list change starts"},
	{"bg.prs_session", "ccs prs for one session or a status line (--claude-session-id, --codex-session-id, --statusline)"},
}

var known = func() map[Feature]bool {
	m := make(map[Feature]bool, len(Registry))
	for _, i := range Registry {
		m[i.ID] = true
	}
	return m
}()

// Known reports whether f is in the registry.
func Known(f Feature) bool { return known[f] }

// Context is the part of an id before its dot.
func (f Feature) Context() string {
	c, _, _ := strings.Cut(string(f), ".")
	return c
}

// Dir holds the month files, beside settings.json.
var Dir = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "stats") }

// A month is one file of counts, YYYY-MM.counts.json: a JSON array of Count,
// one for each day, feature and via that saw any use, so a month stays in
// kilobytes however busy ccs is. Releases before it wrote YYYY-MM.jsonl, one
// Event a line; those are still read, never written.

// MaxFile is the size past which a month's counts file takes no new buckets:
// a use then adds to that feature and via's latest bucket instead, so no
// feature's counts are ever dropped. The registry bounds a month well under
// it (every id, three vias, 31 days); this is only a backstop.
const MaxFile = 4 << 20

// Keep is how many months of files are kept.
const Keep = 12

// Count is one bucket of a month's file: how often a feature was used on a
// day, by one via. Only these fields exist, and every one is a registry id,
// an enum, a number, a date or a checked version.
type Count struct {
	D     string  `json:"d"` // the day, local time, 2006-01-02
	F     Feature `json:"f"`
	C     string  `json:"c"`
	Via   Via     `json:"via,omitempty"`
	N     int     `json:"n"`
	First int64   `json:"first"`
	Last  int64   `json:"last"`
	V     string  `json:"v"` // the version at the last use
}

func (c Count) key() string { return c.D + "|" + string(c.F) + "|" + string(c.Via) }

// add folds o into c: counts summed, the earliest first, the latest last and
// its version.
func (c *Count) add(o Count) {
	c.N += o.N
	if o.First < c.First {
		c.First = o.First
	}
	if o.Last >= c.Last {
		c.Last, c.V = o.Last, o.V
	}
}

var (
	mu       sync.Mutex
	buf      = map[string]*Count{}
	started  bool
	pruned   bool
	now      = time.Now
	interval = 5 * time.Second
	lockWait = 2 * time.Second
)

var versionRe = regexp.MustCompile(`^(dev|\d+(\.\d+){0,3})$`)

// version is the running release, or "unknown" for anything that doesn't
// look like one, so not even a build string can carry text.
func version() string {
	v := strings.TrimPrefix(state.Version, "v")
	if versionRe.MatchString(v) {
		return v
	}
	return "unknown"
}

// NoBackground stops Record starting its background flush, for tests: one
// reads state.SettingsPath whenever it fires, while another test swaps it.
// Call it before anything is recorded.
func NoBackground() {
	mu.Lock()
	defer mu.Unlock()
	started = true
}

// Record notes one use of f. It never blocks on disk: the use is counted in
// memory and written by a background flush (or Flush). Unknown ids and vias
// are dropped.
func Record(f Feature, via Via) {
	if !known[f] || !vias[via] {
		return
	}
	if f.Context() != "tui" {
		via = ""
	}
	t := now()
	c := Count{D: t.Format("2006-01-02"), F: f, C: f.Context(), Via: via, N: 1, First: t.Unix(), Last: t.Unix(), V: version()}
	mu.Lock()
	defer mu.Unlock()
	merge(buf, c)
	if !started {
		started = true
		go func() {
			for range time.Tick(interval) {
				Flush()
			}
		}()
	}
}

func merge(m map[string]*Count, c Count) {
	if b := m[c.key()]; b != nil {
		b.add(c)
		return
	}
	m[c.key()] = &c
}

// Enabled reports whether stats are on: CCS_NO_STATS unset (or 0) and
// settings.json not saying "feature_stats": false.
func Enabled() bool {
	if v := os.Getenv("CCS_NO_STATS"); v != "" && v != "0" {
		return false
	}
	b, err := os.ReadFile(state.SettingsPath)
	if err != nil {
		return true
	}
	var s struct {
		On *bool `json:"feature_stats"`
	}
	if json.Unmarshal(b, &s) != nil || s.On == nil {
		return true
	}
	return *s.On
}

// Flush adds what's counted to this month's file, under a lock, since every
// ccs process (the list, each ccs mcp, hooks, the watcher, the CLI) writes
// there. Call it before the process execs or exits. Off, it drops the counts
// unwritten. If the lock or the write fails the counts stay for the next
// flush.
func Flush() {
	mu.Lock()
	pending := buf
	buf = map[string]*Count{}
	doPrune := !pruned
	pruned = true
	mu.Unlock()
	if len(pending) == 0 || !Enabled() {
		return
	}
	if !write(pending, doPrune) {
		mu.Lock()
		for _, c := range pending {
			merge(buf, *c)
		}
		mu.Unlock()
	}
}

// write merges pending into its months' files, reporting whether it did.
func write(pending map[string]*Count, doPrune bool) bool {
	dir := Dir()
	if os.MkdirAll(dir, 0o700) != nil {
		return false
	}
	unlock, ok := lock(dir)
	if !ok {
		return false
	}
	defer unlock()
	byMonth := map[string][]Count{}
	for _, c := range pending {
		byMonth[c.D[:7]] = append(byMonth[c.D[:7]], *c)
	}
	done := true
	for month, counts := range byMonth {
		if writeMonth(filepath.Join(dir, month+countsExt), counts) != nil {
			done = false
		}
	}
	if doPrune { // after the write, so a new month counts among the Keep
		pruneOld(dir)
	}
	return done
}

// lock takes stats/.lock, waiting at most lockWait.
func lock(dir string) (func(), bool) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false
	}
	deadline := time.Now().Add(lockWait)
	for syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if time.Now().After(deadline) {
			f.Close()
			return nil, false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
}

// writeMonth adds counts to path's buckets and writes it back atomically.
// Held under the lock.
func writeMonth(path string, counts []Count) error {
	existing, size := readCounts(path)
	m := make(map[string]*Count, len(existing)+len(counts))
	latest := map[string]*Count{} // feature|via -> its latest bucket, for the cap
	for i := range existing {
		c := &existing[i]
		if b := m[c.key()]; b != nil {
			b.add(*c)
			continue
		}
		m[c.key()] = c
		if l := latest[string(c.F)+"|"+string(c.Via)]; l == nil || c.D > l.D {
			latest[string(c.F)+"|"+string(c.Via)] = c
		}
	}
	full := size >= MaxFile
	for _, c := range counts {
		if b := m[c.key()]; b != nil {
			b.add(c)
			continue
		}
		if l := latest[string(c.F)+"|"+string(c.Via)]; full && l != nil {
			l.add(c)
			continue
		}
		cc := c
		m[c.key()] = &cc
		latest[string(c.F)+"|"+string(c.Via)] = &cc
	}
	out := make([]Count, 0, len(m))
	for _, c := range m {
		out = append(out, *c)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].key() < out[b].key() })
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return state.ReplaceRecord(path, append(data, '\n'), &[]Count{})
}

// readCounts reads a counts file, keeping only registered features, known
// vias and checked versions, and its size.
func readCounts(path string) ([]Count, int64) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0
	}
	var raw []Count
	if json.Unmarshal(b, &raw) != nil {
		return nil, int64(len(b))
	}
	out := raw[:0]
	for _, c := range raw {
		if !known[c.F] || !vias[c.Via] || c.N <= 0 || len(c.D) != 10 {
			continue
		}
		c.C = c.F.Context()
		if !versionRe.MatchString(c.V) {
			c.V = "unknown"
		}
		out = append(out, c)
	}
	return out, int64(len(b))
}

const (
	countsExt = ".counts.json"
	linesExt  = ".jsonl"
)

var monthFile = regexp.MustCompile(`^\d{4}-\d{2}(\.counts\.json|\.jsonl)$`)

// months lists the month files in dir, oldest first (a month's old line
// file before its counts file).
func months(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		if monthFile.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// pruneOld removes the files of months beyond the newest Keep.
func pruneOld(dir string) {
	names := months(dir)
	var ms []string
	for _, n := range names {
		if len(ms) == 0 || ms[len(ms)-1] != n[:7] {
			ms = append(ms, n[:7])
		}
	}
	if len(ms) <= Keep {
		return
	}
	drop := map[string]bool{}
	for _, m := range ms[:len(ms)-Keep] {
		drop[m] = true
	}
	for _, n := range names {
		if drop[n[:7]] {
			os.Remove(filepath.Join(dir, n))
		}
	}
}

// SetEnabled writes "feature_stats" into settings.json, keeping every other
// key as it is.
func SetEnabled(on bool) error {
	return state.SetPreference("feature_stats", on)
}
