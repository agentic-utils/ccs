# CCS - Coding CLI Sessions

ccs launches, watches, searches and resumes coding CLI sessions (Claude Code, Codex and agy) from a bubbletea TUI.

This file holds what every change needs, and an [index](#index) of the rest. Before editing a source file, find it in the index and read the file it points to. A function or file you can't place: `grep -rn "<name>" docs/internals` finds the rules that mention it.

## Where a new fact goes

- Into the `docs/internals/` file for its area, under the heading it belongs to. Into this file only when every change needs it, or as an index line.
- One fact a line, about 300 characters or fewer, so that parallel PRs don't conflict. Detail goes in a nested line. `docs_test.go` fails a line over the limit it sets.
- Write what the code can't show: a rule, a threshold and why it has that value, a failure mode, what other programs do. Leave out what a function's own comment or name says.
- Correct or delete a line that your change makes untrue, in the same PR. Rewrite the line in place, don't add a second one.
- A new area gets a new file with the same frontmatter (`title`, `read_before`) and an index line naming its source files. Link with plain markdown, never an at-sign import, which would load the file into every session.
- `docs_test.go` also fails when this file passes its size limit, or a file or link the index names doesn't exist.

## Build and test

```bash
go build
go test -race -v -cover ./...
```

- CI runs the whole suite with `-race`, so every test must be race-free and repeatable: a stub read by a goroutine the test started is put back only once that goroutine has ended, and package-level state (caches, throttles, state files) is reset or pointed at `t.TempDir()` per test. `go test -race -count=3 ./...` checks both.
- No test sets `time.Local`: any ticker still running reads it (its channel gets a `time.Now()`), and on amd64 with Go before 1.27.5 the race detector segfaults reporting that race instead of printing it ([golang/go#82771](https://github.com/golang/go/issues/82771)). Pass a time in the zone the test needs.
- Run tests before releasing. New features include tests; the target is 60% statement coverage or more.
- Make dependencies stubbable with package variables rather than functions.
- Tests live next to their code (`preview_test.go` for `preview.go`), in the package of the code they exercise: one that uses only `transcript` code is in `internal/transcript`, even if a UI feature needs it; one that drives the UI goes in `tui`.
- Each internal package has its own `TestMain` in `main_test.go` with the stubs its tests need, so no test touches real sessions, tabs, GitHub or the clipboard. A helper two packages need is copied, since test files can't be shared. `tui`'s shared helpers (`TestMain`, `key`, `strip2`, `chatModel`, fake binaries and sockets) are in `internal/tui/helpers_test.go`.

Run it with `./ccs`; its flags are in `./ccs --help`, and the ones useful in development in [tui-core](docs/internals/tui-core.md).

## Merging and releasing

- Turn on auto-merge as soon as a PR is opened: `gh pr merge <n> --auto --merge --match-head-commit <sha>` (never squash, never `--admin`, which skips the queue, and no `--delete-branch`, which gh refuses here).
- `main` has a merge queue (the `main: tests must pass` ruleset, which also requires the `test` check): once the PR's own `test` passes, GitHub queues it, runs `test` again on it together with `main` and the PRs ahead of it (`merge_group` in `test.yaml`, about 4 minutes), then merges it with a merge commit, so two PRs that only pass apart can't break `main`.
- gh's `The merge strategy for main is set by the merge queue` is expected, and its success means queued, not merged: keep the branch and worktree until the PR shows `MERGED`.
- There's no need to update a branch to `main` first.
- A PR the queue drops (its `test` failed there, or it conflicts) stays open with auto-merge off: fix it and turn auto-merge on again.
- Direct pushes to `main` are refused.
- Merging to `main` releases automatically: `.github/workflows/ci.yaml` checks that the merge queue passed this exact commit (else it runs `test.yaml` itself: a run by hand, a push the queue didn't make), bumps and pushes the tag from the conventional-commit prefixes (`feat:` minor, `fix:`/other patch, breaking-change major), then GoReleaser publishes and updates the Homebrew tap.
- A merge whose commits since the last tag are all `docs:` or `test:` (merge commits ignored) makes no tag and no release, since its changelog would be empty.
- To release one anyway, run `gh workflow run CI --ref main -f force=true`.
- Runs on `main` go one at a time, tests included, so releases keep the order of the merges.
- Merges that land meanwhile share the newest one's run (the ones between show as cancelled), and a commit already in a release makes no other.
- Never tag by hand: `version` in `main.go` is injected at build time.
- If a merge's push event is lost and no release runs, start it by hand: `gh workflow run CI --ref main`.
- Releases are signed; the key and how to rotate it are in [selfupdate](docs/internals/selfupdate.md).
- Install the release locally: `brew update && brew upgrade ccs`.

## Packages

- `main.go` at the root holds only `version` (set at build time by `-X main.version`) and `main()`, which calls `tui.Main(version)`, so `go install github.com/agentic-utils/ccs@latest` stays a one-liner.
- The rest is under `internal/`, one package per area, following the Go team's [module layout](https://go.dev/doc/modules/layout) (no `pkg/`).
- Each package imports only those listed before it: `state`, `proc`, `stats`, `profiling`, `transcript`, `decisions`, `usage`, `sessions`, `github`, `selfupdate`, `mcp`, `tui`.
- Keep it simple: put new code in the package and file for its area.

## Conventions

- Conventional commits (`feat:`, `fix:`, `docs:`, etc.): the prefixes decide the release.
- **Settings.** A new setting is a row in the shared ^T C view, never a chord of its own. Add its values, explanations and default in internal/tui/preferences.go. Arrows change a value immediately, Space shows choices, Enter opens further actions. Keep retired ^T A/B/I/K/L/P/R/S/V/W as unlisted links to their rows. ^X Y copies the selected reply.
- **Keyboard first.** Every interaction must be possible from the keyboard; the mouse (click, wheel) is only ever a shortcut for something a key already does. Dragging to select text in the preview is the one mouse-first action, and ^T C copies the last reply without it.
- **Browser too.** Whatever is added to or changed in the TUI works in the web UI (Settings → Browser on this Mac) in the same PR: the page draws it, its keys and clicks work, and someone has looked at it in a real browser. Only what needs a terminal (^T P's real pane, say) is left out, and then the page says so. Read [web](docs/internals/web.md) first.
- **Keys.** In a text box, Ctrl letters edit text as in Claude Code's prompt. Single keys act now and leave nothing behind. A new action is a chord: ^X when it acts on the selected session, ^T when it is a view, a setting or a tool. One that ^Z can take back happens at once and says what it did (`didUndoable`); only one that can't be taken back, and matters, asks first. Read [keys](docs/internals/keys.md) before adding or moving one.
- **Hints.** Every prefix and popup shows all its keys as soon as it opens (`TestEveryChordHasAHint`). Update the header hints, `shortcuts()`, `--help`, docs/usage.md and the tests together.
- **Untrusted text** is cleaned where it enters ccs, never left to whoever draws it:
  - `transcript.ParseLine` and `ParseCodexFile` clean what each line adds (`ingest.go`: `cleanSince`), and session files (`SessionFile.cleaned`), subagents' meta.json, `claude agents --json` and GitHub's answers (titles, check names) are cleaned as they're read.
  - Fields code matches byte for byte (session ids, file paths, `PeerRef.Key`/`.Addr`) stay raw and are cleaned where drawn (`ShortAddr`).
  - Text decoded later (HTML entities, JSON inside a message) is cleaned after decoding (`transcript.DecodeClean`).
  - `TestUntrustedTextIsCleanedWhereItEnters` feeds escapes through every source; a new source or field goes in it.
- **Colours** come from the palette (`internal/tui/theme.go`), each a `lipgloss.AdaptiveColor` with a dark value (what is drawn) and a light one:
  - Code draws the dark value, as a palette colour or a raw escape with the same value, and `paint` turns the finished frame (`drawView`, the borrowed panes) light on a light terminal (`setupTheme`: `CCS_THEME`, else the terminal's answer) and strips every colour under `NO_COLOR`, keeping bold, dim, underline and reverse.
  - A colour not in the palette is drawn as written on every background, so add a new one there first; `TestNamedColoursAreInThePalette` lists the named colour constants.
  - The web view's colours (`internal/tui/webansi.go`) are its own.
- **Idle frames stay identical**, so bubbletea writes nothing: don't draw anything that changes every second while idle ([tui-core](docs/internals/tui-core.md)).
- **External commands** go through `internal/proc` with a deadline, and nothing slow runs on the UI goroutine.
- **GitHub** calls go through `ghCall`, never `RunGH` directly, so every process shares the rate-limit back-off ([github](docs/internals/github.md)).
- **Older ccs processes** write the same files (each session's `ccs mcp` keeps running the ccs it started with), so a new field in a shared file must survive one that doesn't know it ([lists](docs/internals/lists.md)).
- A PR that substantially changes what the list looks like re-records `demo.gif` ([demo](docs/internals/demo.md)).

## Index

`Files:` names the package under `internal/`, then its files. For a file not named here, read the index line whose hook names its whole package, such as `internal/mcp/`. Some files are under several areas, and the big ones (`ui.go`, `preview.go`, `github.go`, `sessions.go`, `transcript.go`) under more than are listed, so grep for the function too.

- [Files, logs, crash records and shared state](docs/internals/state.md): read before changing `internal/state/`, where ccs keeps a file, or records two processes write. Files: state `state.go` `records.go` `awake.go` `crash.go` `watchstreams.go` `sleepclock_*.go` `zombie_*.go`; tui `crash.go`
- [Processes, commands and sockets](docs/internals/proc.md): read before changing `internal/proc/`, or anything that runs a command, lists processes or opens a socket. Files: proc `proc.go` `socket.go` `argv*.go` `listing_*.go` `peer_*.go`
- [Profiling a running ccs](docs/internals/profiling.md): read before changing `internal/profiling/`, `ccs profile` or the `profile_ccs` tool. Files: profiling `profiling.go` `socket.go` `cli.go`; mcp `profile.go`
- [Feature stats](docs/internals/stats.md): read before changing `internal/stats/`, or adding a feature, key, subcommand or tool that is counted. Files: stats `stats.go` `report.go`
- [Self-update and restarting into it](docs/internals/selfupdate.md): read before changing `internal/selfupdate/`, `update.go`, the changelog popup, or what survives an update's restart. Files: selfupdate `selfupdate.go`; tui `update.go`
- [Transcripts: parsing, messages, tokens](docs/internals/transcript.md): read before changing `internal/transcript/`, or anything read from a transcript. Files: transcript `transcript.go` `ingest.go` `queue.go` `artifacts.go` `asks.go` `schedules.go` `scanslots.go` `status.go` `startedby.go` `lineage.go` `bin.go` `bin_cli.go` `shrink.go`; tui `bin.go` `binpopup.go`; state `bindays.go`
- [Searching and filtering](docs/internals/search.md): read before changing the search rule, filters, ranking or HITS (`transcript.go`, `filters.go`, `ui.go`). Files: transcript `search.go` `filters.go` `transcript.go`; tui `regex.go` `ui.go`
- [Codex and agy sessions](docs/internals/codex-agy.md): read before changing anything specific to Codex or agy (Gemini). Files: transcript `agy.go` `agyasks.go` `codexasks.go` `codexsubagents.go`; sessions `sessions.go` `agy.go` `approval.go`; mcp `agyhook.go` `agyinbox.go` `codexhook.go`
- [Background tasks and subagents](docs/internals/tasks-subagents.md): read before changing how running tasks and subagents are read, counted or listed. Files: tui `tasks.go` `subagents.go`; transcript `subagentrows.go` `codexsubagents.go`
- [Live sessions and their terminals](docs/internals/sessions.md): read before changing `internal/sessions/`: which sessions run, opening, focusing, resuming, reopening, stopping, closing a tab, or any AppleScript or tmux call. Files: sessions `sessions.go` `tab.go` `taborder.go` `itermapi.go` `reopen.go` `resuming.go` `resumeheld.go` `identity.go` `turnstat.go` `typekeys.go` `branch.go` `events.go` `slack.go`; state `remote.go`; tui `live.go` `remote.go`
- [Launching sessions](docs/internals/launch.md): read before changing `ccs launch`, `launch_session`, ^X N, folder trust, or a launch still starting. Files: sessions `sessions.go` `startasks.go` `trust.go` `parents.go`; state `agytrust.go`; tui `launch.go` `launching.go` `started.go`
- [Restarting and switching agents](docs/internals/restart-switch.md): read before changing `ccs restart`, auto-restart or `ccs switch`. Files: sessions `restart.go` `outdated.go` `switch.go`; mcp `outdated.go`; github `switch.go`; tui `outdated.go` `switch.go`
- [Closing and handing over](docs/internals/close.md): read before changing `ccs close`, `close_session`, ^X K, ^X W or a handover. Files: sessions `close.go` `closed.go` `closegrace.go` `handover.go` `handover_receipt.go`; github `handover.go`
- [Cloud sessions](docs/internals/cloud.md): read before changing `ccs launch --cloud` or cloud rows. Files: sessions `cloud.go`; transcript `cloudlaunch.go`; mcp `cloud.go`; tui `cloud.go`
- [Accounts, cswap and the allowance](docs/internals/accounts.md): read before changing which account a session runs on, `--account`, or the search row's account. Files: sessions `account.go`; transcript `account.go`; tui `account.go`
- [Where the Claude allowance goes](docs/internals/usage.md): read before changing how sessions' use is measured, `ccs usage`, `session_usage` or ^T E. Files: usage `usage.go` `read.go` `readings.go`; mcp `usage.go`; tui `usage.go`
- [PRs: lookups, status and GitHub's limits](docs/internals/github.md): read before changing `internal/github/`, any call to GitHub, or how a PR's status is decided. Files: github `github.go` `ratelimit.go` `offline.go` `etag.go` `callcount.go` `claimedprs.go` `watchinfo.go` `required.go` `owners.go` `prtable.go` `prtext.go`; mcp `prtree.go`; tui `prs.go`
- [ccs watch](docs/internals/watch.md): read before changing the PR watcher, its events, streams, nudges or launchd agent. Files: github `github.go` `streams.go` `catchup.go` `watchruns.go` `watch_cli.go` `watch_upgrade.go` `stop.go` `statusline.go` `subscriptions.go`; mcp `watch_service.go` `events.go`; state `watchstreams.go`
- [PR and thread owners, merge order](docs/internals/claims.md): read before changing `ccs claim`, `ccs depends`, or who opened and merged a PR. Files: github `claimowner.go` `threads.go` `carry.go` `depends.go` `dependref.go` `local.go` `loops.go` `blockers.go`
- [The MCP server and messages between sessions](docs/internals/mcp.md): read before changing `internal/mcp/`, an MCP tool, `ccs sessions` or `send_message`. Files: mcp `mcp.go` `sessions.go` `messages.go` `install.go` `readtail.go`
- [ccs serve](docs/internals/serve.md): read before changing `ccs serve`, its access checks, pages, agent or setup form. Files: mcp `serve.go` `serve_*.go` `access.go` `service.go` `qr.go`; tui `serve.go` `serve_setup.go`
- [Held prompts and their menus](docs/internals/held-prompts.md): read before changing how a permission prompt or question is held, drawn or answered. Files: mcp `hold.go` `hook.go` `permission.go` `hookcalls.go` `serve_prompts.go` `serve_control.go`; tui `held.go` `menu.go` `permmenu.go`
- [Claude Code hooks](docs/internals/hooks.md): read before changing `ccs hook` and its subcommands, the notices a parent gets about a child, or how a lapsed login shows. Files: mcp `hook.go` `hook_owner.go` `hookout.go` `reload.go` `sessionstart.go` `ownerwarn.go` `childturn.go` `loginnotice.go`; sessions `login.go`; transcript `login.go`; tui `hooks.go` `login.go`
- [Triage, reaping and the orchestrator report](docs/internals/triage.md): read before changing how a session is judged busy, idle, stalled or done, reaping, the scorecard or how wide and deep trees may get. Files: mcp `triage.go` `stuck.go` `waituntil.go` `reap.go` `reapcodex.go` `todonudge.go` `report.go` `scorecard.go` `treewidth.go`; sessions `orgtree.go`
- [Session lists](docs/internals/lists.md): read before changing todos and other lists, their MCP tools, notices, how they show in the TUI, or a field in a file an older ccs also writes. Files: sessions `lists.go` `blockers.go` `listkeep.go` `listnotices.go`; mcp `lists.go` `listnotices.go`; tui `lists.go` `hub.go`
- [Decisions](docs/internals/decisions.md): read before changing what ccs records as a decision, how it is read from transcripts, or its files, or how decisions are searched and shown. Files: decisions `decisions.go` `convert.go` `read.go` `redact.go` `log.go` `search.go` `sendback.go` `markdown.go`; mcp `decisions.go` `decisions_cli.go`; transcript `askscan.go`; tui `decisions.go` `decscreen.go` `dectab.go` `decback.go`
- [The orchestrator, session trees and reorg](docs/internals/orchestrator.md): read before changing `ccs orchestrator`, parents and children in the list, closed folds or `ccs reorg`. Files: tui `orchestrator.go` `orchestrator.md` `tree.go` `reorg.go`; state `orchestrator.go`; sessions `parents.go`
- [The TUI's model, ticks and drawing](docs/internals/tui-core.md): read before changing the bubbletea model, a tick, refresh, redraw, popup overlay, scrollbar or the mouse. Files: tui `ui.go` `cli.go` `frame.go` `idle.go` `parse.go` `live.go` `memlimit.go` `theme.go` `regex.go`
- [The session list](docs/internals/tui-list.md): read before changing the list: order, rows, marks, sections, pins, nesting, sidebar. Files: tui `ui.go` `resize.go` `organise.go` `history.go` `closing.go` `birth_*.go`; transcript `teams.go`
- [The conversation preview](docs/internals/tui-preview.md): read before changing how a conversation is drawn, folded, scrolled, selected or linked. Files: tui `preview.go` `steps.go` `selection.go` `codecolour.go`; transcript `steps.go`
- [The ^O popup and the PR screen](docs/internals/tui-prs.md): read before changing ^O, ^G, or acting on a PR from the TUI. Files: tui `hub.go` `practions.go` `prdetails.go` `prrows.go` `board.go` `sidelist.go` `prscreen.go` `prpage.go` `prreview.go` `prbatch.go`; github `practions.go` `prpage.go` `review.go` `mergebatch.go`
- [The message box and turn keys](docs/internals/message-box.md): read before changing sending to a session, labels on messages between sessions, `!` and `/`, pasted images, interrupting. Files: tui `chat.go` `run.go` `runsend.go` `paste.go` `turn.go`
- [What needs the user](docs/internals/waiting.md): read before changing statuses, waiting questions, auto-focus, notifications, the needs-you and away screens. Files: mcp `needsyou.go` `away.go`; tui `wait.go` `stuck.go` `needs.go` `away.go` `notify.go`
- [The web UI inside the TUI](docs/internals/web.md): read before changing ^T B, `web.go`, `webansi.go`, `webmenu.go` or `webui/`. Files: tui `web.go` `webansi.go` `webmenu.go` `webui/app.js` `webui/app.css` `webui/index.html`
- [The real session pane](docs/internals/real-pane.md): read before changing ^T P, `realpane.go` or `borrow.go`. Files: tui `realpane.go`; sessions `borrow.go`
- [Keys, chords and help](docs/internals/keys.md): read before changing any key, chord, hint, `--help` or ? popup entry. Files: tui `palette.go` `stray.go` `ui.go`
- [The demo recording](docs/internals/demo.md): read before changing the list's look, or `demo/`.
- [Reviews of how ccs is to use](docs/internals/ux-reviews.md): read before having Codex, agy or Claude try ccs as a person would, or changing `playground/`.

Design docs and guides:

- [Relay and handoff between sessions](docs/design/relay.md): read before adding anything that starts, messages or hands context to sessions on their behalf, or a background process
- [Using ccs remotely](docs/remote.md): read before changing `ccs serve`, its checks, or anything it can do to a session
- [The real session beside the list](docs/design/real-session-pane.md): read before moving, mirroring or embedding a session's tmux pane or iTerm session in ccs's window
- [Subagent visibility and approval waits](docs/design/subagent-visibility.md): read before changing how triage, ccs watch's session events or the reap rule decide a session is busy, idle, stalled or waiting
- [Answering prompts without an overlay](docs/design/input-prompt-overlay.md): read before adding an overlay or popup for a session's question
