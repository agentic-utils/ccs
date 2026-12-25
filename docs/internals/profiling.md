---
title: Profiling a running ccs
read_before: changing internal/profiling/, ccs profile or the profile_ccs tool
---

# Profiling a running ccs

## Profiles of a running ccs

- `internal/profiling` - `ccs profile` and the `profile_ccs` MCP tool: profiles of a running ccs with nobody at the keyboard.
- `Serve(role)` (the TUI, `ccs watch`, `ccs mcp` and `ccs serve` each, from `serveProfiles` in tui/cli.go; the TUI stops it after `p.Run`, which writes a profile it's recording) listens on `SocketPath(pid)`, `<pid>.sock` in `SockDir` (`profile/` beside the settings, 0700, `proc.TrustedDir`; a var, since tests' temp folders are too long for a socket path), 0600
- `sweepStale` drops gone pids' sockets.
- `handle` drops a peer that isn't this user (`proc.SameUser`), reads one JSON line (at most 4KB: `info`, or `start` with only `kind` and `seconds`, checked by `CheckRequest`: cpu, heap or trace, 1 to `MaxSeconds` (300), default `DefaultSeconds`) and answers `started` at once, then `done` once written.
- `start` takes the machine-wide flock (`machineLock`, `profile.lock` in `SockDir`, non-blocking, so one profile at a time across every ccs) and the in-process mark (`begin`/`end`, `Current`, shared with ^T Q's `StartManual`, so each refuses during the other with `ErrBusy`)
- a heap profile is written at once after a GC, a CPU profile or trace stops on its own timer or `stopRemote` (Serve's stop).
- Files are the profiled process's choice (`FileName`: kind, role, pid, time to the millisecond, in `OutDir`, beside the update log, `O_EXCL` 0600) and `Prune` keeps the newest `Keep` (20) of ccs's profiles there, ^T Q's `cpu-<time>.pprof` included.
- Clients: `dial` (`proc.TrustedSocket`, then `SameUser` on the listener), `Info`, `Targets`, `Pick` (a pid, else the one process of a role, tui by default), `Start` (`Started.Wait` or `Close`, leaving it to stop by itself; the MCP tool, `profileCall` in internal/mcp/profile.go, closes and answers at once with `Describe`, within the tool-call cap), and `Run`, the CLI.
- `SetOnChange` (the TUI: `profileChangedMsg`, sent with `go p.Send`, since ^T Q starts from Update) redraws the header, which says `recording <kind> profile until <time>` while one runs that ^T Q didn't start.
- Its `TestMain` points the `state` paths at a temp folder and `SockDir` at a short one in /tmp
