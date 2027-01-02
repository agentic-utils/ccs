// Package tui is ccs's terminal UI, the bubbletea model with its list,
// preview, message box, popups, and its command line
// (Main), which dispatches the subcommands to the other internal packages.
package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/profiling"
	"github.com/agentic-utils/ccs/internal/selfupdate"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"
)

// startProfile records a CPU profile to path (CCS_CPUPROFILE, or ^T Q),
// for chasing slowness: go tool pprof -top it. Returns the stop. Refused
// while ccs profile is recording one of this process.
func startProfile(path string) (func(), error) { return profiling.StartManual(path) }

// serveProfiles lets ccs profile (and profile_ccs) profile this process, as
// role. Not being able to only means it takes none.
func serveProfiles(role string) func() {
	stop, err := profiling.Serve(role)
	if err != nil {
		state.LogActivity("profile: ccs %s takes no profiles: %v", role, err)
	}
	return stop
}

const serveHelp = `       ccs serve --host <h> --team <t> --aud <tag> --email <e> [--allow-write]
                            the sessions as a web page, behind Cloudflare Access (docs/remote.md);
                            ccs serve --preview [--allow-write] for the same pages on this Mac only;
                            ccs serve install [its flags] | uninstall | start | stop | status | qr
                            runs it as a launchd agent
`

const hookHelp = `       ccs hook install [--print] | uninstall   ccs's Claude Code hooks: PermissionRequest (while
                            ccs serve --allow-write runs, prompts wait there to be answered),
                            Stop (an orchestrator is told each time a session under it ends a turn;
                            ccs hook child-notices on|off turns that off for one), StopFailure (the
                            same when a turn ends on an API error), SessionStart
                            (a new session's parent is recorded as it starts, however it was started)
                            and PreToolUse (a session posting to a Slack thread, or reviewing or
                            merging a PR, another running session claims is warned; never blocked)
                            and ConfigChange (lets ccs hook install confirm each running session
                            reloaded its settings; no restart is needed)
       ccs hook install --agy [--print] | uninstall --agy   agy's hooks, in ~/.gemini/config/hooks.json:
                            while ccs runs, agy's questions wait in ccs to be answered there (agy's
                            tab shows them once ^X O sends them back, or ccs isn't running), and
                            agy is told when messages wait in its read_messages inbox (before its
                            next model call, or as its turn ends)
       ccs hook install --codex [--print] | uninstall --codex   the same for Codex's questions, in
                            ~/.codex/hooks.json (approve the new hook in codex's /hooks once)
       ccs hook status     which of those are installed, missing or out of date, agy's
                            included (exit 1 when any is missing or out of date)
`

const mcpHelp = `       ccs mcp [flags]      MCP server for Claude Code, Codex and agy (search earlier sessions,
                            message other sessions); add with ccs mcp install
                            server flags: --all, --max-age=N (days), --max-size=N (MB), --exclude=a,b
       ccs mcp install --claude|--codex|--agy [--print]
                            add the ccs MCP server through the agent's own mcp add;
                            one already named ccs is left as it is
`

