---
title: Accounts, cswap and the allowance
read_before: changing which account a session runs on, --account, or the search row's account
---

# Accounts, cswap and the allowance

## Accounts and cswap

- Accounts (`internal/sessions/account.go`): `cswap run <account> --` runs claude with CLAUDE_CONFIG_DIR set to that account's profile (`ProfileHomes`: `~/.claude-swap-backup/sessions/*`), whose `projects/` links to ~/.claude's but whose `sessions/` is its own.
- Every session-file read goes through `SessionsDirs`/`SessionFiles` (a glob) or `sessionFilePath(pid)` (a pid's file, and its peer key beside it), never `GetSessionsDir` alone.
- A session's account is never an email (one login can be in several organisations, each its own cswap slot, and cswap refuses a shared email): it is a `transcript.Owner` (account and organisation UUIDs), the login its claude process's config folder has now (`ownerAt`, through `readLogin`: the cswap profile its session file is in, else `DefaultClaudeJSON`), since Claude Code picks up a cswap switch or a /login under a running session.
- `ScanSessions` records it for every live session (after the start-time check) in `session-accounts.json` beside the settings with the process's `procStart` (`accountRec.ProcStart`, `processRun`: the pid when Claude Code wrote none).
  - `noteLiveOwners`, `AccountsPath`, `withAccounts`: flock, temp file
  - `noted` writes each only when it changes
  - kept `accountKeep`
- The transcript's `session-owner` lines (`Conversation.Owner`; `transcript.LatestOwner(path)` by id, an incremental read of at most `ownerScan` new bytes a call) name the account the conversation belongs to, which Claude Code never changes, so they never say what a session runs on.
- `conversationOwner` is theirs, for predicting Claude Code's "belongs to another account" question (`ResumeAsks`, `ResumeWouldAsk`).
- `ClaudeOwner(conv)` is the recorded login (`fromProcess`), else the conversation's owner for a session ccs never saw running, else an older ccs's record without `proc_start`; for showing only
- `CswapSlots` reads cswap's `sequence.json` (`CswapSequencePath`: each slot's number, email, ids, organisation name, cleaned) and `slotFor` matches an owner to its slot.
- Every launch, resume, fork and restart is on the login plain `claude` uses, never on the account the session ran on before: a cswap slot only when the caller names one.
- `resolveAccountName` turns an email one slot has into its number and refuses one several share, naming them.
- `LaunchOpts.Account` (`ccs launch --account`, `launch_session` `account`; `AccountName`, `checkAccount`: Claude only, cswap on PATH via `LookCswap`) makes `launchScript` exec `cswap run <account> --` before claude's own arguments.
- `ResumeArgs(claude, id, extra)` builds every claude resume from the list (`OpenResumeTab` and the exec in place), always claude itself
- what replaces ccs's own process (that exec, `ExecScript`) and `ccs reorg`'s planning run take `DefaultLoginEnv`, which drops a CLAUDE_CONFIG_DIR naming a cswap profile that ccs inherited from a `cswap run` session.
- A restart works out `resumeOn` (`RestartOpts.Account`, `ccs restart --account`, `restart_session` `account`, else "", the default login) before stopping anything
- a session moving itself hands the resolved slot to its helper (`SpawnRestartHelper`'s account, `ccs restart --after-turn … --account <slot>`, `RestartAfterTurn`'s account).
- `AccountOf(conv)` is the `Account` shown for every agent (`Agent · Name · Plan`, `Slot`; `Unknown` when the agent doesn't say): Claude's slot and organisation (else the login's email), Codex's `auth.json` login (`readCodexAuth`: mode, and the email and plan claims of its id token, never a token) with the plan its rollout's `rate_limits.plan_type` named (`Conversation.Plan`), agy's `settings.json` `gcp.project`, else Gemini's `google_accounts.json` active account.
- Small config files go through `readCached` (kept until their size or time changes).
- Shown in the preview's `Account:` detail row (`accountOf`, stubbed in tui; left out for a Claude session on the default login's account, `OnDefaultLogin`, `onDefaultLogin` in tui), `list_sessions`' `account:` line, `ccs sessions` and its JSON's `account`
- `headerWith`'s resume command is plain `claude --resume`.
- `LauncherRunning` counts `cswap run`.
- A launch whose tab closes by itself before a session registers (`RetypeLauncher` returns `ErrTabGone`: the launcher, or cswap run, exited, and iTerm closed the tab) fails at once with `launchExitedErr`.
- Every `TestMain` stubs `ProfileHomes`, `CswapSequencePath` and `DefaultClaudeJSON` (and the sessions one `LookCswap`)
- `accountFixture` makes made-up slots (one email in two organisations), a profile and a fake cswap

## account.go

- `account.go` - the search row's account and allowance, keychain, cswap account switcher

## The search row's account

- Only the Claude gauge shows `email [organisation]` from `allowanceLogin.label`. One email can belong to several organisations, each with its own allowance. Only the visible identity opens cswap in the terminal and browser.
- The selected agent comes first. As space shrinks, hide the identity before reset times, window labels and other agents’ percentages.
- the allowance is fetched at startup and each minute.

## The allowance

- `fetchAllowance()` / `keychainRead` - the search row's allowance: Claude Code's OAuth token read-only (`/usr/bin/security find-generic-password` for `keychainService()`, which hashes CLAUDE_CONFIG_DIR like Claude Code, else `.credentials.json`), then GET `api/oauth/usage` (`limits`: `session`, `weekly_all`).
- The header and ^T E only reuse readings for the same login and organisation. If the identity changes during a fetch, ccs discards the reply. The phone setup form gets the bare email. Stable readings with an account key feed the [usage forecast](usage.md).
- An expired/missing token or a 401 shows "open claude to refresh the allowance"
- ccs never refreshes or writes the credential.
- Fetched at startup and at most once a minute

## The account switcher (^T U)

- The account picker shows the current Codex login and plan through the session preview’s existing account lookup. It does not use a historical thread’s plan. Switching accounts with cswap applies only to Claude.

- `acctKey()` / `acctPopup()` / `cswapActionCmd()` - account switcher (Ctrl+X U, or click the account email in the search row via `accountSpan()`), backed by the cswap CLI (`cswapPath`, absent means Ctrl+X U just says to install it): rows from `cswap list --json` (active marked, 5h/7d from `usage` else `lastGoodUsage`, `re-login` when `relogin_required`, as claude-dashboard).
- Digits or ↑↓ Enter run `cswap switch <n>`, `+` runs `cswap add`, both detached with a deadline, one at a time
- the popup owns the keyboard and is overlaid last in `View`.
- After a change the list and the allowance/account are re-read (an in-flight allowance fetch is marked `allowanceStale` and repeated).
- Tests use a fake cswap on PATH
- never run switch/add against real accounts in tests
