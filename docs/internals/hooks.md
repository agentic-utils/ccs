---
title: Claude Code hooks
read_before: changing ccs hook and its subcommands, or the notices a parent gets about a child
---

# Claude Code hooks

## Hook settings and reloads

- Hook settings and reloads (`internal/mcp/reload.go`): Claude Code doesn't snapshot hooks
- each running session's settings watcher reloads a new event, command or timeout within seconds (a symlinked settings.json whose target is renamed over included), so `ccs hook install` needs no restart, and only a hook already running keeps the timeout it started with.
- Every one of `ourHooks` has `hookTimeout` (2,000,000s, under a JavaScript timer's 2^31-1 ms) in the settings, so a new limit never changes them: each hook's real limit is its own deadline in the binary (`stopHookDeadline`, `sessionStartDeadline`, `preToolDeadline`, `hookMaxWait`), with `hookWatchdog` behind it (`armWatchdog` in `RunHook`: past it the process exits 0 with nothing printed, `hookExit`).
- `ccs hook config-change` (the ConfigChange hook) records each session that reloaded its settings as a file named by its session id in `reloadDir` (`hook-reloads/` beside the settings, kept `reloadKeep`)
- it prints nothing and never fails, since either could block the change.
- After an install that changed anything (`editHookSettingsReport`, `hookEdit`), `reloadReport` waits up to `reloadWait` for every running session (`reloadSessions`, `hookSessions`) to record a reload since the edit and says "no restart needed" or names those that didn't
- the edit that first adds ConfigChange can't be confirmed (Claude Code doesn't report the change that added the hook), and held questions whose permission hook started under a shorter old timeout are counted.
- Tests stub `reloadDir`, `reloadSessions`, `reloadNow`, `reloadSleep`, `hookExit` and `hookWatchdog`

## ccs hook session-start

- `ccs hook session-start` (`internal/mcp/sessionstart.go`, `sessionStartHook`, `recordStartParent`, `startParent`, `launchedIn`): the SessionStart hook `ccs hook install` adds (`ourHooks`).
- On source "startup" only, it finds the new session in `hookSessions` (waiting `startFileWait` for its file)
  - it records nothing for a claude -p run (see 1)
  - it leaves a record whose `ChildID` is already this session (ccs launch, launch_session) and fills in the id of a launch's record written by name within `startEvidenceWindow` (`pendingLaunch`)
  - it otherwise records (see 2) the first running session among its process's ancestors (`proc.PsTree`, `startPPID`)
  - else the running session whose transcript tail (`startTranscript`, `startTailBytes`) has, within `startEvidenceWindow`, a Bash command `transcript.LaunchNames` finds its name in (open-tab.sh, claude --name/-n, ccs launch --name) or a launch_session call with it.
  - (1) `startEntrypoint`, `CLAUDE_CODE_ENTRYPOINT` sdk-cli, unnamed: the list nests it by its prompt
  - (2) `ParentRec.Source` "start", with `Via` `process`, `launch_session` or `command` saying how
- An env var can't do this: a tab opened through osascript or tmux starts a fresh login shell.
- Prints nothing (SessionStart output becomes context), never fails, and gives up after `sessionStartDeadline`.
- `ccs hook status` (`runHookStatus`, `HookStatus`, read-only) lists each of `ourHooks` installed, missing or out of date, exit 1 when any is missing or out of date
- install, uninstall and status print through `hookout.go` (`formatHookEdit`, `formatHookStatus`: a heading with the settings path, home as ~, one row a hook with a mark and what happened, short lines, colour only on a terminal without NO_COLOR, `colourOut`), and `reloadReport` lists the sessions that did not confirm the reload
- `HooksOutOfDate` is the missing ones when some are installed, or when none are but `hooksLost` (a `.before-ccs-hook` beside the settings, so ccs installed them once, and no `.ccs-hooks-removed`, so no uninstall since: the file was replaced, as by a dotfiles symlink)
- never installed or uninstalled is a choice, which the TUI (`hooks.go`: `checkHooksCmd` with the scheduled minute refresh and on `tea.FocusMsg`, `hooksMissing`, `hooksNote`) shows as a dim static `hooks out of date: run ccs hook install` among the header's toggles and names in ? help.
- agy's named hooks (`agyHookNames`, kept in step with `agyHooks` by a test) get the same: `AgyHooksOutOfDate` is the missing ones while some are in agy's hooks.json (none is a choice, unreadable says nothing), `formatAgyHookStatus` adds their rows to `ccs hook status` (counted in its exit) once any is there, and the TUI (`agyHooksOutOfDate`, `hooksMsg.agyMissing`, `agyHooksMissing`) adds `agy hooks out of date: run ccs hook install --agy` to the header and names them in ? help.
- The TUI never writes Claude Code's settings.
- Codex has no such hook: `codexLauncher` in `nestFamilies` nests a named Codex session with no record under the listed session whose `Launches` holds its name, the newest that began before it

