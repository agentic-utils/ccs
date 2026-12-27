---
title: Live sessions and their terminals
read_before: changing internal/sessions/: which sessions run, opening, focusing, resuming, reopening
---

# Live sessions and their terminals

## The package

- `internal/sessions` - the sessions running on this machine: which are live and their status (see 1), messages over their sockets (`SendEnvelope`, `ReadSessionFile`, `PeerToken`) with delivery receipts (`ReceiptsCh`, `CloseInboxes`), their terminals (see 2), putting their tabs in list order for ^T J (see 3), `ccs launch` and `ccs close`, `ccs link`, and the open-sessions record.
  - (1) `ScanSessions`, `ReadLiveSessions`, Codex's from its processes and rollouts, `LiveCodexSessions`
  - (2) tmux, iTerm, T3 Code, background agents: `FocusSession`, `OpenResumeTab`, `HostOf`, `ListAgents`
  - (3) `OrderTabs`, in `taborder.go`: `slotOrder` moves only tabs holding a listed session, among the places they hold, so ccs's own tab and shells stay put
    - tmux by `swap-window -d` with session:index targets (a bare `@id` can resolve in another session a window is linked into), then re-selecting the window that was current at its new place
    - iTerm through its API in `itermapi.go`, a hand-rolled websocket on `~/Library/Application Support/iTerm2/private/socket` with a cookie from AppleScript's `request cookie and key` and protobuf ListSessions (106; a tab's sessions from its split tree, minimized sessions and floating panes) and ReorderTabs (125), the windows read last, just before reordering, since it pulls any tab it is given into the window named, and transport errors through `apiErr`, without the socket path, since AppleScript can't move a tab (`move` reports success and does nothing) and Terminal.app can't either, so it's left out
    - ttys from AppleScript by session unique id
    - `TmuxRun`, `ITermAPI`, `ITermSessionTTYs`, `ITermCookie` stubbed
- Its `TestMain` stubs every tab, process, Codex and link-handler hook, as `tui`'s does

## Which sessions are live

- `sessions.ReadLiveSessions()` / `sessions.LiveSessionPIDs()` - SessionIDs open in a running claude, from `~/.claude/sessions/<pid>.json` where the pid is alive and its start time (`ps lstart`, read in UTC) matches the file's `procStart` (UTC), so a recycled pid doesn't count.
- Files are checked per pid before mapping to sessions, so a stale leftover can't hide the live file.
- A session open in several live processes (one conversation resumed twice) is always reported as the same one, `pickCopy`: the oldest process (by ps's start time, else the file's procStart; then the lowest pid), the others in `LiveSession.Copies`, oldest first
- a copy kept from the last scan (`prev`) with its file briefly unreadable takes part in the pick, so the session never moves to another copy for a tick.
- The oldest because it stays put for as long as it runs (the copy whose file changed last would move as copies take turns) and it's the tab first opened.
- `ScanSessions` and `LiveAmong` both pick this way
- the list's grey row and the preview's summary say `running N times` (`copies`, `copiesShort`), the details a `Copies:` row and `ccs sessions` a line (`mcp.CopiesText`) and `other_pids` in `--json`.
- ccs closes none of them.
- `resumeCmd` and `focusCmd` read the process listing afresh (`proc.Fresh`) before `ResumesStarting`, so a resume opened under a second ago counts

## Opening a resume tab

- `sessions.OpenResumeTab()` / `sessions.ResumeInTmuxWindow()` / `sessions.ResumeInITermTab()` - Opens the selected conversation in a new tmux window or iTerm tab (focus stays on ccs)
- falls back to exec-in-place elsewhere.
- Every tmux window ccs opens (a resume, an attach, a launch: `tmuxWindowArgs` names it from its launch folder, `launchName`) gets `-n` with the session's name or topic (see 1), then `keepWindowName` turns off `automatic-rename` and `allow-rename` on that window only, by the id new-window printed, so tmux doesn't show Claude Code's process title (its version)
  - (1) `TmuxWindowName`: cleaned, one line, cut to `windowNameMax`, `#` doubled since tmux expands formats there
