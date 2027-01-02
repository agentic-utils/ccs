---
title: The web UI inside the TUI
read_before: changing Settings → Browser on this Mac, web.go, webansi.go, webmenu.go or webui/
---

# The web UI inside the TUI

## The web UI (Settings → Browser on this Mac)

- Divider drags post a width in cells to /pane. webResize saves the offset from the page default, keeping terminal dimensions unchanged.

- `web.go`, `webansi.go`, `webui/` (embedded index.html, app.js, app.css, and icon.svg, the tab's "ccs" icon at `/icon.svg` under the secret path) - the web UI (see 1): an HTTP server inside the TUI's process (`webStart`/`webStop`, `webSrv`; started by Main before NewProgram when on, `startWebWith`; `webSend` is `p.Send`; stopped at quit; an update's restart carries `uiState.WebAddr`/`WebToken` into `webResume` so an open page reconnects).
  - (1) Settings → Browser on this Mac → Enter, `webmenu.go`: `webMenuPopup`, `webMenuKey`, rows by state from `webMenuRows`: open (`webTurnOn(true)`, starting it first if off), on without opening (off only) and off (on only, `webTurnOff`: `webServer.bye` makes each open stream send `{"stopped":…}` once so the page stops reconnecting, then `webStopIfBye` closes it after `webByeWait` unless `webStart` turned it on again meanwhile)
    - `settings.Web`, `webOn`
    - Settings shows whether the page is on
- It draws nothing of its own: `webSnapshot` (answering `webSnapReq` at the very top of `Update`, nil while `viewGen` hasn't moved) hands over `topRows` (or `chordHint`), each list row's `sidebarRow` at the page's `listCols` (see 1), `previewHeader`, `webBottom` (see 2), the open popup's `draw`, and `shortcuts()`
  - (1) `lcols`
    - `webListCols` when it doesn't say: app.js's `fitList` sizes the list column to a whole number of cells using sidebarSized and the saved list_offset and sends that, and rows have no right padding, so every row and the selection bar end at the divider, `TestWebListRowsFillTheColumn`
  - (2) `chatView` without the bordered box: the page's textarea is the one message box, under the status line and any `!` output
    - `boxFocus` tells the page when ccs's box has the keys, so typed text lands in the textarea, which otherwise mirrors `boxText`
    - `boxReturn` advances when delivery fails and ccs puts text back in the selected box. The focused page accepts it only for an unchanged submission, even when the failure arrives before the HTTP reply.
- all at the page's own size, never the terminal's (see 1)
  - the popup (`#modal`) is centred on the window both ways in CSS (`TestWebPopupIsCentredOnThePage`)
  - the user message the part in view answers is pinned over the conversation's top row as `previewWindow` pins it (see 2)
  - the selection is pinned at the list's top or bottom edge while the wheel has scrolled its own row off, as `listView` pins it (see 3)
  - the conversation is `cachedPreviewNeed` at the page's width in the server's own `previewCache`, built only as far back as the page asks (`blines`), so the rest is never built or held (`webServer.above` adds the guess for it to `BodyFrom`)
  - it is sent as its last `webBodyLines` (2000) lines (see 4), more as the page scrolls near the top (see 5), and left out (`BodySame`) while the stream's page already has that build (`webBodySent`, `bodyGen`)
  - The body window carries message times from the last stamp at or before its start, and search markers carry their hit numbers. Native scrolling updates the summary and counter locally. On a needs-you session row the page sends list paging keys and scrolls the conversation itself for Space, b, ^D and ^U.
  - Fold rows carry their step ID. A click posts it to /fold with the selected session and a token for the message and tool counts and open folds. Search always unfolds.
  - why: a long session sent whole (229k lines, 80MB a snapshot) froze the page on every change and keys, Tab among them, seemed lost.
  - (1) `webSnapReq.topCols` across the page for `topRows`, `paneCols` set as `m.paneCols` on the call's copy for the summary line and bottom
    - app.js sends `cols`, `tcols` and `lcols` with `/events` and reconnects whenever they change, window resize or not: a `ResizeObserver` on the conversation and title rows, `remeasure`, `sizes()`
  - (2) `webPins`: each `promptStarts` line's `stickyRow`, none while searching
    - app.js's `pinRow` on scroll, `#pin`
  - (3) `.row.sel` sticky to both edges in app.css
    - app.js's `selPin` on the list's scroll marks `pintop`/`pinbot` for the dashed rule on the side facing the rows and draws it as `webRow.Pin`, the `pinnedItem` row ccs sends when it differs
    - `revealSel` scrolls to its own row when the selection changes (a key, Tab, a click) or the pinned row is clicked
    - `TestWebPinsTheSelectedRow`
  - (4) `window`: converted to HTML only as asked, `BodyFrom` the lines before, pins counted from the window with the last one before it at a negative `At`
  - (5) `blines`, doubled, up to `webMaxBodyLines`
    - back to 2000 at the newest message or a new selection
- The page scrolls the conversation itself, so it draws its own Jump to bottom bar (`#jump`, `jumpBar`) and handles Shift+↓/↑ (newest; oldest, fetching the whole conversation first) while no popup is open
- in the message box they select text.
- Tab and Shift+Tab are taken by a capture-phase keydown listener on the window (preventDefault, stopImmediatePropagation; an IME composing keeps them) and sent to ccs from any focus, the box's draft first (`TestWebForwardsTab`)
- nothing on the page scrolls sideways, and every list row kind (session, header, fold line) is one box (`nav#list > div`) so columns line up (`TestWebListRowsShareOneGrid`)
- `ansiHTML` (see 1) turns them into HTML, streamed as server-sent events (`stream`, every `webTick` when changed, `webMaxStreams`).
  - (1) webansi.go, the trust boundary: escapes all text, SGR to inline styles, OSC 8 to `<a>` for http(s) only, every other escape dropped
    - a background is a `bg` span and each box-drawing or block character in `boxSegments`/`blockFills` a `bx` span drawn as CSS backgrounds by `boxCSS`, both cell-high blocks under app.css's `--lh`, so rows and tree guides join as in a terminal
- Each image upload carries the SHA-256 fingerprint of the caption just accepted by `/draft` in `X-CCS-Draft`. CCS checks it before adding the marker at the end. The page waits for that marker before saving further edits and recognises it if a snapshot arrives before the upload reply.
- Input is key presses: `webKeyMsg` becomes the `tea.KeyMsg` at the top of `Update` (see 1), plus `webSelectMsg` (`selectSession`), `webFoldMsg` (`toggleFold`), `webSendMsg` (the text into `chatInput`, then the box's own Enter) and `webImageMsg` (`attachImage`; the page posts pasted and dropped images alike through `/image`), in `updateWeb`.
  - (1) `parseWebKey` from bubbletea's own names, `webRefusedKeys` ctrl+c only: ctrl+z is ^Z undo, since raw mode makes it a key and ccs never returns `tea.Suspend`
- Clicking the summary toggles ^X F. The page uses the same top line and expanded session usage as the terminal.
- links are `<a>`s and the wheel scrolls each pane natively.
- A double-click sends a separate Enter tagged with the row that was clicked. Only that row with the list active can accept it. A review, question or confirmation still accepts a deliberate keyboard Enter.
- The page's theme is the system's or the footer button's pick (`data-theme`, localStorage).
- `webPresses` checks the complete sequence in `actionKeys` before offering a button. A refused key disables the whole sequence. Overview actions stop at ^O so the user sees the PR first. `actionChoices` separates alternatives on a single help line. The textarea keeps its own cut buffer for this browser tab.
- Every request is under `/p/<token>/` (`strip`), Host-checked (`webLocalHost`), and every POST needs Origin, Sec-Fetch-Site, `X-CCS-CSRF` (`csrfFor`) and JSON (`postRefusal`, `webBody`), rate-limited (`webLimit`).
- Tests stub `webOpen`
- `webDefault` is a var for them
- When the page gives no dimensions for a PR or needs-you screen, updateWeb accepts only Esc, ^G and ^Y from the page. Ignore these too during a review so a stale page cannot discard the draft. Handle other exits directly so a pending chord or question cannot consume them.
- Browser PR shortcuts check the same action as the terminal, including which PRs are marked or hidden by the filter. Clearing the marks cannot turn a pending batch preview into an immediate single merge.
- The browser binds R to its own highlighted discussion after layout. A change of thread, resolution or available actions invalidates the shortcut. Moving the terminal cursor alone leaves it valid.
- The PR reader shares prPaneParts with the terminal. asPage swaps in the browser dimensions and scroll positions during dispatch. The page echoes webFocus from the rendered screen with each key, click and scroll. A change of selected PR, chord, review box or confirmation rejects queued keys for the old view.
- `promptPg` sends PgUp and PgDn to a held prompt that takes those keys, using the pane width and height the browser saw. A visible local command takes page keys through `runOutput`. While `exclusive` is set, the page hides its textarea and restores focus afterwards.
- Prompt mouse events use the same /key focus check as keyboard input, with a line and column relative to the bottom pane. `webHeldMouse` uses the terminal preview hit test. `reviewSuffix` binds a review to its browser scroll position and layout. `pageReview` temporarily uses that position and recomputes visibility at the page size, keeping the terminal's scroll and seen flag separate.
- Needs-you reuses the PR list and webSessionSnap for a session row. webFocus includes the row key and held prompt ID. Sends and images require the focused session pane and matching session.
- Held menu keys on both the list and Needs You are bound to the visible step, highlighted option, ticks, saved answers and active field. Changing a choice or leaving a note field invalidates queued keys. Typing within the same field can continue before the next redraw.
- On the ordinary list, capture `webListFocus` at keydown, before waiting for draft writes. Check the session, live PID, active chord, popup and prompt again for each key at dispatch. Plain search edits can follow a changing result while both views are searching. A double-click sends Enter only once the page shows that row selected.
- In the account picker, bind browser keys to the highlighted row, the current Claude login, the available account numbers, identities and active flags, and whether the list is ready. Usage can refresh without changing the destination.
- Each browser key waiting for a reply expires with its request. Check this before handling even a matching shortcut, draft or confirmation. Otherwise a timeout could leave a second submission waiting in the terminal.
- A quick second key carries its preceding Ctrl+X or Ctrl+T. webKeyMatches ignores only that active prefix when comparing the rendered input with the current one. Never replay a queued key against a new question.
- TestWebParity checks the terminal screen dispatch, popup inventory and chord hints. Add a browser check for each new surface. Give terminal-only exceptions a reason there and document them in docs/browser.md.
- Enter on an empty browser box saves any deletion first. Only `/send` can send a draft. A browser Enter reaching a non-empty message box through `/key` stops there. Held Enter cannot repeat the submission while a response is lost.
- webTyping lets the same page continue typing into the review or filter it just opened. Enter with an approval note can open its confirmation. Sending a comment or answering a question still requires the new focus. A rejected batch reports an error above the footer.

- Search uses the shared hit index at the browser’s own width. The page moves the marker even on `bodySame` and asks for more lines when the chosen hit is above the window. Ticks leave manual scrolling alone.

## Message box
- The page queues draft writes and sends in order. Each write and send carries the text it replaces. The model compares it with the selected box and acknowledges the stored text before the next write. A conflicting edit from the terminal or another page rejects the write or send before Enter. A refusal returns 422 and leaves the page open. When Enter was refused after installing the submitted draft, the reply includes the stored text as the base for the next edit or retry. A stale base or focus refusal never supplies replacement text. Only a changed build returns 409 to trigger a reload.
- A click, fold or key waits for the edit whose save blur may already have started. The per-draft promise retains a rejection and keeps the textarea safe from incoming snapshots. A new edit or send can retry on the separate request queue.
- In a review or filter, edits from one page can continue across frames. Horizontal cursor movement, Home, End, Backspace and Delete require a frame showing the editor. A refused batch stops the following queued keys and leaves the reason visible.
- Opening the task tabs takes focus from chat right away. A popup hides the textarea and receives keys even if a previous draft save failed. Focus returns only in the same session.
- Before a build change reloads the page, `keepEditsForReload` checks for unsaved drafts, sends and uploads. The old tab offers read-only copies of outstanding text until you reload. It never stores the copies on disk or resubmits them.
- When another client changes the selection, the page keeps outstanding edits in memory by session, including a deletion. Only the matching reply can release an edit. A delayed refusal names its session. The first Enter after a switch in the focused editor asks the user to check the destination. Refocusing the box acknowledges the switch. A lost send reply keeps the draft and advises checking the session before retrying.
- An untouched empty textarea can receive a draft from another tab while focused. After a local edit, even deleting everything, focus protects the edit.
- A delayed send or image upload cannot reselect its original session. A rejected upload is removed.
- Count queued and active uploads per session from the paste or drop. Enter waits for another keypress so it cannot submit partial text. The image reply carries only the new marker because the draft may have changed and a command starts with the internal error prefix.

## Documents

The Documents tab opens a separate listener in `document_page.go` on
127.0.0.1 at a random port. It starts on first use and closes on TUI exit.
It uses `webServer.strip` with its own token and the same `webLocalHost`
check. Its only handler accepts GET for a declared ID and its `?stamp`.
It has no interactive UI, session or file tree routes. Keep tokens out of
logs and the interactive page's snapshots.

The visible page polls once a second. The stamp covers title and contents
so even a save with the same size and timestamp reloads the page. A missing
file clears the page. A returning file triggers a reload. Goldmark's
`documentRenderer` escapes both raw HTML node types and overrides images,
links and autolinks. The page allows only its own nonced script and style
and same-origin fetches. Keep the CSP and no-referrer policy when changing
the template.

An update passes `DocumentAddr` and `DocumentToken` through `uiState` so
the next process can rebind the same loopback address. After about five
seconds of failed polls the page warns that updates have stopped and keeps
the last rendering visible. Successful polls clear the warning. Table
alignment uses HTML align attributes because the CSP blocks inline styles.

In Needs you and All PRs the selected PR's snapshot carries the label
for putting it aside or bringing it back. Its button sends the same
Ctrl+X P sequence as the keyboard, including the focus from the frame
the user saw. A change to the shared marks file advances the view
generation so an open page updates without a reload.

### Popup mouse input and short notes

The top entry in `popupStack` decides whether the browser forwards mouse input.
For mouse-enabled popups, `webModal` binds the rendered rows,
dimensions and hidden targets (including document IDs) to a token. The page
captures it on pointer down and uses the event stream's dimensions. After
rechecking the token, `popupEvent` translates cells to terminal coordinates
and uses the normal mouse handler. Full-screen tabs start at row zero.
Only the visible popup contributes to the token, so a transcript update
underneath leaves it valid. The shared `wheelRows` helper groups popup motion into three-line
steps and sends at most eight steps per request, at least 50 ms apart, with
only one wheel request outstanding. A changed token invalidates pending motion.

Each focused visible page renews a three-second lease for the brief note clock.
Blur drops its lease. This leaves terminal focus, idle and notification rules alone.
