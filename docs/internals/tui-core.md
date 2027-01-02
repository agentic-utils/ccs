---
title: The TUI's model, ticks and drawing
read_before: changing the bubbletea model, a tick, refresh, redraw, popup overlay, scrollbar or the mouse
---

# The TUI's model, ticks and drawing

## The package

- `internal/tui` (all `package tui`, same directory) - the terminal UI and the command line (`Main`): everything else, split by area into the files below

## cli.go

- `cli.go` - `Main` (which sets `state.Version`), flags, `--help`
- A subcommand asked for `--help` exits 0 and does nothing else, and 2 for arguments it can't read: `state.ParseExit` for a flag set, `state.UsageExit` for one that reads its own arguments (`TestSubcommandHelpExitsZero`; add a new subcommand there)

## ui.go

- `ui.go` - the bubbletea model: `initialModel`, `Init`, `Update`, `View`, the list, mouse handling, popups, key hints (`shortcuts`, `hints`), rename/delete/prune actions

## parse.go

- `parse.go` - the background refresh (`startRefresh`, `applyRefresh`) and list items from conversations (`buildItems`, `keepNewer`)
- parsing itself is `internal/transcript`

## live.go

- `live.go` - the live tick (`liveCmd`, `applyLive`) and the resume, fork and focus commands
- finding live sessions and their terminals is `internal/sessions`

## frame.go: redrawing only what changed

