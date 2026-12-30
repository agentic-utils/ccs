---
title: Held prompts and their menus
read_before: changing how a permission prompt or question is held, drawn or answered
---

# Held prompts and their menus

## The holder: hold.go

- `internal/mcp/hold.go` - the hold: `Holder` (`NewHolder`, `HoldConfig`: Who, Wait, MayHold, Yields, OnYield; Wait nil or 0 is no limit, the default) owns serve-hook.sock and serve-control.sock while it holds the flock on `serve-hook.lock` (`tryLock`; a crashed owner's lock goes with its process, and its sockets are removed on the next bind).
- `Listen(takeOver)`: ccs serve passes true and asks a TUI owner to `yield` over the control socket (a serve owner refuses: "another ccs serve")
- a TUI passes false and is otherwise a client.
- `holdPrompt` (the nonce acknowledgement, MayHold false lets it go at once, `ReleaseAll`'s channel, the wait when one is set), `serveControl` (list, answer, yield), `control` and `List`/`Answer` for an owner's own use.
- `ccs serve` holds through one (`s.hold`, `s.prompts` its book; `listenHooks`/`listenControl` are `ownHold`)

## held.go, menu.go, permmenu.go

- `held.go` - prompts held by `ccs hook permission`: by ccs serve, or by this ccs itself (see 1).
  - (1) `tuiHold`, an `mcp.Holder` from `newTUIHolder`, taken by `claimHold` at heldCmd's pace when the hold's flock is free
    - it holds every prompt whatever the focus (`tuiHoldConfig`: no MayHold, no key release, since questions arrive while you're elsewhere and a prompt let go can't be answered from ccs), until answered (see a), no time limit, quit (`releaseHold`) or a yield to ccs serve
      - (a) in ccs, or in its own tab: Claude Code shows the menu there too and doesn't stop the hook
        - so `Holder.Reconcile`, from the live tick here and `reconcileLoop` in ccs serve every `reconcilePeriod`, drops a prompt whose session isn't waiting on it any more
        - `settled` decides: prompts come one at a time per session (measured), so `heldPrompt.waitAt` binds to the first wait stamped no earlier than its arrival less `waitSlack` and newer than any wait an earlier copy of the same session bound to (`Holder.bound`, `bindWait`; an older wait on show binds nothing)
        - then the status leaving waiting (see 1) or a newer wait drops it
        - (1) stamped no earlier than that wait: an older stamp is a scan read before the wait began, which keeps it
        - `tabGrace` before it's first seen
        - a session missing from a scan is unknown and kept, dropped only when its last-seen claude pid has exited or now runs another process (a different start time, `heldPrompt.start`, `sameProcess`, `procStart`) (`heldPrompt.pid`, `pidAlive`)
        - a drop closes `heldPrompt.drop` once (`letGoNow`), so a release or timeout waiting on it wakes
        - `answerPrompt` checks for a tab answer and an ended or replaced session before taking the prompt and again before sending a decision. The terminal and phone use the same checks.
        - there is no T: the old "mac" choice is still accepted from older clients as a no-op release
    - tests stub `claimHold`
- Listed through `heldPrompts` (see 1): a waiting question with no held copy is drawn read-only with a status line saying why (`notHeldWhy`: Codex or agy, the permission hook not installed (`permHookOff`, from `permissionHook` in hooks.go), waiting past the timeout the settings give the hook (see 2), nothing holding questions, else `hookCallWhy` from the hook's own record of its last call for the session (see 3)
  - (1) the own holder directly, else `mcp.HeldPrompts` over the control socket, at most every `heldEvery` while one exists, `heldQuick` while a wait's held copy is due
    - `heldPrompt` by session
  - (2) `permHookLimit`, `mcp.HookState.Timeout`, else `mcp.HookTimeout`
    - an older ccs's 31 minutes says to run ccs hook install
  - (3) `mcp.HookCall` in `internal/mcp/hookcalls.go`: `permissionHook` writes `hook-calls/<session>.json` beside the settings at each step, `noteHookCall`, with the tool, the wait it found and an outcome (`CallStarted`, `CallNoHolder`, `CallUntrusted`, `CallNoAck`, `CallHeld`, `CallLetGo`, `CallDecided`, `CallOver`, `CallTimedOut`; `hookOnce` returns why it wasn't held), pruned after `hookCallKeep`
    - `heldCmd` reads them for waiting sessions off the UI goroutine through `lastHookCall` into `m.hookCalls`
    - no call matching the wait (`HookCall.ForWait`) past `hookCallGrace` says Claude Code didn't run ccs's hook for this prompt, as for Bash prompts auto mode sends to the user
- marked "also in its tab" in the bottom pane (`chatAsk`, `heldPaneLines`), where `heldKey` answers by id through `mcp.AnswerHeld` (see 1), never typing.
  - (1) a question's menu, `menu.go`: `heldMenu` per prompt id in `m.menus`, one question at a time, ↑/↓ j/k over the options and "Other…", a digit highlights (pick-any: ticks; Other…'s number highlights it) and Enter always sends, Space ticks pick-any, Enter confirms it (an empty set refused), "Other…" is a text field on its own row, as Claude Code's "Type something." is (see a), n a note box (see b), ← back keeping answers, one question sent at once with an `enter sends →` footer, several ending on a review (see c) that wraps each answer and note in full (`wrapIndent`)
    - (a) `boxOther`: `syncOther` gives it the keys whenever ❯ is on its row and takes them back when ❯ moves off, its text kept in `drafts`
      - every key typed there is the answer's, n, j/k, ←/→, digits and Space included, and only ↑/↓ move off it
      - `editKey` edits it, `otherLines` draws it on the row soft-wrapped through `fieldRows`, as `menuBoxLines` draws the note box, at most `menuBoxMaxLines` (4) lines following the cursor
      - Enter sends its text flagged as other, an empty one says to type something (and that a note isn't its answer)
      - in a pick-any question typed text ticks it beside the other ticks and is sent joined to them as Claude Code sends it, `Red, violet`, flagged as other
      - `menuFresh` drops its letters too
      - Esc leaves for the list keeping the draft
    - (b) `boxNote`, drawn right under the highlighted option, after its description and indented as it is (`noteBoxLines` through `fieldRows`, `optionRows` giving its last row to `cursorWindow` via `boxEnd` so the option and the whole box stay on screen; the footer keeps only its hint row)
      - on a single-select option it also chooses that option, so Enter after the note sends it with the note
      - prefilled, empty removes it
      - sent as `notes`, the hook's annotations
    - (c) "Review · N answers": questions numbered and dim, answers bold after →, "(Other)" for your own text, notes dim under them, `paneRule` above and below
    - `menuFresh` (500ms from `showMenu`, after every update for the prompt on screen, `heldShown`, which is nothing while help or a popup covers it, so it re-arms when shown again; the pane still draws it under help or a popup, inactive, through `heldOnPane`, never the transcript's view) ignores Enter (an open box's included), digits and Space on a question that has just appeared
    - a permission prompt's menu, `permmenu.go`: `permRows` (see a), ↑/↓ j/k, Enter or a row's digit sends at once, A yes, D no, No opens a `boxNote` whose text goes as `notes[0]`, which `promptDecision` makes the deny's message (`denyMessage`), all behind `menuFresh`
      - (a) the `HeldPrompt.Options` the holder lists, from `mcp.permOptions`: Yes, a "don't ask again" `always:<n>` per `permission_suggestions` entry `suggestionLabel` offers (allow rules, a switch to acceptEdits/default/plan/auto, more folders, to a known destination; never bypassPermissions or dontAsk), No
        - Yes and No from an older holder
    - the hook echoes the chosen suggestion from its own input as `updatedPermissions` (`hookReply.Permission`, `suggestionFor`)
    - no T: the menu is in its tab too
- The bottom pane takes the keys once focused (see 1).
  - (1) `heldFocus`: Enter, → or a click on it (`focusHeldPane`), or Tab, Shift+Tab or `autoSelect` landing there (`landOn`); `selectionMoved` clears it, so going through the list never goes in
    - `syncLanded`: a held copy that arrives after landing there takes the keys then, behind `heldGuard`
    - `heldPaneKey`: a question's menu takes the arrows, Enter and Esc (Esc leaves for the list at any step, progress kept)
    - a permission prompt's menu takes the arrows, Enter and Esc the same way
    - ^P/^N always move the list, and PgUp/PgDn do unless they scroll the review or a preview taller than its box
    - any other key does nothing, unless it has a job of its own (`elsewhere`, see [keys.md](keys.md))
- `autoSelect` (see 1) selects the session and focuses a held prompt behind `heldGuard`/`heldGuardGap`, which drop keys still being typed (`heldAutoAt`, the key before from `prevKey`).
  - (1) only with ^T A on and its target ccs or both, `focusInCCS`: off, nothing is ever selected for you
    - held prompts oldest first by `HeldPrompt.At`
    - never moving off a selection that needs you (`selectionNeedsYou`: a question held for it, a menu or prompt in its tab, or unsent text in its box, so a question being read is never taken away; Tab moves on by hand)
    - then waits in their tabs
    - after `autoFocusIdle` without a key, a click or the wheel in ccs, or an earlier auto-select (`lastActive`: `lastKeyAt`, `lastMouse`, `autoSelectAt`, so a click that moves the selection off one can't bring up the next in the same breath), no popup or prompt, empty search, no draft
    - never off a session you selected yourself within `userSelectHold` (60s) of that pick (see a)
      - (a) `userPick`/`userPickAt`, set by `noteUserPick` in `Update` when a key or the mouse moved the selection, or Enter, and by `markUserPick` on a click on the selected row
        - auto-select's own move and a refresh never set it
        - `pickHeld`
        - logged once per wait as "auto-select held: you picked <session> Ns ago", `pickNoted`, the wait left unhandled so it moves there once the hold ends
    - a held prompt first, then a waiting session
    - once per wait in `selectHandled`
    - logged as auto-select
- A question answered from ccs leaves that session's message box with the keys once it has gone from the pane (`chatAfter`/`chatAfterID`, `keepChatAfterAnswer`), unless the same session's next question is drawn first, whose menu takes them
- moving the selection drops it.
- Claim a prompt by ID before dispatching its answer (`heldMenu.sent`). Further keys cannot race a different answer to the same prompt. Esc still leaves the pane. A definite refusal allows another try. An unknown outcome still directs the user to check the tab.
- Outcomes in `heldNote`, errors (ErrOutcomeUnknown as unknown, never failed) in `heldErr`. While one is on its way, `heldNote` says it is being sent (`answerHeldCmd`).
- The pane is drawn inside the message box's frame (see 1), in Claude Code's menu style: `paneHeader` (see 2), `descLines` (descriptions dim, wrapped, indented, two lines then …; see 4), the highlighted option's preview (see 3) beside the options from `menuPreviewSide` (90) inner columns (`previewColumns`, `besideColumn`) and under them on a narrower pane (one dim line saying where it is when even a 3-row box won't fit), `cursorWindow` finding ❯ only at a row's start since a preview can hold one
  - (1) `heldBox`: the same rounded border, purple while it has the keys
    - `heldLimit` caps it at two thirds of the pane so the transcript keeps a third, `heldRoom` inside the borders, `heldInner` its text width
    - `heldParts` is the split both drawing and `noteReview` use, a short screen dropping the footer's rule and `enter sends` before the hint row
  - (2) the question's header and "i of n" left, a dim "also in its tab · ^X O go there" right, `openTabKey` dropped first when narrow
    - ^X O (`tui.open_tab`, `resumeCmd`) goes to the selected session's tab from anywhere, the held menu included, since it has Enter
  - (3) `HeldQuestion.Previews`, from the hook input's `options[].preview`, cleaned in `heldList`
    - `previewBox`: a grey box, its text verbatim with its line breaks, long lines wrapped, tabs as four spaces, "no preview" for an option without one, at most as tall as leaves `previewReserve` rows for the footer (`previewFit`)
    - a taller preview scrolls inside it (see a): PgUp/PgDn page it less a line while it has more than its box shows (`previewPage`, `previewScrolls`, the hint row then saying `pgup/dn preview`), the wheel over the box scrolls it three lines (`overPreviewBox`, found as drawn), and its right edge is a scrollbar (`scrollThumb`, `barCell`)
      - (a) `previewView`, `scrollPreview`, `mn.prevTop` for the option in `prevAt`, which `notePreview` resets to the top whenever the highlighted option or question changes
  - (4) the question, descriptions, notes and the review wrap at `proseWidth` (100) in a wider box, which stays as wide as the pane
    - `descLines` then allows more lines in proportion, so a description shows as many words as the full width would
    - the highlighted option wraps to show its full label. Other labels stay on one line
- `read_session` shows each option's preview (`AskOption.Preview`, `AskQuestion.Text`) and ccs serve's page under its option, and one hint row (`paneHintsFit`: only the keys that work at that step, ↑↓ dropped first when narrow)
- `heldSplit` keeps the footer (what Enter sends, a permission prompt's open No box, the hint row, the outcome note) on screen while the body scrolls (`cursorWindow` follows ❯, the header line and the question (`questionRows`) staying above, as much of it as leaves the options `cursorRoom` rows; `reviewWindow` the review).
- A box with more than it shows has a scrollbar on its right border (`heldInside` gives the rows and their `paneBar`, `borderBar` draws it) and a reverse-video `↓ more · N lines` (`moreBar`). The wheel over it scrolls three lines (`overHeldPane`, `scrollHeld`: `revTop` at the review, else `readAt`), focused or not, and never gives it the keys; an open field keeps its view. The next key goes back to the choices without acting, a note saying so for Enter, unless the question's highlighted option is all on screen (`choiceInView`; never for a permission prompt): then it acts at once.
- PgUp and PgDn page a long prompt and its choices when no editor, scrolling preview or review has those keys. The header stays visible. Esc or an answer key returns to the choices without sending. Permission rules wrap through their destination.
- An answer's outcome note (`heldNoteFor`) shows only while its session is selected.
- What a key on the menu got wrong (`setMenuNote`, "Other… is empty") goes with the next key, and shows only on the prompt, question and row it was said of (`heldNoteAt`, `menuPlace`).
- The needs-you screen's hint row names Enter as the pane does (`needsSessionHints`).

- In a permission note, a question note or an Other field, Ctrl+V reads text. Enter waits for the paste to finish and needs a fresh key afterwards. Editing or leaving that field cancels the paste, even when you return to the same question.
