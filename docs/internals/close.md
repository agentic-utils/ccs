---
title: Closing and handing over
read_before: changing ccs close, close_session, ^X K, ^X W or a handover
---

# Closing and handing over

## Reading a finished child's report directly

A busy Codex parent may call `receive_handover` with the name and full session ID of one of its own finished children. For a Codex child, use just the name and ID. For a Claude child, include `wrap_up=true` to ask it for one final report over its socket. This starts a turn in the child. Only a complete reply to that notice counts. A timeout leaves it running.

The call returns the complete final answer followed by an expiring receipt. It leaves the child running and sends nothing to either queue. Only after checking the report and confirming the work is finished should the parent repeat the call in the same server with `close_with_receipt` and omit `wrap_up`. That consumes the receipt and requests a close.

The server verifies the parent through a live ancestor and requires the original recorded relationship and processes. The child must pass the usual idle and work checks before the read. For Codex the final answer must match the completed turn from this run. For Claude, every block of the new reply counts when checking for work still pending. Missing, truncated, changed or ambiguous reports keep the child open. The second call shares the watcher's reservation and repeats the checks inside `CloseChecked`. Automatic closes and ordinary queued handovers still need their usual receipt.

## Every close

- How the process is stopped and its tab closed is in [sessions.md](sessions.md).
- Every close (see 1) gives a Claude Code session a turn: `graceNoticeText` (see 2) through `closeGracefulHold`, whose `hold` runs once the wait ends and just before the stop: todos still open (`openTodos`, its todos list) with no `CloseOpts.Todos` answer leave it running and return an `*OpenTodosError` (see 3), at the timeout too, since todos never move without the user.
  - (1) `internal/sessions/closegrace.go`, `sessions.Close(name, CloseOpts)`: `ccs close`, `close_session`, ^X K, the reaper
  - (2) the handover notice below when `parentOf` finds a running parent, else `closeNoticeText`
    - both open with `todosStep`, a required Step 1 before anything else: tick finished items with list_done, cancel stale ones with list_cancel, hand items to the parent or a sibling (`siblingsOf`) with send_message and tick them
    - ccs switch's notice has the same first step
    - `Why` opens it, the reaper's reason
  - (3) listing them, and after a turn saying it didn't tick, cancel, drop or hand them over though asked to first, `unticked`
    - the parent is told by `tellParent`
- If lists.json cannot be read, close keeps the worker running unless the caller explicitly chooses `--force --todos leave`.
- `Todos` is `TodosMove` (refused up front with no running parent) or `TodosLeave`
- `MoveOpenTodos` copies the open items to the parent's todos with `(from <name>)` (`withFrom`), link and assignee kept, and ticks the originals done by `movedBy` ("ccs close"), under one `WithLists`.
- Blockers move with them (`todoMove`): a copy keeps its own (`carried`: one on another moved item names that copy), and any other open item's blocker on a moved item names its copy on the parent's todos (`repoint`), so a move never unblocks anything.
- Before an ordinary close or automatic handover can discard Codex events, CCS checks for final PR comments, unread notices and failed or unconfirmed deliveries. A busy event book or a PR publication in progress defers the close. The check leaves the real cursor and its expiry unchanged. The inbox is checked afterwards because the sender records a queued PR notice there before advancing the cursor.
- Before starting an automatic handover, watch checks that the Codex parent can be identified and has received any messages you queued for it. If it needs to wait, the next scan can try again without a one-hour delay.
- A Codex parent that has been renamed is located by its recorded thread ID. Its current name must point uniquely to that process and stay unchanged through delivery. Another thread reusing the old name cannot receive the handover.
- When both sides use Codex, the manual close checks the worker process and its latest transcript before and after the parent receives the report and again just before signalling. A resumed worker can keep the same thread ID while its previous transcript stays unchanged.
- If a child exits on its own before CCS confirms delivery to its Codex parent, the handover stays unconfirmed. Its claims, children and todos stay in place.
- After the stop `afterClose` moves its PR and Slack claims (`MoveClaims`) and running children (see 1) to the parent, todos as answered, and sends the parent `handoverParentNote` + `todosNote`: whether its handover was seen (see 2), each child moved with its status, the idle ones named for the parent to close (ccs closes none itself), and how many closed children stayed
  - (1) `moveChildren` with liveOnly, Source `handover`
    - `childRunning`, stubbed in tests, reads the running sessions once and gives each its status
    - closed children stay under it, counted
  - (2) `handoverSeen`: a SendMessage or a ccs `send_message` call, `transcript.MessagesSession`, to the parent by name, name [ref] or socket, after the notice
