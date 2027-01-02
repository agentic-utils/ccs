---
title: Self-update and restarting into it
read_before: changing internal/selfupdate/, update.go, the changelog popup, or what survives an update's restart
---

# Self-update and restarting into it

## The update log

- `state.LogUpdate()` / `state.UpdateLogPath` - self-update log (`~/Library/Logs/ccs/update.log` on macOS, capped at 1MB): every git/brew command with full output, exit and duration (each also logged as it starts, as is each install step, so a stall shows where it is) (brew fetch/upgrade run with `HOMEBREW_CURL_VERBOSE=1`, so each address curl tried is visible), every download with the address it connected to, and each prepare/install outcome.
- A failed update's popup points at it

## The package

- `internal/selfupdate` - how ccs updates itself: the latest release (`LatestRelease`, `NewerVersion`), signed checksums (`SignedSums`, `ReleaseKey`), the upgraders (`ChooseUpgrader`, `Upgrader`: Homebrew or the binary in place), downloads (`Download`, `downloadTransport`) and release notes (`ReleaseChangelog`).
- Its `TestMain` points the logs at a temp folder

## The TUI's side: update.go

- `update.go` - the update checks and offer, installing and restarting, the changelog popups and restore-after-restart state
- the update machinery itself is `internal/selfupdate`

## Checking, installing and restarting

- `selfupdate.LatestRelease()` / `selfupdate.NewerVersion()` / `selfupdate.ChooseUpgrader()` / `selfupdate.Upgrader` - Self-update: at startup and every `updateCheckInterval` (2 min; `updateCheckBackoff` 10 min after a failed check), read the newest tag from the `github.com/.../releases/latest` redirect (not the REST API, whose 60/h unauthenticated limit shared IPs exhaust), through `downloadTransport`.
- A failed check's error goes to the update log once per change of error, and once when checks work again (`noteUpdateCheck`).
- If newer, `upgrader.Prepare` starts the slow, side-effect-free part in the background (see 1) while a popup over the preview offers Enter = install and re-exec, Esc = later (for that version, this session).
  - (1) Homebrew: `git pull` of just the ccs tap + `brew fetch`
    - otherwise download + verify against `checksums.txt`, itself trusted only with a valid `checksums.txt.sig`: `selfupdate.SignedSums`, Ed25519 over `ccs <tag>\n` + the file against `selfupdate.ReleaseKey`, so a release CI didn't sign, or one moved to another tag, is refused
