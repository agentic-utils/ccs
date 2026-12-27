---
title: ccs serve
read_before: changing ccs serve, its access checks, pages, agent or setup form
---

# ccs serve

## The ccs serve launchd agent and its setup

- `internal/mcp/service.go` - `ccs serve install|uninstall|start|stop|status|qr`: a per-user launchd agent (`ServeLabel` io.github.agentic-utils.ccs-serve, its plist in `LaunchAgentsDir`, 0600, `servePlist`: this ccs by full path (`serveBinary`), `serve` and the flags, checked by `parseServeFlags` as `ccs serve` checks them; RunAtLoad false, KeepAlive `{SuccessfulExit: false}`, ProcessType Interactive, output to `ServeLogPath`).
- `Launchctl` runs bootstrap / bootout / print with a deadline
- `ServeServiceStatus` reads launchd's `state` and `pid` from `launchctl print`.
- Tests stub `Launchctl` and `LaunchAgentsDir`.
- The TUI's ^T V W (w in ^T V's popup, `rcKey`; `internal/tui/serve.go`: `serveKey`, `confirmServeStop`, `serveCheckCmd` from the live tick at most every `serveCheckEvery`, 10s, off the UI goroutine; the header's `^T V W web` toggle while it runs) starts or stops it, never hosting ccs serve itself (docs/design/relay.md; the ^T B web UI in `web.go` is the one thing the TUI serves, for this Mac only)
- tui's tests stub `serveStatus`, `startServe`, `stopServe`.
- With no agent, ^T V W opens the setup popup (`internal/tui/serve_setup.go`, `m.setup`, in `overPopups`): "Try it on this Mac now" runs `previewArgs` (`serve --preview`, never --allow-write) through `runPreview` (see 1), and "Set up for my phone" is a form (see 2) submitted as an `mcp.ServeSetup` (see 3), after `ServeTunnelCheck` (see 4), then `installServeSetup` and `startServe`, and the QR popup with the agent's status.
  - (1) `startPreviewChild`: a child of this ccs, its link read from its output
    - `stopPreview` kills it at quit
    - never a launchd agent
  - (2) `serveSetup`: hostname, team, AUD tag, email prefilled from `accountEmail`, the write box unticked
  - (3) `internal/mcp/serve_setup.go`: `Args` in --flag=value form, checked by `parseServeFlags` through `CheckServeSetup`/`InstallServeSetup`, one code path with `ccs serve install`
    - `parseServeFlags` refuses a hostname with a scheme, path or port, a team or AUD with a space or slash, and an email list entry that isn't an address, `accessFlagsOK`
  - (4) cloudflared on PATH via `lookPath`, an ingress rule for the hostname to the agent's address in `cloudflaredDir`'s config.yml or .yaml
    - and a tunnel running (`tunnelRunning`): a cloudflared with no arguments, as `brew services` starts it, runs none
    - what's missing is shown with docs/remote.md's commands, Enter installs anyway
- E in the QR popup reopens the form from the plist (`ReadServeSetup`, keeping --addr and --hook-wait in `Extra`), reinstalls and restarts the agent if it was running.
- Tests stub `runPreview`, `installServeSetup`, `serveTunnelCheck`, `readServeSetup` (or `mcp.LaunchAgentsDir`) and `accountEmail`

## QR codes

- `internal/mcp/qr.go` - QR codes of ccs serve's address (`QRCode`, through rsc.io/qr; `renderQR` draws two module rows a line with ▀ in explicit colours, black on white, with a `qrQuiet` border, so it scans on any terminal theme), printed at a remote start (never `--preview`, whose 127.0.0.1 is the phone itself), by `ccs serve qr` (`ServeURL`, `plistHost`: `--host` from the agent's ProgramArguments) and in ^T V W's popup (see 1)
  - (1) `serveQRPopup` in tui/serve.go: while the agent runs, address and code, the code only when it fits
    - s stops it (^Z starts it again), esc or ^T V closes
    - it starts its own ^T chord, since chords don't start while a popup is open

## ccs serve

