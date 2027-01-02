---
title: The ^O screen and the PR screen
read_before: changing ^O, ^G, or acting on a PR from the TUI
---

# The ^O screen and the PR screen

## The ^O screen and PR actions: hub.go, practions.go, prdetails.go

- `hub.go` opens full-screen session tabs. Tab and Shift+Tab move between tabs and wrap. ←/→ do too outside PRs unless editing a link filter. Each tab keeps its own filter and position. Clicks use the same labels on the terminal and on the browser page.
- `sessionprs.go` keeps the previous PR screen and needs-you selection while the tabs are open. The PR tab supplies a snapshot of rows to `allScreenRows`. A worker’s name appears on the row. Updates change status without moving the selection. The session’s merged and closed PRs come last under done.
- `prScreenKey` handles PR keys, including / to filter, f to switch views and o to open GitHub. Other tabs use `popKey` and filter as you type. Esc from the list with an empty filter restores the previous screen.
- The tab row shows each tab's count (`tabLabel`: the PRs tab's open PRs GitHub has answered for, `prOpenCount`, a list's `listTabCount`) and the cursor's place (`rowPlace`, 3/25) on every tab.
- `rowPlace` counts what the tab's count does: the finished rows are apart (`1/4 finished`), and the `N finished` line has no place.
- PR actions (`practions.go`): on a PR row (`prRow`), the popup's own ^X chord (`popChord`; ccs's chords don't start while a popup is open) then M, D or C (see 1) acts as the user through `prActRun` (see 2).
  - (1) `prPopKey`, `prActKey`, `prKeys` by the PR's state: M is `mergeKind`, judged from `Status` with the ccs depends waits taken out: merge when ready (asking first, naming them, when optional checks fail), auto-merge while it waits on checks or GitHub, admin merge when branch protection holds it (needs you, review required, a stale approval, blocked), merge again once a merge queue dropped it, nothing with conflicts or while in the queue
    - D draft or ready
    - C close or reopen
    - a draft refuses merging, a merged PR everything
  - (2) `github.ActOnPR`, `internal/github/practions.go`: `PRAction.ArgsWith`, `gh pr merge --merge` / `--auto --merge` / `--admin --merge`, a merge commit whenever the repo allows one
    - `--squash` or `--rebase` only when the repo turned merge commits off and the user picked one
    - `gh pr ready [--undo]`
    - `gh pr close|reopen`, through `PRActGH`, then `PRActLookup` asks GitHub, never the watcher, for its state straight after (again for up to `mergeCheckFor` until a merge shows): gh also says yes when a PR only joined its base's merge queue, so `PRActResult.Landing` says merged only on GitHub's word, else `LandingQueued` (`PRInfo.Queued`/`HasQueue`; Status then says `queued to merge`) or `LandingUnseen`, and the owner is told to keep its branch until it has merged
    - then each live claim (`claimLive`, once per session) gets `PRActionText` through `SendPRNotice`, an automatic notice with `prActSender` "ccs pr action" and `PRActionNote`, never `ccsSender`/`CcsNote`, no typing
    - a send failure is named in the note, not an error