- `Install` waits for an in-flight prepare, then: Homebrew kegs (`/Cellar/`) only ever `brew upgrade agentic-utils/tap/ccs` (never overwritten), once `selfupdate.CheckFormula` finds the tap formula's archive sha256 in its release's signed `checksums.txt` and its version newer than the running one
- Once you confirm the update or opt into automatic updates, CCS sets [`HOMEBREW_NO_ASK`](https://docs.brew.sh/Manpage#environment) for that single verified CCS upgrade. The background process has no terminal for a second prompt. This leaves your shell and other packages unchanged.
- `/nix/` notify only
- anything else atomically renames the verified binary over the old.
- The header shows the current step and elapsed seconds (`updateProgress`).
- Keys are ignored for `updateKeyGrace` after the popup opens.
- `dev` builds never check.
- Automatic updates (see 1): a newer version is prepared with no offer, then every 30s (`autoUpdateTick`) installed once you're away (see 2) through the same `startInstall` as Enter.
  - (1) `autoUpdate`, opt-in: `settings.autoUpdateOn()` is `auto_update` when saved, else on only for an install from before opt-in with a valid settings object unless `manual_update` is true, pinned to `auto_update` at startup
    - Missing, unreadable, blank, null or malformed settings start with automatic updates off. A valid empty object keeps the legacy default of on. The first write from feature counting, Remote Control or a single preference uses `state.NewSettings` so it records the current shortcuts and leaves automatic updates off.
    - ^T I toggles, and the header says `^T I auto-update on` while it is
    - the header's toggles are `toggleHint`s on the right before the key hints, grey with only `on` green, dropped by `headerLine` before the title is cut
  - (2) `awayForUpdate`, `waitReason`: ccs not focused or no key for `autoUpdateIdle`, 3 min
    - no prompt, popup or open session start, where the offer and `updatedPopup` don't count (`overPopups` lists them first, which `waitReason` skips: the updated note waited for a key after every update, so the next release never installed while you were away)
    - The restart keeps unsent text in `uiState.Drafts` and `Returned`. `Images` keeps each draft’s attachment numbers and file names in the pasted folder. The text and image references together hold an automatic restart past `draftCarryMax`.
    - nothing `updateBlocker` names: a `!` command running, or a held question half answered (`menuInProgress`: an answer picked, your own text, a note or an Other draft, a box open, or past its first question, in a menu whose prompt is still held)
    - session commands finish before both manual and automatic restarts. Overlapping launches, switches, closes, handovers, turn keys and answers count until their last result reaches the UI, even on failure. A message waits for dispatch, since a later delivery receipt may never come. A queued `!` line stays with its original process until typed or returned. Shrinking or restoring a conversation and recording an arrived decision correction also hold the restart. For a draft whose session is restarting, the previous process ID travels with the draft so a scan during registration cannot discard it.
    - nor while a PR action or review is on its way to GitHub (`prActionBlocker`), whose outcome and notices to the PR's owners a restart would lose; a restart asked for by hand waits for it too
    - each reason, `reasonActive` included, logged to the activity log as "update waits: <why>" when it changes (`updateWaitWhy`).
    - Held questions alone never stop it: `releaseHold` hands each back with retry (`handBack`, `Holder.Handoff`), and its hook dials the new ccs, which holds it again bound to the same wait (#343)
    - waiting for none to be held starved updates for hours with many sessions
    - Enter on the offer installs at once, its offer (and a failed install's retry) saying "N held question(s) come back once ccs restarts" (`heldUpdateNote`)
- Changing an unrelated setting preserves the current automatic update choice on disk. Every settings writer takes the same record lock while merging changes. An explicit Off in any window stops other windows at the next automatic check, after preparation, immediately before a binary replacement or Homebrew upgrade, and before an automatic restart. An upgrade already running can finish. The user can still accept a manual install or restart.
- When an automatic install finishes, CCS checks `waitReason` and the automatic update setting again. If work resumed, the install is kept in `restartReady` (logged "update ready: waiting for <why>") and a later `autoUpdateTick` restarts into it once you're away again.
- `restartReady`/`readyTag` is also set by `noteInstalled` from every check (`latestMsg.installed`, `Upgrader.Installed`: for Homebrew the version in the linked keg's path, `CellarVersion`), so a ccs brew has already upgraded (by hand, or from another ccs) is restarted into, even when the release check fails
- `readyNow` is false once a release newer than it is known, which is installed instead.
- With automatic updates off it's offered ("ccs vX is installed"; Enter restarts into it).
- The header shows "update waiting: <why>" while an automatic update waits for anything but `reasonActive`.
- One `autoUpdateTick` at a time (`armAutoTick`, `autoTickArmed`).
- Only the chained check (`checkKind` `checkChain`) schedules the next, so ^R's (`checkOnce`) and ^T N's (`checkNow`) add no chain.
- ^T N (`checkNow`) looks now and installs whatever is newer at once, away or not and whatever the setting, or restarts into `readyNow`'s
- nothing newer says so.
- Every restart into an update logs "update: restarting with N held question(s) handed back; they come back after the restart" when any are held (`logHandBack`).
- The restart passes `updatedEnv` (`CCS_UPDATED_FROM`), and the new ccs first waits in the background for every child it inherited across the exec (`reapInherited`, `childrenIn`: the pid stays the same, so they'd otherwise stay zombies under it), then opens `updatedPopup`, "ccs updated itself from vX to vY" with the changelog between them
- any key closes it.
- The restart after an automatic update while that note is still open passes its `updatedFrom`, so the note covers both updates.
- A failed automatic install opens no popup: `autoFailTag`, `autoFailErr` and `autoFails` record it, the header says "update to vX failed, trying again in Nm", and `autoUpdateTick` tries it again at `autoRetryAt` (`autoRetryDelay`: 10m, 30m, then hourly)
- a newer release goes at once.
- A failed install from Enter or ^T N keeps the offer open with its error

## What an offered update changes

- `selfupdate.ReleaseChangelog()` / `selfupdate.parseChangelog()` / `changelogBlock()` - when an update is offered, the popup lists what changed in every release after the running version up to the new one (the `releases.atom` feed, not the REST API; it holds the latest 10 releases), commit subjects under each version, capped at `selfupdate.MaxChangelogLines`.
- GoReleaser drops merge commits and hashes from the notes.
- A failed fetch is logged and the popup shows no list

## The changelog popup (^L)

- `notesPopup()` / `scrollNotes()` - Ctrl+L changelog, any time: every release (see 1), the installed version and newer ones marked
  - (1) `releaseChangelog("0.0.0", …)`: the REST API's release list, one call per run, for the whole history
    - the Atom feed's latest 10 if the API fails
    - fetched in the background at startup through `selfupdate.downloadTransport`, so ^L opens instantly and a stalled GitHub address is skipped
    - a failure is logged to the update log and the popup offers enter to retry
    - never two fetches at once (`notesFetching`)
- owns the keyboard (↑↓ ^P/N ^J/K, PgUp/PgDn, the wheel; ^L/esc close), stops at the end, and only offers ↑↓ when it doesn't fit

## Downloads that try every address

- `selfupdate.downloadTransport` / `selfupdate.dialTLSAnyAddr()` - every self-update download tries each address the host resolves to, with `selfupdate.addrAttemptTimeout` (5s) for TCP + TLS, moving on when one fails
- failed addresses go last for the rest of the process.
- Each attempt is logged, but the release check's (`quietDial`): it runs every 2 minutes and would fill the log

## Seeding Homebrew's cache

- `selfupdate.preseedBrewCache()` / `selfupdate.SeedFile()` - Homebrew installs: take the formula's URL and sha256 from `brew info --json=v2` and the path from `brew --cache`, download with `selfupdate.downloadTransport`, verify, and write atomically into brew's cache so `brew fetch`/`upgrade` find it there (brew verifies again).
- Any problem is logged and brew downloads as usual
- nothing outside the cache is touched

## Putting the user back after a restart

- `uiState` / `restore()` / `restoreEnv` - before the post-update restart, `uiState()` (screen name, search text and cursor position, selected SessionID, preview scroll) goes into `CCS_RESTORE_STATE` for the new process only
- `main` reads it once, unsets it, and `restore()` puts the user back (a missing conversation is skipped).
- `screenName()` always returns "list": the PR screen (^G) isn't restored, and an old restore state naming "usage" restores onto the list

## Signing releases

- Each release's `checksums.txt` is signed by `.github/sign-release.sh` (GoReleaser's `signs`) with `RELEASE_SIGNING_KEY`, a secret of the `release` environment, whose deployment branch policy allows only `main`
- ccs refuses to update to a release without a valid `checksums.txt.sig` against the public key in `internal/selfupdate` (`selfupdate.ReleaseKey`).
- A release job that can't sign fails rather than publishing unsigned.
- Rotating the key: generate a new one, ship a ccs release with both public keys trusted, then switch the secret
- a ccs with only the old key can't update past the switch, so keep the old one until most users have updated.
