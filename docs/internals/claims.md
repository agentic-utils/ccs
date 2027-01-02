---
title: PR and thread owners, merge order
read_before: changing ccs claim, ccs depends, or who opened and merged a PR
---

# PR and thread owners, merge order

## PR owners

- PR owner registry (in `internal/github`): `ccs claim <PR>` (see 1) and `ccs prs` (no `--author`: the saved watcher state's author and owner, else `github.defaultAuthor` with every owner; `--statusline` never asks gh) (see 2).
  - (1) `github.Claim`: the calling session is the first ancestor process that `github.LiveByPID` (from `sessions.ScanSessions`) knows, recorded as a `github.PRClaim` with its id, name, pid and `procStart`
    - `github.ClaimsFile` in `github.ClaimsPath`, `claims.json` beside the settings, read-modify-write under a flock (`github.WithClaims`) and saved through a unique temp file
    - one owner per PR and per Slack thread (`claimowner.go`, `settleClaim`): a claim on one another running session owns (`oldestLive`) is refused naming it, unless the claimer is that owner's parent or any ancestor in launch-parents.json (`sessions.IsAncestor`, by name or id) or passes `--take` (`claim_pr`'s `take`), when the claim moves and the old owner is sent an automatic notice (see a) and the `claimed` event carries `taken_from`
      - (a) `noticeTaken`, `SendClaimNotice`: `SendEnvelope` with `claimSender` "ccs claim" and `ClaimNote`, no reply address, never typed
        - Codex through `CodexQueue`, agy its `read_messages` inbox through `agyInbox`
        - stubbed in every `TestMain`
    - a claim whose session isn't running is replaced quietly
    - a refusal is set inside the locked closure and returned after it (`refused`), since `WithClaims` returns only its own error
    - `claimOpeners` claims only what no running session owns, replacing dead claims
    - a claims file from before this with several live claims on one target keeps the oldest live one on read (`soleOwner`: `ccs prs`'s prune and `pruneThreads`, logged once by `logExtraOwners` when the locked prune saves; `ownersOf` returns at most one)
    - a handover close moves a closed session's claims to its parent (`github.MoveClaims`)
    - `Notify` is reserved for opting in to failure messages
  - (2) `github.PRsList`: ccs watch's state when under `github.prsFresh` old or while a `ccs watch` runs (`github.PRWatchRunning`: the pid in its lock file is alive; never probing the lock) and its state is under `github.watchTrust` old, never older than `prs-fetch.json`'s answer, else `github.sharedFetch`: one REST pass (`github.FetchOpenPRs` through the watcher's `github.searchPRs`/`github.prDetailsAll`) per `github.prsFresh` across every ccs process, tried under a non-blocking flock and recorded with its answer in `prs-fetch.json` beside the settings, the rest using the last answer, else the stale state
    - `watchedPR.status` groups by the list's rules, a failed check of any kind needing you
    - rows flag `unowned`
    - every read drops claims whose session isn't running in the same process (`github.claimLive`, against `github.LiveAmong`: only the claimants' pids, `sessions.LiveAmong`, never a full process listing, since every session's status line runs it) or whose PR ended (the state, or `github.EndState` online)
    - `--statusline` is offline, counts only
    - `--offline` (MCP `list_prs` `offline`) is the list from saved state alone, never asking gh, empty with none saved, `(stale)` past `github.prsFresh`
- MCP `list_prs` is `ccs prs --json` `--claude-session-id` / `--codex-session-id` (`ownedBy`) keep one session's PRs, matched by id (a Codex claim's thread) and kind, never by name
- with `--statusline` it prints `sessionLine` (`PRs ✓1 ✗1 2`).
- `--json` rows carry `owners_detail` (`github.OwnerOf`: name, kind, session id) beside the `owners` names.

## Slack thread owners

- Slack thread owners (`internal/github/threads.go`): `ccs claim slack:<channel id>/<thread ts>` (or a Slack permalink, its `thread_ts` when it links a reply; `ParseThread`, `IsThreadRef`) goes through `ClaimAs` to `claimThread`, kept in `ClaimsFile.Threads` beside the PR claims under the same lock, with a PR claim's rules (one owner, `settleClaim`; `--release` drops it) but no events, no status line and no `Released` (ccs watch never claims a thread).
- A thread never ends, so a claim goes only when its session stops: `Claims` (`ccs claims [--threads] [--json]`, MCP `list_claims`) lists every claim with a live owner, threads then PRs, from claims.json alone (never GitHub; a PR's own pruning stays with `ccs prs`), and `pruneThreads` drops the dead thread claims, judging only the pids it asked `LiveAmong` about, so a claim made meanwhile stays.
- `OwnersOfTarget` (`ccs claims <PR or thread>`, `list_claims` with `target`) is who owns one (`ClaimRow`: owners and owners_detail, at most one).
- `MoveClaims` moves thread claims too (`moveThreads`).
- `claim_pr` takes a thread in `pr` or `thread`

## Claims across a restart

- A listing prunes only unchanged claim sets from its process scan. Restart keeps the saved claims until their replacement is on disk under the same lock.
- Claims across a restart (`internal/github/carry.go`): a claim is alive only in the process that made it (`claimLive`), so `stopAndResume` calls `sessions.HoldClaims` before the stop (see 1) and `sessions.CarryClaims` once resumed, which rewrites each with the new pid and start for the same session id only, never over one another running session holds by then, and never while the old process still runs (`DropHeldClaims` when it couldn't be stopped).
  - (1) the PR and thread claims of that session id and pid, copied to `restart-claims.json` beside the settings, changed only under the claims lock
- A resume still at a question in its tab gets them later: `claimOpeners`, `afterPass` and `ClaimAs` carry whatever is held (`heldClaimsKeep`, 24h), and `claimOpeners` leaves a held PR alone for `heldClaimsGuard` (10m) rather than claim it for its opener.
- All three are set by the github package's `init`, nil in `internal/sessions`' tests

## Merge order: ccs depends

- Merge order (`internal/github/depends.go`): `ccs depends <PR> --after <PR>...` (`RunDepends`, `Depend`; `--drop` `Undepend`; no arguments lists, `DependsList`, `--json`) records in `depends.json` beside the settings (`DependsFile`, `WithDepends`: flock, unique temp file) that a PR must not merge before others have
- a PR is its address, `owner/repo#N`, or `repo#N` when the PRs ccs knows have one repo of that name (`resolvePR`)
- a PR waiting for itself or a circle is refused (`dependsOn`).
- A prerequisite can also be a commit or a PR reaching a branch (`dependref.go`, `resolveAfter`): `owner/repo@<sha>[:<branch>]` (see 1) stored as `owner/repo@<sha>:<branch>` (`commitRef`), and `<PR>@<branch>` stored as `<PR address>@<branch>` (`prOnBranch`; `basePR` is its PR, for `dependsOn` and the self-wait check).
  - (1) or `repo@<sha>`, `knownOwners`, or the commit's address
    - no branch is the repo's `defaultBranch`, asked when declared
    - `commitWait` refuses a commit `CommitOnBranch` can't compare
- They live in `After` beside PR addresses and go everywhere a PR does through `prereqEnd` (`RefEnd` for them, `PREnd` for PRs; used by `mergeOrder.ask`, `listBlocked` and `settle`): `CommitOnBranch` (GitHub's compare `branch...sha?per_page=1` through `ghJSON`, so ETag-cached; `behind` or `identical` is on it) gives "merged" (final, kept in `Ends`) or "open"
- a `<PR>@<branch>` is the PR's state from `prMerge` (`merge_commit_sha`), "merged" only once that commit is on the branch
- never a time, so `merged_early` never faults one.
- `PRName` gives them short names (`refName`: `repo@abc1234 on main`, `repo#N on main`).
- Tests stub `CommitOnBranch`, `prMerge` and `defaultBranch`.
- Addresses are stored in one spelling (`resolvePR` drops a number's leading zeros).
- Each pass, `WatchPass` sets an open PR's `BlockedBy` to its prerequisites that haven't merged (see 1), also for a PR whose details couldn't be read (a copy of its last state) and one skipped as unchanged.
  - (1) `mergeOrder.unmet`: this pass's searches, what the state knew, else `PREnd`, stubbed in tests, asked once a pass for a PR neither settles: one the watch doesn't cover, or one the state has open that the open search no longer lists, since the merged search lags
    - not knowing counts as not merged
- `ready()` is false while blocked, so `ready` waits
- `orderEvents`: `blocked` and `unblocked` as that changes, `blocked_automerge` when GitHub would merge a blocked PR by itself (`AutoMerge`, the pull's `auto_merge`), which the otherwise quiet first pass says too, since no later pass would see it change
- `merged_early` after `merged` when it merged before a prerequisite (`mergeOrder.early`: not merged, or merged later by merge time)
- all carry `after` (`unblocked`: what it waited for).
- `status()` shows `blocked: after repo#N` (waiting), or needs you when auto-merge is on
- `ccs prs` applies the declarations as they are now on both its paths (`listBlocked`: the state's merges, the watcher's own answer for a prerequisite it doesn't list when it has judged the declaration, else `PREnd` when online), so one made a moment ago already holds its PR
- rows carry `blocked_by`.
- The list's own status (`PRInfo.Status`, GitHub's answer) gets `BlockedBy` from `BlockedNow` as each lookup lands, so a waiting PR is never drawn ready.
- The owner is nudged once per head with reason `blocked` and how to turn auto-merge off.
- What GitHub said of a named PR is kept in the file's `Ends` (`PREndRec`: merged is final, open or closed trusted for `endRecheck`, 30m), so `mergeOrder` (seeded with those merges, its own answers in `learned`), `listBlocked` and the listing never ask about a merge twice.
- Only after the pass's events are written and its state saved, `settleDepends` (see 1) asks about at most `dependsLookups` (20) PRs neither settles, oldest answer first (`unsettled`), saves the answers and drops each record whose PR merged or closed, or whose waits have all merged with no dropped wait untold (`settledRecord`), the watch's PRs or not (another author's, another owner's, one older than `mergedKeep`), and answers no record names.
  - (1) `settle`, `endView`: the state first for a record's own PR, since merged_early needs the record of a PR the watch has open, a known merge first for a prerequisite
- The listing (`DependsList`) judges the same way, with the same bound: rows of ended PRs are left out, `waiting` is only what isn't known merged, `unchecked` what GitHub hasn't been asked about yet
- it prunes too only when no ccs watch runs (`PRWatchRunning`).
- A prerequisite closed without merging (`mergeOrder.closed`: the state has it closed, or `PREnd` says so) is forgotten before the pass judges its open PRs, only once `PREnd` says this pass it is closed (`closedNow`; the saved state may be stale), by `mergeOrder.dropClosed`: under `WithDepends` it moves those waits from `After` to `PRDepend.Dropped` in the file as it is then, and the pass adopts that file, so a declaration made meanwhile holds.
- `dependency_dropped` per waiting open PR with anything in `Dropped`, `after` those PRs, `reason` `ClosedReason`, then `unblocked` if nothing else holds it
- `clearDropped` empties `Dropped` (and a record left with nothing) only after the events are written and the state saved, so a pass that dies between says it again rather than never.
- If the first write fails, the wait stays in `BlockedBy` with the closed ones in `ClosedAfter` (`mergeOrder.closedAfter`): `waits_on_closed` when one is new to it, `blocked` only when an open prerequisite starts holding it (its `after` and `blocked_automerge`'s are the open ones) and `unblocked` only when nothing is left, `status()` and `PRInfo.Status` say `waits on a closed PR: …` via `blockedText` (never plain blocked), and auto-merge warnings (`blocked_automerge`, the `blocked` nudge, needs you) use only the open ones (`openBlocked`).
- `listBlocked` and `BlockedNow` return the closed ones too (the state's closed, the watcher's `ClosedAfter`, `PREnd`), so `ccs prs` rows carry `waits_on_closed` and `ccs depends` rows `closed`.
- ccs refuses no merge.

## Who opened and merged each PR

- Who opened and merged each PR (`internal/github/local.go`): everything on GitHub is the one user, so `ccs watch` reads it from the sessions' transcripts.
- `github.LocalActs` (`scanLocalActs`, stubbed by pointing `transcript.GetProjectsDir` at a temp folder) reads the transcripts written within `localLookback` (48h), subagents' as their session's, incrementally (see 1) into `ghAct`s: each `gh pr create` (its PR is the address its output printed) and `gh pr merge` (see 2).
  - (1) `localCache`, `localFile.read`: only lines with `gh pr `, an awaited `tool_result`, `pr-link`, `custom-title`, a Write or Edit whose text runs a create (`ghCreateCall`, argument lists too), or, once the session has such a script, any Bash call
  - (2) `ghActs` reads the command, only where `commandWords` says gh is the command itself, never inside quotes, a comment or a here-document, so a grep for the words merged nothing: an address, a number with `--repo`, a bare number, or nothing, `Bare`
    - gh prints nothing for a merge outside a terminal, so its output is never the evidence
- Only a call that came back without an error counts (`ghAct.done`).
- `opener`: the session whose create opened the PR within `localSlack` of GitHub's `createdAt`.
- Sure evidence wins: the PR Claude Code recorded the call creating (`ghAct.Created`, `createdPR`: the result line's `toolUseResult.gitOperation.pr` with action `created`), or the address a plain create printed.
- A create beside another gh command in one Bash call (`Mixed`, `ghOtherCmd`) takes no printed address, since the output may be the other's.
- A Bash call that runs a script the session wrote with Write or Edit whose text runs gh pr create (`localFile.scripts`, `runsFile`: its path, or its file name standing alone; `ghAct.Script`) is a create whose printed addresses are weak evidence: one counts only with a known `createdAt` inside the call, when no sure create opened it and no other session's script printed it too.
- A `gh pr merge` in a loop names each item of the loop's literal list (see 1), with `--repo`/`-R` as given (`ghAct.name`)
  - (1) `loops.go`: `loopItems` for `for v in …` and `while read v` fed by a here-string, here-document or a piped `echo`/`printf`
    - `xargsArgs` and `producerItems` for `… | xargs gh pr merge`, which `commandWords` can't see past xargs's options
    - `literalWords` refuses `$(…)`, backticks, variables and globs, and expands numeric `{a..b}`/`{a,b}`
- a list it can't read, wholly or in part, leaves the merge `Bare`.
- A Write or Edit whose text runs gh pr merge (`ghMergeCall`) is kept with its text (`localFile.merges`, capped at `maxActText`; a later Write that doesn't merge drops it), and a Bash call that runs it (`runsFile`) is a merge act with `Script` set.
- A `Bare` merge or `Script` act keeps `ghAct.Text`: the command, the scripts it ran and the output.
- `means` returns sure or inferred: sure when the command names the PR's address, or the PR is one of that session's (`pr-link`) and the command names its number or nothing (never for a `Script`)
- a bare number alone could be any repo's.
- Inferred (never `--auto` or `--disable-auto`): a `Bare` merge or `Script` whose `Text` names the PR (`textNames`: its address, or its repo and number as tokens, `hasToken`), or a `Script` of a session whose `pr-link`s hold it.
- `merger`: the session whose `gh pr merge` (not `--auto`) ran when GitHub says it merged (`MergedAt`: the merged search's `closedAt`, or `prEnd`): `MergeLocal`
- else the last `gh pr merge --auto` on it before then with no `--disable-auto` since: `MergeAuto`
- "" while a `gh pr merge` of it hasn't come back (the merged PR is looked at again on later passes, the event not repeated)
- else, when exactly one session's inferred merge ran then, `MergeLocal` with `PRActor.Inferred` (two sessions' make it nobody's)
- else `MergeNotLocal` (the browser, a cloud routine, `gh api`).
- `WatchPass` keeps `OpenedBy`/`Origin` and `MergedBy`/`Merge` on the `WatchedPR` and puts them on the `new` and `merged` events
- a PR is `OriginNotLocal` only when it was new to the watcher with no local create behind it, never one from before the watch, and a create whose result arrives later still makes it local.
- `claimOpeners` (`AutoClaim`, off with `--no-auto-claim`) then claims each open PR no live session owns for the running session that opened it (`PRClaim.Auto`), emitting `claimed`
- `ccs claim --release` records the session in `ClaimsFile.Released` so it isn't claimed back (forgotten once the watcher's state says the PR ended), and a hand-made `ccs claim` emits `claimed` too (`appendEventLines`, which doesn't print).
- `ccs prs` rows carry `opened_by` and `origin`, so `UNOWNED` says whether a session here opened it
- Who has a PR is worded in one place, `prowner.go` (`Owner`, `OwnerWhy`, `SessionOn`): its claim, else its opener while that runs (`unclaimed`), else nobody (`unowned`). ccs prs, ^G, ^O and ^Y all use it, and never say a session stopped without looking (`Running`, by id or name)
- `markOpeners` sets `opener_running` for the lists, never for the status line. `unowned` in the JSON still means nobody claims it
- `ccs prs --merged` (`MergedList`, `mergedText`) lists the merges the state keeps with how each happened.
- Codex sessions' creates and merges aren't read.
