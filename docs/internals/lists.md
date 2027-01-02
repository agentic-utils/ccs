---
title: Session lists
read_before: changing todos and other lists, their MCP tools, notices, how they show in the TUI, or a field in a file an older ccs also writes
---

# Session lists

## Older ccs processes write the same files

- Each session's `ccs mcp` keeps running the ccs it started with, so an older ccs writes lists.json too: `sessions.Item` keeps fields it doesn't know and writes them back (`extra`, `internal/sessions/listkeep.go`), and each open item's blockers are also kept in `list-blockers.json` (`saveBlockers`), which `LoadLists` puts back on an item an older ccs stripped (`restoreBlockers`: same owner by name or owner id, list, id and created time), and every item's notes, open or closed, in `list-notes.json` (`saveNotes`, `restoreNotes`).
- A clear of known notes or blockers is recorded in lists.json itself. A crash can leave the old companion files behind. Missing fields alone cannot establish a clear because a companion file may be temporarily unreadable.
- A new field another ccs must not lose goes the same way, in a file of its own (`saveKept`, `restoreKept`), since a ccs that knows only the earlier fields rewrites the earlier files

## Lists and their MCP tools

- Lists (`internal/sessions/lists.go`, MCP tools in `internal/mcp/lists.go`): each session's named lists (todos, ideas, ...) in `lists.json` beside the marks (`ListsPath`, stubbed in tests), keyed by session name so they survive /clear, restarts and resumes (see 1).
  - (1) `ListsFile.Sessions`, `SessionLists`: `OwnerID`, the session's id when it last changed one, and `Lists` by name
    - `List`: `Next`, ids never reused while the list exists
    - `Item`: id, text (the title a person reads), `Notes` (the session's working detail), link, assignee, created, done (when it was closed, ticked or cancelled), `DoneBy`: who closed it, a session's name, "" when open or ticked before it was kept, or `@user` on items ticked in the TUI before lists were read only there
    - `Cancelled` and `CancelReason`: closed without being done, by `CancelItem`.
    - A cancelled item keeps `Done` set, so `Open()` is false and an older ccs, which keeps the fields it doesn't know, still reads it as closed
    - `IsCancelled`/`IsDone` tell them apart, an open item is never cancelled whatever the field says, and `List.ClosedCounts` counts each
- A list's name matches `ListName` (lower case; `ListOwner.List` is lower-cased, "" is `DefaultList`, todos), at most `listsMax` (10) a session, made on first add.
- With no lists.json, `LoadLists` reads the first release's `todos.json` (`LegacyTodosPath`, `legacyTodos`) as each session's todos
- the first write makes lists.json and todos.json is then ignored.
- `WithLists` changes it under a flock on `lists.json.lock`, written through a unique temp file, dropping done and cancelled items `itemDoneKeep` (7 days) after they were closed, empty lists and sessions with none.
- `Find(name, id)`: by name, else the session whose `OwnerID` is id (a /rename since), which also wins over lists another session left under that name
- Session counts, reminders and list views check live owner IDs before treating a reused name as a restart. Items kept under earlier names keep their own numbers. A reminder prefixes those numbers with the storage name.
- `changeList` moves them to the new name on the next change (`keepAt`: never over another session's lists), and the owner's own change records its id (a /clear).
- `LoadLists` gives lists with no owner id the one launch-parents.json has for their name (`fillOwners`).
- Who a name means after renames is `internal/sessions/identity.go` (see 1): with both ids known the id decides, and, for who may change a list, two ids under one name are one session (`same`) only when the later transcript began with a /clear and the earlier, no longer running, kept that name to its end (`cleared`, from `transcript.LineageOf`: a transcript's start and end only).
  - (1) `identities`, `RunningNames`: running sessions' names by id, stubbed to nil in every `TestMain` whose package reaches it
- Everything else that follows a session through a rename uses the same file: `ParentsFile.ParentNow(running)` (see 1) and `ParentsFile.Current(running)` (the whole file so, one record a session: `OrgTree`'s input for the scorecard, tree width and the launch reply), both from the records and names the caller already has (`LiveNames` of its scan, triage rows, `hookSessions`), never a transcript or a process listing, so hooks and ccs watch use them
  - (1) a record's parent by its name and id now, following a closed one to the session recorded under its name after it, so a /clear then a rename is one session
- and, where something is given or taken, `stillIs` (`StillIs`): one id, or one name whose recorded session isn't running and isn't known to go by another, so a session only using an old name is never its parent, child, sibling or owner (`RecordFor`, `isAbove`, `moveChildren`, `siblingsOf`, `ownLists`, `liveOrchestrator`).
- `keepRenamed` moves a renamed session's record to its new name before another is written under the old one.
- A session with lists under both its names (`FindAll`) keeps both, never merged, since items go by name and number: the tree shows each (`TreeList.KeptAs`, the older name), both hold a close (`openTodos`), and `blockerList` looks under the name a blocker was written with first.
- Who may change (`identities.mayChange`; only sessions, `ListActor`, never the TUI): the owner (`owns`: also a session that has the name now, unless the owner is known to go by another)
- every session above the owner in launch-parents.json, following ids through renames of the child, the parent or one between (`above`, `recordOf`: the newest record about that session, whatever name it was written under)
- for a list left by a closed session that began before the one the name's record is about, those above that one too
- never a session that only reuses an old name, whose first change moves the old holder's lists to that one's new name (`freeName`)
- and an item's assignee (`isAssignee`, by the record under the assigned name) may tick that item done or cancel it (`TickItem`, `CancelItem`, `assigneeRule`: `mayTick`) and reopen it only when someone else closed it (`mayReopen`: never one it closed itself or one with no `DoneBy`, each refused saying why), never edit or drop it.
- `AddItemWith` (an `ItemChange`; `AddItem` for one with no notes), `TickItem` (reopen opens a done or cancelled item, clearing the cancel; ticking a cancelled item makes it done), `CancelItem` (a reason cleaned by `cleanReason`, at most `reasonMax`; cancelling a done item makes it cancelled, a cancelled one again changes only its reason), `EditItem` (`ItemChange`), `DropItem`
- blocked items (`internal/sessions/blockers.go`): `Item.BlockedBy` (`Blocker`: an item `ID` on the same list, or with `Session` on that session's todos; a `PR`; or `Text`; `At` when set), parsed by `ParseBlocker`/`ParseBlockers` (`#3`, `name#3`, a `transcript.PRURL`, else text; at most `blockersMax`), item refs checked to name an open item and never itself (`checkRefs`; another session's read outside the lock)
- an edit repeating a blocker keeps its `At` (`keepSetAt`).
- Lengths are held only for what a call sets, refused with an error naming notes, never cut: `checkTitle` (`itemTitleMax`, 120) for a new item's text or an edit that changes it, `Blocker.checkText` (`blockerTextMax`, 80) for words the item doesn't already have, so longer ones from before stay valid
- `withFrom` (a move's `(from <name>)`) has no limit.
- `Holding`/`Blocked`/`BlockedText` ignore text past `blockerTextKeep` (7 days)
- `List.OpenSplit` and `ListsFile.UnblockedOpen` count them.
- `WithLists` runs `sweepBlockers` after every change (and saves when it drops any): item refs whose item was ticked, cancelled or dropped (see 1) and expired text go, each item recording an `unblocked` `ListChange` (`Detail` says what cleared and what still holds; `ByOwner` when only its own list's items cleared it, so it isn't told).
  - (1) `clearedRef`
    - another session's item found through `blockerList`: by `Blocker.SessionID`, that session's `OwnerID` recorded by `checkRefs`, then by name, so a /rename that moves its lists never reads as dropped
- `ClearPRBlockers(ended, now)` does the same for PRs
- ccs watch calls it after each pass (`github.clearPRBlockers` in `afterPass`: the watcher's state, else `PREnd`).
- MCP `list_items` prints notes in full (`itemFull`)
- a tool's answer and the tree say `has notes` (`itemLine`).
- `itemLine` (MCP) and `itemExtras` (TUI) show `blocked by ...`
- `list_items` counts `N open (M blocked)`, the preview's Todos block `M blocked`
- text, link and assignee are cleaned where they enter (`cleanItemText`: `CleanText`, one line; `cleanItemNotes`: line breaks kept, at most `itemNotesMax`, 4000, else refused; `cleanItemLink`: http(s) with a host; `cleanItemAssignee`: a session name).
- `ParentsFile.Descendants(root, id, running)`: every session below root, breadth first, a level in name order, each running one under its name now with `Running` set (`treeRecs`: one record a session, as `ResolveParents` picks between two), a record under a node by its parent's id or name, but not by the name of a parent running on under another, each once (a loop ends), at most `treeDepthMax`
- The preview and list tabs use `ListsFile.OwnedBy` to follow a renamed session. They count its lists under earlier names too and retain each original key when matching the selected item across a filter or refresh. Reusing a live session’s old name does not transfer its tasks.
- `ListsFile.TreeOpen` is their open items (`TreeList`) on one list or, with "", every list.
- MCP `list_items` (see 1), `list_add`, `list_done`, `list_cancel` (`reason`), `list_edit`, `list_drop` (`listCall`; `list`, `session`): the calling session's own lists (`CallingSession`; an unnamed caller is asked to /rename), or `session`'s by name, which anyone may read.
  - (1) counts `N open, M done, K cancelled`, the cancelled only when there are some
    - `all`, `include_done` (done and cancelled), `tree`: `treeText` adds the descendants' open items grouped by session, running from `sessions.RunningNames`, capped at `treeSessionsMax` and `treeItemsMax` with what was cut named
- The first release's `todo_*` tools are `listAliases`: answered, not listed, `orchestrator` read as `session`.
- `OpenFor(name, id, DefaultList)` gives `list_sessions`' `todos:` line, `TriageRow.TodosOpen` and `Scorecard.TodosOpen` (a period ending now).
- Notices of changes (`internal/sessions/listnotices.go`, `internal/mcp/listnotices.go`): `changeList` has each op fill a `ListChange` (see 1), which `WithLists` appends to `list-changes.json` beside lists.json (`ListChangesPath`, `appendListChanges`, at most `listChangesMax`) under the same flock once the list is saved, then `NoteListChanged` starts `ccs list-notices` (`SpawnListNotifier`, setsid; stubbed in every `TestMain`) unless one holds `list-notices.lock` (`HoldListNotices`).
  - (1) verb added, ticked, cancelled (`Detail` its reason, told as `cancelled #N (reason)`, never as an edit), reopened, edited with `editDetail` (blockers included), dropped, unblocked (by "ccs")
    - nothing for a change that changed nothing
    - the maker, `ByOwner` when it's the owner itself
    - `Assignees`, before and after
- `TakeQuietListChanges(quiet, now)` takes out, under the lists lock, every change of each owner nobody has changed for `listQuiet` (5s), so each change goes to exactly one process
- the file is removed once empty, and a failed write takes nothing.
- `mcp.FlushListNotices` (one at a time a process, `flushMu`) turns them into one notice a recipient (see 1) and sends each, to the names its sessions run under now (`currentNames`), through `deliverListNotice` (stubbed in tests): the one running session of that name (`github.LiveNamed`; none: `errNotRunning`, logged, not told), the text kept in its messages.json inbox from `listSender` "ccs lists" with `ListNoticeNote` (automatic, nobody to reply to) and pushed as `send_message` does, without typing: a Claude Code socket (`SendEnvelope`, no reply address), `codex queue`, agy the inbox only.
  - (1) `listNotices`: the owner hears every change it didn't make
    - each assignee, not the owner nor the maker, of changes to its items
    - `cancelToggles` drops a tick or cancel undone at once by its maker
    - a notice with a tick or cancel says to reopen with list_done if it disagrees and tell the user why
- For Codex, save the notice to the inbox before dispatch. This holds an ordinary close while the queue command runs. A failed dispatch leaves the same notice in the inbox.
- Every outcome goes to the activity log.
- It runs from `RunListNotices` (`ccs list-notices`, hidden: holds the lock, sleeps until the first owner is quiet (`listHelperSleep`, `listHelperNow`), stops after `listHelperMax`, and before ending lets the lock go and looks again, so a change made while it held the lock is never stranded) and from the TUI's live tick as a backstop (`listNoticeCmd`, `flushListNotices`, stubbed in tui's `TestMain`).
- The orchestrator role (`orchestrator.md`) tells orchestrators to keep their plan on their todos and ideas on an ideas list, `text` for the user and `notes` for themselves, as the tools' descriptions, the close and switch notices and the todo nudge do

## Lists in the TUI: lists.go

- `lists.go` - a session's lists (store and tools: `internal/sessions/lists.go`): `reloadLists` rereads lists.json (or the legacy todos.json) from each live tick when its time moves
- `todoOpenCount` is the summary line's `☐ N` (`todoGlyph`, `sessions.OpenBox` ☐ as the list rows draw it, done items `sessions.DoneBox` ☒ and cancelled ones `sessions.CancelledBox` ⊘ (`Item.Box`, also the MCP tools' text): one cell, not ambiguous, not emoji, drawn from Apple Symbols, whose ink ends past its cell, so a space always follows; `todoColour`, after ⧗ and ◆; list rows show none of these counts), open todos only
- `todoLines` the details' Todos block (open todos up to `MaxTaskLines`, then the rest counted, each other list's open count, the todos open below it from `treeTodoCount` as `N open on children`, `^O all`; never the children's items, which only ^O lists).
- From children: `recountTree` (after `reloadLists` and `reloadParents`, and, when a running session's name changed, `noteRunningNames` (`m.treeNames`, from the live tick)) keeps `treeTodos`, each parent's open todos below it by name and by id (`ListsFile.TreeOpen`), so `todoCell` (`☐ N+M`, `☐ +M` with none of its own) never walks the tree per frame.
- Each list is a tab of the ^O popup (hub.go), read only: a list is how a session tracks its own work, so nothing in the TUI changes one (sessions do, through the MCP list tools).
- `newListPopup` gives it a `listPopup` (`m.listPop`, nil with `listsWhy` saying why for an unnamed session, `listOwner`, or a subagent row; `owner.List` the list shown), todos first and always (`listNames`).
- Its rows are `listTabRows`, read afresh each frame through `tabItems`: its own items, open first, `☐`/`☒`/`⊘` (a closed item's text dim), then every descendant's open items on that list (`TreeOpen`, running or closed: an item left open on a closed session is still open), under a `childrenSection` heading counting the same groups (items, distinct sessions), then one heading a session (see 1), so a name is never repeated on its items
  - (1) `linkItem.group`, `groupHeading`: its name, `(closed)` when `TreeList.Running` is false, and its count
- the filter matches the group too.
- The tab is drawn and moved as the link tabs are (`linkTabBody`, `linksView`: filter box, cursor, n/N), `listHint` is its last line but the keys: `listChangeHint`, naming the child on a child's item, so whose it is shows with its heading scrolled off.
- `Item.InProgress` records explicit starts. An assignment or a busy session alone leaves the item queued. Progress is a subset of open work and leaves the close, stall and nudge rules unchanged.
- `listViewData` splits todos into queued, in progress and blocked work, including children, plus the session’s own done and cancelled items in reverse completion order. The keys use a colon, which custom list names cannot contain. Counts and rows share a snapshot. `readingTodo` and `followTodo` keep the reader on a task through reloads and tab switches.
- `tabHeader` keeps the current tab visible and offsets click targets by the width of the version prefix. The terminal and web page use its cell ranges to handle clicks, including the arrows at the ends of a narrow header.
- Other lists keep closed items behind `▸ N finished` before the children’s items. Filtering searches them too.
- Every open item, own or a child's, is always drawn in full, highlighted or not, and a closed one only while highlighted, else one line cut with … (see 1)
  - drawn in full is its text wrapped under itself after its lead (`itemLead`: box and id only, so the text starts within a few cells of the left edge)
  - then dim, only those it has, `link <address>` (an OSC 8 link; a click on that line or Enter opens it, the hints offering Enter only then), what blocks it (`BlockedText`), `assigned to @name` and, closed, `ticked <when> by <who>` or `cancelled <when> by <who>` and `reason: <why>`
  - and last, its `Notes` in dim text. Blocked shows them for every task, including child sessions. Other tabs show them for the highlighted task.
  - (1) `linkItem.item`, a `listDetail`
    - `expandItem`, whose `cur` puts `›` on the first line, a `│` down the rest and the text in bold, and adds its notes
- Outside Blocked, an open item away from the cursor has a dim `· notes` (`notesMark`) after its text instead.
- The filter reads notes too (`linksShown`)
- the Todos block never shows them.
- The mouse keeps the row it moves the cursor to where it was drawn when notes above it go (`holdRow`), and the popup is as tall whichever item is highlighted (`linksLayout.pad`, from `itemLines.more`), so it never jumps.
- The tab only shows cancelled items: cancelling is the session's, through `list_cancel`.
- Open items not highlighted are wrapped once and kept on the `listPopup` (`openItemLines`, keyed by all they're drawn from, at one width), since a frame lays out the whole list.
- Each item takes as many of `disp`'s rows as it has lines (`dispRows(shown, full)`, which also gives the headings, `linksLayout.heads`; `linksLayout.full`, `.first` and `.linkLine` per row, `.at` the highlighted one's first), so the scrollbar measures lines, PgUp/PgDn move by a screenful of lines (`pageLinks`, also for stacked PRs; rows on the other tabs) and a click on any item's link line opens it
- `linksView` keeps all of the highlighted one in view
- one taller than the list's rows (`overflows`) scrolls within itself: `linksSub` is how far, the view starting there, ↑/↓ and the wheel (`moveLinks` by one) moving it before the cursor, which resets it, as do a new filter, a tab switch, a click on another row and a scrollbar click off it (`scrollLinksTo`).
- A blocked open item's box is in `blockedColour` (`itemBox`, `palBlocked`), and it says so in words, so it reads without colour too: drawn in full by its `blocked by` line alone, in one line (the Todos block, a row's `text`, which the filter reads) by `blockedTag`, `blocked · ` before its text
- `listTabCount` (own open plus children's open) is its tab's count, the same meaning as the PRs tab's

## Documents in ^O

The read-only Documents tab shares the popup's filtering and navigation.
It groups descendants through `ParentsFile.Descendants`, matches owners by
session ID or verified clear, and binds browser focus to the document ID and
availability. A custom list called documents remains a separate list.

`internal/sessions/documents.go` stores declarations in `documents.json`
beside lists.json under a separate lock. Only the calling session can add
or drop its declarations. Resolve symlinks once on add, check the extension
before and after resolution, and return the stored path. For every subsequent
open, walk from the root using directory descriptors and no-follow at each
component. Check and read the same regular file descriptor. A replacement
regular file is allowed so editors can save by rename.

Check on opening ^O, on live scans while open and on periodic agent scans.
Record the first observed absence and prune after 30 days of absence.
An unsafe replacement or a permission error disables opening without
counting as absence. See [the viewer](web.md#documents).

Each session can declare 50 files. Re-declaring an existing path only
updates that entry. The popup schedules a single scan at a time and
ignores replies for an earlier popup. File checks run outside the registry
lock. Under the lock, merge missing dates and expiries only into unchanged
records. The open command captures the selected ID before any file or
listener work starts.

Linked PRs in ^O use PRSnapshot.Lookup and the current in-memory answer. Startup and the background live tick refresh the snapshot when file times or sizes change. Drawing never reads PR files. The status line belongs to the display cache only. Opening the link and the item’s completion state are independent.
