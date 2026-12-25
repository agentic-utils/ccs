---
title: Subagent visibility and approval waits
status: built (S1, S2, A1, S3)
read_before: changing how triage, ccs watch's session events or the reap rule decide a session is busy, idle, stalled or waiting
---

# Subagent visibility and approval waits

Two ways ccs misreads what a session is doing:

1. A Claude Code session whose turn has ended but whose work carries on in subagents can show as `idle` or `stalled` in `session_triage`, and `ccs watch` then writes `session_stalled` or `session_done` for it. The reap rule can even close it, taking its running agents with it.
2. A Codex or agy session waiting for the user to approve a tool call (an MCP tool, a command) shows as `busy`, so nobody is told it needs them.

This note lists where each comes from on `main` (6572880), the options, and a recommendation.

> Every limit below (10 minutes, 2 hours, 15 minutes, an hour) counts time the machine was awake (`state.AwakeFor`), not wall clock: a night asleep makes nothing idle or stalled. A busy turn with no tool call open and no subagent running is judged by `sessions.UnansweredAfter` (20 minutes) instead of the hour: it waits on Claude, not on work.

## How it works today

- `transcript.SubagentsOf` (`internal/transcript/transcript.go:2411`) globs `<session>/subagents/agent-*.meta.json`, reads `finished` from each meta.json and the transcript's modification time as `LastWrite`.
- `transcript.SubagentRunning` (`internal/transcript/status.go:38`): not finished, started by the current claude process, and its transcript written within `SubagentIdle` (10 minutes, `transcript.go:2353`).
- `sessionRow` (`internal/mcp/sessions.go:153-158`) counts running tasks (`RunningTasks`) and running subagents into `SessionRow.Tasks` and `.Subagents`.
- `classify` (`internal/mcp/triage.go:275`) puts a session that isn't `busy` or `waiting` and has `Tasks > 0` or `Subagents > 0` in `waiting_on_external` (`triage.go:314-319`). Only `idle`, `stalled` and `done` produce events (`sessionEvents`, `triage.go:589-601`) or let the reap rule close a session (`reap.go:136`, and `reap.go:142` for counted tasks and subagents).

So the buckets are right whenever the counts are. The gaps are in the counting.

## Gaps

### G1. Workflow agents are never counted

A `Workflow` tool run keeps its agents in `<session>/subagents/workflows/wf_<id>/agent-<id>.jsonl` with a meta.json beside each, plus a `journal.jsonl` for the run. `SubagentsOf` globs only the top folder, so none of them is seen. The PR and artifact readers already walk `workflows/*/` (`github.subagentPRs`, `transcript.ArtifactsOf`); the status code doesn't.

On this machine there are 115 workflow agents in one run folder, and their meta.json has no `finished` key at all (keys: `agentType`, `description`, `model`, `requestNonInteractive`, `requestShape`, `spawnDepth`, `workflowPhase`). Globbing them as they are would make every workflow agent ever run look alive. The run's `journal.jsonl` does say: each agent has a `started` line (with `agentId`) and later a `result` or `failed` line (541 started, 320 result, 2 failed, 17 launched across the local runs).

The `Workflow` call itself is not a background task either: `noteCall` (`transcript.go:2260`) tracks only `Bash` and `Monitor`, so a session whose only outstanding work is a workflow has `Tasks == 0` and `Subagents == 0`.

Effect: a session that hands its work to a workflow and ends its turn is `idle`, then `stalled` after `--stall-after`, and, if it has a parent and no open todos or PRs, reapable. Closing it stops the workflow.

### G2. A subagent in one long tool call counts as idle

`SubagentRunning` needs a transcript write within 10 minutes. A subagent writes its `tool_use` line and then nothing until the result, so one running a long build, a test suite or a slow `gh run watch` goes quiet. After 10 minutes it counts as an idle teammate, the parent's `Subagents` drops to 0, and the parent falls to `idle` and then `stalled`. `SubagentIdle` exists to tell a teammate waiting for work from one working, and a teammate waiting for work has ended its turn, which a subagent with an unanswered tool call hasn't.

### G3. Codex and agy subagents aren't counted for their parent

