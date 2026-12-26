---
title: The real session pane
read_before: changing Settings → Live session beside list, realpane.go or borrow.go
---

# The real session pane

## The real pane (Settings → Live session beside list)

- `realpane.go` / `internal/sessions/borrow.go` - Settings → Live session beside list (see 1): in tmux (`sessions.NewBorrower`, nil without `$TMUX_PANE`; `newBorrower` stubbed to nil in `TestMain`), the selected live Claude Code session's own pane is swapped into ccs's window beside the list (see 2), after `previewDebounce`, one `Show` at a time (`syncBorrow`, `borrowBusy`), and again each live tick.
  - (1) `realPane`, `settings.RealPane` as `real_pane`, off unless chosen
    - docs/design/real-session-pane.md
  - (2) `Borrower.Show(pid, bandRows, headerRows)`, laid out as ccs's own screen: a band pane across the top over ccs's pane (the list) beside a right-hand column of a header pane over a slot, all cut from ccs's own `#{pane_width}`, never the window's (`makeColumn`: band, slot, header, all made again if any has gone)
    - band, header and slot run `ccs pane-keeper`
    - `swap-pane -d` with the keeper, which takes the session's place in its own window, the `@ccs-borrowed` pane option naming it, set in the same tmux call as the swap
- A session it can't show says why, and what would show it, under its summary line (`noPaneWhy`, in `previewHeader`). While one is shown the title row's first hint is Enter's.
- ccs's pane then draws only the list (`listOnly`: `listLayout` from row 0, no title, search or rule rows, `sidebarWidth` the whole pane, no preview, `chatRows` 0, no held keys; a pending chord's hint is drawn whole in the band, never over the list)
- `drawBorrowHeader` writes, each only when changed, the band (see 1) and `previewHeader` without its trailing blank line at the header pane's width (`paneCols`) straight to their ttys (`Borrower.Draw(sessions.Band|sessions.Header, lines)`), resizing each to fit (`Borrower.SetRows`)
  - (1) `borrowBandLines`: `topRows`, the title and search rows and any note or prompt, at the band's width
    - while chording the whole `chordHint` wrapped to that width, the band growing for it
- tmux's borders are the rules.
- Enter on it (`paneShown`) selects its pane, so keys go to Claude Code
- a click on the list, band or header, or tmux's own keys, come back.
- The band and header keepers (`--header`; the header's also `--summary`) read their tty raw with SGR mouse reports on (`keeperInput`) and hand whatever arrives to ccs's pane (`keeperAct`: `select-pane`, keys by `send-keys -H`, a left click on the summary row as ^X F; `splitMouse`, `sgrMouse`).
- Beside a borrowed pane the list draws no divider, only a scrollbar's thumb. `listColsFor` reserves a column each for the thumb and terminal margin to keep counts aligned with the default sidebar.
- Not borrowed (`borrowTarget`), the pane going back first: a typed search, ^T J running (`orderTabsCmd` releases first), Codex, agy, subagent rows, sessions in an app or in the background, and panes not on ccs's tmux server or already in its window.
- Putting it back: the next `Show`, `releaseBorrow` at exit, and the keeper (`RunPaneKeeper`, `keeperStep`), which swaps it home and exits once ccs's pane or pid has gone, and exits when the borrowed pane ended
- `forgetGone` breaks a borrowed pane out to a window of its own when its keeper was killed.
- Killing ccs's whole tmux window while it holds a session kills that session: nothing can prevent it.
- Tests stub `TmuxRun` and `proc.TTYOf` (`fakeTmux` in borrow_test.go) and use a fake `paneBorrower`