func helpText(command string) string {
	var section string
	switch command {
	case "serve":
		section = serveHelp
	case "hook":
		section = hookHelp
	case "mcp":
		section = mcpHelp
	}
	if section != "" {
		return "Usage: " + strings.TrimLeft(section, " ")
	}

	return fmt.Sprintf(`ccs v%s - Coding CLI Sessions

Search and resume Claude Code conversations, with Codex and agy sessions beside them.

Usage: ccs [filter] [-- claude-flags...]
       ccs prune [flags]    Shrink large conversations (see ccs prune --help)
       ccs bin [restore <id> | empty]
                            Conversations deleted with Ctrl+X D (kept 30 days) and originals
                            of shrunk ones (3 days): list, bring one back, or empty it
       ccs orchestrator [--yes] [--no-mcp] [--account <slot>] [--adopt <session> | --release]
                            Open the session that runs your other sessions: its tab, resumed
                            if it isn't running, set up (with the ccs MCP server) if there is none;
                            ccs coordinator, its old name, still works
       ccs launch --name <name> (--brief <file> | --resume <id> [--force]) [--codex | --agy | --cloud]
                            [--account <slot>] [--cwd <dir>] [--no-preamble] [--no-handback]
                            Start a named claude (or codex / agy) session in a new iTerm tab or tmux window;
                            --cloud starts a Claude Code cloud session on claude.ai for --cwd's GitHub repo instead,
                            in auto mode, which hands back to this session (it needs /remote-control on here;
                            --no-handback launches without);
                            a new session's brief starts with launch-preamble.md beside ccs's settings, if you keep one;
                            the session that ran it becomes its parent, and the list draws it under that one;
                            a tree of more than 3 levels, counting its orchestrator, gets a warning, and more than
                            6 running direct sessions a hint; it starts either way (ccs adopt says the same)
       ccs adopt <name or id> [--to <parent> | --to none]
                            Move that session under the calling session (or --to's) in the list;
                            a session id (or its first 8 characters or more) works for either,
                            for a name with spaces or one that several sessions share;
                            --to none detaches it
       ccs reorg [--dry-run] [--yes] | --undo
                            Move sessions into topics so no orchestrator looks after more than 3:
                            one Sonnet call plans it, you see the plan and answer y/N (--yes for scripts);
                            then it launches the orchestrators it needs and tells live sessions;
                            --undo puts back the records the last one wrote, after asking
       ccs close [--force | --handover] [--todos move|leave] [--timeout 2m] <name>
                            Close the named session and its tab. A Claude Code session first gets a
                            turn (2m at most) to review its todos and hand open items to its parent or
                            a sibling; then its PR and Slack claims and children move to its parent,
                            which is told. Open todos keep it running until --todos says move (to the
                            parent's todos) or leave. Codex and agy get no turn. --force stops it at
                            once, with no turn and no handover; --handover refuses without a running parent
       ccs restart [--force] [--account <slot>] [--timeout 2m] <name>
                            Stop the named session and resume the same conversation in a new tab, with
                            the same name, folder and flags; refused mid-turn unless --force. A session
                            restarting itself restarts once its turn ends. It resumes on the login claude
                            itself uses; --account resumes it on that cswap slot instead
       ccs switch <name> --to claude|codex|agy [--id <session id>] [--force] [--timeout 2m]
                            Carry a session on in another agent: close it (a running Claude Code session
                            first writes a handover note), then start the new agent with the same name and
                            folder, briefed with its first prompt, the note, its PRs, git state and last
                            messages; it takes the old one's parent, children and PR claims. The new agent
                            gets only the brief, not the old session's memory
       ccs sessions [--json] [--all] [--triage [--stall-after 15m]]
                            The sessions running now and what each is doing: busy, idle or waiting on you
                            and since when, its question, last API error, PRs, background tasks and subagents
                            --triage: each in one bucket (waiting_on_user, working, waiting_on_external,
                            done, stalled, idle) with why, its open PRs and next wake-up
       ccs usage [--period week|window|today] [--trees] [--session NAME] [--json]
                            Agent usage, including recorded Codex limits and Claude estimates,
                            whether they last, and which sessions used the most (an estimate)
       ccs wait-until <time> [why]
                            Mark the session running it as waiting on purpose until a time (90m, 2h, 3d,
                            2026-12-10, "2026-12-10 14:00", 14:00): triage calls it waiting_on_external and
                            ccs watch reports it neither done nor stalled until then (--clear ends it)
       ccs link install     Make ccs://session/<name> links switch to that session's tab (macOS);
                            also: ccs link status, ccs link uninstall
       ccs watch [flags]    Report changes to your open PRs as JSON lines, and tell the sessions
                            that claimed them what's failing, and send each running orchestrator
                            its scorecard once a day from 09:00 (see ccs watch --help);
                            ccs watch install [its flags] | uninstall | start | stop | status
                            runs it as a launchd agent that starts at login, so events
                            land with no session open
       ccs claim <PR URL>   Record that the session running it owns the PR (--release drops it,
                            --take takes it from a running owner);
                            ccs watch does it for the session that opened a PR
                            (a Claude Code, Codex or agy session). A Slack thread too:
                            ccs claim slack:<channel id>/<thread ts>, or its Slack link
       ccs claims [<PR or thread>]   What running sessions claim, threads then PRs, with their
                            owners (--json, --threads); with one, who owns it
       ccs prs [flags]      Your open PRs with their owning sessions (--json, --statusline, --offline, --owner, --author,
                            --claude-session-id / --codex-session-id / --agy-session-id <id>);
                            --merged lists what merged and which session merged it
                            (short rows in a terminal; piped, the full titles and addresses)
       ccs decisions [words and filters]   What was decided in your sessions, by you or an
                            agent, and why (--full, --json, --markdown for an ADR, --all)
       ccs depends <PR> --after <PR>   Record that a PR must not merge before another has; ccs watch
                            and ccs prs then show it blocked and say if it merges early
                            (ccs depends lists them, --drop forgets one); --after also takes
                            <PR>@<branch> or owner/repo@<sha>[:<branch>]: wait until that
                            merge commit or commit is on the branch
       ccs orchestrator-report [--since 24h] [--orchestrator <name>] [--json] [--no-save]
                            Each orchestrator's scorecard against the previous saved day: response
                            time, stalled and done minutes, your nudges and corrections, hands-on
                            work, merges, span
       ccs tree-stats [--days 30] [--json]   Running children per running parent from ccs
                            watch's snapshots: median, p90 and most, the suggested span and depth limit
`+serveHelp+hookHelp+mcpHelp+`       ccs stats [--all] [--json]
                            How often you use each ccs feature, and how many you never
                            have (--all lists them);
                            recorded on this machine only (--off / --on, or CCS_NO_STATS=1)
       ccs profile [--pid N | --role tui|watch|mcp|serve] [--kind cpu|heap|trace] [--seconds 30] [--no-wait]
       ccs profile --list [--json]
                            Profile a running ccs (the TUI by default) without touching it, for an agent
                            chasing CPU or power use: a CPU profile or trace stops by itself (at most 300s),
                            heap is a snapshot; prints the file, beside the update log (newest 20 kept).
                            One at a time; only your own processes can ask

Arguments:
  filter           Initial search query (optional)
  -- claude-flags  Flags to pass to 'claude --resume' (after --)

Environment:
  CCS_CLAUDE_ARGS  Flags passed to every claude ccs starts, before any -- claude-flags
                   (whitespace-separated, no quoting)

Flags:
  -h, --help       Show this help message
  -v, --version    Show version
  --max-age=N      Only search last N days (default: 60, 0 = no limit)
  --max-size=N     Max file size in MB (default: 1024, 0 = no limit)
  --all            Include everything: --max-age=0 --max-size=0, and headless
                   runs (claude -p with a single prompt, codex exec), hidden
                   otherwise
  --exclude=a,b    Exclude dirs containing these strings (default: observer-sessions)
  --dump [query]   Debug: print all search items (with optional highlighting)

Examples:
  ccs                                Search last 60 days, files <1GB (default)
  ccs --max-age=7                    Search last 7 days only
  ccs --all                          Search everything (all time, all files)
  ccs buyer                          Search with initial query "buyer"
  ccs -- --plan                      Resume with plan mode
  ccs buyer -- --plan                Search "buyer", resume with plan mode

  ccs shrink table                   Both words, in any order
  ccs '"shrink table"'               Exactly that
  ccs '^build-(api|web)$'            A pattern (Go regexp), (?-i) for exact case
  ccs 'is:busy ^build-'              Busy sessions matching the pattern

  Every word has to be in one message or in the session's name; a word is found
  from its start. It is a pattern only with a pattern symbol (.* | [a-z] \b, ^ at
  the start, $ at the end), so main.go and foo() are looked for as they are.

Search filters (mixed with the words; -is:closed and the like negate):
  is:waiting|asked|stuck|busy|done|idle|live|closed|pinned|unread
                   The session's state, as its title's colour shows it
  is:headless      Headless runs, hidden otherwise
  pr:any|ready|failing|open|merged
                   Its PRs, as the PRS column counts them (failing: needs you)
  in:<folder>      Its folder (worktrees as their repo), by word start
  age:<1d, age:>7d Since its last message (h, d, w)
  kind:claude|codex|agy|subagent
  Filters alone list every match with no hits; an unknown x:y is looked for as text.
  Type to replace the title with your search. Clear it to restore the title.
  Typing is: (or pr:, kind:) lists its values at the right of the search

Key bindings:
  Single keys act now and leave nothing behind; a chord changes something
  that stays (a mark, a setting, a file, whether it runs): Ctrl+X then a key
  for the selected session, Ctrl+T then a letter for views and tools. The
  ones Ctrl+Z can take back happen at once. Others usually ask first.
  On a PR row Ctrl+X M can merge immediately or enable auto-merge.
  Ctrl+X Ctrl+C, Ctrl+B and Ctrl+X S act immediately on a busy session,
  as in Claude Code. Ctrl+X R restarts the same conversation without
  asking. The second key may be held with Ctrl
  (Ctrl+X Ctrl+S), except C: Ctrl+X Ctrl+C interrupts, Ctrl+X C is the
  closed fold. After either prefix ccs lists what each key does.

 Moving around
  ↑/↓, Ctrl+P/N   Move through the list
  PgUp/PgDn       Scroll the conversation (the mouse wheel too)
  Shift+↑/↓       The conversation's oldest / newest message; scrolled back,
                  a Jump to bottom bar shows (a click on it goes down too)
                  and the message you asked pins at the top
  Ctrl+] / Ctrl+\  Jump to the next / previous search hit
  Esc             On a nested session, select the one it's nested under
                  (each press one level up; with an orchestrator set up, every
                  session is under it); at the top, clear the search,
                  staying on the session it found; with none typed, go
                  back to the top

 This session
  Enter           Resume it with its agent, in a new tab in tmux or iTerm; on one
                  already running, type in its message box, and Enter again on
                  the empty box goes to its tab. From a search, the search is
                  cleared, the session kept selected. A held question keeps
                  the search. A permission menu clears it
  Ctrl+V          Paste a screenshot from the clipboard into a message to it
  !cmd            In its message box: type !cmd into its tab (tmux or
                  iTerm), so Claude Code, Codex or agy runs it in its own
                  shell mode and the output lands there, busy or idle,
                  never refused; on a menu it waits until that clears.
                  When it can't be typed (in an app or the background, no
                  terminal), it runs here in ccs instead, in its folder
                  (your shell, 2 minutes at most), and the note says why;
                  the output shows above the box, Esc stops or closes it,
                  PgUp/PgDn scroll it; once it ends, Ctrl+S sends the
                  result to the session: o with the output, e the exit
                  code only
  /cmd            In its message box: type the slash command into its tab
                  (tmux or iTerm) so Claude Code runs it; only while idle
  !!x //x         Send "!x" or "/x" as an ordinary message
  Ctrl+X Ctrl+C   On a busy session: interrupt its turn now, as Claude
                  Code's own Ctrl+C (Ctrl held for both keys; ccs presses
                  Esc in its tab; your draft stays). No Esc ever
                  interrupts: Esc leaves the message box and Ctrl+X Esc
                  only cancels the chord, busy or not, so backing out never
                  stops a turn. Ctrl+X C without Ctrl is the closed fold
  Ctrl+B          In a busy session's message box, while it runs a command:
                  move it to the background, as Claude Code's own Ctrl+B.
                  Otherwise back a character. The Working… line names
                  either key while it works; only in a Claude Code session
                  in iTerm or tmux
  Ctrl+F          Fork it (Claude and Codex only): a new session with the same history, in a new tab
  Ctrl+O          Session and worker PRs, todos, other lists, decisions,
                  links and artifacts. Tab and Shift+Tab switch tabs.
                  Left/right also switch tabs outside PRs unless
                  moving the cursor in a link filter.
                  Todos shows queued work. In progress shows work
                  underway. Blocked shows what each task needs.
                  Done and Cancelled show recent history.
                  Type to filter a list. Up/down scroll. Highlight an
                  item to read its notes. Message its session to edit it.
                  Opens on the tab last used. On PRs, / filters,
                  Enter or → enters the pane, ← returns, f cycles
                  conversation, description, diff and actions, d toggles description, and o opens GitHub.
                  On a PR row, Ctrl+X then M merges
                  (a merge commit when ready, auto-merge while checks run, and
                  when branch protection holds it, asks y/n in red to merge
                  as admin), D turns it to a draft or back to ready, C
                  closes or reopens it (Ctrl+Z takes C and D back), O opens it, S goes to
                  the session that owns it; a session that claims it is told.
                  Space (with the filter empty; Ctrl+X Space any time) marks a
                  ready PR and Ctrl+X A every ready one shown; Ctrl+X M then
                  lists the marked ones and merges them after one y

 Ctrl+X then a key: this session
  Ctrl+X C        Show the closed sessions under the selected session (its parent's
                  when it has none), or hide them again; a click on the line too
  Ctrl+X P        Pin it (again to unpin): ahead of the others under its parent, or, with no
                  orchestrator set up, in a pinned section at the top of the list
  Alt+Up/Down     Move it among the pinned sessions
  Ctrl+X E        Edit its name (Claude only), as /rename does (while it runs: typed into its tab, once idle)
  Ctrl+X F        Show or hide session details and agent usage (clicking the line does too)
  Ctrl+X X        Shrink its file (Claude only), keeping the dialogue but not the
                  rewind history; Ctrl+Z puts the original back, and ccs bin
                  does for 3 days
  Ctrl+X O        Go to its tab (iTerm tab or tmux pane), or resume it in one;
                  works while its question has the keys (Enter answers there)
  Ctrl+X B        Go back through sessions you messaged from the box.
  Ctrl+X K        Close it and its tab. Claude can take up to 2m to hand over.
                  Codex and agy get no final turn. Mid-task, y closes and f skips
                  handover. Ctrl+Z resumes the session.
  Ctrl+X S        Send its queued message now, as Claude Code's Ctrl+X Ctrl+S
                  in its tab (while it writes a reply, not during a tool call;
                  only in a busy Claude Code session in iTerm or tmux)
  Ctrl+X R        Restart it: stop it, then resume the same conversation in a
                  new tab with the same name, folder and flags; at once, mid-turn too
  Ctrl+X W        Hand it over: it sends its parent its leftovers, then it's
                  closed and its PRs and child sessions move to the parent; Ctrl+Z
                  resumes it (what it handed over stays with the parent)
  Ctrl+X A        Carry it on in another agent: pick Claude, Codex or Gemini
                  (agy) with ←/→, then y; the new session gets its name, folder,
                  children and PRs, briefed with a handover (see ccs switch)
  Ctrl+X D        Delete it (Claude only): its transcript and subagents go to a bin
                  for 30 days (ccs bin), and Ctrl+Z brings it back; not while
                  it's running
  Ctrl+X N        Start a new session in an iTerm tab or tmux window, in this one's folder:
                  pick Claude, Codex or Gemini (agy) with ←/→ or Tab (the ones on PATH; the last choice
                  is remembered), Enter, then its name and brief

 Ctrl+T then a letter: view and tools
  Ctrl+T O        Open the orchestrator, setting one up if there is none
  Ctrl+T J        Put the tabs of live sessions in list order: tmux windows in each
                  tmux session, iTerm tabs in each window (needs iTerm's Python
                  API on); other tabs stay put
  Ctrl+T M        Move sessions into topics (ccs reorg): see Sonnet's plan, enter applies it
  Ctrl+T C        Settings: ←/→ change, Space lists choices, / filters, Esc closes
  Ctrl+X Y        Copy the selected session's last reply to the clipboard
  Ctrl+T D        Decisions: what was chosen in every session, by you or by
                  an agent, with why it came up, the options and the reason.
                  Your answers to sessions' questions are saved by themselves.
                  Type to search every word they say; in:, age:, kind:,
                  by:you, by:agents and session: narrow it. Tab goes round
                  everyone's, yours and agents'; Enter goes to the session,
                  Ctrl+X O opens its link; Ctrl+X B sends it back: type what
                  you'd rather have, and Enter tells the session that decided
                  (or the nearest running one above it). Go-aheads ("Merge now") are listed
                  only for a search with a word in it, or is:goahead
  Ctrl+T H        What happened while you were away: what needs you now, what
                  got stuck and what got done, an entry a piece of work, and a
                  newer ccs. ↑↓ choose a row, Enter goes to it. It opens by
                  itself at the first key, click or look at ccs after an hour
                  or more without any, if there is something to tell; Esc
                  closes it, a shows everything in full, s stops (or allows)
                  it opening by itself
  Ctrl+T N        The newest ccs now: look for a newer release and install
                  it, or restart into one installed already
  Ctrl+T Q        Record a CPU profile, for when ccs feels slow; again to stop
                  (or set CCS_CPUPROFILE=path; ccs profile records one without you)
  Ctrl+T E        Usage: last recorded Codex limits until reset, plus Claude
                  forecasts showing whether the weekly and
                  5-hour limits last until they reset, and what used the
                  most, by orchestrator or (s) each session by itself, this
                  week, this 5-hour window or today (Tab), with why and what
                  would make it cheaper; Enter goes to the session
  Ctrl+T F        Commands: every action that works now, filtered as you
                  type (the search's word rule); enter runs it on the
                  selection as its key would, y/n included; esc or Ctrl+T F
                  closes it. From the session list, PR actions open Ctrl+O.
                  On a PR row they act on that PR and can merge immediately.
                  Recently run ones come first
  Ctrl+T U        Switch Claude account (needs cswap)
  Ctrl+T Z        The bin: the conversations you deleted and the originals of
                  shrunk ones, while they are kept. Type to filter, Enter
                  brings one back

 ccs
  Ctrl+R          Refresh sessions, PRs and allowance now; check for an update
  Ctrl+Y          Needs you: one list of everything waiting on you, across
                  sessions: questions and permission prompts (longest waiting
                  first), then sessions that asked you something, then PRs
                  ready to merge, then PRs in trouble that no session has.
                  Laid out as the PR screen: the list on the left, the selected
                  one on the right as you move: a session's conversation with
                  its question or message box under it, or a PR's whole pane
                  (Tab cycles conversation, description, diff and actions.
                  Shift+Tab goes back. From conversation press Tab twice
                  for the diff. Use a to approve,
                  x to request changes, c to comment, i to tell its
                  session, Ctrl+X M, D, C, O and S).
                  ↑↓ (j/k, Ctrl+P/Ctrl+N) go through them all; Enter or →
                  goes into the right side to answer or write, Esc or ←
                  back to the list. / filters. s toggles oldest PRs first
                  within groups. What you deal with leaves
                  the list and the next is selected. Esc goes back to where
                  you were; Ctrl+Y again closes it, staying on that session
  Ctrl+X P        On a PR in Ctrl+Y or Ctrl+G, put it aside or bring it back. Ctrl+Z undoes it.
  Ctrl+G          The PR screen: every open PR of yours on the left, grouped
                  ready, needs you, waiting and draft (from ccs watch, else
                  ccs prs's shared lookup, at most 10 minutes old; with ccs watch
                  --owner, your PRs elsewhere too, their checks not looked
                  up), the
                  selected one on the right as you move, no Enter needed:
                  details over activity, newest first. Row approvals
                  count people. Details show the commit each approved
                  and list bots separately. Press d for the
                  description and again to return. Click +N more there
                  for all failing checks. Its keys
                  are its own: ↑↓ (j/k) move, g/G first/last, / filters, s
                  puts the longest open first, r asks for the list again, f or Tab cycles
                  conversation, description, diff and actions (Shift+Tab back), n/p next/previous file and ]/[
                  next/previous hunk, }/{ next/previous unresolved review
                  thread, ^D/^U half a page, all from the
                  list, where Space marks a PR to merge with others (Ctrl+X A
                  every ready one); Enter or → gives the right pane the keys (↑↓
                  scroll, Space/b a page, ^P/^N the previous/next PR, r reads it
                  from GitHub again), Esc gives them back, then closes.
                  a approves it, x requests changes, c comments (on the
                  line under the diff's cursor while the diff has the keys,
                  else on the PR), as you on GitHub: a box opens, Enter sends
                  it (an approval needs no text, and asks y/n first), Esc
                  drops it.
                  i tells the PR's session what's wrong with it: a box
                  opens with the failing checks, review threads and
                  conflicts filled in, and Enter sends it. If that session
                  has closed it asks to reopen it. If no session has the PR it
                  goes to the orchestrator to hand out, or with none it asks
                  to start a session for it.
                  GitHub is asked once the selection rests, and not at all
                  when the PR is unchanged. Ctrl+O shows session PRs, o opens the PR. Ctrl+X then M,
                  D, C, O or S acts on it as in Ctrl+O (S goes to the
                  session that owns it); Ctrl+G closes the screen, ? lists
                  its keys
  ↑↓ Enter 1-9    A prompt ccs holds, in the bottom pane: a question's menu, or a
                  permission prompt's rows as in its tab (Yes, Yes and don't ask
                  again, No and tell Claude what to do); Enter or a row's digit
                  sends it at once, A yes, D no, Esc back to the list. A
                  question's Other… row is a text field: with ❯ on it, type
                  your own answer; n notes the highlighted option (and, in a
                  single-select question, chooses it). A preview taller than
                  its box scrolls with PgUp/PgDn (the wheel over it too).
                  PgUp/PgDn, or the wheel over it, also read a long
                  question, command or review, with a scrollbar.
                  Esc returns from reading to the choices without answering.
                  Any other key does nothing: to search, Esc, then type
  Tab             Select the next session that needs you, most urgent first: a held
                  question, menu or prompt; then one that asked you something;
                  then one that is stuck (an error, or one endless command);
                  then one done that you haven't read; then one with a PR
                  ready to merge; with none of those, one with any other open
                  PR. It goes past one you leave unanswered, starts again
                  after the last, and a new question is always next; with
                  none, "nothing needs you"
  Shift+Tab       Back to the one before
  Alt+Left/Right  Back and forward through the sessions you selected (on an
                  empty search or message box; after text they move by word,
                  but a half-written message on the way is passed)
  Ctrl+Z          Undo the last delete, shrink, close, PR close, pin or pin move, for 10 minutes (the title
                  row names it); again for the change before that
  Ctrl+L          What changed in each ccs release
  ?               Show the shortcuts that apply right now (on an empty search or
                  message box; after text it types a ?)
  Ctrl+C          Quit

  ccs's own actions are Ctrl+X or Ctrl+T chords,
  but for a few single keys, so the search and message boxes edit like Claude
  Code's prompt: Ctrl+A/E start and end, Ctrl+K/U delete to the end or start,
  Ctrl+W the word before, Alt+B/F move by word. Alt+Y puts back what they
  deleted (Ctrl+Y there, but Needs you here).

  Click a row to select it, click a link in the preview to open it. Drag
  over the preview to select its text: letting go copies it.

`, state.Version)
}