- Codex subagent threads have `ParentID` (`session_meta.source.subagent.thread_spawn.parent_thread_id`) and nest in the list, but `sessionRow` counts only Claude Code's `subagents/` folder, so a Codex parent never has `Subagents > 0`. Codex subagents have no TUI process, so they aren't in the live set and get no triage row of their own either.
- agy keeps a `conversation_parents` table in `conversation_summaries.db`; ccs doesn't read it. It is empty on this machine, so whether agy uses it for subagents today is unmeasured.

Whether a Codex parent's turn stays open (`task_started` with no `task_complete`) while its subagents run, which would make it `busy` and hide this gap, is also unmeasured.

### G4. Codex shows an approval wait as busy

`CodexStat` (`internal/sessions/sessions.go:2687`) reads only `task_started`, `task_complete` and `turn_aborted`. Codex's rollout doesn't record approval requests at all: across the 241 rollouts written in the last 30 days here, no event or item type mentions approval, elicitation or a request (the payload types are `item_completed`, `token_count`, `message`, `custom_tool_call` and its output, `reasoning`, `function_call` and its output, `agent_message`, `task_started`, `task_complete`, `turn_aborted`, `thread_settings_applied`, `additional_tools`, `configuration_update`). A call waiting for approval is a `function_call` or `custom_tool_call` with no output yet, which is exactly what a running call looks like. ccs keeps no pending call for Codex at all (`Conversation.Pending` is set only by the Claude parser, `transcript.go:800`).

### G5. agy shows an approval wait as busy

`AgyStat` (`internal/sessions/agy.go:218`) is `waiting` when the summaries row's status contains `WAITING`, or when the last record is an `ask_question` call. Here the summaries table holds only `CASCADE_RUN_STATUS_IDLE` (21 rows) and an empty status (4); `WAITING` has never been seen. agy writes a step's record only when it is done (`transcript/agy.go:77-85`), so a `PLANNER_RESPONSE` with tool calls as the last record is `busy` (`AgyRecordBusy`, `agy.go:418`) whether the call runs or waits for approval.

## Options

### Subagents (G1 to G3)

**S1. Read workflow runs.** In `SubagentsOf`, also read `subagents/workflows/wf_*/`. An agent is running when its run's `journal.jsonl` has its `started` line and no `result` or `failed` for the same `agentId`, it began under the current claude process, and the journal or its transcript was written within a bound (so a run killed with its process doesn't count forever). Also note a `Workflow` call as a task (`noteCall`/`noteResult`), ended by its `<task-notification>`, so the run counts even between agents.
Cost: one more glob per session with a `workflows` folder, and the journal read incrementally (it is append-only). The quiet-session shortcut in `SubagentsOf` must include the workflows folder's time. The wording of the `Workflow` tool's result, which `noteResult` would match, needs measuring on a real run before it is relied on; the journal alone covers the case without it.
Leaves: G2, G3.

**S2. A pending tool call keeps a subagent running.** Track whether a subagent's transcript ends in a `tool_use` with no `tool_result` (the incremental reader `SubagentConv` already parses these transcripts for list rows), and count such a subagent as running past `SubagentIdle`, up to a cap (2 hours, longer than any foreground tool's own timeout) so a subagent whose process died mid-call stops counting.
Cost: `SubagentsOf` reads only meta.json and file times today; this needs the tail of each unfinished subagent's transcript, a seek and one short read per subagent per TTL, and only for those past `SubagentIdle`.
Leaves: G1, G3.

**S3. Count Codex subagent threads.** For a Codex parent, count child threads (`ParentID` equal to its id) whose rollout is mid-turn (`CodexStat` busy) as running subagents, and look at agy's `conversation_parents` the same way once a populated table has been seen.
Cost: needs the Codex rollouts indexed by parent, which `GetConversations` has but the live-only loads (`LoadLive`) don't. Worth doing only once G3's open question is measured.

**S4. Trust nothing below the session: a quiet session with any recent descendant write is busy.** Treat any write under `<session>/` in the last N minutes as activity. Simplest, but it can't tell a finished run from a running one, never says what it waits on, and a finished workflow keeps the session "busy" for N minutes after.

### Approval waits (G4, G5)

