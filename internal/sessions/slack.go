package sessions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Slack subscriptions held through the slack-inbox plugin's channel server.
// Each Claude Code session that subscribes owns one file,
// <state dir>/subscriptions/<session id>.json, written by the plugin and only
// ever read here: whether it takes the user's inbox, and the conversations
// (channel, DM, group DM) and threads it gets every message of. ccs reads ids
// and flags only; the files hold no message text.

// SlackSub is one subscription: a whole conversation, or one thread in it.
type SlackSub struct {
	Conversation string `json:"conversation"`
	Thread       string `json:"thread_ts,omitempty"`
	Own          bool   `json:"include_own,omitempty"` // the user's own messages there too
	// WholeDM: every message of a DM or group DM (an id starting D or G),
	// not one thread of it. These are what to look for: a session rarely
	// needs a whole conversation with someone.
	WholeDM bool `json:"whole_dm,omitempty"`
}

// SlackSubs is what one session is subscribed to.
type SlackSubs struct {
	Inbox         bool       `json:"inbox,omitempty"`     // everything addressed to the user
	InboxOwn      bool       `json:"inbox_own,omitempty"` // with the inbox, everything the user posts
	Conversations int        `json:"conversations"`       // whole conversations
	Threads       int        `json:"threads"`
	WholeDMs      int        `json:"whole_dms,omitempty"` // of Conversations, DMs and group DMs
	Subs          []SlackSub `json:"subs,omitempty"`
}

// Empty is true when it holds nothing at all.
func (s *SlackSubs) Empty() bool {
	return s == nil || (!s.Inbox && len(s.Subs) == 0)
}

// The plugin's own checks on what it stores: anything else is skipped, so
// nothing but an id reaches a terminal.
var (
	slackConversation = regexp.MustCompile(`^[CDG][A-Z0-9]{2,}$`)
	slackTS           = regexp.MustCompile(`^\d{9,11}\.\d{6}$`)
	slackFileID       = regexp.MustCompile(`[^\w-]`)
)

// SlackStateDir is the plugin's state folder, as it works it out:
// SLACK_INBOX_STATE_DIR, else state_dir in its config file
// (SLACK_INBOX_CONFIG, else ~/.config/slack-inbox/config.json), else
// ~/.local/state/slack-inbox. Stubbed in tests.
var SlackStateDir = defaultSlackStateDir

func defaultSlackStateDir() string {
	home, _ := os.UserHomeDir()
	expand := func(p string) string {
		if p == "~" || strings.HasPrefix(p, "~/") {
			return home + p[1:]
		}
		return p
	}
	if d := os.Getenv("SLACK_INBOX_STATE_DIR"); d != "" {
		return expand(d)
	}
	cfg := os.Getenv("SLACK_INBOX_CONFIG")
	if cfg == "" {
		cfg = filepath.Join(home, ".config", "slack-inbox", "config.json")
	}
	var f struct {
		StateDir string `json:"state_dir"`
	}
	if data, err := os.ReadFile(expand(cfg)); err == nil && json.Unmarshal(data, &f) == nil && f.StateDir != "" {
		return expand(f.StateDir)
	}
	return filepath.Join(home, ".local", "state", "slack-inbox")
}

// SlackSubsOf is what the session with that id is subscribed to, nil when
// it has no file (it never subscribed, or isn't a Claude Code session) or
// the file can't be read. The plugin names the file after the session id
// its channel server started under.
func SlackSubsOf(sessionID string) *SlackSubs {
	id := slackFileID.ReplaceAllString(sessionID, "")
	if id == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(SlackStateDir(), "subscriptions", id+".json"))
	if err != nil {
		return nil
	}
	return parseSlackSubs(data)
}

func parseSlackSubs(data []byte) *SlackSubs {
	// Read as the plugin reads it: a field of the wrong type, or one bad
	// entry, is skipped on its own, never taking the whole file with it.
	var f struct {
		Inbox         any               `json:"inbox"`
		InboxOwn      any               `json:"inbox_own"`
		Conversations []json.RawMessage `json:"conversations"`
	}
	if json.Unmarshal(data, &f) != nil {
		var top map[string]json.RawMessage // conversations not an array: the rest still counts
		if json.Unmarshal(data, &top) != nil {
			return nil
		}
		json.Unmarshal(top["inbox"], &f.Inbox)
		json.Unmarshal(top["inbox_own"], &f.InboxOwn)
	}
	inbox := f.Inbox == true
	s := &SlackSubs{Inbox: inbox, InboxOwn: inbox && f.InboxOwn == true}
	for _, raw := range f.Conversations {
		var c struct {
			Conversation string `json:"conversation"`
			ThreadTS     string `json:"thread_ts"`
			IncludeOwn   any    `json:"include_own"`
		}
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		if !slackConversation.MatchString(c.Conversation) || (c.ThreadTS != "" && !slackTS.MatchString(c.ThreadTS)) {
			continue
		}
		sub := SlackSub{Conversation: c.Conversation, Thread: c.ThreadTS, Own: c.IncludeOwn == true}
		if sub.Thread != "" {
			s.Threads++
		} else {
			s.Conversations++
			if c.Conversation[0] == 'D' || c.Conversation[0] == 'G' {
				sub.WholeDM = true
				s.WholeDMs++
			}
		}
		s.Subs = append(s.Subs, sub)
	}
	return s
}

// slackShown is how many ids a line names before "+N more".
const slackShown = 8

// Lines says what it is subscribed to in a line or two, ids only: the
// inbox, whole conversations, threads, and a warning for whole DMs.
func (s *SlackSubs) Lines() []string {
	if s.Empty() {
		return nil
	}
	var parts []string
	if s.Inbox {
		if s.InboxOwn {
			parts = append(parts, "inbox (with own messages)")
		} else {
			parts = append(parts, "inbox")
		}
	}
	var convs, threads []string
	for _, c := range s.Subs {
		if c.Thread != "" {
			threads = append(threads, c.Conversation+":"+c.Thread)
		} else {
			convs = append(convs, c.Conversation)
		}
	}
	if len(convs) > 0 {
		parts = append(parts, fmt.Sprintf("%d conversation(s) %s", len(convs), slackIDs(convs)))
	}
	if len(threads) > 0 {
		parts = append(parts, fmt.Sprintf("%d thread(s) %s", len(threads), slackIDs(threads)))
	}
	out := []string{"slack: " + strings.Join(parts, ", ")}
	if s.WholeDMs > 0 {
		out = append(out, fmt.Sprintf("slack: ⚠ %d whole DM or group DM subscription(s): it gets every message there; subscribe to a thread instead, or unsubscribe", s.WholeDMs))
	}
	return out
}

func slackIDs(ids []string) string {
	if len(ids) <= slackShown {
		return "(" + strings.Join(ids, ", ") + ")"
	}
	return fmt.Sprintf("(%s, +%d more)", strings.Join(ids[:slackShown], ", "), len(ids)-slackShown)
}
