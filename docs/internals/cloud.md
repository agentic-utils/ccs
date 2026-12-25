---
title: Cloud sessions
read_before: changing ccs launch --cloud or cloud rows
---

# Cloud sessions

## Cloud sessions

- Cloud sessions (`internal/sessions/cloud.go`): `ccs launch --cloud` and `launch_session`'s `cloud` (`LaunchOpts.Cloud`, `LaunchCloud`; `launchSession` refuses Cloud) run `claude --cloud <briefText> --name <name> --permission-mode auto` (`cloudArgs`: auto mode, since `--settings`' `defaultMode` is ignored there) in the folder under a pseudo-terminal (see 1), take the id from the printed `https://claude.ai/code/session_…` (`CloudIDIn`, after `transcript.CleanText`), and record `CloudSession` (name, id, URL, parent from `CallingSession` or `DefaultLaunchParent`, start, cwd, repo) in `cloud-sessions.json` beside the marks (see 2).
  - (1) `RunCloudCLI`: BSD `script -q <log> <cmd…>`, util-linux `script -q -e -c`, at most `CloudWait`, output to `cloud.log` in the launch folder
    - stubbed in every `TestMain`, never the real one in tests
  - (2) `CloudPath`, `WithCloud`: flock, unique temp file, `CloudKeep` 30 days
    - `LoadCloud` cleans
- The folder must have a github.com origin (`GitHubRepoOf`, stubbed)
- a name launched in the last day is refused.
- Claude Code exposes no cloud session state locally (`claude agents --json` lists local ones only), so its status is only `cloud`.
- `ScanSessions` drops the session file `claude --cloud` writes while it runs (`cloudLaunchPIDs`, `IsCloudLaunch` on each candidate's own arguments from `proc.Argv`, never a listing's text split on spaces, which would read a brief mentioning `--cloud` as the option and drop that session; unreadable arguments mean not a launch).
- List rows: `internal/tui/cloud.go` (see 1).
  - (1) `cloudRowID` `cloud:<id>`, `cloudRowConv` with one message holding the address, so the preview links it and ^O lists it
    - `applyCloud` once `reloadParents` read a change, `m.cloud`, `cloudDirty`
    - nested by `sessions.CloudParents`, records with `Source` `cloud` merged into `m.launchRecs` and never written to launch-parents.json
    - `cloudActive` for `cloudActiveFor` (12h) counts as running
    - Enter `cloudOpenCmd` through `openURL`
    - ^X K `dismissCloudCmd` (`sessions.DismissCloud`, stubbable as `dismissCloud`, at once: it sets `CloudSession.Dismissed`, the record kept so `transcriptClouds` never adds it again, and every view reads `CloudFile.Shown()`; `applyCloudDismissed` drops the row at once)
    - `refuseSubagent` says `cloudNote`
    - the glyph `☁`, `transcript.KindCloud`
- `ccs sessions`, `list_sessions` and `session_triage` add the last `cloudShowFor` (7 days) of them (`internal/mcp/cloud.go`: `withCloudRows`, `cloudList`, `withCloudTriage` as `waiting_on_external`; kind `cloud`, `url`, `repo`; never in ccs watch's session ticks).
- `ccs watch` reads each pull's body (`WatchedPR.CloudSession`): a PR no local `gh pr create` opened whose body links a cloud session is `OriginCloud`, `OpenedBy` that session (named when recorded, `cloudOpeners`), and `claimOpeners` claims it for the recorded parent, by id or name, while that runs.
- Hand-back: `LaunchCloud` finds the parent first (`cloudParent`: `CallingSession`, else `DefaultLaunchParent`) and its claude.ai id (see 1)
  - it refuses before running anything when there's no parent or no id (saying to turn on `/remote-control` there), unless `LaunchOpts.NoHandback` (`--no-handback`, `no_handback`, both refused without cloud)
  - it puts `handbackText` before the ask (after the preamble): send the parent `started: <name>` first with the claude-code-remote MCP server's `send_message` to that id, on a refusal with a `content_digest` call `confirm_repository_trust` and resend once approved, hand back when finished, and say so if a send still fails.
  - (1) `BridgeIDOf`, `bridgeIDOfFile`: the running session's file's `bridgeSessionId`, set while Remote Control is on
    - stubbed to "" in every `TestMain`
- The id is kept as `CloudSession.ParentBridgeID`
- ccs never turns Remote Control on for the caller.
- `--cloud`'s brief starts with `CloudPreamblePath` (`cloud-preamble.md` beside the settings) in `PreamblePath`'s place when it exists (`preambleFor`).
- Cloud sessions a session launched itself (`internal/transcript/cloudlaunch.go`): `trackTools` notes each Bash call `IsCloudLaunchCmd` (`claude … --cloud`, or `cloud-launch` anywhere in it) as a `cloudPend` (see 1), and `noteCloudResult` gives a later tool result's new addresses (`CloudIDs` over every text block) to them: all of the call's own result, else one per launch, oldest first, within `CloudLaunchWindow` (15m), so an address with no launch before it never counts
  - (1) `noteCloudCall`, name from `CloudLaunchName`: `--name`/`-n`, else a `.md`/`.txt` argument's stem
- kept as `Conversation.CloudLaunches` through the incremental parse.
- `sessions.RecordTranscriptClouds` (see 1) runs from the TUI's `startRefresh` (`recordTranscriptClouds`), `ccs mcp`'s loads (`recordClouds` in `Main` and `LoadLive`) and `WatchSessions`.
  - (1) `transcriptClouds`: an id already recorded wins
    - parent `ParentID` the conv, `Parent` its name when it has a custom title
    - `cloudShortName`, else `idName`: cloud- and the id's last 8 characters, since ids start alike
    - `LoadCloud` renames a transcript record an older ccs named by the id's start, `oldShortName`
    - `Source` `SourceTranscript`
    - under `WithCloud`, no lock when nothing is new
- `CloudParents` and `claimOpeners` take a record with only a `ParentID`
- a record with no `Repo` leaves it out of every view
