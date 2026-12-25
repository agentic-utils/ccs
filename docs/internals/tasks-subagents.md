---
title: Background tasks and subagents
read_before: changing how running tasks and subagents are read, counted or listed
---

# Background tasks and subagents

## Background tasks

- `transcript.noteCall()` / `transcript.noteResult()` / `transcript.noteEnds()` / `runningTasks()` / `taskLines()` - background tasks: Bash run in the background, Monitors and Workflow runs (subagents are counted apart, under "Subagents", so never twice; a workflow's agents in `subagents/workflows/` aren't read, the run is one task until its notification, gaps between its phases included).
- A Bash, Monitor or Workflow call (`conv.calls`) becomes a task (`conv.tasks`, `transcript.BgTask`) when its result starts with Claude Code's own words for it ("Command running in background", "Monitor started" with its expiry, "Workflow launched in background" with its `Summary:` line as the description)
- anywhere else in a result it's only output mentioning them.
- A `<task-notification>` line marks one completed, failed or stopped by its tool-use id.
- Running = no end yet, the session open in claude, started after its current claude process (`lastScan`'s procStart: a resume or exit takes tasks with it unreported), and a monitor not past its expiry.
- A task killed without a notification still counts as running (its output file ends "[killed]"; not read).
- The preview's summary line shows `⧗N` in its own light blue (`transcript.TaskColour`; list rows don't) and its details list up to `transcript.MaxTaskLines` with kind and age, then one line counting the ended

## tasks.go

- `tasks.go` - which of a session's background tasks and subagents are running (`runningTasks`, `runningSubagents`) and the preview's Tasks and Subagents lines (the summary line's ⧗N and ◆N are in `headerSummary`; list rows show no running counts)
- reading them from the transcript is `internal/transcript`

## Subagents

- `transcript.SubagentsOf()` / `runningSubagents()` / `subagentLines()` - a session's subagents (Agent tool, async or teammates), from the `meta.json` Claude Code writes beside each transcript in `<session>/subagents/` (name or description, `finished`), started at the transcript's first line
- read at most every `transcript.subagentsTTL` (2s; a meta.json parsed again only when its time changes, a start time kept once a line gave it) per session, and once none has written within `SubagentIdle` (`subagentsRead.quiet`) only when the session's transcript grows or its subagents folder's time changes (one stat; a quiet subagent wakes only through its parent).
- Each also has a row of its own (`subagents.go`): every live tick, off the UI goroutine, `liveCmd` hands the live Claude sessions (`subagentParents`; headless ones only with --all) to `subagentRowsFor`, which keeps those `listedSubagent` says (started by the current claude process; not finished, or finished within `closedCooldown`) and reads each through `transcript.SubagentConv` (see 1), under `sessions.LiveReads` (`subagentRowsKey`) and the tick's deadline
  - (1) `Kind` `transcript.KindSubagent`, `SessionID` its `agent-<id>`, `ParentID` its session, titled by its meta.json
    - read whole once, `transcript.SubagentReads` counts that, then only appended lines via `ParseAppended`
- `applySubagents` rebuilds the rows when the set changes and hands grown ones to `applyLive`, `applyRefresh` keeps them (the scan never lists them) and `m.subagents` keeps their meta for `subagentAliveRow` and `subagentTitleColour` (amber writing, plain idle, grey finished).
- Nothing is read while drawing.
- A row is read-only: no message box (not live), Enter opens its session (`resumeCmd`/`focusCmd` swap in `subagentParentOf`), ^F and ^X D/E/X/P/S are refused with `subagentNote` (`refuseSubagent`)
- `AgentGlyph` gives it a pink ◆ and the grey row and preview say `subagent`.
- The session's preview keeps a pink `◆N` running count beside the ⧗ on its summary line (`transcript.SubagentColour`; list rows don't show it) and a Subagents block in its details: one line per running one (at most `transcript.MaxTaskLines`, with age), then a count of idle, finished and ended with the session.
- Running = not finished (see 1), the session open in claude, started by its current claude process (`procStart`: a resume or exit takes them with it), and its transcript written within `transcript.SubagentIdle` (10 min), or quiet inside a tool call (see 2) for under `transcript.SubagentCallMax` (2h) (`transcript.SubagentWorking`)
  - (1) older Claude Code wrote no flag
    - a finished one whose transcript was written over `transcript.subagentResumed`, 5s, after its meta.json was resumed by a SendMessage, since Claude Code leaves the flag set
  - (2) `Subagent.OpenCall`: its transcript's last `openCallTail` bytes end with a `tool_use` that has no `tool_result`, read through `openCall`, cached by size and time, only for an unfinished one quiet past `SubagentIdle`
- alive but quiet longer with no open call is idle (a teammate waiting for work or shutdown).
- A subagent with an open call keeps `SubagentsOf` from treating the session as quiet, since the call returning wakes it without its parent writing.
- A start time comes from the first of a transcript's first lines with a timestamp, else its file date

## subagents.go

- `subagents.go` - Claude Code subagents as list rows of their own, nested under their session (see "Subagents")
