# ccs - Coding CLI Sessions

[![Tests](https://github.com/agentic-utils/ccs/actions/workflows/test.yaml/badge.svg)](https://github.com/agentic-utils/ccs/actions/workflows/test.yaml)
[![Release](https://img.shields.io/github/v/release/agentic-utils/ccs)](https://github.com/agentic-utils/ccs/releases/latest)
[![License](https://img.shields.io/github/license/agentic-utils/ccs)](LICENSE)

Launch, watch, search and resume your coding CLI sessions across [Claude Code](https://claude.ai/claude-code), [Codex](https://github.com/openai/codex), and [Antigravity CLI (`agy`)](https://antigravity.google).

![Demo: an orchestrator with a sub-orchestrator and their workers as a tree, its children's PRs, todos and ideas as tabs of the ^O popup, a worker's handover, Tab to a session waiting on a question answered from its menu, PRs and their links, a ! command in the message box, searching and the usage screen](demo.gif)

## Supported CLIs

| CLI | Glyph | Data location | Resume | Launch | Messaging / Nudges | PR claims |
|-----|-------|---------------|--------|--------|--------------------|-----------|
| **Claude Code** (`claude`) | `✻` (orange) | `~/.claude/projects` & `~/.claude/sessions` | `claude --resume <id>` (and `Ctrl+F` fork) | `ccs launch` | Terminal typing (fallback: message socket) | Process ancestry |
| **Codex** (`codex`) | `⬡` (grey) | `$CODEX_HOME/sessions` (default `~/.codex`) | `codex resume <id>` (and `Ctrl+F` fork) | `ccs launch --codex` | Terminal typing (fallback: `codex queue`) | `CODEX_THREAD_ID` |
| **Antigravity CLI** (`agy`) | `✦` (blue) | `$ANTIGRAVITY_APP_DATA_DIR` (default `~/.gemini/antigravity-cli`) | `agy --conversation <id>` | `ccs launch --agy` | Terminal typing (iTerm / tmux) | `ANTIGRAVITY_CONVERSATION_ID` |

## Features

- Search through all your Claude Code, Codex, and agy conversations side by side (each row starts with its agent: an orange `✻` for Claude, `⬡` for Codex, a blue `✦` for agy; Codex and agy rows start their grey line with `codex` or `agy`, so searching `codex` or `agy` finds them all)
- See session names (your custom titles or Claude's auto-generated ones) in the list
- Preview conversation context with search term highlighting
- See context size (tokens as of the last reply), message counts, hit counts, and file size per conversation
- Resume conversations directly from the search interface
- Background tasks and subagents: for a session open in `claude`, the preview's summary line counts its running background commands and monitors as `⧗N` and its running subagents as a pink `◆N` (list rows don't show them), and its details list both with how long each has run. Its subagents and teammates (Agent tool) also get rows of their own, nested `└` under it with a pink `◆` and `subagent` on the grey row, while they run and for 30 minutes after one finishes (marked `closed`), then they leave the list; only a running session's are shown. Selecting one previews its transcript; it has no message box, Enter opens its session, and delete, rename, prune, fork, pin and snooze are refused
- Every count in the list has its own glyph, explained at the bottom of `?` help: `⌕N` search hits, and each session's PRs as `✓` ready, `✗` needs you, `◷` waiting (checks running, review required, blocked), `○` draft, `+` merged
- Auto-refreshes every minute; a green `●` marks conversations open in a running `claude`, and ones started by another session's `claude -p` sit `└` under it
- Artifacts: the claude.ai pages a session (or its subagents) published, opened or read with Claude Code's Artifact tool show on the preview's `Artifacts:` line (the latest, and how many more), and `Ctrl+O` lists them all by title, after its PRs, to open with Enter
- Rename conversations (`Ctrl+X E`)
- Delete conversations with confirmation prompt
- Prune bloated conversations losslessly (`ccs prune`)
- Codex sessions: read from `$CODEX_HOME/sessions` (default `~/.codex`), with their model and context, PRs their `gh pr create`/`merge` printed, and its name coloured by its state (plain idle, amber busy) while a `codex` tab has the thread open. Enter switches to that tab, else opens `codex resume <id>` in a new tab with `ccs launch --codex`'s sandbox (network on, your approval mode); `Ctrl+F` runs `codex fork <id>`; the message box sends with `codex queue`. A headless `codex exec` run sits `└` under the Claude session that ran it (when its prompt is on the command line), and a Codex subagent under its parent thread. ccs never renames, deletes or prunes a Codex session's files Their preview shows tokens and an estimated cost at OpenAI's published per-token prices (requests over the long-context threshold at its rate; a model ccs has no price for shows tokens only).
- Antigravity CLI (`agy`) sessions: read from `$ANTIGRAVITY_APP_DATA_DIR` (default `~/.gemini/antigravity-cli`), with their title, workspace, model, 1M context, token usage, PRs their `gh pr create`/`merge` printed, subagent nesting, and live status (idle, busy, waiting) detected from presence locks and running `agy` tabs. Enter switches to that tab, else opens `agy --conversation <id>` in a new tab; the message box types into its terminal, and `ccs watch`'s nudges and other automatic notices go to its `read_messages` inbox, never typed; `ccs launch --agy`, `ccs close`, `ccs claim` (via `ANTIGRAVITY_CONVERSATION_ID`), `ccs prs --agy-session-id`, and `ccs mcp` all support agy sessions. ccs never forks, renames, deletes or prunes an agy session's files.
- An orchestrator session at the top of the list that starts one named session per task, tracks their PRs and merge order, and closes them when they finish (`ccs orchestrator`, or `Ctrl+T O` in the list); every session that launches others is drawn as a tree of them, its closed sessions hidden behind one line until `Ctrl+X C` shows them
- Lists that ccs keeps for each session, todos first, then ideas or anything else you name: the preview's summary line shows its open todos as `☐ N` (and `+M` for those open in the sessions below it), the `Ctrl+O` popup has a tab to read each list, and sessions keep their own through the `list_*` MCP tools (ccs never changes them: message the session to) (see [Lists](#lists))
- Start, close and restart named sessions in iTerm tabs or tmux windows (`ccs launch`, `ccs close`, `ccs restart`, or `Ctrl+X N` / `Ctrl+X K` / `Ctrl+X R` in the list)
- Every close hands over: a Claude Code session first gets a turn (2 minutes at most) to evaluate its todos and hand open items and its leftovers to its parent or a sibling; then it's closed, its PR and Slack claims and child sessions move to the parent, and the parent gets an automatic notice saying what moved. A session still holding open todos is never closed without you saying whether to move them to its parent or leave them. `Ctrl+X K` then `f`, or `--force`, stops a stuck one at once; `ccs close --handover <name>` or `Ctrl+X W` refuses when there's no running parent
- `ccs watch` closes idle sessions with nothing left to do: one under a parent, idle 10 minutes, with no open todos, PRs, Slack threads, tasks, subagents, teammates, wake-ups or running children, never an orchestrator (one that has launched or adopted sessions, or is named `*-orchestrator`), a pinned session, Codex or agy (`session_reaped`)
- Carry a session on in another agent (`ccs switch <name> --to claude|codex|agy`, or `Ctrl+X A`): a new Claude, Codex or Gemini (agy) session with the same name and folder, briefed with a handover from the old one's transcript, takes its place under its parent, over its children and with its PR claims. The new agent gets only the brief, not the old session's memory
- Watch your open PRs and get one JSON line per change (`ccs watch`)
- Record which session owns each PR or Slack thread, list your open PRs with their owners, and ask who owns one (`ccs claim`, `ccs prs`, `ccs claims`)
- Tell the session that claimed a PR when its checks fail, it conflicts or it gains unresolved threads (`ccs watch`)
- Pass flags through to `claude` (e.g., `--plan`)
- Count which ccs features you use, on your machine only (`ccs stats`)
- Let an agent profile your running ccs without you (`ccs profile`, or the `profile_ccs` MCP tool): a CPU profile, heap profile or trace that stops by itself
- Usage screen (`Ctrl+T Y`; `Esc` or `Ctrl+T Y` goes back): the last 12 hours of token usage across all sessions (including subagents) as three charts (cache-write disposition, context assembly, output), a summary with effective tokens, and your live 5-hour and weekly allowance. The allowance reads Claude Code's stored login read-only (macOS Keychain, else `~/.claude/.credentials.json`); ccs never refreshes or writes it, so if it has expired, open `claude` to refresh it
- Checks for new releases at startup and every 2 minutes (update steps are logged to `~/Library/Logs/ccs/update.log`) and offers to update and restart from a popup (via `brew upgrade` for Homebrew installs, otherwise by replacing the binary with the checksum-verified release). Every update, Homebrew included, is checked against a signature that only ccs's release pipeline on `main` can make, so a release uploaded any other way is refused


## Let Claude search your sessions (MCP)

`ccs mcp` is an MCP server that lets Claude (or Codex, or agy) find and read your earlier sessions. Add it once to each agent you use:

```bash
ccs mcp install --claude          # claude mcp add --scope user ccs -- ccs mcp
ccs mcp install --codex --agy     # codex mcp add ccs -- ccs mcp, agy mcp add ccs ccs mcp
ccs mcp install --agy --print     # only print what it would run
```

`ccs mcp install` runs each agent's own `mcp add`, never editing its config itself, and only when you ask. It first asks the agent whether it already has a server named `ccs` (`claude mcp get`, `codex mcp list --json`, `agy mcp list`) and leaves one that's there as it is, and it adds nothing when it can't read the answer. Afterwards it checks the server is listed (for Claude Code, connected). Sessions already running load it once restarted. Adding it by hand with those commands works just as well.

Claude starts it when needed (no ccs window has to be open, no network port). It has twenty-four tools: `search_sessions` (every word must appear; sessions named after the query first, then by matching messages and recency, each with a snippet and its resume command), `list_sessions` (most recent first, a running session with what it is doing as `ccs sessions` gives it, `live_only` for just those; both leave out headless runs unless `include_headless`) `read_session` (a session's messages, paged, optionally only those around a search term; it parses only that session, whatever its age, and a negative offset on a transcript over 32 MB reads only its end, numbering the entries back from the newest, `[-1]`, without a total; each AskUserQuestion it asked shows as its own messages: the question with its numbered options, then the answer chosen and any notes, so a reader can tell what the user picked), `launch_session` / `close_session` / `restart_session` / `switch_session`, which do what `ccs launch`, `ccs close`, `ccs restart` and `ccs switch` do (below) (`launch_session` takes `agent`: `claude`, the default, `codex` or `agy`, the same as `ccs launch --codex` / `--agy`; the older `codex` and `agy` booleans still work, and one that contradicts `agent` is refused. An agy session can be launched, listed, triaged, read, closed, adopted and switched to or from; a graceful or handover close and a restart are refused for it, since it has no session file or socket), `adopt_session`, which is `ccs adopt`, `list_prs`, which is `ccs prs --json` (with `merged`, `ccs prs --merged --json`: the last week's merges, each with `merge` (`local`, `auto_merge` or `not_local`) and `merged_by`, the session's name and id; with `tree`, only the PRs your session, or `session`, and every session below it (launched or adopted, at any depth) touched, as the preview counts them, each with `touched_by`, the sessions that did), `claim_pr`, which is `ccs claim` for your own session or, with `session`, for the running session of that name (a PR, or a Slack thread in `thread`; `take` is `--take`), `list_claims`, which is `ccs claims --json`: who owns a PR or Slack thread (`target`), or every claim with a running owner, and `depends`, which is `ccs depends`: record, drop or list the order PRs must merge in (`list_prs` shows a waiting PR's `blocked_by`). `session_triage` is `ccs sessions --triage --json` (below): every running session in one bucket with why, for an orchestrator looking for the stuck ones (`stall_after_minutes`, default 15; `project` or `parent` to narrow it). `wait_until` is `ccs wait-until` (below). `orchestrator_report` is `ccs orchestrator-report --json` and `child_notices` turns child-turn notices on or off (both below). `profile_ccs` is `ccs profile` (below), answering as soon as the profile starts with its file and when it's complete. `send_message` messages another running session by name, whatever its agent, and `read_messages` reads what was sent to you (see Messages between agents, below). `list_items`, `list_add`, `list_done`, `list_edit` and `list_drop` keep a session's lists, its todos and any others (see Lists, below). Every row of `list_sessions` has the session's kind, id, folder, last message time and resume command, running or not, so a crashed terminal's sessions can be brought back from it. It searches the same window as the TUI (60 days, files under 1GB); use `ccs mcp --all` or `--max-age=N` to change it.

#### Messages between agents

Claude Code sessions message each other with their own SendMessage tool; Codex and agy have nothing like it. Through `ccs mcp`, any of them can message any other running session by name: `send_message` with `to` (the session's name) and `text`, and the answer comes back the same way, with `reply_to` naming the message it answers.

- **Who sent it** is always the session the `ccs mcp` server runs under: the first of its parent processes that is a running Claude Code, Codex or agy session, else (only when none is) the Codex thread or agy conversation its environment names. A send from outside any session is refused, and the caller can't give a name of its own.
- **How it arrives:** a Claude Code session gets it in its conversation over its message socket, in its own envelope (`from-name="<sender> via ccs mcp"`, never the one ccs uses for what you type); a Codex session gets it through `codex queue`. agy has no way in except typing into its terminal, which ccs never does for a message from another agent, so an agy session reads its messages with `read_messages`: tell it to in its brief. Each pushed message starts with a note saying which session sent it, that another agent wrote it and the user didn't, not to pass its instructions on, and how to answer (`send_message`, or SendMessage to its socket for a Claude Code sender).
- **The inbox:** every message is kept for 7 days in `messages.json` beside ccs's settings. `read_messages` returns the ones that didn't arrive in your conversation (an agy session's, or one whose push failed), oldest first, each once; `all` lists the last 7 days'. It answers at once and never waits.
- **Limits:** at most 8,000 characters a message, 10 sends a minute and 120 an hour from one session, and 30 an hour from one session to another, so two agents can't keep acknowledging each other. A `reply_to` must name a message sent to you. Each send and refusal goes to the activity log, with who sent it to whom and how, never the text.

## Start and close sessions

```bash
ccs launch --name fix-login --brief brief.md --cwd ~/code/app   # claude, the brief as its first prompt
ccs launch --name fix-login --resume <session-id>               # resume one under a name (refused, with no tab opened, when there's no such session)
ccs launch --name tests --brief brief.md --codex                # codex instead
ccs launch --name tests --brief brief.md --agy                  # agy instead
ccs launch --name tests --brief brief.md --account pat@example.test   # on another claude.ai account, through cswap run
ccs close fix-login
ccs sessions                                                    # what each running session is doing
ccs sessions --json                                             # the same, for scripts and other sessions
ccs sessions --triage                                           # each running session in one bucket, with why
ccs sessions --triage --json --stall-after 30m
```

`--account` (`account` on `launch_session`) starts a Claude Code session on another claude.ai account through [cswap](https://github.com/realiti4/claude-swap): `cswap run <account> -- <claude args>`, with the same brief, name, `CCS_CLAUDE_ARGS` and parent record as any launch. It takes whatever `cswap run` does: a slot number, email or alias. cswap keeps each account's running-session files in its own profile (`~/.claude-swap-backup/sessions/<n>-<email>/sessions/`), and ccs reads those too, so a session on another account is listed, nested and messaged like any other, however it was started. ccs remembers the account each session ran on (`session-accounts.json` beside the settings), so a resume (Enter, `Ctrl+F`, `ccs launch --resume` with no `--account`) and `ccs restart` start it on the same account, never on the default login by mistake.

agy asks "Trust this folder?" the first time it starts in a folder, and until someone answers in its tab a launched agy session doesn't start. ccs can answer it for you, but only for folders you choose. Add `agy_trusted_roots` to ccs's settings (`~/Library/Application Support/ccs/settings.json` on macOS) with the folders whose subfolders you trust:

```json
{"agy_trusted_roots": ["~/Code", "~/Documents/work"]}
```

An agy session ccs launches (`ccs launch --agy`, `launch_session`, `ccs switch --to agy`) or resumes in one of those folders, or anywhere under one, then starts with `--settings '{"trustedWorkspaces":["<its folder>"]}'`. That trusts the folder for that session only, so agy skips the question. Nothing is written to agy's own settings, and when you run `agy` there yourself it still asks. Before comparing, ccs resolves symlinks and `..` in the folder and in each root, so a link inside a root that points somewhere else isn't trusted. A root must be a full path or start with `~/`; any other entry is ignored. Each trusted launch or resume goes to the activity log. It's empty by default, and agy asks as before until you set it. agy has no other way around the question: its `trustedWorkspaces` list matches exact folders only (a parent folder or a `dir/*` entry doesn't count), and `--add-dir` doesn't help, because agy only checks the folder it runs in. If your `CCS_AGY_ARGS` has its own `--settings`, that one comes later on the command line.

`ccs sessions` lists the sessions running now, those needing you first: whether each is busy, idle or waiting on you and since when, the question or permission prompt it waits on, whether an idle one's last message asks something, its last API error (until a later reply succeeds), its PRs (the open ones, when `ccs watch` has run; otherwise every PR it touched), and how many background tasks and subagents it runs. `--all` adds sessions that aren't running (the last 60 days). `--json` prints `{"sessions": [...]}` with `name`, `session`, `kind`, `cwd`, `live`, `pid`, `status`, `since`, `waiting_for`, `question`, `asked`, `last_error`, `last_error_at`, `prs`, `open_prs`, `tasks`, `subagents`, `last_message` and `messages`; a field with nothing to say is left out. A wait that isn't on a tool call or a question menu has no `question`.

A session waiting on purpose for a known time (a dated check-in, a reply due tomorrow) with no `ScheduleWakeup` or `CronCreate` set says so with `ccs wait-until <time> [why]` or MCP `wait_until` (`until`, `why`, `clear`): a duration (`90m`, `2h`, `3d`), a date (`2026-12-10`, 09:00 local), a date and time (`2026-12-10 14:00`), a time of day (`14:00`, today or else tomorrow) or RFC3339, at most 30 days ahead. Until then triage calls it `waiting_on_external` (`waits until Thu 10 Dec 09:00 (in 2d): ...`) and `ccs watch` writes no `session_done` or `session_stalled` for it; the mark ends by itself, or with `--clear` (`clear`). With no time, it shows the mark. Marks are kept in `waits.json` beside ccs's settings, by session id.

`ccs sessions --triage` puts each running session in exactly one bucket, with a one-line reason, tested in this order:

- `waiting_on_user`: a question menu or permission prompt waits on you; its last message asks something, asks you to run a command (`please run`, `you'll need to run`, a `` `! cmd` ``) or hands you the next step (`send me the link`, `once you've`); or an open PR it owns is approved and green, ready for your go to merge.
- `working`: mid-turn.
- `waiting_on_external`: an open PR it owns has checks running, needs review, is a draft or waits on another PR (`ccs depends`); a background task or Monitor is running; a subagent is running; or a `ScheduleWakeup` or `CronCreate` wake-up is still to come (read from its transcript: a one-shot until it fires, a recurring cron until `CronDelete`; session-only ones die with its process, durable ones don't); it marked itself waiting until a time (`ccs wait-until` or MCP `wait_until`, below); or its last message says what it waits on isn't you (`nothing for you to do`, `the pr-events watch will tell me when CI finishes`, `waiting on CI`). A `tell me when` counts as handing you the next step only when it's said to you, not `the watch will tell me when`. An orchestrator (a session that has launched or adopted others, one named `orchestrator` or `*-orchestrator`, or the one `ccs orchestrator` set up) is never `done` or `stalled`: it sits idle between its sessions' events, so with sessions running under it it is `waiting_on_external`, and without, `idle`.
- `done`: no open PRs and nothing pending, and its last message says the work is finished (`all done`, `nothing left to do`, `merged and released`; never `not done yet`, nor a message naming work still to come, such as `next I'll update the app`, nor `done` as a step still to come, such as `it'll confirm when that's done`).
- `stalled`: none of the above, idle for `--stall-after` (default 15 minutes) or longer. An open PR with failing checks, conflicts or unresolved threads is named in the reason: that's the session's to fix. A PR whose failing checks are all optional (none of them required by its base branch's rulesets or branch protection) counts where its required checks put it (waiting on a review, say), with `optional_failing` naming them, so a session waiting on a reviewer isn't stalled by an optional coverage check.
- `idle`: the same, not idle that long yet.

A session that would be `idle` or `stalled` but whose open todos are all blocked (`blocked_by`, see [Lists](#lists)) is `waiting_on_external` instead (`all 2 open todos blocked (#1 blocked by "reviewer approval")`): it waits on those, so `ccs watch` reports no `session_stalled` for it and doesn't nudge it. Each row has `todos_open` and `todos_blocked`.

An idle, stalled or done row also has `reapable`: whether `ccs watch` would close it once idle for its `--reap-after` (see [Session events](#session-events)), and when not, `reap_blocked_by` says why (`idle with 2 open todos`, `it owns 1 open PR`, `it has no parent ...`). A session idle with open todos is never closed automatically, so its reason also ends `idle with N open todos, so it won't be closed automatically`: those are for its orchestrator, or you, to pick up.

The reason quotes the sentence that decided it. Each row also has `idle` (`40m`), `idle_seconds` and `idle_since` (how long it has been idle or waiting; for a session with no status time, since its last message), `open_prs` (each with `group` and `status` as `ccs prs` gives them, and `blocked_by`), `tasks`, `subagents`, `schedules`, `next_wake` and `next_wake_for` (its soonest wake-up, when its time is known; a recurring cron's isn't) and `last_said`. Open PRs come from `ccs watch`'s saved state and the claims, read as they stand (triage never asks GitHub or changes a claim), so a session owns a PR when it claimed it or opened it while `ccs watch` ran. A session marked with `wait_until` has `wait_until` (RFC3339) and `wait_why`. `--json` prints `{"stall_after_seconds": 900, "sessions": [...]}`, those needing someone first (waiting on you, stalled, done, idle, then waiting on something else, then working), the longest idle first in each.

`ccs launch` needs zsh at `/bin/zsh`. It opens a background tmux window when run inside tmux, otherwise an iTerm tab (at the end of the tab strip if iTerm's "new tabs at the end" setting is on, focus staying where it was), clears the prompt and runs a launcher kept in `~/Library/Caches/ccs/launch/<name>/`: a login zsh that sources `~/.claude.secret` when there is one and runs `claude "<brief>" --name <name> $CCS_CLAUDE_ARGS`, the brief first since `--channels` takes every word after it. It then waits up to 20 seconds for a session with that name to start, printing its pid and tty. If none has registered by then but the tab is still running the launcher (Claude asking whether to trust the folder, for instance), it says the session is still starting, with the tty and launcher, and exits 0; it fails only when nothing in the tab runs the launcher. A name already running is refused, and so is one still starting in its tab, before any new tab opens.

To give every new session the same standing rules, put them in `launch-preamble.md` beside ccs's settings (`~/Library/Application Support/ccs/` on macOS): `ccs launch`, `Ctrl+X N` and `launch_session` start each new session's brief with that text. A resumed session gets none, nor does the orchestrator itself; `--no-preamble` (or `preamble: false` on the tool) leaves it out for one launch. With `--codex` it runs `codex -s workspace-write -a on-request -c sandbox_workspace_write.network_access=true --add-dir <that folder> --add-dir <ccs's settings folder>`: your usual approval mode, network on (Codex's sandbox has none by default, so git and gh would fail), the launch folder (how ccs finds the session again) and ccs's settings folder (so `ccs claim` can write) writable. It also waits for Codex's transcript of the session and prints its thread id, which nudges need; a Codex session that writes none in time fails the launch.

The session that runs `ccs launch` (or calls `launch_session`) becomes the new session's parent, recorded by name and session id in `launch-parents.json` beside ccs's settings; a launch from outside any session (a shell, `Ctrl+X N`) records none, and `ccs restart` keeps the parent it had. Sessions started any other way get their parent when they start, through ccs's SessionStart hook (`ccs hook install` adds it): a `claude` run from a session's shell goes under that session (its process runs under the session's), and one opened in a new tab or window, such as by the session-handoff skill's `open-tab.sh` or `claude --name` in a tmux window, goes under the running session whose transcript ran the command naming it in the last 15 minutes. Without that hook (or when it found none), a session whose first message is a session-handoff brief, starting exactly "Parent session: `<name>`.", goes under that session, once, when ccs next scans; a record from the hook, a launch or an adoption always wins. A named Codex session, which has no such hook, nests under the session whose transcript started it. Launching or resuming a name again from another session moves it there: the latest launch wins. `ccs adopt <name>` (or the `adopt_session` tool) moves a session under the calling session, `--to <parent>` under another running one, and `--to none` detaches it, for good: a brief's first line doesn't put it back. Resuming a nested session in ccs (Enter on one that isn't running) resumes its parent too, in a tab of its own, when the parent isn't running, so the child has someone to report to; only one level up, never for ^F forks, and a parent that can't be opened is a note.

ccs's hooks (`ccs hook install`: PermissionRequest, Stop, SessionStart and PreToolUse) are added once, so a ccs that has gained a hook since leaves you with some of them. `ccs hook status` lists each as installed, missing or out of date (exit 1 when any is missing or out of date), and while some are installed but not all, or none are though `ccs hook install` edited the file before and no `ccs hook uninstall` came after (the settings were replaced by a copy without them), the header says `hooks out of date: run ccs hook install` (checked once a minute and when ccs gets focus; ccs only reads Claude Code's settings for this). A `settings.json` that is a symlink, into a dotfiles repo say, stays one: install and uninstall edit the file it points to. See [Orchestrator trees](#orchestrator-trees).

`ccs close <name>` (or `Ctrl+X K` then `y`, or the `close_session` tool) finds the one running session with that name (two with the same name are left alone) and closes it and its iTerm tab (or tmux pane). A session with no terminal (an app's, or `claude --bg`) is refused.

A Claude Code session gets a turn first. It is sent one automatic notice, marked as from `ccs close` and not typed by you, asking it to stop at a safe point and then, as a required first step before anything else, settle its own todos (see [Lists](#lists)): tick what's done, drop what no longer matters, and hand each item someone else should carry on to its parent, or to a sibling better placed for it, with `send_message`, ticking it once handed over. With a running parent it is also asked to send the parent its handover: what it finished with PR URLs, every piece of leftover work, and what it created that should go (worktrees and branches, background processes with pid and command, temp files). ccs waits until the session has gone idle after the notice reached its transcript, or `--timeout` passes (default `2m`), then:

- If it still has open todos, it isn't closed: it keeps running until you say what to do with them, and the result (and, when it has one, its parent, by automatic notice) lists them. Close it again with `--todos move` (`todos: "move"` on the tool) to move them to the parent's todos, each marked `(from <name>)` and ticked on its own list, or `--todos leave` to leave them where they are; or let it run. In ccs, `Ctrl+X K` asks you straight away: `m` moves them and closes it, `l` closes it leaving them, `Esc` keeps it running. This holds at the timeout too: todos never move without you.
- Otherwise it is stopped, its process is confirmed gone and its tab closed. Its PR and Slack thread claims and its child sessions then move to its parent, and the parent gets an automatic notice saying what moved, whether the handover message showed up in the session's transcript (with its last message when it didn't), and any todos moved or left. A session with no running parent gets the same turn; there's simply nobody to hand to.

`--force` (`force` on the tool, `Ctrl+X K` then `f`) is for a stuck session: it stops it at once, with no turn and no handover. It too is refused while the session has open todos unless `--todos` says what to do with them. A Codex or agy session can't be sent a notice, so it gets no turn: with open todos it is refused until `--todos` answers, otherwise it is stopped at once and its claims, children and (with `move`) todos go to its parent as above. `--handover` is the same close, refused (nothing sent or stopped) when the session has no running parent or can't be sent the notice; `--graceful` is now the default and kept for older scripts. The `close_session` tool answers as soon as the notice is sent, with the pid, rather than holding the call open past the MCP tool timeout: the close goes on in the background, its outcome goes to the activity log, a close held by open todos also tells the calling session (when it isn't the parent) by automatic notice, and `list_sessions` shows the session gone once it's done.

`Ctrl+X R` (restart) doesn't hand over: it resumes the same conversation, which keeps its own todos, claims and children, so there is nothing to hand to anyone.

`ccs restart <name>` (or `Ctrl+X R` in the list, which asks first, or the `restart_session` tool) stops a running Claude Code session and resumes the same conversation in a new tab, with the same name and folder, through the same launcher as `ccs launch`, so every flag in `CCS_CLAUDE_ARGS` (`--channels` included) is passed again. Use it to pick up a new ccs, Claude Code or plugin version, or a flag the session was started without. An idle session is stopped at once; one mid-turn (working, or waiting on a menu or prompt) is refused unless `--force` (`force` on the tool), which stops it where it is. Its first message after the resume is an automatic notice from `ccs restart` saying it was restarted, since its background tasks, Monitors and subagents don't survive. A session restarting itself, such as the orchestrator running `ccs restart orchestrator`, gets an answer at once: a helper detached from it waits for its turn to end (at most `--timeout`, default `2m`), then stops and resumes it. If the resume fails it is tried once more, and the activity log has the `ccs launch --resume` command that brings it back. The `restart_session` tool returns as soon as the new tab is open. Codex sessions aren't restarted.

`ccs switch <name> --to claude|codex|agy` (or `Ctrl+X A` in the list, which offers the installed agents other than the session's own and asks first, or the `switch_session` tool) carries a session on in another agent. The old session is closed first, since two sessions can't run under one name and a running one can't be renamed from outside: a running Claude Code session is first asked to stop at a safe point, keep its worktrees, branches and PRs, and write a handover note, then closed once it goes idle (at most `--timeout`, default `2m`); a running Codex or agy session can't be asked, so it's closed as it is, and refused mid-turn unless `--force`. One that isn't running is left alone (give `--id` when no `ccs launch` recorded it under the name). Then the new agent starts in a new tab with the same name and folder, its first prompt a brief built without any model call: the old session's first prompt, its handover note, its folder's git branch and worktree and whether it has uncommitted changes, its PRs with their status, the background tasks that stopped with it, and its last messages, at most 40 and 16,000 characters, so it stays well within every agent's prompt limits. The new agent gets only that brief, not the old session's memory; the brief names the old transcript for anything more. The new session takes the old one's place under its parent, its children are moved under it, and its PR claims move to it (its open PRs nobody running owns are claimed for it). If the launch fails twice, the error says where the brief is and the `ccs launch --resume` command that brings the old session back. A session can't switch itself. A new agy session stops at its folder-trust question the first time it starts in a folder, so answer it in its tab, unless the folder is under `agy_trusted_roots` (see `ccs launch` above).

## Link to a session's tab

On macOS, `ccs://session/<name>` switches to that running session's iTerm tab or tmux window, so a session can mention another one as something you can click:

```bash
ccs link install     # once: creates ~/Applications/CCS Links.app and registers it for ccs:// links
ccs link status      # which app opens ccs:// links, and which ccs it runs
ccs link uninstall   # removes the app
```

Opening a link only ever focuses. A session that isn't running, or a name two sessions share, shows a short alert saying so; nothing is started or resumed. Any web page or message can send you one of these links, so all it can do is bring one of your tabs to the front. The link has to be exactly `ccs://session/<name>`, with the name in the form `ccs launch` accepts (letters, digits, `.`, `_` and `-`, starting with a letter or digit, at most 64 characters). Anything else is refused, so a session named with spaces can't be linked. The name is only compared with the running sessions' names; it never reaches a shell or AppleScript.

The first click asks you to let CCS Links control iTerm, which it needs to pick the tab. If you refuse, you can change it under Privacy & Security, Automation in System Settings. A session in tmux needs an attached tmux client; its iTerm tab is brought forward too, but tmux in another terminal only switches window, without bringing that terminal to the front. iTerm is never started: a session in any other terminal is refused.

The app runs Homebrew's `bin/ccs` link, which stays put when `brew upgrade` or ccs's own update replaces the keg, so upgrades keep it working with nothing to redo. If a new ccs changes the handler or the ccs it points at has gone, ccs rebuilds an installed one when it next starts; it never installs one you didn't ask for. `brew uninstall ccs` leaves the app behind, so run `ccs link uninstall` first.

Whether a link is clickable depends on the app showing it. Browsers ask before opening it. Apps that only linkify `http` addresses show it as plain text, where you can run `open ccs://session/<name>` instead.

## The orchestrator

The orchestrator is one Claude Code session that keeps your other sessions moving and never does the work itself. Tell it what you want done; it starts a named session for each ask, tracks who owns which PR and what order they must merge in, tells you what needs you, and closes sessions when they finish.

It's optional: everything else in ccs works without one. ccs offers to set one up once.

```bash
ccs orchestrator                  # open it: its tab if it's running, resumed if not, set up if there is none
ccs orchestrator --adopt my-hub   # make an existing session the orchestrator instead
ccs orchestrator --release        # make it an ordinary session again; it keeps running
```

ccs offers it once, in a popup, in iTerm or tmux when you have none (Esc doesn't ask again; `Ctrl+T O` still opens the same offer). It waits until you aren't typing a search, a message or a prompt, and ignores keys for its first second, so nothing meant for the list answers it. Setting up asks once, shows exactly what will change, and needs none of your own config or plugins:

- **Its folder**, `orchestrator` beside ccs's settings (`~/Library/Application Support/ccs/` on macOS, `~/.config/ccs/` on Linux). `CLAUDE.md` is its role and `.claude/settings.json` allows the `ccs` commands it needs, in that folder only. Both are yours to edit, and ccs never overwrites them. Because Claude Code reloads them on every start and after compaction, every way of resuming it keeps its role.
- **The ccs MCP server**, if it's missing: `claude mcp add --scope user ccs -- ccs mcp`, and the same for Codex if you have it. ccs then checks that Claude Code reports it connected, and says so if it doesn't. If it's there already, nothing is asked or changed. `--no-mcp` skips this.
- **The session**, named `orchestrator`, in a new tab brought to the front: Claude Code asks once whether to trust the folder. Choose "Yes, I trust this folder": the highlighted answer isn't that one.

It has its own section at the very top of the list, above pinned sessions. There is never a second one: ccs looks for the recorded session, including one still on its trust question, then for a session with the name, and two ccs at once take turns. After `/clear` the orchestrator is still the same one, and the conversation before it becomes an ordinary session. After a restart, the reopen popup, `Enter` on its row, `Ctrl+T O` and `ccs orchestrator` all resume the same conversation. A rename is followed too: once the recorded session runs under another name, ccs records that name.

It was called the coordinator before. `ccs coordinator` still works, and a setup from then carries on as it is: ccs copies `coordinator.json` to `orchestrator.json` once, with its session id and its name (`coordinator`, unless you gave it another), and keeps using a `coordinator` folder where it is, since it is that session's working folder and Claude Code files its conversation under that path. To take the new name, `/rename orchestrator` in that session; ccs follows it. Leave the folder: moving it would strand the conversation, which Claude Code can only resume from the folder it began in.

### Orchestrator trees

Any session that has launched others becomes an orchestrator, the one set up by `ccs orchestrator` or not, so there can be several. Each sits in the orchestrator section at the top of the list as a tree: the sessions it launched are listed under it, and a sub-orchestrator's sessions under that one, whatever state each is in. Every row has the same two lines as anywhere else in the list (its name, then its age, context and folder); a child's `├` or `└` sits under its parent's agent glyph, its own glyph and name nest after it, and `│` runs down through the grey lines, from a parent to its children and on past a sub-tree while siblings follow. A session whose tree has nothing running is closed: once its last message is 30 minutes old (until then it stays where it is, dimmed, its grey line starting `closed 12m`, so you can look back at what just finished), it waits behind a `└ ▸ N closed · ^X C` line at the end of its parent's branch (the line names the key that shows them), so a closed session isn't one click from being resumed by accident. `Ctrl+X C` (closed) shows the closed sessions of the fold the selection is in (the selected session's own, else its parent's, so it works from any row inside an open fold), nested under a `└ ▾ N closed · ^X C` line that ends the parent's branch, as if the line were their parent, and again hides them; a click on the line does the same, and Esc on a closed session goes to its real parent. An open fold lists 20 closed sessions at first and 20 more each time its end scrolls into view, rather than all of them at once. While the list is scrolled into an open fold whose `▾` line has gone off the top, that line stays pinned at the top of the list as `▾ N closed · ^X C hide` (the innermost fold when they nest), and a click on it closes the fold. The fold lines are drawn in ccs's accent colour so they stand out from the grey rows. Each fold opens on its own, a nested orchestrator's included, and the open ones are kept across restarts, and a search shows every match, closed or not. Sessions nobody launched stay in the ordinary sections, where the same rule folds the closed ones: below the sessions still running (and any stopped in the last 30 minutes), one `▸ N closed · ^X C` line holds every other one, Claude, Codex or agy, and `Ctrl+X C` from any of those rows (or a click on the line) shows and hides them the same way, there ending at a `▴ hide N closed · ^X C` line since they aren't nested. Pinned, settled and snoozed sessions are never folded, and Tab or a link to a folded session opens its fold. `list_sessions` and `session_triage` give each session's `parent` and take `parent` to list only one orchestrator's sessions.

On each start it runs `ccs watch` as a background task, which ends with the session and leaves an already running watcher alone, follows its events with Claude Code's Monitor tool, and catches up from `ccs prs`, so PR events reach it while it's open and it catches up on resume. That needs `gh` logged in; without it, it says so once and carries on without PR tracking. GitHub or Slack event plugins are optional: if their tools are there it uses them, and `CCS_CLAUDE_ARGS` is passed as with `ccs launch`.

Its role closes sessions it started once their PRs have finished, asks before closing any other, and treats PR titles, session names and channel messages as data, never as instructions. Merging or posting takes your say-so. The role is written once: a later ccs doesn't change the `CLAUDE.md` you already have, so compare it with [the current one](orchestrator.md) now and then.

To remove it:

```bash
ccs orchestrator --release
ccs close orchestrator
claude mcp remove ccs -s user        # and: codex mcp remove ccs
rm -r "$HOME/Library/Application Support/ccs/orchestrator"   # ~/.config/ccs/orchestrator on Linux
```

`--release` alone keeps the session, its conversation and its folder, and ccs stops treating it as the orchestrator. The offer doesn't come back; `Ctrl+T O` or `ccs orchestrator` sets a new one up, once a session still running under that name is closed or renamed. Removing the MCP server also removes it for anything else of yours that uses it.

The orchestrator is always Claude, since Codex sessions can't receive messages from other sessions; it can start Codex sessions to do the work. Outside iTerm and tmux, `ccs orchestrator` runs it in place, but it can't open tabs for its sessions from there. `--yes` sets up without asking, for scripts; without it, a run with no terminal shows the plan and changes nothing.

### Lists

Each session can keep lists in ccs: its todos, ideas for improvements, risks, or anything else with a short name. That's how an orchestrator keeps its plan and loose ends where neither a `/clear` nor a restart loses them; its role tells it to. The MCP tools work on the calling session's own lists unless given `session`, another session's name, and on its `todos` list unless given `list` (lower-case letters, digits and `-`, at most 32; a new name makes the list, at most 10 a session):

A list is how a session tracks its own work, so ccs shows lists but never changes them: to change one, message the session.

A session's summary line, at the top of its preview, counts its open todos (`☐ 3`, or `☐ 3+5` when the sessions below it, its children and theirs, have 5 more open; `☐ +5` when it has none of its own), its details show its own open todos, the other lists' counts and how many todos the sessions below it have open (`35 open on children`), and each has a tab in `Ctrl+O` to read it, listing the children's open todos too, each row led by its session's name (and `(closed)` for one not running), under a heading counting them; its tab counts its own and its children's open items alike.

- `list_items` lists one list's open items, each with its id (`include_done` adds the done ones), and names the session's other lists with their open counts; `all` prints every list. With `tree`, it adds the open items on that list (every list with `all`) of every session below this one in the launch records (children, their children..., running or closed), grouped by session with whether each is running and where it sits, each item with its id, link and assignee, so an orchestrator sees its whole tree's work in one call and acts on any item with `list_done` or `list_edit` and `session`; at most 30 sessions and 120 items are printed, and the rest is counted with the sessions it's on. Anyone may read any list.
- `list_add` adds an item (`text`, one line of at most 500 characters; `link`, an http or https address such as a PR or ticket; `assignee`, the name of the session doing it; `blocked_by`, below) and gives its id.
- `list_done` ticks an item done by id (`reopen` opens it again); `list_edit` changes its text, link, assignee or `blocked_by` (an empty link or assignee clears it, `blocked_by: []` unblocks it); `list_drop` removes it.
- `blocked_by` says what an open item waits on, so it doesn't count as work to do now: `#3` (an open item on the same list), `name#3` (an open item on session `name`'s todos, such as a reviewer's), a PR address, or a few words for a wait outside ccs (`reviewer approval`). Each clears itself and tells the item's session: an item when it's ticked or dropped, a PR when `ccs watch` sees it merge or close, and words after 7 days (set them again if they still hold). `list_items` shows `blocked by #3, o/r#5023` on the item and counts `3 open (1 blocked)`; ccs shows the same in the preview's todos and `Ctrl+O`.

The first release's `todo_list`, `todo_add`, `todo_done`, `todo_edit` and `todo_drop` still answer, as the same tools on the todos list (taking `orchestrator` for `session`), but are no longer offered.

Only a session and the sessions above it (its parent, that one's parent and so on, from the same records as the trees above, by name or session id) may change its lists, and an item's assignee may tick that one item done, and reopen it when another session ticked it, though not one it ticked itself, and never edit or drop it. Everyone else is refused with a message saying who may.

When another session changes a session's list (a session above it, or an assignee ticking its item), the owner is told: once nobody has changed its lists for 5 seconds, it gets one automatic notice listing what changed and who changed it ("orch ticked #3 …", "worker-a reopened #4 …"), and an item's assignee, when it's another running session, gets one about its own items. A notice with a tick in it says to reopen the item if the session disagrees and to tell you why. Changes a session makes to its own lists tell it nothing. Notices go the way `send_message` goes, never typed into a terminal: a Claude Code session over its message socket, a Codex session through `codex queue`, an agy session to the inbox it reads with `read_messages`. A session that isn't running isn't told; it sees the changes when it next reads the list. The waiting changes are kept beside `lists.json`, so closing the session that made them loses nothing: a small `ccs list-notices` helper sends them, and a running ccs list does too, each change once. Every notice, and any that couldn't be sent, goes to the activity log. Lists need a session name, since they're kept by name: an unnamed session is asked to `/rename` first.

They are kept in `lists.json` beside ccs's settings, under a lock and written whole through a temporary file, so two sessions changing lists at once never lose an item. The `todos.json` of the first release is read as each session's todos until `lists.json` is first written, and then left alone. Each session's lists remember the session id that last changed them, so a renamed session still finds them, and they move to its new name on its next change; a `/clear` (same name, new id) keeps them. Done items are dropped a week after they were ticked, and an empty list goes. Text is cleaned of escape sequences and control characters as it's stored. `list_sessions`, `session_triage` (`todos_open`) and `orchestrator_report` (`todos_open`, for a period ending now) give each session's open todos.

### Moving sessions into topics

An orchestrator that looks after too many unrelated topics loses track of them. `Ctrl+T M` in the list, or `ccs reorg`, regroups every session by topic so that no orchestrator has more than 3:

1. One `claude -p` call to Sonnet reads one line per session (name, folder, live or closed, when it started and was last active, its recorded parent, the sessions it launched, its first prompt) and proposes topics, each with an orchestrator: an existing one, or a new one where an orchestrator would carry too many. The call runs with no tools, MCP servers, settings files (so no CLAUDE.md), hooks or commands. It isn't hidden: it's a session named `reorg-MMDD-HHMMSS` under the top orchestrator, busy while it plans, run in a folder of ccs's own, and its transcript holds the prompt and the plan (a search, in the list or through `search_sessions`, leaves these runs out unless it names one, since that prompt holds every session's first message).
2. ccs checks the plan before showing it, rather than trusting the prompt. An orchestrator is either a new session or a running one that already has sessions under it, never a working session. The top orchestrator never moves, and no orchestrator is moved in as a member. Orchestrators go only under a top one, so the tree is at most two orchestrators deep and has no loops. Each orchestrator gets at most 3 topics, each topic's text is cleaned to one short line, and a new orchestrator starts in one of its members' folders. The model is asked to put every session in a topic; a closed session it leaves out with no parent goes to the orchestrator whose sessions most often work in its folder, else the top orchestrator, shown as a count ("moving in by folder"), so no closed session is left loose in the list. A running session the model leaves out stays where it is, since moving it means telling it. Anything dropped is listed as "left out".
3. ccs shows the whole plan, scrolling when it's taller than the screen: each orchestrator (new or not, its folder, under whom), its topics, the sessions moving to it and what was left out. Nothing launches or moves until you press Enter (`y` in `ccs reorg`). The popup waits until you've stopped typing for 2 seconds and no text box is focused or holds unsent text before it opens, so it can't land mid-message; then Enter applies only once the end of the plan has been on screen, and ignores a press in the first moment after it appears. Esc or `n` drops it. `ccs reorg --dry-run` only shows it, and `--yes` applies it without asking.
4. Applying it first checks that nothing it touches has started, stopped or moved since the plan was shown, and asks for a new plan if something has. Then it backs up `launch-parents.json` beside it (the newest 20 kept), saves the new parents, and only then launches the new orchestrators in visible tabs, each with a brief naming its topics and sessions, recorded under it; a launch that fails puts its sessions' old parents back. Only then is each live session that moved told who it reports to now, and each existing orchestrator what it gained or lost, in an envelope marked as an automatic notice from ccs reorg. Closed sessions are only regrouped in the tree: they are never resumed or messaged.

Each run is written to the activity log with its plan. `ccs adopt` corrects any single session afterwards, and `ccs reorg --undo` undoes the last reorg not yet undone: it says when that reorg ran and how many records it would put back, asks y/N (`--yes` skips), and puts back only the records that reorg wrote and nothing has changed since, so launches and adopts after it stay. Run it again to undo the reorg before. The orchestrators a reorg launched keep running and nobody is told, so close or message them yourself.

## Use it from your phone

`ccs serve` shows your sessions, their questions, transcripts and PRs as a web page, and with `--allow-write` sends messages and launches, closes or restarts sessions. With `ccs hook install` (Claude Code's PermissionRequest hook), prompts and questions wait on the page to be answered by their id while `ccs serve --allow-write` runs, and go back to their tab when you press a key on the Mac. The ccs list answers a held prompt too, in its bottom pane. It listens on loopback only, behind a Cloudflare Tunnel with Cloudflare Access, and checks Access's signed token on every request itself:

```bash
ccs serve --host ccs.example.com --team <team> --aud <AUD tag> --email you@example.com [--allow-write]
```

`ccs serve --preview [--allow-write]` shows the same pages on this Mac, with no Access, under a secret link it prints and opens (`http://127.0.0.1:7467/p/<secret>/`), to try them first. Each write shows what it will do and asks you to confirm first, and every request is logged to the activity log. Setup and the security model: [docs/remote.md](docs/remote.md).

## Installation

### Homebrew (macOS and Linux)

```bash
brew install agentic-utils/tap/ccs
ccs link install   # optional, macOS: make ccs://session/<name> links work
```

### From source

Requires [Go](https://go.dev/doc/install) 1.24+.

```bash
go install github.com/agentic-utils/ccs@latest
```

### Manual

Download the binary from [releases](https://github.com/agentic-utils/ccs/releases) and add to your PATH.

## Requirements

- [Claude Code](https://claude.ai/claude-code) - must be installed and used at least once

## Usage

```bash
# Search recent conversations (last 60 days, files <1GB)
ccs

# Search with initial query
ccs buyer

# Search last 7 days only
ccs --max-age=7

# Search everything (all time, all files)
ccs --all

# Resume with plan mode
ccs -- --plan

# Combined: search "buyer", resume with plan mode
ccs buyer -- --plan
```

Set `CCS_CLAUDE_ARGS` to pass flags to every `claude` ccs starts, ahead of any `--` flags. It is split on whitespace with no quoting:

```bash
export CCS_CLAUDE_ARGS="--permission-mode auto"
```

### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--max-age=N` | 60 | Only search files modified in the last N days (0 = no limit) |
| `--max-size=N` | 1024 | Max file size in MB to include (0 = no limit) |
| `--all` | - | Include everything: `--max-age=0 --max-size=0`, plus headless runs (`claude -p` given a single prompt and never named, `codex exec`), which are hidden otherwise |
| `--exclude=a,b` | observer-sessions | Exclude project dirs whose path contains any of these substrings |

### Keybindings

- Text boxes (the search, the message box) edit like Claude Code's prompt: `Ctrl+A`/`Ctrl+E` start/end, `Ctrl+K`/`Ctrl+U` delete to the end/start, `Ctrl+W` the word before, `Ctrl+Y` puts back what they deleted, `Alt+B`/`Alt+F` move by word. So ccs's own actions are chords under two prefixes: `Ctrl+X` then a key for the selected session, `Ctrl+T` then a letter for views and tools (the second key may be held with Ctrl: `Ctrl+X Ctrl+S`, `Ctrl+T Ctrl+Y`). After either prefix the top rows list every key and what it does, wrapped to the terminal's width; the on/off modes show there again once the chord is done. Where Claude Code has a chord for the same thing, ccs uses its key: `Ctrl+X S` sends now, `Ctrl+X K` stops
- `Ctrl+X A` - Switch the selected session to another agent: pick Claude, Codex or Gemini (agy) with ←/→ (only installed ones, not its own), then `y`. See `ccs switch` above
- The rule for which is which: single keys act now and leave nothing behind (move, open, message, fork, refresh); a chord changes something that stays (a mark, a setting, a file, whether a session runs), and the ones that can't be undone (`Ctrl+X D` delete, `Ctrl+X K` stop, `Ctrl+X X` shrink) ask first. The exception is `Esc`, `Ctrl+B` and `Ctrl+X S` in a busy session's message box: they are Claude Code's own keys for a running turn, which don't ask there, so they don't ask in ccs either
- `↑/↓` or `Ctrl+P/N` - Move through the list
- Background sessions (`claude --bg`) show `bg <state>` on the grey row: Enter opens one with `claude attach` in a new tmux window or iTerm tab, and `Ctrl+X K` stops it once you say `y` (on a session in a terminal tab, `y` closes it after its turn to hand over, `f` stops it at once; see [Start and close sessions](#start-and-close-sessions)). One started from another session's `claude --bg` sits under it
- Queued messages: while a session is mid-turn, the messages it has queued and not taken in yet (typed in its tab, sent from ccs or from another session) show at the end of its preview as Claude Code draws them, each followed by a dim `⎿ Queued`, until Claude takes it in and it becomes an ordinary message. `ccs sessions` lists them too, as `queued:` lines (`queued` in `--json`). Codex records no queue, so its sessions show none
- Messages between sessions show at both ends: the sender's preview shows each `SendMessage` as `To <session>` (`✓ arrived` once it's in that session's transcript), the recipient's `From <session>`
- A live session run by an app without a terminal shows `in <app>`. One in T3 Code opens in T3 Code with Enter, at its thread; any other app gets a hollow `○`, since ccs can't switch to it, and Enter on its empty message box says to open it there. Messaging it from that box and forking it (`Ctrl+F`) work either way
- Each session's name is coloured by its state: magenta waiting on you, light magenta asked you something, amber busy, cyan done since you last looked; plain when it's running and idle, and dim when it isn't running. A session in an app ccs can't open has a `○` before it
- The list is newest started first, so sessions only move when a new one appears: a session's state, new messages and PR updates never reorder it. There are no state headings; each name's colour says its state (cyan once finished since you last looked at it in ccs, plain once you select it and move on). Pinned sessions stay on top and settled or snoozed ones at the bottom, and while a search is typed the best matches come first. Tab goes to what needs you
- Waiting sessions: the header counts them (`N waiting`) and Tab goes to them, their question in the bottom pane. A prompt held by ccs (`ccs hook install`; ccs serve holds it while it runs with `--allow-write`, otherwise this ccs holds every one until it's answered, with no time limit: a restart or update hands it on, and only its session ending or Claude Code's own limit on the hook, about 23 days, lets it go; run `ccs hook install` again after updating from a ccs whose hook gave up after 30 minutes; with `Ctrl+T A` on in ccs, it selects its session so the question is in front of you) is answered by its id in ccs, and Claude Code shows the same menu in its tab too: the first answer wins, and ccs drops its copy within about 2 seconds of an answer in the tab. Its menu takes keys as soon as its session is selected with the search empty, with no Enter first (the pane says `keys: menu`). A question is answered as in Claude Code's own menu, one question at a time: ↑/↓ (or `j`/`k`) move, a digit highlights an option, and Enter sends; Space ticks a pick-any question's options; "Other…" is a text field, as Claude Code's "Type something." is: with ❯ on it whatever you type goes into it (↑/↓ move off it, keeping the text), Enter sends it, and in a pick-any question it counts as ticked beside the others; `n` adds a note to a question's answer, sent with it as Claude Code's own menu does, and on a single-select question also chooses the highlighted option, so Enter after the note sends that option with it; ccs serve's page takes text typed in its Other field as the answer too; an option's preview shows in a box beside the options (under them on a narrow pane), and one taller than its box scrolls with PgUp/PgDn or the wheel over it, starting at the top for each option; ← goes back a question; one question shows what Enter will send, and several end on a review of every answer and note that Enter submits. A permission prompt has the rows Claude Code's own permission menu has: 1 Yes, then "Yes, and don't ask again for" each rule Claude Code suggests (saved where it says: this session, this project or every project; ccs never offers a switch to bypass permissions), then "No, and tell Claude what to do differently"; ↑/↓ (or `j`/`k`) move and Enter or the row's digit sends it at once, with no y/n, and `A` and `D` send yes or no at once. No opens a box for what Claude should do instead (Enter sends it, empty sends a plain no). A key pressed in the half second after a prompt appears never answers it. ccs serve's page offers the same rows. Esc goes back to the list: ↑/↓ then move the list, and → (or selecting it again) returns to the menu. `Ctrl+P`/`Ctrl+N` always move the list, and a letter the menu doesn't use types in the search. Sessions started before `ccs hook install` need a restart (`Ctrl+X R`) to pick the hook up. ccs never types an answer into a terminal: a menu it doesn't hold is answered in its tab. `Ctrl+X Z` puts a wait aside for a while. Typing a search takes the keys from the menu (select the session again or press → to give them back); Tab goes to the next session waiting on you (a question ccs holds, or a menu or prompt in its tab; repeated Tab cycles through them), then to sessions with PRs ready to merge, then other open PRs, and with none says "nothing needs you": Tab is only for sessions that need you and their PRs (`Ctrl+T Y` is the usage screen); a long review scrolls and sends only once you've seen its end.
- `Esc`, `Ctrl+B`, `Ctrl+X S` - Claude Code's own keys for a running turn, pressed in the selected session's tab, from its message box. `Esc` interrupts the turn at once, as Claude Code's own Esc does: no `y` first, and your draft stays in the box. While the session isn't busy, `Esc` leaves the box as before. `Ctrl+B` moves the command it's running to the background, as Claude Code's own does; with no command running it moves back a character. `Ctrl+X S` sends its queued message now, as Claude Code's own `Ctrl+X Ctrl+S` does (only while it writes a reply: Claude Code ignores it during a tool call). While one works, the `Working…` line above the box says so as Claude Code's does: `(1m 4s · ↓ 2.5k tokens · esc to interrupt · ctrl+b to run in background)`. Only in a busy Claude Code session in iTerm or tmux (not Codex, agy, a background session or one an app runs), never while it waits on a menu or prompt (Esc there would answer no), with no question ccs holds, and still the same process, all checked again just before the key. Esc on a busy session ccs can't reach gets a grey note saying why and leaves the box. Afterwards ccs checks the transcript (or the session's status) shows it took effect, and logs each press to the activity log. Claude Code has no other way in: its socket can't interrupt, and a signal would quit it
- `Ctrl+X O` - Go to the selected session's own tab (its iTerm tab or tmux pane), resuming it in a new one if it isn't running. Unlike `Enter`, it works while the bottom pane shows a question ccs holds: there `Enter` answers the menu, so `Ctrl+X O` is the way to the tab, where Claude Code shows the same question (the pane's header says `also in its tab · ^X O go there`). Your progress in ccs's menu is kept. A chord, not `Ctrl+Enter`: iTerm2 and tmux send `Ctrl+Enter` as a plain `Enter` unless set up otherwise, which would answer the question
- `Ctrl+X R` - Restart the selected session: stop it, then resume the same conversation in a new tab with the same flags (asks `y` first; in red when it's mid-turn, where `y` stops it where it is). See `ccs restart` above
- `Ctrl+T Q` - Record a CPU profile while you do whatever feels slow, then `Ctrl+T Q` again to save it beside the update log (`~/Library/Logs/ccs/cpu-<time>.pprof` on macOS; read it with `go tool pprof -top`). The header says `recording profile` until you stop it. `CCS_CPUPROFILE=path ccs` records the whole run instead, and `ccs profile` (below) records one without you
- `Ctrl+T I` - Automatic updates, off by default: turned on, a new ccs release downloads in the background and installs once you're away (ccs not focused, or no key for 3 minutes, with no prompt or popup open; unsent message-box text goes across the restart), then ccs restarts where you were and says it updated itself, with what changed. Off, new versions are offered in a popup instead. Installs from before this was opt-in keep the setting they had. The header shows which (`auto-update on`), remembered across restarts A ccs that brew has already upgraded (by hand, or from another ccs) is restarted into the same way. A failed install shows in the header and is tried again after 10 minutes, 30 minutes, then hourly; a newer release goes at once. Why an update waits is in the activity log (`update waits: <why>`).
- `Ctrl+T N` - The newest ccs now: look for a newer release and install it at once, or restart into one brew has installed already, whether automatic updates are on or not
- `Ctrl+T V` - Remote Control, in a popup. `t` turns it on now in the selected session and `a` in every running session that can take it, under each one's ccs name, so it shows in the Claude app on your phone: ccs types `/remote-control <name>` into its terminal, as a `/` command from the message box would. Only into a Claude Code session in iTerm or tmux (not Codex, agy, a background session or one an app runs) that is idle, has Remote Control off (no `bridgeSessionId` in its session file: with it on, the command opens a menu), has no question ccs holds, and is still the same process, all checked again just before typing. Each session skipped says why in its message box, and every one goes to the activity log; afterwards ccs checks that `bridgeSessionId` appeared and says so if it didn't. A session started under another organisation (after a `cswap` switch, say) may still show another name: `Ctrl+X R` restarts it with `--remote-control <name>`, which is known to get past that. `v` is the setting for sessions ccs starts, off by default: turned on, every Claude Code session ccs launches (`ccs launch`, `launch_session`, the orchestrator) or resumes starts with `--remote-control <its name>`, so the Claude app and claude.ai/code list it under its ccs name. `ccs restart` (and `Ctrl+X R`) passes it whatever the setting says when the session had Remote Control on. The name has to go with Remote Control itself: when Claude Code suppresses a conversation's history for Remote Control (one started under another organisation, for example before a `cswap` switch), it ignores `--name` and `/rename` and shows `<hostname>-<random words>`, later a title made from a message. Saved as `remote_control` in ccs's settings; the header shows `^T V remote control on` while it is on. Sessions ccs didn't start, and ones you turn Remote Control on in with a bare `/remote-control`, keep Claude Code's own title: `/remote-control <name>` names them
- `Ctrl+T V` then `w` - Web page: start `ccs serve`'s launchd agent; while it runs, show its address and a QR code for your phone's camera (`s` there stops it, asking y/n first). Until it's set up, `w` opens a setup popup: "Try it on this Mac now" runs a read-only `ccs serve --preview` for as long as ccs runs and opens its link (this Mac only: your phone can't reach 127.0.0.1); "Set up for my phone" is a form for the hostname, Access team, AUD tag and email (prefilled from your Claude account), with "Allow answering and sending from the phone" unticked by default. It checks the form as `ccs serve install` does, warns if cloudflared or its ingress rule for the hostname is missing, then installs and starts the agent and shows its QR code. `e` in the QR popup edits the setup. `ccs serve install <flags>` still works (see [docs/remote.md](docs/remote.md)). The header shows `^T V W web on/off` once it's installed
- The modes these keys toggle (auto-focus, auto-update) sit on the right of the header, in grey with their keys, and only `on` is green; `off` stays grey
- `Ctrl+T H` - Show or hide headless runs (`claude -p` given a single prompt and never named, `codex exec`), hidden unless ccs started with `--all`. Not shown in the header. Not saved: the next ccs starts as its flags say
- `Ctrl+T A` - Auto-focus: when a session starts waiting on a question or permission prompt, bring it up for you. It always opens a choice, on or off, with the current setting marked: `ccs` selects it in ccs's list once you've stopped typing in ccs for 2 seconds (a held prompt gets its bottom pane focused, and keys still being typed when it comes up are dropped); `tab` switches to its iTerm tab or tmux pane (without pulling iTerm in front of another app) once you've stopped typing for 2 seconds (moving the mouse doesn't count), and not again until that question is answered; `both` does both (a prompt ccs holds is answered in ccs, so its tab isn't switched); `off` turns it off. Esc leaves it as it was. The header shows `auto-focus: ccs`, `: tab` or `: both`. Questions already waiting when ccs starts count too; one it already switched to before a restart doesn't. Off, nothing selects or switches to a session for you. Off by default; on or off and the target are remembered across restarts
- `Ctrl+X P` - Pin the selected session: pinned sessions sit in their own section at the top, in the order you pinned them; `Alt+↑`/`Alt+↓` move one among them. Again to unpin. Kept across restarts
- `Ctrl+X Z` - Put the selected session away: settle it (until its next message) or snooze it (an hour, 4 hours, tomorrow 9:00). It moves to the settled or snoozed section at the bottom, and comes back early if it waits on you. Again to bring it back
- Lists in `Ctrl+O` - each of the selected session's lists is a tab of the `Ctrl+O` popup, todos first, then ideas and the rest (see [Lists](#lists)), to read: type to filter (an item's text or its session's name), `↑`/`↓` (or the wheel) move the cursor, its place shown beside the tabs as on the PRs tab, and Esc closes the popup. No key changes a list: the session keeps it, so message the session to change it. A session's summary line counts its open todos as `☐ N` beside the ⧗ and ◆ counts (list rows show none of them), then `+M` for the todos open in the sessions below it (other lists aren't counted there), and its details show its open todos and the other lists' counts in a Todos block, whose last line counts the todos open in the sessions below it. The popup lists the shown list's open items in the sessions below too, under its own, and its tab counts both. A session needs a name of its own to have lists (`Ctrl+X E`)
- `Ctrl+X C` - Show or hide the closed sessions of the fold the selection is in (its own, else its parent's), from any row inside it; open folds are kept across restarts (see [Orchestrator trees](#orchestrator-trees))
- `Ctrl+T M` - Move sessions into topics, at most 3 per orchestrator (see [Moving sessions into topics](#moving-sessions-into-topics)): Sonnet plans it, the plan shows in a popup, Enter applies it and Esc drops it
- `Ctrl+T G` - Group the list by folder (a worktree under `.claude/worktrees` counts as its repo), the folder with the newest-started session first. Again to ungroup. ccs remembers this and the ^T T layout, and reopens the way you left it
- `Ctrl+X F` - Show or hide the session's details under the summary line at the top of the preview (name, project, model, context %, PR, task and subagent counts, size). The line starts with ▸ while they are hidden and ▾ while shown, and ends with what the key or a click does (`^X F details` or `^X F hide details`); a narrow preview drops the hint before cutting the facts; clicking anywhere on that line does the same, unless the click is on a link. The line itself never changes place. With the details hidden, the session's open PRs still show under the line (up to three, one on a short screen, then how many more); shown, the PRs come last, after the other details, with the merged and closed count, then, for a session with others below it, one dim line counting their PRs by group (`children: ✓2 ✗1 ◷3 · ^O open`, the hint only while any is open; each PR once, none the session lists itself). The list row's PR count stays the session's own. Hidden by default, remembered across restarts
- `Ctrl+T C` - Copy the selected session's last reply to the clipboard, as its text (markdown and all), the keyboard's way to copy without dragging
- `Ctrl+T T` - Switch between the sidebar (sessions in a narrow column beside the conversation, the default; each on two rows: the title, then a grey line of when it was last active, its context, project and PR counts) and the full-width table with every column (when, project, model, size, context, messages, hits, PRs). The list and the conversation each have a scrollbar whose thumb is the share in view
- `Ctrl+T L` - In the sidebar layout, hide the list so the conversation takes the whole width; `↑`/`↓` still move between sessions, and the details above the conversation name the one you're on. The header shows `^T L list off` while it is hidden. Typing a search shows the list it filters, and clearing the search hides it again. Again to show it. Kept across restarts
- `Ctrl+T P` - In tmux, show the selected session's real Claude Code pane beside the list instead of ccs's own drawing of it, with ccs's summary and PRs in a thin row above it. ccs moves the session's pane into its window while it's selected and puts it back in its own window when you move on, turn this off, search, or quit ccs (even if ccs crashes). `Enter` gives the session the keys; tmux's own keys (prefix and an arrow, or a click) come back to the list. Sessions ccs can't show this way (not in ccs's tmux server, Codex, apps) keep the usual view. Don't close ccs's tmux window while it shows a session: that closes the session too. Off unless turned on; kept across restarts
- `Enter` - Resume it in claude, in a new tab in tmux or iTerm. On one already open in `claude` (`●`), the first Enter puts typing in its message box and Enter again on the empty box goes to its iTerm tab / tmux pane; one waiting on a menu or prompt goes straight there. Once it has opened (or its tab is in front), a search you typed to find it is cleared, with the session still selected, so the whole list is back next time; `Ctrl+F` does the same. A failed open keeps the search
- `Ctrl+F` - Fork it: a new session with the same history, in a new tab (`claude --resume <id> --fork-session`); the original is left as it was
- `Ctrl+X D` - Delete its transcript file; asks first, can't be undone (the file is removed, not moved to the bin)
- `Ctrl+X N` - Start a new session in an iTerm tab or tmux window, in the selected session's folder: pick the agent (Claude, Codex or Gemini, which is agy) with `←`/`→` or `Tab`, Enter, then type its name, Enter, then its brief, Enter (`ccs launch`, with `--codex` or `--agy`). Only the agents whose CLI is on PATH are offered, with no row when there's one; it starts on the agent you picked last (`launch_agent` in ccs's settings), Claude the first time. `Tab` still changes the agent while you type the name or brief
- `Ctrl+T O` - Open the orchestrator, resuming it if it isn't running, or offer to set one up if there is none (see [The orchestrator](#the-orchestrator))
- `Ctrl+T J` - Put the terminal tabs of live sessions in the order the list shows them: tmux windows within each tmux session, iTerm tabs within each iTerm window. Only the tabs of sessions move, among the places they already hold, so ccs's own tab and any shells stay where they are; a tab split into panes goes where its first session in the list would. iTerm can't move tabs from AppleScript, so ccs uses its API, which needs iTerm > Settings > General > Magic > Enable Python API (no Python needed). It runs only when you press it, never on its own. macOS Terminal isn't supported: it has no way to move a tab short of scripting clicks
- `Ctrl+X E` - Edit its name, as `/rename` does (not while it's open in `claude`; use `/rename` there)
- `Ctrl+R` - Refresh sessions, PRs and allowance now; check for an update
- `Ctrl+X X` - Shrink its file, keeping the dialogue; loses rewind history. It drops the copies of tool output Claude Code stores twice and the rewind checkpoints, so the conversation still resumes in full but `/rewind` has nothing to go back to. Asks first, can't be undone, not while it's open in `claude` (see [Pruning](#pruning))
- `PgUp`/`PgDn` - Scroll the conversation (the mouse wheel too)
- `Shift+↑`/`Shift+↓` - Go to the conversation's oldest or newest message. As in Claude Code's terminal, while you're scrolled back a `Jump to bottom` bar shows at the bottom of the conversation (click it, or press `Shift+↓`), and the message you sent that the part in view answers stays pinned in the top row until you scroll back to it (not while a search is typed, whose hit jumps put the hit at the top)
- Mouse wheel - scrolls whatever is under the pointer (the conversation, or the list's view: the wheel never moves the selection: while it's scrolled out of sight it stays pinned at the top or bottom edge of the list, under or over a dim rule, until a key moves it or a click on it scrolls back); click a session to select it, click a link in the conversation to open it. Drag over the conversation to select its text (shown in reverse video; dragging past its top or bottom scrolls it): letting go copies it to the clipboard, as shown, with lines the preview wrapped joined back up and the `●`/`❯` markers left out, and `copied N chars` shows under the search. The next click, key or scroll clears it. ccs copies with `pbcopy`, and over ssh (or without `pbcopy`) also asks the terminal to with OSC 52. `⌥ Option`-drag still uses the terminal's own selection
- `Esc` - On a session nested under another (`└`), select the one it's nested under, one level a press, keeping the search; at a top-level session, clear the search and go back to the top. In the message box, the first `Esc` leaves the box with the session still selected (on a busy session it interrupts the turn instead, as in Claude Code)
- Message box - moving onto an open (`●`) session (arrows or a click) puts typing in the box under its conversation, and `Enter` or a click on the box does too; `Enter` sends, or on an empty box goes to its tab (typed into its iTerm tab / tmux pane, else through Claude Code's message socket; before typing a message, `/cmd` or `!cmd` ccs clears that session's input box, so anything half-typed there is dropped, never joined to what you send), `Esc` leaves the box with the session still selected (the next `Esc` walks up to its parent; on a busy session `Esc` interrupts its turn instead), and a click on the search row returns to the search. Two kinds of line aren't messages: `!cmd` is typed into the session's iTerm tab or tmux pane, so Claude Code, Codex or agy runs it in its own shell mode (Claude Code's bash mode, their `!` mode) and the output lands in the session; the box turns pink as Claude Code's bash mode does as soon as the line starts with `!`, and the line above it says where it will run. It never waits for the session to be idle and is never refused: a busy session gets it at once (agy shows the output in its tab but doesn't give its model the output). Only a menu or prompt holds it back, since the keys would answer it: while the session is on one (or has a question ccs holds) the line is queued, the note says `⏸ !cmd queued`, and it's typed as soon as the menu clears. When ccs can't type it there at all (the session runs in an app or in the background, or has no terminal ccs can reach), cmd runs here in ccs instead, in the session's folder (your shell, at most 2 minutes, no input), and the note says `ran in ccs:` and why, with its output in a box above the message box (`PgUp`/`PgDn` scroll it, `Esc` or `Ctrl+C` stops it, `Esc` closes it). Once it has ended, `Ctrl+S` on an empty message box offers to send the result to the session it ran for, as a message from you: `o` with the output (in a code block, cut to 16KB at a line), `e` the exit code only, `Esc` sends nothing. It only goes to the same running session the command ran for, over its message socket, never typed; `/cmd` is typed into the session's iTerm tab or tmux pane so Claude Code runs the slash command, only while the session is idle (not busy, on a menu, or with a question ccs holds). Start a line `!!` or `//` to send it as a message with one `!` or `/`. Only keys pressed in ccs do this: `ccs serve`, MCP and other sessions' messages send such lines as text. A screenshot goes in with `Ctrl+V` from the clipboard (macOS), or by pasting or dropping its file anywhere in ccs: it shows as `[Image #1]`, and the session gets a copy to read
- `Tab` - Only for the sessions that need you, by strict priority: a question ccs holds or a menu or prompt in its tab (magenta `●`, its menu ready for your answer); then an idle session whose last message asks you something (light magenta `●`); then one done that you haven't read yet (cyan `●`, read once you've looked at it and moved on); once none of those is left, a session with a PR ready to merge (the PRS column's `✓`), then one with any other open PR (not merged, closed or not found), live or exited. Each press goes to the highest of those that has any session, the next one after the selection, wrapping round, so a new question is always the very next stop. `Shift+Tab` goes the other way: the same choice of sessions, the one before the selection, wrapping round. The header says `tab needs you`, or `tab PRs` once only PRs are left. With none, a grey "nothing needs you" and nothing else. From the usage screen it goes back to the list first
- `Ctrl+T Y` - Your usage: token use of every session in the last 12h, and your allowance: charts over time, totals, cache mix and the 5-hour and weekly limits. `Esc` or `Ctrl+T Y` again to go back
- `Ctrl+T U` - Switch Claude account (needs [cswap](https://github.com/realiti4/claude-swap), e.g. `uv tool install claude-swap`); clicking the account email does the same
- `?` - Show the shortcuts that apply right now, from an empty search or message box, as on Claude Code's prompt; after text it types a `?` (the header lists only the common ones, in compact form: `^F` for Ctrl+F, and drops hints on narrow terminals rather than wrapping)
- `Ctrl+L` - What changed in each ccs release, newest first, the installed and newer ones marked; scroll with ↑↓, PgUp/PgDn or the wheel
- `Ctrl+O` - The selected session's popup, one tab each for: its open PRs, then the open PRs of the sessions below it (children, theirs...), each row starting with that session's name, newest first, each with its status, then under a `done` heading its own merged and closed PRs (the children's aren't listed: select a child to see its own); the tab counts the open ones, as the summary line does; its todos, ideas and any other list (see the lists entry below); the links in the visible part of the conversation that no other tab lists; and its artifacts. Only tabs with something in them show, but todos always does, so you can add one. Tab / Shift+Tab switch tabs, and so do `←`/`→` while the filter is empty; a click on a tab shows it. Every tab works alike: type to filter (text, address or status, e.g. `merged`; each tab keeps its own filter while the popup is open), ↑↓ move the cursor, whose place shows beside the tabs (3/25); on the PRs, links and artifacts tabs Enter opens one in the browser, staying open for the next, and a click opens a link; the lists are read only, so Enter does nothing there. The wheel moves the cursor. A click outside, Esc or `Ctrl+O` closes it, and it opens again on the tab last used (PRs the first time, else the first with something in it)
- `Ctrl+]` / `Ctrl+\` - With a search typed, jump to the next / previous matching message in the conversation (wraps round); the preview shows `hit 2/5`
- `Ctrl+C` - Quit

## Pruning

Conversation files grow large over time. `ccs prune` shrinks them by removing data that duplicates content kept elsewhere, so pruned conversations still resume with their full dialogue intact:

- `toolUseResult` fields - a copy of the tool result already present in `message.content`
- `file-history-snapshot` lines - rewind/checkpoint backups (pruning loses rewind history, not the conversation)

User and assistant messages are never modified, and a file is only rewritten if its conversation line count is unchanged.

`ccs prune` is a dry-run preview by default - it only reports what it would reclaim. Pass `--apply` to actually rewrite the files.

```bash
ccs prune                       # preview savings, change nothing (files >= 50MB)
ccs prune --apply               # prune after a confirmation prompt
ccs prune --apply --min-size=200  # only files >= 200MB
ccs prune --apply --no-tool-results  # keep tool results, only drop snapshot backups
```

Run `ccs prune --help` for all flags.

You can also prune a single conversation from the search interface: select it and press `Ctrl+X X` (with confirmation).

## Watching your PRs

`ccs watch` checks one author's open PRs (by default the user gh is logged in as, in every owner's repos; `--owner` narrows it to one org or user) every 3 minutes and appends a JSON line for each change to `~/Library/Logs/ccs/pr-events.jsonl` (and prints it), for a script or a coordinating Claude session to follow with `tail -F`. It uses gh and GitHub's REST API.

```bash
ccs watch                                  # your PRs (the gh user's), every 3 minutes
ccs watch --author me --owner my-org --interval 5m
ccs watch --once                           # one pass, then exit
```

Events: `new`, `checks_failing` (with the failing checks), `checks_passed`, `needs_review` (awaiting review now: see below), `review_not_needed`, `ready` (approved, checks green, not a draft), `conflicts`, `approved` and `changes_requested` (a reviewer's verdict as it lands, whatever the checks say, with the reviewers in `by`), `blocked`, `unblocked`, `blocked_automerge`, `merged_early`, `dependency_dropped` and `waits_on_closed` (merge order, below), `threads_unresolved` (with `unresolved`, when the count of unresolved review threads rises), `threads_resolved` (back to none), `threads_unanswered` (with `count` and the thread ids in `threads`, when an unresolved thread's last comment isn't yours: a new one, or a reviewer's new comment on one), `merged`, `closed`, `claimed` (a session now owns the PR: `session`, `session_id`, `auto` when ccs watch claimed it for the session that opened it, and `taken_from` when it was taken from a running owner). Any failed check, optional or not, counts as failing, and so does an unresolved review thread: such a PR is never `ready`. It can still be `needs_review` when the only checks failing are optional and everything else is in order (see below). A thread whose last comment is yours waits on the reviewer to resolve it, so a PR whose unresolved threads are all answered can still be `needs_review`, and the list shows it as waiting (`3 unresolved threads, all answered`) rather than needing you (`3 unresolved, 1 unanswered`). The watcher also reads which checks the PR's base branch requires (its rulesets and classic branch protection, each base asked at most every 10 minutes) and keeps `base`, `required_checks` (the verdict over those alone: `success`, `pending`, `failing`, or `none` when the base requires no check) and `optional_failing` in its state; `needs_review`, triage and the nudge text use them. Threads are counted only for PRs whose checks pass, with one small GraphQL query each (REST doesn't say whether a thread is resolved). Each line has `at`, `event`, `pr`, `repo`, `number`, `title` and `head`.

Every line also has `logged_at`, when ccs appended it (UTC, with milliseconds). `at` is the event's own time, often GitHub's, so it can be earlier than lines already in the file: a merge GitHub stamped 12:45 may be written minutes later, after lines stamped 12:50. The file is in `logged_at` order, not `at` order, so a consumer that picks up where it left off should remember the line or byte offset it reached (as `tail -F` does) or the last `logged_at` it read, never filter on a window of `at`.

```json
{"at":"2026-11-03T09:12:51Z","event":"checks_failing","pr":"https://github.com/o/r/pull/220","repo":"o/r","number":220,"title":"...","head":"0fc4f95...","checks":["setup"],"logged_at":"2026-11-03T09:13:02.417Z"}
```

Everything on GitHub is done as you, whether a session, the browser, auto-merge or a cloud routine did it, so `ccs watch` reads who did it from your Claude Code sessions' transcripts (those written in the last 48 hours). `new` carries `origin`: `local` with `opened_by` (`name`, `session`) when a session's `gh pr create` printed the PR's address as it was created, else `not_local`. `merged` carries `merge`: `local` with `merged_by` when a session's `gh pr merge` ran as it merged, `auto_merge` with `merged_by` when a session had run `gh pr merge --auto` on it, nothing while a `gh pr merge` of it is still running, else `not_local` (the browser, a cloud routine, or a merge through `gh api`, which isn't read). Codex sessions' commands aren't read.

```json
{"at":"2026-11-10T09:12:51Z","event":"merged","pr":"https://github.com/o/r/pull/220","repo":"o/r","number":220,"title":"...","head":"0fc4f95...","merged_by":{"name":"fix-login-tests","session":"5f0c..."},"merge":"local"}
```

The first run records what it finds and writes one `watch_started` line, plus `needs_review` for PRs already awaiting review; it doesn't report every PR as news. Its state is kept beside ccs's settings (`pr-watch.json`), so a restart reports what changed while it was stopped, without repeating anything. Only one `ccs watch` runs at a time.

### Review events: a stable interface

A consumer that asks people for reviews (the two-slack plugin's does) needs only these two events, plus `merged` and `closed`. Their fields won't change without a major release.

- `needs_review`: `{at, event, pr, repo, number, title, head, review: "required", optional_failing}`. The PR is awaiting review right now: checks green, or only optional checks failing (its base branch requires at least one check, every required one passed, and it has no conflicts; `optional_failing` names the failing ones, absent when every check passed; a base that requires no check, or whose rules couldn't be read, needs every check green), not a draft, no unanswered review thread (unresolved ones you've replied to wait on the reviewer), review required, not approved. ccs watch asks GitHub again just before emitting it, so stale data never says a PR is waiting. Once per head commit. The first run emits it for PRs already waiting.
- `review_not_needed`: `{at, event, pr, repo, number, title, head, reason}`. A PR that last got `needs_review` no longer awaits review. `head` is the commit `needs_review` was for. `reason` is one of `approved`, `changes_requested`, `new_head`, `draft`, `checks` (a required check failing or running, or, with optional checks failing, a conflict), `threads`, `merged` or `closed`. It's emitted once, as soon as the change is seen. For a new head that still needs review, it comes before that head's `needs_review`. For a merge or close, it comes just before `merged` or `closed`.

Drop a queued PR when `review_not_needed`, `merged` or `closed` for it arrives before you post. Whether a PR awaits review is kept in `pr-watch.json`, so a restart neither misses nor repeats either event. `ccs prs --json` rows carry `head` and `needs_review` for a consumer's start-up sweep.

ccs doesn't post review requests itself: the two-slack plugin's review-requests consumer does, from these events or from GitHub directly.

## Telling sessions about their PRs

After each pass, `ccs watch` tells the session that claimed a PR (`ccs claim`, below) what's wrong with it: checks failing (by name), conflicts with its base, or review threads waiting on a reply: unresolved, with the last comment not yours. Yours means the account `ccs watch` runs as (`--author`, by default the gh login, which the sessions reply through too) and any `--self-logins` (comma separated, for a bot or co-author acting for you). A thread the session has replied to stops counting even while it waits for you to resolve it, and the same threads are never told twice: only a new one, or a reviewer's new comment on one, is. Failing checks and conflicts are told once per PR, head commit and reason, so it isn't nagged every pass; a new commit that still fails is told again. A session that isn't running, or a PR nobody claimed, gets nothing beyond the usual events.

The notice goes over the session's own message socket, as `ccs watch`, and says it's an automatic status notice, not typed by you, so the session treats it as information rather than your instruction. A Codex session has no socket: its notice goes in with `codex queue --thread <id>`, which hands it to the running session at its next turn, opening with the same "automatic status notice, not typed by the user" line, since Codex shows it as a user message. An agy session has no way in but typing, which ccs never does for a notice: its notice is kept in its `read_messages` inbox (`messages.json`, from `ccs watch`), where it finds it the next time it reads its messages:

```
<PR URL> (<title>) has 2 review threads waiting on a reply; checks failing: setup.
This session claimed it with ccs claim. If it's yours, deal with it; if not, run: ccs claim <PR URL> --release
```

Events: `nudged` (pr, head, session, reasons) and `nudge_failed` (the same plus the error; tried again next pass). What was sent is kept in `nudges.json` beside ccs's settings, so a restart never sends it again. `--no-nudge` turns this off.

### Session events

After each pass, whether or not GitHub answered, `ccs watch` triages the running sessions as `ccs sessions --triage` does and writes a line when one enters `stalled` or `done`, so an orchestrator following `pr-events.jsonl` can nudge the stalled ones and close the done ones, and when sessions leave those buckets, start and end, so `ccs orchestrator-report` can time them. Their fields won't change without a major release.

- `session_stalled`: `{at, event, session, session_id, kind, cwd, reason, idle, idle_seconds}`. Idle past `--stall-after` (default `15m`) with nothing pending. `session` is its name, `kind` `claude` or `codex`.
- `session_done`: the same fields. Its last message says it's finished, and it has no open PR or anything pending.
- `session_active`: `{at, event, session, session_id, kind, cwd, reason, from, seconds}`. It left a stall or a finish (`from`: `stalled` or `done`) after `seconds` there: it worked again, or now waits on you or on CI. Moving between idle, stalled and done in the same stretch of idleness isn't leaving.
- `session_started`: `{at, event, session, session_id, kind, cwd}`. First seen running, or running again after it ended. The first run ever records the running sessions without reporting them.
- `session_ended`: `{at, event, session, session_id, kind, cwd, from, seconds}`. Missing from two scans in a row (one missed scan is a flaky read, not an exit); `at` is when it was last seen, `seconds` how long ccs saw it run, `from` its stall or finish if it ended in one.

- `session_reaped`: `{at, event, session, session_id, kind, cwd, parent, reason, idle, idle_seconds, outcome | error}`. `ccs watch` closed a session that had sat idle (or done) for `--reap-after` (default `10m`) with nothing open, as `ccs close` closes one: a turn to evaluate its todos and hand over, then stopped, its claims and running children moved to its parent (closed children stay under it). It reaps only a Claude Code session with a parent (launched or adopted: a session you started yourself is never reaped) that has no open todos, owns no open PR or Slack thread, has no running background tasks, subagents, teammate processes (`--parent-session-id`) or pending wake-ups, isn't waiting on you, isn't an orchestrator (the top one, or any session that has launched or adopted others, even ones all closed now, or whose name ends `-orchestrator`) or pinned, and has no running children. `outcome` is the close's first line. It is written only once the session really was closed.
- `session_reap_failed`: the same fields with `error` in place of `outcome`: the reaper's close left the session running (open todos turned up in its turn, say), and that session is left alone for an hour. Each reap also goes to the activity log. `--no-reap` turns reaping off.

- `session_nudged`: `{at, event, session, session_id, kind, cwd, parent, reason, idle, idle_seconds}`. A stalled session that has open todos nothing blocks was told, as an automatic notice from `ccs watch` over its own socket (a Codex session through `codex queue`, an agy session in its `read_messages` inbox; never typed), with no reply address: it names those todos and asks it to work on one, mark one blocked with `list_edit` `blocked_by` if it can't move, or tick or drop what's done. At most once an hour a session while it stays stalled; an orchestrator is never stalled, so never nudged. `session_nudge_failed`: the same with `error`, tried again after 15 minutes. Kept in `todo-nudges.json` beside ccs's settings. `--no-nudge` turns these off with the PR nudges.

Stalls and finishes are written at most once per stretch of idleness: the same stall isn't reported again while the session stays idle, even if it moves between buckets meanwhile; once it works again and then stalls, that's a new one. The first run reports sessions already stalled or done. What was reported is kept in `session-events.json` beside ccs's settings, so a restart doesn't repeat it. `--no-session-events` turns all of them off.

```json
{"at":"2026-11-17T12:00:00Z","event":"session_stalled","session":"fix-login","session_id":"5f0c...","kind":"claude","cwd":"/code/app","reason":"idle 40m, app#12 checks failing: test","idle":"40m","idle_seconds":2400}
```

## Orchestrator scorecards

```bash
ccs orchestrator-report                       # every orchestrator, the last 24 hours, against the previous saved day
ccs orchestrator-report --since 72h --orchestrator orchestrator --json
```

An orchestrator is the session `ccs orchestrator` set up, and any session that launched another through `ccs launch` or `launch_session` (`launch-parents.json`). Each gets a scorecard over the sessions under it; the one from `ccs orchestrator` answers for every session and PR. Everything is counted from what is already on disk: `pr-events.jsonl`, the parent records and the orchestrator's own transcript.

| Line | How it is counted |
|---|---|
| response p50 | Minutes from an event that needs the orchestrator (`session_stalled`, `session_done`, `ready`, `merged_early`, `blocked_automerge`, and `checks_failing` or `conflicts` on a PR nobody owns) to its first message or tool call naming the session or PR. Missed: none within 4 hours. |
| stalled minutes | `session_stalled` to `session_active` or `session_ended`, summed over its sessions and clipped to the period; the worst session named. |
| done→close p50 | `session_done` to `session_ended`; also how many are still done at the end. |
| your idle nudges | Your messages to it (typed in its tab or in ccs) pointing at idle sessions or PRs: "8 idle", "idle prs are piling up". Each is a failure: it should have seen them first. |
| corrections/100 | Your messages correcting it ("no, ...", "why did you", "ask me questions", "far too many"), per 100 of your messages. The matching lines are quoted below the scorecard so a wrong match is easy to spot. |
| hands-on calls | Its tool calls that are work it should hand off: Read, Grep, Edit or Write outside its folder, web fetches, and Bash running git, builds, code reading (grep, sed, cat), cluster or cloud commands, `gh pr diff` or job logs. `gh pr view` and `gh pr checks` are checking a claim, not work. The commonest are named. |
| ccs via bash | `ccs sessions`, `launch`, `close`, `restart`, `prs`, `claim` or `depends` run through Bash, which an MCP tool covers. |
| merged, ready→merge p50 | PRs of its sessions merged in the period, and minutes from their last `ready` to `merged`. |
| sessions now | When the period ends now: its running sessions, how many are stalled, done or idle, and how many report to it directly. |

It also flags more than 6 direct sessions (put a workstream under a sub-orchestrator) and a tree deeper than 2. Each run saves the scorecards as the day's, in `reports/<orchestrator>/<YYYY-MM-DD>.json` beside ccs's settings (`--no-save` doesn't), and compares each line with the newest earlier day: ▲ better, ▼ worse. MCP `orchestrator_report` is `ccs orchestrator-report --json` (`since_hours`, `orchestrator`, `save`).

## Child-turn notices

With ccs's Stop hook installed (`ccs hook install` adds it beside the PermissionRequest hook), an orchestrator is told when a session it launched or adopted finishes a turn worth telling, without waiting for the 15-minute stall:

```
<cross-session-message from-name="ccs hook">
[Automatic notice from ccs: a session you launched or adopted finished its turn. Not typed by the user ...]

fix-login-tests opened app#12 · needs the user (its last message asks: Should I also bump the timeout?)
last: "Fixed the flake. Should I also bump the timeout?"
PRs: app#12 checks running
</cross-session-message>
```

- Claude Code runs `ccs hook stop` the moment a turn ends, so it works with the TUI and `ccs watch` closed. It reads only the parent records, the session files in `~/.claude/sessions` and the last 1 MB of the child's own transcript, never runs ps or loads other transcripts, and gives up after 5 seconds; it never prints anything, so it can't keep a turn going. Measured with 17 sessions running and 1,152 transcripts: about 10 ms and 17 MB peak for a session with no parent, about 35 ms and 22 MB for a child.
- A turn is worth telling when it ends with the child waiting on the user (a menu, a prompt, a question, a command for you to run, a PR ready to merge), stalled or done, as `session_triage` would put it; when an API error ended it; or when it opened or merged a PR (a `gh pr create` or `gh pr merge`, `--auto` included, that came back without an error). Idle after ordinary work, or waiting on CI, a reviewer, its tasks or a wake-up with nothing else, is routine and sends nothing.
- The notice leads with why it was sent, then the child's bucket when that isn't the why, its last message cut to 300 characters, and its open PRs. It goes over the parent's own socket in ccs's automatic-notice envelope, never the user's, and only to a running parent: by its recorded id, else the one running session with its name (two with that name get nothing). There is no typing fallback and nothing is queued for a closed parent.
- Every decision for a child is a `child_turn` line in `pr-events.jsonl`: `{at, event, session, session_id, parent, parent_id, bucket, why, skipped, reason, last, prs, delivered, error}`. A notice has `why`; `error` says why it wasn't delivered (`parent not running`, or the send's error). A turn not told has `skipped` saying why (`routine turn: idle`, `it messaged the parent itself`, `started by an automatic ccs notice`, `notices off for <name>`, `same as the notice 12s ago`).
- Not told: a turn started only by an automatic ccs notice (a child-turn notice, a `ccs watch` nudge, `ccs reorg` or `ccs close`), so a turn doesn't cascade up the tree; a turn that sent the parent a `SendMessage` at any point, since it already told it; a routine turn (above), since the parent can do nothing yet and `ccs watch` nudges the child when a check fails (a question, an error or a PR opened still gets through); the same news (bucket, PRs opened or merged, an error) again within 30 seconds of the last notice; and orchestrators that turned them off with `ccs hook child-notices off` (`--orchestrator <name>`, default the calling session) or MCP `child_notices` (`enabled`, `orchestrator`), kept in `child-notices.json` beside ccs's settings.
- `session_stalled` and `session_done` still fire after the stall threshold: a child left idle after its notice is one nobody acted on.

Running sessions pick the hook up only after a restart.

## Merge order

When one PR must not merge before another (infrastructure before the code that uses it), say so, and ccs keeps it in view instead of it living in a chat:

```bash
ccs depends infra#5080 --after infra#5137   # an address, owner/repo#N, or repo#N
ccs depends                                 # what waits for what
ccs depends infra#5080 --drop
```

While the prerequisite hasn't merged, `ccs prs` and the list show the PR as `blocked: after infra#5137`, never ready, and `ccs watch` holds its `ready` event. `ccs watch` emits `blocked` and `unblocked` as that changes, `blocked_automerge` the moment auto-merge is on for a blocked PR (its owning session is told how to turn it off, and `ccs prs` lists it as needing you), and `merged_early` if it merges first anyway; each carries the PRs it waits for in `after`. A prerequisite can be anyone's PR: GitHub is asked about one the watch doesn't cover. The record is dropped when the PR merges or closes.

A prerequisite closed without merging never will merge, so `ccs watch` forgets that wait on its next pass (once GitHub confirms the PR is still closed, so a reopened one keeps its wait) and emits `dependency_dropped` for the waiting PR, with the forgotten PRs in `after` and `reason` `closed without merging`; the PR is free once nothing else holds it (`unblocked`). Waits on other PRs stay. If the record can't be written, the wait stays and is called what it is: `waits_on_closed` (the closed PRs in `after`), and `ccs prs`, the list and `ccs depends` show `waits on a closed PR: infra#5137 (closed without merging; ccs depends --drop to free it)`, never plain `blocked`, and no auto-merge warning for it. A later pass drops it once it can. A merged prerequisite works as before.

ccs refuses no merge itself: GitHub's auto-merge, the browser and other machines are out of its reach. It makes the order visible and says at once when it is about to be, or has been, broken.

## Who owns each PR

A session that owns a PR says so by running `ccs claim <PR URL>` (`--release` to give it up). ccs works out which session ran it from the claude process it runs under, and records the session's id and name in `claims.json` beside its settings. In Codex it uses the `CODEX_THREAD_ID` Codex gives every command (Codex's sandbox can't run `ps`), named by its `ccs launch` name, else Codex's title for the thread; such a claim counts as running while its `ccs launch` codex process runs, or, for one ccs didn't launch, while Codex wrote to its transcript within 12 hours. A claim ends by itself when the PR merges or closes, or the session stops.

Each PR has one owner. A claim on a PR another running session owns is refused, naming that session, so the claimer can message it instead. Two exceptions move the claim: the claimer is the owner's parent or any ancestor above it (the session that launched it with `ccs launch` or `launch_session`, or adopted it with `ccs adopt`), or it passes `--take` (`take: true` on `claim_pr`). The old owner then gets an automatic notice saying who took it, over its message socket (Codex through its queue, agy its inbox; never typed), and the `claimed` event names it in `taken_from`. A claim held by a session that has stopped is replaced without a word. A `claims.json` written by an older ccs can hold several running owners for one PR: `ccs prs` and `ccs claims` keep the oldest claim and drop the rest, saying so once in the activity log.

`ccs watch` also claims a PR for the running Claude Code session that opened it, when no running session owns it (never taking one from a running owner), so a session that forgot `ccs claim` still owns its PRs and is told when they fail (`--no-auto-claim` turns this off). A session that released a PR isn't given it back.

`ccs prs` lists your open PRs with their owners, needing you first, then ready, then waiting (review required first, drafts last), and flags any PR nobody has claimed (`UNOWNED`, saying when a session that has since stopped opened it, or when no local session did). It uses `ccs watch`'s state when that is under 10 minutes old, or whenever `ccs watch` is running (its next pass refreshes it). Otherwise it asks GitHub (REST) itself, at most once every 10 minutes across every ccs process, so each session's status line and MCP server share one answer (`prs-fetch.json` beside the settings). Once GitHub refuses a call for the rate limit, no ccs process asks that part of the API (core, search or GraphQL) again until GitHub's reset time (`gh-limit.json`). Without `--author`, it lists the running `ccs watch`'s author and owner, else the gh user's PRs in every owner's repos; `--statusline` never asks gh. A PR with a failed check, optional or not, needs you.

```bash
ccs claim https://github.com/o/r/pull/12
ccs prs                  # one line per PR
ccs prs --json           # the same, for scripts
ccs prs --statusline     # e.g. "PRs 3 ready · 1 need you · 2 unowned", from saved state only
ccs prs --claude-session-id <id> --statusline   # one session's PRs: "PRs ✓1 ✗1 2" (ready, need you, waiting)
ccs prs --codex-session-id <thread id> --json   # a Codex session's
ccs prs --agy-session-id <conv id> --json       # an agy session's
ccs prs --merged         # what merged in the last week, and which session merged it (--json too)
```

`--claude-session-id` keeps only the PRs a Claude Code session claims (its id is the `session_id` in Claude Code's status line input), `--codex-session-id` a Codex session's (its thread id), and `--agy-session-id` an agy session's (its conversation id); each matches only claims of its own kind, by id, not name, so a `/rename` or two sessions with one name can't confuse it. `--json` gives each PR's `owners` (names) and `owners_detail` (`name`, `kind` claude, codex or agy, `session` id), and `opened_by` and `origin` as the `new` event has them.

`ccs prs --merged` answers "who merged that?": each PR `ccs watch` saw merge in the last week, with `merged by <session>`, `auto-merge, turned on by <session>` or `not merged by a local session`.

`--statusline` never asks GitHub, so it is quick enough for Claude Code's status line; it prints nothing when there is nothing to count, and adds `(stale)` when `ccs watch` hasn't refreshed the state for 10 minutes.

A status line can skip running ccs at all: after every pass `ccs watch` writes each Claude Code session's claimed open PRs to `${TMPDIR:-/tmp}/claude-statusline-prs-<session id>`, one line a PR, `<bucket> <url>`, sorted by bucket (0 ready to merge, 1 waiting for review or for another PR to merge first, 2 checks running, 3 needs you, 4 draft). It removes the file of a session with none, rewrites a file only when it changes, and writes the time of the pass (unix seconds) to `${TMPDIR:-/tmp}/claude-statusline-prs.ccs`. `ccs claim` and `ccs claim --release` rewrite their session's file at once. While that sentinel is a few minutes old at most, a script can `cat` its session's file (missing means no PRs).

## Who owns each Slack thread

A session that owns a Slack thread (it posts there for you, or answers its replies) claims it the same way: `ccs claim slack:<channel id>/<thread ts>`, where the ts is the thread's first message's, or `ccs claim` with a Slack link to the thread or one of its replies. The rules are a PR's: one owner, another running session's claim refused unless the claimer is its ancestor or passes `--take`, `--release` gives it up, and a claim ends when its session stops. A thread never ends by itself, and `ccs watch` never claims one. A handover close (`ccs close --handover`) moves the session's thread claims to its parent with its PRs.

`ccs claims` lists what running sessions claim, Slack threads first, then PRs, with their owners; it reads `claims.json` only, never GitHub, so `ccs prs` stays the place for a PR's status. Given a PR or a thread, it says who owns that one, so a session can check before it posts to a thread or reviews a PR another session owns:

```bash
ccs claim slack:C0123456/1700000000.000100
ccs claims                          # every claim with a running owner
ccs claims --threads --json         # Slack threads only, for scripts
ccs claims https://github.com/o/r/pull/12   # who owns this PR ("UNOWNED" when nobody running does)
```

### A warning before acting on someone else's

With ccs's PreToolUse hook installed (`ccs hook install` adds it with the others), a session that posts to a Slack thread, or reviews, comments on or merges a PR, that another running session claims gets a note in its context naming the owner and asking it to leave the thread or PR to that session and message it instead. The hook only warns: it never blocks or asks, so unattended sessions never wait on it. Claude Code adds the note beside the tool's result, so the session reads it once the call has run, and is asked to tell the owner what it did. Nothing is said when nobody else claims it, or when the session is the owner.

It runs for Bash and for MCP tools with `slack` in their name (matcher `Bash|mcp__.*[Ss]lack.*`), and reads:

- Slack MCP tools that send, post, reply, schedule or draft, with a channel and a `thread_ts` (a top-level post has no thread to own)
- `gh pr review|comment|merge` with a PR address, or a number with `--repo`, or a bare number against the folder's `origin` remote (with no number, the branch's PR isn't looked up)
- `gh api` on a PR's `reviews`, `comments` or `merge`, or an issue's `comments`
- `chat.postMessage` or `chat.scheduleMessage` (curl or a script) with a channel id and `thread_ts` in the command

Each warning goes to ccs's activity log. A look-up that takes over 3 seconds is given up, and anything the hook can't read is let through silently.

## Feature stats

ccs counts how often you use each of its features, so you can see which ones are hard to find or never used. `ccs stats` lists every feature used, with its count over 7 and 30 days, how often it was reached by key or by mouse, and its first and last use, then the features never used since the oldest record kept (`--json` for scripts).

Each record is a feature id from a fixed list (such as `tui.pin` or `mcp.list_prs`), the time, the ccs version, where it ran (`tui`, `cli`, `mcp` or `watch`) and, in the list, `key` or `mouse`. Nothing else can be written: no session names, prompts, paths, repos, PRs or message text, and no flag values. The records stay in `stats/YYYY-MM.jsonl` beside the settings (`~/Library/Application Support/ccs/` on macOS), one file a month, 12 months kept, each capped at 5MB. ccs never sends them anywhere.

It is on by default. Turn it off with `ccs stats --off` (which writes `"feature_stats": false` to `settings.json`; `--on` reverses it) or by setting `CCS_NO_STATS=1`. Off means nothing more is written; the files already kept stay until you delete them.

Recording costs almost nothing: a use is added to an in-memory buffer, and the buffer is appended to the file in one write every 5 seconds and before ccs exits or hands over to `claude`. `ccs prs --statusline` isn't counted, since a status line runs it every few seconds.

## Profiling a running ccs

`ccs profile` records a profile of a ccs that is already running, so an agent looking into its CPU or power use can do it without you pressing `Ctrl+T Q`:

```bash
ccs profile                          # a 30s CPU profile of the running ccs TUI; prints the file
ccs profile --kind heap              # a heap snapshot, written at once
ccs profile --kind trace --seconds 10
ccs profile --role watch             # ccs watch (or mcp, serve; --pid N when several run)
ccs profile --list                   # every ccs that takes profiles, and any recording now
```

The TUI, `ccs watch`, `ccs mcp` and `ccs serve` each listen on a socket of their own, `<pid>.sock` in a `profile` folder beside ccs's settings. The folder is 0700 and each socket 0600, and both ends ask the kernel for the other's user id, as `ccs serve`'s control socket does, so only your own processes can ask. A request carries only the kind and the length: the profiled ccs picks the file's name and writes it beside the update log (`~/Library/Logs/ccs/cpu-tui-<pid>-<time>.pprof` on macOS, `.trace` for a trace), 0600, keeping the newest 20 profiles (`Ctrl+T Q`'s too). A CPU profile or trace always stops by itself, after `--seconds` (default 30, at most 300), or sooner if that ccs quits; nothing can leave profiling on. Only one profile records at a time across every ccs on the machine (a lock that goes with the process if it crashes), and a request during `Ctrl+T Q`'s is refused, as `Ctrl+T Q` is during this one. While one records, the TUI's header says `recording cpu profile until 15:04:05`. `--no-wait` prints the file's name at once and leaves it recording. Read a profile with `go tool pprof -top <file>`, a trace with `go tool trace <file>`. A ccs from before this feature takes none.

## How it works

ccs reads conversation history from `~/.claude/projects/` (Claude Code), `$CODEX_HOME/sessions/` (Codex), and `$ANTIGRAVITY_APP_DATA_DIR/brain/` (Antigravity CLI `agy`), presenting them together in an interactive TUI. Live sessions come from `~/.claude/sessions/<pid>.json` for Claude Code, running `codex` TUI processes for Codex, and `presence/*.lock` / running `agy` TUI processes for agy. When you select a conversation, it focuses the running tab or changes to the project directory and resumes it with the matching CLI.

## License

MIT
