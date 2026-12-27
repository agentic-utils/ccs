---
title: The message box and turn keys
read_before: changing sending to a session, labels on messages between sessions, ! and /, pasted images, interrupting
---

# The message box and turn keys

## Messages between sessions, both ends

- `transcript.noteSent()` / `transcript.noteReceived()` / `peerEnds()` / `peerLabels()` - messages between sessions, both ends: a `SendMessage` call becomes a `sent` Message (`To`, `Note` its summary; after the reply's text) drawn as `To <session>`
- a cross-session message received keeps its sender's `from=` socket and `from-name`.
- Each is a `transcript.PeerRef` (`conv.peers`, its text's start as `transcript.peerKey`), so the other end is the session whose transcript holds the same text (see 1), else the live session on its socket (`sessionAt`, the pid in `<pid>.sock`), else (received) the session titled as its from-name.
  - (1) `peerEnds`, an index over all items kept in `m.peerNotes.ends`: `update` takes in only the peers a transcript gained, and starts again when the sessions listed, their order or a transcript's earlier peers changed
- A sent message found at the other end shows `✓ arrived`.
- The labels go into the preview through the drawn copy's `peerNotes` (part of `cachedPreview`'s key, so an arrival redraws it), worked out through `cachedPeerLabels`, again only when `peerLabelKey` (see 1) changes (its part over every listed session, `peerRowsHash`, kept until the rows, by `itemsKey`, or a status's name change: a test that edits `m.items` in place bumps `m.listGen`), never per frame or scroll step (see 2).
  - (1) every session's id, title, peer count, status name and, with neither name, its topic, and the live pids
    - never message counts, so a plain message anywhere changes nothing
  - (2) then one pass over that session's own peers, each address, sender's name and session's name looked up once: a sender that is no session, `ccs hook` say, is only ruled out by every title, `BenchmarkPeerLabelsNewMessage`
- `lastSaid` skips sent messages, so one sent after a question doesn't hide it

## chat.go

- `chat.go` - the message box: sending (through `sessions.SendEnvelope`), the typing fallback, applying delivery receipts and showing delivery status

## The message box

- Message box (`chat*`, `deliverMessage()`) - when the selected conversation is live, its preview gets a status line and a one-line message box.
- Moving the selection (keys, wheel, click) onto a live session focuses its box, and onto anything else (no box, or one hidden behind its question) returns typing to the search (`selectionMoved`; never called for a search narrowing the list, so search typing never lands in a box)
- Enter or a click focuses the box, and Enter on the empty box opens the session (`focusCmd`), so with typing in the search Enter takes two steps to reach its tab
- A question arriving while you edit a non-empty message leaves the cursor in the box. Enter waits, including for commands and images. Esc shows the question. After the last answer you can finish the draft. Switching away or restarting keeps the text with its session, and the question shows first when you return. The browser checks its own focused text before hiding the box.
- Otherwise a session waiting on a menu or prompt has no box, so Enter goes straight to its tab (`resumeCmd` focuses a live one), as it does on a possible approval whose box you've left (`mayBeWaiting`)
- its bottom border says who has the keyboard (`borderHint`): `esc list` while it has, `enter to type` while it hasn't, and the top row says `keys: message` as it says `keys: menu`
- the search gets typing back only when asked: Esc in the box (the session stays selected; a further Esc walks up its parents, `parentRow`) or a click on the search row.
- Enter types it into the session's terminal first, its input box cleared before the text so the message never joins a draft or text an interrupt put back (see 1) when its pid is verified, it isn't on a menu, and the text has no control character (a newline included) and doesn't start `/` or `!`
  - (1) `typeIntoSession`, `sessions.TypeKeys` through `sessions.TypeCleared`: `sessions.ClearInput` presses 24 ^K ^U pairs, which Claude Code, Codex and agy all read as kill to end and start of line, joining lines at the ends, so a multi-line draft goes wherever the cursor is and a busy turn isn't interrupted (Esc and ^C interrupt; Claude Code's ^L only redraws; ^U alone clears one line)
    - 48 bytes, under the 64 read as a paste
    - a failed clear types nothing (`ErrNotCleared`, an `ErrUnsent`)
    - then `sessions.ClearDelay` (300ms) and `sessions.SendKeys`: tmux `send-keys -l`, or iTerm `write text … newline false`, then after `sessions.SubmitDelay` (300ms) Enter on its own, since Claude Code reads a burst of 64 bytes or more as a paste whose Enter is a newline, and the message sat in the prompt unsent
    - a failed Enter is `ErrEnterNotSent`, never `ErrNoTerminal`, so it isn't sent again another way
- otherwise it sends via `sendViaSocket` (see 1)).
  - (1) the session file's `messagingSocketPath`: newline-delimited JSON, an `auth` line with the `sessions.PeerToken` from `<pid>.<sha256(socket path as written)>.key`, then a `user` message wrapped in `<cross-session-message from-name="the user, via ccs">`, starting with `transcript.CcsNote`, which tells the recipient it was typed by the user, not another Claude session, so it answers in its own conversation instead of messaging back
    - `transcript.PeerParts` strips the note for the preview
