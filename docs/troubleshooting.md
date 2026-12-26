# Troubleshooting, stats and profiling

## Troubleshooting

ccs keeps its logs in `~/Library/Logs/ccs/` on macOS (`~/.cache/ccs/` on Linux): `update.log` has every self-update step, `activity.log` what ccs did on its own, and `crash.log` every panic. A panic in any ccs process (the list, an update's restart, `ccs watch`, `ccs serve`, `ccs mcp`, the hooks, any command), in any goroutine, lands in `crash.log` with a line saying when, which version, the pid and the command, then the stack; it still prints on screen as before, and the list leaves the alternate screen first when it can. A crash the process couldn't catch is copied there by the next ccs that starts, so it may show up a moment late. The next time the list starts after a crash, its header names the file once. `crash.log` is private to you (0600) and becomes `crash.log.1` at 1 MB.

## A damaged file

ccs keeps what it knows in small JSON files beside its settings: who launched which session (`launch-parents.json`), the lists, who owns each PR (`claims.json`), your pins and settings, and so on. If one of them can't be parsed (a disk that filled up, an edit by hand that went wrong), ccs carries on with a new one and keeps the damaged file beside it, as `claims.json.damaged-20261225T101112.123456Z`. It never writes over an earlier copy and keeps the newest 5 of each file. When `lists.json` is the damaged one, copies of `list-notes.json` and `list-blockers.json` are kept too, since the items they belong to are gone from it.

You're told once: a note in the list's header, with the whole of it (what the file holds and where the copy is) in `?` help, or a line from the next `ccs` command you run in a terminal. It's in `activity.log` as well. To get the records back, quit ccs, mend the kept copy (`jq . <file>` says where it breaks) and copy it over the file it came from.

A file ccs can't read at all (its permissions, a disk error) isn't treated as damaged: ccs leaves it alone, doesn't save over it, and says so in `activity.log`. What ccs can fetch again, such as its saved answers from GitHub, isn't kept.

## How it works

ccs reads conversation history from `~/.claude/projects/` (Claude Code), `$CODEX_HOME/sessions/` (Codex), and `$ANTIGRAVITY_APP_DATA_DIR/brain/` (Antigravity CLI `agy`), presenting them together in an interactive TUI. Live sessions come from `~/.claude/sessions/<pid>.json` for Claude Code, running `codex` TUI processes for Codex, and `presence/*.lock` / running `agy` TUI processes for agy. When you select a conversation, it focuses the running tab or changes to the project directory and resumes it with the matching CLI.

## Profiling a running ccs

`ccs profile` records a profile of a ccs that is already running, so an agent looking into its CPU or power use can do it without you pressing `Ctrl+T Q`:

```bash
ccs profile                          # a 30s CPU profile of the running ccs TUI; prints the file
ccs profile --kind heap              # a heap snapshot, written at once
ccs profile --kind trace --seconds 10
ccs profile --role watch             # ccs watch (or mcp, serve; --pid N when several run)
ccs profile --list                   # every ccs that takes profiles, and any recording now
```

The TUI, `ccs watch`, `ccs mcp` and `ccs serve` each listen on a socket of their own, `<pid>.sock` in a `profile` folder beside ccs's settings. The folder is 0700 and each socket 0600, and both ends ask the kernel for the other's user id, as `ccs serve`'s control socket does, so only your own processes can ask. A request carries only the kind and the length: the profiled ccs picks the file's name and writes it beside the update log (`~/Library/Logs/ccs/cpu-tui-<pid>-<time>.pprof` on macOS, `.trace` for a trace), 0600, keeping the newest 20 profiles (`Ctrl+T Q`'s too). A CPU profile or trace always stops by itself, after `--seconds` (default 30, at most 300), or sooner if that ccs quits; nothing can leave profiling on. Only one profile records at a time across every ccs on the machine (a lock that goes with the process if it crashes), and a request during `Ctrl+T Q`'s is refused, as `Ctrl+T Q` is during this one. While one records, the TUI's header says `recording cpu profile until 15:04:05`. `--no-wait` prints the file's name at once and leaves it recording. Read a profile with `go tool pprof -top <file>`, a trace with `go tool trace <file>`. A ccs from before this feature takes none.

## Feature stats

ccs counts how often you use each of its features, so you can see which ones are hard to find or never used. `ccs stats` lists every feature used, with its count over 7 and 30 days, how often it was reached by key or by mouse, and its first and last use, then how many features were never used since the oldest record kept (`--all` lists them; `--json` has them all, for scripts). ccs's own machinery (hooks Claude Code runs on every tool call and turn, `ccs serve` and `ccs mcp` starting, helpers, a status line asking for one session's PRs) is counted under `bg` and listed apart, under Background.

Each record is a count: a feature id from a fixed list (such as `tui.pin` or `mcp.list_prs`), the day, how many times, the first and last time, the ccs version at the last use, where it ran (`tui`, `cli`, `mcp`, `watch` or `bg`) and, in the list, `key` or `mouse`. Nothing else can be written: no session names, prompts, paths, repos, PRs or message text, and no flag values. The counts stay in `stats/YYYY-MM.counts.json` beside the settings (`~/Library/Application Support/ccs/` on macOS), one file a month, a few kilobytes even in a busy month, 12 months kept; older releases' `YYYY-MM.jsonl` files (one line a use) are still read. ccs never sends them anywhere.

It is on by default. Turn it off with `ccs stats --off` (which writes `"feature_stats": false` to `settings.json`; `--on` reverses it) or by setting `CCS_NO_STATS=1`. Off means nothing more is written; the files already kept stay until you delete them.

Recording costs almost nothing: a use is added to an in-memory buffer, and the buffer is appended to the file in one write every 5 seconds and before ccs exits or hands over to `claude`. `ccs prs --statusline` isn't counted, since a status line runs it every few seconds.
