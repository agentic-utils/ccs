---
title: Where the Claude allowance goes
read_before: changing how ccs measures sessions' use, its forecast, `ccs usage`, `session_usage` or ^T E
---

# Where the Claude allowance goes

## What may be claimed

- Claude gives one percentage for the whole account, weekly and 5-hourly, and never per session. Those two are shown as Claude's own.
- A session's figure is its share of the use ccs can see in this computer's transcripts. Never word it as a share of the allowance: `UsageUnseen` says what isn't in it, on every surface.
- Forecasts say "about" and round to 10 minutes, or the hour past 12 hours (`usageAbout`).

## The measure

- A reply costs its model's list input price times input 1, cache write 1.25 (5 minutes) or 2 (1 hour), cache read `readWeight` 0.1, output 5. Only its proportions matter.
- Claude doesn't publish how the limits count. This was picked by fitting ten 5-hour windows whose real percentage was known: totals per 1% varied by 8%, against 13% with the list's own cache-read prices, 20% counting tokens alike and 42% leaving cache reads out.
- Predicting each window from the other nine was off by 7% on average, 17% at worst. The weights were chosen on the same windows and the weekly limit isn't checked, so don't turn units into percentages of the allowance.
- A new model needs a line in `prices`; one it doesn't know counts as Opus.

## Reading transcripts

- `usage.Read` runs before the decisions' reader in the list's minute scan (`readRecordsCmd`) and in ccs watch's session tick, one process at a time (`read.lock`, non-blocking). Never both readers at once: each has 3 workers.
- Measured: two weeks of a busy Mac (910 transcripts) in 3 seconds and 75 MB, then 0.1 seconds a run.
- A reply is several lines with one `message.id`, the early ones with only part of its output. It counts once, with its largest output, even when a read ends between them (`fileRead.Last`).
- Branches, resumes and forked subagents copy earlier replies into other files, mostly with no `forkedFrom`, so replies are told apart by id across every file (`replies`, a hash and an hour each).
- Reading a file again from the start is therefore safe: a pruned file, or one rewritten and grown past the old offset, adds nothing twice.
- Sums and offsets are saved in one write, so a crash between reads again or not at all.
- A subagent's use is its session's (`Row.Sub`).
- `Row.Notice`: the turn was started by something other than the user, by `origin.kind` on the user line (a task notification, a channel event, another session).
- `Resent`: the reply wrote 20k tokens or more to the cache, more than it re-read, an hour or more after the one before, so the cached conversation had expired.
- Sums are kept 15 days in 10-minute buckets, merged to hours after 6 hours. Deleting a transcript keeps its sums.
- Codex and agy aren't in it: they don't use the Claude allowance.

## Accounts

- Transcripts don't say which account paid. A row gets one only when its reply was under 5 minutes old as ccs read it, from the running session's login (`sessions.RunningAccounts`), by its account and organisation ids (`sessions.AccountKey`).
- Rows known to be another account's are left out; those not known are counted and said to be (`UsageReport.Unknown`).

## The limits and the forecast

- A missing Claude window is left out of text and JSON. An explicit zero is kept, including when it has no reset time. For older saved readings, a nonzero percentage or a recorded reset identifies a measured window.
- Every allowance fetch is kept (`usage.NoteReading`, `allowance.json`), an unchanged one at most every 30 minutes. `ccs usage` asks Claude itself only when the last figure is over 2 minutes old.
- `outlook`: the pace over the last 24 hours (week) or hour (window), from the percentages kept. With too few of those, from the share of the period's use that came in that time.
- Periods start at the real resets. With no figures they are the last 7 days and 5 hours.

## The report and the popup

- `mcp.BuildUsage` makes the one `UsageReport` behind `ccs usage`, `session_usage` and ^T E. Conversations with one given name are one session, as /clear starts a new one.
- Trees come from launch-parents.json. A parent with no use of its own still heads its tree.
- Enter in ^T E opens a contributor to the selected period, preferring live conversations and then the largest contributor. For a parent with only child usage, the contributing children must agree on its recorded ID.
- ^T E (`tui/usage.go`) is a popup, so the web UI has it too. It is worked out off the UI goroutine when opened and after each allowance fetch while open.
- Its layout (`usageLayout`) depends only on the screen's size and the report's head, so moving the cursor never changes the popup's size.
- It changes nothing: Enter selects the session in the list, where its own keys stop it.

## Codex limits

- The header, launcher and ^T E share the newest Codex reading from loaded sessions and the usage report. A live transcript refresh updates all three even while ^T E is open. Each disappears at its recorded reset. The reading comes from the rollout alone, separate from Claude forecasts and per-session shares.
