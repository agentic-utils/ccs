---
title: Launching sessions
read_before: changing ccs launch, launch_session, ^X N, folder trust, or a launch still starting
---

# Launching sessions

## Briefs that start with a dash

- Launch briefs: `briefText` puts a newline before a brief that starts with `-`, so the brief, a positional argument after claude's or codex's options, is never read as an option

## ccs launch and ccs close

- `launch.go` - ^X N's and ^X K's commands (`launchCmd`, `graceCloseCmd`: y gives the turn, f forces, both through `closeGrace` (`sessions.Close`), whose `graceDoneMsg` with a `*sessions.OpenTodosError` opens `askTodos` (`todosAsk`: m `TodosMove`, l `TodosLeave`, both with `SkipTurn` unless it was forced, esc keeps it running))
- the rest is `internal/sessions`: `ccs launch` / `ccs close` (`sessions.RunLaunch`, `sessions.RunClose`), in iTerm or tmux (`sessions.CanOpenTabs`), also ^X N (see 1), ^X K on a session in a terminal tab (`graceCloseCmd`), ^X W (`handoverCmd`, a handover close) and the `launch_session` / `close_session` MCP tools: `sessions.LaunchSession` refuses a `--resume` id with no transcript before opening anything (see 2), and one a live process already holds (see 3), naming its pid and tab, unless `--force` (`LaunchOpts.Force`, `force` on launch_session)
  - (1) `launchStep`: 1 the agent row, 2 the name, 3 the brief
    - `launchCmd`
    - the row is `launchAgents` filtered by `availableAgents` (`sessions.LookBin`: only CLIs on PATH, step 1 skipped with one), ←/→ there and Tab or Shift+Tab at every step (`cycleAgent`), `launchOptsFor` sets `Codex` or `Agy`, and the choice is saved as `settings.LaunchAgent` (`launch_agent`; Claude when unset or not installed)
  - (2) `sessions.Resumable`: a Claude session's `<id>.jsonl` under `transcript.GetProjectsDir()`, or a Codex thread's rollout via `transcript.CodexRollout`
  - (3) `sessions.ResumeHolder`, `resumeheld.go`: a running session whose session file, Codex thread or agy conversation is that id, or a process whose command line resumes it (`resumesID`: claude or cswap run with `--resume`/`-r`/`--session-id`, never a `--fork-session`; `codex resume <id>`; agy `--conversation`), which covers a claude at a folder-trust prompt with no session file yet
- a restart checks the same before stopping anything (`heldElsewhere`, skipping the session it restarts), then writes a launcher and brief into `launchDir()/<name>` (see 1), opens a tab (`sessions.OpenLaunchTab`: waits for the shell to draw, ctrl-U, write text, returns the tty; the old tab keeps focus) and waits `sessions.LaunchWait` for a session with that name
  - (1) `sessions.launchScript`: login zsh, `~/.claude.secret`, then claude with the brief first, `--name`, `${=CCS_CLAUDE_ARGS}` last since `--channels` is variadic
    - codex gets `-a on-request`, network on and `--add-dir <that folder>` (how `sessions.Named` finds it, `launchMarked`) then `--add-dir` ccs's settings folder (for `ccs claim`), or for a resume the same folders as `writable_roots`
    - a codex launch also waits for its thread, `sessions.CodexThreadFor`, a resume's being the one it resumes
- when none registers but the tab still runs the launcher (a folder-trust question, say) the launch is `Launched.Starting`, reported as still starting and not an error, and fails only when nothing runs it.
- The tab's tty is kept in the launch folder's `starting` file until a session registers, and a second launch of the name is refused while that tab still runs the launcher with no session registered from it, and `ccs restart` (`findRestartTarget`) and `ccs close` (`notRunning`, which then notes nothing closed) of the name say it is stuck in its tab (`StuckText`, `errStarting`) instead of that nothing runs (see 1).
  - (1) `startingOn`
    - "runs" is `runsLaunch` on each process's command line: the launcher itself, claude or cswap run with `--name <name>`, or codex or agy with the launch folder as an `--add-dir` (or in a codex resume's `writable_roots`), never just a busy tty
    - a marker whose tab runs anything else is stale, removed and logged.
    - `restart.lock` only blocks while a live process holds its flock