- Never both.
- Neither gives an acknowledgement
- a busy recipient logs a `queue-operation` enqueue the moment it arrives (`conv.Queued`, typed ones as plain text), then hands it to Claude at once when idle (a user line prefixed "Another Claude session sent a message:") or at its next step when busy (an `attachment` of type `queued_command`, which `transcript.ParseLine` also reads, so mid-turn messages the user types show too).
- `checkDelivered` calls it delivered once it's in the conversation, or arrived joined when a user line (stamped no earlier than the send less `joinedSlack`) or queued message ends with a typed one (`joinedTo`, `typedAt`), so "not arrived: press Enter in its tab" is only for text in no line at all (`sentText`: a long typed line arrives as a paste, wrapped in `<pasted_content>` blocks that `transcript.UnwrapPasted` drops)
- a socket send not enqueued within `heldTimeout` (5s) shows a hedged warning that a bypass-permissions session may be holding it, and a typed Claude message (`m.typed`, `typedNote`) a red `✗ not arrived` saying it may sit unsent in the prompt.
- A rejected submission returns to its own message box. If another draft is there, the rejected text stays separate. Esc when leaving the empty box recovers one unsent submission at a time. Recovery never submits it. Both drafts survive an automatic update within the usual size limit.
- Before clearing a Codex terminal and again before typing, check the selected thread, PID and start time. A thread change or another copy returns the draft. When the terminal cannot be verified, use the queue by thread ID.
- The terminal keeps at most 512 bytes of text per outstanding Codex send for display. Match the length and fingerprint of the full payload, including image paths. A refusal returns the original draft from the send command.
- Keep receipts only while an outstanding send could use them. Each payload has its own dispatch time and transcript position. A typed or unfinished send can still match a longer line, so keep possible suffix matches until that send is settled.
- A Codex message queued during resume can predate process discovery. Bind it to the first unique verified process and remember when it started. One missing scan leaves delivery pending. A confirmed exit or reuse of the process ID ends the wait after a final receipt check.
- Outstanding terminal sends share the same record pairing as the queue watcher. Remember a delayed counterpart even if the original preceded dispatch. A replacement transcript containing only that counterpart cannot acknowledge another send.
- When Codex appends typed text to an existing draft, check the displayed suffix against a fresh, unused input. A new transcript may put that row earlier even if it is longer or keeps the same filename. Queue deliveries still require the exact message.
- A typed Codex message may stay in the tab until the next tool call. While busy the box says it may be queued. After five seconds without confirmation while idle it suggests checking the tab. A successful `codex queue` reports queue acceptance. A timeout in the queue or while typing leaves the message unconfirmed. Both paths check for a late arrival without retrying. Only an explicit failure restores the draft. Both routes check new user lines from the start of the send, including those followed by a long burst of activity (`beginSend`, `codexPending`). A status notice or another agent message ending in the same words cannot confirm a joined draft.
- Delivery receipts (`sessions.receiptInbox()` / `sessions.serveReceipts()` / `sessions.ParseReceipt()` / `applyReceipt()`): each socket message carries `msgV:1` and `from:"uds:<recipient's socket folder>/ccs-<pid>-inbox.sock"` (Claude Code only sends receipts to a `.sock` in the recipient's own socket folder, and checks the listener is the sending process)
- the session connects back with `{"type":"control","action":"peer_message_status","status":…,"orig_msg_id":…}` only when a message doesn't go straight in: held (shown as `⏸ held: approve it in <name>`, replacing the 5s guess), then delivered, denied or expired
- refused (`expired` + `status_detail:"refused"`)
- or dropped (`drop_reason`, `dropped_msg_ids`).
- `sessions.SendWithReceipt` registers each message ID in `sessions.SentMsgs` before the write. A grouped drop settles each ID once. Only the latest attempt owns the status line. A refusal returns the original typed draft and its attachments to that session without replacing a newer edit. Command results never become drafts.
- `receipts.go` holds early replies until the transport returns and forgets completed attempts. At most 128 pending socket attempts are kept in memory because straight-through delivery can be silent.
- `waitReceipt` blocks, so idle frames stay still.
- The inbox is removed when ccs exits (`sessions.CloseInboxes`), and inboxes of exited ccs processes are reaped (`sessions.reapInboxes`).
- Replies and idle notices sent to the inbox are ignored.
- Messages from ccs or other sessions (`transcript.PeerMessage`, kept even though marked meta) show in the preview under a `From <name>` header.
- While a live session is selected, `chatTickCmd` checks its transcript and busy/idle status every `chatFastRefresh` (250ms)
- an idle frame stays static, and only a busy session's working line changes: `workingLine`, at the left of the status row above the box, an animated glyph (`spinnerFrames`) and `Working…` in the agent's colour, then dim `(1m 4s · ↓ 2.5k tokens)`: the time since the turn began (see 1), and the output tokens of replies since then (`OutputSince`, `conv.outputs`, finished replies only, so it runs behind Claude Code's live count).
  - (1) `TurnStart`: `statusUpdatedAt`, which stays put through a turn's steps, or Codex's task_started
    - but Claude Code doesn't always move it between turns, so a turn end the transcript records after it (`turn_duration`, `stop_hook_summary`) wins, and the turn began with the first user line after that end
    - `ccs sessions` gives a busy session the same since
- Claude Code's verb and tip aren't written anywhere ccs can read, so the word is fixed and there's no tip

## ! and / commands: run.go

- Commands from the message box (`run.go`: `commandLine`, `typeBang`, `drainBangs`, `startRun`, `typeSlash`, `proc.RunShell`) - only Enter in the TUI's focused box reaches `commandLine`, so `ccs serve`, MCP and peer messages can never run or type anything.
- `!cmd` is typed into the session's tab with Enter (`typeBang`), so the CLI runs it in its own shell mode and the output lands in the session: Claude Code's bash mode, Codex's `!` (its "Shell mode"; the output becomes a `<user_shell_command>` user message) and agy's `!` (see 1), each entered by the leading `!` and left once the command has run, so no extra key.
  - (1) its bash mode
    - agy 1.5.21 shows the output in its tab but doesn't give its model it, typed anyway by choice
- Unlike `/cmd`, the session's state never refuses or delays it: busy or idle, it is typed at once.
- `bangInCCS` on the key runs it in ccs at once when it can't be typed at all (control characters, subagent, background, app-hosted, unverified pid).
- `bangHeldBack` (a menu or prompt in its tab, `waiting`, or a prompt ccs holds, where the keys would answer it) or a send in flight puts it in `bangQueue` (`queueBang`, a grey `⏸ !x queued` note, never a refusal), and `drainBangs`, after every `Update`, types the next one once its session's menu has cleared, one at a time
- a queued session that ended or whose pid changed gets the line back in its box, never typed elsewhere.
- `dispatchBang`'s worker runs `typeNow` (shared with `typeSlashNow`): it finds the terminal, checks again, clears the session's input box (`sessions.ClearInput`), waits `sessions.ClearDelay` and checks once more immediately before `SendKeys`, through `bangStillTypable` (Claude: `StillTheSession`; Codex and agy: `sessions.SameSession`, then `CodexStat` / `AgyStat`; not `waiting`, not `heldFor`; stubbed in tests).
- A menu found there sends `bangRequeueMsg`. The command goes back to the front and waits for `setStat` to receive a fresh status for that session. Other redraws cannot retry it on a cached idle status.
- a changed session or no terminal sends `bangFallbackMsg` (`applyBangFallback`: runs it in ccs, or if that can't start either, the line goes back to the box), with a grey note `ran in ccs: <why>`
- the bash-mode line above the box says beforehand which will happen.
- In ccs, cmd runs as `$SHELL -lc cmd` (cmd one argument; /bin/zsh without $SHELL) in the session's cwd: Setsid, no stdin, `GIT_TERMINAL_PROMPT=0`, `runTimeout` (2m), stdout+stderr capped at `runOutputCap` (64KB, then `… cut`), and a timeout or Esc/^C kills the process group (`cmd.Cancel`), as does the shell exiting (what it put in the background goes with it).
- Output is cleaned by `cleanOutput`, which is `transcript.CleanText` (the one cleaner)
- the cap never splits a character.
- A run is registered in `activeRun`: ccs's exit (quit, error or an update's restart) calls `stopActiveRun`, and automatic updates wait while `runActive` (the header says `update waiting: a ! command running`).
- One at a time (`m.run`, `runGen` drops stale results)
- its box (`runLines`, the held box's frame, at most `runLimit` rows) sits above the message box with `$ cmd`, the output through `CleanText`, then `exit N · 0.3s` (red when non-zero), `timed out after 2m` or `stopped`
- `running… Ns` ticks once a second only while it runs (`runTick`).
- PgUp/PgDn scroll it (`scrollRun`), Esc stops it, then closes it, and the activity log gets the command, folder and outcome, never the output.
- Once it has ended, ^S on an empty message box (`runSendable`) opens a choice in the box (`shellRun.asking`, which owns the keys: o, e, esc; any other key is ignored) to send the result to the session it ran for (`runsend.go`: `runMessage`, the first line "I ran `cmd` in <folder>: exit N" always, with o the cleaned output in a fence longer than any backtick run in it, cut to `runSendCap` (16KB) at a line, saying from what size).
- The run records the session's pid and process start time when it starts (`sessions.LiveStart`), and `sendRunResult` refuses unless the same process is still that session, never the current selection
- `deliverRunResult` sends over its message socket (Codex: its queue) and never types, and a failure puts nothing in the box (`sendDoneMsg.keepDraft`).
- The activity log gets the command and whether its result was sent, once that is known, never the output.
- `/cmd` is typed into the session's tab with Enter (`typeSlash`: `slashRefusal` on the key, `typeSlashNow` in the worker, both shared with ^T V's Remote Control), only when it's idle and has no prompt ccs holds: checked on the key, then again in the worker after `FindTerminal`, and after clearing its input box (`sessions.ClearInput`) immediately before `SendKeys` (`sessions.StillTheSession`: same session, same process start; `heldFor`).
- A refusal's note goes once it no longer holds (`dropSlashRefusals`, after every Update): the line was edited or cleared, or the session could take it now.
- Only an atomic operation on Claude Code's side could close the last gap.
- Also refused: isn't Codex or app-hosted, and has no control characters
- a refusal is a grey note and the text stays in the box.
- `!!x` and `//x` send `!x` and `/x` as messages (`sendLine(draft, payload)`): the box's draft is never rewritten, so a refusal or failure gives back the escaped line. Codex gets the literal text via its queue. agy can only receive typed text, so CCS keeps the draft and explains how to reword it.
- `deliverMessage` never types a message starting `/` or `!` (with no socket it's refused), since typed it would run.
- Stubs: `runShell`, `runTimeout`

## How ! and / look and behave

- In the message box, `!` types a shell command into the session for its own shell mode, busy or idle, never refused (queued while it's on a menu; run in ccs, in the session's folder, when it can't be typed at all), `/` types a slash command into the session, and `!!` / `//` send a line starting `!` or `/` as a message
- only a key pressed in the TUI may run or type one.
- The row over the box is `statusLines`: one row, but a `✗` note that doesn't fit wraps to at most `failNoteMax`, since its end says why; `chatRows` counts them.
- While the box's text starts with a single `!` it is drawn as Claude Code's bash mode (`bashMode`, `asBashMode` in chat.go): the border and a `!` in place of `›` in Claude Code's bashBorder pink (`bashColour`, adaptive: #ff0087 light, #fd5db1 dark), the text's own `!` shown once, and the status line saying where it runs unless a note or the working line holds it

## Pasted images: paste.go

- Only messages carry image files. A command containing an attached image stays in the box: sending its placeholder alone loses the file, and adding its path to shell input could change what runs.

- `paste.go` - pasted images: ^V's clipboard image (`clipboardImage`, macOS) or a pasted or dropped path (see 1) is copied at once to `pastedDir()` (macOS deletes its screenshot temp files within moments; copies over 30 days old are swept) and shows as `[Image #N]` in the box (`attachImage`, `m.pasted` per session).
  - (1) `pastedImagePaths`: shell-escaped, quoted, `file://`
    - only when no prompt or popup has the keyboard, `takesImages`
    - from the search too, focusing the selected live session's box
- The socket takes text only and `file_attachments` needs a Claude Code flag and attaches nothing to a peer message, so `sendTo` sends `withImages`: the text plus a one-line note naming the files, which the session opens with its Read tool.
- `transcript.StripImageNote` hides that note in the preview, `read_session` and delivery checks
- the session's own tab still prints it

## The turn keys: turn.go

- `turn.go` - the turn keys, ^X ^C / ^X S / Ctrl+B: Claude Code's chat:cancel, chat:sendNow and task:background, pressed in the selected session's terminal (see 1) (see 2), since nothing else reaches them: the socket's control actions don't interrupt, a socket message with priority "now" waits for the running tool call, and SIGINT quits the session.
  - (1) ^X ^C, Ctrl held for both keys, interrupts, keeping the draft and the box's focus, with a grey note from `turnRefusal` when the session isn't busy or can't be reached
    - it never quits ccs, and a popup opened between ^X and ^C drops the chord
    - no Esc ever interrupts: plain Esc only leaves the box and ^X Esc only cancels the chord, busy or not, so walking up or backing out of a stray ^X never stops a running turn
    - Ctrl+B from the message box only, Claude Code's meaning winning while the selected session is busy (`busySelected`): it backgrounds while a Bash call runs, else moves back a character
    - `turnHints` puts `^X ^C to interrupt` (whenever it works now) / `ctrl+b to run in background` (only while the box has the keys) inside the Working… line's facts, dropped before a note beside the line would be cut
  - (2) `sessions.SendKey` with `sessions.KeyInterrupt`, `KeySendNow`, `KeyBackground`: tmux send-keys key names, or the bytes through iTerm's `write text … newline NO`, Esc alone
- `turnRefusal` makes the slash path's checks (`slashRefusal`'s, for a busy session: never waiting, where Esc is "no" to a prompt) plus each key's own
- `turnKeyNow` checks again immediately before the key (`StillTheSession`: same process, still busy; `heldFor`), then `turnEffect` watches up to `turnConfirmWait` for its mark in what the transcript gained (`sessions.AppendedHas`: `[Request interrupted by user`, a queue `dequeue`, `manually backgrounded by user`; for interrupt also the session file leaving busy).
- None of them asks first, ^X ^C included, since Claude Code's own keys don't
- `turnKeyNow`'s recheck is the guard.
- Each press is logged to the activity log.
- Tests stub `sessions.FindTerminal`, `sessions.SendKey` and `turnEffect`

## Why the turn keys are what they are

- The turn keys are Claude Code's own keys for a running turn, so a Claude Code user learns nothing new: where one clashes with ccs's own use of the key, Claude Code's meaning wins while the selected session is busy, and ccs's use moves.
- ^X ^C, Ctrl held for both keys, interrupts (at once, no y/n, the draft kept), as Claude Code's own Ctrl+C does
- no Esc ever does, busy or not: plain Esc leaves the box and ^X Esc only cancels the chord, since a stray Esc meant to leave the box, or to back out of a ^X, once cancelled a running turn, Ctrl+B in the message box moves the running command to the background (back a character otherwise, as Claude Code's prompt has no Ctrl+B of its own), and ^X S sends the queued message now (ctrl+enter's chat:sendNow, pressed as its other binding Ctrl+X Ctrl+S).
- Each is offered (`shortcuts()`, the Working… line's `turnHints`, `^X ^C to interrupt`, and `ctrl+b to run in background` as Claude Code spells it) and pressed only when it works now (`turnRefusal`): the session is busy, and for ^X S it is writing a reply (no tool call running, `RunningTool`) with a message queued (`QueuedNow`)
- for Ctrl+B a Bash call is running.
- Anything else gets a grey note.
- With the search focused Esc is the search's, as ever
