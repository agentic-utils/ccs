---
title: Decisions
read_before: changing what ccs records as a decision, how it is read from transcripts, its files, or how decisions are searched and shown
---

# Decisions

## The record

- A correction can span two monthly writes. When all months read successfully, a missing replacement leaves the original available for another correction.

- A `Decision` is one choice someone made: title, context, options with the chosen ones marked, why, who (`ByUser`, `ByAgent`) and how ccs knows (`Via*`). Kept for good, never sent anywhere.
- An agent's guess at what the user wants is never recorded as the user's: only an answered question, or something they sent from ccs, is `ByUser`.
- `Why` on the user's decision is only what they wrote (a note on the answer). An option's description is the agent's case for it and stays under the option.
- Files: `decisions/<YYYY-MM>.json` beside the settings, 0600, through `state.SaveRecord` under `write.lock`. A file a month, so a new decision rewrites one month and a damaged file costs at most its own.
- When a damaged month is started again, `forgetRead` makes the next run read every transcript, which brings back the user's answers in it. Agents' logged ones are only in the file kept aside.
- `Decision` keeps fields it doesn't know (`extra`), since an older ccs rewrites months a newer one wrote ([lists](lists.md)).
- `Load` shares each month's slice between callers: never change what it returns.

## Reading answers

- `Read` is the backfill and the everyday run in one: `read.json` holds how far each transcript was read, so the first run fills in the past, a run cut short carries on, and later ones read only what was added.
- It runs with the list's scheduled minute scan and at the end of ccs watch's session tick, one process at a time (`read.lock`, non-blocking: the other gives up).
- Measured on 10.9 GB in 5,749 transcripts: 11 seconds with 3 workers and about 120 MB, then 0.1 seconds a run. A whole parse would decode all of it, so `transcript.ReadAsks` hands `ParseLine` only the lines that hold a question, its answer, a title or the text just before.
- A scan of a Codex conversation already open in ccs can use its saved parser state. Scanning other files leaves them out of the conversation cache.
- Codex answers follow the question's position in the call. The hook numbers questions when the same wording appears twice. An answer identified by wording alone can only match a unique question. Existing decisions keep their recorded answers.
- What was read is saved (`Add`) before how far, so a crash between them reads again and never skips.
- A question still waiting holds the next start back to the text before it (`AskScan.Resume`), so its context isn't lost.
- The id is a hash of the agent, the question call's own id and the question's place in it, so a copy in a branched or resumed transcript is the same decision. agy numbers calls from 0 in each conversation, so its key has the conversation too.
- A branch's copied question is left to the original session's transcript, and named as the original's when that transcript is gone.
- Not decisions: declined, unanswered, and a typed reply that only asks something back (`askedBack`).
- Raise `readVersion` when a rule change is worth reading every transcript again. It adds what's missing and never rewrites what is kept.

## Choices agents log

- `log_decision` (`internal/mcp/decisions.go`, `Log`): the caller gives the choice; the session, agent, model, folder and time are ccs's own (`sessions.CallingSession`, `transcript.LastModel`), and it is always `ByAgent`.
- Its wording is reporting-only on purpose: it must never push an agent to decide more or ask less. Keep that in the description and in the server's instructions.
- Too long, a bare topic, a question, or a title with a commit or an id is refused with an example, never cut, so the agent rewrites it.
- An agent may replace an agent's decision, never the user's.
- The same title from the same session on the same day is one decision, so a retried call adds nothing.

## Titles

- No model writes them (`title`). "Header: answer" unless one of them says nothing alone: then the question's own words (`asked`, `about`) name the subject. "Merge now" becomes "Merge now: shop#12 is approved and green".
- On random samples of 100 real answers, about 60 read well as plain "Header: answer" and about 88 with these rules.
- `Subject` is what a choice was about, for a title that says only what was chosen. It is optional, and nothing works one out to store it.
- "(Recommended)" is dropped from labels and kept as `Option.Recommended`.

## Searching

