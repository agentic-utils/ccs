---
title: The MCP server and messages between sessions
read_before: changing internal/mcp/, an MCP tool, ccs sessions or send_message
---

# The MCP server and messages between sessions

## The package and ccs sessions

- `internal/mcp` - `ccs mcp`, the stdio MCP server (`Main`, `RunMCP`)
- its tools are under "ccs mcp, the server" below.
- Its `TestMain` stubs the tab and process hooks `launch_session` and `close_session` reach.
- `sessions.go` there is `ccs sessions [--json] [--all]` (`RunSessions`, `SessionRows`, `SessionRow`): each running session (`liveSessions`, stubbed in tests) with its status and since when, what it waits for and its question (see 1), `asked` (idle and `Conversation.AskedLast`), last API error, PRs (see 2), running background tasks and subagents (see 3), last message time and `parent` (see 4)
  - (1) `Conversation.PendingAsk`, only while `waiting`: a busy session's pending call is one that's running
  - (2) `github.PRsOf`
    - `open_prs` are those the watcher's state has open, `watchedOpen`, absent with no state
  - (3) `transcript.RunningTasks`, `transcript.SubagentRunning`, against the claude process's start
    - a Codex thread's subagents through `transcript.CodexSubagentsRunning`
  - (4) `sessions.ParentNamesLoaded` over the rows, as `list_sessions` resolves it, a session with no transcript yet by its session file's name
    - `under <parent>` in the text
- Running rows in `ccs sessions` include open and blocked todo counts from the same list as triage, even before a transcript exists. Zero counts are omitted.
- waiting first, then asked, then with an error, then newest
- `--all` adds sessions not running.
- A running session with no transcript yet shows from its session file alone.
- `list_sessions` adds the same as `live:` lines under a running session, and takes `live_only`.
- The rules the list shares with it live in `internal/transcript/status.go`.
- Slack subscriptions (see 1) are read from the slack-inbox plugin's `subscriptions/<session id>.json` in its state folder, read-only, ids checked against the plugin's own patterns (anything else dropped), for running Claude sessions only, into `SessionRow.Slack` and `TriageRow.Slack` and a `slack:` line (`SlackSubs.Lines`), flagging whole DMs and group DMs (`WholeDM`)
  - (1) `internal/sessions/slack.go`: `SlackSubsOf`, `SlackSubs`, `SlackStateDir`, stubbed in every `TestMain`

## ccs mcp, the server

- `ccs mcp` (`internal/mcp`, entry point `mcp.Main`): a stdio MCP server (hand-rolled newline-delimited JSON-RPC: initialize, ping, tools/list, tools/call) that answers one request at a time
- `launch_session` takes `agent` (claude|codex|agy, default claude; `launchAgent` reads it with the older `codex`/`agy` booleans and refuses a contradiction) into the same `LaunchOpts` `ccs launch` builds
- graceful and handover closes refuse agy and Codex, named by `sessions.notClaude` (a close stops them at once, with no turn), and `Adopt` records an agy parent's kind so a handover to it is refused up front
- every launch writes its folder to `transcript.LaunchCwdFile` in its launch folder, which `transcript.AgyPrimaryCwd` reads when agy lists only ccs's two `--add-dir` folders as the conversation's workspaces (it never records the folder it runs in)
- `launch_session` and a forced `close_session` hold their reply at most `sessionCallCap` (8s, `capped`), since clients give a tool call about 10s and a slow start would otherwise time the call out and hold up later ones: past the cap they answer "still starting" or "still closing" and the work carries on, its outcome to the activity log with `search_sessions`, `list_sessions`, `read_session`, `launch_session`, `close_session`, `restart_session` (these three need no transcripts, `mcp.mcpSessionCall`), and `list_prs`, `claim_pr`, `list_claims` and `depends` (see 1).
  - (1) `mcp.prCall`: `github.RunPRs` (`--merged` with `merged`), `github.ClaimAs` (the calling session, or with `session` the one running session of that name, `github.LiveNamed`: a Codex one by `codexName`, as `ccs claim` inside Codex names it; stubbed in tests) and `github.RunDepends`, no transcripts either
