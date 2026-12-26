# ccs - Coding CLI Sessions

[![Tests](https://github.com/agentic-utils/ccs/actions/workflows/test.yaml/badge.svg)](https://github.com/agentic-utils/ccs/actions/workflows/test.yaml)
[![Release](https://img.shields.io/github/v/release/agentic-utils/ccs)](https://github.com/agentic-utils/ccs/releases/latest)
[![License](https://img.shields.io/github/license/agentic-utils/ccs)](LICENSE)

Launch, watch, search and resume your coding CLI sessions across [Claude Code](https://claude.ai/claude-code), [Codex](https://github.com/openai/codex), and [Antigravity CLI (`agy`)](https://antigravity.google).

![Demo: an orchestrator at the top of the list with every other session under it as a tree, a sub-orchestrator and its workers among them and the closed ones folded into its last line, each running session's state shown by a symbol and colour (» waiting, ◐ busy, ○ idle), its children's PRs, each child's under its name with marks, titles and statuses in columns, todos and ideas as tabs of the ^O popup, open ones drawn ☐ and finished ones folded into one line, a worker's handover, the ^Y screen with everything that needs you listed on the left and the selected one on the right, a question answered there from its menu under its conversation, and the next row, a PR ready to merge with its details beside it, selected after it, the Working… line, a worker's PRs tab, the ^G PR screen with every open PR grouped ready, needs you, waiting and draft on the left and the selected PR on the right, following the selection: its details and description staying in view over its activity, newest first, then with Tab its diff as one coloured stream, n to the next file and ] to the next change, and a opening a box in the right pane to approve it, with a note if you want one, a turn's tool calls folded into a dim 3 steps › line and shown with ^T S, and a search highlighting its hits, the current one marked, in a preview with coloured code](demo.gif)

## Supported CLIs

| CLI | Glyph | Data location | Resume | Launch | Messaging / Nudges | PR claims |
|-----|-------|---------------|--------|--------|--------------------|-----------|
| **Claude Code** (`claude`) | `✻` (orange) | `~/.claude/projects` & `~/.claude/sessions` | `claude --resume <id>` (and `Ctrl+F` fork) | `ccs launch` | Terminal typing (fallback: message socket) | Process ancestry |
| **Codex** (`codex`) | `⬡` (grey) | `$CODEX_HOME/sessions` (default `~/.codex`) | `codex resume <id>` (and `Ctrl+F` fork) | `ccs launch --codex` | Terminal typing (fallback: `codex queue`) | `CODEX_THREAD_ID` |
| **Antigravity CLI** (`agy`) | `✦` (blue) | `$ANTIGRAVITY_APP_DATA_DIR` (default `~/.gemini/antigravity-cli`) | `agy --conversation <id>` | `ccs launch --agy` | Terminal typing (iTerm / tmux) | `ANTIGRAVITY_CONVERSATION_ID` |

## Installation

### Homebrew (macOS and Linux)

```bash
brew install agentic-utils/tap/ccs
ccs link install   # optional, macOS: make ccs://session/<name> links work
```

### From source

Requires [Go](https://go.dev/doc/install) 1.25+.

```bash
go install github.com/agentic-utils/ccs@latest
```

### Manual

Download the binary from [releases](https://github.com/agentic-utils/ccs/releases) and add to your PATH.

## Requirements

- [Claude Code](https://claude.ai/claude-code) - must be installed and used at least once


## Quick start

```bash
ccs                # search your recent sessions (last 60 days)
ccs login          # start with a search typed
ccs --all          # everything, headless runs included
ccs -- --plan      # pass flags to claude when you resume
```

Type to search; the preview shows the selected conversation. The keys you need first:

- `↑/↓` - move through the list
- `Enter` - resume the session, or go to its tab when it's already open
- `Tab` - the next session that needs you (a question, a permission prompt, a finished reply)
- `Ctrl+Y` - everything that needs you, in one list to answer, reply to or merge from
- `Ctrl+X` then a letter acts on the selected session; `Ctrl+T` then a letter opens a view, setting or tool
- `?` - every key that works right now
- `Ctrl+C` - quit

The full list of flags and keys is in [Usage](docs/usage.md).

## Features

- Search Claude Code, Codex and agy conversations side by side, with filters such as `is:waiting` and `pr:failing` ([Features](docs/features.md), [Usage](docs/usage.md))
- Answer a session's questions and permission prompts from ccs, and message running sessions from its message box ([Keybindings](docs/usage.md#keybindings))
- Start, close, restart and hand over named sessions in iTerm tabs or tmux windows, and triage the running ones ([Sessions](docs/sessions.md))
- An orchestrator session that starts one session per task and tracks them as a tree, with per-session todo lists ([The orchestrator](docs/orchestrator.md))
- Watch your open PRs, tell each session about its own, record who owns each PR and the order they must merge in ([PRs](docs/prs.md), including the [review events consumer interface](docs/prs.md#review-events-a-stable-interface))
- Let Claude, Codex or agy search and read your earlier sessions, and message each other, over MCP ([MCP](docs/mcp.md))
- Record which session owns each Slack thread ([Slack](docs/slack.md))
- Use ccs from a browser on this Mac or your phone ([Browser](docs/browser.md), [Using ccs remotely](docs/remote.md))
- See which sessions use up your Claude allowance, and whether it lasts until it resets ([Sessions](docs/sessions.md#where-your-claude-allowance-goes))
- Shrink bloated conversation files losslessly ([Pruning](docs/pruning.md))
- One screen (`Ctrl+Y`) listing everything that waits on you, to answer, reply to or merge from ([Keybindings](docs/usage.md#keybindings))
- A searchable record of what you and your agents decided, with the options and the reasons (`Ctrl+T D`, [Keybindings](docs/usage.md#keybindings))
- A PR screen (`Ctrl+G`) to read, diff and review every open PR of yours ([Keybindings](docs/usage.md#keybindings))
- Updates itself from signed releases ([Features](docs/features.md))

## Docs

- [Features](docs/features.md) - everything ccs does, in one list
- [Usage](docs/usage.md) - running ccs, flags, light terminals and `NO_COLOR`, every key
- [Sessions](docs/sessions.md) - `ccs launch`, `close`, `restart`, `switch`, `sessions --triage`, `wait-until`, links to a session's tab, session events
- [The orchestrator](docs/orchestrator.md) - the orchestrator, its trees, lists, topics, scorecards and child-turn notices
- [PRs](docs/prs.md) - `ccs watch`, its events, nudges, merge order and PR owners
- [MCP](docs/mcp.md) - `ccs mcp`, its tools, and messages between agents
- [Slack](docs/slack.md) - who owns each Slack thread
- [Browser](docs/browser.md) and [Using ccs remotely](docs/remote.md) - `ccs serve` and the web UI
- [Pruning](docs/pruning.md) - `ccs prune`
- [Troubleshooting, stats and profiling](docs/troubleshooting.md) - logs, crash reports, `ccs profile`, `ccs stats`, how it works
- [Design notes](docs/design/) - why some things work the way they do

## License

MIT

### Codex event notices

In a live Codex thread with CCS MCP installed, call `subscribe_events` with
`{"target":"https://github.com/example/sample/pull/42"}` or
`{"target":"CABC12345:1700000000.000001"}` (Slack channel ID and root
thread timestamp). Use `list_events` with `{}` to see your subscriptions
and queue failures. Call `unsubscribe_events` with the same target when
finished. A busy response means retry after the current delivery.
Cancellation cannot recall queued notices.

Run an updated `ccs watch` for PR notices. Each full pass (default every
three minutes) groups targets by URL, reuses discovered results and tracks
other PRs separately from claims and nudges. The first read establishes a
baseline for check, conflict, review and closure transitions. New general
comments are identified by their issue comment ID, including on the first
poll from the subscription second. Edits and deletions have no notices.
The watcher persists the newest creation second and IDs at that second.
It retries failed page sets from the previous cursor.

For Slack, run slack-inbox with an existing events.jsonl (set
`SLACK_INBOX_LOG` for a custom log). CCS atomically replaces its own
`subscriptions/ccs-codex-<thread id>.json` in the listener state directory.
The listener combines those files and refreshes on traffic after two seconds.
Only exact C-channel threads qualify. Own and external replies, reactions,
whole channels and D/G conversations are excluded from delivery. Registration
cannot confirm listener health, permissions or watch coverage. Both sources
age out after 72 hours without renewal. The live MCP renews every minute.
Existing saved targets enrol on restart.

Each verified Codex thread keeps up to 16 targets beside settings in a
private file. New subscriptions start at EOF. The same thread resumes its
cursors on MCP startup (call list_events if identity was unavailable at
startup). Unsubscribe explicitly, including after merge. The reader checks
the current files every three seconds, attempting one bounded queue call per
tick in rotation. Failed deliveries retry. Replacement or truncation resets
reading to the current file's beginning. Only the last 128 delivered hashes
per target suppress repeats. Rotation can lose unread lines or replay old
ones, as can a crash between queue and cursor commit. Malformed or oversized
lines (128 KiB) are skipped. Notices quote untrusted identifiers and event
types only. Verify the original before acting.
