---
title: Codex and agy sessions
read_before: changing anything specific to Codex or agy (Gemini)
---

# Codex and agy sessions

## Codex sessions

- Codex sessions in the list (no file of their own: parsing is `internal/transcript`, which are live, their status and delivery `internal/sessions`): `transcript.ParseCodexFile` reads a rollout (`$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl`) into a `transcript.Conversation` with `Kind` "codex" (see 1), cached in `transcript.ParseCache` and parsed again whole when it changes (`transcript.ParseAppended` hands Codex ones over).
  - (1) session_meta: id, cwd, source
    - turn_context's model
    - user and assistant messages, Codex's own AGENTS.md and environment blocks left out by `transcript.codexHarness`, HTML snippets, Python prompt expressions and a ! command's `<user_shell_command>` kept (`ShellParts`)
    - token_count's context and the window it states, `Conversation.Window`, read through `window()`
    - `CommandExecution` items that are a `transcript.GHPRCall` add the PRs they printed
    - task_started/task_complete for busy
    - tool calls, their results and completed tools count as activity when checking for a stalled turn. They leave the last chat message time alone. Usage updates alone do not reset the stall timer.
- The title is the `ccs launch` name (its launch folder among the workspace roots), else Codex's from `session_index.jsonl` (`transcript.codexThreadNames`).
- `transcript.GetConversations` adds `transcript.CodexRollouts()` to the same worker pool.
- Live: `sessions.CodexLiveSessions` (see 1) is merged into `sessions.ScanSessions` and never kept from an earlier scan (`LiveSession.Codex`): each `codex` TUI (a tty, no subcommand) and its thread, from `resume <id>`, else its `ccs launch` folder (`transcript.CodexWritableIn`: an `--add-dir`, or a resume's `writable_roots`), else the latest rollout in its folder
  - (1) as `sessions.LiveCodexSessions`, stubbed in tests
    - one look shared for `transcript.CodexLiveTTL`
- never a background `codex exec` run or a thread Codex started inside another (see 1) (`transcript.CodexProcCwd`, lsof) written since it started, since Codex doesn't hold the rollout open
  - (1) `codexMeta.CanIdentifyTab` excludes `source: exec` and `codexMeta.Spawned` threads with `parent_thread_id` set, or a `source.subagent` object: spawn_agent's and multi-agent v2's subagents and the approvals reviewer's `guardian_review` threads, which share their parent's cwd and workspace roots, so `CodexThreadFor` and the folder fallback skip them and `CodexLaunchName` gives them no name
    - Codex refuses to resume one by itself, and taking one made the session flip between threads, so ccs watch wrote session_ended for it
- status from the rollout's last turn event (`sessions.CodexStat`, also the fast tick's), and a busy one's oldest call still without its output in `SessionStat.Pending`/`PendingAt` (`rolloutStatus.status`; agy's `AgyStat` sets them from a last planner step with tool calls, since the file was written)
- neither CLI records an approval wait, so `sessions.GuessApproval` (see 1) makes a call open for `ApprovalGuessAfter` (60s), not one of `longByDesign` (`wait`, `sleep`), with no process started under the agent since it began (see 2) `waiting` on `ApprovalProbably` ("an approval, probably"): an MCP call's server is an older child, so a slow MCP call past the threshold reads as a wait too.
- A Codex script (an `exec` custom tool call) is answered after 30s, or its `// @exec` line's `yield_time_ms`, whether or not it has finished (`codexHandBack`). One still open `ApprovalGuessAfter` past that is `waiting` whatever runs under Codex: a prompt in its tab, such as an approval or a connected app's sign-in, stops the clock and is recorded nowhere. Of 18,000 past scripts, none open that long was still running.
  - (1) `approval.go`, applied by the live scans, the fast tick, `DeliverAgy` and `DeliverCodexMessage`, which then queues instead of typing
  - (2) `StartedUnder`, through `proc.PsTree` and `proc.ProcessStartTimes`
    - any doubt keeps it busy
    - stubbed to busy in the sessions, mcp and tui `TestMain`s
