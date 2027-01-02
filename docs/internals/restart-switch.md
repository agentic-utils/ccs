---
title: Restarting and switching agents
read_before: changing ccs restart, auto-restart or ccs switch
---

# Restarting and switching agents

## ccs restart

- `ccs restart [--force] [--timeout 2m] <name>` (see 1): `sessions.RestartSession` finds the one running Claude Code session of that name with a terminal and a transcript (`findRestartTarget`; its folder from the session file's `cwd`, else its transcript), then stops it with `CloseSession` and resumes its id through `LaunchSession` (`launch`, stubbed in tests) with the same name and folder, so `launchScript` passes `CCS_CLAUDE_ARGS` again, never a hand-written `claude --resume`.
  - (1) `internal/sessions/restart.go`, `RunRestart`
    - `restart_session` on the MCP server
    - ^X R in the list, `restartable`, `restartName`, `restartCmd` in `launch.go`
- Its brief is `RestartNote` + `restartText` (with `NoPreamble`), so the resumed session's first message says it was restarted and that its background tasks, Monitors and subagents are gone.
- For manual restarts, `closeChecked` runs the snapshot before the final identity check. `restart_work.go` uses the header's running rules and process start time with second precision. It refreshes subagents before counting. Only the resumed brief gets the quoted descriptions (up to ten, each at most 160 characters). `OnStopped` passes the counts before `OnTab` so the early MCP reply includes them too. A helper that finds the old process already gone has nothing to count.
- An idle session is stopped at once (idle is the safe point; no notice, unlike close --graceful)
- one `busy` or `waiting` by `sessions.FileStat` (a busy left in the file after its turn ended is idle) is refused unless `Force` (`midTurn`)
- ^X R restarts at once, never asking (the user's choice), forcing one mid-turn.
- A failed resume that opened nothing is tried again after `RestartRetry`
- a second failure's error carries the `ccs launch --name … --resume … --cwd …` that brings it back.
- One restart per name at a time (`lockRestart`, a flock on `restart.lock` in its launch folder).
- A session restarting itself (see 1) can't wait for its own stop, which kills whatever waits: `restartSelf` starts `ccs restart --after-turn <pid>:<id>` in its own session (`SpawnRestartHelper`, setsid, released) and returns at once, and the helper (`RestartAfterTurn`) waits until that pid's session goes idle after the call (or exits, or `--timeout` passes), checks it is still the same conversation, then stops and resumes it, logging each step to the activity log.
  - (1) `IsCaller`: its pid is this process or an ancestor, from `proc.PsTree`
    - the MCP server is a child of its session, so the tool counts
- That covers the orchestrator: resuming its id is what `ccs orchestrator` does for an orchestrator that isn't running, and its record keeps the same id.
- `LaunchOpts.OnTab` hears of the new tab before the wait for the session, so `restart_session` returns then (`restartCall`), the rest of the launch logged in the background.
- A Codex TUI (`codexRestartTarget`: `Named` finds it by `CodexName`, a hand-resumed one included; its thread from `LiveCodexSessions`, busy or idle from its rollout, its folder from the rollout) is resumed with `LaunchOpts.Codex`
- `--account` and restarting itself are refused for it (the helper waits on a session file Codex doesn't write).
- An agy TUI likewise (`agyRestartTarget`: its conversation from `LiveAgySessions`, `Named` finding one resumed by hand by `AgyName`, busy or idle from `AgyStat`, its folder from `agyCwd`, stubbed in tests), resumed with `LaunchOpts.Agy`.
- ^X R takes all three (`restartable`; ^X W asks `handoverable`, Claude Code only) and restarts by `restartName`, the whole name, never the title cut to fit.
- Tests stub `IsCaller`, `SpawnRestartHelper` and `launch`

## Auto-restart onto a newer Claude Code (^T K)

- `outdated.go` (with `internal/mcp/outdated.go` and `internal/sessions/outdated.go`) - auto-restart (see 1): every `outdatedEvery` (30s) `mcp.RestartOutdated` looks off the UI goroutine, under the machine-wide flock `outdated.lock`, for the longest idle Claude Code session whose file's `version` is older (`OlderVersion`) than `InstalledClaude` (`claude --version` of the launcher's own `LookBin`, cached by the file behind it) and that `outdatedBlock`, `PromptBlock` and the list's `OutdatedGuard` (`syncOutdated`, after every Update: selected, borrowed pane, drafts, queued ! commands) all let go.
  - (1) ^T K, `restart_outdated`, off by default
    - tmux only
    - called "keep current" in v0.307.0 and v0.308.0, a name the `tui.keep_current` stats ids keep so their counts carry on
    - the header says on while it is (`outdatedToggle`), `stopped` or `needs tmux`
- `PromptBlock` reads the tmux pane: empty only when the box between the last two rules is one row, `❯` with nothing undimmed after it and the cursor at column 2, no "stash" note beside it
- anything else, unreadable included, holds.
- The restart is `RestartSession` with `RestartOpts.Check`: every check again with the transcript parsed afresh, inside `CloseChecked` just before the SIGTERM, the resume with no brief (no turn), and `lockAgainstCloses` (an exclusive flock on the launch folder's `close.lock`; `sessions.Close` and `reapCodex` hold it shared, on the parent too, through `HoldClosing`).
- `outdated.json` beside the settings keeps the last restart (`OutdatedGap`), the failure that ended them (cleared by ^T K or a newer version), the one under way (`Pending`, found by the next ccs if this one dies) and each restarted session's idle time and process start from before (`carriedIdle`), which `triageOf` uses while the session has done nothing since, so events, triage and the reaper see no new activity, finish or resume.
- A session that isn't back, or is back on an older version than the installed one, is a failure.
- `finishOutdated` waits for one under way as ccs exits, and `updateBlocker` holds an update.
- Tests stub `restartOutdated`, `resetOutdated`, `inTmux`, and in mcp the `outdated*` vars

## ccs switch

- `ccs switch <name> --to claude|codex|agy [--id] [--force] [--timeout 2m]` (see 1): carries a session on in another agent.
  - (1) `internal/sessions/switch.go`, `RunSwitch`, `SwitchSession`
    - `switch_session` on the MCP server, `switchCall`, answering once the new tab opens or within `sessionCallCap`
    - ^X A in the list, `internal/tui/switch.go`, whose `switchLetter` is the only place the key is named, `switchPrompt` with ←/→ over `switchTargets` (installed agents, `sessions.Agents`, other than its own), `switchRefusal`, y/n, red and forced for a Codex or agy session mid-turn
- `findSwitchSource` takes the one running session with the name (its id from `ScanSessions` or `IdentityOf`), else `--id` or the name's launch record's `ChildID`, and parses its transcript by kind (`kindOfSession`, `parseKind`).
- Every refusal (same agent, agent not installed via `LookBin`, no tabs, folder gone, `IsCaller`, Codex/agy mid-turn without force) comes before anything is closed, under `lockRestart`.
- The old session is closed first, since the name can't run twice and a running session can't be renamed from outside: a running Claude Code one through `closeGraceful` with `switchNoticeText` (stop at a safe point, keep worktrees, branches and PRs, write a handover note), Codex or agy through `CloseSession` as it is
- one not running is left alone.
- The brief (`switchBrief`, after `SwitchNote`; no model call) is built from the re-parsed transcript by `briefMessages` (see 1), `gitLines` (branch, worktree, uncommitted changes), `SwitchPRs` (set by the github package: `PRsOf` with status through `FetchPRs`, `switchFetch` in tests) and `taskLines`.
  - (1) first prompt minus the launch preamble, `withoutPreamble`
    - the note, the replies after the notice's ref
    - the last `briefRecentMax` messages within `briefRecentCap`, harness notes left out
- `switchLaunch` (`LaunchSession`, never `RecordParent`) starts it with the same name and folder, tried twice
- failing, the error names the brief and the `ccs launch --resume` that brings the old one back.
- An open tab alone leaves the transfer pending. Require the new PID and a different session ID before moving links or claims. Only Claude reads a session file, with the requested name. Codex and agy use the thread returned by the launcher. For historical mismatches, verify the switch log, both rollouts, live process and exact child and parent IDs before explicitly adopting by full IDs. Leave ambiguous links alone.
- Then `retarget` points the name's parent record at the new id (Source "switch") and moves its children with `moveChildren` (shared with the handover close), and `MoveClaims` plus `ClaimUnowned` (github: its open PRs no running session owns) give it the PR claims. `state.MovePin` gives it the old one's pin, in its place, and a running ccs rereads the pins on its live tick (`reloadPins`).
- Tests stub `switchLaunch`, `LookBin`, `gitLines`, `IsCaller`, `MoveClaims`, `ClaimUnowned`, `SwitchPRs` and `ParentsPath`