- never a global option or another window.
- Through `TmuxRun`, which tests stub

## Enter and ^F: resume, focus, fork

- `resumeCmd()` - Enter/Ctrl+F run off the UI goroutine (see 1): fresh liveness check, then focus (`focusDoneMsg`), a new tab/window, or exec in place (`resumeDoneMsg`).
  - (1) Enter, not ^F, on a nested session whose recorded parent (`closedParent`: `launchParents`, listed, not live, not headless; one level) isn't running also opens that parent in a tab of its own once the child's tab opened (see a), `applyParentResume` marking it live and noting `resumed <parent> too, as <child>'s parent` (also logged), a failure only a grey note
    - (a) `resumeParent`: rechecked live by `liveSessionPIDs`, never a second copy, `resumable`
      - `openResumeTab`, `liveSessionPIDs` and `resumable` are package vars for tests
- `sessions.tabResult`: only a timeout counts as "may have opened" (reported, no second launch)
- a tmux that is running and refuses the window is an error to show (`errTmuxRefused`, `TabError`), never a session in ccs's place: `ResumeInTmuxWindow` asks it a `display-message` to tell it from a stale `$TMUX`
- any other failure (Automation denied, stale `$TMUX`) resumes in place, as does a cwd/arg that isn't `proc.ShellSafe` (backslash, control chars).
- One open at a time
- a session opened in a tab stays live via `m.opened` for `sessions.OpenedGrace` until claude's own session file appears or the live tick finds its resume still starting (`m.starting`), which then takes over.
- Past that, a resume stopped at a question in its tab (folder trust, or whether to continue a session that belongs to another account) still has no session file: `sessions.ResumesStarting` (see 1) finds it
  - (1) from `proc.PsAll` alone, nothing saved, so it holds across a restart or a second ccs: a claude or cswap process on a tty with `--resume <id>` (`resumedID`; not a fork, `-p` or ccs), on a tab where no process has a session file in any profile, `SessionsDirs`
    - only yours: the id has a transcript here, and the claude's config folder (`otherHome`, from `ClaudeEnv`: `CLAUDE_CONFIG_DIR`, else `.claude` in its `HOME`) is one of `SessionsDirs`'; an environment that can't be read counts as yours
- the live tick keeps it in `m.starting` (the var `resumesStarting`, stubbable), the row's grey line and the preview header say `starting: answer its tab` (`startingText`), and Enter (`resumeCmd`, `focusCmd`, asking afresh) focuses that tab (`focusDoneMsg.starting`, `startingNote`, logged) instead of opening another copy.
- tmux `-c` gets `#` escaped (tmux expands `#(cmd)` there).
- An open from the list goes through `openFromList`, which notes the search typed then (`openQuery`)
- `searchAfterOpen`, from each done message (`focusDoneMsg` found, `resumeDoneMsg` opened, `t3DoneMsg`, `attachDoneMsg` opened), clears that search and keeps the cursor on the selected session (opening its folds, `openFoldsOf`)
- a failed open, a nil command (a note said why) or a search changed meanwhile keeps it

## Forks

- Ctrl+F forks: `sessions.OpenResumeTab` / exec with `--fork-session`

## Reopening after a restart or crash

- `sessions.RecordOpen()` / `reopenCheckCmd()` / `reopenPopup()` / `reopenCmd()` - reopening after a restart: each live tick (once the last record has been read) writes the live SessionIDs (less processes `ccs close` set out to stop, `openNow`, which forgets marks whose process has gone) with `sessions.BootID()` (Linux boot_id, else macOS `kern.boottime`) to `sessions.OpenRecordPath` when the set changes, each with its process (see 1).
  - (1) `OpenRecord.Procs`: pid, start, and `HostProc`, the first macOS app or tmux server among its ancestors, `sessions.HostProcOf`, stubbed in every `TestMain`
    - an older ccs ignores `procs`
