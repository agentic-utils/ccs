---
title: PRs: lookups, status and GitHub's limits
read_before: changing internal/github/, any call to GitHub, or how a PR's status is decided
---

# PRs: lookups, status and GitHub's limits

## The package, rate limits and ETags

- `internal/github` - the user's PRs: lookups and status groups (`FetchPRs`, `QueryPRs`, `PRInfo`), the PRs each session touched (`PRsOf`), `ccs watch` (`RunWatch`, `WatchPass`, `PRWatchState`, events in `PREventsPath`), the owner registry (`ccs claim`, `ccs prs`: `RunClaim`, `RunPRs`) and nudges (`NudgeTick`).
- Every gh call it makes goes through `ghCall` (`ratelimit.go`), never `RunGH` directly
  - once GitHub refuses one for the rate limit (see 1), the resource (`ghResource`: core, search, graphql) is backed off (`refusedAfter`) until the reset `gh api rate_limit` gives only when that resource's allowance is spent (`allowance.spent`: `limitSpent`, a hundredth or less, left) (see 2)
  - else it is a secondary limit (see 3): `limitFallback` (a minute) doubled for each refusal in a row (`secondaryWait`: 1, 2, 4, 8, 16, then `secondaryMax`, 30 minutes), or the answer's Retry-After when `ghGet`'s `-i` headers carry one (`retryAfterHeader`, capped at `secondaryMax`).
  - (1) `refusalOf`: gh's error, or a `gh api -i` answer's 429, or 403 whose message names a limit
  - (2) for graphql read from the X-RateLimit headers of a dry-run GraphQL answer, `graphqlAllowance`, since `/rate_limit`'s graphql line lags the counter GitHub enforces
    - GraphQL has two counters with their own resets and GitHub answers from either, so a refusal is probed up to `limitProbes` (3) times for a spent one, and `stillSpent` drops a GraphQL backoff only on a reading with its own reset, `sameReset`
  - (3) GitHub naming it, `secondaryText`: "secondary rate limit" or "abuse detection", which is never probed
    - allowance left
    - or no answer
- The run (`limitStrike`) is counted in `gh-limit.json` under a flock (`withGHLimits`, `gh-limit.json.lock`), so every process shares it
- a refusal while another process's backoff from the run still stands counts once (`noteSecondary`), and an answered `ghCall` (a 304 included) ends it (`noteAnswered`), as does a refusal over `strikeForget` (an hour) after the last.
- A secondary backoff is never checked against rate_limit, which shows allowance left all through one.
- A recorded time beyond `limitMax` is ignored, and since rate_limit's answer isn't always the same counter, an hourly backoff longer than `limitFallback` is checked again at most every `limitRecheck` per process (`stillSpent`) and dropped for every process when allowance is left.
- Each backoff is logged once to the activity log with its length, what GitHub said and why that long (`refusedAfter`).
- `QueryPRs` honours it too, recognising a refusal from the answer's top-level message or a `RATE_LIMITED` error (`graphqlRefusal`), never the data, where a PR title could say anything
- the TUI shows a PR it couldn't look up as `GitHub rate-limited until HH:MM` (`limited until HH:MM` in rows and the preview; `prWhy`, `model.prLimit`), never "checking…", and one looked up before keeps its last status, recorded in `gh-limit.json` beside the settings so every ccs process waits, and later calls fail at once with `RateLimitedError`.
- REST GETs (`ghJSON`) go through `ghGet` (`etag.go`): `gh api <path> -i` with `If-None-Match` from the answer saved for that path in `gh-etags/` beside the settings (`etagEntry`, one file a path, shared by every process), so an unchanged answer is a free 304 and the saved body is used (see 1)
  - (1) gh exits 1 on a 304 with the headers still on stdout, so `ghGet` reads the status before treating the exit as a failure, and test stubs of a 304 must return that error too
- `splitHTTP` takes output with no status line as all body (the tests' stubs)
- keep the path at `args[1]`, which `ghResource` reads
- `ghGet` drops answers unused for `etagKeep` (3 days), at most every `etagPruneEvery` per process (`prunePeriodically`, `pruneETags`; a 304 touches the file).
- When this machine can't reach GitHub (asleep, in a dark wake, its network down; `offline.go`), `reaching`, inside `ghCall` and `queryPRs`, stops ccs waiting out a deadline per PR: a call whose connection failed (`transportFailed`: past its deadline or never connected, never an answer GitHub gave) asks `Reachable` (a HEAD of api.github.com through Go's client, no token, any status will do).
- If it answers, a read (`isRead`) is made once more, a write never
- if not, an outage goes into `gh-outage.json` beside the settings (`withOutage`: flock), and every ccs process's calls fail at once with `ErrUnreachable` until GitHub answers, tried at most every `offlineRecheck` (15s) between them all, with one real call let through every `offlineTrial` (5m) in case `Reachable` is wrong.
- The process that finds it back logs the outage in one line (`endOutage`: how long, the PRs not read and passes cut short, `noteMissed`)
- a failure that is only the outage is never logged by itself (`logUnlessOut`, which any new line about a failed GitHub call uses).
- A `watchPass` that met one writes nothing, as when stopped, so the next whole pass tells of everything since, and ccs watch makes it as soon as `waitReachable` returns
- the list shows last known statuses (`lastKnown`), as for a rate limit.
- Its `TestMain` points the `state` paths at a temp folder and stubs `Login` and `Reachable` (as do `mcp`'s and `tui`'s)