- `internal/mcp/serve.go`, `access.go`, `serve_pages.go`, `serve_header.go` (see 1), `serve_view.go` (see 2) - `ccs serve` (`RunServe`): the sessions as a web page for a phone, behind a Cloudflare Tunnel with Cloudflare Access.
  - (1) a session page's header facts, `sessionHeader`: model, context, PRs from `github.SavedPRs` (the watcher's saved state only, never GitHub), the latest artifact, running tasks and subagents
    - `queuedViews` for messages queued mid-turn
    - `sentLabels`/`labelSent` for a sent message's recipient and "✓ arrived"
  - (2) the phone layout: `buckets`, `pageViews` (`messageViews` with every step shown, `?steps=all`), `itemView` and `segments` turn `Conversation.Messages` and the tool calls among them into bubbles, each turn's steps folded into a `<details>` by `transcript.PlanFolds`, as the TUI preview folds them
    - `pageOf` pages them and `foldBounds` widens a page to stretch bounds so no fold is split, `refreshes` decides the meta refresh (the sessions page, a waiting session's page, whose composer is then hidden), the manifest and icons, `/manifest.webmanifest`, `/icon.svg`, `/icon/{180,192,512}`, behind the same checks
    - a preview's redirects keep its path, `statusWriter.base`
- It listens on loopback only (`loopbackOnly`) and, on every request, checks the Host (`--host`), then Access's signed `Cf-Access-Jwt-Assertion` itself (see 1), then a POST's `Origin`/`Sec-Fetch-Site`, then the rate limit (`rateLimits`: only a confirmed write spends the write allowance).
  - (1) `accessVerifier`: RS256 against the team's certs, used for `accessKeysFresh` then fetched again (at most every `accessRefetch`, outside the cache lock; a failed fetch keeps keys under `accessKeysStale`, then refuses), aud, iss, exp/nbf within `accessSkew`, an allowed email
- `serve_needs.go`: `look` is one read of the sessions and the saved board (`github.SavedBoard`), and `needs` the page's needs-you list, from the rule ^Y uses (`needsyou.go`; see [waiting.md](waiting.md)): a new kind of need goes there, never in a page
  - Held prompts come from `s.hold`, else over the control socket (`heldElsewhere`), for their text; only one this server holds says "Answer it here"
  - `noteAnswered` leaves a wait just answered here off the list until the status moves
  - `home` puts the other sessions under it by triage bucket, never one listed above
  - `away` is a time away still running (`awayFresh`, since the page reloads every 10s), else the last kept. It never claims one (`ClaimAway`): only a use on the Mac ends it
  - `awayPageView`: the first needs-you cards, then `AwayPick` of the works, the rest folded
- No page asks GitHub (`TestServePagesNeverAskGitHub`). `/prs` groups the saved board with `github.PRGroup`. `/api/prs` passes `savedPRsArgs` to `list_prs` offline.
- Pages: `/` what needs you, then the triage, `/away`, `/session` `read_session` with the pending question and, with `--allow-write`, the forms
- `/prs` `list_prs`
- JSON under `/api/`.
- Writes are POSTs to `/act` with the CSRF token (`csrf`, HMAC of the email, a key per process), shown as a confirm page (`describe`) until `confirm=yes`.
- A Codex queue timeout shows a delivery warning and a link back to the original session. A fresh message can still arrive.
- Send goes over the session's socket as `the user, via ccs` with `CcsNote` (Codex: its queue), never typed
- nothing is ever typed into a terminal
- prompts are answered through `ccs hook permission` (see 1).
  - (1) `hook.go`: a PermissionRequest hook that sends its input with a nonce (`hookHello`) to `hookSockPath` once `trustedSocket` passes (see a), needs serve's acknowledgement echoing the nonce within `hookAckWait`, and prints `hookDecision`, built from its own input (see b), or nothing when no serve listens or it's let go, so the terminal asks as usual.
    - (a) a real 0600 socket of this user's in a folder of theirs no one else can write
      - other users are what it keeps out, same-user processes are out of scope
    - (b) serve sends only allow or deny and a question's labels, `hookReply`, checked against the question's options
    - Its hello carries `WaitAt`, its own wait (`ownWait`: the statusUpdatedAt its session file, `hookSessionFile` for its parent pid, shows waiting within `ownWaitWindow` of its start), and a holder with that known holds it on exactly that wait, letting it go at once, unlisted, when its scan shows the wait over.
    - A holder going away (`Holder.Handoff`: the TUI's `releaseHold` on quit or update restart, a yield to ccs serve, ccs serve stopping) replies `Retry` instead of a final no-decision (logged "handed back for a restart"), and the hook (`hookOnce` in a loop) dials again every `hookRedial` with every check repeated (trustedSocket, `hookPeerUID`, a new nonce, the acknowledgement), as it does when the connection closes with no reply (a crash).
    - A handoff also leaves `serve-hook.handoff` (`markHandoff`, `handoffPath`) until the next holder's `Listen` removes it
    - a hook that finds no holder while it is under `handoffFresh` (30s) old (`handoffPending`) dials every `hookRedial` until one listens, `ownWait.known` and `over` say it was answered in its tab, or its deadline, so a question asked during an update's restart is still held.
    - When the next listener clears the marker during a failed socket lookup, check once more after confirming the tab is still waiting. Every attempt uses the same socket and peer checks.
    - It stops, printing nothing, when `ownWait.over` (its file shows another session, not waiting, or another wait; an unreadable file says nothing) or its session ends (`hookParent`, its claude, is another process: launchd once claude has gone), or `hookMaxWait` (a minute short of `HookTimeout`) after its start (`hookNow`, `hookSleep` stubbed in tests).
    - A reply for another nonce, or a final no-decision, ends it.
    - `Close` stays final
    - tests' `TestMain` stubs the session file as another session's, so a hook a test leaves behind stops at its first redial
    - `ccs hook install|uninstall [--print]`, `editHookSettings`, keeps the old settings as `.before-ccs-hook` beside the settings path as given (a symlink's, so nothing lands in a dotfiles folder), writes through a symlinked settings file to its target (see a), and an uninstall leaves `.ccs-hooks-removed` beside it, which an install clears, timeout `hookTimeout`, 2,000,000s (~23 days, `HookTimeout`): Claude Code documents no maximum, but a JavaScript timer can't wait past 2^31-1 ms, so this is the hold's only limit
      - (a) `writeThrough`: `filepath.EvalSymlinks`, the temp file beside the target, the target's mode kept, a dangling link's target created
    - past it Claude Code stops the hook and the question is in its tab alone, with no new hook to hold it again
    - an installed hook with another timeout is `Stale` in `HookStatus`, so `HooksOutOfDate` and `ccs hook status` say out of date and `ccs hook install` replaces it (`isCurrentHookFor`)
- With `--allow-write`, `listenHooks` (one ccs serve at a time) holds each prompt (`serve_prompts.go`, `holdPrompt`, `promptBook`) until the page answers it (see 1), it's answered in its tab (`Reconcile`), the hook goes away (its session ended, or Claude Code's limit), or a `--hook-wait` set on purpose passes (default 0: no limit; a key on the Mac no longer lets it go, since Claude Code shows the menu in its tab all the while)
  - (1) `actPrompt`, `promptDecision`: allow, an AskUserQuestion's answers in `updatedInput`, each one of its options, deny, or `mac` to let it go
- letting go never decides
- a session's own question with no held prompt is shown only (`askView`)
- `serve_control.go`: `serve-control.sock` (`ControlSockPath`, opened by `listenControl` with the hook socket) lets the TUI list held prompts and answer one (`{"op":"list"}`, `{"op":"answer",prompt,choice,answers}`: a choice and labels only, unknown fields dropped, through `promptDecision` and `prompts.take`, first wins, logged as `tui (this Mac)`), both ends checked with `trustedSocket` and `peerUID`
- clients `HeldPrompts`, `AnswerHeld`
- launch, close and restart go through `Call`, close and restart passing `session_id` (both tools take it).
- Every stop goes through `sessions.CloseSession(name, pid, id)`, which checks `IdentityOf(pid)` (the session file's id, read up to three times, else a fresh, uncached `LiveCodexSessions` look for a Codex thread) against id immediately before the SIGTERM and refuses on a mismatch, an unreadable file or no id
- `ccs close` by name takes the id at discovery after `sameSession` checks the name is still exactly that session's.
- Requests share one scan while it runs (`load(ctx)`, `inflight`; the scan runs in its own goroutine and each waiter leaves when its request's context ends) and at most `serveSlots` are served at once.
- A graceful close whose session id changes in the same pid (`replaced`) leaves that pid running
- `SameSession` checks a Codex session (no session file) against `LiveCodexSessions`.
- Every request goes to the activity log.
- `--preview` (`serveConfig.preview`) has no verifier: everything lives under `/p/<token>` (`base`, `pageData.Base`, `$.Base` in every template link and form; `previewPath` checks it in constant time and strips it before routing, anything else is a 404 that never logs the path, since loopback is shared by every user and a 127.0.0.1 cookie would reach every port), a loopback Host only, the Access flags refused, logged as `previewUser`
- `ccs serve install` refuses it, and `privateServeLog` keeps the agent's log 0600
- read-only unless `--allow-write`, and then a POST needs `Origin` `http://<its Host>`, a same-origin `Sec-Fetch-Site` and the CSRF token, as remotely.
- Tests stub `sendEnvelope`, `readSessionFile`, `peerToken`, `serveCall`, `sessions.TypeKeys` and the verifier's `fetch`