- A new session's brief starts with `launch-preamble.md` beside the settings when it exists (`PreamblePath`, `withPreamble`; never a resumed session's, the orchestrator's own launch, or with `--no-preamble` / the tool's `preamble: false`).
- `sessions.CloseSession` SIGTERMs the pid and waits `sessions.CloseWait` (30s) for it to exit (`waitGone`: the pid gone, or running a process started at another time than the one checked, `startOf`)
- one still there gets SIGKILL only after `killCheck` (`IdentityOf` still the session, or, its session file gone in the shutdown, the same start time; another session, a changed start or neither readable refuses) and `sessions.KillWait` (5s) to go, then the tab is closed
- once signalled the session is marked closed (`markClosed`, `closed-sessions.json` beside the open-sessions record, by id and pid) and dropped from that record, so one that couldn't be stopped is never offered for reopening as if open
- each step goes to the activity log.
- A restart's stop refuses to resume while the old pid still runs on its tty (`sessions.CloseTab`, one osascript call per tab; tmux kill-pane in tmux).
- Which terminal a tty is in (`internal/sessions/tab.go`): `FindTab(tty)`, always before the signal since a pane goes with its session, asks tmux itself whether or not `$TMUX` is set (ccs watch runs under launchd without it): the server plain tmux reaches, then the one the tty's processes run under (`ttyHost`: `HostProcOf` the first process on the tty; `serverArgs`, `-L` or `-S`).
- A pane is closed by its id, only while it still has that id, tty and server pid (`closePane`).
- AppleScript naming iTerm makes macOS ask the user for permission (and, as releases are ad hoc signed, again after an update), so it runs only for a tty that may be iTerm's: never one whose device has gone (`ttyGone`: `TabGone`, the tab closed itself; `tabWentToo` waits for its login), nor one tmux or another app holds (`mayBeITerm`; a host that can't be told is still asked about), nor, for a close, with iTerm not running.
- Focus, retype, typing keys and ^T J go by the same `mayBeITerm`, and any new AppleScript about a tty must too.
- No tab found is still a close when nothing runs on the tty any more (`sessions.TTYEmptied`, waiting `TabGoneWait` for the login to go): claude exec'd in place of the tab's shell, and the terminal closed the tab itself
- a shell still there or a failed ps stays an error.
- Names are `state.SessionName`
- a name already running is refused, two sessions with one name are never closed.
- Tests stub `sessions.OpenLaunchTab`, `sessions.CloseTab`, `proc.PsAll`, `proc.TTYOf`, `proc.SignalPID` in `TestMain` If nothing on the new tab runs the launcher (or the claude/codex it execs) `sessions.LaunchRetype` (4s) after it was typed, it is typed once more (`sessions.LauncherRunning`, `sessions.RetypeLauncher`): a shell can draw its first line before it reads input, and what was typed then is lost.
- agy's folder trust (`internal/state/agytrust.go`): agy asks "Trust this folder?" for the folder it runs in, matched exactly against `trustedWorkspaces` in its settings.json (a parent folder or a `dir/*` entry doesn't count, and its `--add-dir` folders aren't checked), so a launch into a new folder stops there.
- `agy --settings <json>` overlays settings.json for that session without saving it (its list replaces the file's), and `state.AgyTrustArgs(cwd)` is that flag with `{"trustedWorkspaces":[cwd]}` (the resolved path, plus the path as given when it differs, since agy sees the folder the launcher cd'd to), only when cwd, with symlinks and `..` resolved (`realPath`), is one of `agy_trusted_roots` (see 1) or under one (`within`).
  - (1) `state.AgyTrustedRootsKey` in ccs's settings, a JSON array, `~/` the home folder, any other relative entry ignored, each root resolved the same way, a missing one skipped
    - empty by default, kept by `foreignSettings`
