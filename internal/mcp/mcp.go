// Package mcp is `ccs mcp`: an MCP server on stdin/stdout (newline-delimited
// JSON-RPC 2.0) that lets Claude find and read earlier sessions, list PRs and
// start or close sessions. Claude Code starts it on demand:
// `claude mcp add --scope user ccs -- ccs mcp`.
// ponytail: hand-rolled JSON-RPC (initialize, ping, tools/list, tools/call);
// switch to the official Go SDK if we ever need resources, prompts or HTTP.
package mcp

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const mcpProtocol = "2025-06-18"

// mcpSource loads the conversations to search; each call rescans, and
// parseCache makes unchanged files free.
type mcpSource func() ([]transcript.Conversation, error)

// AfterCall, set by Main and never in tests, runs after each tools/call:
// transcript.DropParseCache, so an idle server holds a few MB rather than
// every parsed transcript (~620 MB each, one server per Claude session).
var AfterCall func()

func RunMCP(in io.Reader, out io.Writer, load mcpSource) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			enc.Encode(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue // a notification (initialized, cancelled…): nothing to answer
		}
		result, rpcErr := mcpHandle(req.Method, req.Params, load)
		if AfterCall != nil && req.Method == "tools/call" {
			AfterCall()
		}
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if rpcErr != nil {
			resp["error"] = rpcErr
		} else {
			resp["result"] = result
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

func mcpHandle(method string, params json.RawMessage, load mcpSource) (any, map[string]any) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(params, &p)
		v := mcpProtocol
		if p.ProtocolVersion != "" && p.ProtocolVersion <= mcpProtocol {
			v = p.ProtocolVersion // the client's, if we're at least as new
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "ccs", "version": state.Version},
			"instructions": "Search and read the user's earlier Claude Code sessions (from ~/.claude/projects). " +
				"Use search_sessions to find a past conversation by what was said in it, list_sessions for recent ones, " +
				"and read_session to read one. Sessions are the user's private history; quote only what's relevant. " +
				"launch_session starts a named session in a new iTerm tab or tmux window and close_session stops one and closes its tab; restart_session stops one and resumes it in a new tab (your own once your turn ends). A session you launch is your child, and adopt_session moves one under you (or another session). " +
				"list_prs lists the user's open PRs with the session that owns each (or with merged, the recent merges and who merged them); claim_pr records the owner of a PR or a Slack thread, list_claims says who owns one, and depends the order PRs must merge in. " +
				"send_message messages another running session by name, whatever its agent (Claude Code, Codex or agy), as this session; read_messages returns messages sent to this session that didn't arrive in its conversation (always so for agy): call it when your brief or a message says to. " +
				"list_items, list_add, list_done, list_cancel, list_edit and list_drop keep your own lists (todos by default, or any name such as ideas), kept under your session name (an orchestrator keeps its plan on its todos); an item's text is a short plain title the user reads, and your working detail goes in its notes; pass session to read another's, or to tick an item it assigned you. Use in_progress on list_add or list_edit when you start or resume work. Set it to false when pausing. " +
				"log_decision records a choice you made yourself that the user might reasonably want to know about, after you've made it: it only reports, and never asks you to decide more or ask less. " +
				"search_decisions finds what the user or an agent already decided, worth a look before asking the user the same thing again. " +
				"profile_ccs records a CPU, heap or trace profile of a running ccs (the TUI by default) that stops by itself.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mcpTools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, map[string]any{"code": -32602, "message": "invalid params"}
		}
		stats.Record(stats.Feature("mcp."+p.Name), "") // dropped unless a registered tool
		text, err := Call(p.Name, p.Arguments, load)
		if err != nil {
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": err.Error()}}, "isError": true}, nil
		}
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}, nil
	}
	return nil, map[string]any{"code": -32601, "message": "method not found: " + method}
}