- At startup, a record from another boot offers its sessions that aren't open again and are still listed, in a popup that owns the keyboard (enter reopens all in new tabs via `sessions.OpenResumeTab`, skipping any open by then and stopping at the first failure; esc not now).
- On the same boot only sessions that went with their host are offered (`sessions.CrashedSince`: not live, its process and its host both gone or restarted on the pid, no `ccs close` mark for that process; none recorded without a host), titled "stopped when <host> quit" (`reopenHost`): the crash a ccs in the same terminal went down with.
- A running ccs sees the same (`RecordOpen` returns `Crashed`, `liveMsg.crashed`): a session gone while its host runs is watched for `GoneGrace` (12s, past the idle tick) in case the host goes just after it, so /exit or a closed tab with the terminal app still running is never offered.
- A tmux host records its socket (`HostProc.Socket`, `tmuxSocket`: -L's name or -S's path from the server's command line, "" for the default) and whether ccs itself ran in it (`Mine`, `OwnTmuxPID` from `$TMUX`)
- a private server's sessions (`privateTmux`: a socket of its own, not ccs's) are never offered (`offerable`), since kill-server and a crash both leave the socket file behind and private servers are what scripts and test runs kill on purpose.
- Each session offered or skipped is logged with why.
- `ccs close` (or close_session) of a name with nothing running records the name (`notRunning`, `markClosedName`, `closed-names.json`), and the TUI drops from the offer, when raised, on every live tick while it's up (`pruneReopen`) and at Enter, any session with a close mark (`sessions.ClosedID`) or closed by name after its last message (`ClosedByName`, `reopenClosed`).
- An agy conversation ccs launched resumes with its launch and settings folders as `--add-dir` again (`transcript.AgyResumeArgs`, `agyLaunchDirs`), so it keeps its name and parent and `sessions.Named` finds it.
- Only works if a ccs was running before

## Focusing a live session's terminal

- `sessions.FocusSession()` / `sessions.TmuxPaneForTTY()` - opening a live session (Enter on its empty message box): find its terminal by the claude pid's tty (`sessions.LiveSessionPIDs()`) and select that tmux pane or iTerm tab instead of resuming a second copy.
- A claude with no terminal (tty `??`: an app such as T3 Code started it with pipes) can't be switched to: `sessions.HostOf` (cached per pid and start time, from the live tick) names the app (the first `.app` bundle among its parents, edition dropped by `sessions.AppName`: `T3 Code`; else its parent command), the list shows `in <app>` on the grey row, Enter says to open it there as a grey note, not a red error (see 1) and auto-focus skips it.
  - (1) `hostedElsewhere`, `note()`: `noteMsg` marks the error row's text as information
    - in `focusCmd`/`resumeCmd`
    - ^F still forks, and its message box still messages it over its socket
- T3 Code is the exception (`inT3`, `sessions.T3App`): Enter opens its thread there (see 1), its mark stays `●`, and a failure is logged to the activity log and falls back to the note.
  - (1) `openT3Cmd`
    - `sessions.T3Link` reads `T3CODE_THREAD_ID` and `T3CODE_CLI_PATH` from the claude process's environment with `ps -E`, asks that CLI's `thread show --json` for the thread's link, whose path names the environment, and builds `t3code://threads/<env>/<thread>`
    - `sessions.OpenApp` hands it to `open`
    - both stubbed in tests
- Tests stub `sessions.HostOf`.
- Background sessions (`claude --bg`) have no terminal either, but can be opened: every `sessions.AgentsInterval` (see 1) the live tick asks `claude agents --json` (a Node claude, which starts a couple of dozen programs more) (`sessions.ListAgents`, stubbed in tests; nil on failure keeps the last answer), but only while `sessions.MayHaveBackground`: a live Claude session's file says kind `background`, or no kind (an older Claude Code)
  - (1) 60s
    - `sessions.AgentsSoon`, 10s after the last ask, on `tea.FocusMsg` or when a live session appears that `m.bg` lacks, `newUnknownLive`, `agentsDue`
- when every file says `interactive` there are none and nothing is started for `kind: background` sessions (`m.bg`: short `id`, `state`).
- They keep `●` and show `bg <state>` on the grey row (`hostedApp` excludes them)
- Enter opens `claude attach <id>` in a new tmux window or iTerm tab (`attachCmd`, never in place), ^X K then y runs `claude stop <id>` (`stopCmd`), and they nest under the session whose Bash ran `claude --bg` (`transcript.IsSpawn`)