- `read_session` lists `mcp.readEntries`: the messages with each AskUserQuestion (see 1), each question placed by `At` as `Tools` are and each answer by `AnswerAt`, where its result arrived, one entry per question and per answer
  - (1) `Conversation.Asks`, `transcript.Ask`, `asks.go`: `noteAsk` on the call, `noteAskResult` on its result, each question's answer and notes from the line's `toolUseResult`, read only for that result, else the result's text, as after a prune
- they are not messages, so counts, times, unread and the list's search ignore them, and the query filter and offsets count them.
- Each call rescans through `transcript.GetConversations`, except `read_session` and a question only about the running sessions.
- `read_session` parses only its one session (see 1), whatever its age, and with a negative offset, no query and a Claude transcript over `tailMin` (32 MB) only its end (see 2), numbering entries back from the newest (`[-1]`) with no total (`tailPage`; the topic, when the end has no title, from the first `headBytes`).
  - (1) `LoadOne`, `loadOne`: the exact id through `transcript.GetConversationsFor`, else a unique prefix from file names alone, `transcript.SessionIDsWithPrefix`
    - several give their ids unparsed, for the ambiguity error
  - (2) `readtail.go`, `readTail`: `transcript.ParseRange` from `tailWindow` (8 MB) before the end, four times more each try, until the window holds one more entry than asked for, since its first may be a reply cut short
    - a window reaching the start falls back to the whole parse
- A question only about the running sessions (session_triage, list_sessions live_only, and `ccs sessions` without --all), which parses only theirs (`LoadLive`, `transcript.GetConversationsFor`: a Claude transcript, else a Codex rollout, else an agy transcript, turned on by `UseLiveLoads` from `Main` and the CLI, never in tests; parents not loaded keep their recorded name, `sessions.ParentNamesLoaded`)
- after each tools/call `AfterCall` (`transcript.DropParseCache`) drops every parsed transcript, so an idle server holds tens of MB, not the ~650 MB every parsed transcript takes (one server per Claude session: a burst of calls once froze the machine).
- A big scan (`GetConversations` with more than `scanSlotMin` transcripts not parsed yet in the process) takes one of `ScanSlots` (2) machine-wide slots first (see 1) and holds it while the parsed transcripts are held: until `DropParseCache` (ccs mcp, after each call), process exit (a CLI command), or `ReleaseScanSlot` straight after the first load in the list and `ccs serve`, which keep their cache and so never hold a slot for good
  - (1) `internal/transcript/scanslots.go`: a flock on `scan-N.lock` beside the settings, waiting up to `ScanWait`, else `ErrScanBusy`
- stdout is the protocol stream, so nothing else may print to it

## send_message, message_status and read_messages

- `internal/mcp/messages.go` - `send_message` and `read_messages` (`messageCall`): messages between running sessions of any agent.
- The sender is `sessions.SenderSession` (the first ancestor that is a running Claude Code, Codex or agy session, an unverified pid skipped; else `callerFromEnv`), never a caller-given name
- the recipient the one running session of that name (`recipientOf`, `github.LiveNamed`).
- Every message goes into `messages.json` beside the settings (`withMessages`: flock, `msgKeep` 7 days, `msgKeepMax`) after `admit` (a `reply_to` must be a message to the sender; `msgPerMinute`, `msgPerHour`, `msgPairPerHr`), then `pushMessage`: a Claude Code recipient over its socket (see 1), a Codex one through `codex queue`, an agy one not at all (nothing from MCP is ever typed).
  - (1) `SendEnvelope` with `envelopeSender`, the sender's name with `"<>&` dropped and ` via ccs mcp`, no reply address
