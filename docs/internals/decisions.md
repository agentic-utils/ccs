---
title: Decisions
read_before: changing what ccs records as a decision, how it is read from transcripts, or its files
---

# Decisions

## The record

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
- "(Recommended)" is dropped from labels and kept as `Option.Recommended`.

## Secrets

- `Decision.clean` is the only way into the store, and puts every text through `Redact`: known token shapes, private keys, passwords in addresses, `password = ...` values and long random-looking runs.
- Commit hashes, UUIDs, paths and the path of a web address stay. A secret with no recognisable shape gets through: that is its limit.
