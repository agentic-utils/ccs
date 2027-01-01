---
title: What needs the user
read_before: changing statuses, waiting questions, auto-focus, notifications, the needs-you and away screens
---

# What needs the user

## wait.go

- `wait.go` - live sessions waiting on the user: their statuses (`setStat`, `applyStats`), `waitSignal`, the header's `waitingCount`, the bottom pane's question ccs doesn't hold (`askLines`: inside the held menu's box, read-only, `only in its tab` in its header and `waitingLine` with `notHeldWhy` in its footer, so every question looks alike), drafts given back (`giveBack`), and ^T A auto-focus.
- The ^X W overlay is gone (docs/design/input-prompt-overlay.md says why)

## Statuses and waiting questions

- `waitSignal()` / `applyStats()` / `waitingCount()` - statuses come from the live tick (`scanSessions`, one read per session file) and the fast tick, and reach `chatStatus` only through `setStat`.
- Claude Code can leave a session's file on `busy` after its turn ends, so `setStat` reads busy as idle (since that end) when the transcript records a turn end after the status time with no user or assistant line or queued prompt written after it (`Conversation.TurnOver`, `turnStirred`; a compaction's summary and a local command's lines start no turn, `startsNoTurn`, so a session compacted while idle reads idle)
- waiting and Codex are never overridden, and the fast tick applies its transcript before its status so the end it just read counts.
- That rule is `sessions.StatNow` (`internal/sessions/turnstat.go`), and every path that judges busy or idle goes through it, never the file's raw status: `setStat`, `ccs sessions` (`sessionRow`) and triage with a parsed conversation
- restart, its self-restart wait, close --graceful's wait, switch, handover's child states and the TUI's turn keys and `/` typing through `sessions.FileStat` / `sessions.LiveStat`, which read the last `statTail` (1 MB) of a busy session's transcript (`statByTail`).
- `waiting` is Claude Code's status for a permission prompt or a question menu (`waitPrompt`, a magenta `●`)
- an `idle` session whose last message ends in `?` is `waitAsked` (light magenta, a guess).
- A session whose file is missing or unreadable keeps its last state while its pid is still the same process (`lastScan`).
- Nothing pops up and nothing moves: Tab goes to waiting sessions (`nextWaiting`), the header counts menus and prompts, then sessions that asked something (`^Y N waiting, N asked`), the selected one's question shows in the bottom pane in place of its message box (`chatAsk`, `askLines`, `boxHidden`), a held one is answered there (held.go, menu.go) and ccs selects it when you're idle (`autoSelect`)
- one ccs doesn't hold is answered in its tab (Enter opens it).
- While something holds prompts, the pane never draws a question from the transcript (`askLines`, and the status line's "answer it in its tab") within `heldGrace` (1s) of its wait beginning, or `heldClaimGrace` (3s) of this ccs taking the hold (see 1) (see 2) or of its held prompt leaving the list (see 3)
  - nor, for a prompt ccs answered itself, for as long as the status still reports that same wait (see 4)
  - this is `heldPending`, judged by `paneNow` (the time Update last finished, so `chatRows` and `chatView` agree), with a dim "waiting on you…" status line meanwhile (`heldPendingLine`)
  - so a held question only ever shows in the held menu, and one nothing holds shows from the transcript once the grace has passed
  - (1) `holdTaken`, set in `heldCmd` when `holdsNow` turns true: after a restart, handed-back prompts return only when their hooks redial
  - (2) `waitSeen`, from `setStat`, which also asks for the held list at once, then every `heldQuick` while one is due, `heldDue`, `heldRetry`, whatever is selected
  - (3) `heldGone`, from `applyHeld`, also when an ask fails or the holder goes, `dropHeld`
    - the status still says waiting until Claude Code moves on
  - (4) `heldAnswered`, its statusUpdatedAt, from `applyHeldDone`
    - `setStat` drops it when the wait ends or changes
    - at most `heldAnsweredMax`, 30s
- with no holder it shows at once.
- There is no ^X W overlay any more: it was removed once every answer moved into the main view (docs/design/input-prompt-overlay.md)

## Stuck sessions

- `stuckTurn` / `isStuck` (`stuck.go`): a running session that can't go on by itself though it asks nothing, by triage's rule (`mcp.StuckOf`; see [triage.md](triage.md)): a red `!` state (`stuckGlyph`, `stuckColour`), Tab's `attentionStuck` after `attentionAsked`, `needsHalted` rows in ^Y, `N stuck` in the header and the away popup's count
- `stuckShort` goes on its grey row (how long the command has run, or the error in words) and `stuckText` in ^Y
- a wait it is in (menu, prompt, held question) comes first, and it comes before `waitAsked`: an error since the question is what matters now

## Auto-focus (^T A)

- `autoFocusCmd()` / `applyAutoFocus()` / `userIdle` - auto-focus (^T A, off by default, saved in `settings` as `auto_focus` with `auto_focus_target`).
- ^T A selects Auto-focus in settings. Enter opens a picker, on or off, never toggling by itself (`focusPopup`, `focusPickKey`, `autoFocusOpen`, in `overPopups`; ↑↓ Enter or 1-4, Esc leaves the setting as it is; it opens on the current setting, marked `(now)`) of `focusRows`: `focusTargets`, then `off` (`focusOff`, which turns it off keeping the target).
- The targets are `ccs` (select the session in ccs's own list, `autoSelect` in held.go, `focusInCCS`), `tab` (switch its tab or pane, `focusTabs`; a prompt ccs holds switches its tab too, since its menu is there as well) or `both` (a held prompt is selected in ccs only)
- no saved target (from before the choice) is `both`, what auto-focus did then.
- Off, nothing selects or switches to a session for you.
- While on, the header says `auto-focus: <target>` (`focusToggle`).
- With a tab target, from each live tick, a session that starts waiting on a menu or prompt gets its tab or pane selected (`focusSession(pid, false)`: never `activate`, so iTerm isn't pulled in front of another app).
- Once per wait (`focusHandled`, by statusUpdatedAt, kept across restarts in `focusRecordPath`, so a restart doesn't switch to a question again but one that came up meanwhile is switched to)
- questions already waiting at startup or when ^T A turns it on are switched to as well
- only after `autoFocusIdle` (2s) since the last key press (`userIdle`: CoreGraphics' seconds since a key-down, read through `osascript -l JavaScript`; the mouse doesn't count, it can't answer anything and is rarely still; unknown means never), so keystrokes meant elsewhere can't answer the menu
- never while ccs has the terminal's focus and its selection needs you (`selectionNeedsYou`, logged once per wait as not switching), since you may be reading its question there
- nor while ccs has focus within `userSelectHold` of your own pick of another session (`pickHeld`, logged once per wait as auto-focus held)
- and not again until the question it switched to is answered (`focusHeld`).
- Each step goes once per wait to the activity log (`state.LogActivity`, `~/Library/Logs/ccs/activity.log` beside the update log; `noteFocus`): waiting, you're typing, switched, couldn't find its tab, holding on another, answered.
- Both logs share `state.AppendLog`, which rotates at 1MB to `.1`.
- Tests stub `userIdle` and `autoFocusTab`

## Notifications (^T R)

- `notifyCmd()` / `notifyPopup()` / `osc9()` (`notify.go`) - notifications (^T R selects the row, Enter opens its menu, `settings.Notify` as `notify`: off, `terminal`, `mac`; the header's `notifyToggle`, only while on): from each live tick, a listed live session that starts waiting (`waitSignal`: a menu or prompt, or asked; never `Headless()` or a subagent) is notified of once per wait, keyed as auto-focus is (see 1), only while you're away (see 2).
  - (1) `notifyHandled`, by statusUpdatedAt, kept across restarts in `notifyRecordPath`
    - turning it on marks every wait on screen as handled, `markNotified`
  - (2) `notifyAway`: `blurred`, or no key in ccs for `autoFocusIdle`
    - a wait that comes up while you type is notified once you stop
- `osc9` is OSC 9 (DCS-wrapped in tmux) then a BEL outside the wrapper, written through `notifyWrite` like `osc52`
- with `mac` also `notifyMacRun`, osascript with a fixed script and the title and text only as argv.
- The text is the session's name and the question's first line (`notifyText`: `PendingAsk`, else `WaitingFor`; an asked one's last line), through `notifyLine` (`transcript.CleanText`, one line, `notifyMaxRunes`).
- Each goes to the activity log.
- Tests stub `notifyWrite`, `notifyMacRun` and `notifyRecordPath`

## The needs-you screen (^Y): needs.go

- The heading shows the selected held question’s sole claimed PR by agent kind and session ID when it fits. Both board and status must be under five minutes old. A tab-only wait may be a permission prompt even when the transcript still has a question.

- One rule for ^Y and ccs serve's page: mcp `needsyou.go`. `NeedSession.Group` / `Need` judge a session, `NeedPR` a PR (ready without auto-merge; or needing a fix with no owner and no running opener), `CompareNeeds` orders them. A question that leans on what was said before it ("OK to do that?", `leans`) brings that sentence along (`withContext`)
- The groups in order: `NeedQuestion`, `NeedAsked`, `NeedLogin`, `NeedHalted`, `NeedMerge`, `NeedNoOwner`. A held question's wait is the session's own, so a holder taking it over doesn't make it new
- PRs listed under two addresses show once in both (`github.RepeatedPRs`)
- `needs.go` - the needs-you screen (^Y, `openNeeds`, `closeNeeds`): everything waiting on the user in one list (`needsRows`), in that order.
- It is the PR screen with other rows (see [tui-prs.md](tui-prs.md)): `m.prScr` is open, and `m.needs` (a `needsScreen`) beside it gives `screenRows` its rows (`needsScreenRows`). The list, filter, scrolling, mouse, marks and a PR's whole pane are that screen's code, never a copy
- Tab's `liveAttention` reads the same groups (`needGroup`), never a second rule
- a finished session not read stays Tab's alone.
- Sessions stay longest waiting first within each group. On ^Y, s toggles PRs between oldest update and oldest opening within each group.
- `eachRunning` visits only `m.live`, `m.launching` and `m.starting` (shared with `liveNeeds`), so neither a frame nor an Update walks every session.
- `needsLogin` rows are the stuck sessions a lapsed login stopped, ahead of the others: `loginTodo` says what to do by `loginLapses` (one /login for all on an account, then a message to each; only the message once it works), and ccs never logs in
- PRs are marked and merged together as in ^O and ^G, by the same code (`canMark`, `markRows`, `startBatch`; see [tui-prs.md](tui-prs.md)): Space, ^X A and ^X M on a PR's row. The marks last until the screen closes (`dropMarks`), through ^O opened over it; ^G replaces it
- A new group is one more constant in `needsyou.go`, its heading in `needsHeads`, the title's words in `needsTitle` and its tag in `needTags` (serve_needs.go).
- A session's row selects its session, so its right side is the main view's own pane (`sessionPane`: preview, held menu, message box). `listLayout`, `sidebarWidth` and `paneEnd` say it is beside this list, over the hints, so drawing, the mouse and scrolling need nothing of their own
- The list has the keys until Enter, → or a click gives them to the pane (`enterSession`, `focusHeldPane`, `focusChat`; `prScr.pane`, with `needs.inFor` the prompt they went to). `heldKeysActive` needs `prScr.pane` there, so a question never takes the keys as it is passed
- `syncSession` (from `Update`) gives them back to the list once that prompt or box has gone or was left. Esc or ← goes back by hand
- `needsPasses` says which keys on a session's row are the main view's (its pane's while it has the keys, ^X and ^T chords, ^O, ^F, ^S, ^Z); the rest are `prScreenKey`'s, through `needsSessionKey`. A letter with no job there says to press Enter first
- `needsNoSession` (a PR row, or nothing listed) hides the session underneath from everything that acts on the selection (`selectedLive`, `selectedHeld`), and `screenCovers` is that or the PR screen
- `prRow` gives the row's PR to the ^X PR actions, `onScreen` saying ^O isn't open over it.
- `syncNeeds` (from `Update`, whenever something changed or the minute turned) rebuilds the rows keeping the selected one on its line
- when that one is dealt with it selects the next and sets `movedAt`, and the list has the keys, and `needsGuard` drops any but moving, ^Y and ^C for `heldGuard`
- a row you are in the middle of stays, `done`, until you move (`needsHold`): unsent text, a PR being read in its pane, a review, a question or an action under way.
- `autoSelect` never selects while it's open.
- What it draws is in `driftSig`.
- The web page says it doesn't have it (`needsWebNote`) and takes only Esc

## While you were away (^T H): away.go

- `away.go` - what happened while you were away (^T H, `openAway`; `m.away`, an `awayState`; `awayPopup`): at the first use after `awayAfter` (1h) without any, one popup with what needs you now (`needsRows`, worked out as it's drawn), what else is stuck (see 1), what got done (see 2), a newer ccs (`awaySpell.Version` is the version last used; it takes `updatedPopup`'s place, `showAway`) and gaps in ccs watch.
  - (1) `awayStuck`: sessions sharing a reason share a line
    - `stuckWords` for a session_stalled event's reason, `errorWords` for `Conversation.LastError`
  - (2) `AwayWork`, by `AwaySummary.Works`: a session (by name) with the PRs it opened, whose text is its outcome (`outcomeOf`; `tells` refuses a sentence that can't stand alone), else its PRs' titles
    - Whose a PR is: `AwayRaw.Openers` (the watcher's record), else the events' `opened_by`, `merged_by`, then first claim. A cloud session's, or nobody's, share the entry with no name
    - A session with nothing to say has no entry: listed, it counts in `Quiet`; unlisted (a script's `claude -p`), it is left out
    - `Merged` and `Finished` are still saved for an older ccs, and `Works` builds entries from them when that is all an older ccs kept
- `awayDrawn` fits the screen unless `a` asked for all: outcomes on two rows, then one, then fewer entries (`AwayPick`: each project's first before any project's second)
- The cursor is a row's `awayTarget.key`, since what needs you changes while it's open; `awayGo` is Enter, `awayDoes` its words in the hints
- Only what ccs already has: `github.EventsSince` (the events file read back from its end to the spell's start by `logged_at`, at most `awayReadMax`, only the kinds in `awayEvents`), `github.LoadWatchRuns` and the loaded sessions
- never GitHub.
- Reading and summing it up are mcp `away.go`'s (`ReadAway`, `SummariseAway`), shared with ccs serve's Away page
- `away.json` beside the settings (`WithAway`, a flock) holds the last use of any ccs and the last summary: `noteAwayUse` (from `Update`, at most every `awaySaveEvery`) runs `ClaimAway` off the UI goroutine, and the first ccs to claim a spell is the one that shows it.
- A use is `awayUse`: a key, the mouse, focus, a key, click or message from the web page
- not blur, nor a page left open.
- `startAway` (Main only; without it, as in tests, nothing is written) says whether this is an update's restart, which is no use
- `uiState.Away` carries an unread one across it.
- `awayStep`, after every message, puts it together once `lastScan` is known (`mcp.SummariseAway`; nothing shown unless `worthTelling`) and opens it when `awayBlocked` says nothing has the keyboard or a draft, giving up after `awayGiveUp`.
- Its keys are `awayKey` (none for `updateKeyGrace` after it opens by itself)
- ^Y and ^L close it and do their own job.
- It is among `overPopups`' first `reportPopups`, which don't hold up an automatic update
