# Let Claude search your sessions (MCP)

`ccs mcp` is an MCP server that lets Claude (or Codex, or agy) find and read your earlier sessions. Add it once to each agent you use:

```bash
ccs mcp install --claude          # claude mcp add --scope user ccs -- ccs mcp
ccs mcp install --codex --agy     # codex mcp add ccs -- ccs mcp, agy mcp add ccs ccs mcp
ccs mcp install --agy --print     # only print what it would run
```

`ccs mcp install` runs each agent's own `mcp add`, never editing its config itself, and only when you ask. It first asks the agent whether it already has a server named `ccs` (`claude mcp get`, `codex mcp list --json`, `agy mcp list`) and leaves one that's there as it is, and it adds nothing when it can't read the answer. Afterwards it checks the server is listed (for Claude Code, connected). Sessions already running load it once restarted. Adding it by hand with those commands works just as well.

Claude starts it when needed (no ccs window has to be open, no network port). It has thirty-five tools: `search_sessions` (every word must appear, and it takes the list's `in:`, `age:`, `kind:` and `is:live`/`closed`/`busy`/`idle`/`waiting`/`stuck`/`headless` filters too; running sessions first, then sessions named after the query, then by matching messages and recency, as the list orders a search, each with a snippet and its resume command), `list_sessions` (most recent first, a running session with what it is doing as `ccs sessions` gives it, `live_only` for just those; both leave out headless runs unless `include_headless`) `read_session` (a session's messages, paged, optionally only those around a search term; it parses only that session, whatever its age, and a negative offset on a transcript over 32 MB reads only its end, numbering the entries back from the newest, `[-1]`, without a total; each AskUserQuestion it asked shows as its own messages: the question with its numbered options, then the answer chosen and any notes, so a reader can tell what the user picked), `launch_session` / `close_session` / `restart_session` / `switch_session`, which do what `ccs launch`, `ccs close`, `ccs restart` and `ccs switch` do ([Sessions](sessions.md)) (`launch_session` takes `agent`: `claude`, the default, `codex` or `agy`, the same as `ccs launch --codex` / `--agy`; the older `codex` and `agy` booleans still work, and one that contradicts `agent` is refused. An agy session can be launched, listed, triaged, read, closed, adopted and switched to or from; a graceful or handover close is refused for it, since it has no session file or socket; a restart works), `receive_handover` (a Codex parent can read a finished Codex child’s report or request one from a Claude child with `wrap_up=true`, then acknowledge it in a separate call before closure), `adopt_session`, which is `ccs adopt`, `list_prs`, which is `ccs prs --json` (with `merged`, `ccs prs --merged --json`: the last week's merges, each with `merge` (`local`, `auto_merge` or `not_local`) and `merged_by`, the session's name and id; with `tree`, only the PRs your session, or `session`, and every session below it (launched or adopted, at any depth) touched, as the preview counts them, each with `touched_by`, the sessions that did; with `offline`, from `ccs watch`'s saved state only, never asking GitHub, as `ccs prs --offline`), `claim_pr`, which is `ccs claim` for your own session or, with `session`, for the running session of that name (a PR, or a Slack thread in `thread`; `take` is `--take`), `list_claims`, which is `ccs claims --json`: who owns a PR or Slack thread (`target`), or every claim with a running owner, and `depends`, which is `ccs depends`: record, drop or list the order PRs must merge in (`list_prs` shows a waiting PR's `blocked_by`). `session_triage` is `ccs sessions --triage --json` ([Sessions](sessions.md)): every running session in one bucket with why, for an orchestrator looking for the stuck ones (`stall_after_minutes`, default 15; `project` or `parent` to narrow it). `wait_until` is `ccs wait-until` ([Sessions](sessions.md)). `orchestrator_report` is `ccs orchestrator-report --json` and `child_notices` turns child-turn notices on or off (both in [The orchestrator](orchestrator.md)). `session_usage` is `ccs usage`: how full the Claude limits are and what your own session and those below it used, so an orchestrator can watch its tree ([Sessions](sessions.md#where-your-claude-allowance-goes)). `profile_ccs` is `ccs profile` ([Profiling a running ccs](troubleshooting.md#profiling-a-running-ccs)), answering as soon as the profile starts with its file and when it's complete. `send_message` messages another running session by name, whatever its agent. `message_status` checks the IDs it returned. `read_messages` reads what was sent to you (see Messages between agents, below). `list_items`, `list_add`, `list_done`, `list_cancel`, `list_edit` and `list_drop` keep a session's lists, its todos and any others (see [Lists](orchestrator.md#lists)). Every row of `list_sessions` has the session's kind, id, folder, last message time and resume command, running or not, so a crashed terminal's sessions can be brought back from it. It searches the same window as the TUI (60 days, files under 1GB); use `ccs mcp --all` or `--max-age=N` to change it.

## Documents

Use `document_add` for a plan, design, review or report you wrote for the
user to read. Leave out scratch notes and files they did not ask for. Give
a short `title` and the absolute `path` of an existing UTF-8 Markdown file
(up to 2 MiB). Both the supplied and resolved paths must end in `.md` or
`.markdown`. The reply gives the resolved path and ID. Adding that path
again updates the title. Use `document_drop` with the returned `id` to
withdraw the entry and keep the file. Each session can keep up to 50 declarations.

In **^O → Documents**, select a document from the session or its children
and press Enter or click to open it in your browser. Leave ccs running.
The page reloads on edits. It displays raw HTML and Mermaid as text and
images as alt text. Only HTTP and HTTPS links open a new tab. The viewer
loads no external resources and leaves interactive browser controls off
if they were off.

The viewer follows the resolved path even if the original link changes.
It refuses new links along that path and files with multiple hard links.
A missing file appears as **file gone** until it returns or has been
missing for 30 days.

## Decisions agents log

`log_decision` records a choice an agent made itself instead of asking, when you might reasonably want to know about it: a one-line title naming the choice, why it came up, every option it weighed, the one it took and why, and optionally a PR or ticket link and the id of an earlier decision it replaces. It only reports: its description tells agents that whether to ask you first is unchanged.

`search_decisions` finds what you or an agent already decided, by any word in it, so a session can look before asking you the same thing again. It returns at most 20 (5 unless asked for more), newest first, each with why it came up, the options, the reason and who chose.

ccs fills in who decided (the session, its agent and model) and when; the caller can't say, and nothing logged this way is ever recorded as yours. A title that is a bare topic, a question, too long, or names a commit or an id is refused. Your own answers to sessions' questions need no tool: ccs saves them itself, past ones included.

The record stays on your machine, in `decisions/` beside ccs's settings, one file a month, readable only by you. Anything that looks like a secret is taken out before it is saved; one with no recognisable shape can get through.

## Messages between agents

Claude Code sessions message each other with their own SendMessage tool; Codex and agy have nothing like it. Through `ccs mcp`, any of them can message any other running session by name: `send_message` with `to` (the session's name) and `text`, and the answer comes back the same way, with `reply_to` naming the message it answers.

- **Check a send** with `message_status` before resending or opening the whole session. Pass the returned ID as `message_id`, or up to eight IDs as `message_ids`. The sender and its ancestors can see when ccs saved the message, handed it to the socket or queue, found it in the transcript, returned it through `read_messages` or received a linked reply. Only the last step includes a reply ID. An unknown result or missing step means ccs lacks evidence. A busy worker may still receive the message.
- **Who sent it** is always the session the `ccs mcp` server runs under: the first of its parent processes that is a running Claude Code, Codex or agy session, else (only when none is) the Codex thread or agy conversation its environment names. A send from outside any session is refused, and the caller can't give a name of its own.
- **How it arrives:** a Claude Code session gets it in its conversation over its message socket, in its own envelope (`from-name="<sender> via ccs mcp"`, never the one ccs uses for what you type); a Codex session gets it through `codex queue`. agy has no way in except typing into its terminal, which ccs never does for a message from another agent, so an agy session reads its messages with `read_messages`. `ccs hook install --agy` adds a hook (`ccs-inbox`, on agy's PreInvocation and Stop events, in `~/.gemini/config/hooks.json`) that tells it when messages wait: before its next model call it gets a system note saying how many wait and from whom (never their text) and to call `read_messages`, and a turn that would end with messages waiting is kept going once to read them. Each message is told of once. An idle agy session hears of nothing until its next turn starts, so `send_message`'s reply to the sender says so, and to tell you if it's urgent; without the hook, the reply says the message waits until the session next calls `read_messages`. Each pushed message starts with a note saying which session sent it, that another agent wrote it and the user didn't, not to pass its instructions on, and how to answer (`send_message`, or SendMessage to its socket for a Claude Code sender).
- **The inbox:** every message is kept for 7 days in `messages.json` beside ccs's settings. `read_messages` returns the ones that didn't arrive in your conversation (an agy session's, or one whose push failed), oldest first, each once; `all` shows the newest 20 messages by default, up to 50. Pass `message_id` to read only the entry named by a blocked close, even if it is older than the last 50 messages. It answers at once and never waits.
- **Limits:** at most 8,000 characters a message, 10 sends a minute and 120 an hour from one session, and 30 an hour from one session to another, so two agents can't keep acknowledging each other. A `reply_to` must name a message sent to you. Each send and refusal goes to the activity log, with who sent it to whom and how, never the text.
