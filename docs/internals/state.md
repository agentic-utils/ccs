---
title: Files, logs, crash records and shared state
read_before: changing internal/state/, where ccs keeps a file, or records two processes write
---

# Files, logs, crash records and shared state

## Where files and logs live, crash records

- `internal/state` - where ccs keeps its files and logs: `SettingsPath`, `MarksPath`, `UpdateLogPath`, `ActivityLogPath`, `LogUpdate`, `LogActivity`, `AppendLog`, and `Version`, the running release (set by `tui.Main`, read everywhere)
- `crash.go`: `InstallCrashLog`, first thing in `tui.Main` for every process and command, points `debug.SetCrashOutput` at a spool file of its own (see 1), and `SweepCrashes`, run by every start, claims each file whose process has gone (by rename; a file of this pid that isn't its own predates an exec, an update's restart) and appends it to `CrashLogPath` (`crash.log` beside the update log, 0600, `.1` at 1 MB) with a `=== <time> crash · ...` header when the runtime wrote anything after that line, removing it either way.
  - (1) `CrashSpoolDir`, `<pid>-<nanos>.log`, 0600, its first line the time, version, pid and command
- `RecordPanic` appends a panic ccs recovered: `transcript.RecoverWorkerValue` (`recovered`) and the TUI's `guarded` model (`internal/tui/crash.go`: Init, Update, View and every command, batches and sequences included, `crash`), which records and panics again so bubbletea still restores the terminal and prints it.
- `UnseenCrash` gives the newest `crash` entry not yet mentioned (`crash.seen`), so the header's note (`unseenCrashNote`) shows once.
- Nothing goes to stdout (`ccs mcp`'s protocol stream).
- `records.go`: every JSON file ccs reads, changes and writes back goes through `ReadRecord` (see 1) and `SaveRecord` (see 2), which looks at the file it is about to replace: a damaged one is first copied to `<name>.damaged-<UTC time>` (`keepAside`: O_EXCL, 0600, the newest `damagedKeep` 5), one that can't be read, now or when this process last read it (`unread`), or can't be kept aside, is left and the save refused, logged once (`logOnce`).
  - (1) missing or empty is no error
    - `ErrDamaged` when it doesn't parse, with what parsed in v
    - anything else is `Unreadable`, on which a `WithX` returns before its callback
  - (2) or `ReplaceRecord` with bytes of its own: settings, stats counts, the open-sessions record
- `KeepCopy` keeps a good file about to be rewritten from a damaged one (`WithLists`: the notes and blockers).
- The user is told once: `OnDamaged`, which only `tellDamagedOn` (tui/cli.go) sets, for a command (never `bg.*`) with its stderr on a terminal, prints `Damaged.Text`
- otherwise a line in `damaged.unseen` beside the logs waits for `TakeDamaged` (a rename, so one process gets it), which the list asks for at startup and with each `checkHooksCmd` (`m.damaged`, `damagedNote` in the header, the text in ? help).
- A new record file uses these and gets a line in `recordHolds`
- `github.WriteJSON` is only for caches and files nothing writes back
- `awake.go`: how long the machine was awake, the one place ccs asks.
- `SleepClock` (a var, stubbed at no sleep in every `TestMain`) is the time asleep since boot from the kernel's two clocks (`sleepclock_*.go`: macOS CLOCK_MONOTONIC_RAW less CLOCK_UPTIME_RAW, Linux CLOCK_BOOTTIME less CLOCK_MONOTONIC).
- Within a process, `MarkSleep()` then `Slept()`.
- For a time read from a transcript or a file, `Awake(from, to)` (`AsleepBetween`, a var tests stub with a made-up sleep) adds up the samples in `sleep.json` beside the settings, noted by `NoteSleep` from the TUI's live tick and every triage, at most one a minute of awake time across all ccs processes, kept `sleepKeep` (8 days).
- Where the samples don't pin a sleep down, as much as could have been is counted asleep
- a stretch mostly asleep with at most `darkWake` (5m) awake counts wholly asleep (a shut Mac wakes for seconds every few minutes), and so does time off between two boots.
- `AwakeFor(from, to, d)` (at least d awake) and `AwakeAgo(now, d)` (the time d of awake time before now) are how everything that calls a session idle, stalled, hung, overdue or stuck starting compares times: triage (`IdleSeconds`, `quietTurn`, `HungAfter`), the reap and auto-restart holds, todo nudge gaps, `SubagentIdle`/`SubagentCallMax`, `OverdueWake`, `GuessApproval`, `StartingGrace`, and `orchestrator-report`'s stalled minutes, response and done to close.
- Never compare those with `now.Sub`
- `idle_since` and other times shown stay wall clock