**A1. Pending call plus process check.** Track the open call for Codex (`function_call`/`custom_tool_call` without output) and agy (the last `PLANNER_RESPONSE`'s calls). After a short grace (about 15 seconds), a pending shell command call with no child process under the agent's pid (`proc.PsTree`, which the live tick already lists) is waiting on approval: Codex runs an approved command as a child. An MCP call can't be told this way, since its server is a long-lived child either way; it would be `waiting` with `WaitingFor: "an approval, probably"` once pending longer than a threshold (about 60 seconds), and the reason would say it's a guess.
Cost: small, using data ccs already reads. Misreads a slow MCP call as a wait after the threshold, and a command that hasn't spawned yet within the grace.

**A2. Read the terminal.** For a Codex or agy session with a tmux pane or iTerm tab (ccs finds both already), read the visible screen (`tmux capture-pane -p`, iTerm's API `get_buffer`) when a call has been pending a few seconds, and match the approval prompt.
Cost: certain when it matches, but tied to each CLI's prompt wording, which changes between versions; no answer for sessions without a terminal (VS Code, the desktop apps); one more read of what's on screen, which ccs otherwise never does.

**A3. Ask upstream to record it.** Codex's rollout and agy's summaries already have the place for it (`WAITING` exists in agy's status names). Until then, nothing changes.
Cost: none here; fixes nothing now.

## Recommendation

Build **S1 and S2 now**, and **A1** for approval waits, as two PRs:

1. S1 + S2: G1 and G2 are the cases that write false `session_stalled` and `session_done` events and can let the reap rule close a working session. Both read files ccs already finds, and the journal gives an exact answer, not a guess. Tests: a made-up session folder with a workflow run (agents started, one finished, one failed), a subagent with an open tool call past `SubagentIdle`, and one past the cap; triage buckets and `sessionEvents` over them.
2. A1, with the guess named as such in `WaitingFor` and the triage reason, so a wrong "waiting" costs a look at a tab rather than a missed question. A2 stays a later step if A1's MCP guess proves noisy.

Measure before building S3: run a Codex session that spawns a subagent and see whether the parent's turn stays open. If it does, G3 is already covered by `busy`.

## What was built

Bharat chose S1 + S2, then A1.

- **S1 and S2** ([#481](https://github.com/agentic-utils/ccs/pull/481)). One change from the plan: a real run showed the `Workflow` call's result starts "Workflow launched in background" and its end arrives as an ordinary `<task-notification>` with the call's `<tool-use-id>` and a `<status>`. So the run is a background task (kind `workflow`) from launch to that notification, which covers its agents and the gaps between its phases exactly, and the journal isn't read. Workflow agents are neither listed nor counted as subagents. A subagent quiet past `SubagentIdle` whose transcript ends with an unanswered `tool_use` (`Subagent.OpenCall`) keeps running up to `SubagentCallMax` (2 hours).
- **A1**. `CodexStat` and `AgyStat` record the open call (`SessionStat.Pending`, `PendingAt`), and `sessions.GuessApproval` makes a call open for 60 seconds with nothing started under the agent's process since `waiting` on "an approval, probably". Codex's `wait` and `sleep` are left out, since they run long with no process by design. Any doubt (no pid, no process listing, an unknown start time) keeps it busy. The same guess stops ccs typing into a Codex or agy tab that is probably showing an approval prompt, where typed keys could answer it: a Codex message goes through `codex queue` instead, and agy's is refused as for a question.
- **S3**. Measured first, read-only, on this machine's rollouts: 102 Codex subagent threads, 10,724 lines, and none written while its parent's turn was closed, so a Codex parent stays `busy` while its subagents run and G3 never hid a working session. Each subagent's rollout records its own turns (all 102 end on `task_complete`), so its `CodexBusy` says exactly whether it runs. `transcript.CodexSubagentsOf` indexes the rollouts written within `SubagentCallMax` by parent (each session_meta read once), and a subagent runs while its turn is open and it wrote within `SubagentIdle`, or while its parent's turn is open too, up to `SubagentCallMax`: that keeps a subagent quiet in one long call counted, and keeps counting right if a later Codex lets the parent end its turn while subagents carry on. The count feeds the preview's ◆N and Subagents lines and `SessionRow.Subagents` (`ccs sessions`, `list_sessions`, triage). agy: `conversation_parents` is still empty here and no summary row has a `parent_conversation_id`, so agy is left out.
