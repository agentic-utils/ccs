---
title: The session list
read_before: changing the list: order, rows, marks, sections, pins, nesting, sidebar
---

# The session list

The session list, ^G and ^Y use `sidelist.go` for item spans, scrolling the selection into view, hit-testing, the selected line, pane width and drawing the divider and scrollbar. The session tree supplies its own headings, pinned rows and wheel position.

## List order

- `sortList()` / `startedAt()` / `liveGroup()` / `sortItems()` - list order: newest started first, so rows move only when a new session appears.
- Each sort works out once per item its `startedAt` (`listItem.started`: its `FirstTimestamp`, else its transcript's file birth, `fileBirth`, cached in `births`, else its `LastTimestamp`), and `sortItems` sorts through an index so comparisons never copy a `listItem`: started, newest first, then session id.
- While a search is typed the list is one flat order instead: an exact name (`RankExact`), then running sessions (`runningNow`, `listItem.runningNow`: live, `codexSubagentBusy` or `subagentAliveRow`, not `justClosed`) first, then search rank (`listItem.rank`), then started, then session id
- `nestFamilies` nests nothing (`flat`: every match at depth 0) and gives every family `restSec`, so no tree, pin or pinned section moves a match and no heading is drawn.
- A session's state, unread replies and PRs never reorder anything: the title's colour shows the state, and Tab (`nextWaiting`, by attention tier, whatever the list order) finds what needs you.
- `liveGroup` is only a session's state (waiting on a menu or prompt, asked something, idle with done included, busy, closed), never a sort key.
- `Update` re-sorts after every message except those that only move the selection or scroll (see 1) and fast ticks that changed nothing (see 2), which also keep the header's counts (see 3), keeping the cursor on its session: the selection never changes without the user, with one exception the user asks for by turning ^T A on with a target of ccs or both: `autoSelect` (held.go) selects a session that starts waiting once they've stopped typing in ccs.
  - (1) `movesOnly`: the mouse, arrows, page keys
    - anything that reorders, such as pinning, sorts itself
  - (2) `quietTick`: `chatTickMsg`, and a `chatTickResult` with no new lines and the same status, `sameStat`
  - (3) `headerCounts` in `m.hdr`, `noteHeader`: `tabHint` and `waitingCount`, worked out in Update, never per frame
    - `headerHint`/`headerWaiting` read them
- Folders compare as a `group` value, never a built string, and `sortItems` reorders in place (`permute`), as does `nestFamilies`

## The sidebar, hiding and resizing it

- `sidebarView()` / `sidebarRow()` - the list is a sidebar (see 1), two rows a session (`rowsPerItem`, which the mouse and scroll offset use): marks, title and HITS while searching, then a grey row of age · context · project with the status cell on the right (`statusCells`: open todos and open PR counts, no merged `+N`, which the preview and ^O keep)
  - (1) `sidebarWidth`, `sidebarCols`: the default, a third of the width up to `sidebarMax` 60 while the pane beside it keeps room for full-width replies (`prosePane`)
    - narrower, `narrowCols`: a quarter of the width, `sidebarMin` 30 to 48, giving way so the preview keeps `previewMin` 80 columns while the sidebar can spare them
    - `sidebarSized` moves it by `sidebarOffset`
- short of room `greyRow` drops the context first, then, once the project is down to `projectMin` (12), the todos and last the PR counts, then cuts the project
- the age always stays
- beside it the preview (`paneWidth`), which fills the rows under the search and gains a `Size:` line in its header for the columns it lost.
- Anything sized to the preview uses `paneWidth`, never `m.width`, and the mouse tells list from preview by X as well as Y (`paneX`).
- ^T L (`hideSidebar`, `settings.HideSidebar` as `hide_sidebar`, saved) hides the sidebar in that layout: `sidebarWidth` is 0 (except while a search is typed, since the search filters the list; clearing it hides the list again and `hideSidebar` never changes), `sidebarView` draws the preview alone at full width under a plain rule, and the wheel always scrolls the preview
- ↑↓ still move the selection.
- The header shows the toggle only while the list is hidden
- ? help and the ^X hint row always offer it.
- The session list, ^G and ^Y have one width (`prListWidth` is `sidebarSized` too), so a resize on any of them moves it on all three. The list beside a borrowed pane (`listColsFor`) takes the default only, since tmux sizes it.
- Resizing (`internal/tui/resize.go`): `sidebarOffset` is the width less the default (`settings.SidebarOffset` as `list_offset`, absent at the default, so the default follows the terminal's width; not in `uiState`, since settings carry it over a restart), within `sidebarBounds` (the list never under `listMinCols` 20, the preview never under `previewMin` unless the default already leaves it less).
- An older ccs's `sidebar_offset` was from `narrowCols`: `keepOldWidth` turns it into the same columns from this default, once the terminal's width is known.
- In the PR screen's diff, `keepDiffLine` keeps the cursor on its code line when a resize wraps long lines anew.
- A press on the divider (`onDivider`: column `sidebarWidth`, beside the list's rows) starts a drag (`dragSidebar`, `dividerMouse`, before the preview's own press handling): motion puts the divider at the pointer (`setSidebarWidth`, snapping to the default within `sidebarSnap` 2), the release saves
- a second press within `dividerDoubleClick` puts the default back.
- ^T W (`startResize`, refused with a note while the list is hidden or in its own pane, `resizeRefusal`) is the keyboard's way: `resizing` owns the keyboard (see 1), its `resizeHint` rows in place of the title and search rows as a chord's are
  - (1) `resizeKey`, before anything else in Update: ←/→ and h/l a column, shift+←/→ and H/L `sidebarBigStep` stopping on the default (`stepSidebar`), 0 or = the default, Enter or Esc save and leave, Ctrl+C saves, leaves and quits as ever

## A row's marks and title

- `sidebarRow()` / `listMarks()` - a list row's marks and title
- the title's colour gives the state, on every row, since no section heading says it (`titleColour`, `paintTitle`: magenta waiting on you, light magenta asked something, amber busy, cyan done, plain idle, dim not running; the selected row's highlight hides it), and `stateMark` puts the state's symbol right before the title, so a state never rests on colour alone (see 1).
  - (1) `waitGlyph` » waiting, `askedGlyph` ? asked, `stuckGlyph` ! stuck, `busyGlyph` ● busy, also a working subagent row, `doneGlyph` ✓ done, `idleGlyph` a green (`idleColour`, palGreen) ○ running and idle, also an idle subagent row, `closedGlyph` a grey (`closedColour`, palGrey) · not running, also a finished subagent row
    - every row has one, each shape its own so NO_COLOR tells all seven apart
    - `stateCell` draws a steady orange dot for busy sessions and a lighter one on the selection.
    - listed in `legendLines`
- Each nested row puts its error mark in the trailing space of its connector. Each root row starts with the margin cell (`errMark`: a red `!` when its last action errored, else a space, and a space when it is stuck, whose state symbol is that `!`), its connector (`rowConn`), then `colMarks` (4) cells (`listMarks`): the agent's glyph (`transcript.AgentGlyph`: an orange ✻ for Claude, ⬡ for Codex), a space or pin, the state's cell (see 1) and a space, then the title, so titles stay aligned
  - (1) `stateCell`: the state symbol, never a blank, so names at one depth line up
    - a session in an app ccs can't open says so only on its grey row's `in <app>`
- a user-set name has no mark

## Rows, sections and scrolling

- `listRows()` / `listStart()` - the list as screen rows (`listRow`: part of a session, or with item -1 a section header, a blank row or a closed line)
- the sidebar, the mouse and the scrollbars go through them, never `cursor` arithmetic.
- `listStart` starts from where the list was (`listTop`, kept by `noteListTop` after each Update) and moves only as far as showing the whole selection needs, so a click or an arrow onto a row on screen never scrolls the list.
- With the orchestrator listed there is one section, its tree, and no row, heading or fold outside it, whatever is pinned, closed, orphaned or starting (`TestEveryRowIsUnderTheOrchestrator`).
- Without it the sections (`familyState`, `sectionOf`) are pinned, then the rest, with nothing below it
- there are no state sections.
- Only the pinned one has a header and count, and there is a blank row before every section but the first.
- `sortList` sorts as usual, then stable-sorts by section.
- Headers aren't selectable

## Seen marks and pins: organise.go

- `organise.go` - what ccs remembers per session across runs (`sessionMarks` in `state.MarksPath`, `sessions.json` beside the settings): when you last looked at each (`Seen`), for done.
- `Since` is ccs's first run, so nothing that finished before it is done.
- Looking = selected with its preview drawn while ccs has the terminal's focus, marked seen only once the selection moves off it, so it keeps its place while you read
- its circle stops showing it unread as soon as it is being looked at (`noteSeen`, from `Update`, keeps it in `viewing` meanwhile; `tea.WithReportFocus`, `blurred`; a terminal that doesn't report focus counts as focused), or opened with Enter (`markSeen` in `focusCmd`/`resumeCmd`)
- a session read in its own tab without ccs stays done until selected.
- Seen times over a year old are dropped on load.
- Pins are `Pinned`, in order; ^X P is `togglePin`, Alt+↑/↓ `movePin`. A pinned row has a `⚑` (`pinGlyph`) in the title margin. A root with an error uses the gap between agent and state instead so both marks fit.
- With the orchestrator listed, a pinned session never leaves its parent: `pinsFirst` puts it ahead of its siblings, in pin order. A pinned one never goes behind a closed fold, nor do the sessions above it (`nestFamilies` counts a pin as alive); its own closed children fold under it.
- With none listed, pinned sessions sit in a `pinnedSection` above the rest: a pinned family's `familyState` is negative, its place among the pins (`familyPin`; `sectionOf` folds them into one section).
  - One nested under another leaves it (`nestFamilies` gives it no parent) and heads its own family there; the section's count is of pins, not their children.
- `movePin` swaps with the next pin drawn beside it (`pinBeside`), not the next in `Pinned`, which may be missing from the list or elsewhere in the tree. An absent pin keeps its saved place.
- A pin, unpin, move or undo keeps the selection on its session (`stayOn`), opening a fold that would hide it.
- The orchestrator is always first, so `togglePin` refuses to pin it; `pinnedPlace` says where a pinned session is, for the note and ? help.
- An ordinary session's `familyState` is the constant `restSec` (0).
- An old sessions.json holding `Settled` or `Snoozed` marks loads fine and ignores them
- the next save drops them

## Back, forward and undo: history.go

- `history.go` - back and forward through selections, and undo.
- `noteHistory` (from `Update`, after `autoSelect`) records the selected session in `m.hist` (`selHistory`, by session id, at most `histMax` 50): a step (`histStep`: the arrow and page keys, the wheel, typing that changes the search) within `histRest` (1s) of the last step replaces it, so a run of steps is one entry where it rests, while a jump (Tab, a click, ^O's links, auto-select, anything else) is always its own
- a run back to where it began collapses, and a new selection after going back drops what was forward.
- `historyMove` (Alt+← / Alt+→, only while the box being typed into is empty, as ? is; after text they are word moves) skips sessions no longer in `m.items` and goes through `selectSession`, which clears a search hiding it.
- Undo: whatever acts without asking calls `didUndoable` with what it did and how to take it back. The step holds the session or PR it was about, never "the selected one". Pins go through `pinsChanged`.
- `undoKey` (^Z, free since bubbletea's raw mode delivers it as a key and ccs never suspends) takes back the latest step, then the one before (at most `undoMax`, for `undoWindow`, 10 minutes).
- The title row names the step ^Z would take back (`undoHint`, in the title rather than the hints, which go first on a narrow terminal). Steps expire only in the live tick (`expireUndos`), so ^Z never does something other than what is on screen.
- Steps are in memory: after a restart, an update's included, `ccs bin` still has what was deleted.
- Work that goes on after its key calls `beginUndoable`, then `finishUndoable` or `failUndoable`: ^Z meanwhile is about that work, and takes it back as soon as it's done.
- Undo keeps the selected bin entry until it is back. A temporary refusal leaves the same change available to retry. A second key while that restore is running starts no other restore.
- A step whose bin entry comes back another way (`undoStep.bin`, the bin popup) is dropped (`broughtBack`), so ^Z never offers what is already undone.
- After a failure takes a step off the list, ^Z only says what it would undo for `undoSettle` (1s), since its meaning just changed.
- `closing.go`: ^X K and ^X W on an idle session, whose undo is `resumeClosed`: it resumes the session; what it gave its parent stays there.

## Spawned sessions

- `Conversation.Spawned` - first user line has `entrypoint: sdk-cli` or a `teamName`: a candidate for nesting under the session that started it.
- A teammate keeps its team as `Conversation.Team`, and `spawnParent` puts it under the team's lead (`teamLeadOf`: `transcript.TeamLead`, the `leadSessionId` in the Claude folder's `teams/<team>/config.json`, kept once found; with the config gone, the listed session whose id starts as a `session-<id>` team name says, `transcript.TeamSessionPrefix`), never by prompt matching, which can't find one.
- Apps you type in start sessions as `cli`, `claude-desktop` or `sdk-ts` (T3 Code)
- `sdk-cli` is `claude -p` and the Agent SDK's CLI

## Headless runs

- `Conversation.headless()` / `hideHeadless()` / `showHeadless` - a one-shot run nobody talks to is headless: `sdk-cli` with a single `promptId` (a second prompt, anything that talked to it, flips it back) and no user-set name, a `codex exec`, or an `agy -p` run with one prompt (`Conversation.AgyPrint`).
- `hideHeadless` (from `updateFilter`, after the search, so the search can't find them either) leaves them out unless `--all` (`showHeadless`, set only at start), an `is:headless` search, pinned, or opened through `selectSession` (`revealed`)
- nesting under a shown session doesn't keep one (a script's `claude -p` loop would hang dozens under it), and running doesn't count, since a backtest runs dozens at once.
- Nothing on screen says they are hidden.
- `ccs mcp`'s list and search skip them unless `include_headless`
- A running `claude -p` with no transcript (`--no-session-persistence`, `scriptRun` in internal/mcp/sessions.go) is headless too, named or not: `ccs sessions` shows it only with `--all`, `list_sessions` with `include_headless`, triage never
- `read_session` reads any
- `applyLive` hides them too, so a hidden run that writes a line isn't put back in the list by the live tick.
- One never counts as needing you: `NeedSession` and triage ignore its status and its last words, and it's never offered for reopening (`offerReopen`).

## Nesting spawned sessions

- `nestFamilies()` / `spawnParent()` / `findSpawnParent()` / `transcript.SpawnCmd` - a spawned session sits under the session that started it, marked `└` (`listItem.depth`).
- Claude Code records no parent, so `transcript.trackTools` keeps each `claude -p` / `cswap run` Bash command a session runs (`Conversation.spawns`, text normalised by `transcript.SpawnText`), and the parent is the session whose command holds the child's first prompt within 10 minutes before it began (2 for a prompt under 20 characters), the closest in time
- found once and cached in `m.parents`, a miss retried when the list grows.
- `sortList` nests after sorting: a family sits where its first member landed, its newest-started session's place, so only a new session in it moves it
- A child nests under its parent when that is shown, else under the nearest shown session above it (`shownAncestor`: launch parent or spawn parent, up to five levels), so a headless codex exec's subagents sit under the Claude session that ran the exec.
- A Claude subagent's row (`transcript.KindSubagent`) is `Spawned` with its session as `ParentID`, so it nests the same way, and counts as running while not finished (`subagentAliveRow`), so it never waits behind a closed line.
- Esc on a nested row selects its parent row (`parentRow`: the nearest shallower row above, which is always listed, since a fold or closed line hides a parent's tree with it), one level a press with the search kept
- at a top-level row Esc clears the search, keeping the selection (`clearSearchKeepingSelection`); with none typed it goes to the top.
- With the orchestrator listed, a session with no parent of its own is drawn under it (`drawUnder`, drawing only), so Esc there goes to the orchestrator

## Layout

The sidebar, the only layout:

```
  ccs · coding cli sessions · v0.66.0 · refreshed just now · 1 waiting   ^T A auto-focus: ccs  ^T K auto-restart off  ^T I auto-update on   ? help  ^C quit
  > type to search...                                                                          (N/total)
───────────────────────────┬────────────────────────────────────────────────
 ✻ ● fix login flow        ┃▸ fix login flow · app · opus 5.5 · 9% ctx · PRs ✓1  ^X F details  Mon 8 Jan 12:00
     5m · 92k ctx · app    ┃                    (the top message's time; ^X F or a click adds the details below)
 ✻ ○ refactor auth         │❯ message text here...                                        │  (a grey row)
     now · 281k · api    ✓1│                                                              │
 ✻ ✓ sidebar idea          │● response text here, wrapped                                 ┃
     3h · 40k ctx · ccs    │  with a hanging indent                                       ┃
                           │                                                              ┃
                           │● Bash(cd /x && ls                                            ┃
                           │  git status)                                                 │
                           │                                                              │
                           │  ✻ 6m 53s · 12:07                                            │
```

- Sessions are newest started first, with no state headings: each title's colour gives its state, and a symbol before the name says it too (» waiting, ? asked, ! stuck, ● busy, ✓ done, ○ idle, · not running).
- The orchestrator comes first with every other session drawn under it, pinned ones first among their siblings, and no heading
- with no orchestrator set up, pinned sessions sit in a `pinned` section and the rest is an ordinary list below them.
- While a search is typed the list is flat, with no sections or trees: an exact name first, then running matches, then name hits, phrase, the rest.
