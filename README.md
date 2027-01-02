# ccs - Coding CLI Sessions

[![Tests](https://github.com/agentic-utils/ccs/actions/workflows/test.yaml/badge.svg)](https://github.com/agentic-utils/ccs/actions/workflows/test.yaml)
[![Release](https://img.shields.io/github/v/release/agentic-utils/ccs)](https://github.com/agentic-utils/ccs/releases/latest)
[![License](https://img.shields.io/github/license/agentic-utils/ccs)](LICENSE)

Find a conversation across Claude Code, Codex and Antigravity CLI (agy), even if you’ve forgotten which project it was in. When several agents are working, ccs shows who needs an answer and which pull requests are ready to review in one terminal.

## Install

```sh
brew install agentic-utils/tap/ccs
ccs
```

Or [download a release](https://github.com/agentic-utils/ccs/releases) or run `go install github.com/agentic-utils/ccs@latest` with Go 1.25+. Start a conversation in any supported CLI to give ccs something to find. Only live PR features need a signed-in [GitHub CLI](https://cli.github.com/).

## Five things to try

Press Esc to skip optional orchestrator setup. Press `?` for available keys or Ctrl+C to quit.

1. **Find a conversation.** Type a few words to search in the title line. Use ↑ and ↓ to preview matches.
2. **Resume work.** Select a closed session and press Enter.
3. **Catch up.** Press Ctrl+Y to see what needs you, then Enter to handle a question.
4. **Review a pull request.** Press Ctrl+G, choose a PR and press Tab to read the diff.
5. **Adjust the view.** Press Ctrl+T then C and type `/` to search settings.

![Search from the title line, compare settings, answer a question in Needs you and review a pull request in ccs.](demo.gif)

## Docs

- [Codex event notices](docs/codex-events.md)

- [Features](docs/features.md) - everything ccs does, in one list
- [Usage](docs/usage.md) - running ccs, flags, light terminals and `NO_COLOR`, every key
- [Sessions](docs/sessions.md) - `ccs launch`, `close`, `restart`, `switch`, `sessions --triage`, `wait-until`, links to a session's tab, session events
- [The orchestrator](docs/orchestrator.md) - the orchestrator, its trees, lists, topics, scorecards and child-turn notices
- [PRs](docs/prs.md) - `ccs watch`, its events, nudges, merge order and PR owners
- [MCP](docs/mcp.md) - `ccs mcp`, its tools, and messages between agents
- [Slack](docs/slack.md) - who owns each Slack thread
- [Browser](docs/browser.md) and [Using ccs remotely](docs/remote.md) - `ccs serve` and the web UI
- [Pruning](docs/pruning.md) - `ccs prune`
- [Troubleshooting, stats and profiling](docs/troubleshooting.md) - logs, crash reports, `ccs profile`, `ccs stats`, how it works
- [Design notes](docs/design/) - why some things work the way they do

## License

MIT