var mcpTools = []map[string]any{
	{
		"name":        "search_sessions",
		"description": "Find earlier Claude Code sessions whose messages, title, project path or session id contain every word of the query, in any order (case-insensitive, each from the start of a word); if no one message has them all, sessions with them in different messages. Sessions whose name contains the query words come first, then those with the most messages containing all the words, then the most recent, each with a matching snippet and how to resume it.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":            map[string]any{"type": "string", "description": "words to look for, all must appear; \"in double quotes\" exactly as written; with a pattern symbol such as .* or | it is one Go regexp. Mixed with any filters: in:<folder> (by word start, worktrees as their repo), age:<1d or age:>7d (since its last message; h, d, w), kind:claude|codex|agy|subagent, is:live|closed|busy|idle|waiting|stuck|headless (stuck: its turn failed or has hung); -is:live and the like negate. Filters alone list every match"},
				"project":          map[string]any{"type": "string", "description": "only sessions whose working directory contains this"},
				"max_results":      map[string]any{"type": "integer", "description": "default 10, at most 50"},
				"include_headless": map[string]any{"type": "boolean", "description": "also one-shot runs nobody talked to (claude -p with a single prompt, codex exec); default false"},
			},
			"required": []string{"query"},
		},
	},
	{
		"name":        "list_sessions",
		"description": "List the most recently active Claude Code sessions, newest first. Each says its kind (claude or codex), session id, project folder, last message time and the command that resumes it, whether or not it is running, and its parent: the session that launched it through launch_session or ccs launch, or adopted it with adopt_session. A session that is running also says what it is doing (as ccs sessions): busy, idle or waiting on the user and since when, the question or permission prompt it waits on, whether its last message asks something, its last API error, its PRs, and the background tasks and subagents it runs. Launches and resumes still starting in their tab (no session registered yet, as while a folder-trust question, or on a resume the one whether to continue a session that belongs to another account, waits there) are listed first as starting. live_only keeps just the running ones.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project":          map[string]any{"type": "string", "description": "only sessions whose working directory contains this"},
				"limit":            map[string]any{"type": "integer", "description": "default 20, at most 100"},
				"live_only":        map[string]any{"type": "boolean", "description": "only the sessions running now; default false"},
				"parent":           map[string]any{"type": "string", "description": "only the sessions whose parent (the session that launched or adopted them) has this name"},
				"include_headless": map[string]any{"type": "boolean", "description": "also one-shot runs nobody talked to (claude -p with a single prompt, codex exec); default false"},
			},
		},
	},
	{
		"name":        "session_triage",
		"description": "Each running session in exactly one bucket, with a one-line reason (as ccs sessions --triage --json): waiting_on_user (a menu, permission prompt or question waits on the user, its last message asks something or asks them to run a command, or its open PR is ready to merge and needs their go), working (mid-turn), waiting_on_external (an open PR it owns with checks running, review required or a recorded depends wait; a background task or Monitor running; a subagent running; a ScheduleWakeup or CronCreate wake-up pending; a wait_until mark not yet passed; every open todo of its own blocked (list_edit blocked_by); its last message saying it waits on CI, a review or the PR watch, or that there is nothing for the user to do), done (no open PRs, nothing pending, and its last message says it is finished), stalled (idle past stall_after_minutes with nothing pending, an open PR it should fix named in the reason) or idle (the same, not yet that long). An orchestrator (it launched or adopted sessions) is never done or stalled: waiting_on_external while sessions run under it, else idle. Each row also has its parent (the session that launched or adopted it), its idle time and since when, its open PRs with their status (from ccs watch's saved state and the claims), and its next scheduled wake-up when known. Listed waiting_on_user first, then stalled, done, idle, waiting_on_external, working; the longest idle first within each. A direct_handover hint means the calling Codex parent can try receive_handover with name and session as session_id while automatic closure waits. Reading a report does not close the child.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"stall_after_minutes": map[string]any{"type": "integer", "description": "how long an idle session with nothing pending waits before it is stalled; default 15"},
				"project":             map[string]any{"type": "string", "description": "only sessions whose working directory contains this"},
				"parent":              map[string]any{"type": "string", "description": "only the sessions whose parent (the session that launched or adopted them) has this name"},
			},
		},
	},
	{
		"name":        "read_session",
		"description": "Read a session's messages (user and Claude text; tool calls are not included, except AskUserQuestion: each question with its numbered options, and the user's answer with any notes they added, are messages of their own where they were asked). Long messages are cut. Page with offset/limit; with query, only messages containing it (plus their neighbours) are returned. A negative offset with no query on a big transcript (over 32 MB) reads only its end: the entries are then numbered back from the newest ([-1]) and the total isn't given.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"session_id": map[string]any{"type": "string", "description": "full id, or a unique prefix"},
				"query":      map[string]any{"type": "string", "description": "optional: only messages containing this (read as search_sessions reads its query, without filters), with one message of context either side"},
				"offset":     map[string]any{"type": "integer", "description": "index of the first message to return (default 0; negative counts from the end, and is the fast way to read a session's newest messages)"},
				"limit":      map[string]any{"type": "integer", "description": "default 40, at most 200"},
			},
			"required": []string{"session_id"},
		},
	},
	{
		"name":        "launch_session",
		"description": "Start a new named session of an agent (claude, the default; codex; or agy, which is Gemini) in a new iTerm tab or tmux window, with a brief as its first prompt or resuming an earlier session, and wait until it runs. Returns its pid and tty, or says it is still starting (its tab is up but no session has registered, as while a folder-trust question, or on a resume the one whether to continue a session that belongs to another account, waits there): that is not a failure, and the name is refused if launched again meanwhile. A new session's brief starts with the user's launch-preamble.md, when they keep one beside ccs's settings.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":        map[string]any{"type": "string", "description": "the session's name: letters, digits, '.', '_' and '-'"},
				"brief":       map[string]any{"type": "string", "description": "its first prompt"},
				"resume":      map[string]any{"type": "string", "description": "a session id to resume instead (or as well)"},
				"force":       map[string]any{"type": "boolean", "description": "resume the conversation even while a live process already has it open (refused otherwise, naming its pid and tab: two processes would write one transcript)"},
				"cwd":         map[string]any{"type": "string", "description": "absolute path of the folder to start in"},
				"agent":       map[string]any{"type": "string", "enum": []string{"claude", "codex", "agy"}, "description": "the agent to start: claude (default), codex, or agy (Gemini). An agy session in a folder it hasn't seen stops at agy's folder-trust question in its tab, so the call says it is still starting until that is answered"},
				"codex":       map[string]any{"type": "boolean", "description": "older spelling of agent codex; refused when agent names another"},
				"agy":         map[string]any{"type": "boolean", "description": "older spelling of agent agy; refused when agent names another"},
				"cloud":       map[string]any{"type": "boolean", "description": "start a Claude Code cloud session on claude.ai (claude --cloud) instead of a local one, for the GitHub repo checked out in cwd (refused when cwd has no GitHub origin; the cloud must be able to reach that repo). Returns its claude.ai address; nothing runs locally afterwards, and its state isn't known here, so list_sessions shows it as kind cloud. It starts in auto mode and hands back to you: its brief tells it to send you \"started: <name>\" at once, and its hand-back when it finishes, with the claude-code-remote MCP server's send_message to your claude.ai id; both arrive in your conversation as a message from its session_… id. That needs Remote Control on in your session (/remote-control): without it the launch is refused unless no_handback is set. The user approves its first send once, on a trusted device. Not with resume, account, or agent codex or agy"},
				"no_handback": map[string]any{"type": "boolean", "description": "with cloud: launch without the hand-back, so it neither reports to you nor needs Remote Control on in your session"},
				"preamble":    map[string]any{"type": "boolean", "description": "false to give the brief as it is, without the user's launch preamble; default true"},
				"account":     map[string]any{"type": "string", "description": "the claude.ai account to start a claude session on, through cswap run: a cswap slot number or alias, or an email only one slot has (an email several slots share, as when one login is in two organisations, is refused: give the slot). Without one, a resume included, it starts on the login claude itself uses, whatever account the session ran on before"},
			},
			"required": []string{"name", "cwd"},
		},
	},
	{
		"name":        "receive_handover",
		"description": "Read the complete final answer of your own finished child directly during a Codex turn. Use the exact child name and session_id. For Claude only, add wrap_up=true to send one wrap-up request and wait for its reply. Omit wrap_up on acknowledgement. Reading leaves it open. Only if the report confirms it is finished and closure is authorised, call again in this server with close_with_receipt from the end of the report. That stops the child after rechecking both processes, the report and all work. No force, queue or replay.",
		"inputSchema": map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"name":               map[string]any{"type": "string", "description": "the child's current name"},
				"session_id":         map[string]any{"type": "string", "description": "the full child session ID"},
				"wrap_up":            map[string]any{"type": "boolean", "description": "true only to ask a Claude child for a fresh report, omitted for Codex and for all acknowledgements"},
				"close_with_receipt": map[string]any{"type": "string", "description": "omit to read. Supply the single-use receipt only to acknowledge the full report and close this child"},
			},
			"required": []string{"name", "session_id"},
		},
	},
	{
		"name":        "close_session",
		"description": "Close the running session with this name: stop it, confirm its process exited, and close its iTerm tab or tmux pane. A Claude Code session first gets a turn: it is asked, as a required first step before anything else, to settle its own todos (tick what's done, drop what's stale, hand items someone else should carry on to its parent or a sibling with send_message), then to send its parent its handover (what it finished, leftover work, what it created); ccs waits until it goes idle, or the timeout passes (2 minutes by default). A session that still has open todos then is never stopped without the user's answer: it is left running, and you and its parent get an automatic notice listing them; ask the user, then call again with todos \"move\" (to the parent's todos) or \"leave\" (on its own list), or leave it running. Once closed, its PR and Slack claims and child sessions move to its parent, and the parent gets an automatic notice saying what moved and whether the handover message was seen. The call returns as soon as the notice is sent, with the pid; the close goes on in the background, and list_sessions shows the session gone once it's done. A Codex or agy session gets no turn (it can't be sent a notice): open todos require an answer. A Codex parent must record a fresh receipt before a normal close. A queued handover may arrive after a timeout. Check the activity log before retrying to avoid duplicates. An unread inbox message keeps it running until it calls read_messages. force is for a stuck session: it stops at once with no turn and no handover, and is refused too while todos are open and unanswered.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":            map[string]any{"type": "string", "description": "the session's name"},
				"session_id":      map[string]any{"type": "string", "description": "optional: refuse unless the session with this name is still this session id (nothing is stopped otherwise)"},
				"force":           map[string]any{"type": "boolean", "description": "stop it at once, mid-whatever-it-was-doing, with no turn to wrap up and no handover; default false. For a stuck session"},
				"handover":        map[string]any{"type": "boolean", "description": "as the default close, but refused (nothing sent or stopped) when it has no running parent or can't be sent the notice; default false"},
				"graceful":        map[string]any{"type": "boolean", "description": "the default now; kept for older callers"},
				"todos":           map[string]any{"type": "string", "enum": []string{"move", "leave"}, "description": "the user's answer for todos it still has open: move (to its parent's todos, then close) or leave (close, leaving them on its list). Without it, open todos keep it running; only pass one the user gave you"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "how long its turn may take before ccs stops waiting (it's stopped then unless todos are open); default 120, at most 900"},
			},
			"required": []string{"name"},
		},
	},
	{
		"name":        "adopt_session",
		"description": "Make a session the child of another, as if that one had launched it: the list then draws it in that orchestrator's tree, and list_sessions and session_triage give it as its parent. With no parent, the calling session adopts it; parent \"none\" detaches it. launch_session already does this for the sessions it starts (the latest launch or adoption wins), so this is for handing a session to another orchestrator or taking one over. Both sessions can be given by name or by session id (or a unique prefix of one, at least 8 characters): use the id for a session whose name has spaces or punctuation, or shares its name with another. It is never refused for the tree's size: a tree of more than 3 levels, counting the orchestrator at its top, makes the reply end with a warning that names, when there is one, a session above it that would mend it; act on that with another adopt_session. More than 6 running direct sessions under the parent only adds a hint: each separate job gets its own session, so don't move one to an unrelated orchestrator for it.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":   map[string]any{"type": "string", "description": "the child session's name, or its session id (or a unique prefix, at least 8 characters)"},
				"parent": map[string]any{"type": "string", "description": "the running session to put it under, by name or session id; default the calling session; \"none\" to detach it"},
			},
			"required": []string{"name"},
		},
	},
	{
		"name":        "restart_session",
		"description": "Restart the running Claude Code, Codex or agy session with this name (a Codex or agy session can't restart itself): stop it and resume the same conversation in a new iTerm tab or tmux window, with the same name, folder and the user's claude flags, to pick up a new ccs, Claude Code or plugin version or a flag it lacked. Returns as soon as the new tab is open. Refused while the session is mid-turn (working, or waiting on a menu or prompt) unless force, which stops it where it is. Called on your own session, it returns at once and the restart happens once your turn ends (or after timeout_seconds), so end the turn straight after. The resumed session's first message says it was restarted; its background tasks, Monitors and subagents don't survive.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":            map[string]any{"type": "string", "description": "the session's name"},
				"session_id":      map[string]any{"type": "string", "description": "optional: refuse unless the session with this name is still this session id (nothing is stopped otherwise)"},
				"force":           map[string]any{"type": "boolean", "description": "restart it even mid-turn; default false"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "restarting your own session: how long to wait for your turn to end before stopping it anyway; default 120, at most 900"},
				"account":         map[string]any{"type": "string", "description": "optional: resume it on this claude.ai account instead of the login claude itself uses: a cswap slot number or alias, or an email only one slot has (one several slots share is refused). Not for your own session"},
			},
			"required": []string{"name"},
		},
	},
	{
		"name":        "switch_session",
		"description": "Carry a session on in another agent (claude, codex or agy, which is Gemini): ccs closes it, then starts a new session in that agent with the same name and folder, briefed with a handover built from its transcript (its first prompt, the git branch and worktree, its PRs and their status, background tasks that were running, its last messages within a size cap), and the new session takes its place under its parent, over its children, and takes its PR claims. A running Claude Code session is first asked to write a handover note, which the brief carries, and is closed once it goes idle (or after timeout_seconds); a running Codex or agy session is closed as it is, refused mid-turn unless force. A session that isn't running is left alone. The new agent gets only the brief, never the old session's memory. Returns once the old session is closed and the new tab is open (or says it is still going: the outcome goes to ccs's activity log). A session can't switch itself.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":            map[string]any{"type": "string", "description": "the session's name"},
				"to":              map[string]any{"type": "string", "enum": []string{"claude", "codex", "agy"}, "description": "the agent to carry on in"},
				"session_id":      map[string]any{"type": "string", "description": "optional: the session it should be; refused if the running one with this name is another. Needed for a session that isn't running and that no launch recorded under the name"},
				"force":           map[string]any{"type": "boolean", "description": "a running Codex or agy session mid-turn: stop it where it is; default false"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "a running Claude Code session: how long to wait for its handover note before closing it anyway; default 120, at most 900"},
			},
			"required": []string{"name", "to"},
		},
	},
	{
		"name":        "list_prs",
		"description": "The user's open PRs (as ccs prs --json): each with the live sessions that own it (ccs claim, or ccs watch for the session that opened it), the session that opened it or that none here did (opened_by, origin), the PRs it must merge after that haven't merged (blocked_by, from ccs depends), its group (ready, needs_you, waiting) and status, and flags for PRs nobody owns and PRs two sessions claim. With merged, the PRs ccs watch saw merge in the last week instead (as ccs prs --merged --json), newest first, each with how it merged (merge: local, auto_merge or not_local; empty when ccs watch couldn't tell) and the session that merged it or turned on auto-merge (merged_by: name and session id).",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"merged":  map[string]any{"type": "boolean", "description": "list the PRs merged in the last week instead of the open ones; default false"},
				"offline": map[string]any{"type": "boolean", "description": "from ccs watch's saved state only, however old, never asking GitHub (as ccs prs --offline); default false"},
				"tree":    map[string]any{"type": "boolean", "description": "only the PRs this session (or session) and every session below it (launched or adopted, at any depth) touched, as ccs's preview and ^O count them, each with touched_by, the sessions that did; reads their transcripts; default false"},
				"session": map[string]any{"type": "string", "description": "with tree: whose tree, by session name; default yours"},
			},
		},
	},
	{
		"name":        "claim_pr",
		"description": "Record that a running session owns a PR or a Slack thread (as ccs claim). A PR: ccs watch tells the owner of its failing checks, conflicts and new review threads, and list_prs names it as the owner. A Slack thread (thread, or slack:<channel id>/<thread ts> or a Slack link in pr): list_claims names its owner, so other sessions leave the thread to it. Without session, the claim is yours; with session, it's for the running session of that name (an orchestrator claiming for a session it runs). Each has one owner: a claim on one another running session owns is refused with that session's name, unless the claimer is its parent or an ancestor in the launch tree, or passes take; then the claim moves and the old owner gets an automatic notice saying who took it. A claim whose session has stopped is replaced. A PR's claim ends when it merges or closes; any claim ends when the session stops. With release, the session's claim is dropped instead, and ccs watch won't claim a PR back for it.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pr":      map[string]any{"type": "string", "description": "the PR's address, https://github.com/owner/repo/pull/N (or a Slack thread, as in thread)"},
				"thread":  map[string]any{"type": "string", "description": "instead of pr: a Slack thread, slack:<channel id>/<thread ts> or a Slack link to it"},
				"session": map[string]any{"type": "string", "description": "optional: the name of the running session that owns it; default your own session"},
				"release": map[string]any{"type": "boolean", "description": "drop the claim instead; default false"},
				"take":    map[string]any{"type": "boolean", "description": "take it from the running session that owns it, which is told; only when it should be yours (your user asked, or that session handed it over); default false"},
			},
		},
	},
	{
		"name":        "list_claims",
		"description": "Who owns what (as ccs claims --json), from ccs's claims alone, never GitHub: with target (a PR address, or a Slack thread as slack:<channel id>/<thread ts> or a Slack link), the live session that owns it (owners, a list of at most one, and owners_detail with kind and session id); without, every claimed Slack thread and PR with a running owner, threads first. Check before posting to a Slack thread or reviewing, approving or commenting on a PR: one another session owns is its to act on, so message that session instead.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target":       map[string]any{"type": "string", "description": "optional: the PR or Slack thread to ask about"},
				"threads_only": map[string]any{"type": "boolean", "description": "without target: list only Slack thread claims; default false"},
			},
		},
	},
	{
		"name":        "depends",
		"description": "The recorded merge order (as ccs depends): with pr and after, record that pr must not merge before each of after has happened: a PR merging, a PR's merge commit reaching a branch (<PR>@<branch>), or a commit reaching a branch (owner/repo@<sha>[:<branch>], the repo's default branch when none is named; for a repo that merges into staging and promotes to main, wait on the commit or PR being on main) (added to what it already waits for; a PR waiting for itself or a circle is refused); with pr and drop, forget what pr waits for; with neither, list every record as JSON (pr, after, waiting: those of after not known to have merged, by: the session that recorded it). ccs watch holds a waiting PR's ready event, list_prs shows it in blocked_by, and blocked_automerge and merged_early events say when auto-merge is on for it or it merged first. A wait on a PR closed without merging is dropped by ccs watch (a dependency_dropped event); until then the list's closed field and list_prs' waits_on_closed name it. ccs refuses no merge itself. A PR is its address, owner/repo#N, or repo#N when ccs knows one repo of that name.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pr":    map[string]any{"type": "string", "description": "the PR that must wait"},
				"after": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "what must come first: PRs that must merge (address, owner/repo#N or repo#N), <PR>@<branch> (its merge commit on that branch), or a commit, owner/repo@<sha>, repo@<sha> or its address, each with an optional :<branch> (that commit on the branch; default the repo's default branch)"},
				"drop":  map[string]any{"type": "boolean", "description": "forget what pr waits for instead; default false"},
			},
		},
	},
	{
		"name":        "orchestrator_report",
		"description": "Each orchestrator's scorecard (as ccs orchestrator-report --json): the session ccs orchestrator set up and any session that launched or adopted another through ccs launch, launch_session or adopt (not one whose only children are claude -p runs, teammates or sessions it opened another way), each over the sessions under it. Per orchestrator: response (minutes from an event that needs it, a session stalled or done, a PR ready, merged early or blocked from auto-merge, or a failing PR nobody owns, to its first message or tool call naming it; missed past 4 hours), stalled minutes and the worst session, done-to-close minutes, the user's messages to it that nudge about idle sessions or PRs (each a failure) and that correct it, with the matching lines, its hands-on tool calls (work it should hand off) and ccs commands run through Bash that an MCP tool covers, PRs merged and ready-to-merge minutes, its sessions running now and how many are stalled, done or idle, depth breaches (more than 3 levels, counting the orchestrator), and the previous saved day's numbers. Saves the scorecards as today's unless save is false.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"since_hours":  map[string]any{"type": "integer", "description": "the period: this many hours up to now; default 24"},
				"orchestrator": map[string]any{"type": "string", "description": "only this orchestrator (a session name); default every one"},
				"save":         map[string]any{"type": "boolean", "description": "save the scorecards as today's; default true"},
			},
		},
	},
	{
		"name":        "session_usage",
		"description": "Where the Claude allowance goes (as ccs usage): how full the account's weekly and 5-hour limits are, by Claude's own figures, whether they last at the present pace, and what each session used. By default your own session and every session below it, so an orchestrator can watch its tree; all lists every session. Each session's figure is an estimate: its share of the use ccs can see in this computer's transcripts, never a share of the allowance, and nothing from claude.ai chats, cloud sessions or other computers is in it. Your own session's part says what made it expensive (a long conversation re-read at every step, turns started by notices, the conversation sent again after an hour idle, subagents) and what would make it cheaper.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"session": map[string]any{"type": "string", "description": "this session (its name or id) and those below it; default your own"},
				"all":     map[string]any{"type": "boolean", "description": "every session instead; default false"},
				"period":  map[string]any{"type": "string", "enum": []string{"week", "window", "today"}, "description": "week: since the weekly limit reset (the default); window: this 5-hour limit; today"},
			},
		},
	},
	{
		"name":        "child_notices",
		"description": "Turn child-turn notices on or off for an orchestrator (as ccs hook child-notices on|off). With ccs's Stop hook installed (ccs hook install), you get an automatic notice from \"ccs hook\" when a session you launched or adopted finishes a turn worth telling: it waits on the user, is stalled or done, hit an API error, or opened or merged a PR in that turn. The notice leads with why, then its bucket, its last message cut to 300 characters and its open PRs. A routine turn (idle after ordinary work, or waiting on CI, reviews, tasks or wake-ups), a turn started only by an automatic ccs notice, a turn that sent you a SendMessage, and the same news again within 30 seconds aren't told. Every decision, told or skipped and why, is a child_turn line in pr-events.jsonl. On by default.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"enabled":      map[string]any{"type": "boolean", "description": "true to be told, false to stop"},
				"orchestrator": map[string]any{"type": "string", "description": "the orchestrator's session name; default your own session"},
			},
			"required": []string{"enabled"},
		},
	},
	{
		"name":        "wait_until",
		"description": "Mark your own session as waiting on purpose until a time (as ccs wait-until): a dated check-in, a reply due tomorrow, a deploy window. Until then session_triage calls it waiting_on_external (\"waits until ...\") instead of done, stalled or idle, and ccs watch writes no session_done or session_stalled for it. Use it when you end a turn with nothing to do before a known time and no ScheduleWakeup or CronCreate set (a pending one already counts). The mark ends by itself at that time; clear ends it sooner. With no until, says the current mark.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"until": map[string]any{"type": "string", "description": "when: a duration (90m, 2h, 3d), a date (2026-12-10, meaning 09:00 local), a date and time (2026-12-10 14:00), a time of day (14:00, today or else tomorrow) or RFC3339; at most 30 days ahead"},
				"why":   map[string]any{"type": "string", "description": "what you're waiting for, one line"},
				"clear": map[string]any{"type": "boolean", "description": "remove your mark instead; default false"},
			},
		},
	},
	{
		"name":        "profile_ccs",
		"description": "Record a profile of a running ccs process (as ccs profile), for investigating its CPU use, power or memory with nobody at the keyboard: by default the one running ccs TUI, a 30-second CPU profile. kind heap is a snapshot written at once; cpu and trace record for seconds (at most 300) and always stop by themselves. Answers at once with the file's path and when it's complete (beside ccs's update log; the newest 20 are kept); read it then with go tool pprof -top <path> (go tool trace for a trace). Refused while any ccs is recording a profile. With list, the ccs processes that take profiles (pid, role tui, watch, mcp or serve, version, and any profile recording). Several of a role (there is a ccs mcp per Claude session) need pid.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pid":     map[string]any{"type": "integer", "description": "the ccs process to profile; default the one of role"},
				"role":    map[string]any{"type": "string", "enum": []string{"tui", "watch", "mcp", "serve"}, "description": "which ccs, when pid isn't given; default tui"},
				"kind":    map[string]any{"type": "string", "enum": []string{"cpu", "heap", "trace"}, "description": "default cpu"},
				"seconds": map[string]any{"type": "integer", "description": "how long cpu or trace records, 1 to 300; default 30"},
				"list":    map[string]any{"type": "boolean", "description": "list the processes that take profiles instead; default false"},
			},
		},
	},
}

