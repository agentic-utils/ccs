---
title: Triage, reaping and the orchestrator report
read_before: changing how a session is judged busy, idle, stalled or done, reaping, the scorecard or tree caps
---

# Triage, reaping and the orchestrator report

## Triage, session events, todo nudges and reaping

- Lapsed logins and unanswered turns, which triage also sorts, are in [hooks.md](hooks.md).
- `ccs sessions --triage` and MCP `session_triage` (`internal/mcp/triage.go`): an idle or stalled row whose open todos are all blocked (`TodosOpen`, `TodosBlocked` from `List.OpenSplit` across all names held by this session in `ListsFile.FindAll`) is moved to waiting_on_external by `allBlocked`, naming the first blocked item.
- Todo nudges (see 1): a stalled row with open todos nothing blocks (`ListsFile.UnblockedOpen`) is sent `todoNudgeText` through `sendTodoNudge` (see 2) at most every `todoNudgeEvery` (see 3), a failure retried after `todoNudgeRetry`, recorded in `todo-nudges.json` (`todoNudgesPath`), each a `session_nudged` or `session_nudge_failed` event. A Codex queue timeout emits `session_nudge_unconfirmed` and keeps the normal interval and API backoff.
  - (1) `internal/mcp/todonudge.go`, `nudgeTodos` from `WatchSessions` when `SessionTickOpts.NudgeTodos`, set unless `--no-nudge`
  - (2) `github.SendNudge`: the socket with `NudgeNote`, `codex queue`, or an agy session's `read_messages` inbox (`github.AgyInbox`)
    - stubbed in `TestMain`, which keeps the real one as `realSendTodoNudge`
  - (3) 1h
    - `todoNudgeWait` doubles it for each nudge sent while the row's `APIError` is set, `todoNudgeRec.ErrNudges`, up to `todoNudgeErrMax` (8h), reset once a row for it is not busy with no `APIError`
    - the first skipped pass of each wait goes to the activity log, `SkipLogged`