- with no parent it only reports open todos.
- `Force` stops at once (`CloseByNameID`), no turn and no handover, still held by unanswered open todos
- `SkipTurn` (the TUI's answer right after a held turn) stops at once and still hands over.
- Close and handover questions remember the selected process and its start when known. A resume invalidates the answer, including the later open-todos choice. The worker verifies the process again before a notice and at the final stop. A background stop remembers its job ID.
- A session no notice can reach (`graceful.noNotice`: no session file (Codex, agy), no socket, a failed send; `errNoNotice` via `noNoticeErr`) gets no turn: its todos are checked, then it's stopped and handed over as above.
- `RequireParent` (`CloseHandover`: `--handover`, ^X W) refuses without a running parent and when the notice can't be sent.
- When a Codex parent requests a close and the report needs a receipt from that same session, `close_session` returns the deadline while the check continues. A queue timeout still leaves acceptance uncertain. A late report carries its original deadline so the parent knows to check whether the child is still running.
- Early replies from `close_session` explain that a Codex parent must record the handover. A timeout or a change to the parent transcript leaves delivery unconfirmed. Check the activity log before retrying because the original may still arrive.
- `TellSession` sends any running Claude session an automatic notice (close_session tells its caller of a held close through `tellCaller`).
- `ccs close [--force] [--todos move|leave] [--timeout 2m] [--handover] <name>` (`RunClose`; `--graceful` is the default, kept).
- If a close finds open todos after another screen or prompt has taken the keyboard, the session keeps running. Show a note and leave the active input alone.
- Restart (^X R) doesn't hand over: it resumes the same conversation, which keeps its todos, claims and children.
- Tests stub `SendCloseNotice`, `MoveClaims`, `ListsPath` (`newGracefulFixture`), `proc.PsAll` and `LiveCodexSessions` for a Codex child

## The wrap-up-only close, and handover

- The wrap-up-only close (see 1): sends the one Claude Code session of that name a notice over its socket (see 2) asking it to stop at a safe point, remove its worktrees and say what's left, then polls (`GracefulPoll`) until it is idle after the notice: the notice's reference is in its transcript past where it ended at the send (`appendedHas`), and its status is idle with a `statusUpdatedAt` later than the send, or it was seen busy since (a session file with no status time).
  - (1) `internal/sessions/close.go`, `CloseGracefully`, used by tests and, through `closeGraceful`, by `ccs switch`
  - (2) `SendCloseNotice`: `SendEnvelope` with `closeSender` "ccs close" and `CloseNote`, an automatic notice, never `ccsSender`/`CcsNote`
    - no typing fallback, no return address
- Then `CloseSession` as ever, the result carrying an excerpt of the last message (`lastSaidBy`). A handover queued to a Codex parent uses the complete last report (`lastReportAt` or `lastAssistant`) and requires a matching receipt for that whole message.
- When checking a completed automatic handover, classify the report without the exact marker verified for that turn. The marker alone cannot turn a clear finish into a wait. An outstanding check or task still keeps the worker open.
- If a full Codex parent queue explicitly refuses a completed Codex report, the watcher still waits an hour before another automatic attempt. The recorded parent can read the idle child's report with `receive_handover` and acknowledge it separately. The read sends nothing. The acknowledgement checks the original refusal, both sessions and outstanding work again. A failed acknowledgement leaves the retry deadline in place.
- A queue timeout leaves delivery uncertain. The watcher still checks for the exact completed handover turn, and delivery to a Codex parent still checks the fresh receipt. Neither step resends or extends the deadline. An expired window prevents queueing to the parent.
- At the timeout it is stopped anyway, saying whether the notice never showed (held for approval) or it hadn't gone idle.
- A notice that can't be sent stops nothing
- a session with no session file (Codex) is refused.
- Tests stub `SendCloseNotice`.
- Both go through `closeGraceful`, which takes the notice's text and returns what it saw (`graceful`: pid, session id, transcript and its offset at the send, the notice's mark, how it ended).
- The handover parts live in `internal/sessions/handover.go`: `parentOf` finds the running parent (see 1) and refuses, sending and stopping nothing, when there is none ("<name> has no running parent: use ^X K to close it, or adopt it first"), it isn't running, or it's Codex.
  - (1) `parentOf`, `HandoverParentName`: the launch-parents record's parent, by its session id when recorded, else the one running session with its name
    - it must be a Claude Code session with a socket