- `LaunchSession` sets it on `LaunchOpts.agyTrust` for an agy launch, and `launchScript` puts it after the `--add-dir` folders and before the brief and `${=CCS_AGY_ARGS}`.
- `sessions.AgyTrust(cwd, id)` adds it to both agy resumes (`OpenResumeTab`, and the exec in place in `tui/cli.go`), never for a folder that isn't absolute.
- Each one is logged to the activity log with the root that matched.
- ccs never writes agy's own files.

## Launches still starting

- `launching.go` - launches still starting (`sessions.StartingTabsIn` from the live tick, `startingLaunches` stubbed in tests): a row each (see 1), dim with an amber ◐ (`stateMark`) and `starting` on its grey row and preview header, or past `launchNeedsYouAfter` (1 minute, `launchStuck`) a » and "waiting on folder trust?", when `attention` makes it a Tab stop and `waitingCount` counts it.
  - (1) `launchRowConv`, SessionID `launch:<name>`, `isLaunchRow`
    - `applyLaunching` rebuilds them as `applySubagents` does, `applyRefresh` keeps them
- Enter focuses its tab by tty (`launchFocusCmd`, `sessions.FocusTTY`)
- ^F, pin, delete, rename and prune are refused (`refuseSubagent`, `launchNote`)
- never marked seen or offered to reorg.
- `ccs sessions`, `list_sessions` and `session_triage` add them with status `starting` and `tty` (`startingRows` in internal/mcp/sessions.go, `withStarting` in triage.go), and resumes still starting too: `sessions.StartingTabs` is the launches plus `sessions.ResumesStarting` through `sessions.WithResumes` (see 1), each resume named from its conversation (`startingNamed`, parsing it through `startingConvs` when the load lacks it), its row standing for that session (`--all`'s not-running row goes).
  - (1) a resume a tab by its `SessionID`
    - a launch whose tab runs a resume, as ccs restart's does, takes its id
- In the list a resume shows on the session's own row instead (`sessions.WithoutResumed` drops a launch it covers), and `launchStuck` covers it from `ResumeStart.Since`.
- A launch's iTerm session is named after it (`iTermNameLine`), and a launch still starting into a folder `.claude.json` doesn't trust says so (`sessions.ClaudeTrusts`, `Launched.Untrusted`; skipped with an account)

## What a stuck tab most likely asks

- What a tab stuck before registering most likely asks (`internal/sessions/startasks.go`, `StartQuestion`): folder trust for a new launch
- for a resume `ResumeAsks(pid, conv, cwd)`, which reads the claude process's own environment (see 1) for the config it started on, then compares `ClaudeOwner(conv)` (else its transcript's `LatestOwner`) with that config's login and asks `ClaudeTrusts`: the account question when they differ and the folder is trusted, folder trust when they don't and it isn't, both named (`AsksEither`) whenever anything is unknown or both fit.
  - (1) `ClaudeEnv`, stubbed in tests: HOME, CLAUDE_CONFIG_DIR, CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG
- Said by `startingWhy`, `withStarting` (triage), `Launched.Text` and Enter's `startingNote`
- only for a tab past `StartingGrace` or on Enter, off the UI goroutine, since it starts a ps

## Launch parents

- Launch parents: a launch with `RecordParent` from outside any session (`CallingSession` finds none: a shell, ^X N, which now sets it) goes under the orchestrator in orchestrator.json (`DefaultLaunchParent`, `ParentRec.Source` `SourceDefault`), so `ccs watch` can close it once finished
- never over a record of another source, a detach, a released orchestrator or the orchestrator itself.
- tui's and mcp's `TestMain` stub it