// childNoticesCall runs child_notices.
func childNoticesCall(raw json.RawMessage) (string, error) {
	var a struct {
		Enabled      *bool  `json:"enabled"`
		Orchestrator string `json:"orchestrator"`
	}
	if err := json.Unmarshal(raw, &a); err != nil || a.Enabled == nil {
		return "", errors.New("enabled (true or false) is required")
	}
	name := strings.TrimSpace(a.Orchestrator)
	if name == "" {
		c, ok := sessions.CallingSession()
		if !ok || c.Name == "" {
			return "", errors.New("couldn't tell which session is calling; pass orchestrator")
		}
		name = c.Name
	}
	if err := SetChildNotices(name, *a.Enabled, time.Now()); err != nil {
		return "", err
	}
	return fmt.Sprintf("child-turn notices %s for %s", map[bool]string{true: "on", false: "off"}[*a.Enabled], name), nil
}

// reportCall runs orchestrator_report.
func reportCall(raw json.RawMessage) (string, error) {
	var a struct {
		Since        int    `json:"since_hours"`
		Orchestrator string `json:"orchestrator"`
		Save         *bool  `json:"save"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	now := time.Now()
	cards, err := BuildReport(ReportOpts{From: now.Add(-time.Duration(clampInt(a.Since, 24, 24*14)) * time.Hour), To: now, Orchestrator: strings.TrimSpace(a.Orchestrator), Now: now})
	if err != nil {
		return "", err
	}
	return reportJSON(withPrevious(cards, a.Save == nil || *a.Save)), nil
}

// prCall runs list_prs, claim_pr, list_claims and depends, which need no transcripts.
func prCall(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Merged      bool     `json:"merged"`
		PR          string   `json:"pr"`
		Thread      string   `json:"thread"`
		Target      string   `json:"target"`
		ThreadsOnly bool     `json:"threads_only"`
		Session     string   `json:"session"`
		Release     bool     `json:"release"`
		Take        bool     `json:"take"`
		After       []string `json:"after"`
		Drop        bool     `json:"drop"`
		Offline     bool     `json:"offline"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	if name == "claim_pr" {
		target := strings.TrimSpace(cmp.Or(a.PR, a.Thread))
		switch {
		case a.PR != "" && a.Thread != "":
			return "", errors.New("give pr or thread, not both")
		case target == "":
			return "", errors.New("pr (or thread) is required")
		}
		return github.ClaimAs(target, strings.TrimSpace(a.Session), a.Release, a.Take, time.Now())
	}
	var args []string
	run := github.RunPRs
	switch name {
	case "list_claims":
		run, args = github.RunClaims, []string{"--json"}
		if t := strings.TrimSpace(a.Target); t != "" {
			if a.ThreadsOnly {
				return "", errors.New("give target or threads_only, not both")
			}
			args = append(args, t)
		} else if a.ThreadsOnly {
			args = append(args, "--threads")
		}
	case "list_prs":
		args = []string{"--json"}
		if a.Merged {
			args = append(args, "--merged")
		}
		if a.Offline {
			args = append(args, "--offline")
		}
	case "depends":
		run = github.RunDepends
		switch {
		case a.PR == "" && len(a.After) == 0 && !a.Drop:
			args = []string{"--json"}
		case a.PR == "":
			return "", errors.New("pr is required with after or drop")
		case a.Drop && len(a.After) > 0:
			return "", errors.New("give after or drop, not both")
		case !a.Drop && len(a.After) == 0:
			return "", errors.New("give the PRs it waits for in after, or drop to forget them")
		default:
			args = []string{a.PR}
			if a.Drop {
				args = append(args, "--drop")
			}
			for _, u := range a.After {
				args = append(args, "--after", u)
			}
		}
	}
	var out, errs strings.Builder
	if run(args, &out, &errs) != 0 {
		return "", errors.New(cmp.Or(strings.TrimSpace(errs.String()), name+" failed"))
	}
	return out.String(), nil
}

// mcpSessionCall runs launch_session, close_session and restart_session,
// which need no transcripts.
func mcpSessionCall(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Name, Brief, Resume, Cwd, Parent, Agent string
		Account                                 string
		Codex, Agy, Force, Cloud                bool
		NoHandback                              bool `json:"no_handback"`
		Preamble                                *bool
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	if name == "close_session" {
		return closeCall(a.Name, raw)
	}
	if name == "restart_session" {
		return restartCall(a.Name, raw)
	}
	if name == "switch_session" {
		return switchCall(a.Name, raw)
	}
	if name == "adopt_session" {
		return sessions.Adopt(a.Name, a.Parent)
	}
	if !filepath.IsAbs(a.Cwd) {
		return "", fmt.Errorf("cwd must be an absolute path")
	}
	codex, agy, err := launchAgent(a.Agent, a.Codex, a.Agy)
	if err != nil {
		return "", err
	}
	a.Codex, a.Agy = codex, agy
	if a.NoHandback && !a.Cloud {
		return "", errors.New("no_handback is for cloud launches")
	}
	if a.Cloud {
		if a.Codex || a.Agy {
			return "", errors.New("cloud starts Claude Code on claude.ai: not with agent codex or agy")
		}
		return capped("launch_session", a.Name, a.Name+" is still starting in the cloud: claude --cloud is creating it; list_sessions shows it (kind cloud, with its address) once it has, and the outcome goes to ccs's activity log", func() (string, error) {
			s, err := cloudLaunchFn(sessions.LaunchOpts{Name: a.Name, Brief: a.Brief, Resume: a.Resume, Cwd: a.Cwd, Account: a.Account, Cloud: true, NoPreamble: a.Preamble != nil && !*a.Preamble, NoHandback: a.NoHandback, RecordParent: true})
			if err != nil {
				return "", err
			}
			return sessions.CloudText(s), nil
		})
	}
	// A slow start is answered before the launch returns: its warning about
	// the tree's size, known before the tab opens, goes in that answer too.
	var warning atomic.Value
	text, err := capped("launch_session", a.Name, a.Name+" is still starting: check with list_sessions in a minute (its parent is recorded already; the outcome goes to ccs's activity log)", func() (string, error) {
		l, err := launchFn(sessions.LaunchOpts{DiscoverTmux: true, Name: a.Name, Brief: a.Brief, Resume: a.Resume, Cwd: a.Cwd, Codex: a.Codex, Agy: a.Agy, Account: a.Account, NoPreamble: a.Preamble != nil && !*a.Preamble, RecordParent: true, Force: a.Force, OnWarning: func(w string) { warning.Store(w) }})
		if err != nil {
			return "", err
		}
		return l.Text(a.Name), nil
	})
	if w, ok := warning.Load().(string); ok && err == nil && !strings.Contains(text, w) {
		text += "\n" + w
	}
	return text, err
}

// launchAgent is launch_session's agent as LaunchOpts' flags: agent
// (claude, codex or agy; default claude), or the older codex and agy
// booleans, which must agree with it when both are given.
func launchAgent(agent string, codex, agy bool) (bool, bool, error) {
	if codex && agy {
		return false, false, errors.New("codex and agy are both true: pick one agent")
	}
	old := ""
	switch {
	case codex:
		old = transcript.KindCodex
	case agy:
		old = transcript.KindAgy
	}
	switch agent {
	case "":
		agent = cmp.Or(old, "claude")
	case "claude", transcript.KindCodex, transcript.KindAgy:
		if old != "" && old != agent {
			return false, false, fmt.Errorf("agent %q contradicts %s: true: give one of them", agent, old)
		}
	default:
		return false, false, fmt.Errorf("agent %q: use claude, codex or agy", agent)
	}
	return agent == transcript.KindCodex, agent == transcript.KindAgy, nil
}

// launchFn is launch_session's work; tests stub it.
var launchFn = sessions.LaunchSession

// cloudLaunchFn is sessions.LaunchCloud, stubbed in tests: the real one
// creates a session on claude.ai.
var cloudLaunchFn = sessions.LaunchCloud

// sessionCallCap is the longest launch_session or close_session holds the
// reply. The server answers one request at a time, and clients give a tool
// call about 10s: a launch can wait far longer for a slow start, which used
// to time the call out and hold up every later one.
var sessionCallCap = 8 * time.Second

// capped runs f, answering with its result if it finishes within
// sessionCallCap, else with slow while f carries on in the background (the
// server lives as long as the session that called it) and its outcome goes
// to the activity log.
func capped(tool, name, slow string, f func() (string, error)) (string, error) {
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := f()
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case <-time.After(sessionCallCap):
		go func() {
			r := <-done
			if r.err != nil {
				state.LogActivity("%s %s: %v", tool, name, r.err)
			} else {
				first, _, _ := strings.Cut(r.text, "\n")
				state.LogActivity("%s %s: %s", tool, name, first)
			}
		}()
		return slow, nil
	}
}

