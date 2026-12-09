# The real session beside the list

Status: A is built behind ^T P (off by default); see "What was built" at the end.

## The ask

Bharat (8 Dec): "this is probably not an option in iterm but in tmux, would it be possible to see the real claude session inside a frame rather than our bastardisation of the claude interface?"

So: instead of ccs's own redrawn preview, message box and held-question menu, show the selected session's real Claude Code terminal, live and interactive, inside ccs's window, at least under tmux. The current view has to stay available.

## What ccs has today

- The sidebar layout (`sidebarView`) draws the list on the left (`sidebarWidth`, a quarter of the width, 30 to 48 columns) and, at `paneWidth`, the preview (`renderPreview`) with the message box or held menu pinned under it (`chatView`, `heldBox`). Everything on the right is ccs's own drawing of the transcript.
- ccs already finds a session's tmux pane by its claude process's tty (`TmuxPaneForTTY` over `list-panes -a -F '#{pane_tty} …'`), switches to it (`FocusTTY`, `focusTmuxTarget`), opens windows (`new-window -d`), kills panes (`CloseTab`) and reorders windows (`OrderTabs`, `swap-window`). All through `proc.RunBounded` with a deadline, one tmux call each.
- Nothing in ccs moves a pane between windows yet.

## What tmux can do (measured)

Tried on tmux 3.7b, on a throwaway server with its own socket (`tmux -L <made-up name> -f /dev/null`), never the user's:

- `swap-pane -d -s <session pane> -t <slot pane>` works across tmux sessions in one server and takes about 5ms. Each pane takes the other's place and size; the windows keep their names and indexes, and the pane keeps its id, process, tty and scrollback. Swapping back restores both exactly.
- `join-pane` of a window's only pane destroys that window, and `break-pane` back makes a new one, so the window's place and options are lost. swap-pane doesn't have that problem, so the designs below use swap-pane with a placeholder pane.
- If the pane ccs runs in dies while it holds a borrowed session, the session stays in ccs's window and the placeholder stays in the session's home window. A placeholder that polls for ccs's pane and swaps the session back by itself when it has gone worked (about 200ms after the kill).
- Gotcha: `tmux display -p -t %N` run from inside a pane, for a pane id that no longer exists, does not fail: it quietly resolves to the current pane, so a liveness check written that way never fires. `list-panes -a -F '#{pane_id}'` and an exact match works.
- `kill-window` (or `kill-session`) on ccs's window while it holds a borrowed session kills the borrowed Claude process too. tmux has no hook that runs before a kill, so nothing can put it back first.
- `capture-pane -e -p -t <pane>` returns the visible screen with its colours as SGR escapes, about 6ms a call (50 calls in 0.29s).

## The options

### A. Borrow the real pane (swap-pane)

ccs runs in a tmux pane. With the toggle on, ccs splits its own window: its own pane narrows to the list, and a placeholder pane takes the right-hand side (the slot). When a live session whose pane is on the same tmux server is selected, ccs swaps that pane into the slot; when the selection moves, it swaps it back home and swaps the next one in, in one tmux call (`swap-pane -d -s X -t P ; swap-pane -d -s Y -t P`, P being the placeholder, which always ends up in the home of whatever is borrowed). The right side is then Claude Code itself, fully interactive.