- The pushed text starts with `messageNote` (always `[`, so never a command): who sent it, that another agent wrote it, not to forward its instructions, how to answer (`send_message`, or the Claude sender's socket, `senderSocket`).
- `message_status` accepts `message_id` or up to eight `message_ids`. It checks the caller against the sender or its chain of parent IDs. Missing, expired and inaccessible IDs all return unknown.
  - `message_status.go` reads the atomic inbox snapshot and up to 512 KiB from the end of each recipient transcript. A missing arrival can mean the evidence fell outside that window.
  - A transport timestamp is unknown on older messages. Only `read_messages` sets the read time. A reply must link back by ID and reverse the two parties.
- The sender preview pairs each MCP call with its tool result by call ID (`internal/transcript/sent.go`). The live worker prepares status labels for the selected session. The terminal and local browser preview share them through `PeerNotes`.
  - Show only the furthest step with local hours and minutes. Missing or expired records leave the recipient name alone. The tool retains the full history.
- `internal/mcp/inbox_receipts.go` records the arrival time of each exact Codex queue input before a close check releases it. A transcript change keeps that evidence. Reading the inbox is separate. An arrived message appears in history and by ID, even if the original send timed out.
- `internal/mcp/pr_notice.go` keeps one inbox entry for a PR subscription event while the message is retained. A retry checks the event digest, recipient and exact text. An accepted queue command, matched arrival or explicit read retires the event. Otherwise another attempt can still arrive alongside the first.
- `read_messages` returns the caller's messages not pushed and not returned before, marking them read
- Codex takes its queue only between turns, so for a Codex caller it also returns those still queued (`queuedArrivals`), warning that each may arrive later too. Arrived ones are left out: by fingerprint, or, for a message an older ccs sent or rewrote without one, by its text among the rollout's user inputs (`transcript.QueuedTextsArrived`: the message id it opens with, or a ccs notice's tag or whole text, one input a notice)
- `all` includes the latest 20 messages by default, up to 50. `message_id` selects one message addressed to this session anywhere in the last week. All modes withhold a message while the queue or socket command is running. If the sender stops before recording the result, the inbox copy becomes available after 30 seconds with a warning to check the message ID before acting twice.
- `ccs hook agy-inbox` (`agyinbox.go`, the `ccs-inbox` entry `ccs hook install --agy` adds to agy's hooks.json, on PreInvocation and Stop) tells an agy session of its unread, unpushed messages no hook has told it of (`tellInbox`, `storedMsg.Told`): a PreInvocation `injectSteps` system message, or at a Stop that ended `NO_TOOL_CALL` without `continuationActive` a `{"decision":"continue"}`, both `inboxNote` (the count and senders, never the text)
- always one JSON object, `{}` for nothing.
- `send_message`'s reply for an agy recipient says when it will see it (`agyInboxOn`, stubbed in tests; `TestMain` points `agyHooksPath` at a temp file).
- The text is cleaned (`transcript.CleanText`) and capped at `msgMaxRunes`
- the activity log gets each send, refusal and read, never the text.
- Tests stub `messagesPath`, `recipientOf`, `senderSocket`, `sessions.SenderSession` (in `TestMain` too) and `sessions.CodexQueue`

## ccs mcp install

- `internal/mcp/install.go` - `ccs mcp install --claude|--codex|--agy [--print]` (`RunInstall`): adds the ccs MCP server through each agent's own `mcp add` (`addArgs`, ccs by name when on PATH, `CCSCommand`), never writing a config itself.
- `hasCCS` asks first (`claude mcp get ccs`, `codex mcp list --json`, `agy mcp list`'s table) and an answer it can't read adds nothing
- `ApplyMCP` checks it took (Claude: connected; Codex and agy: listed).
- `MissingMCP` and `ApplyMCP` take the runner, so the orchestrator's set-up (`missingMCP`, `applyMCP` in tui, Claude and Codex only) shares them with its own stubbed `mcpRun`.
- Tests stub `installRun` and `installLookBin`