- `Search` over `Index` (`search.go`) is the one search, for the screen, the ^O tab, the command and the MCP tool. Every word must start a word somewhere in the decision, in any order: title, context, question, options taken or not, reason, session, folder.
- Filters: the session search's `in:`, `age:` and `kind:` by its own rules (`Filter.MatchConv`), and `by:you`, `by:agents`, `session:`, `is:goahead`.
- A go-ahead (`Decision.GoAhead`: "Merge now", one short option taken as offered, nothing written) is about a quarter of the user's answers. It is listed only for a search with a word in it or `is:goahead`; whoever hides them says how many.
- That rule is worked out when shown and never stored, so it can change.
- 7,172 decisions load in 71 ms, index in 19 ms and search in under 4 ms, so each key searches all of them.

## The command and the search tool

- `ccs decisions` (`decisions_cli.go`, `RunDecisions`) brings the record up to date first, then searches it. Its flags are read by hand, since a filter to leave out (`-by:you`) starts with a dash. What it left out goes to stderr, so a pipe gets only decisions.
- `--markdown` (`Decision.Markdown`) is for documents others read, so it leaves out session names and folders.
- `search_decisions` only reads the record, never the transcripts: a first read could outlast a tool call. The list and ccs watch keep it current.
- Its description says an old answer was for its own situation, so it doesn't become a reason to ask less where things differ.

## The screen and the tab

- ^T D (`decscreen.go`) is a popup that fills the screen, so it gets every popup's handling: the keyboard, the web page, auto-update and auto-focus holding off.
- The record is read off the UI goroutine (`decisionsCmd`) when the screen or ^O opens, and while one is open the live tick reads it again if its files changed (`Stamp`). `decRecord` is shared between model copies: never change it.
- Only the highlighted decision is drawn in full, so a screen draws a few rows however many match (`decLayout.item`).
- ^O's tab (`dectab.go`) is the session's own by id, or by name since a /clear changes the id, then each worker's under its name. It is left out when empty, and `decWant` waits for the first read when ^O was last on it.
- An orchestrator's tab can hold thousands, so a scroll step must not search or draw them all: `tabShown` keeps the last two searches with the record's `decCache` until the list, filter or minute changes, and `linksView` draws only the rows in view, the rest being blank rows of the right height (`BenchmarkDecisionTabScroll`).
- Both draw a decision through `decrows.go`, so they look the same: what it was about in bold, the answer under it in green, a gap between two and a heading a day. Each colour and weight means one thing. A name shows only when someone other than the user decided.
- The user's shows what was asked, not the title: `Decision.About` (`subject.go`), the sentence that asks, with the one that sets it up when it says only "it" or "them". It is worked out when shown, never stored. On a random 100 real answers, 84 could be understood without opening them.
- An agent's shows its title, then its reason or the options passed over. With a `Subject`, that is shown and its title is the answer.
- Rows differ in height, so `decLayout` needs every decision's: `decCache` keeps them for one width, filled when the record is read (`warmDecisions`).
- Opened, `Decision.Background` adds what the session said before it asked only when the question means nothing without it: it was often about something else.
- `Load` keeps questions asked together in the order they were asked.

## Sending one back

- ^X B on a decision (`decback.go`), in the screen or the tab, is a popup over it: what the user would rather have, who gets it, and the message as it will be read. No y/n: seeing it while typing is the check. Enter sends, Esc drops it.
- `backTo` picks who: the session that decided if it runs (by id, else by name after a /clear), else the nearest running session above it, else the orchestrator, else nobody and nothing opens.
- It is worked out again on Enter. If it changed while they typed, the popup shows the new one and waits for another Enter.
- `deliverBack` is the message box's own path, so it is typed or sent as the user, and the session's message box follows the delivery.
- Only a send that worked is saved (`decisions.SendBack`): the user's decision, in their words, under the session it went to (`Recipient`), with the old options and `Replaces`. The old one stays, with `ChangedBy`. A refused send keeps their words in the popup.
- If a Codex queue or typing attempt times out, the popup closes and the same decision cannot be sent again while delivery is uncertain. A matching fresh input, even one seen before the command returned, triggers one save off the UI thread. If that process exits first, ccs releases the hold.
- A decision that was changed already can't be sent back: the newer one can.

## Secrets

- `Decision.clean` is the only way into the store, and puts every text through `Redact`: known token shapes, private keys, passwords in addresses, `password = ...` values and long random-looking runs.
- Commit hashes, UUIDs, paths and the path of a web address stay. A secret with no recognisable shape gets through: that is its limit.
