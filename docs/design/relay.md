# Relay and handoff between sessions

Status: proposal, not built. Revised after an adversarial review (codex), which found that Claude Code already covers most of the original gap. Decide before any code.

## Problem

Claude sessions on this machine message each other through Claude Code's own sockets (`messagingSocketPath` in `~/.claude/sessions/<pid>.json`, the `SendMessage` tool). ccs sends the user's messages over them (`sendViaSocket`) and, since #172, shows both ends of a message. The question was whether ccs should go further, as t3code's server does: delegate tasks, hand off context, queue messages for closed sessions, and act while the TUI is closed.

## What Claude Code already does (2.1.314)

- **Background sessions:** `claude --bg "<task>"` starts a session in the background and prints its id; `claude attach <id>`, `logs`, `stop` and `rm` act on it; `claude agents --json` lists active sessions, interactive and background (`--all` adds completed ones). `--bg --resume <id>` continues an existing session in the background.
- **Background subagents** (the Agent tool, async) report back to their parent with a completion notification.
- **Agent teams** (experimental) give coordinated sessions with messaging.

So "one session starts another with a task and finds out how it went" is native, and isn't ccs's job to reimplement. What ccs uniquely has is the view across every session. The gaps left:

1. **Seeing and opening background sessions.** They have no terminal, so ccs can't switch to them (like T3 Code's sessions, #171), but unlike those they can be opened: `claude attach <id>` in a new tab.
2. **Handoff of context** between independently started sessions, with clear provenance.
3. **Messages to closed sessions**, and work while ccs is closed (auto-focus). Unsolved by anything native.

## Option 0: native features; ccs observes (recommended first)

