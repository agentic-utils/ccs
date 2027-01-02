---
title: Transcripts: parsing, messages, tokens
read_before: changing internal/transcript/, or anything read from a transcript
---

# Transcripts: parsing, messages, tokens

## The package

- `internal/transcript` - Claude Code and Codex transcripts as `Conversation`s: folded steps (`steps.go`: `FoldItems`, `PlanFolds`, `MsgStep`, `ToolStep`, `AnchorMsg`, `TeammateBlocks`, `AskAnswerText`), the one plan of which items a turn's fold hides, drawn by the TUI preview (`tui/steps.go`) and ccs serve's session page alike
- full and incremental parsing behind `ParseCache` (`ParseLine`, `ParseAppended`, `ParseCodexFile`), `GetConversations`, search text and the search rule (`QueryMatches`, `MatchRank`), background tasks and subagents as recorded, spawned sessions, PR links in gh output (`GHPRCall`, `GHOutputPRs`), messages between sessions (`PeerRef`, `CcsNote`), a message's plain text (see 1), token figures and prices, and `ccs prune` (`RunPrune`, `PruneFile`).
  - (1) `CleanText`: the one cleaner for anything drawn on the terminal, transcript text, topics (`GetTopic` cleans), PR titles and `!` command output alike: escape sequences go whole, 7-bit or C1 (UTF-8 U+009B or a raw 0x9b byte, rewritten to ESC [ by `sevenBitC1` so `ansi.Strip` takes the whole sequence), invalid UTF-8 becomes U+FFFD, C0 but newline and tab, DEL and C1 are dropped (see a)
    - (a) a tab stays in the text but is never drawn raw: the TUI lays text out only after `expandTabs` turns tabs into spaces to the next stop, and `clampFrame` turns any left into a space, since ansi width counts a tab as no cell while the terminal skips cells, tearing the row
    - `needsCleaning` is the allocation-free fast path that returns clean text as it was, `HarnessNote`, `ChannelParts`, `PeerParts`, `StripImageNote`, `StripArtifactNotice`: Claude Code's `<artifact-content-authored-by-others/>` tag and the one line after it, a notice for the model, hidden wherever ccs shows a message to a person (the preview, queued messages, triage reasons, ccs serve) and left out of search text, HITS and matches, never of what is stored or sent
    - `read_session` keeps it through `PeerPartsForModel`
- Its `TestMain` points the `state` paths and `CodexHome` at a temp folder

## Live Codex conversations

When a rollout grows, `parseCodexWithInputs` checks the entire previous byte prefix against the saved digest. Only an exact match at a complete line boundary lets the reader reuse the messages and decode just the new records. It still reads the old bytes. A rewrite, shorter file or unfinished last line needs a fresh parse. Each reader keeps its own question and input pairing state so later answers and delivery receipts cannot change a displayed snapshot. The cache retains the last usage report for deduplication across reads.

## First load, recent first

- With Codex or agy history alone, a missing Claude projects folder is optional. Once seen, its path hash marks a file beside the settings so a later disappearance fails the scan even after a restart. A dangling projects symlink always fails.

- First load, recent first: `tui.Main` parses only what `transcript.PlanFirstLoad` puts first (written within `firstLoadDays`, 7, or a running Claude session's, from `sessions.ClaudeRunning`: session files with a live pid, no lsof) through `transcript.ScanFiles`, and counts the rest of the window as `model.restPending`
- `Init` sends `loadRestMsg`, which starts an early full scan (`startRefresh(true)`, ParseCache holding the first part) whose `refreshMsg` brings the rest in through `applyRefresh` (the selection kept on its session) and `restLoaded`
- one that doesn't land is asked again after `restRetry`.
- Until then the header says `loading N more`
- search and Tab cover what has loaded
- an update restart's selection among the rest (`restoreSel`, taken only while the selection is still `restoreFrom`) and the reopen offer (`reopenWait`) wait for it.
- `sessions.LiveSessionPIDs` runs alongside the load

## Loading conversations

- `getConversations(cutoff, maxSize)` - Loads conversations from `~/.claude/projects/` with filters
- project folders whose names start with a dot are never read (`HiddenProjectDir`), and a session id found in several project folders gives one row, from the transcript written last (`newestPerSession`).
- Lookups by id go through `transcript.TranscriptPath`, which follows the same rules (one listing of the projects folder and a stat a folder, never a glob, which reads every folder's whole listing).
- A session's `Cwd` is the folder it started in unless that is gone and a later user line's folder exists (`resolveCwd`, `DirExists`)
- `ccs sessions` also takes a live process's folder when the recorded one is gone

## Parsing one file

- `parseConversationFile(path, cutoff, maxSize)` - Parses JSONL files, skips by mtime/size

## Incremental parse

- `transcript.ParseAppended()` / `transcript.consumeLines()` - incremental parse: seek to `ParsedBytes` (end of the last complete line) and parse only appended lines.
- Lines come from a pooled 1MB reader (`bigReaders`) through one reused buffer, so nothing `ParseLine` keeps may alias a line
- `TestConsumeLinesMatchesReadBytes` holds it to a plain ReadBytes loop, and with `CCS_EQUIV_DIR` set, over a real projects folder.
- The scan runs one worker a core (`scanFiles`).
- A line caught mid-write isn't applied, so parsing resumes at it
- full reparse only if the file shrank (prune) or an unterminated last line *was* applied as a record (`TailApplied`).
- The search text stays identical to `transcript.SearchLowerOf` (which ends with the last timestamp): new messages swap that suffix and lowercase only the new part (`transcript.appendedSearchText`)
- anything else rebuilds.
- Live reads run in parallel with a per-tick deadline
- a read still stuck from an earlier tick isn't restarted (`sessions.LiveReads`)

## Which copy wins

- `Conversation.readAt` / `keepNewer()` - every parsed copy records when it was read from disk
- between a full scan and the live tick the later read wins (in both directions).
- Size can't decide it: a prune legitimately shrinks a file

## The parse cache

- `transcript.ParseCache` - Reuses parsed conversations whose file size+mtime are unchanged, so refreshes only reparse changed files

## The one search text

- `Conversation.SearchLower` / `transcript.SearchLowerOf()` - the only stored search text: `transcript.SearchTextOf` lower-cased, built part by part into one buffer (equal to `strings.ToLower(SearchTextOf(c))`, `TestSearchLowerOfEqualsLoweredSearchText`).
- There is no original-case copy (a second copy of every message beside `Messages` was a quarter of the list's heap)
- matching only ever reads the lower-cased one, and `ccs --dump` builds `SearchTextOf` on demand.
- `listItem.searchLower` shares the same string

## A session's topic

- `shell.go` - `ShellParts` reads a ! command and its output from a user message: Claude Code's `<bash-input>` line, then its `<bash-stdout>`/`<bash-stderr>` line (HTML-escaped, so unescaped and cleaned), or Codex's one `<user_shell_command>`, with its exit code. `MsgStep` makes both anchors, so they never fold as steps
- `transcript.GetTopic()` - Title, else first real user message (skips tag-wrapped harness text and `transcript.UntypedOpener`s: an interrupt marker, a compaction's summary, a caveat, another session's message, a launch preamble, the list `report.go` shares; shows `/cmd` or `! cmd` for command-only sessions, the latter by `ShellParts`), else `FallbackTopic`: the folder's base name and start day (`api · 3 Nov`), else the session id (always searchable)

## Compaction summaries

- `transcript.RoleCompact` - a user line with `isCompactSummary` (a compaction's summary, "This session is being continued…") is a `compact` message, not `user`: the preview and ccs serve draw it as one dim folded note (see 1), it folds as a note (`MsgStep`), `read_session` labels it as not typed by the user, and `FinishParse`'s `LastTimestamp`, `LastSaid` and the topic skip it, so it never counts as anyone speaking
  - (1) `transcript.CompactNote`, `▸ compacted · summary of the conversation before`
    - a search hit in it unfolds it in the preview

## Queued messages

- Queued messages (`internal/transcript/queue.go`): Claude Code's queue-operation lines (see 1) kept as `Conversation.Queue` (`QueuedMessage`, text cleaned in `noteEnqueued`, `key` the raw `queueKey`: a cross-session message's body, whitespace collapsed, matched exactly, never drawn).
  - (1) enqueue with content
    - remove with content and a reason, `absorbed_mid_turn` then that message's `queued_command`
    - popAll / popOne per message pulled back to edit
    - dequeue with no content, then the user line holding it
- A remove or pop drops by content (`noteRemoved`; an absorbed one's key waits in `queueTaken` for its `queued_command`, so the same text queued twice keeps the second), a user line or `queued_command` drops the one it is (`noteUnqueued`)
- harness text and channel events are never queued.
- `QueuedNow` is those enqueued after the last turn end, since a turn that ends with messages queued takes them in at once: an older one is one never seen taken in (a slash command).
- The preview draws them last (`queuedLines`: `❯` text or `From <name>`, then a dim `⎿ Queued`; not in a search), only while the session is busy or waiting (`queuedShown`), and `ccs sessions` rows carry `queued` (`QueuedMessage.Plain`)
- not `read_session`.
- Not messages: counts, unread, done, WHEN and the search ignore them.
- Codex rollouts record no queue

## Artifacts

- `transcript.ArtifactsOf()` / `artifactLines()` / `artifactLinks()` - a session's artifacts: the claude.ai pages (`transcript.ArtifactURL`, `claude.ai/artifact/<id>` or `claude.ai/code/artifact/<uuid>`) an Artifact tool call published (not an asset upload), opened or read, from that call's result only, never an address mentioned in text (see 1)
  - (1) `noteArtifactCall` keeps the call in `artifactCalls`, `noteArtifactResult` takes the address and title from the result line's `toolUseResult` (`url`/`title`, a read's `read.url`/`read.title`), else, as after `ccs prune` strips it, from the result's text (`Published … at <url>`, `Opened the Artifact at <url>`) or the call's `url`, its `title` or `file_path` name
- an error result counts for nothing and a successful delete drops it.
- Kept on `Conversation.Artifacts` (`Artifact`: URL, Title, Ts of the latest call, Published), so the incremental parse carries them
- subagents' (`<session>/subagents/` and its `workflows/*/`) are read incrementally at most every `subagentArtifactsTTL` (`SubArtifactCache`).
- The preview header's `Artifacts:` line (after PRs) links the latest (`LatestArtifact`), grey `· opened` when the session didn't publish it, then `· N more · ^O all`
- ^O lists them all after the PRs, newest first, `◇ title`

## Channel events

- `transcript.ChannelParts()` / `transcript.isChannelEvent()` - events a channel plugin pushes in (`<channel source=… event=…>`: PR events, Slack; marked meta, so kept explicitly, from a user line or a `queued_command`) are `Role: "channel"` messages: one dim line `← pr-events: two-inc/x#14: PR merged by y` as in Claude Code's terminal, linked to the event's address (so ^O lists it), stacked with other notes
- the body stays folded unless a search hits it (no per-message expand key exists).
- They're searchable and in `read_session`, but aren't the session speaking: `transcript.FinishParse` leaves `LastTimestamp` on the last real message and `lastSaid` skips them, so an event never marks a session unread or hides a question

## Teammate messages

- `transcript.TeammateBlocks()` - messages from teammate agents (`<teammate-message teammate_id=… summary=…>`, several per message, optionally after "Another Claude session sent a message:") show one `From <id> · <summary or status>` block each
- a JSON status report is unpacked (its `result`/`message` rendered as markdown), and a status with nothing to read (idle, shutdown) is one dim `▸ id · status` line

## Age

- `transcript.FormatAgo()` - the grey row's age: time since the last message (`now`, `5m ago` ... `1y ago`), recomputed each frame
- replaces the absolute date in the list (full timestamps stay searchable)

## Context tokens

- `transcript.FormatTokens()` / `Conversation.ContextTokens` - the grey row's and summary's context: context size as of the last reply (input + cache reads + cache writes from its `usage`; zero-usage placeholder replies skipped)

## Context window colours

- `transcript.ContextWindow()` / `transcript.CtxColour()` - the summary's context traffic light (green/yellow/amber/red/flashing, thresholds scaled to a 200k or 1M window inferred from the model, or proven 1M by a context over 200k)

## The model in use

- `Conversation.ActiveModel` / `transcript.ShortModel()` - the model in use: the last reply's `message.model`, or a later `/model` switch parsed from its logged `Set model to …` output (`Model1M` when it names a 1M-context model).
- The summary shows it short (`opus 5.5 1M`)
- the preview shows it exactly, noting a switch since the last reply

## Usage and cost

- `sessionStats()` / `TokenUsage.Effective()` - preview header: model, context of window, summed usage (one reply spans several lines with the same `message.id`; counted once), effective tokens (1x input, 1.25x 5m write, 2x 1h write, 0.1x read, 5x output) and cost at `transcript.PricePerMTok`
- The Codex Tokens line sums `last_token_usage` into `Usage` and `Reasoning`. Skip a repeated reading only when the same non-zero running total confirms it.
  - `transcript.openAICost` prices each request using `transcript.openAIPrices` (standard tier per model, long-context rate above `longAbove` input tokens, with date and source URL).
- A model not in the table shows tokens and "no price for <model>", never a guess
- the last surfaced API error (`isApiErrorMessage`) until a later successful reply, also shown as a red `!` in the list

## Pruning a file

- `transcript.PruneFile()` / `transcript.pruneStream()` - Shrink a conversation by dropping duplicate/redundant data (never touches user/assistant lines)

## The bin

- `bin.go`: ^X D's bin, `ccs-bin` beside the projects folder (`BinDir`): Claude Code cleans up inside the projects folder, and beside it is the same disk, so a move is a rename.
- An entry is a folder (0700) named by time and session id with `meta.json` (0600), the transcripts and the session's own folders (subagents, saved tool output). Every copy of the transcript under other project folders goes too, or the copy would take its place in the list.
- `BinConversation` moves all of it or none; `Restore` never writes over anything; both hold the bin's flock.
- `SweepBin` and `Erase` only touch folders named as `binEntryName`. `BinKeep` is `bin_days` in settings.json (`state.BinDays`), 30 when missing or not a whole number above 0.
- `pruneLine` keeps structured results with `answers` or `annotations` because a question’s visible result may only say it was answered. Both the CLI and the shrink action use this rule.
- `pruneFile` streams to its own temporary file and holds the bin lock during backup and replacement. It checks the original file, size and modification time before the swap and preserves the timestamp so an older copy stays older.
- `shrink.go`: `ShrinkConversation` keeps a pruned transcript's original in the bin as a second link to the same file, so nothing is copied. Kept `OriginalKeep` (3 days), at most `OriginalsMax` (2GB) in all but always the latest.
- Such an entry has `Shrunk`, the size and time of the file that took its place; it goes back only while that file is unchanged, or what was said since would be lost.
- Delete, shrink, prune and restoring an original check for an open or starting writer immediately before moving or replacing the file. A subagent's file belongs to the parent session. An unavailable process list stops the replacement. Dry runs and unchanged files need no process lookup.
- Shrinking dates each backup under the bin lock and removes it under that lock if the swap fails. A sweep takes the same lock for both the retention decision and deletion, so a concurrent restore cannot change which original is newest.
- Pruning reports zero savings if re-encoding would make the file larger.
- `bin_cli.go`: `ccs bin`.

## ccs prune

- `transcript.RunPrune()` - `ccs prune` subcommand driver