- Enter focuses its tab by pid as for Claude
- otherwise `sessions.OpenResumeTab` and the exec-in-place path run `transcript.CodexResumeArgs` (see 1)
  - (1) `codex resume <id>` with `transcript.CodexResumeSandboxArgs`: codex resume refuses `--add-dir` ("Cannot confirm --add-dir in the current workspace before resuming", codex-cli 0.177), so the launch folder of a thread ccs launched and ccs's state folder go in `-c sandbox_workspace_write.writable_roots=[...]` (`CodexWritableRoots`), which it applies
    - `codex fork <id>` takes no extra folders in either form, so a fork gets only the sandbox flags. The argument names the source. When matching a fork by folder, exclude the source and accept just one eligible thread created since the process started. A more recent write cannot identify the fork.
    - every Codex start (`codexSandboxFlags`) also passes `-c approvals_reviewer="<value>"` from `$CODEX_HOME/config.toml`'s top level (`CodexReviewer`; nothing when unset or odd), since a thread keeps the reviewer it was created with and a resume brings it back over the config (threads made with `user` sent every approval to the user while the config said `auto_review`)
    - the launcher quotes any flag holding a `"`
    - a new launch keeps `transcript.CodexSandboxArgs`' `--add-dir`, which Codex records as the thread's workspace roots