- Read `claude agents --json` (each session's `pid`, `sessionId`, `kind`: `interactive` or `background`, `status`, `name`) every few ticks and mark background sessions in the list (`bg`), with their state.
- Enter on a background session opens `claude attach <id>` in a new tmux window or iTerm tab, instead of "can't switch to it". `^X K` (kill) maps to `claude stop`.
- Nest a background session under the session whose Bash ran `claude --bg` (extend `isSpawn`/`findSpawnParent`, which already match `claude -p`).
- Nothing new runs; no new authority is granted to any session.

**Cost:** small. Depends on the `claude agents --json` shape, which ccs must parse defensively and treat as optional (absent on older Claude Code).

## Option A: a `handoff` MCP tool, no daemon

Only if handoff between independent sessions proves wanted. Delegation is left to `claude --bg`.

- `handoff(to, summary, refs?)`: sends to a **live** session over its socket. Refused for a closed one.
- **A distinct envelope**, never ccs's user wrapper: `ccsNote` says "typed by the user", and model-written text must never claim that. The envelope names the source session, carries an id, and marks its content as untrusted context from another agent.
- **Content:** the caller's own summary plus explicit message references (`read_session` already lets the recipient fetch more). No automatic last-N history: recency isn't relevance, and it may disclose what wasn't meant to go.
- **Safety:** off by default (a setting); the recipient must be live and in the same project unless the user allows otherwise; size-bounded; logged to the activity log.
- **Delivery is reported honestly:** socket write accepted, then `✓ arrived` once the text is in the recipient's transcript (#172). Claude Code sends receipts only when a message doesn't go straight in (held, denied, expired, dropped), so a write with no receipt is "sent", not "delivered", until the transcript shows it.

**Cost:** medium. No process lifecycle.

## Option B: a `ccs daemon` relay

A launchd agent (`brew services start ccs`) owning `~/.claude/ccs/relay.sock` and a state store; the TUI and `ccs mcp` become clients. Adds queued delivery to closed sessions and background work (auto-focus) while the TUI is closed.

What it would need to be safe, from the review:

- **Delivery state per message:** an id, durable outcome (sent, arrived, refused, expired, unknown), expiry and cancellation, reconciliation after a daemon restart, deduplicated callbacks. A status re-check before delivery narrows races but can't remove them. Never deliver by typing.
- **Authority:** `0600` and a same-user check keep other users out but don't tell an authorised request from a compromised agent. Any action that starts or messages sessions must be opt-in, project-scoped, bounded in size and rate, and visible to the user, with a stop.
- **Cost limits** shared across processes: concurrency, depth (a child can't keep delegating), total tasks and time; bounded retries.
- **Storage:** its own versioned store with locked read-modify-write and unique temp files. Not `sessions.json`, which today is a whole-file snapshot written through one `.tmp` name and would lose concurrent updates (and older binaries drop unknown fields).
- **Upgrades:** after `brew upgrade` the old daemon, open TUIs and each session's `ccs mcp` keep running old code; the protocol needs versions and capability negotiation.

**Cost:** large, ongoing.

## Option C: the TUI as the relay

The running TUI queues and delivers while it's open; `ccs mcp` uses it when it's there. Rejected: it stops exactly when queueing matters (ccs closed), needs leader election between two open TUIs, and carries B's version skew anyway (old TUIs and MCP processes outlive upgrades).

## Comparison

| | 0: native, ccs observes | A: handoff tool | B: daemon | C: TUI relay |
| --- | --- | --- | --- | --- |
| Start a session with a task | `claude --bg` (native) | native | native or daemon | native |
| Open a background session | yes, `claude attach` | yes | yes | yes |
| Hand off context, live recipient | no | yes | yes | yes |
| Message a closed session | no | refused | queued | queued while open |
| Auto-focus with ccs closed | no | no | yes | no |
| New authority for sessions | none | handoff only, opt-in | start and message, opt-in | as B |
| New moving parts | none | one MCP tool | daemon, store, protocol | server inside the TUI |
| Effort | small | medium | large | medium-large |

## Recommendation

1. **Build option 0 now.** It makes the native delegation visible and openable, which covers the real day-to-day need (sessions in places ccs couldn't reach) at no new risk.
2. **Option A only on demand**, with the envelope and safety rules above, never reusing the user wrapper.
3. **Option B only with evidence** that messages to closed sessions, or background work with ccs closed, are needed often. If it comes, it gets its own design covering the requirements listed under B; A's tool would become a client of it, so A should be written as a small service (stable ids, a structured result) rather than logic tied to the stdio server.

## Decided from the open questions

- A session with no terminal asking for delegation uses `claude --bg` (native), not a headless `claude -p`; ccs doesn't start sessions on another session's behalf in the background. Starting a named session in a visible iTerm tab is a different thing and is built: `ccs launch` / `ccs close`, ^X N / ^X K, and the `launch_session` / `close_session` MCP tools (the tab is always visible, and closing refuses ambiguous names).
- The orchestrator (`ccs orchestrator`) adds no background process of ccs's own: it's an ordinary visible session whose role says to run `ccs watch` as its own background task, which ends with it.
- ccs never posts on the user's behalf: it reports PR changes as events (`ccs watch`), and posting review requests is another tool's job (the two-slack plugin's consumer reads those events).
- ccs sends sessions automatic notices in two cases. The first, option A's shape: `ccs watch` tells the live session that claimed a PR (`ccs claim`) about its failing checks, conflicts and new unanswered review threads, once per PR, head and reason. The envelope is its own (`from-name="ccs watch"`, a note saying it's an automatic status notice, not typed by the user and not from another session), never the user wrapper; the recipient must be live and its pid must still run the claiming session; there's no typing fallback, and each notice is an event the user can see. `--no-nudge` turns it off.
- The second automatic notice is the child-turn notice: Bharat chose a Claude Code Stop hook (`ccs hook stop`, added by `ccs hook install`) over a faster `ccs watch` tick or an event line alone, so it is immediate and needs no ccs process running. It goes only to the recorded parent (launch or adopt), only while that parent runs (by its id, else the one running session with its name; never a guess between two), in its own envelope (`from-name="ccs hook"`, marked automatic, never the user wrapper), over the socket with no typing fallback and nothing queued, and each one is a `child_turn` event the user can see. It isn't sent for a turn an automatic ccs notice started (no cascade up the tree), for a turn that sent the parent a SendMessage at any point, for a child now waiting_on_external (Bharat chose these two on 2026-11-20, after notice turns turned out to cost about a fifth of his spend, mostly acknowledgements of children waiting on CI), or for a repeat of the same news within 30 seconds; and since 2026-12 only for a turn worth telling (waiting on the user, stalled, done, an API error, or a PR opened or merged in the turn), since "finished a turn · now idle" after nearly every turn carried nothing (Bharat asked for this, reusing triage's buckets rather than new heuristics); an orchestrator can turn it off (`ccs hook child-notices off`, MCP `child_notices`). It carries the child's bucket, its last message cut to 300 characters and its open PRs, not history. `session_stalled` and `session_done` stay alongside it.
- Handoff carries a caller-written summary and explicit references, not automatic history.
- A handover close (`ccs close --handover`, ^X W, `close_session` with `handover`) is the user asking a session to give its leftovers to its parent and be closed, so it stays inside these lines: it runs only when the user (or the orchestrator acting for them) asks, and ^X W asks first; it goes only to the recorded parent while that parent runs (by its id, else the one running session with its name), and is refused with nothing sent when there is none; the session writes the handover itself, the session-handoff skill's handback, and sends it with its own SendMessage, so ccs adds no history; ccs's notices to the child and then to the parent are in ccs close's envelope (marked automatic, never the user wrapper), over the socket with no typing fallback; what moves (PR claims, child sessions) and whether the handover was seen are logged and told to the parent.
- `ccs reorg` (^T M) is the one place ccs starts and messages sessions in bulk on the user's behalf, so it stays inside these lines: it runs only when the user asks; the model's plan is checked by code (real orchestrators, the top one fixed, two levels, three topics each, clean topic text, a member's folder) and shown whole, and nothing launches or moves until the user accepts it (Enter once the end has been shown and past a short grace, or y/N in the CLI; `--yes` is the user's own choice for scripts); a plan whose sessions changed since is refused; the records are backed up (`ccs reorg --undo`) and saved before anything launches or is told; new orchestrators open in visible tabs through `ccs launch`; notices go only to live sessions, in ccs reorg's own envelope (marked automatic, never the user wrapper), over their socket with no typing fallback; closed sessions are only regrouped, never resumed or messaged; and each run is logged with its plan. The model call itself has no tools, MCP servers, settings files, hooks or commands, and is a visible session under the top orchestrator, not a hidden process.
- Worktree isolation for delegated work is Claude Code's choice (`--worktree` exists natively), not ccs's.
- `ccs serve` (the sessions as a web page, docs/remote.md) is a background process, so this was decided before it got one: Bharat chose a per-user launchd agent (`ccs serve install` writes it) that he starts and stops himself, with `ccs serve start|stop` or ^T V then w in the TUI (once ^X B). It isn't hosted inside the TUI, which restarts on every auto-update and stops when it quits, so remote access would drop with it. `RunAtLoad` is false, so it never starts at login; `KeepAlive` is `{SuccessfulExit: false}`, so launchd restarts it only after a crash; stop is `launchctl bootout`, so a stopped agent stays stopped.
- The web UI (`^T B`, 2026-12): Bharat chose to serve a full-parity browser UI from inside the ccs TUI's own process, behind a toggle that starts it with ccs. This is a deliberate exception to "not hosted inside the TUI" above, which is about `ccs serve`: remote access must outlive the TUI's update restarts, while the web UI is for this Mac only and is the TUI (its rendering out, key presses in), so it can't do anything the terminal can't and needs no logic of its own. It restarts with ccs at the same address and secret, so an open page reconnects. ccs serve stays a separate launchd agent, unchanged. The checks are in docs/remote.md.
- GitHub Event Streams (`ccs watch --streams`, 2026-12): Bharat chose to put them inside `ccs watch`, opt-in since the preview isn't on every account (`"watch_streams": true` in settings.json makes it the default, which he turns on for himself once it ships), with ccs driving the REST API itself (gh's token, subscriptions through `gh api`) rather than a `gh event listen` child per PR, and at most 80 of GitHub's 100 subscriptions per token. They add long-lived connections, not a process: the streams live and die with `ccs watch`, whoever runs it, and every subscription is deleted on exit (or by the next run, after a crash). They only make ccs read a PR sooner; what it reports and nudges is unchanged. He also chose, as follow-ups: `ccs watch` as its own per-user launchd agent (like `ccs serve`, so it keeps queueing events into pr-events.jsonl with no session open), and a catch-up after the Mac was asleep or offline, reading each PR's timeline, every check-run attempt and its reviews since it last looked, rather than a cloud listener holding a token.
- `ccs watch` as a launchd agent (`ccs watch install|uninstall|start|stop|status`, 2026-12, the first follow-up to `--streams` above): `ccs watch` is a background process whoever runs it, and the agent only lets it outlive every session, so PR events and nudges keep landing in pr-events.jsonl with none open. It adds no authority: it is the same `ccs watch`, with the flags given at install, checked by ccs watch's own parser (`github.CheckWatchFlags`) and refusing `--once`. Its lifecycle is `ccs serve`'s but for starting at login: written by install (0600, this ccs by full path, output to `pr-watch.log` beside the update log), `KeepAlive` `{SuccessfulExit: false}`, stop is `launchctl bootout`; the user starts and stops it. `RunAtLoad` is true: Bharat chose "Start at login" (2026-12-24) after a restart of his Mac left no watcher running. It is the only ccs agent that starts at login; `ccs serve`'s stays false, since it exposes a web page. Install still starts nothing itself (`start` does, or the next login), so it never races a watcher run by hand, and stop lasts until the next login, uninstall for good; each says so. Started before the network or gh's login is ready, ccs watch exits 1 and launchd tries again every 30 seconds. Unlike serve it carries the installing shell's PATH, since it runs gh, and `CCS_WATCH_AGENT=1`. Only one watcher runs, through ccs watch's own flock (`LockPRWatch`), never a second mechanism: `start` refuses while a ccs watch runs outside the agent (`github.PRWatchPID`, the lock's pid unless that process started after the lock file was written, as after a power cut; never probing the lock) and names how to stop it; when the agent loses that race anyway, ccs watch under `CCS_WATCH_AGENT` exits 0, so launchd leaves it stopped rather than retrying every 30 seconds, and its log says why. After an upgrade ccs watch under `CCS_WATCH_AGENT` exits 75 between passes, once the new binary has said it is another version and the session closes in progress have finished, so launchd starts the new version; a watcher run by hand is only told (`watch_restart_required`), since nothing would start it again. An orchestrator's own `ccs watch` task then finds it running and follows the events as before.
- Messages between agents (`send_message` / `read_messages` in `ccs mcp`) are option A's shape for any agent, since Codex and agy have no SendMessage. Bharat chose (2026-11-26): the sender is worked out from the process tree (the first ancestor that is a running session of any kind), with the agent's environment only as a fallback, never a name the caller gives; a Claude Code recipient gets it over its socket in its own envelope (`<sender> via ccs mcp`, marked as another agent's words, never the user wrapper) and a Codex one through `codex queue`; an agy one gets nothing typed, ever: it reads its inbox with `read_messages`, told to in its brief; replies go back by name with `reply_to`, and every message is kept in an inbox for a week, with no blocking wait or polling. Sends are size- and rate-limited (per sender and per pair, against acknowledgement loops), and logged without their text.
