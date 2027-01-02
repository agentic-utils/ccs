---
title: ccs watch
read_before: changing the PR watcher, its events, streams, nudges or launchd agent
---

# ccs watch

## ccs watch, its agent, and catching up after a gap

- `ccs watch` (in `internal/github`): the PR watcher (`github.WatchPass`, `github.PRWatchState`, events in `github.PREventsPath`).
- It also sends each running orchestrator its daily scorecard from `--scorecard-at` (see [triage.md](triage.md); `--no-scorecard`).
- `ccs watch install|uninstall|start|stop|status` (see 1) runs it as a per-user launchd agent (`WatchLabel` io.github.agentic-utils.ccs-watch, `WatchPlistPath`, `WatchLogPath` pr-watch.log) with serve's lifecycle except that it starts at login (RunAtLoad true; serve's must stay false, since it exposes a web page), through the helpers service.go shares (see 2).
  - (1) `internal/mcp/watch_service.go`, dispatched in `cli.go` before ccs watch itself, `IsWatchServiceCommand`
  - (2) `agentPlist`: label, argv, log, ProcessType (watch `Standard`, serve `Interactive`), atLogin, environment
    - `privateLog`, `targetOf`, `agentStatus`
- For both watch and serve, `serviceUsage` handles help and rejects extra arguments before a start, stop, uninstall, status check or QR display.
- Install checks the flags with `github.CheckWatchFlags` (ccs watch's own parser: `runWatch(args, checkOnly)` stops after parsing, `--help` gives `watchHelped` so nothing is written) and refuses `--once` (`github.OnceIn`)
- the plist carries the installing shell's PATH and `github.WatchAgentEnv` (`CCS_WATCH_AGENT=1`).
- Install only writes the plist, which launchd loads at the next login
- `StartWatchService` loads it now, and stop lasts until the next login. After unloading, stop waits up to three seconds for that watcher to give up its lock, so a following start can distinguish a retiring process from a separate watcher.
- `watchPlistOutdated` (a plist without RunAtLoad true, from an older ccs) makes status ask for a reinstall.
- With gh missing, logged out or offline and no `--author`, ccs watch exits 1 (`defaultAuthor`), so launchd retries every 30s.
- After an upgrade (`watch_upgrade.go`, `watchUpgrade`, checked before each full pass) `watchRestartDue` only warns a watcher run by hand (`watch_restart_required`)
- under the agent, once the replaced binary runs and says another version (`watchBinaryVersion`), `runWatch` ends its session ticks, waits for `SessionTickDrain` and exits `watchUpgradeExit` (75), so launchd starts the new one
- the same version again is ignored, and one that doesn't run is warned of once and tried again each pass.
- `StartWatchService` refuses while `github.PRWatchPID` (`watchPID`: the lock's pid, alive and not started after the lock file was written, which would be a reused pid; never takes the lock) names a watcher outside the agent
- under the agent, ccs watch losing `LockPRWatch` exits 0 (`watchLockRefused`) so launchd's KeepAlive leaves it stopped.
- Tests stub `Launchctl`, `LaunchAgentsDir`, `serveBinary` and `github.PRWatchPID`.
- Catching up after a gap (`catchup.go`): when the last full pass ended longer than `CatchUpAfter(interval)` ago (see 1) (two intervals; `passOpts.gapAfter`, 0 in `WatchPass`, so tests opt in), the pass is a full one even if streams woke it (`passOpts.catchUp`), reads every open PR, and for each read PR known open (or new) `caughtUp` replays it from its `FullAt` (see 2) into `caught_up` events at their own times
  - (1) `gapped`, `lastPassEnd`: the state's `Finished`, else `Updated` for an older state
    - never from a pass's start, or a pass slower than the gap makes every later pass a catch-up, each slower than the last
    - the stream pace's `fullAt` is set again when a full pass ends for the same reason
  - (2) `readReplay`: the issue timeline, `pulls/N/reviews` (PRDetails' path, so one ETag), and per head (the one it had, then at most `catchUpMaxHeads` pushed since, a head's arrival its force push or first check) `check-runs?filter=all` and `statuses`
    - `catchUp` walks every instant, judging checks as PRDetails does over each check's latest attempt begun by then and reviews held to GitHub's review decision now
- the open PRs' histories are read before the diff, `prWatchParallel` at once (`prefetchReplays`, `replaysFor`, `catchUpFrom`), since the diff takes PRs one at a time
- the diff then compares checks and review against the replay's end state (`seen`), so nothing repeats.
- A PR that ended meanwhile is replayed up to its end (`endedCatchUp`), and `merged`/`closed` (with the `review_not_needed` just before) take its real time (`retime`)
- a new one gets `new` at `CreatedAt`.
- `caughtUpOrder` drops caught-up lines already in the file's last `catchUpTailBytes` (`writtenSince`, by event, PR, head and at) and sorts the pass's events by `at`.
- A history that can't be read leaves that PR to the plain diff

## A watch pass and its events

- The thread query asks for the review count too. Only an explicit zero saves the REST reviews call. A missing count, failed query or positive count keeps the paginated read, including on the final check before reporting a review request.

- `github.RunWatch()` / `github.WatchPass()` / `github.PRWatchState` / `github.LoadPRWatchState()` - `ccs watch`: a foreground loop (see 1), one at a time (`github.LockPRWatch`, flock on `pr-watch.lock` beside the settings).
  - (1) `--interval` 3m, `--author` (default `github.Login`, the gh login, asked once at start; `github.defaultAuthor` fails loudly when gh can't say), `--owner` (see a), `--once`
    - (a) an owner set, `owners.go`: repeated or comma-separated through `ownersFlag`, kept as `OwnerSet`, lowercased, sorted, no repeats, comma-joined, in the same `PRWatchState.Owner` and `prsFetch.Owner` string, so a state from one owner still reads, compared with `sameOwners`
      - `github.searchPRs` passes one `--owner` per owner in one search, which gh ORs, and none for every owner's repos
- SIGTERM, SIGINT or SIGHUP cancels one context (`watchStopContext`, `stop.go`) that every wait honours: gh calls through `ghContext` (see 1), the sleep between passes (`sleepCtx`), and at exit the session tick and the stream deletes share `stopGrace` (2s; `Streamer.CloseWithin`, the deletes with a context of their own, the rest recorded for the next run)
  - (1) `RunGH` kills a running gh, `ghCall` refuses with `ErrStopped`, the rate-limit rechecks and probes ask nothing
- When a busy Codex parent holds up a handover, the session loop checks up to eight waiting parents every five seconds until the next regular pass. An idle transition prompts one fresh check of the affected children. It leaves the ordinary event and reminder schedule alone.
- a pass cut short writes no events and no state, and a stopping tick starts no reaps (`SessionTickOpts.Stopped`)
- a second signal kills at once.
- Each pass, REST through `github.RunGH` (stubbed in tests; never a GraphQL search, which hits RESOURCE_LIMITS_EXCEEDED): `gh search prs --state open`, and merged ones with `--merged-at ">=<max(watch start, now - mergedWindow)>"` (never a moving date window with a result cap, which makes old merges look new)
- per open PR not settled (`github.prSettled`: its search `updatedAt` unchanged and its checks failing, green with threads counted, or none for `noChecksGrace` since that update; read in full anyway after `PRFullEvery` plus its own `fullStagger`, so PRs read together don't fall due together) (`github.PRDetails`, `github.prWatchParallel` at once) the pull, its head's check runs and statuses, and its reviews (see 1).
  - (1) each reviewer's latest approve, request-changes or dismissal, overruled by GitHub's `reviewDecision`, read with the thread count, through `restrictReview`: REVIEW_REQUIRED is never approved, CHANGES_REQUESTED is changes requested
    - with none, the base requiring no review, the latest reviews stand, and one nobody has reviewed is `ReviewNotRequired` (`not_required`): ready when GitHub would merge it (`mergeable`), never `needs_review`. Unread (`Threads` nil) isn't none: it stays `required`
    - an approval counts only on the head, `reviewVerdict`, by its `commit_id`: one on an older commit, which a repo that doesn't dismiss stale reviews keeps as APPROVED, leaves the PR `required` with `StaleBy`, status `StaleApproval` ("approved on an older commit"), and `needs_review` asks again at the new head with `stale_by`
    - `prRead` reads the pull again before calling an approval stale when this read didn't
    - the list's GraphQL lookup reads `headRefOid` and `latestOpinionatedReviews` into `PRInfo.StaleApproval` by the same rule, and the catch-up replay's `reviewAt` judges against the head then
- Checks are failing on any failed run or status, optional or not, so a PR GitHub calls mergeable (UNSTABLE) with a failed check gets no `ready` event, and `needs_review` only when every failing check is optional (`reviewChecks`).
- When a check fails, `github.requiredChecks` (`required.go`, cached `requiredTTL` per repo and base; stubbed in tests) reads the base branch's required checks (see 1) and `requiredState` sets `RequiredChecks` (the verdict over them, a required check not reported yet pending, `none` when the base requires none) and `Optional` (failing, not required)
  - (1) `rules/branches/<base>` and the branch's classic protection summary
    - an unreadable or hidden one is unknown, so every failure counts
- threads are then counted as for a green PR.
- `internal/github/queue.go`: the merge state and queue (`queueFields`, `ghQueue`: `MergeState`, `HasQueue`, `Queued`, `QueueStuck` for an UNMERGEABLE entry, `Dequeued` the reason when the timeline's last push or queue event is a removal that wasn't a merge or by hand) come with `unresolvedThreads`' query and the list's (`queryPRs`), so `WatchedPR.status` and `PRInfo.Status` agree
  - neither queue moves updatedAt, so `refreshQueues` asks about the settled PRs `queueChanges` names, in one GraphQL query per `PRBatch` a full pass (none when there are none)
  - `keepQueue` drops the last answer once the head moves or its checks aren't green
  - `ready()` is false in a queue or dropped from one, and with auto-merge on (`SetToAutoMerge`, "set to auto-merge", waiting: GitHub merges it by itself), so neither gets a `ready` event
  - `PRInfo.ByHand` is the PR without auto-merge or its merge order, which the merge keys and marking judge by, since you can still merge it yourself
- `status()`, so the list, `ccs prs` and triage alike: with only optional failures the PR stands where its required checks put it (`requiredOnly`), `PRRow.OptionalFailing` naming them, so a session waiting on review isn't stalled
- the checks nudge says they're optional.
- `reviewChecks` is the checks' part of `NeedsReview`, `notNeededReason` and `stillNeedsReview`: `Checks` success, or `onlyOptionalFailing` with `RequiredChecks` success (so at least one required check, all passed) and no `Conflicts`
- a base requiring none or unreadable rules stay strict.
- `needs_review` then carries `OptionalFailing` (`reviewOptional`).
- `ready()` still needs every check green.
- Check runs, statuses and reviews are read on every page (`github.ghPaged`, 100 a page, at most `github.ghMaxPages`), so a failing check or an approval past the first 100 counts.
- For a PR whose checks pass (or that has none) and that isn't a draft, `github.unresolvedThreads` counts its unresolved review threads with a small GraphQL query a page, every page (REST doesn't say), into `Threads`, and the unresolved ones whose last comment isn't the operator's (`github.threadSelves`: `--author` and `--self-logins`) into `Unanswered` (thread id to that comment's id)
- not counted (checks not green) or a failed query keeps the last count (`threadsUnknown`), with no events.
- `ready()` needs a counted zero (`threadsClear`)
- `needsReview()` and `notNeededReason` need only none unanswered (`threadsAnswered`), since resolving an answered thread is the reviewer's call
- `needsReview()` is the one test of whether a PR awaits review.
- `status()` puts unanswered threads in needs you and all-answered ones in waiting, by the list's wording (`threadsText`).
- A PR gone from the open search and not in the merged one is asked directly (`github.prEndState`).
- The open search can list a PR for minutes after it merged, so a PR whose pull read in the pass says closed (`dropEnded`, full and quick passes alike) and one the merge order knows has ended (`mergeOrder.ended`: GitHub said so this pass, or depends.json's Ends) end in that pass too, through the same direct ask: `merged` or `closed` once, never again when the merged search catches up
- if GitHub says open after all, the record read in the pass stands.
- Each pass's log line (`logPassSpend`) says where its time went (`passPhases`: the searches, the details with how many PRs were read of those open, and on a catch-up the histories).
- The state (see 1) is diffed and transitions appended to `github.PREventsPath` (`pr-events.jsonl` beside the update log) and printed: `new`, `checks_failing`, `checks_passed`, `conflicts`, `draft` and `ready_for_review` (see 2), `approved` and `changes_requested` (see 3), `threads_unresolved` (`unresolved`, when the count rises), `threads_resolved` (back to 0), `threads_unanswered` (see 4), `ready`, `needs_review` (once per head, `AskedHead`), `merged`, `closed`.
  - (1) `pr-watch.json` beside the settings, atomic, `Updated` its freshness (when the last full pass started) and `Finished` when it ended, read by `github.LoadPRWatchState`
  - (2) converted to draft or back, head moved or not
    - `Draft` is always the pull's answer, never the search's, which can lag with the same updatedAt, and the search's `isDraft` differing from `ListedDraft`, what it said at the last read, makes `prSettled` read the PR
  - (3) `by`: `WatchedPR.ReviewBy`, when `Review` changes to either, whatever the checks say, so a follower of the events needs no PR subscription of its own to hear a verdict
  - (4) `count`, `threads`, when `github.newReplies`: a thread new to `Unanswered` or with a new last comment
- No state (or another author) seeds: record everything, emit only `watch_started`.
- Another owner set (`reowned`) seeds only the PRs in repos the old set didn't cover (`joined`, through `ownersCover`: open ones recorded as a first pass records them, merged ones with no `merged`), forgets those the new set doesn't cover without an event, diffs the rest as usual, and emits `watch_started` naming both sets
- a quick pass refuses either.
- Blank search rows are dropped
- mergeability `unknown` keeps the last answer
- a PR whose details fail keeps its last state and emits nothing (activity log)
- a failed search changes nothing.
- Merged and closed PRs stay `github.mergedKeep` (7 days), longer than the search looks back `needs_review` is emitted only after `github.stillNeedsReview` asks GitHub again (`github.ReviewRecheck`, `github.PRDetails`), and sets `watchedPR.Awaiting`
- `notNeeded` emits `review_not_needed` with `github.notNeededReason` when an awaiting PR stops awaiting (also just before merged/closed).
- The first run emits `needs_review` for PRs already awaiting.
- State version 2 (`github.PRWatchVersion`) keeps Awaiting
- older state is migrated quietly (asked at its current head and still waiting = awaiting).
- `--review`, its old flags and `ccs review` are gone and exit 2 with `github.ReviewMoved` (the two-slack plugin's consumer posts review requests)
- docs/prs.md documents the two review events as the stable consumer interface (its "Review events: a stable interface" section).

## ccs watch --streams

- `ccs watch --streams` (`internal/github/streams.go`, opt-in, or the default with `"watch_streams": true` in settings.json (see 1): a `Streamer` holds one subscription per open PR (see 2), made, renewed (see 3) and deleted through `ghCall` (`gh api event-subscriptions`), each read as server-sent events (`readSSE`, an event's data at most `streamMaxData`) by Go's HTTP client (`streamClient`: no redirects, HTTP/2 pings) with gh's token (`streamToken`, `gh auth token`; `tokenFor` asks again once per refused token), sent only to `streamHost`.
  - (1) `state.WatchStreams`, kept by `foreignSettings`
    - GitHub Event Streams are a public preview not every account has
  - (2) `streamPicks`: checks running, then newest updated, drafts then PRs with commit statuses last, benched ones never
    - at most `--streams-max`, `DefaultStreamsMax` 80 of GitHub's 100 per token
  - (3) from `streamRenewBefore` plus up to `streamRenewSpread` before the 24h expiry, at most `streamRenewPerSync` a `Sync`, delete then make, since GitHub hands back the same one
    - one handed back that existed before the POST, `streamSharedSlack`, is another consumer's (`streamSub.shared`): streamed, never deleted, recorded or renewed
- The invariant: a stream only makes ccs read a PR sooner.
- `Streamer.streamed(url, FullAt)` is true only while the PR's stream has been open since its last full read (`openSince`), so a PR whose stream dropped (GitHub replays nothing) is polled as without --streams until it's read again
- opening a stream reads nothing.
- An event marks its PR dirty, and again `streamFollowUp` (30s) later
- `waitStreams` gathers them over `StreamDebounce` and, as `streamPace` allows (see 1), runs a quick pass (see 2), then `afterPass`, so events and nudges are a full pass's.
  - (1) no sooner than `streamQuickGap`, 20s, after the last stream pass ended
    - never while core is backed off, `limitedUntil`, re-read every `streamLimitRecheck`
    - events meanwhile stay dirty and join the next one, and dirty PRs left at a full pass are read after it without a new event, `hasDirty`
  - (2) `watchPass` with `passOpts.quick`: no searches, `quickOpen` from the state (`searchView`), only the dirty PRs read, and of each only the parts its events named (see a), `dropEnded` sends one the read finds closed through the ending loop and gives the rest the pull's `UpdatedAt` so the next search doesn't read them again, `Updated` left at the last full pass (see b), the needs_review recheck only for PRs it read, and `mergeOrder.unread` so a prerequisite open only in the saved state is asked about, never trusted as open
    - (a) `eventParts`, `readParts`, `passOpts.parts`, `prRead` from its last record: a check suite the checks, a review the pull and reviews, a state change or conflict the pull, a new head or anything unknown everything
      - a pull read showing a new head reads its checks too, and checks or reviews read count the threads (and so read the reviews) when `threadsCountable`
      - only a full read moves `FullAt`, so the full read every `StreamFullEvery` (30m) is the reconciliation
    - (b) a stream pass becomes a catch-up full pass only when no full pass has started for `CatchUpAfter` by the wall clock, `streamPace.catchUpGap`, so full passes that fail on time never turn every event into a full pass
- A failed read clears the PR's `FullAt`, so the next pass reads it.
- `prSettled(..., streamed)`: a streamed PR with no commit statuses (`HasStatuses`) is read in full every `StreamFullEvery` (1h) plus its `fullStagger`, and pending checks count as settled.
- Stream opens wait out the shared core backoff (`limitedUntil`)
- `github.stream.end` says `reconnect` (opened again within `streamReconnectSpread`) or `subscription_ended` (made again at the next `Sync`)
- other drops back off with jitter, reset after `streamStable` up
- more than `streamMaxDrops` errors GitHub answered with in `streamDropWindow`, or a 403 on the stream, benches the PR for `streamBench` (the breaker, `streamDrops`)
- a lost connection (`connectionLost`: DNS, the dial, TLS, a reset, no heartbeat for `streamIdle`) never does, since every stream shares one host: it is opened again, `streamLostWait` later once more than `streamMaxDrops` opened streams were lost in the window.
- `lostStreams` logs streams lost together in one line, and one when the last is open again.
- On subscribing, a rate limit stops that `Sync`, "not enabled" turns streams off for the run (`Streamer.Off`, and the next `Sync` ends what it holds), a 422 limit pauses new subscriptions `streamLimitWait`, any other failure leaves that PR polled.
- Subscriptions, and any whose delete failed (`undead`, tried again each `Sync`), are recorded in `pr-streams.json` beside the settings as each is made, and deleted by `Close` (on exit; the first SIGINT/SIGTERM/SIGHUP stops the loop and a second kills it; deletes run `prWatchParallel` at once within `streamCloseWait`, the rest recorded) or by the next run.
- Each pass logs what was spent since the last line (`callcount.go`: `countCall` in `ghCall`, `countNotModified` in `ghGet`, `countStreamOpen`; `logPassSpend`).
- Tests stub `streamHost`, `streamClient`, `streamToken` and serve streams from an httptest TLS server

## When ccs watch ran

- `internal/github/watchruns.go` - when ccs watch ran (`watch-runs.json` beside the settings: `recordWatchRun`, each run's start and a beat a minute, never `--once`), so a gap in the watch (`WatchRuns.Unwatched`) can be told from a quiet spell
- a Mac asleep during a run is no gap.
- `EventsSince` is the reader of the events file's end

## Status line files

- Status line files (`internal/github/statusline.go`): after each successful pass (`afterPass`) `github.WriteStatusLines` writes every Claude Code session's claimed open PRs from the saved state and claims (no network, no liveness check) to `StatusLineDir` (`os.TempDir`, the status line script's `${TMPDIR:-/tmp}`) as `claude-statusline-prs-<session id>`, `<bucket> <url>` lines sorted by bucket (`statusBucket`: 0 ready, 1 waiting, 2 checks running, 3 needs you, 4 draft), the script's own cache format
- removes files of sessions with none (never the script's `.tmp`), rewrites only on change, 0600 through a temp file, then the sentinel `claude-statusline-prs.ccs` (unix seconds), which tells the script ccs keeps them.
- `ClaimAs` rewrites its session's file (`logStatusLines`, failures logged only).
- Tests point `StatusLineDir` at a temp folder in every `TestMain`

## Nudges, in short

- `ccs watch`'s nudges (in `internal/github`): the live sessions that claimed a PR are told of its failing checks, conflicts and new unresolved threads (`github.NudgeTick`, `nudges.json`)

## Nudges

- `github.NudgeTick()` / `github.nudgeReasons()` / `github.nudgeText()` / `github.SendNudge` - after each successful pass (`github.afterPass`; `--no-nudge` turns it off): for each claimed open non-draft PR in the watcher's state, each owner `github.claimLive` says is running gets one message naming what's wrong: `threads` when `Unanswered` has a thread or reviewer comment it wasn't told of (see 1), `checks` (failing names), `conflicts`.
  - (1) `nudgeSent.Told`, kept across heads, so a push or an answered but unresolved thread never repeats it
- `github.nudgeSent` per `github.nudgeKey` (PR and session) remembers the head and what was told at it
- a new head starts afresh, a record of a PR no longer open is dropped
- `nudges.json` beside the settings, under a flock and a unique temp file (`github.withNudgeState`).
- `github.SendNudge` checks the pid still runs that session (`sessions.ReadSessionFile`), then `sessions.SendEnvelope` with `github.nudgeSender` (`ccs watch`) and `github.NudgeNote` (an automatic notice, not the user: never `ccsSender`/`transcript.CcsNote`) and no return address, since the watcher serves no receipts
- no typing fallback.
- A Codex owner gets it through `codex queue`
- Codex PR events, claim transfers, actions and nudges keep an inbox entry from dispatch through confirmation. Check for the exact input or an explicit inbox read before closing the recipient. A definite rejection releases the hold and leaves retries to the sender.
- an agy owner, which nothing reaches without typing, gets it in its `read_messages` inbox through `github.AgyInbox` (`agyInbox`; set by `internal/mcp`'s `init` to `keepNotice`, which appends an unpushed message from `ccs watch` to messages.json; nil in `internal/github`'s tests is an error), as do claim notices (`SendClaimNotice`, from `ccs claim`).
- ccs never types a notice into agy. A definite failure emits `nudge_failed` and the next pass retries it.
- A Codex timeout emits `nudge_unconfirmed`. `nudgeSent.Pending` stores the retry time and a fingerprint of the head, unanswered comments and text. A fresh matching input in that thread cancels the retry.
- a success emits `nudged`.
- Tests stub `github.SendNudge` and `github.LiveByPID`

Before reserving a PR nudge to Claude, `NudgeTick` checks the last MiB of the
session transcript for a usage pause. A skipped nudge remains eligible on
the next pass. A missing transcript leaves ordinary delivery unchanged.

### PRs put aside

`internal/github/aside.go` keeps `pr-aside.json` beside settings. Each mark
records its identity, head, readiness and latest other human activity.
`state.UpdateRecord` locks read, comparison and replacement together.
A complete PR page or full watcher pass can establish missing data. A
later human comment, inline reply or review, a different head, or a switch
to ready removes the mark. A confirmed close or merge forgets it.
A failed read or partial watcher pass cannot wake it. On a successful
pass, a known head change or confirmed readiness stands on its own.
For human activity, a full window of the newest entries is enough even
when older entries exist. A shorter response than requested cannot
establish new activity.

After saving its results, the watcher reads activity separately for each
marked PR it fully checked. This adds one GraphQL request per such PR
(one point in a dry run). The normal thread and REST review reads, their
failure handling and the lean and heavy batches stay unchanged. The query
reads the newest 100 comments, 100 reviews and 100 threads with the last
20 replies each. Replies outside that window can go unseen.

A fresh shared fetch and direct lookups outside watcher coverage also
check head and readiness without extra requests. Readiness respects merge
dependencies and is recorded again when a PR stops being ready. A new
transition to ready then clears the mark. The first activity read compares
with the second the mark was made, so a later comment is never absorbed
into a missing baseline. Every read compares against the mark under lock.