- The message box tries typing first when safe. A successful `codex queue` confirms only queue acceptance. A busy session gets the message when its current turn ends. CCS checks new user inputs against the complete outgoing text, including pasted image paths. A matching `user_message` event or a single `input_text` in a user message can confirm it even when the preview omits that input.
- Several Codex sends can wait for evidence at once. Each fresh input confirms one matching send, oldest first. A later failure returns only its own draft. The box shows the count still waiting, including any unconfirmed sends.
- rename, delete and prune are refused with a grey note.
- A Codex row's grey line starts `codex`, the preview header has `Agent: ⬡ codex`, and `transcript.SearchTextOf` adds the kind so `codex` matches.
- Nesting: a `codex exec` seen running is linked to the live Claude session its process descends from (see 1), and `spawnParent` uses that link first
  - (1) `sessions.NoteExecs`, from each live tick, as for every one-shot run (below): one `proc.PsTree` listing (pid, ppid, command; `sessions.codexExecArgs` finds the subcommand past option values), the parent chain walked to the nearest live session's pid, the thread being the newest exec rollout in the run's folder begun since it started
    - kept in `oneshot-parents.json` beside the marks via `sessions.ExecParentOf`, so it holds after the run exits and across restarts (an older ccs's `codex-exec-parents.json` is read, never written)
- a run ccs never saw alive falls back to `transcript.IsSpawn` counting `codex exec`, so one whose prompt is on the command line nests under the Claude session that ran it
- one whose prompt is in a file (codex-delegate's `codex-run.sh -f`, which `transcript.StartsCodex` counts too) goes to the session whose Bash, its own or a subagent's (`transcript.SubagentSpawns`, read incrementally), started codex closest before the run began, within `codexStartWindow` (`runStarter`, only sessions active then).
- Codex liveness for a claim (`sessions.CodexLive`) is a codex TUI on the thread (`LiveCodexSessions`, so one resumed by hand keeps its claims), else a running process for a session ccs launched (see 1), else its transcript written within `sessions.CodexIdle` (12 hours): Codex sessions in VS Code or the desktop app have no TUI process to tie the thread to, so a process-based check would drop their claims
  - (1) no process is final only when the process list could be read: Codex's sandbox refuses ps, and a Codex session's own `ccs prs` once pruned every Codex claim
- a subagent's `ParentID` (session_meta source.subagent.thread_spawn.parent_thread_id) is its parent in `spawnParent`.
- `ccs mcp` lists them with `kind codex` and how to resume them.
- Both glyphs are one cell in tmux (`narrowSymbols`)

## Codex's questions

- Codex's questions (`internal/transcript/codexasks.go`, `internal/mcp/codexhook.go`), as agy's: a `function_call` to one of `CodexQuestionTools` (see 1) is an `Ask` (`codexAsks.noteCall`, `CodexQuestions`), its output read by `noteOutput` ("Tool call blocked by PreToolUse hook: " with `AnsweredInCCS` and `A<n>:` lines is `InCCS`, another refusal a failure).
  - (1) `request_user_input_async`: `{questions: [{title, options: [labels]}]}`, output `{"accepted":true}` at once, the answer later a user message `<send_user_message_question_reply>[{answer, question, questionItemId}]` naming the call id, `codexAsks.noteReply`
    - `request_user_input`: `{questions: [{id, header, question, options: [{label, description}]}]}`, its output the answers
- `Questions()` gives agy's and Codex's last unanswered one unless the user wrote since (`pendingAskQuestions`).
- `sessions.CodexStat` is `waiting` while `rolloutStatus` holds a question call with no output (held) or an asynchronous call whose output has a top-level boolean `accepted` set to true, until a reply or a typed message. A synchronous answer or a failed call ends that wait even if its text contains the word “accepted”.
- `ccs hook codex-question` (`codexQuestionHook`, `codexAskRequest`, through `agyHold` and `agyAnswerReason`) prints Codex's `hookSpecificOutput` deny with the answers, or nothing to let Codex show it
- `ccs hook install|uninstall --codex` (`editCodexHooks`, `writeRawObject` keeping each entry's text and place, since Codex trusts hooks by place) manages its entry, last in `codexHooksPath` (`$CODEX_HOME/hooks.json`, `CodexHookInstalled`; `codexHookOn` in tui, stubbed)
- Codex runs it only once approved in `/hooks`

## Codex claims

- Codex claims: `codexSession` is in `internal/github`, the rest in `internal/sessions` (see 1), `sessions.CodexThreadFor` (a launch's thread), `sessions.CodexLive` (a launched thread's codex process is running, else its transcript written within `sessions.CodexIdle`), `sessions.CodexQueue` (`codex queue --thread`, how nudges reach Codex, `sessions.CodexNudgeNote` first).
  - (1) `ccs claim` inside Codex, from `CODEX_THREAD_ID`, since Codex's sandbox runs no `ps`
    - named by `transcript.CodexLaunchName`, the launch folder among the transcript's `runtime_workspace_roots`, else `sessions.CodexThreadName` from `session_index.jsonl`
- A `github.PRClaim` with `Kind` codex is keyed by `Thread`, with no pid.
- Tests point `transcript.CodexHome` at a temp folder and stub `sessions.CodexQueue`

## Codex subagents

- `transcript.CodexSubagentsOf()` / `CodexSubagentRunning()` / `codexSubagentLines()` (`internal/transcript/codexsubagents.go`, `internal/tui/tasks.go`) - a Codex thread's subagents (spawn_agent) are threads of their own whose rollout's session_meta names the parent (`ParentID`).
- `CodexSubagentsOf` keeps an index of parent to rollouts (`codexSubagentIndex`, rebuilt at most every `codexSubagentsTTL` (2s) or when `CodexHome` changes, from the rollouts written within `SubagentCallMax`, each one's session_meta read once; `ResetCodexSubagents`, also from `DropParseCache`, forgets it) and parses each through `ParseCodexFile`
- a subagent's name is its `agent_path`'s last part, else its nickname, else its topic.
- Running (`CodexSubagentRunning`): its own turn open (`CodexBusy`) and written within `SubagentIdle`, or quiet inside its parent's open turn up to `SubagentCallMax`.
- Measured on real rollouts: every line a subagent wrote came while its parent's turn was open, so the parent shows busy throughout.
- `runningSubagents` (the header's ◆N), `subagentLines` (running ones, then idle and finished counts) and `sessionRow` (`ccs sessions`, `list_sessions`, triage) use it for a Codex conversation, whether or not ccs sees its process (VS Code).
- agy records no parent links (`conversation_parents` and `parent_conversation_id` empty), so it has none

## agy steps and status

- agy sessions' steps and status (`internal/transcript/agy.go`, `internal/sessions/agy.go`): agy writes each step's record to `brain/<id>/.system_generated/logs/transcript.jsonl` once the step is done, its `created_at` when the step began (measured with agy 1.5.18).
- A `PLANNER_RESPONSE` (thinking, a reply, tool calls) is followed by one result record per call in the calls' order (`GENERIC`, `RUN_COMMAND`, `VIEW_FILE` and the like; `ERROR` status for a failed call, `Command exited with code N` in a command's content, `RUNNING` for a background command), and a turn ends with a `PLANNER_RESPONSE` with no tool calls (`AgyFinal`), written as it ends, so the file's time is that turn's end.
- `ParseAgyFile` follows them with `agySteps`: each call through `agyTool` (`agyToolNames`: run_command as Bash with its command, the file tools as Read/Edit/Write with their path only, grep_search, list_dir, else agy's name with its `toolSummary`), its result marking `ToolUse.Failed` (`agyFailed`; drawn as a red `· failed`)
- thinking as a `Thought` tool line, `<duration> · <topic>` (`agyTopic`, the bold heading agy shows beside "Thought for"), the duration from the step's start to the next record's, filled in by `stepEnd`
- output tokens through `NoteOutput`, for the working line
- and `noteTurnEnd` from the prompt to the file's time for the last turn when it is over, and for an earlier turn to its last reply's start (nothing records when that reply was done, so it is a few seconds short, and that reply's thinking has no duration).
- `AgyStat` (the live tick, the fast tick, `ccs sessions`, `session_triage`): conversation_summaries.db's status first, then the tail (`AgyRecordBusy`; `AgyAsking`, an `ask_question` call with no result yet, is waiting, inferred from the record order and not yet seen live)
- `Since` is the turn's prompt while busy (the later of the db's `last_user_input_time`, `AgySummary.LastUserInput`, and the tail's last `USER_INPUT`), the file's time after a final reply, else the last record's start.
- `setStat` leaves agy's busy alone, as Codex's

## agy -p runs

- `agy -p` runs (`internal/transcript/agy.go`): agy's own log of each process (`log/cli-*.log`) says `Print mode: conversation=<id>` (`AgyPrintRuns`, cached per log file)
- agy keeps only its latest logs, so a run whose log is gone is one agy never titled, with no prompt in `history.jsonl` and its `preview` still the first prompt's start (`agyUntitledRun`).
- Either sets `Conversation.AgyPrint` and `Spawned`
- a second `USER_INPUT` makes it not headless.
- `findSpawnParent` matches the prompt (less the `/plan ` that `--mode` puts before it, `agyPrompt`) against `IsSpawn` commands, else `runStarter` with `transcript.StartsAgyPrint` (`agy … -p|--print|--prompt`, never `--prompt-interactive`) within `agyStartWindow` (2 minutes: agy signs in before it records the prompt), the session's own Bash and its subagents' (`SubagentSpawns`).
- A long prompt record is cut to `<truncated N bytes>`, which can take `</USER_REQUEST>` with it
- `agyUserText` then keeps what's before the cut, so the topic is the prompt and not the id.
- A running one is found by its process (`transcript.AgyPrintProcs` in `agyprint.go`, from the shared listing): print mode by its own arguments (`IsAgyPrint`, `-p=…` too), its conversation by the presence lock it holds open (`AgyOpenLocks`, lsof on those pids only).
- agy names its logs by the second, so runs started together share one log that names only one of them, and none has a summary row until it ends: the log alone misses the rest.
- A run whose conversation can't be read is left alone, never guessed. A conversation found is kept for the process's life, so lsof runs again only for a new run.
- Conversations seen running as `agy -p` are kept in `agy-print-runs.json` (90 days), and `ParseAgyFile` corrects a cached copy parsed before the run was seen.
- `AgyLiveSessions` lists a running one as `LiveSession.Print`: always busy until it exits, never waiting (`agyPrintStat`, from `AgyStat` too), and `DeliverAgy` types nothing into it.

## One-shot runs and what started them

- `sessions.NoteExecs` links each running codex exec, `agy -p` and `claude -p` (a session file's entrypoint `sdk-cli`) to the nearest live session its process descends from, however many scripts sit between.
- The starter is noted when a run is first seen (`ExecParents.starter`), so a script that exits before the run has a session loses nothing.
- It asks for a listing only when a run it hasn't linked yet is there (or a codex process may be), and shares the tick's own.
- `spawnParent` takes that link before the prompt match, which stays for runs ccs never saw running.
- `ccs sessions`, `list_sessions` and triage show it as the run's parent (`sessions.ExecParentNames`, the record read afresh, since the list writes it) unless a launch record names one.
- A triage row of one has `oneShot`: never closed by the reaper, nor counted in its parent's tree width.

## agy's questions

- agy's questions (`internal/transcript/agyasks.go`, `internal/mcp/agyhook.go`): an `ask_question` call (see 1) is kept as an `Ask` (`noteAgyAsk`), so the preview draws it as Claude's (nothing for the call, "Answered agy's questions" where its result lands, `renderAskAnswerBy`), `read_session` lists it and `Questions()`/`PendingAsk` give its last unanswered one for the bottom pane and `ccs sessions`.
  - (1) its `questions` argument a JSON string of `{question, options (labels), is_multi_select}`, `AgyQuestions`
- Its result (`noteAgyAnswer`) is agy's `A<n>: answer` lines (choices and a write-in joined by ", "), or, answered from ccs, an `ERROR` record whose error holds `AgyAnsweredInCCS` and the same lines (`Ask.InCCS`, notes as ` (note: …)`), else a failure (cancelled).
- agy has no API ccs can answer through (its HandleCascadeUserInteraction needs a CSRF token hooks never get) but runs PreToolUse hooks for ask_question before showing it: `ccs hook agy-question` (`agyQuestionHook`, `agyAskRequest`, `agyHold`) hands it to the holder as an AskUserQuestion with `hookRequest.Agent` "agy", checks the reply with `hookDecision` and prints `{"decision":"deny","reason":…}` (`agyAnswerReason`), or `allow` (agy then shows it) when let go, unheld or anything is off
- nothing for another tool.
- `ccs hook install|uninstall --agy` (`editAgyHooks`, order kept by `orderedObject`) manages the `ccs-ask-question` entry and the `ccs-inbox` one (`agyHooks`) in `agyHooksPath` (`~/.gemini/config/hooks.json`, `AgyHookInstalled`).
- The hold never settles an agy prompt by status (`settled`: only its session ending), since its tab shows nothing while held
- `HeldPrompt.Agent` makes the pane's header say `held here · ^X O sends it to its tab` (`paneHeaderFor`) and ^X O let it go (the `mac` choice) as it opens the tab.
- `notHeldWhy` says `run ccs hook install --agy` while `agyHookOn` is false (stubbed in tests)


### Long Codex turns

The first status read doubles its lookback until it finds a turn event and a typed user message, or reaches the start. Questions can outlive a turn. Each cached rollout keeps its turn, unanswered questions, outstanding calls and the offset after the last newline. Later ticks check file identity, size and the previous end before reading appended lines. A missing rollout, incomplete record or unknown turn counts as busy without a start time, so automatic close waits and delivery uses the queue.