- The admin merge (in red, saying why it's held) and a merge or auto-merge of a PR ccs depends says waits on another, ask y/n first (`prAsk`, drawn by `prActLine` above the hint row; any key but y/n/Esc is ignored meanwhile)
- Close, reopen, draft and ready run at once and are undoable (`prOpposite`): ^Z runs the opposite one on that PR (`undoPRAct`, `prUndo` in the popup and on the PR screen), which adds no undo of its own.
- `prActLines` names what ^Z would undo beside the keys and the outcome; with no PR view open the outcome is the list's note.
- gh failing doesn't decide it: `wentThrough` asks GitHub about the PR, for up to `mergeErrFor` when the error leaves it open (`unsure`: a timeout, a lost connection, a 5xx).
- a merge or auto-merge GitHub allows, and those, run at once (`prAsk` with no text, started by `runUnasked`, also after `applyPRMerges`).
- O opens the PR in the browser and S selects its owning session (`prOwnerKey`, `prOwnerSession`: ^G's row, else the claims read for its details, else the watcher's `OpenedBy`, else on ^O the child row's session by `childPRName`, else the session ^O is on; a grey note when none is listed).
- Selecting a PR shows its details and conversation immediately. The session view reads local claims with `ownersCmd`. Enter moves focus into the pane.
- Branches, auto-merge's method and the times come with the reads ccs already makes: `PRInfo.HeadRef`/`BaseRef`/`AutoMerge`/`AutoMergeMethod`/`CreatedAt`/`UpdatedAt` from the batch GraphQL query's scalar fields, and the watcher's pull read (`WatchedPR.HeadRef`, `AutoMergeMethod`) through `watchedInfo`.
- For a single PR, the merge key captures the current head commit, base branch, action and dependencies. A changed status or disagreement with the loaded page or diff stops the request. The method lookup answers only its own pending request. GitHub receives `--match-head-commit` for that commit, including when enabling auto-merge. Later pushes still follow the repository’s auto-merge rules. A different commit appearing in the queue cannot confirm a failed request.
- Before a merge question, the repo's merge settings (`github.LookupRepoMerges`: `repos/<owner>/<repo>` through `ghJSON`, so the rate limit and ETags apply, cached per repo for the process, a failure not kept; `CachedRepoMerges` never asks) are read off the UI goroutine when not known (`prMergesMsg`, `applyPRMerges`; Esc on that PR stops waiting): merge commits allowed asks as before
    - each PR has its own wait (`prMergeWaits`), counted by `prActBusy`'s cap, `startBatch` and `prActionBlocker` as a running action is
    - moving to another row, closing the screen or a question elsewhere doesn't end it: `mergeAway` starts the merge if the PR is as it was at the key press and nothing needs asking, else leaves why it didn't as the PR's outcome
- off, the question says so and offers only the methods the repo allows as keys (`prAsk.methods`, `prMethodKey`: s squash, r rebase, n/Esc cancel; y isn't an answer), the admin one still red
- never a silent fallback.
- Settings that can't be read try a merge commit, and GitHub's refusal (`github.MergeCommitsRefused`) then offers the choice in `applyPRAct`.
- Actions and reviews run through `prSeenThrough`: ccs's exit waits for those already sent (`finishPRActions`), printing and logging how each went
- Actions on different PRs run at once, at most `prActMax` (4) of them (`prActing`, a `prRun` by PR), each off the UI goroutine
- `prActBusy` refuses with a note (`prActNote`), queueing nothing, a second action on a PR one is running on and any past the cap, both when the key is pressed and when a question's answer starts it (`startPRAct`).
- While one runs its PR's row and details say what it's doing (`prWhyFor`, `prActDoing`) and so does the action line when it's highlighted
- `applyPRAct` keeps the outcome as its PR's (`prDone`, a `prOutcome`, red on failure, a failure also marking its row `action failed`), shown while that PR's row is highlighted and cleared by the next key pressed then (`keySeen`, `shownOutcome`), so one finishing never wipes another's note or state
- A delayed refusal stays in the PR’s note while a filter, jobs menu, review or other question has the keys. A merge shortcut in an open filter can request a method while the filter is unchanged. Typing into it cancels a pending choice.
- `applyPRAct` logs it to the activity log, and stores the fresh answer in `m.prs`, which `staleAfterAct` keeps over a watcher record or last known status older than the action (`prActedAt`).
- The PR tab's `prActLine` (the keys for the highlighted row, letters alone mid-chord) takes two of `linksView`'s rows
- a question or outcome is wrapped to the popup's width, never cut (`prActLines`; an outcome at most `prNoteMaxLines`, the last line pointing at the activity log, which has the whole of it), and `linksView` gives the list that many fewer rows so the hint row stays on screen.
- Stats `tui.pr_*` (`prActStat`).
- Tests stub `prMergesCached`/`prMergesLookup` (TestMain: merge commits allowed, GitHub never asked), `prActRun`, or `github.PRActGH`, `PRActLookup`, `SendPRNotice` and `LiveByPID`

## The ^O screen's link tabs

- `visibleLinks()` / `linkTabBody()` - a link tab of the ^O screen: collects the OSC 8 targets in the preview as drawn (top to bottom, each once; a link split word by word or across lines is joined back into its text), listed in the popup, which owns the keyboard (see 1).
  - (1) ↑↓ ^P/N, enter opens and leaves it open, ^O closes, esc too once the filter is empty
    - the mouse is a shortcut for those keys (see a): the wheel moves the cursor one row a notch as ↑/↓ do (`moveLinks`), the view (`linksTop`) following only once it reaches an edge, as the session list's keys move the selection, a click on a link opens it as Enter does (`openLinkAt`), one on the scrollbar scrolls there (`scrollLinksTo`, the cursor kept in view), one in the filter box puts its cursor there, and one outside the popup closes it
      - (a) `linksMouse`, hit-tested against `linksView`, the layout `linksPopup` draws from, at `overlayOrigin`, where `overlayCentre` puts it
    - typing goes to its filter box, `linksInput`, an `editKey` box like the others, and `linksShown` keeps the links whose text as shown or address matches by the search's word rule, so a PR's status is searchable
    - the list scrolls with the cursor when taller than the screen, with its scrollbar on the popup's right border
- PR rows are `prRowLines` (prrows.go), drawn from the status at each frame
- `linkText` is what the filter matches

## How a PR reads in a list: prrows.go

- `prrows.go` - how a PR reads in a list, shared by ^O's PRs tab, the PR screen (^G) and the preview's PR lines (the short title and status, `prShort`)
- the parts `ccs prs` uses too are in `internal/github/prtext.go` (`ShortTitle`, `ShortName`, `PadTo`, `StackedPR`, `SameNumber`, `SamePR`, `PRMark`, `PRGroup`, `PRDraft`).
- `ShortTitle` drops what a person doesn't read: `titlePrefix` (`ABC-123/feat: `, `fix(scope): `: a known conventional type, with tickets only before it; never a bare `ABC-123: `, `feat!: ` or anything else unsure) and `[DRAFT]` on a PR that is one, then capitals the first word unless it's a name in its own spelling.
- `prShort` is `prWhyFor` in at most about 20 columns, from `github.PRInfo.ShortStatus` (worked out from `Status`'s words, so they never disagree: `2 checks failing`, or the one check's name when it fits).
- The full title and status are in the conversation pane and the filter. All three screens use `boardLines` for PRs.
- One PR under two addresses is listed and counted once (`repeatsPR`, `SamePR`): the repo differs by case only, or by case, dots, dashes and underscores with the same number and the same creation second (a renamed repo, whose old address GitHub still answers)
- nothing is asked of GitHub, and any other pair stays two

## The PR screen's rows: board.go

- `board.go` - the PR screen's rows (^G; the screen is `prscreen.go`): every open PR of yours from `github.BoardPRs` (see 1), fetched off the UI goroutine each time it opens (`boardCmd`, one at a time, `boardBusy`).
  - (1) ccs prs's `PRsList` with its defaults: the saved watcher state's author and owner, else the gh login, asked once a process, `boardLogin`
    - a running ccs watch's state, else `sharedFetch`, one GitHub pass per `prsFresh` across every ccs process, so opening it adds no lookups of its own
    - when the watcher's state covers `--owner`'s owners only, the author's open PRs elsewhere are added from one author-wide `gh search prs` with no details (`outsideRows`, `sharedSearch`: at most one per `prsFresh` across every ccs process, `prs-search.json` and its lock beside the settings), as `PRRow.Outside` rows whose status says `OutsideStatus` until something looks them up
    - `boardFetch`, stubbed in tests
- If the selected PR leaves the filtered board, the highlighted row, detail pane and actions move together. With no visible row, no PR is selected. Keep an open review draft under its original target before changing rows. Wait for Esc before accepting commands on the new row, since further typing may be part of the old comment. A watcher snapshot or return from session tabs only updates local state.
- `PRRow.Info` (json `-`, `watchedInfo` plus the merge order, `Read` the report's time when the record has none) goes into `m.prs` in `applyBoard` unless a newer answer or one from straight after an action is there (`Older`, `staleAfterAct`), so drawing (see 1) and the PR actions (`isPRTab`: ^X M/D/C/O/S as on ^O's PRs tab) read one place
  - (1) `boardText`: status, repo#N, `PRRow.Owner` (claims.md), age from `PRRow.CreatedAt`, title
- the rows (`boardItems`) go under `boardSections` (ready, needs you, waiting, draft: `boardSection`, draft being ccs prs's `draft` status within waiting), rebuilt with the cursor kept on its PR when an answer lands. `s` (`m.prOldest`, kept while ccs runs) puts the longest open first within each group.
- `sideList.layout` wraps PR and needs-you session titles at words across up to three lines, indented after the mark. The terminal, mouse and browser share its row map. A final line shows the details (`boardLines` uses `github.StackedPR` for repo#N, short status, owner and, never cut, how long it's been open at the right edge; a PR also listed under another address once, `boardRepeats`; `sectionSays`: the status its heading gives is left out), `boardText` the one-line form its filter matches.
- `boardSession` and `prOwnerSession` find the listed session that owns a PR for ^X S.
- `boardStatus` says where the rows came from and how old (`from ccs watch · as of`, or `no ccs watch running: ccs watch keeps this current`), or the fetch's error.
- Session PRs keep their own 1-minute rounds (`prCmd`). ^O warns about an old status only for a listed non-final PR marked (old). It shows a board refresh failure only if the latest board answer arrived during this visit.

## The PR screen: prscreen.go

- Short `needs.note` and successful `prActNote` messages can occupy the title. `prFootLines` skips just the displayed note on a local copy. Stored `prDone` outcomes and their undo actions remain attached to each PR. The ^O title keeps the original tab positions.
- ^G and ^Y share `prListTitle` for counts, marks, sort and freshness. On the PRs tab `tabHeader` reserves room for stale or failed refresh warnings when calculating both terminal and browser click targets. Keep the active tab visible even if only a warning symbol fits.
- On ^Y, s changes only PRs within a group from oldest update to oldest opening and back. `syncNeeds` keeps the selected item and its line where possible. Sessions always stay longest waiting first.

- On ^G, ^Y and the PRs tab of ^O the idle footer is just the rule. Keep questions, progress, outcomes and active filter or job prompts below the panes. ? opens help.
- ^X overlays the top rows without moving mouse targets. The browser uses the same wrapped keys above its panes. Session rows in ^Y use session chords and keep active menu and message box keys.

- `sidelist.go` - the list beside a pane that ^G and ^Y share: `sideLayout.items` says which item each display row shows, and drawing (`sideList`, `joinSides`), scrolling (`sideTop`) and clicks all go by it. What differs is the rows (`screenRow`, `screenRows`): the board's, or `needsScreenRows` while `m.needs` is set (see [waiting.md](waiting.md))
- `cursorFill` fills every line of the selected row to the list's width, in the session list's `selectedStyle` while the list has the keys and on grey (`userBg`) while the pane has them. Every popup fills its highlighted row with it too (`pickRows` for a small menu), an opened item only its own text
- `prscreen.go` - the PR screen (^G, `openPRScreen`, `closePRScreen`, `m.prScr`, a `prScreen`): a screen of its own (`viewScreen` draws `prScreenView` while it's open; popups still overlay it), the list (see 1) left at `prListWidth`, its scrollbar's thumb drawn on the divider, the selected PR right (`prRightPane`), following the selection with no Enter.
  - Before handling a filtered board key, check visibility again. Age and owner labels can change between GitHub reads. Drop input meant for a row that disappeared.
  - (1) `prListPane`, `screenRows` filtered by `/`'s box with the search's word rule, the selection kept by address in `prScreen.sel`
- `boardLines` puts `HumanApproval` on the wrapping title line so the older-commit qualifier stays visible. The existing paginated watch review read and batch GraphQL opinions supply this label from each reviewer’s latest deciding review. Bot accounts and logins ending in `[bot]` are excluded from the label. Neither the verdict nor watch events use it.
- Only the selected PR page requests commit ancestry.
  - `parsePRPage` follows first parents from the head through up to 50 PR commits.
  - It recognises a two-parent merge from the base when the second parent appears in the 50 recent base commits returned by the same query.
  - The first-parent count is independent of the base history window.
  - If the path is missing, for example after a force-push, the page omits the count.
  - `PageApproval` stores the result with the head.
  - `pageNotes` lists people, bots and deleted accounts separately and marks mismatched snapshots unverified.
- A change to the PR head clears the human approval label before any optional review reads.
- The selected page remembers the list head and timestamp so a lagging list does not trigger repeated reads.
- The right pane shows the conversation, description, diff or actions (`model.prTab`, kept while ccs runs, so ^G reopens on the view last used), named as tabs in its heading (`prViewTabs`: the shown one underlined, reversed while the pane has the keys).
- A focused pane: `prScreenKey` (from `Update` after the palette, while no popup is open; the ? popup over it is handled there too) owns the keyboard, so its keys are single letters, going to the list or the right pane (`prScreen.pane`): `prEitherKey` first, the keys that do the same from both (see 1), then `prListKey` (see 2) or `prPaneKey` (see 3).
  - (1) f (also Tab/Shift+Tab outside ^O) `nextPRView` and `showPRView` (Shift+Tab cycles backwards), each view keeping its scroll
    - Space (the pane only: on the list it marks) and b a page, ^D/^U half, t resolved threads, n/p file and ]/[ hunk through `nextStop`, which from the conversation flip to the diff, }/{ the unresolved threads (`nextThread`)
  - (2) ↑↓ j k ^P ^N, PgUp/PgDn, g/G, Enter/→/l the pane, / filter, r the rows again, Esc clears the filter then closes
    - in the filter box ^G still closes the screen, and ? is help while it's empty, typed after text and then left out of the hints
  - (3) ↑↓ j k a line, PgUp/PgDn, g/G, ^P/^N the previous/next PR in the same view, r, Esc/←/h back to the list
    - the diff may scroll to its last line so the last file can sit at the top
- ^X then M/D/C/O/S go through `prPopKey` as on ^O's PRs tab (`prRow` is `prScreen.sel` while it's open), o opens the PR in the browser, ^O narrows to one session, ^G closes from anywhere; of the ^T chords only ^T W does anything, resizing the list (see [tui-list.md](tui-list.md)).
- Selecting (see 1) puts all three views at their top, shows the page saved on disk at once when none was read this run (`cachedPRPage`, `github.CachedPRPage`, no network), and `prRest` waits `previewDebounce` (`prSettledMsg`; `applyPRSettled` drops a wait for a PR the selection has left) before `prPaneFetch` (the page, and the files while the diff is shown; Enter and Tab fetch at once).
  - (1) `selectPR`, from `moveScreen`, `openPRScreen`, `seekPR` (^G in ^O opens on its highlighted PR, at once or when the answer lists it), `applyBoard`'s first row, and the mouse or ccs itself through `settle`, whose command `Update` starts
- `pageView` pins details above activity. The description has its own tab and scroll. When only the status and checks fit above activity, `compactDesc` puts the remaining facts below the checks and before the body. The first four failing checks are shown in conversation, required first. Click `+N more` for every link above the description. The browser shares the selected tab and keeps its own scroll positions.
  - `pageParts` draws the page once into `prScreen.cache` (`buildPage`): facts in two columns where both fit whole (`factLines`), the description through `renderBody`, and `drawActivity`.
  - The activity is issue comments, reviews (a COMMENTED one with no body left out) and review threads (`threadLines`, resolved folded to one line until t), newest first, a thread by its latest comment (`PRThread.LatestAt`). `More*`, all older, is counted at the end.
  - `keepPlace`: activity drawn again keeps the entry and line at its top (or on the clicked row, `prScreen.anchor`), and `newerThan` counts what came in above. Only a page asked for shows from its newest (`prScreen.follow`): a PR just selected, r at the top, your own post.
  - The hint row reads `prScreen.descCut`, what the last layout found, since the layout needs the hint row's height.
- `reviewed.go` reads marks with the files and refreshes them on live ticks in the diff. `github/reviewmarks.go` stores digests of PR and path, patch (status and previous path included, blob ID when no patch is available) and the date in `reviewed-files.json` beside settings. Locked writes check the previous mark. Reads and writes prune marks after 90 days. The remaining files filter skips reviewed patches before laying out the diff, keeping cursor and comment targets aligned.
- The diff (`diffLines`, memoised in `prScreen.diffCache`, returning the lines and where each hunk and each file starts): every file in one stream, a `fileHeader` row each (`prFileStatus` letter, path, counts, a rule), its patch through `diffBuild.file` (see 1), a line too long for the pane wrapped (`wrapCode`, at most `diffWrapMax` rows)
  - (1) old/new line numbers from each hunk header, `hunkStart`
    - removed red, added green, headers cyan
    - its review threads (Review threads, below) under the lines they're on
    - no patch or over `diffMaxLines` summarised
- `diffHeading` counts the unresolved threads (`threadsHeading`) and names the file and hunk the view's top is in (`stopIndex`).
- GitHub (`fetchPRPage`, `fetchPRFiles`, `cachedPRPage`, `ghBackoff`, stubbed in `TestMain`): only for the selected PR once rested, on Enter, f or r (`pageCmd`, `filesCmd`, one at a time per PR, `prPageState`/`prFilesState` in `m.prPages`/`m.prFiles` for the run)
- `pageCmd` skips a page held at the shared state's `UpdatedAt`, `filesCmd` files held at the page's head (`pageHead`).
- A files read carries the head known at its start. If the page changes commit, discard the old patch and its comment targets. Read the replacement only while that diff is selected. With no known head, the first files read waits for the page already in flight.
- Never polled: `prScreenFollow`, after a board answer or a PR round, reads the selected page again only when `m.prs`' `UpdatedAt` moved.
- The title row names `github.Backoff` while GitHub is refusing.
- `prScreenShortcuts` is its ? help
- While a review is written or a PR question is open, the mouse leaves the list and focus alone, so the PR on show stays the one it is about; the pane still scrolls.
- Review threads (`prthreads.go`): `diffThread` draws one in the diff, a frame indented clear of the line numbers (`threadIndent`), its head saying unresolved or resolved and where (`threadWhere`: a range, the old version, the whole file, outdated).
  - No thread is ever left out: one with no line in the patch as it is now is at the top of its file, unresolved first (`diffBuild.top`), with the code it was written on (`hunkLines`); so are those of a file with no patch or one too large to draw.
  - A renamed file takes the threads of its old path, and a file no longer in the diff gets a header after the others (`goneHeader`).
  - An unresolved one is always whole. A resolved one is one line unless `threadOpen`: `showResolved` (t, all of them) or, for one by itself, `threadFlips` by `PRThread.Key` (Enter, t or a click with the cursor on it).
  - `keepDiffPlace` keeps the cursor on the same line, at the same row, when threads open, fold or arrive.
  - `prDiffCache.threads` is the thread on each row and `open` where each unresolved one starts, which } and { go through (`goToRow` leaves the code above it in view). From the conversation they open the diff and `wantThread` waits for both reads.
- `prselect.go` anchors a drag in one PR section. The shared selection code strips gutters and joins wrapped rows. A click acts on release.
- `prScreenMouse` the wheel (the list under the pointer moves the selection, the pane scrolls), a click on a row (the list gets the keys) and a click on the pane (it gets them; `clickPRPane`: a link opens, on a resolved thread's own line it opens or folds that one, in the diff the cursor goes to the line)
- on the divider the wheel moves the list and a drag resizes it (`dividerMouse`, before `prScreenMouse`).
- An update restart doesn't restore it (`screenName` stays "list")

## What the PR screen reads from GitHub

- `internal/github/prpage.go` - the PR screen's GitHub reads: `FetchPRPage` (see 1), `FetchPRFiles` (`ghPaged` over `pulls/N/files`, so through `ghGet`'s ETag cache, with patches) and `Backoff` (each resource `gh-limit.json` says ccs isn't asking, read only, never asking GitHub).
  - (1) one GraphQL query, `prPageQuery`, for the body, the newest 100 issue comments, reviews (pending ones dropped) and review threads with 50 comments each, the older ones counted in `More*`
  - a thread also has its id, its range's start, `WholeFile` and `Hunk`, the last lines of the diff it was written on (`tailHunk`); a saved page with threads but no `HunksRead` is from an older ccs and is read again
    - `PRPage.Newest` says so: a page an older ccs saved held the oldest, so `CachedPRPage` gives one with `More*` back only with it
    - saved in `pr-pages/` beside the settings (`prPageFile`, kept `prPageKeep`, `prunePRPages`) and given back unasked when the caller's `updatedAt` matches and it isn't forced
    - a failed query returns the saved page with the error
- Every string is cleaned with `transcript.CleanText` as it's read

## Reviewing from the PR screen: prreview.go

- `prreview.go` - reviewing from the PR screen: a approve, x request changes, c comment (`prReviewStart`, from `prScreenKey` before `prEitherKey`, refused with a note while `m.prPosting` holds another): on the line under the diff's cursor while the diff has the keys (see 1), else on the PR's conversation.
  - (1) `prScreen.diffCur`, moved by ↑↓ j k PgUp/PgDn g/G in `prPaneKey` through `moveDiffCursor`, kept in view by `scrollDiff`, drawn as a yellow ▌
    - `diffTargetAt` reads `prDiffCache.targets`, which `diffBuild.file` fills for each added (RIGHT, new line), removed (LEFT, old line) and unchanged (RIGHT) row
    - a row that isn't code, or a head `pageHead` doesn't know, is refused with a note
- Browser review keys carry the editor, text and cursor they saw. Enter to post, Esc to discard and a confirmation key need the current view. Plain typing can continue from earlier frames in one uninterrupted edit by the same browser. Enter to preview a non-empty approval can only open the question.
- A `prReview` in `prScreen.review` is a box that owns the keyboard (`prReviewKey`, first in `prScreenKey`; `keyboardBox` returns it, so a paste lands there): Enter sends it, Esc drops it.
  - Merged and closed PRs leave a and x out of the hints and refuse both keys. A review already being written stays on its original PR. Enter previews its text as a comment and y posts it. A pending approval confirmation first returns to the editor without posting. The browser focus includes both the changed state and the kind of confirmation.
  - An approval names the reviewed commit and asks first (`prReview.asking`, `reviewQuestion`). If the commit changes during an approval or change request, Enter keeps the note for the same key and returns to the PR. Reusing it on a different commit shows its origin and asks before posting.
- `prReviewBox` draws it in the right pane: what it is, the text wrapped to at most `menuBoxMaxLines` rows, `prActNote` and its keys.
- A comment on a diff line has its box under that line (`reviewOnLine`), scrolled so both show; any other has it at the pane's foot, its rows taken from `prBodyRows`.
- While the box is open the foot is a rule (plus an empty row outside standalone ^G): no other key works, so none is named.
- A failed or parked post keeps its text and original commit in `m.prUnsent`, grouped by PR, action and target. Use the same key to open it again. A failed conversion keeps its place behind earlier comments. On a finished PR, c also recovers a parked verdict as a comment for explicit confirmation.
- A line comment saved on an earlier commit requires confirmation naming the file, side, line and both revisions. A new change invalidates that confirmation. GitHub's current head must match before posting.
- A restart for an update waits for an open review editor. It carries saved drafts within the same limit as unsent messages. A restored draft never reopens a confirmation or starts a submission.
- `postReviewCmd` (stats `tui.pr_approve`/`pr_request_changes`/`pr_comment`/`pr_line_comment`) runs `postReview` (`github.PostReview`, stubbed in tests) off the UI goroutine
- `applyPRReview` shows the outcome in `prActNote` (red on failure), logs kind and PR to the activity log (never the text) and reads the page again (`pageCmd` forced) so the post shows

## Telling a PR's session: prtell.go

- In a focused diff, `prTellStart` captures the code target and the head that came with the files. `diffQuote` walks the patch once on opening, before wrapping or inserting threads. The excerpt stays fixed through refreshes and confirmation. The PR, commit and location come before the note, so a leading slash or bang cannot start a command. The fenced quote is capped at 4 KiB including its label, with up to 300 characters per line. The selected line gets space first. Only the editable text goes into the line’s draft. `tellDraft` identifies the exact draft to clear after successful delivery. The browser uses the same editor and target.

- `prtell.go` - i on the PR screen (`prTellStart`): the review box with `prReview.tell` set (kind `tellOwner`, never posted to GitHub), so drafts, the web page's focus and the update restart treat it as a review's. `prTellKey` and `prTellBox` are its keys and rows. `tellText` fills it in, on one line, since the box holds one.
- `tellTarget` is who gets it: `prOwnerSession`, running (`tellRunning`, `deliverTo`, as the message box sends), or closed with its folder still there (y/n, then `tellOpen` resumes it with the message as its brief), else the orchestrator, else a new session. Enter works the target out again and sends nothing when it isn't the one the box names. An owner the list doesn't hold yet is refused, never doubled.
- A PR no session has goes to the orchestrator (`m.orchID`, `prTell.orch`), running or reopened, with `tellHandOut` added to the message: hand it to a session that claims it. It never claims the PR itself.
- With no orchestrator listed, a new session (`tellName`, y/n) starts in `checkoutOf`'s folder, looked for off the UI goroutine (`tellDirCmd`), or in the home folder (`prTell.clone`), told to find or clone the repo.
- An opened owner or new session claims the PR (`tellClaim`, `github.ClaimAs`). `m.prTelling` allows one at a time and holds an update's restart. The text stays in `m.prUnsent` until it has gone; the activity log never has it. Stats `tui.pr_tell`.

The activity cursor uses the same movement keys as the diff cursor. Each rendered thread row points to its thread key. With the pane focused, `c` replies to the thread and `R` resolves or reopens it. The box keeps the GraphQL node ID across refreshes and resizes. GitHub's viewer permissions gate each operation. A successful state change puts the opposite operation on the undo stack. If a page read was already in flight, another read follows it.

For a main comment or review with text, `selectedActivity` supplies the author, body and activity entry ID. The reply box shows the quote and mention separately from the editable draft. Enter joins them for a normal issue comment. Failed posts retain just the editable part, keyed by entry ID.

Saving a review draft again keeps the commit it was first written against. Switching rows or seeing two different commits during a refresh cannot count as permission to reuse the draft. Confirming on the new commit makes that commit the reference for any retry.

## Posting a review

- `internal/github/review.go` - the PR screen's review posts as the user: `ReviewPost` (`ReviewApprove`, `ReviewChanges`, `ReviewComment`, `ReviewLine`) and its `Args`, one `gh api <path> -X POST` with the path at args[1] for `ghResource` and every value its own raw `-f` field (`line` a typed `-F`), so the text is never read as a file or by a shell: approve and request changes `pulls/N/reviews` with `event` and `commit_id`, a comment `issues/N/comments`, a line comment `pulls/N/comments` with `commit_id`, `path`, `line`, `side`
- an empty body (but an approval's), a line comment missing its file, line, side or commit, or an address that isn't a PR's is refused before gh runs.
- `PostReview` checks that GitHub still shows the reviewed commit on an open PR before sending a verdict. The write names that commit even if a push races the check. A successful post refreshes the verdict separately.
- `PostReview` runs it through `ghCall`, so the back-off holds it, and its error carries GitHub's refusal, cleaned and cut, never the body

## Marking and merging several PRs: prbatch.go

- `prbatch.go` - marking ready PRs and merging them after one question, in ^O's PRs tab, the PR screen and the needs-you screen (^Y).
- Marks are `m.prMarks` (by address; dropped by `closePopup`, unless ^Y is open under it, `closePRScreen`, `closeNeeds`, `y`, and `takeActInfo` once a PR has ended), set only by a key: ^O Space on an empty filter or ^X Space (`markPR`: `github.MergeReady`, ready whatever ccs depends says; a note says why not), ^X A (`markAllReady` over `markRows`, the rows shown whose Status is ready; none left to mark unmarks every PR, hidden ones too, and says so in a note)
- the PR screen Space on the list (`m` too, and in the pane, where Space scrolls) and ^X A (`M` still works, unlisted).
- `hiddenMarks` is the marks a filter hides. They are never merged: `startBatch` leaves them out and the question lists them so, or, with nothing else marked, only a note says so: clear the filter to merge or unmark them (never ^X A, which marks the ready ones shown). `y` leaves them marked
- `markCell` draws `*` in the column after the cursor's, `markedText` the count in the tab label and the screen's title, `markHints` the line over `prActHints` (which leaves M out while there are marks), naming the key that marks right now: `^X space` in ^O with a filter typed and in the PR screen's filter box, `m` in the PR screen's pane.
- ^X M with marks (`prPopKey`, `startBatch`; refused while a PR action runs) opens `m.prBatch`, a popup over either (last in `overPopups`; `batchKey` owns the keyboard, ahead of the palette), in four phases: planning (`prPlanMerges`, off the UI goroutine, stubbed in tests; Esc drops it, and a plan for a closed popup is ignored), asking (see 1), running (see 2) and done (the results until Enter/Esc, behind the same grace).
  - (1) `batchText` lists each PR's name, base and title, wrapped, never cut
    - y counts only `updateKeyGrace` after `shown` and once `batchLayout.atEnd`, else it scrolls on
    - n/Esc keeps the marks
  - (2) `github.StartMerges`, `batchWait` → `prBatchMsg` per change, each merged PR's status through `takeActInfo`
    - Esc is `Stop`
- `batchBlocker` holds updates while the popup is open (`updateBlocker`; an install asked for by hand restarts once it's closed), and `finishMerges` (cli.go, at every exit, from `activeMerges`) stops what hasn't started, waits for what gh is merging and prints each outcome.
- Another screen can offer it by giving `prRow` and `markRows` its rows and calling `markPR`, `markAllReady` and `startBatch`

## GitHub stacks

- For merge and admin merge, the action worker reads the PR through `StackGH` (rate-limited `ghCall`, API 2026-03-10). An ordinary PR keeps the CLI path.
- For a stack, `readStack` checks the bottom-to-top membership. An unreadable stack stops the action. Open PRs below come back in `PRActResult.Below` for a y/n question.
- On y, `ActWithStack` compares their ordered addresses and heads again before sending the selected SHA and method to merge-async. Only admin sends bypass_rules.
- A pending response or conflict with a UUID is polled within the merge check window. A final PR read can confirm landing. A request still pending is accepted but unseen (`LandingUnseen`), or `MergePending` in a batch, which holds back dependent PRs. Each lower PR gets its own owner notice once verified merged at the expected head.

## The batch merge itself

- `internal/github/mergebatch.go` - the merging behind it, with no drawing: `PlanMerges(urls)` asks GitHub about them all (`MergeLookup`, never the watcher; again while mergeability is `settling`, every `mergeCheckEvery` for at most `mergeCheckFor`) and gives a `MergePlan`: `PRs` in merge order (`MergeItem`: title, base, head, `After`) and `Left` with why (see 1).
  - (1) not ready, no merge commits in its repo by `mergeSettings` (settings that can't be read don't leave it out), or `waitsOn` something not in the plan, so also whatever waits on that
- `StartMerges(plan, max)` returns a `MergeRun` (`Progress`, `Changed`, `Done`, `Stop`): one PR at a time per repo, repos at once up to max, a PR after its `After` have merged and skipped if one didn't.
- `mergeOne` rechecks each just before (`recheck`: open, the head and base listed, ready, `stillWaits`), then reads the stack again. Planning adds open lower members as prerequisites and shows the stack base as the destination.
- After those members merge in this run, wait within `mergeCheckFor` for the original base to change to that destination and for those same lower heads to disappear from the open list. A different destination, a push or a new lower member stops the merge.
- A stack uses merge-async and an ordinary PR runs `ActMerge.ArgsWith(url, MethodMerge)` with `--match-head-commit` through `PRActGH`, never another method, --auto or --admin (once more when GitHub says the base branch was modified).
- `confirm` takes GitHub's word over gh's: merged only when the PR says MERGED, also after an error or timeout (asked for up to `mergeErrFor` when `unsure`; never answered, `Why` says it may have merged)
- one that joined its base's merge queue is `MergeInQueue` (a PR that must merge after it is skipped)
- then `tellOwners`, as for one merge.
- Each start and outcome goes to the activity log from the run itself

## Rules from elsewhere

- Scrollbars, popups drawn over a screen, and the mouse follow [tui-core.md](tui-core.md).
- The ^O screen's list tabs are in [lists.md](lists.md), and how a PR's status is decided in [github.md](github.md).

### Putting a PR aside

`aside.go` handles ^X P in ^Y and ^G. The target includes the mark identity
so a refresh between keys cannot turn a put-aside into a restore. Batch
merge marks are independent. ^Z uses the normal undo history. The TUI reads
the shared marks on startup and on the live tick, off the drawing path.
`needsRows`, `needsPRs` and the phone’s needs list omit marked PRs.
The all-PR list still groups them by their original status.

## Actions

`actionview.go` shares a read between the two PR screens' terminal and connected browser readers. The selected PR owns an `actionView`. Each `prPlace` tracks its cursor and scroll. Changing PR, job or tab invalidates pending results and timers. A running job schedules the next read after five seconds, or fifteen while idle or blurred. A failed live read backs off for at least fifteen seconds and honours GitHub’s reset time. A finished job stops polling. Browser snapshots include a window of rows with space above and below for native scrolling.

`internal/github/actions.go` reads workflow runs for the head SHA, their jobs, third-party check runs and commit statuses through the ordinary ETag path. The log store ignores suffix ranges. Read the first 64 KiB through the rate limiter without caching it on disk, then use Content-Range to request the rest or just the last 2 MiB by byte offset. Keep lines in a shared second with the current step until a runner boundary marks the next step. If the timestamps are unusable, retain one block. In either layout the last error marker takes precedence over the failed step’s end. The browser escapes it like the rest of the pane.