- The notice (`handoverNoticeText`) asks the session to SendMessage the parent, by name and by its `uds:` address, the session-handoff skill's handback (what it finished with PR URLs; every piece of leftover work; everything it created that should go: worktrees and branches, background processes with pid and command, temp files), keeping worktrees and processes that hold leftover work, then say in one line that it has handed over.
- Both the close result and the parent notice report failed claims, child transfers and todo moves. If the parent list fills up, committed moves stand and the remaining todos stay open on the original list.
- Once it's closed: its PR claims move to the parent (see 1), its running children are re-parented to the parent (`moveChildren`, Source `handover`; closed ones stay), both logged, and the parent gets an automatic notice in ccs close's envelope (`handoverParentNote`): the child, how the close ended, whether a SendMessage to the parent (by name or socket) is in the child's transcript after the notice (`handoverSeen`), with the child's last message when it isn't, and the claims and children that moved
  - (1) `sessions.MoveClaims`, set by the github package's `init` to `github.MoveClaims`: `ClaimAs` for the parent, then the closed session's claims dropped
- Ordinary closes and automatic Codex cleanup check the inbox by session ID before stopping. Unread, unpushed messages within the retention period keep the recipient running. New Codex messages and list notices accepted by the queue also hold the close until the recipient reads the inbox entry with `read_messages` (pass `message_id` to read just the entry named by the hold) or its rollout contains the exact input at or after dispatch. Each input counts once. Entries written by older senders lack the fingerprint and retain their previous behaviour. Force skips this check.
- Automatic cleanup waits for messages you queue from the terminal, browser or phone. The sender and watcher both need this support. You can still close the session yourself.
- Before calling `codex queue`, the sender saves the thread, time, a random identifier and an input fingerprint in `codex-inputs.json` beside settings. The message text stays out of the record. A definite refusal releases the entry. A timeout keeps it.
- During each eligibility scan, watch indexes the queue record by thread. A replacement or change invalidates the index. The last checks before a Codex handover and stop read the record independently.
- Watch checks before asking for a handover and before stopping. Each input in the right thread confirms one queued message, even if Codex records it twice. Watch records arrivals during busy turns and other holds too, before a change of transcript can hide them. A receipt alone never makes a worker eligible to close.
- Codex can write an event and a response for one input with different timestamps. Remember both times together, even if the second record first appears on a later read. Match a complete pair before using either time on its own when a transcript changes.
- Unconfirmed entries expire after seven days. When identical messages overlap, watch keeps every confirmation from the millisecond of the first outstanding copy onwards. Earlier confirmations cannot match it. A replay cannot confirm a second send.
