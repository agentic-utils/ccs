# Who owns each Slack thread

A session that owns a Slack thread (it posts there for you, or answers its replies) claims it the same way: `ccs claim slack:<channel id>/<thread ts>`, where the ts is the thread's first message's, or `ccs claim` with a Slack link to the thread or one of its replies. The rules are a PR's: one owner, another running session's claim refused unless the claimer is its ancestor or passes `--take`, `--release` gives it up, and a claim ends when its session stops. A thread never ends by itself, and `ccs watch` never claims one. A handover close (`ccs close --handover`) moves the session's thread claims to its parent with its PRs.

`ccs claims` lists what running sessions claim, Slack threads first, then PRs, with their owners; it reads `claims.json` only, never GitHub, so `ccs prs` stays the place for a PR's status. Given a PR or a thread, it says who owns that one, so a session can check before it posts to a thread or reviews a PR another session owns:

```bash
ccs claim slack:C0123456/1700000000.000100
ccs claims                          # every claim with a running owner
ccs claims --threads --json         # Slack threads only, for scripts
ccs claims https://github.com/o/r/pull/12   # who owns this PR ("UNOWNED" when nobody running does)
```

## A warning before acting on someone else's

With ccs's PreToolUse hook installed (`ccs hook install` adds it with the others), a session that posts to a Slack thread, or reviews, comments on or merges a PR, that another running session claims gets a note in its context naming the owner and asking it to leave the thread or PR to that session and message it instead. The hook only warns: it never blocks or asks, so unattended sessions never wait on it. Claude Code adds the note beside the tool's result, so the session reads it once the call has run, and is asked to tell the owner what it did. Nothing is said when nobody else claims it, or when the session is the owner.

It runs for Bash and for MCP tools with `slack` in their name (matcher `Bash|mcp__.*[Ss]lack.*`), and reads:

- Slack MCP tools that send, post, reply, schedule or draft, with a channel and a `thread_ts` (a top-level post has no thread to own)
- `gh pr review|comment|merge` with a PR address, or a number with `--repo`, or a bare number against the folder's `origin` remote (with no number, the branch's PR isn't looked up)
- `gh api` on a PR's `reviews`, `comments` or `merge`, or an issue's `comments`
- `chat.postMessage` or `chat.scheduleMessage` (curl or a script) with a channel id and `thread_ts` in the command

Each warning goes to ccs's activity log. A look-up that takes over 3 seconds is given up, and anything the hook can't read is let through silently.