## A session's PRs and their status

- `prCmd()` / `github.QueryPRs()` / `prInfo.status()` / `prLines()` / `prCell()` - a session's PRs are the `pr-link` records Claude Code writes whenever a gh command in it touches a PR, plus those a `gh pr create` or `gh pr merge` call printed (`transcript.GHPRCall`, `transcript.GHOutputPRs`: the address, or `Merged pull request owner/repo#N`), since Claude Code links none named only through shell variables, as in a loop (see 1).
  - (1) `Conversation.PRs`, github.com addresses only, validated by `transcript.PRURL` since they go into a GraphQL query
- Its subagents' gh output counts too (see 1)
  - (1) `github.subagentPRs`, from `<session>/subagents/` and its `workflows/*/`, read incrementally at most every `github.subagentPRsTTL`, and once none of them was written within `SubagentIdle` only again when the session's transcript grows or its subagents or workflows folder changes
    - each file has its own lock, so `github.WarmPRs` reads every session's at once, `warmWorkers` (8) at a time, alongside the startup scan (over `transcript.FirstLoad.Warm`, its first part's Claude transcripts) and after each background reload, never on the first frame
    - asking every session costs milliseconds with a long history, so only a Tab press does (`nextWaiting`), never the header
- the PRs claimed for the session count too (see 1), so a PR opened before a /clear or restart and claimed again still shows
  - (1) `github.claimedPRs`, `claimedprs.go`: claims.json matched by kind and id through `OwnerOf`/`OwnerKey`, as `ccs prs --claude-session-id` matches, never by name
    - stat'ed at most every `claimedTTL` (5s) and read again only when its mtime or size moves, the same slices handed out meanwhile so `mergedPRs` stays cached
    - a released claim leaves the file, so its PR goes unless the transcript links it
    - tests call `github.ResetClaimedPRs`