- **Focus.** ccs keeps the keyboard while you move through the list. Enter on a borrowed session runs `select-pane -t <slot>`, so your keys go to Claude Code. To come back you use tmux's own keys (prefix ; for the last pane, prefix and an arrow, or a click with `mouse on`). ccs must not add key bindings or global hooks, which would change the user's tmux setup; a pane-scoped hook (`set-hook -p`) on ccs's own pane is the most it should set, and only if it needs to notice focus.
- **Sessions it can't borrow** (an iTerm tab, another tmux server, a Codex in an app, an exited session, a subagent row): ccs shows its own view as now. It zooms its own pane (`resize-pane -Z`) so the preview has the whole width, which doesn't resize the hidden slot. While a search is typed it does the same, since search hits, `hit i/N` and the jumps exist only in ccs's preview.
- **Putting panes back.** Three layers, since a lost pane is the worst failure:
  1. ccs swaps the borrowed pane home before anything that needs it home: the selection moving, the toggle going off, quit, an update restart, ^X K, ^X R and ^T J (`OrderTabs`, which would otherwise read ccs's window as holding that session).
  2. The placeholder is a small `ccs` subcommand (say `ccs pane-keeper --owner %N`), not a shell. It watches ccs's pane by id about once a second and, when it has gone (quit, crash, SIGKILL, `kill-pane`), swaps the borrowed pane home and exits. Tested above.
  3. A record beside the settings (borrowed pane, its home window, the placeholder) lets the next ccs repair anything the first two missed, such as a keeper killed by hand.
- **What can still be lost.** Killing ccs's whole window or tmux session while it holds a session kills that Claude process (tested). Its transcript survives and it can be resumed (Enter, ^X R), but whatever it was running in the foreground is gone. ccs can name its window while borrowing (`ccs ⇄ <name>`) so that is visible, and can't do more.
- **Resizing.** The borrowed pane takes the slot's size, so Claude Code gets a SIGWINCH and redraws at the slot's width, and again when it goes home. Claude Code redraws cleanly on resize, but its scrollback in the pane keeps lines drawn at the old width. Each selection move costs two redraws.
- **What the right side loses.** For a borrowed session, ccs's preview header (PRs, tasks, subagents, artifacts, model and context), peer labels (`To`/`From`, `✓ arrived`), `!` commands from the message box, ^S to send a run's output and the held menu are not on screen. Claude Code shows its own menu and prompt, and a prompt ccs holds is also answered there (`Holder.Reconcile` already drops a held prompt answered in its tab). The list keeps everything of its own: marks, PR column, closed folds, pins, Tab to the next session that needs you. ^O could still list the selected session's links. A one-line summary over the slot could carry the header's facts, at the cost of one row.
- **Performance.** One tmux call per selection move, nothing per frame. The keeper's one `list-panes` a second is the only polling.
- **Cost.** Medium: a new `internal/sessions/borrow.go` (swap, return, record, keeper), a toggle and the fall-back rules in `tui`, care in every tmux path ccs already has. Roughly 600 to 900 lines with tests, the tests stubbing `TmuxRun` as `taborder.go`'s do.
- **Limits.** tmux only, and only for sessions on ccs's own tmux server. The selection moving fast swaps panes (and redraws Claude Code) on every step; a short settle delay like `previewDebounce` (150ms) avoids that.

### B. A read-only mirror (capture-pane)

ccs keeps its layout and keys, and draws `tmux capture-pane -e -p` of the selected session's pane where the preview is, refreshed a few times a second while it's selected (or on `%output` from a control-mode client, below). Keys still go through ccs: the message box and held menu as now.

- **Cost.** Small: a few hundred lines. Nothing moves, so there is no risk to any pane.
- **What breaks.** The capture is at the pane's own width, usually wider than the preview, so lines are cut at the right; Claude Code's layout can't be reflowed from the outside. Scrolling is only what tmux keeps as history (`-S -N`), not the whole conversation. Search hits, peer labels and the header's facts are not in it.
- **Performance.** About 6ms a capture; at 4 a second for the selected session that's negligible.
- **iTerm too.** iTerm's API has the same: `GetBufferRequest` with `include_styles` returns the screen with colours, and `NOTIFY_ON_SCREEN_UPDATE` says when it changed. ccs already talks to iTerm's API (`itermapi.go`). This is the only option that reaches iTerm sessions.
- **But** it isn't what was asked for: it's the real screen, not the real session. You can look but not type into it.

### C. An embedded terminal emulator

ccs attaches to the pane through a tmux control-mode client (`tmux -C`, which streams `%output %N …` for each pane and takes input as `send-keys -H`), feeds the bytes to a Go terminal emulator (a vt100/xterm library) and draws its grid in the preview area, forwarding keys while the session has the focus.

- **Most control.** ccs could draw its own header, peer labels or held menu around or over a live terminal, and nothing moves between windows.
- **Most work and the most ways to go wrong.** Weeks, not days. The emulator must keep up with what Claude Code uses (synchronised output, 24-bit colour, bracketed paste, its keyboard handling, wide characters, the alternate screen), and any gap shows as a garbled screen. Keys need mapping from bubbletea's key events back to bytes. The pane's size is set by tmux's window, so the control client either accepts the pane's width (the same cut lines as B) or resizes the window, which every other client attached to it then sees.
- **Risk to panes.** None of the loss risks of A: the pane never moves. The risk is a screen that looks wrong.

### D. A popup over ccs (display-popup)

Not in the brief, but cheap: `tmux display-popup -E -w 90% -h 90% "…attach to a grouped session on that window…"` shows the real session, interactive, floating over ccs, and closing the popup puts nothing back because nothing moved. It needs a grouped session per peek (so the session's own current window doesn't change), which must be cleaned up after a crash, and the window resizes to the popup while it's open. It's a peek rather than a view beside the list, and I haven't tried it, since it needs an attached client and the throwaway server had none.

## iTerm and sessions outside tmux

- iTerm's API can't move a session between tabs or into another tab's split: `ReorderTabsRequest` moves whole tabs only, `SplitPaneRequest` always starts a new session from a profile, and `SetTabLayoutRequest` only resizes a tree that must already match. So A can't be done in iTerm. B can (`GetBufferRequest`, `NOTIFY_ON_SCREEN_UPDATE`), and so could C with `SendTextRequest` for keys, at the same cost as in tmux.
- iTerm's tmux integration (`tmux -CC`) shows tmux windows as iTerm tabs, so A should work there and iTerm would draw the borrowed pane as a split. Untested.
- A session in a plain terminal, an app (T3 Code, the desktop app), a background agent or no terminal at all has no pane to borrow or read: it keeps ccs's view whatever is chosen.

## Comparison

| | A. Borrow pane | B. Mirror | C. Emulator | D. Popup |
| --- | --- | --- | --- | --- |
| Real, interactive Claude Code | yes | no, read-only | yes | yes, as a popup |
| Beside the list | yes | yes | yes | no, over it |
| Build cost | medium | small | large | small |
| Can lose a session | only if ccs's window is killed while borrowing | no | no | no |
| Can garble the screen | resize redraws | cut lines | emulator gaps | resize redraws |
| iTerm sessions | no | yes | yes, more work | no |
| ccs features on the right | lost for that session | lost | can be kept | hidden while open |

## Recommendation

Build A behind a toggle (^T P, "pane"; off by default, saved in the settings like the other view toggles), tmux only:

- It's the only option that gives what was asked, the real session, interactive, beside the list, at a cost measured in days.
- Its one hard risk, killing ccs's window while it holds a session, is narrow, named in the window's title, and leaves the transcript to resume. Every other way out (quit, crash, update, SIGKILL) has been shown to put the pane back.
- Everything ccs draws for a session stays a keystroke away: sessions it can't borrow, and any typed search, fall back to the current view automatically, and ^T P turns the whole thing off.

B is worth doing later for iTerm sessions, if Bharat wants to see them as they look too. C only if A's moving of panes turns out to be a problem in practice.

## What was built

Bharat chose A, opt-in, and asked to keep the preview header (the summary line and the PRs under it) above the real session.

- tmux panes are rectangles, so ccs's own pane can't reach over the session. Bharat's layout: one horizontal split, one vertical, then one horizontal again inside the right-hand side, so the borrowed screen reads as ccs's own. A band pane across the top holds ccs's title and search rows (`topRows`, drawn at the band's width; a pending chord's hint is wrapped to the band's width and drawn there whole, the band growing by the rows it needs until the chord ends, since ccs's own pane is only the narrow list). Under it, ccs's own pane draws the list alone (`listOnly`, `listLayout` from row 0), beside a right-hand column of a header pane, a few rows tall, over the slot. The band and the header pane run `ccs pane-keeper --header`. ccs writes each pane's rows straight to its tty (`Borrower.Draw(part, lines)`) and resizes it to fit (`Borrower.SetRows`; ^X F still shows or hides the details, and a note or prompt adds a band row). tmux's borders are the rules, so ccs's rule under the search row and `previewHeader`'s trailing blank line are left out. A click in the band or the header pane would give that pane tmux's focus, and ccs's keys would then reach only a keeper, so their keepers (`keeperInput`, raw, SGR mouse reports on) hand anything that arrives back: ccs's pane takes the focus again, keys are passed on to it (`send-keys -H`), and a left click on the header pane's first row (`--summary`, the summary line) sends ^X F, as a click on that line does natively (`keeperAct`). That needs tmux's `mouse on`; without it a click never moves the focus. Once the borrowed session's own pane has the focus every key is Claude Code's, ccs's chords included: tmux has no per-pane key bindings, and ccs adds none to the user's server, so a click on the list, band or header (or tmux's own keys) gives ccs the keys back. ccs's pane draws no divider of its own beside the column (tmux's border is it), and a scrollbar only as its thumb.
- The split is cut from ccs's own pane (`#{pane_width}`), never the window's width: ccs may share its window with other panes, and sizing from the window gave the session nearly all of a narrower ccs pane, squeezing the list to a few columns. `makeColumn` splits the band first (`split-window -v -b` on ccs's pane), then the slot (`-h`), then the header (`-v -b` on the slot); if any of the three has gone, it removes the others and makes all three again, so the band always spans the list and the column.
- The keeper watches ccs's pane and pid (a ccs killed with SIGKILL from a shell leaves its pane open), and the `@ccs-borrowed` pane option, set in the same tmux call as each swap, says what to put back. A keeper killed by hand can't swap anything back, so the next `Show` breaks the borrowed pane out into a window of its own rather than leave it in ccs's.
- ccs's window isn't renamed while it holds a session; the README says not to close it.
- Claude Code sessions only for now: Codex and agy sessions keep ccs's view.