const closeReceiptNote = "A Codex parent must record a fresh receipt before CCS stops the child. Check list_sessions and the activity log before retrying. A retry can duplicate a handover that arrives late."

// closeCall is close_session: sessions.Close, which gives a Claude Code
// session its turn to review its todos and hand over first, unless force.
func closeCall(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Force    bool   `json:"force"`
		Graceful bool   `json:"graceful"`
		Handover bool   `json:"handover"`
		Todos    string `json:"todos"`
		Timeout  int    `json:"timeout_seconds"`
		ID       string `json:"session_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	if a.Force && a.Handover {
		return "", errors.New("force stops it at once, with no handover: drop one of them")
	}
	o := sessions.CloseOpts{ID: a.ID, Force: a.Force, Todos: a.Todos, RequireParent: a.Handover,
		Timeout: time.Duration(clampInt(a.Timeout, 120, 900)) * time.Second}
	caller, _ := sessions.CallingSession()
	if a.Force {
		return capped("close_session", name, name+" is still closing: check with list_sessions in a minute (the outcome goes to ccs's activity log)", func() (string, error) {
			return closeWith(name, o)
		})
	}
	// The turn takes minutes and a tool call has far less, so this answers
	// once the notice is sent, as restart_session answers once its tab is up;
	// the wait and the close go on here in the background (this server lives
	// as long as the session that called it), the outcome to the activity log
	// and, when open todos keep it running, to the caller as a notice.
	type result struct {
		text string
		err  error
	}
	sent := make(chan int, 1)
	pending := make(chan sessions.ReceiptWait, 1)
	done := make(chan result, 1)
	o.OnSent = func(pid int) { sent <- pid }
	// A Codex parent cannot take queued input while it waits on us.
	// A different caller may still get a definitive reply within the cap.
	o.OnReceiptWait = func(w sessions.ReceiptWait) {
		if caller.ID != "" && caller.ID == w.ParentID && caller.Kind == transcript.KindCodex {
			pending <- w
		}
	}
	go func() {
		text, err := closeWith(name, o)
		done <- result{text, err}
	}()
	logLater := func() {
		go func() {
			r := <-done
			if r.err != nil {
				state.LogActivity("close_session %s: %v", name, r.err)
				var held *sessions.OpenTodosError
				if errors.As(r.err, &held) && caller.ID != "" && caller.Name != held.Parent {
					tellCaller(caller, held.Error())
				}
			} else {
				state.LogActivity("close_session %s: %s", name, r.text)
			}
		}()
	}
	select {
	case r := <-done:
		return r.text, r.err
	case w := <-pending:
		logLater()
		status := "The handover is queued for this session."
		if w.Uncertain {
			status = "The handover queue did not confirm acceptance."
		}
		return fmt.Sprintf("%s is still open. %s Codex may take it after this turn ends. CCS can close it only after a receipt by %s and fresh checks. A late handover can leave the child running. Check list_sessions before retrying to avoid a duplicate.", name, status, w.Deadline.UTC().Format(time.RFC3339Nano)), nil
	case pid := <-sent:
		logLater()
		return fmt.Sprintf("asked %s (pid %d) to evaluate its todos and hand over to its parent. CCS checks whether it can close once idle or after %s. If open todos remain, ask the user whether to move them, leave them or keep the session running. %s", name, pid, o.Timeout, closeReceiptNote), nil
	case <-time.After(sessionCallCap):
		// Neither sent nor refused yet (finding the parent or the session
		// took long): answer within the cap and let it run on.
		logLater()
		return name + " is still handing over. " + closeReceiptNote, nil
	}
}

// closeWith is sessions.Close, stubbed in tests.
var closeWith = sessions.Close

// tellCaller sends the calling session an automatic notice (a held close's
// question). Stubbed in tests.
var tellCaller = func(c sessions.Caller, text string) {
	if err := sessions.TellSession(c.ID, text); err != nil {
		state.LogActivity("close_session: couldn't tell %s: %v", c.Name, err)
	}
}

// restartSession is sessions.RestartSession, stubbed in tests.
var restartSession = sessions.RestartSession

// restartCall is restart_session. It returns once the new tab is open; the
// wait for the resumed session to register goes on here in the background
// (this server lives as long as the session that called it) and its outcome
// goes to the activity log.
func restartCall(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Force   bool   `json:"force"`
		Timeout int    `json:"timeout_seconds"`
		ID      string `json:"session_id"`
		Account string `json:"account"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	type result struct {
		text string
		err  error
	}
	tab := make(chan string, 1)
	done := make(chan result, 1)
	go func() {
		var stopped string
		text, err := restartSession(sessions.RestartOpts{
			Name: name, ID: a.ID, Force: a.Force, Account: a.Account,
			Timeout:   time.Duration(clampInt(a.Timeout, 120, 900)) * time.Second,
			OnStopped: func(summary string) { stopped = summary },
			OnTab: func(tty string) {
				if stopped != "" {
					tab <- fmt.Sprintf("stopped %s%s. Resuming the same conversation on %s. list_sessions shows it once it's up", name, stopped, tty)
					return
				}
				tab <- fmt.Sprintf("stopped %s and opened its new tab on %s, where it is resuming the same conversation: list_sessions shows it once it's up", name, tty)
			},
		})
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case msg := <-tab:
		go func() {
			if r := <-done; r.err != nil {
				state.LogActivity("restart_session %s: %v", name, r.err)
			}
		}()
		return msg, nil
	}
}