## ccs hook pre-tool

- `ccs hook pre-tool` (`internal/mcp/ownerwarn.go`, `preToolHook`): the PreToolUse hook `ccs hook install` adds (`ourHooks`, matcher `preToolMatcher`; `ourHook.Matcher` is the matcher string, "" for events that take none).
- `preToolTargets` reads the PRs and Slack threads a call acts on: Slack MCP tools that post (`slackPostTool`, a channel and `thread_ts`), `gh pr review|comment|merge` (`ghPRCmd`: an address, else a number with `--repo`, else against `gitRemote`, the cwd's origin, stubbed in tests), `gh api` PR review/comment/merge paths (`ghAPIPath`) and `chat.postMessage`/`chat.scheduleMessage` with a channel and thread_ts.
- `ownedElsewhere` asks `github.OwnersOfTarget` and names the running owners other than the session itself
- `ownerWarning` goes out as `hookSpecificOutput.additionalContext` with no permission decision, so it never blocks or asks (Claude Code adds it beside the tool's result: the session reads it after the call).
- Gives up after `preToolDeadline`
- anything unreadable prints nothing.
- Each warning is logged and counted (`hook.owner_warning`)

## ccs hook stop

- `ccs hook stop` (`internal/mcp/childturn.go`, `stopHook`, `childTurn`): the Stop hook `ccs hook install` adds beside the PermissionRequest one (`ourHooks`, `hookCommandFor`, `isOurHookFor`, `withoutOursFor`; install and uninstall handle each, and add only what's missing).
- It finds the session's parent record (`sessions.LoadParents`: by child id, else by its name from `hookCallerName`, the session file of the hook's claude process or the one naming the id, so a session with no parent reads files only and never runs ps) and only then reads the session files (`hookSessions`: no ps, a signal-0 check per pid) for the parent: its recorded id, else the one running session with its name.
- `stopHook` gives up after `stopHookDeadline` (5s), its real limit.
- It reads the last `childTurnTail` (1 MB) of the transcript (see 1) and skips a turn that is an automatic notice's (see 2), one that sent the parent a SendMessage or a ccs `send_message` call at any point (`transcript.MessagesSession`; `toParent`: name, name [ref] or its socket), a routine turn (see 3), a repeat of the same news within `childTurnDebounce` (30s; `noticeKey`: bucket, needs, PR acts and whether there was an error), needs and PR acts its parent has been told of (see 5), and parents turned off (see 4).
  - (1) `readTurnTail`: the turn's prompt, the `to` of every SendMessage since it (`SentTo`; a message queued mid-turn keeps them) and a `Conversation` for `triageOf`, the session's status forced idle
    - Claude Code writes the transcript behind the conversation, so the reply comes from the input's `last_assistant_message` when the transcript doesn't end with it yet (`addReply`)
  - (2) `turnTail.byNotice`: the prompt that started it is one (`autoNotice`: from-name `ccs hook`, `ccs watch`, `ccs reorg` or `ccs close`, any of its text blocks) and nothing but notices and the harness's own (`harnessPrompt`: a task notification) was queued into it since, since a queued_command never replaces the prompt that started the turn
    - and any turn a `ccs close` notice started or was queued into (`closeNotice`), whose session is about to be closed anyway
  - (3) `worthTelling` empty: told only when triage's bucket is in `toldBuckets` (`waiting_on_user`, `stalled`, `done`), the transcript's `LastError` says an API error ended it, or the turn opened or merged a PR (see a)
    - (a) `turnTail.PRActs`: a Bash call `github.PRCmds` (ccs watch's `ghActs`) reads as `gh pr create` or `gh pr merge` whose result came back without `is_error`, `notePRActs`: a create's PR from its output (`transcript.GHOutputPRs`), a merge's from its command or output, `--auto` as "set auto-merge on", `--disable-auto` nothing
      - reset by each new prompt
    - so idle after ordinary work, or `waiting_on_external` with nothing else, sends nothing
  - (4) `SetChildNotices`
    - `child-notices.json` beside the settings under a flock, `withChildNotices`
    - `ccs hook child-notices on|off [--orchestrator]`, MCP `child_notices`
  - (5) `internal/mcp/needs.go`: `needsOf` splits the message into needs (each list item under "waiting on you:" its own), `toldRec` in `child-notices.json`'s `told` keeps what a delivered notice said (`toldKeep`, 7 days; by parent id), `sameNeed` compares
    - a question with any new word (`needWords`, fill words and endings dropped) is another; a statement naming the same PR or number may have a quarter new
    - `settleTold`, on every turn, skipped ones too, forgets needs once the user has spoken (`turnTail.User`) and a PR's once it isn't ready
- It sends `childTurnText` (the child's name and `Why` first, then `now <bucket>` when the bucket isn't one of the reasons, its last message and open PRs) through `sendChildTurn` (see 1) and writes a `child_turn` line (`ChildTurnEvent`, through `github.AppendEventLines`, which prints nothing) for every decision once the parent record is found: told (`why`, `delivered`, `error`) or skipped (see 2).
  - (1) the parent's session file and socket, `SendEnvelope` with `childTurnSender` "ccs hook" and `ChildTurnNote`, no reply address, no typing
  - (2) `skipped` says why: an automatic notice's turn, it messaged the parent, `routine turn: <bucket>`, notices off, same as the last notice, already told
- It prints nothing and always exits 0.
- Tests stub `hookSessions`, `stopHookDeadline`, `sessions.ParentsPath`, `childNoticesPath`, `hookCallerName`, `sendChildTurn` and `parentSocket`

## ccs hook stop-failure

- `ccs hook stop-failure` (also `internal/mcp/childturn.go`, the same `stopHook` and `childTurn`): the StopFailure hook `ccs hook install` adds beside Stop (`ourHooks`; install, uninstall, `ccs hook status` and `HooksOutOfDate` treat it like the others).
- Claude Code runs StopFailure instead of Stop when a turn ends on an API error, so without it the parent never hears of that turn.
- Its input (`stopRequest`) adds `error` (the type: rate_limit, server_error, ...), `error_details` and `last_assistant_message` (the error text the conversation shows), kept raw and read by `rawText` (a string, else compact JSON, cleaned with `transcript.CleanText`), so a shape ccs doesn't expect loses only them.
- `failureText` names the error as `type · message · details` (details left out when the message has them; the message falls back to the transcript's `LastError`; `unknown` when nothing says), cut to 200.
- It uses the same parent lookup, debounce and off switch, but a failed turn is always worth telling (`failureWhy`: `turn ended on an API error: <failureText>` and then the turn's PR acts, never `worthTelling`), even one an automatic notice started or one that messaged the parent before failing
- only a `ccs close` notice's turn is skipped.
- `noticeKey` adds `|error|failed`, so a Stop notice never debounces a failure.
- `childTurnText` leaves out the `now <bucket>` line for it, since triage read a transcript that may not show the error yet.
- Its `child_turn` line has `failed: true` and `api_error`.
- It prints nothing and exits 0
- its watchdog is the Stop hook's

## Lapsed logins and unanswered turns

- Lapsed logins and unanswered turns.
- Claude Code writes nothing while it retries a failing request (only 2.1.314 wrote `system`/`api_error` lines), so what ccs has is the final error line and silence.
- `transcript.LoginLapsed` (`internal/transcript/login.go`) says whether an API error is a login only `/login` fixes (kinds `token_revoked`, `no_credential`, `stored_login_refused`, or `authentication_failed` with Claude Code's own login wording; never a proxy's or a model grant's 403), kept as `Conversation.LoginLapsed` until a reply
- `LoginWorked` is its last reply or `/login`.
- `sessions.LoginLapses` groups the running sessions a lapse stopped by `ClaudeOwner`, `Works` once any session on the account had a reply or `/login` since: one login brings them all back, but each needs a message, its turn being over.
- `sessions.Unanswered`: a Claude turn silent for `UnansweredAfter` (20m awake) with no tool call open (`Conversation.ToolRunning`, every parallel call, not only `Pending`)
- callers leave out one with a subagent running, and it is always worded as probable.
- Triage (`loginRows`) puts a lapsed one in waiting_on_user, stalled once the login works, and an unanswered one in stalled
- `nudgeTodos` never nudges a busy one.
- The Stop-failure hook (`internal/mcp/loginnotice.go`) sends each parent one notice a lapse, naming `loginSiblings`, recorded in child-notices.json's `login`.
- The list shows `loginNote` in the header (`headerCounts.login`) and `!` on the row (`internal/tui/login.go`).
- ccs never logs in, or reads or refreshes a credential for any of this
