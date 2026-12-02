package mcp

// `ccs hook pre-tool` is a Claude Code PreToolUse hook: before a session posts
// to a Slack thread, or reviews, comments on or merges a PR, it looks up who
// claims that thread or PR (ccs claim, github.OwnersOfTarget). When another
// running session does, it adds a note to the session's context naming the
// owner and saying to message it instead. Claude Code adds that note beside
// the tool's result, so it reaches the session after the call has run. It never blocks and never asks:
// it prints no permission decision, so the call goes through the usual
// permission flow, and any failure prints nothing.

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
)

// preToolMatcher is the tools the hook runs for: Bash (gh, curl to Slack's
// API) and MCP tools with slack in their name. Every other tool call never
// starts ccs.
const preToolMatcher = `Bash|mcp__.*[Ss]lack.*`

// preToolTimeout is its timeout in the settings (seconds); the hook gives
// up well before it (preToolDeadline).
const preToolTimeout = 10

// preToolDeadline is the most the hook spends before printing nothing.
var preToolDeadline = 3 * time.Second

type preToolRequest struct {
	Event     string          `json:"hook_event_name"`
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	Tool      string          `json:"tool_name"`
	Input     json.RawMessage `json:"tool_input"`
}

// slackPostTool: a Slack MCP tool that posts, schedules or drafts a message
// (not one that reads, searches or reacts).
var slackPostTool = regexp.MustCompile(`(?i)^mcp__.*slack.*(send|post|reply|schedule|draft)`)

var (
	// gh pr review|comment|merge, then its arguments up to the end of that command
	ghPRCmd = regexp.MustCompile(`\bgh\s+pr\s+(review|comment|merge)\b([^;&|\n]*)`)
	// gh api's path to a PR's reviews or comments (an issue's comments are a PR's
	// conversation comments)
	ghAPIPath  = regexp.MustCompile(`\bgh\s+api\b[^;&|\n]*?\brepos/([\w.-]+)/([\w.-]+)/(?:pulls/(\d+)/(?:reviews|comments|merge)|issues/(\d+)/comments)\b`)
	ghRepoFlag = regexp.MustCompile(`(?:--repo|-R)[=\s]+([\w.-]+/[\w.-]+)`)
	prURLIn    = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)
	ghPRNumber = regexp.MustCompile(`^#?(\d+)$`)
	// Slack's Web API through curl or a script: chat.postMessage or
	// chat.scheduleMessage with a channel id and a thread_ts
	slackAPI      = regexp.MustCompile(`\bchat\.(postMessage|scheduleMessage)\b`)
	slackChannel  = regexp.MustCompile(`"?channel"?\s*[:=]\s*"?([CDG][A-Z0-9]{2,})\b`)
	slackThreadTS = regexp.MustCompile(`"?thread_ts"?\s*[:=]\s*"?(\d{9,11}\.\d{6})\b`)
)

// gitRemote is the github.com owner/repo of the folder's origin, "" when
// none. Stubbed in tests.
var gitRemote = func(dir string) string {
	if dir == "" {
		return ""
	}
	out, err := proc.RunBounded(time.Second, nil, "git", "-C", dir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return repoOfRemote(strings.TrimSpace(string(out)))
}

// repoOfRemote reads owner/repo from a github.com remote, https or ssh.
func repoOfRemote(r string) string {
	r = strings.TrimSuffix(r, ".git")
	for _, p := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
		if rest, ok := strings.CutPrefix(r, p); ok && strings.Count(rest, "/") == 1 {
			return rest
		}
	}
	return ""
}