// Main runs ccs with the command line in os.Args, as release v.
func Main(v string) {
	state.Version = v
	args := os.Args[1:]
	state.InstallCrashLog(args) // first: a panic anywhere after this, in any goroutine, lands in crash.log
	recordCLI(args)
	tellDamagedOn(args, os.Stderr)
	if os.Getenv(updatedEnv) != "" { // an update's restart: this pid's children are the old ccs's
		reapInherited()
	}

	if len(args) > 0 && args[0] == "stats" {
		os.Exit(stats.Run(args[1:], os.Stdout, os.Stderr))
	}

	if len(args) > 0 && args[0] == "prune" {
		transcript.RunPrune(args[1:], sessions.CheckTranscriptClosed)
		return
	}
	if len(args) > 0 && args[0] == "bin" {
		os.Exit(transcript.RunBin(args[1:], os.Stdin, os.Stdout, os.Stderr, time.Now(), sessions.CheckTranscriptClosed))
	}
	if len(args) > 0 && args[0] == "launch" {
		os.Exit(sessions.RunLaunch(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && isOrchestratorCmd(args[0]) {
		os.Exit(runOrchestrator(args[1:], os.Stdin, os.Stdout, os.Stderr, stdinIsTerminal()))
	}
	if len(args) > 0 && args[0] == "reorg" {
		os.Exit(runReorgCLI(args[1:], os.Stdin, os.Stdout, os.Stderr, stdinIsTerminal()))
	}
	if len(args) > 0 && args[0] == "adopt" {
		os.Exit(sessions.RunAdopt(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "close" {
		os.Exit(sessions.RunClose(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "restart" {
		os.Exit(sessions.RunRestart(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "pane-keeper" { // the placeholder ^T P starts in tmux; not in --help
		os.Exit(sessions.RunPaneKeeper(args[1:]))
	}
	if len(args) > 0 && args[0] == "list-notices" { // the helper a list change starts; not in --help
		code := mcp.RunListNotices()
		stats.Flush()
		os.Exit(code)
	}
	if len(args) > 0 && args[0] == "switch" {
		os.Exit(sessions.RunSwitch(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "link" {
		os.Exit(sessions.RunLink(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "profile" {
		os.Exit(profiling.Run(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 1 && args[0] == "watch" && mcp.IsWatchServiceCommand(args[1]) {
		os.Exit(mcp.RunWatchService(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "watch" {
		github.SessionTick = func(o github.SessionTickOpts) error {
			err := mcp.WatchSessions(o)
			keepUsage(o.Stopping)
			keepDecisions(o.Stopping) // last: the first run reads the whole history, about 10 seconds
			return err
		}
		github.SessionTickDrain = mcp.DrainReaps
		serveProfiles(profiling.RoleWatch) // os.Exit skips a stop; the next ccs sweeps its socket
		os.Exit(github.RunWatch(args[1:]))
	}
	if len(args) > 0 && args[0] == "claim" {
		os.Exit(github.RunClaim(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "claims" {
		os.Exit(github.RunClaims(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "review" {
		fmt.Fprintln(os.Stderr, "ccs review is gone:", github.ReviewMoved)
		os.Exit(2)
	}
	if len(args) > 0 && args[0] == "prs" {
		os.Exit(github.RunPRs(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "orchestrator-report" {
		os.Exit(mcp.RunReport(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "usage" {
		os.Exit(mcp.RunUsage(args[1:], refreshAllowance, os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "tree-stats" {
		os.Exit(mcp.RunTreeStats(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "decisions" {
		os.Exit(mcp.RunDecisions(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "depends" {
		os.Exit(github.RunDepends(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "wait-until" {
		os.Exit(mcp.RunWaitUntil(args[1:], os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "sessions" {
		// Its --all is its own (sessions not running too), over the list's
		// usual window: the list's flags aren't its flags.
		load := func() ([]transcript.Conversation, error) {
			return transcript.GetConversations(time.Now().AddDate(0, 0, -60), 1024*1024*1024, []string{"observer-sessions"})
		}
		mcp.UseLiveLoads()
		os.Exit(mcp.RunSessions(args[1:], os.Stdout, os.Stderr, load))
	}

	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			fmt.Print(helpText(args[0]))
			return
		}
		if arg == "-v" || arg == "--version" {
			fmt.Printf("ccs v%s\n", state.Version)
			return
		}
	}

	// Parse flags
	maxAgeDays := 60         // Default to 60 days
	maxSizeMB := int64(1024) // Default to 1GB
	excludeDirs := []string{"observer-sessions"}
	for _, arg := range args {
		if arg == "--all" {
			maxAgeDays = 0
			maxSizeMB = 0
			showHeadless = true
		} else if strings.HasPrefix(arg, "--max-age=") {
			val := strings.TrimPrefix(arg, "--max-age=")
			fmt.Sscanf(val, "%d", &maxAgeDays)
		} else if strings.HasPrefix(arg, "--max-size=") {
			val := strings.TrimPrefix(arg, "--max-size=")
			fmt.Sscanf(val, "%d", &maxSizeMB)
		} else if strings.HasPrefix(arg, "--exclude=") {
			val := strings.TrimPrefix(arg, "--exclude=")
			excludeDirs = strings.Split(val, ",")
		}
	}

	// Convert to bytes (0 means no limit)
	maxSize := maxSizeMB * 1024 * 1024

	// Calculate cutoff time (0 means no limit)
	var cutoff time.Time
	if maxAgeDays > 0 {
		cutoff = time.Now().AddDate(0, 0, -maxAgeDays)
	}

	if len(args) > 0 && args[0] == "hook" {
		os.Exit(mcp.RunHook(args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(args) > 0 && args[0] == "serve" {
		load := func() ([]transcript.Conversation, error) {
			// long-running and keeps its cache: it never holds a scan slot for good
			defer transcript.ReleaseScanSlot()
			return transcript.GetConversations(time.Now().AddDate(0, 0, -60), 1024*1024*1024, []string{"observer-sessions"})
		}
		serveProfiles(profiling.RoleServe)
		mcp.ServeMain(args[1:], load)
	}

	if len(args) > 1 && args[0] == "mcp" && args[1] == "install" {
		code := mcp.RunInstall(args[2:], os.Stdout, os.Stderr)
		stats.Flush()
		os.Exit(code)
	}
	if len(args) > 0 && args[0] == "mcp" {
		if err := checkMCPServerArgs(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		stop := serveProfiles(profiling.RoleMCP)
		mcp.Main(cutoff, maxSize, excludeDirs)
		stop()
		return
	}

	// Debug mode - dump search lines
	for i, arg := range args {
		if arg == "--dump" {
			filter := ""
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				filter = args[i+1]
			}
			conversations, _ := transcript.GetConversations(cutoff, maxSize, excludeDirs)
			items := buildItems(conversations)
			for _, item := range items {
				line := strings.ReplaceAll(transcript.SearchTextOf(item.conv), transcript.SearchSep, " ")
				if filter != "" {
					line = highlight(line, filter)
				}
				fmt.Println(line)
			}
			return
		}
	}

	// Parse args: positional arg is filter, args after -- go to claude
	var claudeFlags []string
	var filterQuery string
	for i, arg := range args {
		if arg == "--" {
			claudeFlags = args[i+1:]
			break
		}
		// Skip our flags when looking for filter query
		if arg == "--all" || strings.HasPrefix(arg, "--max-age=") || strings.HasPrefix(arg, "--max-size=") || strings.HasPrefix(arg, "--exclude=") {
			continue
		}
		if !strings.HasPrefix(arg, "-") && filterQuery == "" {
			filterQuery = arg
		}
	}
	claudeFlags = withEnvClaudeArgs(os.Getenv("CCS_CLAUDE_ARGS"), claudeFlags)

	projectsDir := transcript.GetProjectsDir()
	var conversations []transcript.Conversation
	var partial *partialHistory
	rest := 0 // transcripts left for the background scan
	// The full look at what runs (Codex and agy too, by lsof) takes most of a
	// second: alongside the load, not before it.
	livePIDsCh := make(chan map[string]int, 1)
	go func() {
		var pids map[string]int
		defer func() { livePIDsCh <- pids }() // always sent, after RecoverWorker below, so Main never waits for good
		defer transcript.RecoverWorker()
		pids = sessions.LiveSessionPIDs()
	}()
	if _, err := os.Stat(projectsDir); !os.IsNotExist(err) || len(transcript.CodexRollouts()) != 0 || len(transcript.AgyTranscripts()) != 0 {
		fmt.Fprint(os.Stderr, "Loading conversations...")
		// Running sessions and the last firstLoadDays first, so the list
		// draws in a second or two; the rest of the window follows in the
		// background (loadRestMsg).
		recent := time.Now().AddDate(0, 0, -firstLoadDays)
		var plan transcript.FirstLoad
		if plan, partial, err = planHistory(cutoff, recent, maxSize, excludeDirs, sessions.ClaudeRunning()); err == nil {
			rest = plan.Rest
			// The subagents' PRs are read alongside the parse, not after it:
			// the first frame's Tab hint asks every session's.
			warmed := make(chan struct{})
			go func() {
				defer close(warmed)
				defer transcript.RecoverWorker()
				github.WarmPRs(plan.Warm)
			}()
			conversations, err = transcript.ScanFiles(plan.Files, cutoff, maxSize)
			<-warmed
		}
		transcript.ReleaseScanSlot() // the list keeps its cache for good: it never holds a slot for good
		if err != nil {
			fmt.Fprintf(os.Stderr, "\rError loading conversations: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprint(os.Stderr, "\r                         \r")
	}

	// Run TUI with mouse reporting, so the wheel scrolls whatever is under the
	// pointer (see listLayout). A report that arrives fragmented can reach
	// Update as typed text; mouseLeak drops those before the search box.
	go sessions.RefreshLinkApp()
	m := startupModel(conversations, filterQuery, claudeFlags)
	m.partial = partial
	m.crashNote = unseenCrashNote() // a crash no ccs has mentioned: said once
	s := loadSettings()             // the view it was left in
	m.autoFocus, m.hideSidebar, m.launchAgent, m.realPane = s.AutoFocus, s.HideSidebar, s.LaunchAgent, s.RealPane
	m.restartOutdated = s.RestartOutdated
	m.outArmed = m.restartOutdated && inTmux() // Init starts its tick
	m.autoFocusTarget = s.AutoFocusTarget
	if m.sidebarOffset = s.SidebarOffset; m.sidebarOffset == 0 {
		m.oldSidebarOffset = s.OldSidebarOffset
	}
	m.borrower = newBorrower() // nil outside tmux: ^T P then says so
	m.openClosed = map[string]bool{}
	for _, id := range s.OpenClosed {
		m.openClosed[id] = true
	}
	m.headerCollapsed = !s.HeaderOpen
	m.foldSteps = !s.ShowSteps      // initialModel leaves them shown, so tests see every step unless they fold them
	m.autoUpdate = s.autoUpdateOn() // off unless turned on with ^T I
	m.remoteControl = state.RemoteControl()
	m.webOn = s.Web // ^T B: the web UI starts with ccs while on
	m.notify = s.Notify
	m.startAway(s.NoAwaySummary, os.Getenv(updatedEnv) != "" || os.Getenv(restoreEnv) != "")
	if s.AutoUpdate == nil && s.found {
		saveSettings(m.settings()) // pin what an older install had
	}
	m.noteMovedKeys(s)
	if from := os.Getenv(updatedEnv); from != "" {
		os.Unsetenv(updatedEnv) // once only
		m.updatedFrom, m.updatedOpen = from, true
	}
	m.asides = github.LoadAsides()
	m.marks = loadMarks()                     // when each session was last looked at
	m.damaged = state.TakeDamaged()           // records found damaged since, and any loadMarks just did
	m.orchID = loadOrchestrator().SessionID   // listed above everything
	if handled, ok := loadFocusRecord(); ok { // waits it switched to before a restart aren't switched to again
		m.focusHandled, m.focusNoted = handled, map[string]bool{}
	}
	m.notifyHandled = loadNotifyRecord() // waits notified of before a restart aren't notified of again
	m.sortList()
	m.restPending = rest // before restore, which waits for them when its session is among them
	if saved := os.Getenv(restoreEnv); saved != "" {
		os.Unsetenv(restoreEnv) // once only: not inherited by claude or a later ccs
		var state uiState
		if json.Unmarshal([]byte(saved), &state) == nil {
			m.restore(state)
			if state.DocumentAddr != "" {
				if _, err := documents.start(state.DocumentAddr, state.DocumentToken); err != nil {
					m.note("Reopen documents from ^O to reconnect")
				}
			}
		}
	}
	m.livePIDs = <-livePIDsCh
	if m.livePIDs == nil { // its lookup panicked
		m.livePIDs = map[string]int{}
	}
	m.live = make(map[string]bool, len(m.livePIDs))
	for id := range m.livePIDs {
		m.live[id] = true
	}
	m.lastRefresh = time.Now()
	if state.Version != "dev" {
		m.checkLatest = selfupdate.LatestRelease
		m.fetchChangelog = func(tag string) ([]string, error) { return selfupdate.ReleaseChangelog(state.Version, tag) }
		m.fetchNotes = func() ([]string, error) { return selfupdate.ReleaseChangelog("0.0.0", "v99999.0.0") }
		m.notesFetching = true // Init starts it
		m.allowanceEnabled = true
		if exe, err := os.Executable(); err == nil {
			m.upgrade = selfupdate.ChooseUpgrader(exe)
		}
	}
	m.fetchPRs, m.fetchPRsFresh = github.FetchPRs(), github.FetchPRsFresh()
	if m.fetchPRs != nil { // each PR as an earlier run last knew it: merged and closed never asked again, open ones shown until their lookup lands
		for u, p := range github.KnownPRs() {
			if _, have := m.prs[u]; !have {
				m.prs[u] = p
			}
		}
	}
	// Subagents' PRs are read by the live tick (warmAll), never by a frame:
	// the Tab hint asks every listed session's PRs on every frame.
	github.BackgroundSubagentPRs(true)
	m.reload = func() ([]listItem, error) {
		convs, err := transcript.GetConversations(cutoff, maxSize, excludeDirs)
		transcript.ReleaseScanSlot()
		if err != nil {
			return nil, err
		}
		github.WarmPRs(convs) // here, off the UI goroutine, not on the first frame's Tab hint
		return buildItems(convs), nil
	}
	// Before NewProgram, which takes its own copy of m: set after, the
	// program never sees the stop, so the profile is never written and ^T Q
	// can't start one.
	if path := os.Getenv("CCS_CPUPROFILE"); path != "" {
		stop, err := startProfile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "CCS_CPUPROFILE: %v\n", err)
			os.Exit(1)
		}
		m.profileStop, m.profilePath = stop, path
	}
	setTUIMemoryLimit()
	setupThemeFromEnv()     // before NewProgram: it asks the terminal for its background (theme.go)
	m.frame = &frameCache{} // View hands the last frame back while nothing on it changed (frame.go)
	startWebWith(&m)        // before NewProgram copies m, so a failure shows; its requests wait for webSend below
	// 30 frames a second, not bubbletea's 60: nothing ccs draws moves faster
	// than its 250ms fast tick, and each frame is a full View.
	p := tea.NewProgram(guarded{m}, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithReportFocus(), tea.WithFPS(tuiFPS), tea.WithOutput(eraseSavedLines{os.Stdout}))
	// The header says when ccs profile records this ccs. Never blocking:
	// ^T Q starts and stops from Update, which a blocking Send would wait on.
	profiling.SetOnChange(func() { go p.Send(profileChangedMsg{}) })
	setWebSend(p.Send) // the web UI's keys and questions reach Update through the program
	stopProfiles := serveProfiles(profiling.RoleTUI)
	// bubbletea turns SIGTERM into a quit no Update sees: noted here so the
	// activity log can say so. Only while Run catches them anyway, so their
	// effect is unchanged.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	finalModel, err := p.Run()
	signal.Stop(sigs)
	var sig os.Signal
	select {
	case sig = <-sigs:
	default:
	}
	recordUncaughtPanic(err) // a panic bubbletea caught where no guard was
	profiling.SetOnChange(nil)
	stopProfiles() // a profile it's recording is written, never left on
	stats.Flush()  // before any exec or exit below, which skip the background flush
	// After a panic bubbletea hands back no model, only the error.
	final, _ := unguard(finalModel).(model)
	state.LogActivity("tui: stopping: %s", quitReason(err, final, sig)) // why, before the hand-back line that follows
	if stop := final.profileStop; stop != nil {
		stop()
	}
	sessions.CloseInboxes()
	webAddr, webTok := webRunning() // read before it stops: an update's restart serves it again there
	webStop()                       // first: the page stops sending keys to a ccs that has quit
	releaseBorrow(m.borrower)       // a session shown beside the list goes back to its own window
	finishOutdated(final)           // a session stopped for a restart is resumed first
	finishMerges()                  // PRs gh is merging now are waited for, the rest left alone
	finishPRActions(os.Stderr)      // and a single PR's action or review
	releaseHold("ccs quit")         // prompts it held are handed back: their hooks dial the next ccs
	stopActiveRun(3 * time.Second)  // a ! command never outlives this ccs (quit, error or an update's restart)
	stopReorgRun()                  // nor a reorg's planning call
	stopPreview()                   // a preview started from ^T V W lives only as long as this ccs
	docAddr, docToken := documents.stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	if final.restart != "" {
		// Hand the new version where the user was, so the update is seamless.
		env := os.Environ()
		ui := final.uiState()
		ui.WebAddr, ui.WebToken = webAddr, webTok
		ui.DocumentAddr, ui.DocumentToken = docAddr, docToken
		if state, err := json.Marshal(ui); err == nil {
			env = append(env, restoreEnv+"="+string(state))
		}
		if final.autoInstalling { // the new ccs says it updated itself
			from := state.Version
			if final.updatedOpen && final.updatedFrom != "" { // its note unread: say it from where that started
				from = final.updatedFrom
			}
			env = append(env, updatedEnv+"="+from)
		}
		proc.PrepareUpdateExec()
		err := syscall.Exec(final.restart, append([]string{"ccs"}, os.Args[1:]...), env)
		fmt.Fprintf(os.Stderr, "Updated; run ccs again (%v)\n", err)
		os.Exit(1)
	}
	if final.selected == nil {
		return
	}

	conv := final.selected
	cwd := conv.Cwd
	if cwd == "" || cwd == "unknown" {
		cwd = "."
	}

	// Change directory before announcing the resume, and fail loudly rather
	// than launching claude in the wrong directory (which silently gives it the
	// wrong project config / MCP servers).
	if err := os.Chdir(cwd); err != nil {
		fmt.Fprintf(os.Stderr, "Error: cannot resume in %s: %v\n", cwd, err)
		os.Exit(1)
	}

	fmt.Print(paint(fmt.Sprintf("\033[1mResuming conversation %s in %s...\033[0m\n", conv.SessionID, cwd)))
	if len(claudeFlags) > 0 {
		fmt.Print(paint(fmt.Sprintf("\033[90mFlags: %s\033[0m\n", strings.Join(claudeFlags, " "))))
	}
	fmt.Println()

	if conv.Kind == transcript.KindCodex {
		codexPath, err := exec.LookPath("codex")
		if err != nil {
			fmt.Fprintf(os.Stderr, "codex not found in PATH\n")
			os.Exit(1)
		}
		args := transcript.CodexResumeArgs("codex", *conv, final.fork)
		syscall.Exec(codexPath, args, os.Environ())
		return
	}
	if conv.Kind == transcript.KindAgy {
		agyPath, err := exec.LookPath("agy")
		if err != nil {
			fmt.Fprintf(os.Stderr, "agy not found in PATH\n")
			os.Exit(1)
		}
		args := append(transcript.AgyResumeArgs("agy", *conv), sessions.AgyTrust(conv.Cwd, conv.SessionID)...)
		syscall.Exec(agyPath, args, os.Environ())
		return
	}

	claudePath, err := exec.LookPath("claude")
	if err != nil {
		fmt.Fprintf(os.Stderr, "claude not found in PATH\n")
		os.Exit(1)
	}

	extra := append([]string{}, claudeFlags...)
	if final.fork {
		extra = append(extra, "--fork-session")
	}
	extra = append(extra, sessions.ResumeRemoteControlArgs(*conv, extra)...)
	env, _ := sessions.DefaultLoginEnv() // never a cswap profile this ccs was started under
	syscall.Exec(claudePath, sessions.ResumeArgs("claude", conv.SessionID, extra), env)
}

// withEnvClaudeArgs puts CCS_CLAUDE_ARGS ahead of the -- flags, so the command line wins where claude takes the last value.
func withEnvClaudeArgs(env string, flags []string) []string {
	return append(strings.Fields(env), flags...)
}

// eraseSavedLines keeps alternate-screen clears out of the outer terminal's
// scrollback. Embedding the file keeps it a terminal to Bubble Tea (Fd,
// raw mode, size).
type eraseSavedLines struct{ *os.File }

func (e eraseSavedLines) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte(ansi.EraseEntireScreen)) {
		return e.File.Write(p)
	}
	var rows int
	if inTmux() {
		_, rows, _ = term.GetSize(e.Fd())
	}
	_, err := e.File.Write(bytes.ReplaceAll(p, []byte(ansi.EraseEntireScreen), []byte(screenClear(rows))))
	return len(p), err
}

// tmux can turn a full clear into a scroll of the entire pane and
// consume the following erase of saved lines itself. iTerm then has a
// screenful of blank or stale rows above the title. Erase each line in
// place instead. Cursor-down stops at the margin even during a resize.
func screenClear(tmuxRows int) string {
	if tmuxRows <= 0 {
		return ansi.EraseEntireScreen + ansi.EraseEntireDisplay
	}
	return ansi.CursorHomePosition + strings.Repeat(ansi.EraseEntireLine+ansi.CursorDown1, tmuxRows-1) + ansi.EraseEntireLine + ansi.CursorHomePosition
}

// WriteString too: io.WriteString (bubbletea's clears) would otherwise use
// the embedded file's WriteString and skip Write.
func (e eraseSavedLines) WriteString(s string) (int, error) { return e.Write([]byte(s)) }

// cliCommands are the subcommands counted by name; any other first word is a
// search, so it counts as the list.
var cliCommands = map[string]stats.Feature{
	"prune": "cli.prune", "bin": "cli.bin", "launch": "cli.launch", orchestratorName: "cli.orchestrator",
	state.LegacyOrchestratorName: "cli.orchestrator", "reorg": "cli.reorg", "adopt": "cli.adopt",
	"close": "cli.close", "restart": "cli.restart", "switch": "cli.switch", "link": "cli.link", "watch": "cli.watch",
	"claim": "cli.claim", "claims": "cli.claims", "review": "cli.review", "prs": "cli.prs",
	"orchestrator-report": "cli.orchestrator_report", "decisions": "cli.decisions", "depends": "cli.depends", "profile": "cli.profile",
	"sessions": "cli.sessions", "usage": "cli.usage", "stats": "cli.stats", "list-notices": "bg.list_notices",
	"wait-until": "cli.wait_until", "tree-stats": "cli.tree_stats", "pane-keeper": "bg.pane_keeper",
}

// backgroundHooks are the hooks Claude Code, Codex and agy run on their own:
// machinery, counted under bg. ccs hook's other subcommands are a person's.
var backgroundHooks = map[string]stats.Feature{
	"permission": "bg.hook_permission", "pre-tool": "bg.hook_pre_tool", "stop": "bg.hook_stop", "stop-failure": "bg.hook_stop_failure",
	"session-start": "bg.hook_session_start", "config-change": "bg.hook_config_change",
	"agy-question": "bg.hook_agy_question", "agy-inbox": "bg.hook_agy_inbox", "codex-question": "bg.hook_codex_question",
}

// serveCommands are ccs serve's subcommands a person runs; ccs serve itself
// is started by its launchd agent or ^T B's preview.
var serveCommands = map[string]bool{"install": true, "uninstall": true, "start": true, "stop": true, "status": true, "qr": true}

// commandFeature is the feature a subcommand counts as, or false when the
// first word isn't one (the list, with a search).
func commandFeature(args []string) (stats.Feature, bool) {
	sub := ""
	if len(args) > 1 {
		sub = args[1]
	}
	switch args[0] {
	case "hook":
		if f, ok := backgroundHooks[sub]; ok {
			return f, true
		}
		return "cli.hook", true
	case "serve":
		if serveCommands[sub] {
			return "cli.serve", true
		}
		return "bg.serve", true
	case "mcp":
		if sub == "install" {
			return "cli.mcp_install", true
		}
		return "bg.mcp", true
	case "prs":
		for _, a := range args[1:] {
			name, _, _ := strings.Cut(a, "=")
			if name == "--statusline" || name == "--claude-session-id" || name == "--codex-session-id" {
				return "bg.prs_session", true
			}
		}
	}
	f, ok := cliCommands[args[0]]
	return f, ok
}

// tellDamagedOn has a command someone runs in a terminal say there that one of
// ccs's records was damaged, those from before it included. Hooks, ccs mcp,
// helpers and anything with its stderr elsewhere stay quiet: the list says it
// in its header instead (damagedNote).
func tellDamagedOn(args []string, w *os.File) {
	if len(args) == 0 {
		return // the list
	}
	f, ok := commandFeature(args)
	if !ok || strings.HasPrefix(string(f), "bg.") || !term.IsTerminal(w.Fd()) {
		return
	}
	state.OnDamaged = func(d state.Damaged) { fmt.Fprintln(w, d.Text()) }
	for _, d := range state.TakeDamaged() {
		state.OnDamaged(d)
	}
}

// recordCLI counts the command (and, for the list, its flags, never their
// values) and writes it straight away, since most commands end in os.Exit.
// Hooks, helpers and a status line's PR lookups count under bg, which the
// report shows apart.
func recordCLI(args []string) {
	defer stats.Flush()
	if len(args) > 0 {
		if f, ok := commandFeature(args); ok {
			stats.Record(f, "")
			return
		}
	}
	for _, arg := range args {
		switch {
		case arg == "-h" || arg == "--help":
			stats.Record("cli.help", "")
			return
		case arg == "-v" || arg == "--version":
			stats.Record("cli.version", "")
			return
		}
	}
	stats.Record("cli.tui", "")
	for _, arg := range args {
		switch {
		case arg == "--":
			stats.Record("cli.claude_args", "")
			return // the rest are claude's
		case arg == "--all":
			stats.Record("cli.all", "")
		case strings.HasPrefix(arg, "--max-age="):
			stats.Record("cli.max_age", "")
		case arg == "--dump":
			stats.Record("cli.dump", "")
		}
	}
}

// profileChangedMsg says ccs profile started or stopped recording this ccs:
// a redraw shows it in the header.
type profileChangedMsg struct{}

// tuiFPS is the TUI's frame rate cap.
const tuiFPS = 30

// A typo such as "mcp instal" would otherwise wait silently for JSON on stdin.
func checkMCPServerArgs(args []string) error {
	for _, arg := range args {
		if arg == "--all" || strings.HasPrefix(arg, "--exclude=") {
			continue
		}
		name, value, _ := strings.Cut(arg, "=")
		if name == "--max-age" || name == "--max-size" {
			if _, err := strconv.ParseUint(value, 10, 32); err == nil {
				continue
			}
		}
		return fmt.Errorf("ccs mcp: unexpected argument %q (try ccs mcp --help)", arg)
	}
	return nil
}

// An empty history still has live discovery and the new-session shortcut.
func startupModel(conversations []transcript.Conversation, filterQuery string, claudeFlags []string) model {
	return initialModel(buildItems(conversations), filterQuery, claudeFlags)
}
