---
title: Feature stats
read_before: changing internal/stats/, or adding a feature, key, subcommand or tool that is counted
---

# Feature stats

## Feature stats

- `internal/stats` - feature stats (`ccs stats`): `Record(feature, via)` counts a registry id (`Registry`: every TUI action, CLI subcommand, MCP tool, `ccs watch` event kind and `bg` machinery) in memory, one `Count` per day, feature and via (`key`/`mouse`/`auto`, TUI only) with n, first, last and the version at the last use
- anything not registered is dropped, so no free text is ever written.
- `Flush` merges the counts into `stats/YYYY-MM.counts.json` beside the settings under a flock on `stats/.lock` (waiting `lockWait`, else kept for the next flush), written through a temp file (background every 5s; `Main` flushes after the TUI and `recordCLI` at once; `ccs mcp` at exit; `eventLines` after each batch).
- Past `MaxFile` a month takes no new buckets and a use adds to its feature and via's latest one, so nothing is dropped.
- `Build` also reads older releases' line files (`YYYY-MM.jsonl`, one `Event` a use)
- a bucket is in the 7/30 day columns when its last use is.
- `recordCLI` (`commandFeature`) counts the hooks Claude Code, Codex and agy run, `ccs serve`, `ccs mcp`, `pane-keeper`, `list-notices` and `ccs prs` for one session or a status line under `bg`, which the report lists apart (`Report.Background`, never in never-used)
- never as `cli.tui`.
- 12 months kept.
- Off with `feature_stats: false` (`ccs stats --off`; `saveSettings` carries it over, `foreignSettings`) or `CCS_NO_STATS=1`, set in each package's `TestMain`.
- A new feature needs a registry entry
- `TestRecordedLiteralsAreRegistered` catches a literal id that has none