// preToolTargets is the PRs and Slack threads a tool call acts on, as keys
// github.OwnersOfTarget takes. A call it can't read names nothing.
func preToolTargets(req preToolRequest) []string {
	var targets []string
	add := func(t string) {
		if t != "" && !slices.Contains(targets, t) {
			targets = append(targets, t)
		}
	}
	if req.Tool != "Bash" {
		if !slackPostTool.MatchString(req.Tool) {
			return nil
		}
		var in map[string]any
		if json.Unmarshal(req.Input, &in) != nil {
			return nil
		}
		ch, _ := firstString(in, "channel_id", "channel")
		ts, _ := firstString(in, "thread_ts")
		if ch != "" && ts != "" {
			if key, ok := github.ParseThread(github.ThreadPrefix + ch + "/" + ts); ok {
				add(key)
			}
		}
		return targets
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(req.Input, &in) != nil || in.Command == "" {
		return nil
	}
	cmd := in.Command
	for _, m := range ghPRCmd.FindAllStringSubmatch(cmd, -1) {
		args := m[2]
		if u := prURLIn.FindString(args); u != "" {
			add(u)
			continue
		}
		repo := ""
		if r := ghRepoFlag.FindStringSubmatch(args); r != nil {
			repo = r[1]
		}
		for _, f := range strings.Fields(args) {
			if n := ghPRNumber.FindStringSubmatch(f); n != nil {
				if repo == "" {
					repo = gitRemote(req.Cwd)
				}
				if repo != "" {
					add("https://github.com/" + repo + "/pull/" + n[1])
				}
				break
			}
		}
	}
	for _, m := range ghAPIPath.FindAllStringSubmatch(cmd, -1) {
		add("https://github.com/" + m[1] + "/" + m[2] + "/pull/" + m[3] + m[4])
	}
	if slackAPI.MatchString(cmd) {
		ch, ts := slackChannel.FindStringSubmatch(cmd), slackThreadTS.FindStringSubmatch(cmd)
		if ch != nil && ts != nil {
			if key, ok := github.ParseThread(github.ThreadPrefix + ch[1] + "/" + ts[1]); ok {
				add(key)
			}
		}
	}
	return targets
}

func firstString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return strings.TrimSpace(s), true
		}
	}
	return "", false
}

// ownedElsewhere is a warning line for each target that a running session
// other than self claims.
func ownedElsewhere(targets []string, self string) []string {
	var lines []string
	for _, t := range targets {
		r, err := github.OwnersOfTarget(t)
		if err != nil {
			continue
		}
		var others []string
		mine := false
		for _, o := range r.Detail {
			if o.Session == self {
				mine = true
				continue
			}
			others = append(others, o.Name)
		}
		if len(others) == 0 {
			continue
		}
		what := "PR"
		if r.Kind == "slack_thread" {
			what = "Slack thread"
		}
		also := ""
		if mine {
			also = " (you claim it too)"
		}
		lines = append(lines, fmt.Sprintf("%s %s is claimed by the running session %s%s.", what, r.Target, strings.Join(others, ", "), also))
	}
	return lines
}

// ownerWarning is the note added to the session's context.
func ownerWarning(lines []string) string {
	return "[ccs: one owner per PR and Slack thread] " + strings.Join(lines, " ") +
		" This call went ahead (ccs only warns). Unless your user asked you to act there yourself, leave it to that session from now on: send it what you found with SendMessage (or ccs's send_message) instead of posting, reviewing, commenting or merging, and tell it about what you just did there."
}

// preToolHook reads the PreToolUse input and prints the warning, or nothing.
func preToolHook(stdin io.Reader, stdout io.Writer) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return
	}
	var req preToolRequest
	if json.Unmarshal(raw, &req) != nil || req.Event != "PreToolUse" || req.SessionID == "" {
		return
	}
	targets := preToolTargets(req)
	if len(targets) == 0 {
		return
	}
	done := make(chan []string, 1)
	go func() { done <- ownedElsewhere(targets, req.SessionID) }()
	var lines []string
	select {
	case lines = <-done:
	case <-time.After(preToolDeadline):
		state.LogActivity("ccs hook pre-tool: gave up looking up owners of %s", strings.Join(targets, ", "))
		return
	}
	if len(lines) == 0 {
		return
	}
	state.LogActivity("ccs hook pre-tool: warned session %s (%s): %s", req.SessionID, req.Tool, strings.Join(lines, " "))
	stats.Record("hook.owner_warning", "")
	stats.Flush() // ccs hook exits straight after
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":     "PreToolUse",
		"additionalContext": ownerWarning(lines),
	}})
	fmt.Fprintln(stdout, string(out))
}