- each live session in one bucket, plus, in `TriageRows` only (not ccs watch's events, reaping or `orchestrator-report`), a row per launch still starting (see 1): past `sessions.StartingGrace` (30s) waiting_on_user, "stuck before registering: answer it in its tab", else working, status `starting`, no session id, its parent from the launch record
  - (1) `withStarting`, `startingTabs`: `sessions.StartingTabs`, every launch folder whose `starting` marker `startingOnWith` still holds, one `registeredTTYs` scan for all
    - `StartingTab.Kind` from its launcher's last exec line, `launchKind`
- tested in order by `classify` (see 1), the reason quoting the deciding sentence of its last message (`matched`; `asksToRun` and `waitsOnYou` in `handsover.go`, each match read in its clause by `handsOver`, which skips negated, quoted, past and described ones, so a new phrase goes in with made-up sentences for both sides in `TestHandsOver`; `notForYou` and `waitsExternal` (waiting_on_external, "says: ..."), `saysFinished`/`saysNotFinished`/`pendingDone`)
  - (1) waiting_on_user, working, waiting_on_external, done, stalled, idle
    - `bucketOrder` lists them
    - a `shell` status is Claude Code's idle with a background shell, never working
    - a busy turn with nothing written for `HungAfter` and no subagent, `quietTurn`, is stalled
    - a turn that ended on an API error with nothing said after it (`endedOnError`, `TriageRow.APIError`; `LastError` keeps Claude Code's `apiError`, such as `computer_slept`, through `transcript.apiErrorText`) is stalled at once unless a task, subagent, wake-up or wait_until mark will start its next turn
    - and `reapBlock` never closes a busy or shell one, nor one whose turn ended on an API error, nor one restarted or resumed (messages from before its claude process started) within `ReapResumeGrace` (30m) of that start, or that hasn't spoken since, or whose last message is ccs restart's notice (`resumeHold`, `TriageRow.resumeHold`), nor one ccs watch hasn't seen before or first saw under `ReapResumeGrace` ago (see a), since idleness nobody watched (the watcher not running, the Mac asleep) says nothing about whether it is done
      - (a) `firstSightHold`, `reapContext.seen` from `watchFirstSeen`: `sessionEventRec.First`, an ended record being a new sighting
        - `TestMain` stubs it as known long ago and keeps the real one as `readWatchFirstSeen`
    - `markReapableWith` puts every block but the idle timer, `notIdleLongEnough`, in the reason
- a `wait_until` mark (`waituntil.go`: `ccs wait-until`, MCP `wait_until`, `waits.json` beside the settings by session id under a flock, `withWaits`, `activeWaits`, `parseUntil`, at most `waitMax` 30 days; stub `waitsPath` and `sessions.CallingSession` in tests) makes it waiting_on_external until then, in triage and the Stop hook alike
- `standingOrchestrators` (from `triageRows` and the Stop hook) moves an orchestrator (`reapContext.orchestrates`: `isOrchestrator` or the `ccs orchestrator` one) out of done and stalled, to waiting_on_external with sessions running under it, else idle, open PRs from `ownedPRs` (see 1), the ones it calls ready asked of GitHub again (see 2), since ccs watch passes every few minutes and a session that merges its own PRs ends its turn before the next pass
  - (1) `github.OpenPRsByOwner`: saved state and claims read only, never pruned, by `github.OwnerKey`
    - stubbed in tests
  - (2) `recheckReady`: `prsNow`, `github.PRsNow`'s one GraphQL query for every ready PR, within `readyRecheckWait`, 2s
    - merged or closed ones dropped; one in a merge queue or set to auto-merge becomes waiting, so it never needs the user's go
    - GraphQL and not the REST pull: joining a queue turns `auto_merge` off, and REST doesn't say a PR is queued
    - no answer: in the Stop hook, what the turn's own `gh pr merge` calls did (`turnTail.mergeSet`), else the state's word. An answer of only open beats the turn's calls, since the queue may have dropped it
- the Stop hook does the same for its session, and neither `WatchSessions` (`triageRows`, recheck off) nor ccs serve's pages (`SavedTriageRows`) do.
- `WatchSessions` is `github.SessionTick` (set in `cli.go` before `ccs watch`), which `sessionTicks` runs at once and then every `--interval` on a clock of its own, never after a PR pass (a pass stalled on GitHub, or a Mac sleeping through one, would leave the sessions unwatched for hours; `--once` runs it after its pass), stopped and waited for before `RunWatch` returns.
- It triages, reading only the live transcripts, each pass only their new lines (`liveConversations`, `watchConvs`, `ParseAppended`), and writes `session_stalled` / `session_done` once per stretch of idleness (see 1), and `session_active` when one leaves a stall or finish (`sessionEventRec.State`, `StateAt`, `Since`), `session_started` for a session not seen before (none on the first scan ever, an empty record) and `session_ended` once it is missing from `endAfterMisses` (2) scans in a row (a record from before names were kept ends silently).
  - (1) `sessionEvents`, keyed by `IdleSince`, kept in `session-events.json`, a session missed by a scan remembered for `sessionEventKeep`
    - `--no-session-events`, `--stall-after`
- `github.SessionTick` takes `github.SessionTickOpts` (StallAfter, ReapAfter, Now)
- with a ReapAfter (`--reap-after`, 10m; 0 with `--no-reap`) `reapIdle` (`internal/mcp/reap.go`) starts, in the background (`reapWG`; `DrainReaps` is `github.SessionTickDrain`, run before `ccs watch --once` exits), `reapClose` (`sessions.Close` with its `Why`)
  - for each row `reapBlock` allows, which must be all of: Claude or Codex (reapCodex requires a fresh completed handover and rechecks before signalling)
  - with a recorded parent (a session the user started is never reaped)
  - Multiple running copies of either the worker or its parent prevent a handover. Triage names the hold and the next scan can try again once each has a single process. A Codex child waits for the recorded parent ID to be present under a unique name. If the parent disappears before the first handover notice, the next scan can try again. Once a notice may have been delivered, the normal retry delay still applies.
  - `reapStartBlock` waits for an idle Codex parent. A parent with a pending question or an unknown status might still be working. For a missing transcript, triage uses the live Codex name that links the parent to its children. Only one child per idle Codex parent begins a handover per scan, and `reapParents` reserves the parent until that attempt finishes. The next scan checks again without the failed-close delay. Once the handover starts, `reapBlock` still checks the child. The parent may be busy processing the receipt.
  - not the orchestrator (`reportTopID`), not an orchestrator of its own (see 1), not pinned (`pinnedSessions`, the marks file's `pinned`)
  - readable pins and task lists. A decoding error prevents a close even when the file is valid JSON.
  - in bucket idle, stalled or done, with no open todos, no open PR, no tasks, subagents or schedules, no teammate process (see 2)
  - no running children (rows naming it as `Parent`), idle at least ReapAfter, and no Slack thread claim (`threadClaims`, `github.ThreadsOf`)
  - (1) `isOrchestrator`: a launch-parents record names it as parent, by name or id, even with every child closed (`hadKids`), or its name is `orchestrator` or ends `-orchestrator`
  - (2) `teammateProcs`: a process in `proc.PsTree` with `--parent-session-id <its id>`, `parentSessionArg`, since a tmux teammate writes no meta.json
- The first scan checks for unread or unconfirmed inbox deliveries before reserving a handover. Recheck the Codex parent’s live status and outstanding inputs at dispatch. If either prevents the first notice, release the reservation without a retry delay. A Codex inbox hold found before dispatch releases the reservation. A possible dispatch still keeps the retry delay, even across a watcher restart.
- After a marked Codex handover, a late append containing only complete `token_count` events (at most 1 MiB) can pass the guard. The original file and all its bytes must still match. Watch repeats every live check, then checks that the new snapshot is unchanged and still within the handover deadline.
- never one in `reapBusy`, nor one whose close failed within `reapRetry` (1h).
- For a Codex worker, a claimed PR without a recorded merge blocks scheduling. Triage names the PR. This check uses local records and reserves no handover. The checks during the handover still read fresh records.
- For a Codex child or parent, `reap-delays.json` records the attempt before sending a notice. A restart keeps the retry delay. Success clears it and a failed attempt starts the hour from its end. This check can only delay an automatic close.
- Each writes an activity log line and, once the close ends, `session_reaped` (`SessionEvent` with `Parent`, `Outcome`) only when it really closed, else `session_reap_failed` (with `Error`)
- both in stats.
- `markReapable` (from `triageRows`, at `DefaultReapAfter`) sets `Reapable`/`ReapBlockedBy` on idle, stalled and done rows, and adds "idle with N open todos, so it won't be closed automatically" to the reason.
- Tests stub `reportTopID`, `pinnedSessions`, `threadClaims`, `teammateProcs` and `reapClose`.
- Wake-ups come from `internal/transcript/schedules.go`: each `ScheduleWakeup` and `CronCreate` (`Schedule`, from the result line's `toolUseResult`: `scheduledFor`, `nextFireAt`, `recurring`, `durable`; else the input and the result text), ended by a stop, a later wakeup or `CronDelete`
- `PendingSchedules` keeps those set by the current process (unless durable) still ahead, and a one-shot due under `OverdueWake` (1h) ago with no message since (`Schedule.Overdue`, "due Nm ago, not fired yet"): Claude Code's timers stop while the Mac sleeps, so it fires only on waking

- `mcp.StuckOf` (`stuck.go`) reads the same rules (login lapsed, no answer, `HungAfter` with no subagent, ended on an API error with nothing to start the next turn) for the list, Tab, ^Y and the header (tui `stuck.go`, `isStuck`), so all agree: change them with `classify`, and `TestStuckAgreesWithTriage` checks it

## The orchestrator report and scorecard

- `ccs orchestrator-report` and MCP `orchestrator_report` (`internal/mcp/report.go`, `RunReport`, `reportCall`): `BuildReport` scores each orchestrator (see 1) from `pr-events.jsonl` (`readReportEvents`; a PR's owner is its `new` event's `opened_by`, else its first `claimed`) and its own transcript (see 2).
  - (1) `orgTree`: every parent in `launch-parents.json` via `sessions.LoadParents` is a node, but only `OrgNode.Orchestrator` ones get a scorecard (`BuildReport`, `dailyScorecards`): the session in orchestrator.json, `reportTopID`, and a parent with a record `sessions.ParentRec.Launched` counts (see a) whose child isn't a claude -p run or teammate (`reportChildSpawned`, `transcript.StartedSpawned`, the first user line)
    - (a) source "" launch or adopt, `default`, `reorg`, `handover`, `switch`, or `start` with `Via` `process` or `launch_session`
      - never `brief`, `reorg-run`, `start` via `command` or a `start` with no `Via`
    - a worker's children still count in the subtree above it
    - the top one answers for every session and PR, the others for their `subtree`
  - (2) `readOrchTranscript`: only lines stamped in the period plus `responseCap`, skipped before parsing
    - the user's own messages via `typedByUser`, including ones typed in ccs (`viaCCS`, meta once handed over) and queued mid-turn
    - its text and tool calls
- `score` counts response (`needsResponse` events to the first mention of an `eventKeys` key, missed past `responseCap`), stalled minutes, done to close, `idleNudge` and `correction` matches (quoted in `Quotes`), `handsOn` calls (`handsOnBash`) and `ccsBash`, merges and ready to merged
- live counts and the depth breach (`sessions.MaxDepth`) only when the period ends now
  - `sessions.SuggestedSpan` (6 direct) is advice: past it the `sessions now` row says so, with no breach
- `withPrevious` attaches the newest earlier day's file, under its name or any with its session id (`previousScorecard`: a renamed one's old folder), and saves this one (`reportDir`, `reports/<name>/<date>.json`)
- event names are read as the session's name now (`nameNow`)
- `formatScorecard` prints ▲/▼ by `trend`.
- Tests stub `sessions.ParentsPath`, `reportTopID`, `reportDir` and `transcript.GetProjectsDir`.
- The daily scorecard (see 1): on the first session tick at or after `ScorecardAt` past local midnight (see 2), under a non-blocking flock on `scorecards.json.lock`, it reads `scorecards.json` (see 3)
  - it takes the `orgTree` nodes not sent today, by name or session id, and not failed within `scorecardRetry` (15m), and only if there are any scans the sessions (see 4)
  - it then builds `BuildReport` for just those (`ReportOpts.Names`) over `scorecardPeriod` (24h) with `withPrevious(…, true)` and sends each `scorecardText` (one line, then `formatScorecard` in a fence) through `sendScorecard` (see 5), writing `scorecard_sent` / `scorecard_failed` (`ScorecardEvent`).
  - (1) `internal/mcp/scorecard.go`, `dailyScorecards`, from `WatchSessions` when `SessionTickOpts.Scorecard`
  - (2) `scorecardDue`
    - `--scorecard-at` HH:MM, `github.ParseScorecardAt`, default `github.DefaultScorecardAt` 09:00
    - `--no-scorecard`
  - (3) `scorecardsPath`, `scorecardRec` per orchestrator name: the local `Day` sent, its `SessionID`, `Failed`
    - `renameScorecards` moves one to its session's name now
  - (4) `liveOrchestrator`: the recorded id, else the one running session with its name
    - Codex and agy skipped
  - (5) `SendEnvelope`, `scorecardSender` "ccs watch", `ScorecardNote`
    - no reply address, never typed
- `SessionTickOpts.NoEvents` (`--no-session-events`) skips everything else in the tick, so the scorecard has its own switch.
- Tests stub `scorecardsPath`, `sendScorecard` and `liveSessions`

## Tree size

- Tree size (`internal/sessions/orgtree.go`): `SuggestedSpan` (6 running direct sessions, only a suggestion: each separate job gets its own session), `MaxDepth` (2 levels below the orchestrator, a limit; people are told `MaxLevels`, 3, counting it) and how the tree is counted (`OrgTree`, `Subtree`, `IsDirect`) have this one definition (see 1), used by the scorecard (`BuildReport`, through mcp's `orgTree`, which adds the claude -p check that needs transcripts), `ccs tree-stats` and the launch warning.
  - (1) `Subtree`'s depth is of running sessions only, given by its `running`
    - a closed session counts as a level only with something running under it, as the list draws it
- `capWarning` runs after a launch (`launchCapWarning`, in `launchSession` once the parent is recorded, before the tab opens) or an `Adopt` has recorded a parent: `checkCaps` counts direct sessions among the live ones (a launch's own as running already) and how far the deepest running session is below the highest orchestrator above (see 1).
  - (1) too deep is a `warning:` naming the nearest running session above the parent that it fits under
    - past the suggested span is a `hint:` that names nobody: a suggested orchestrator once got an unrelated job
- It only speaks, never refuses, asks or delays: `Launched.Warning` (a second line of `Launched.Text`, ^X N's note), `LaunchOpts.OnWarning` for `launch_session`'s answer past `sessionCallCap`, a second line of `Adopt`'s message, and a line in the activity log.
- Nothing for a restart (no `RecordParent`), a resume or adoption of a session already under that parent, or a cloud launch (its record isn't in launch-parents.json, so the scorecard doesn't count it).
- An unreadable launch-parents.json (`readParents`) is logged and says nothing.
- No transcripts of Claude Code sessions, no GitHub

## Tree width

- Tree width (`internal/mcp/treewidth.go`): `WatchSessions` with `SessionTickOpts.TreeWidth` (off with `ccs watch --no-tree-width`) calls `writeTreeWidth` with the triage rows (their `Parent`, from `sessions.ParentNamesLoaded`), when `treeWidthDue` (the file written `treeWidthEvery`, 10m, less `treeWidthSlack` ago)
- `treeWidthLines` gives one `TreeWidthLine` per running session with running children: children, descendants and `max_depth_below` of running sessions (past a closed one with something running under it, as `sessions.Subtree` measures the scorecard's depth), and its depth and `top` up the running parents, then `orgTree`'s `parentOf` past one not running.
- Appended to `state.TreeWidthLogPath` (`tree-width.jsonl` beside the activity log) by `state.AppendLines`, rotated to `.1` past `state.TreeWidthCap` (32MB).
- `ccs tree-stats` (`RunTreeStats`, `readTreeWidth` reads `.1` then the file, `treeStats`) prints the median, p90 and most children per parent against `sessions.SuggestedSpan` and `sessions.MaxDepth`.
- Tests point `state.TreeWidthLogPath` and `sessions.ParentsPath` at a temp folder

### Usage pauses

A Claude API error must identify a usage limit and give a reset clock and zone.
`usageReset` resolves the date in that zone at the error timestamp. A new turn
or assistant reply clears it. `UsagePaused` includes five minutes after reset
for Claude to resume. Triage uses waiting_on_external, so todo nudges skip it.
A pending question still takes priority. The session stays out of stuck and
asked groups, with one summary in the Ctrl+Y footer. Ordinary stall rules
return at expiry. Codex usage readings alone cannot identify a stopped turn.