- everything goes through `github.PRsOf`, never `conv.PRs` alone (it allocates only when a subagent adds a PR the session doesn't list).
- The TUI turns on `github.BackgroundSubagentPRs`: past the TTL, `PRsOf` answers from the last read and the live tick reads every listed session's subagents off the UI goroutine (`github.WarmPRs`, `warmPRsKey` in `sessions.LiveReads`), since the Tab hint asks every session on every frame and those reads stalled a frame by tens of milliseconds every 10s
- a session never read is still read by `PRsOf`.
- `github.ExpireSubagentPRs` ages every read, for tests.
- A PR only mentioned in other output never counts.
- `prCmd` runs from `Update`.
- The selected session's open PRs are refreshed once each time it's landed on (`prSelected`) and again with each new round while it stays selected, and any not looked up yet are asked about too, in a request of their own (`prSelBusy`, `prSelAsked` stops retries until the next round) that never waits behind a round.
- That request goes through `fetchPRsFresh` (`github.FetchPRsFresh`, `lookupPRsWithin`): a running ccs watch answers only for an open PR it read within `github.LandingFresh` (`WatchedPR.ReadAt`, any read or its end), GitHub for the rest, so a merge the watcher hasn't caught up with shows within a round
- the round itself takes the watcher's records (`fromWatch`).
- Every answer carries when it was read (`PRInfo.Read`: the lookup's time, or the watcher's read), and `applyPRs` never lets an older answer replace a newer (`PRInfo.Older`), whichever source each came from
- `pr-known.json` keeps each answer at that time too.
- Once a minute (`prNext`, after the previous round has drained) a round queues every open or unknown PR and closed PRs due for rechecking of sessions live, active within `prScope` (7 days) or selected, `github.PRBatch` per request (`prQueue`), `prParallel` in flight (`prRound`), each applied as it lands
- each round goes to the activity log as `pr lookups: <trigger> round: N PRs in B requests` (`logRound`, `roundTrigger`: startup, ^R, after a refusal or schedule, `prTrigger`; a one-request scheduled round at most every `roundLogEvery`, 15m; a selection request of `roundLogSelected` PRs or more as `selection`)
- Merged PRs are asked once. Closed PRs may reopen and are checked again after `EndCheckEvery` (10 minutes). Selected URLs are removed from queued batches.
- A PR GitHub returns null for is `GONE` ("not found"), never left "checking…"
- without gh it says it needs gh.
- The fetch (`github.FetchPRs`, `lookupPRs` in `watchinfo.go`) takes each PR from the first of these that has it:
  - first from ccs watch's state while a watcher runs and its last full pass is under `watchStuck` (`limitMax`) old (see 1)
  - then, for what that doesn't hold, from ccs prs's shared fetch (`prs-fetch.json`, `fromFetchWithin`, `cachedFetch`) while under `prsFresh` old (it also replaces a behind watcher's older record)
  - then from an answer any ccs process kept in `pr-known.json` under `knownShare` (1m) old, or closed within `EndCheckEvery`, or merged whatever its age (`fromKnownWithin`; every source honours the landing's `LandingFresh`)
  - so several lists share each minute's lookups instead of each asking (`TestSharedLookupsCutGitHubCalls` measures it; `shareLookups` off is the old order)
  - GitHub is asked only about the rest (`queryPRs` counts each request in callcount.go)
  - (1) `fromWatch`, `watchedInfo`: `PRInfo.watched`, so `Status` is the watcher's verdict
    - older than `watchServeFresh` (15m), a watcher held back by a rate limit, each marked `AsOf` its last read, so recovering from a refusal never asks GitHub about the PRs it holds
- the same order is every PR reader's: `ccs prs` drops a claim already known merged without `EndState`, and triage's `OpenPRsByOwner` reads the shared fetch when it is newer than the watcher's state
- every answer is kept as the PR's last known status in `pr-known.json` beside the settings (see 1), so a restart asks nothing about merged and recently closed PRs and shows open ones as they were until their lookup lands
  - (1) `keepKnownPRs`, rewritten unchanged after `knownRefresh`, 20s, so its time stays fresh enough to share
    - `readKnownPRs` also takes the merged and closed PRs v0.257.5 kept in `pr-final.json` that it lacks
    - rewritten unchanged only after `knownRefresh`
    - `KnownPRs`, loaded at startup, kept `knownKeep`
- while GitHub rate-limits the lookups, a PR it didn't answer gets the newer of that and ccs watch's record, however old (`lastKnown`), marked `PRInfo.AsOf`, which `prWhy` shows as `· as of 15:04` (`asOfText`): a rate limit never hides a status ccs knew.
- `github.QueryPRs` asks about `github.PRBatch` PRs per `gh api graphql` call (aliased fields), in two steps: a lean query without each thread's last comment (which priced a batch of 40 at 41 points; lean is 1), then only the PRs with an unresolved thread again with it (`queryPRs(…, true)`; a PR whose second query fails is left out) and reads the data even when gh exits non-zero over a missing PR.
- "Ready to merge" is GitHub's `mergeStateStatus` CLEAN/HAS_HOOKS/UNSTABLE on an open non-draft PR with no failed check its base requires and a `reviewDecision` that isn't REVIEW_REQUIRED or CHANGES_REQUESTED (`reviewStands`) (UNSTABLE says "optional checks running" while the rollup is pending)
- `status()` groups the rest: needs you (see 1)
  - (1) conflicts, checks failing, named: the rollup's contexts, check runs whose conclusion `github.failedCheck` counts and commit statuses in FAILURE/ERROR, at most three then +N
    - when every failing check is optional (`PRInfo.OptionalFailing`: the watcher's `onlyOptionalFailing`, else `isRequired` on each context, else UNSTABLE), the PR stands where its required checks put it and `withOptional` names every one after it: `review required; optional checks failing: lint, size`
    - compare statuses through `StatusBase`, which takes those names off. `ShortStatus` leaves them to `OptionalNote`, which rows, `ccs prs`' table and needs-you lines add
    - unanswered review threads, after conflicts and failing checks but before any ready case (see a)
      - (a) `Unresolved` and `Unanswered`, from `reviewThreads(first:100)` with each thread's last comment author and `viewer{login}` in the same batch query
        - unanswered means the last comment isn't the operator's, `answeredBy` over `operatorLogins`: the viewer, `threadSelves`, and the `--self-logins` ccs watch saved as `PRWatchState.SelfLogins`, the watcher's own test
        - `threadsText`: `2 unanswered threads`, `3 unresolved, 1 unanswered`
    - unresolved threads all answered wait on the reviewer (`3 unresolved threads, all answered`, after blocked, changes requested and behind), never ✓ while one is open
    - with more threads than that and none of those unanswered, `ThreadsUnread` keeps it waiting, never ready
- changes requested, behind, a merge queue that can't merge it or dropped it), waiting (checks running, review required, queued to merge, draft, unknown), then merged, closed.
- The PRS column counts them by group (`prMark`, `prGroup`: `✓` ready, `✗` needs you, `◷` waiting, `◇` draft, counted apart from waiting (`prDraft`), `+` merged (never a circle, which would read as a session's state); closed and not found left out; every count has its glyph, and `legendLines` explains them at the bottom of ? help), in GitHub's colours: green ready, amber waiting, grey draft or not looked up yet, red to fix or closed, purple merged
- before the counts, a running session that its own open todos keep from closing (any close refused with `sessions.OpenTodosError`, the reaper's `reapBlock`; its children's todos don't hold it) shows `☐ N` in the summary's `todoColour` (`keptOpenCell`, joined to the counts by `greyRow` on the sidebar's grey row)
- the preview header, ^O and the children's groups list them in `github.OrderRank`'s order (`sortPRs`, stable: ready, needs you, review required, the rest waiting, drafts, merged, closed; `ccs prs` uses the same within waiting, after needs you and ready, `rowRank`) (at most `github.MaxPRLines`) and one line counting merged/closed
- ^O's PRs tab lists all of them (`prLinks`), and its artifacts tab the session's artifacts (`artifactLinks`).
- A parent's children's PRs (see 1) are never listed in its header: with the details shown, `childPRLine` adds one dim line counting them by group as the PRS column does (`prCountText`), with those not looked up yet counted apart, `children: ✓2 ✗1 ◷3 · ^O all`
  - (1) `childPRs`: every session below it in the launch records as the list resolved them, `descendantIDs` over `launchKids`, which `launchParents` turns round from `launchRes`
    - grouped by the child's name, a /clear'd session with its newest, the most recently active first
    - each PR once, under the newest child that touched it, none the parent lists itself
- ^O lists them after its own PRs, under a heading a child, whose name the filter finds them by.
- The list row's PR cell stays the session's own.
- Selecting the parent asks about its children's PRs not looked up yet in its own request (after its own PRs, within one `github.PRBatch`), and each round adds the selected session's children's open PRs, so nothing else is asked of GitHub.
- No gh on PATH: `fetchPRs` is nil and nothing is looked up

## ccs prs output

- `ccs prs` output (`internal/github/prtable.go`): `textFor` prints `Table` (columns, or two lines a PR when the title would get under `tableTitleMin`) when stdout is a terminal (`terminalWidth`, stubbed in tests; not `TERM=dumb`), colours stripped under `NO_COLOR`, else `Text`, whole and with no escape codes, which scripts read.
- `oncePerPR` lists a PR held under two addresses (`SamePR`) once, before the session filters, in both and `--json`, never `--statusline`: the record `readLater` says is ahead (GitHub's `UpdatedAt`, then the last full read, since the watcher's search only gives a repo's current address) with both records' owners.
- ^G does its own (`boardRepeats`), keeping both rows findable

## list_prs with a tree

- MCP `list_prs` with `tree` (`internal/mcp/prtree.go`, `prTreeCall`, `treePRs`): `ccs prs --json`'s rows (`--merged` with `merged`; `runPRs`, stubbed in tests) kept to the PRs the session (`session` by name, else the caller; every session with its name) and every session below it touched, by `github.PRsOf` over `sessions.ResolveParents` of the loaded transcripts, as the preview counts them
- each row gains `touched_by`, the tree's sessions that touched it, root first.
- Without `tree` it reads no transcripts.
- The PRs a renamed repo holds under another address count too (`touchedBy`, `github.SamePR` with the watcher's creation times)

## prs.go

- `prs.go` - the PR lookup rounds (`prCmd`, `applyPRs`), the PRS column and the preview's PR lines
- finding and looking up the PRs is `internal/github`.
- A parent's children's PRs (see 1) walk every session below it, so they're kept in `m.kidPRs` (`childPRCache`, `childPRsFor`) and walked again only when `listGen`, `gen`, `launchGen` (moved whenever `launchParents` works `launchKids` out again) or `github.PRsGen` (moved when a session's subagent or claimed PRs change) does, and sorted and counted again only when `prsGen` (`applyPRs`) does: a frame or an Update never walks the tree.
  - (1) `childPRs`, `childPRURLs`, `childPRLine`: the preview's `children:` line, ^O and the selected session's lookups
- A test that sets `m.prs` by hand bumps `m.prsGen`.
- `TestBigTreeFrameDoesNotWalkTree` and `TestBigTreeUpdateDoesNotWalkTree` hold a selected orchestrator's frames and Updates to a leaf's prsOf calls
- the `BenchmarkBigTree*` benchmarks in `tree_perf_test.go` time frames, Updates and selection over a 201-session tree