// switchSession is sessions.SwitchSession, stubbed in tests.
var switchSession = sessions.SwitchSession

// switchCall is switch_session. Waiting for a Claude Code session's
// handover note takes minutes and a tool call has far less, so it answers
// once the new tab is open, or within sessionCallCap saying it's still
// going; the rest goes on here in the background (this server lives as long
// as the session that called it), the outcome to the activity log.
func switchCall(name string, raw json.RawMessage) (string, error) {
	var a struct {
		To      string `json:"to"`
		Force   bool   `json:"force"`
		Timeout int    `json:"timeout_seconds"`
		ID      string `json:"session_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	if strings.TrimSpace(a.To) == "" {
		return "", errors.New("to (claude, codex or agy) is required")
	}
	type result struct {
		text string
		err  error
	}
	tab := make(chan string, 1)
	done := make(chan result, 1)
	go func() {
		text, err := switchSession(sessions.SwitchOpts{
			Name: name, ID: a.ID, To: a.To, Force: a.Force,
			Timeout: time.Duration(clampInt(a.Timeout, 120, 900)) * time.Second,
			OnTab:   func(tty string) { tab <- tty },
		})
		done <- result{text, err}
	}()
	logLater := func() {
		go func() {
			if r := <-done; r.err != nil {
				state.LogActivity("switch_session %s: %v", name, r.err)
			} else {
				first, _, _ := strings.Cut(r.text, "\n")
				state.LogActivity("switch_session %s: %s", name, first)
			}
		}()
	}
	select {
	case r := <-done:
		return r.text, r.err
	case tty := <-tab:
		logLater()
		return fmt.Sprintf("Opened the new tab for %s in %s on %s. The transfer is pending until ccs verifies the session. Check list_sessions and the activity log for the outcome.", name, a.To, tty), nil
	case <-time.After(sessionCallCap):
		logLater()
		return name + " is still switching (a running Claude Code session is writing its handover note first): check with list_sessions in a few minutes (the outcome goes to ccs's activity log)", nil
	}
}

func Call(name string, raw json.RawMessage, load mcpSource) (string, error) {
	if name == "receive_handover" {
		return receiveHandover(raw)
	}
	if name == "launch_session" || name == "close_session" || name == "restart_session" || name == "switch_session" || name == "adopt_session" {
		return mcpSessionCall(name, raw)
	}
	if name == "list_prs" {
		var a struct {
			Tree    bool   `json:"tree"`
			Merged  bool   `json:"merged"`
			Session string `json:"session"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &a); err != nil {
				return "", fmt.Errorf("bad arguments: %v", err)
			}
		}
		if a.Tree {
			return prTreeCall(a.Session, a.Merged, load)
		}
	}
	if name == "list_prs" || name == "claim_pr" || name == "list_claims" || name == "depends" {
		return prCall(name, raw)
	}
	if name == "orchestrator_report" {
		return reportCall(raw)
	}
	if name == "session_usage" {
		return usageCall(raw)
	}
	if name == "child_notices" {
		return childNoticesCall(raw)
	}
	if name == "wait_until" {
		return waitUntilCall(raw)
	}
	if name == "send_message" || name == "read_messages" || name == "message_status" {
		return messageCall(name, raw)
	}
	if name == "subscribe_events" || name == "unsubscribe_events" || name == "list_events" {
		return eventCall(name, raw)
	}
	if name == "profile_ccs" {
		return profileCall(raw)
	}
	if name == "search_decisions" {
		return searchDecisionsCall(raw)
	}
	if name == "log_decision" {
		return logDecisionCall(raw, time.Now())
	}
	if name == "document_add" || name == "document_drop" {
		return documentCall(name, raw)
	}
	if isListTool(name) {
		return listCall(name, raw, time.Now())
	}
	var a struct {
		Query      string `json:"query"`
		Project    string `json:"project"`
		MaxResults int    `json:"max_results"`
		Limit      int    `json:"limit"`
		Offset     int    `json:"offset"`
		SessionID  string `json:"session_id"`
		Headless   bool   `json:"include_headless"`
		LiveOnly   bool   `json:"live_only"`
		StallAfter int    `json:"stall_after_minutes"`
		Parent     string `json:"parent"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	if name == "session_triage" || name == "list_sessions" && a.LiveOnly {
		load = liveOr(load)
	}
	if name == "read_session" && LoadOne != nil {
		if text, ok, err := readTail(a.SessionID, a.Query, a.Offset, clampInt(a.Limit, 40, 200)); ok {
			return text, err
		}
		convs, err := LoadOne(a.SessionID)
		if err != nil {
			return "", fmt.Errorf("couldn't read sessions: %v", err)
		}
		if len(convs) == 0 && a.SessionID != "" {
			return "", fmt.Errorf("no session %q", a.SessionID)
		}
		return mcpRead(convs, a.SessionID, a.Query, a.Offset, clampInt(a.Limit, 40, 200))
	}
	convs, err := load()
	if err != nil {
		return "", fmt.Errorf("couldn't read sessions: %v", err)
	}
	var live map[string]sessions.LiveSession
	if name == "list_sessions" {
		// Fill gaps before filtering so excluded transcripts cannot reappear
		// as fresh sessions. Use the same scan for live_only and live lines.
		live = liveSessions()
		convs = append(slices.Clip(convs), freshSessions(convs, live, a.Headless)...)
	}
	if a.Project != "" {
		p := strings.ToLower(a.Project)
		kept := convs[:0:0]
		for _, c := range convs {
			if strings.Contains(strings.ToLower(c.Cwd), p) {
				kept = append(kept, c)
			}
		}
		convs = kept
	}
	if name == "session_triage" {
		stall := DefaultStallAfter
		if a.StallAfter > 0 {
			stall = time.Duration(a.StallAfter) * time.Minute
		}
		rows := callerTriage(convs, liveSessions(), time.Now(), stall, sessions.EventThread)
		if a.Project != "" {
			p := strings.ToLower(a.Project)
			kept := rows[:0]
			for _, r := range rows {
				if strings.Contains(strings.ToLower(r.Cwd), p) {
					kept = append(kept, r)
				}
			}
			rows = kept
		}
		if a.Parent != "" {
			kept := rows[:0]
			for _, r := range rows {
				if r.Parent == a.Parent {
					kept = append(kept, r)
				}
			}
			rows = kept
		}
		return triageJSON(rows, stall), nil
	}
	if name == "search_sessions" && transcript.ParseQuery(a.Query).Has(transcript.FilterIs, "headless") {
		a.Headless = true // is:headless asks for them, as in the list
	}
	if name != "read_session" && !a.Headless { // read_session reads any session by id
		kept := convs[:0:0]
		for _, c := range convs {
			if !c.Headless() {
				kept = append(kept, c)
			}
		}
		convs = kept
	}
	switch name {
	case "search_sessions":
		convs = slices.DeleteFunc(slices.Clone(convs), func(c transcript.Conversation) bool { return transcript.HideFromSearch(c, a.Query) })
		return mcpSearch(convs, liveSessions(), a.Query, clampInt(a.MaxResults, 10, 50))
	case "list_sessions":
		every := convs // a resume still starting isn't live, but is named from its conversation
		if a.LiveOnly {
			kept := convs[:0:0]
			for _, c := range convs {
				if _, ok := live[c.SessionID]; ok {
					kept = append(kept, c)
				}
			}
			convs = kept
		}
		names := sessions.LiveNames(live)
		parents := sessions.ParentNamesLoaded(convs, names)
		sessions.ExecParentNames(parents, convs, names)
		if a.Parent != "" {
			kept := convs[:0:0]
			for _, c := range convs {
				if parents[c.SessionID] == a.Parent {
					kept = append(kept, c)
				}
			}
			convs = kept
		}
		return startingList(a.Parent, live, every) + cloudList(a.Parent, time.Now()) + mcpList(convs, live, parents, names, clampInt(a.Limit, 20, 100)), nil
	case "read_session":
		return mcpRead(convs, a.SessionID, a.Query, a.Offset, clampInt(a.Limit, 40, 200))
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

// mcpFilterKnown: search_sessions can apply f. Pins, unread marks, snoozes
// and PRs are the list's, so only ccs's list filters by them.
func mcpFilterKnown(f transcript.Filter) bool {
	if f.Key != transcript.FilterIs {
		return f.Key != transcript.FilterPR
	}
	return slices.Contains([]string{"live", "closed", "busy", "idle", "waiting", "stuck", "headless"}, f.Value)
}

// mcpFiltersMatch applies search_sessions' filters (mcpFilterKnown) to c,
// whose running session, if any, is l.
func mcpFiltersMatch(filters []transcript.Filter, c transcript.Conversation, l sessions.LiveSession, running bool, now time.Time) bool {
	for _, f := range filters {
		if ok, known := f.MatchConv(c, now); known {
			if !ok {
				return false
			}
			continue
		}
		var match bool
		switch f.Value {
		case "live":
			match = running
		case "closed":
			match = !running
		case "busy", "idle", "waiting":
			match = running && l.Stat.Status == f.Value
		case "stuck":
			match = running && stuckLive(c, l, now)
		}
		if match == f.Neg {
			return false
		}
	}
	return true
}

func clampInt(v, def, hi int) int {
	if v <= 0 {
		return def
	}
	return min(v, hi)
}

// Header is one session's summary line for search and list results.
func Header(c transcript.Conversation) string {
	return headerWith(c, fmt.Sprintf("%d messages", len(c.Messages)))
}

// headerWith is Header with size in place of its message count.
func headerWith(c transcript.Conversation, size string) string {
	kind, resume := "claude", "claude --resume "
	switch c.Kind {
	case transcript.KindCodex:
		kind, resume = transcript.KindCodex, "codex resume "
	case transcript.KindAgy:
		kind, resume = transcript.KindAgy, "agy --conversation "
	}
	return fmt.Sprintf("%s · %s\n  kind %s · session %s · project %s · last active %s (%s) · %s\n  resume: cd %s && %s%s",
		transcript.ShortTopic(c), transcript.ShortModel(c), kind, c.SessionID, c.Cwd, transcript.FormatTimestamp(c.LastTimestamp), transcript.FormatAgo(c.LastTimestamp, time.Now()),
		size, c.Cwd, resume, c.SessionID)
}

// mcpSearch orders as the list does while searching: running sessions
// first, then those named after the query (its title, or a running one's
// Claude Code name), then the words as a phrase, then the rest; within each,
// most matching messages, then last active.
func mcpSearch(convs []transcript.Conversation, live map[string]sessions.LiveSession, query string, n int) (string, error) {
	query = strings.TrimSpace(query) // as the list reads it: "  foo " is "foo"
	q := transcript.SplitQuery(query)
	if q.Empty() {
		return "", fmt.Errorf("query is empty")
	}
	words, err := transcript.ParseSearch(q.Free())
	if err != nil {
		return "", fmt.Errorf("query is an invalid pattern (put it in double quotes to look for it as typed): %w", err)
	}
	for _, f := range q.Filters {
		if !mcpFilterKnown(f) {
			return "", fmt.Errorf("search_sessions can't filter by %s:%s (it needs ccs's list: pins, unread marks, PRs); it takes in:, age:, kind: and is:live, closed, busy, idle, waiting, stuck, headless", f.Key, f.Value)
		}
	}
	now := time.Now()
	type hit struct {
		c       transcript.Conversation
		running bool
		rank    int // matchRank: named after the query, then the words as a phrase, then the rest
		hits    int
		snippet string
	}
	var found []hit
	look := func(words *transcript.Search) {
		for _, c := range convs {
			lower := c.SearchLower
			if lower == "" {
				lower = transcript.SearchLowerOf(c)
			}
			l, running := live[c.SessionID]
			if !mcpFiltersMatch(q.Filters, c, l, running, now) {
				continue
			}
			h := hit{c: c, running: running, rank: 2}
			if words != nil {
				var ok bool
				if h.rank, ok = words.MatchSession(c, lower, l.Stat.Name); !ok {
					continue
				}
				for _, m := range c.Messages {
					if words.Match(transcript.StripArtifactNotice(m.Text)) {
						h.hits++
						if h.snippet == "" {
							h.snippet = snippetOf(words, transcript.CleanText(m.Text), 240)
						}
					}
				}
			}
			found = append(found, h)
		}
	}
	look(words)
	apart := false
	if len(found) == 0 && words != nil {
		if a := words.Apart(); a != nil {
			look(a)
			apart = len(found) > 0
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		if a, b := found[i].rank == transcript.RankExact, found[j].rank == transcript.RankExact; a != b {
			return a
		}
		if found[i].running != found[j].running {
			return found[i].running
		}
		if found[i].rank != found[j].rank {
			return found[i].rank < found[j].rank
		}
		if found[i].hits != found[j].hits {
			return found[i].hits > found[j].hits
		}
		return found[i].c.LastTimestamp > found[j].c.LastTimestamp
	})
	if len(found) == 0 {
		return fmt.Sprintf("No sessions match: %s", query), nil
	}
	var b strings.Builder
	if apart {
		b.WriteString("No one message has all of these words; these sessions have them in different messages.\n")
	}
	fmt.Fprintf(&b, "%d sessions match %q", len(found), query)
	if len(found) > n {
		fmt.Fprintf(&b, " (showing %d)", n)
	}
	b.WriteString("\n")
	for i, h := range found[:min(n, len(found))] {
		fmt.Fprintf(&b, "\n%d. %s\n  %d matching messages", i+1, Header(h.c), h.hits)
		if h.snippet != "" {
			fmt.Fprintf(&b, ", e.g.: %s", h.snippet)
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// startingList is list_sessions' lines for launches and resumes still
// starting in their tab with no session registered (startingRows), under
// parent when given, "" when there are none: no scan of the running
// sessions finds them. convs names the resumes.
func startingList(parent string, live map[string]sessions.LiveSession, convs []transcript.Conversation) string {
	haveName, haveID := map[string]bool{}, map[string]bool{}
	for id, l := range live {
		haveName[l.Stat.Name], haveID[id] = true, true
	}
	now := time.Now()
	var b strings.Builder
	for _, r := range startingRows(haveName, haveID, convs) {
		if parent != "" && r.Parent != parent {
			continue
		}
		fmt.Fprintf(&b, "- %s (%s, %s): %s\n", r.Name, cmp.Or(r.Kind, "claude"), r.Cwd, r.state(now))
		if r.Session != "" {
			fmt.Fprintf(&b, "  resuming session %s\n", r.Session)
		}
		if r.Parent != "" {
			fmt.Fprintf(&b, "  parent: %s\n", r.Parent)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "Starting (launched or resumed, no session registered yet):\n" + b.String() + "\n"
}

func mcpList(convs []transcript.Conversation, live map[string]sessions.LiveSession, parents, names map[string]string, n int) string {
	now := time.Now()
	sort.SliceStable(convs, func(i, j int) bool { return convs[i].LastTimestamp > convs[j].LastTimestamp })
	var b strings.Builder
	fmt.Fprintf(&b, "%d sessions", len(convs))
	if len(convs) > n {
		fmt.Fprintf(&b, " (newest %d)", n)
	}
	b.WriteString("\n")
	lists := sessions.LoadLists()
	for i, c := range convs[:min(n, len(convs))] {
		fmt.Fprintf(&b, "\n%d. %s\n", i+1, Header(c))
		fmt.Fprintf(&b, "  account: %s\n", sessions.AccountOf(c))
		if p := parents[c.SessionID]; p != "" {
			fmt.Fprintf(&b, "  parent: %s\n", p)
		}
		name := cmp.Or(names[c.SessionID], listName(c))
		if t, _, _ := todoCounts(lists, name, c.SessionID, names, now); t > 0 {
			fmt.Fprintf(&b, "  todos: %d open (list_items session %s)\n", t, cmp.Or(name, c.SessionID))
		}
		if l, ok := live[c.SessionID]; ok {
			b.WriteString(sessionRow(c, l, true, now).liveLine(now) + "\n")
		}
	}
	return b.String()
}

const mcpMessageRunes = 4000

func mcpRead(convs []transcript.Conversation, id, query string, offset, limit int) (string, error) {
	if id == "" {
		return "", fmt.Errorf("session_id is required")
	}
	var match []transcript.Conversation
	for _, c := range convs {
		if c.SessionID == id {
			match = []transcript.Conversation{c}
			break
		}
		if strings.HasPrefix(c.SessionID, id) {
			match = append(match, c)
		}
	}
	switch {
	case len(match) == 0:
		return "", fmt.Errorf("no session %q (it may be older than the search window; ccs mcp --all searches everything)", id)
	case len(match) > 1:
		return "", fmt.Errorf("%q matches %d sessions; give more of the id", id, len(match))
	}
	c := match[0]
	entries := readEntries(c)
	idx := make([]int, 0, len(entries))
	words, err := transcript.ParseSearch(query)
	if err != nil {
		return "", fmt.Errorf("query is an invalid pattern (put it in double quotes to look for it as typed): %w", err)
	}
	if words != nil {
		keep := map[int]bool{}
		for i, e := range entries {
			if words.Match(e.text) {
				keep[i-1], keep[i], keep[i+1] = true, true, true
			}
		}
		for i := range entries {
			if keep[i] {
				idx = append(idx, i)
			}
		}
	} else {
		for i := range entries {
			idx = append(idx, i)
		}
	}
	if offset < 0 {
		offset = max(len(idx)+offset, 0)
	}
	offset = min(offset, len(idx))
	page := idx[offset:min(offset+limit, len(idx))]

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", Header(c))
	fmt.Fprintf(&b, "messages %d-%d of %d", offset+1, offset+len(page), len(idx))
	if query != "" {
		fmt.Fprintf(&b, " matching %q (with context)", query)
	}
	if offset+len(page) < len(idx) {
		fmt.Fprintf(&b, "; more with offset=%d", offset+len(page))
	}
	b.WriteString("\n")
	for _, i := range page {
		writeEntry(&b, c, entries[i], i)
	}
	return b.String(), nil
}

// writeEntry writes one read_session entry, numbered i.
func writeEntry(b *strings.Builder, c transcript.Conversation, e readEntry, i int) {
	if e.msg < 0 {
		fmt.Fprintf(b, "\n[%d] %s %s:\n%s\n", i, transcript.FormatTimestamp(e.ts), e.who, cutText(e.text))
		return
	}
	m := c.Messages[e.msg]
	who, text := agentOf(c), transcript.CleanText(m.Text)
	if c.Kind == transcript.KindAgy {
		who = "Agy"
	}
	if m.Role == "sent" {
		who += ", to " + transcript.ShortAddr(m.To)
	}
	if ev, ok := transcript.ChannelParts(text); ok && m.Role == "channel" {
		who, text = "Note", ev.Line()
		if ev.Link != "" {
			text += "\n" + ev.Link
		}
		if ev.Detail != "" {
			text += "\n" + ev.Detail
		}
	}
	if m.Role == transcript.RoleCompact {
		who = "Compaction summary (not typed by the user)"
	}
	if m.Role == "user" {
		who = "User"
		if from, body, ok := transcript.PeerPartsForModel(text); ok {
			who, text = "From "+from, body
		} else if tag, summary, ok := transcript.HarnessNote(text); ok {
			who, text = "Note", tag+" · "+summary
		}
	}
	fmt.Fprintf(b, "\n[%d] %s %s:\n%s\n", i, transcript.FormatTimestamp(m.Ts), who, cutText(text))
}

func cutText(text string) string {
	if r := []rune(text); len(r) > mcpMessageRunes {
		return string(r[:mcpMessageRunes]) + fmt.Sprintf("… (%d more characters)", len(r)-mcpMessageRunes)
	}
	return text
}

// readEntry is one item read_session lists: a message (msg its index), or
// part of an AskUserQuestion (msg -1), which the transcript keeps out of
// the messages.
type readEntry struct {
	msg           int
	who, text, ts string
}

// readEntries is c's messages with each AskUserQuestion put where it was
// asked: one entry per question with its options, then one per answer with
// the choice and the user's notes (or the result as Claude Code wrote it,
// when the transcript doesn't hold the choices). The query filter reads
// e.text, which for a message is its raw text.
func readEntries(c transcript.Conversation) []readEntry {
	// Questions go where they were asked and answers where their result
	// arrived, since a message can come in while the menu waits.
	type placed struct {
		at int // before message at
		e  readEntry
	}
	var extra []placed
	for _, a := range c.Asks {
		for _, q := range a.Questions {
			extra = append(extra, placed{a.At, readEntry{msg: -1, who: "Claude asks (AskUserQuestion)", text: q.Text(), ts: a.Ts}})
		}
		answer := func(who, text string) {
			extra = append(extra, placed{a.AnswerAt, readEntry{msg: -1, who: who, text: text, ts: a.AnswerTs}})
		}
		switch {
		case !a.Answered:
		case len(a.Answers) > 0:
			for _, ans := range a.Answers {
				answer("User answered", ans.Text())
			}
		case a.Failed:
			answer("User declined", cmp.Or(a.Result, "(no answer)"))
		default:
			answer("User answered", cmp.Or(a.Result, "(no answer)"))
		}
	}
	sort.SliceStable(extra, func(i, j int) bool { return extra[i].at < extra[j].at })
	out := make([]readEntry, 0, len(c.Messages)+len(extra))
	for i := 0; i <= len(c.Messages); i++ {
		for len(extra) > 0 && extra[0].at <= i {
			out = append(out, extra[0].e)
			extra = extra[1:]
		}
		if i < len(c.Messages) {
			out = append(out, readEntry{msg: i, text: c.Messages[i].Text})
		}
	}
	return out
}

// snippetOf is snippetAround s's first match of words.
func snippetOf(words *transcript.Search, s string, width int) string {
	term := ""
	if at := words.Spans(s); len(at) > 0 {
		term = strings.ToLower(strings.Join(strings.Fields(s[at[0][0]:at[0][1]]), " "))
	}
	return snippetAround(s, term, width)
}

// snippetAround returns about width characters of s centred on the first
// case-insensitive match of term, on one line.
func snippetAround(s, term string, width int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	at := strings.Index(strings.ToLower(s), term)
	if at < 0 {
		return transcript.Truncate(s, width)
	}
	pos := len([]rune(s[:at]))
	start := max(pos-width/2, 0)
	end := min(start+width, len(r))
	out := string(r[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(r) {
		out += "…"
	}
	return out
}

// Main is `ccs mcp`: serve until stdin closes. Logs go to stderr, which
// Claude Code keeps out of the protocol stream.
func Main(cutoff time.Time, maxSize int64, excludeDirs []string) {
	load := func() ([]transcript.Conversation, error) {
		convs, err := transcript.GetConversations(cutoff, maxSize, excludeDirs)
		return recordClouds(convs), err
	}
	UseLiveLoads()
	AfterCall = transcript.DropParseCache
	stopEvents := make(chan struct{})
	go eventLoop(stopEvents)
	defer close(stopEvents)
	err := RunMCP(os.Stdin, os.Stdout, load)
	stats.Flush()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ccs mcp:", err)
		os.Exit(1)
	}
}
