---
title: Processes, commands and sockets
read_before: changing internal/proc/, or anything that runs a command, lists processes or opens a socket
---

# Processes, commands and sockets

## External commands, process lookups, sockets

- `internal/proc` - external commands with deadlines (`RunBounded`, `RunCommand`, `RunCommandIn`, `ErrTimedOut`), a process's arguments each whole (`Argv`: kern.procargs2 on macOS, /proc/<pid>/cmdline on Linux, stubbed in every `TestMain` that stubs `PsAll`), children ccs doesn't wait on itself (see 1) and process lookups (see 2), and the socket checks (see 3)
  - (1) `StartReaped`: a detached helper or an opener starts through it, never `Start` alone or with `Process.Release`, which reaps nothing, so a long-running ccs mcp would collect zombies
  - (2) `MayRun`: a process of that name in the process table, one sysctl with no command lines, true when it can't tell
    - `PIDAlive`, false for a zombie (`state.Zombie`, one sysctl or /proc read; the crash spool's sweep uses it too), `ProcessStartTimes` (in-process through kern.proc.pid on macOS, `sysStartTimes`; ps elsewhere), `PsAll`, `PsTree`, `TTYOf`, `SignalPID`, `ShellQuote`, `ShellSafe`
  - (3) `socket.go`: `TrustedDir`, `TrustedSocket`, `PeerUID` per OS in `peer_*.go`, `SameUser`, `OwnerOf`
    - mcp's `trustedSocket`/`peerUID`/`ownerOf` are these
- `PsAll` and `PsTree` come from one listing shared for `ListingShare` (1s, under a tick), and a caller waiting on a change calls `Fresh` first
- on macOS it's read in-process (`sysListing` in `listing_darwin.go`: kern.proc.all, then kern.procargs2 per process, control characters written `\ooo` as ps does (`psVis`), another user's process or a zombie by its name as ps can't read it either unless setuid; about 15ms where `ps -axww` costs a fifth of a second of CPU), else, or when that fails, `ps -axww`
- tests that fake ps turn `sysListing` off
- the stubbable ones are vars, which tests swap

## Deadlines on every external command

- `proc.RunBounded()` / `proc.RunCommand()` - every external command has a deadline (and `WaitDelay`, so an inherited pipe can't outlive it) and reports a timeout as `proc.ErrTimedOut`.
- git/brew run detached (`Setsid`, `GIT_TERMINAL_PROMPT=0`, batch-mode ssh), so they can't prompt behind the TUI