## ccs link and ccs:// links

- `ccs link` (in `internal/sessions`) and `ccs://session/<name>` links (macOS): a cgo-free Go binary can't receive the Apple event a URL arrives as, so `ccs link install` (`sessions.InstallLinkApp`, `sessions.buildLinkApp`) compiles an AppleScript app (`sessions.linkApplet`: `on open location`, the URL only through `quoted form of`) into `~/Applications/CCS Links.app` with osacompile, adds the URL type with plutil, re-signs ad hoc and registers with lsregister.
- Opt-in, since Homebrew's post_install sandbox can't write there and the scheme shouldn't appear uninvited
- the formula's caveats mention it.
- It runs `sessions.linkTarget`, Homebrew's stable `bin/ccs` symlink, so upgrades need nothing.
- A current app isn't rebuilt (a new signature makes macOS ask for Automation permission again)
- `sessions.linkAppVersion` changes when the app does, and `sessions.RefreshLinkApp` (TUI start, only if one is installed) then rebuilds it.
- `sessions.openLink` runs from the app: `sessions.parseSessionLink` matches the whole raw string against `state.SessionName` before anything else, `sessions.Named` finds the pid, `proc.TTYOf` its tty, `sessions.RealFocusLinkTTY` selects it
- it asks tmux and iTerm directly because the app has neither `$TMUX` nor `$TERM_PROGRAM`, and never names iTerm in AppleScript unless `sessions.ITermRunning`, so it can't start it.
- Only focus, never launch or resume.
- Tests stub `sessions.FocusLinkTTY`, `sessions.ITermRunning`, `sessions.URLHandlerApp`, `sessions.LinkAppPath` and `sessions.Lsregister` in `TestMain`

## Remote Control names

- Remote Control names (`internal/state/remote.go`): Claude Code ignores a session's `--name`/`/rename` title for Remote Control while it suppresses the conversation's history (a conversation started under another organisation, as after a cswap switch: `history-suppression` records in its transcript), showing `<hostname>-<words>` and later a title made from a message
- only an explicit `--remote-control <name>` always names it.
- `state.RemoteControlArgs` adds that when ^T V (`remote_control` in settings.json, `state.RemoteControl`, kept by `foreignSettings`) is on or the caller asks: `launchScript` (Claude only, `LaunchOpts.RemoteControl`), `OpenResumeTab` and the exec-in-place resume through `ResumeRemoteControlArgs` (a user-set name only, never a fork), and `RestartSession` asks whenever the old session file had a `bridgeSessionId` (`SessionFile.BridgeSessionID`, `restartTarget.remote`).
- ^T V opens a popup (`internal/tui/remote.go`: `rcPopup`, `rcKey`, `m.rcOpen`): v toggles that setting (`toggleRemoteControl`)
- t (the selection) and a (`rcCandidates`: every live Claude Code row) type `/remote-control <name>` into running sessions (`rcStart`, `rcType`), the name from `rcName` (the session file's name, else a user-set title, matching `state.SessionName`).
- `rcCheck` refuses on the key: not live, `SessionStat.Remote` (a `bridgeSessionId`; with it on the command opens a menu that waits for a key), no name, anything `slashRefusal` (shared with `typeSlash`: Codex, agy, subagent, background, app-hosted, a held prompt, busy, waiting, unverified) says, or not idle
- `typeSlashNow` (also `typeSlash`'s) checks again just before the keys, with a recheck of the fresh session file's `bridgeSessionId`.
- Then `rcType` polls each typed session's file for `bridgeSessionId` (`rcConfirmWait`, `rcConfirmEvery`) and says when it didn't appear
- `applyRC` gives each session a note in its box (grey when skipped), logs each to the activity log and sums it up

## Stopping a session, closing its tab, and AppleScript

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
- If a shell still occupies the tab or the process listing fails, a verified stop carries a warning that tab closure is unconfirmed. This lets the handover continue after the process exits. A missing tab alone never proves that it exited.