- `frame.go` - View hands back the last frame (`frameCache`, set only by `Main`; nil in tests unless they set it) while nothing on it can have changed: the key is `viewGen`, the size and `frameClock` (the minute, or a quarter second while `fastClock`: the working line, a running `!` command, an update's progress, a flashing gauge, a pending send, the pane's held-prompt waits).
- Update moves `viewGen` on for every message except the frequent ones that can be no-ops (`stillCandidate`: live tick and result, held poll and retry, ccs serve's status, and quiet fast ticks), and for those only when `driftSig`, a hash of what they and Update's later steps change, differs
- the same signal skips `sortList` (still: once a minute, `sortMinute`) and `noteHeader` (`hdrMinute`).
- `noteHeader` counts waiting, asked and stuck sessions with `liveNeeds`. When those counts are zero it shows the PR count. The list starts below one shared top row, any errors and the rule.
- A new way for a session to need you belongs in `liveAttention`, and if it can hold for a session in none of those three, in `liveNeeds` too
- `TestHeaderHintFollowsChanges` checks the header against `nextWaiting` through each kind of change and `TestHeaderDoesNotWalkEverySession` counts.
- `brief.go` shares `briefLine` between the title and the row count, including the browser and borrowed band. `syncBrief` starts one five-second tick on a transition. Blur saves the remaining time and invalidates its generation. Focus resumes it. The next key or a matching `briefExpired` clears only the current transient message. `driftSig` includes the generation and note sources, never a countdown.
- Anything View draws that a still message can change belongs in `driftSig`
- `TestStillMessagesDrawAsAFreshView` checks every cached frame against `drawView`.
- Clocks that drawing reads go through `frameNow` (tests stop it with `heldNow`)

## idle.go: backing off when idle

- `idle.go` - the idle back-off: `idle()` is `blurred` or no key, mouse report or focus for `idleAfter` (1 min; `usedAt`, set at startup too).
- While idle the live tick runs every `liveIdleInterval` (10s, `nextLiveTick`) and the fast tick every `chatIdleRefresh` (2s, `ensureChatTick`), and `sessions.Frugal` is set, so Codex and agy discovery and `NoteExecs` skip the full process listing unless `proc.MayRun` finds a process of that name.
- The first key, click or focus after idle (`wakeIfUsed`, from `Update`) starts both chains afresh at full speed: `liveGen`/`chatGen` number them, and a tick, read or `liveMsg.tickGen` from an older chain is applied but never reschedules, so two chains never run

## The live tick

- `liveTick()` / `liveCmd()` / `applyLive()` - every `sessions.LiveInterval` (2s): re-read `~/.claude/sessions` and, for live (and just-exited) sessions, `transcript.ParseAppended()` their transcripts
- updated rows re-sort in place, keeping the cursor
- `applyLive` re-matches and re-counts only changed rows (preview cache is keyed by SessionID+Size+query, so it rebuilds only if the selected conversation changed).
- A live session listed from a transcript it no longer writes (`movedTranscript`, at most every `movedCheckEvery` per session: its first look globs every project folder, later ones look only in folders whose time changed since, from `projectMods`, one listing shared by every session) counts as not listed.
- A live session not in the list yet triggers an early full scan (`startRefresh(true)`, at most every 15s; early scans don't reschedule, so the one-minute chain stays single)

## The background refresh

- `transcript.RefreshTick()` / `applyRefresh()` - Background re-scan every `transcript.RefreshInterval` (1 min), keeping the cursor on the same conversation
- skipped while a rename prompt is open, and dropped if `m.gen` moved (a delete/prune/rename happened while the scan ran)
- search text is built once at parse and shared through `transcript.ParseCache`, so unchanged conversations cost nothing on refresh.
- Once a scan is applied, `releaseAfterScan` (`memlimit.go`) returns the memory the replaced copies held: when the runtime keeps over `releaseSlack` (256MB) beyond the live heap (`footprint`, `worthReleasing`), `debug.FreeOSMemory` runs off the UI goroutine `releaseDelay` (2s) later, at most one waiting or running at a time (`releasing`), then the soft limit is retuned to the fresh live heap
- tests stub `footprint` to zeros in `TestMain`, so no test forces a collection unless it asks

## The refresh note

- `refreshNote()` - header shows what the background refresh is doing: `loading N more` while the first load's rest is still to come, `refreshing…`, `refreshed just now` / `3m ago`, or `refresh failed, list from 3m ago`.
- Minute granularity and a static (non-blinking) cursor keep the idle frame identical, so bubbletea writes nothing and terminals don't show the tab as busy
- don't add anything that changes every second while idle

## A stalled refresh

- `refreshStalled()` - header shows "refresh stalled Nm" when a scan has run over 5 min (e.g. hung network mount)
- it can't be cancelled

## ^R

- `refreshNow()` - Ctrl+R: the minute's work now: a session rescan (`startRefresh(true)`, not if one is running), a PR round (`prNext` reset), the allowance and a ccs update check

## Memory: memlimit.go

- `internal/tui/memlimit.go` - how eagerly the TUI's heap is collected (`tuiGCPercent`, 50, so the dead memory kept beside the list is half its live heap and not as much again; GOGC wins) and its soft memory limit (`setTUIMemoryLimit`: `memoryLimitFor`, at least `tuiMemoryLimit`, else twice the live heap plus `memoryLimitSlack`, retuned every `memoryLimitEvery`; GOMEMLIMIT wins) and `releaseAfterScan` (under "The background refresh")

## The mouse

- `handleMouse()` / `listLayout()` / `mouseLeak` - mouse reporting is on: the wheel scrolls whatever is under the pointer (conversation preview vs session list, by row from `listLayout`, which must match `View`)
- over the list it scrolls only the view (`scrollList`, `listWheelRows` a notch, clamped, never opening on half a session) and sets `listFree`, so `listStart` keeps `listTop` with the selection out of view, through refreshes and re-sorts, until a key changes the selection or the search (`Update` clears it) or `selectSession` selects a session (auto-select, Tab, a link), which brings it into view.
- While the selection's own row is out of view, `listView` pins it at the edge it went off (`listViewport.sel`, `selBelow`: at the top when above the view, at the bottom when below), drawn selected without its tree's connectors (`pinnedItem`) with a dim `┄` rule (`selRule`) between it and the rows
- it takes its rows from the body's bottom, so `start` and every row drawn stay put, the scrollbar spans the body only, and it goes once its own row is in view
- a click on it (or its rule) clears `listFree`, scrolling back to it.
- A click selects the list row under it at that offset (through `listView`'s `at`, which says what each screen row shows, as `View` draws)
- a press on the preview is acted on when the button comes up (`m.sel.pressed`, `selectRelease`: a click opens a link or toggles the details, `clickPreview`), so a drag can select instead (selection.go, in [tui-preview.md](tui-preview.md))
- `clicks.go` - `clickTitle`: on the title row, `? help` and the `^Y` counts do what their keys do. `clickedOutside`: a click off ? help, the changelog, ^T H or ^T E closes it, as in ^O; ^T E's periods are clickable (`usageMouse`)
- a mouse report that arrives split and reads as typed text is dropped before the search box (`mouseLeak`, plus `mouseFragment`: alt+[ and `[<;0-9Mm` bits within 150ms of a mouse event).
- Transcript text goes through `transcript.CleanText` before rendering, so stored colour codes or carriage returns can't reach the terminal

## Screens and popups

- `View()` / `viewScreen()` / `overlayCentre()` - `viewScreen` draws the current screen (list or usage)
- `View` then overlays popups (the update offer) centred on top, ANSI-aware so the screen stays visible around them.
- Screens never draw popups themselves, so any new screen gets them for free

## Deleting

- `bin.go`: `deleteConversation()` moves the conversation to the bin ([transcript](transcript.md), "The bin") at once and takes it off the list; refused while it is open or starting. `restoreCmd` / `applyRestored` bring it back.
- `sweepBin` empties the bin of what is past its days, at most hourly, from the background scan.

## Pruning

- `bin.go`: `shrinkCmd` (^X X) prunes off the UI goroutine, one at a time per conversation (`m.shrinking`), refused while it is open; `applyShrunk` shows the new size and gives ^Z the original.

## Renaming

- `renameConversation()` / `appendLine()` - Ctrl+X E (edit its name) rename: appends a `custom-title` line like `/rename`
- A running Claude session re-appends its own title, so `renameLive` types `/rename <name>` into its tab (`typeSlashNow`); `renameRefusal` says why not, before the prompt opens and again on Enter, which then keeps the prompt.

## Scrollbars

- `scrollThumb()` / `barCell()` / `withBar()` - scrollbars: the thumb's size is the share in view, its position where the view starts.
- The preview's messages keep their last column for it (wrapped to `paneWidth()-1`)
- pressing it takes hold of the thumb, or on the track brings the thumb there (`pressBar`), and a drag scrolls (`dragBar`, `m.sel.bar`), never selecting text. `previewBar` is its place as drawn
- the list's is the sidebar's divider, the PR screen's list's is the divider beside it, and a popup's (^O, ^T F, ? help) is its right border (`borderBar`: the thumb drawn over the rendered box's border beside its scrolling rows, so the text has the popup's whole width; ^O's takes a click on the border or the blank columns before it).
- No bar when everything fits.
- The list's view scrolls as far as `listEnd`: `len(rows)-h`, plus the pinned selection's rows and rule while it sits above the view, since `listView` takes those from the body
- the thumb is placed on that body

## Running it in development

```bash
./ccs                    # search recent (60 days, <1GB files)
./ccs <query>            # search with initial query
./ccs --max-age=7        # last 7 days only
./ccs --all              # include everything, headless runs too
./ccs -- --plan          # pass flags to claude
./ccs link status        # what opens ccs://session/<name> links (ccs link install sets it up)
./ccs prune --dry-run    # preview lossless size reduction of large files
CCS_CPUPROFILE=cpu.out ./ccs   # record a CPU profile of the whole run (or ^T Q to start/stop one, saved beside the update log); go tool pprof -top cpu.out
./ccs profile --kind cpu --seconds 20   # profile the running ccs TUI from another shell (--role watch|mcp|serve, --pid N, --list)
```

### Prompt cache expiry

The terminal, browser and real pane use the same session header. For Claude,
`transcript.PromptCache` tracks the hour prefix and five-minute tail. A read
refreshes the portion used, even without a write. The first record of each
reply approximates the [request start](https://platform.claude.com/docs/en/build-with-claude/prompt-caching).
Sidechains are ignored. Compaction clears the estimate until a new write
identifies a lifetime. Only expired tokens count towards the reload estimate.

`driftSig` includes the selected cache time and sizes. On the idle clock,
`frameClock` also records which portions have expired, so crossing either
deadline changes the frame within a minute without adding a timer.
