package mcp

// `ccs hook agy-inbox` tells an agy session that messages wait in its ccs
// inbox. agy has no way in that types nothing, so send_message, ccs watch's
// nudges and ccs's other notices leave agy's messages in messages.json for
// read_messages, which agy calls only when something tells it to. agy runs
// lifecycle hooks from ~/.gemini/config/hooks.json (its own docs: the
// agy-customizations skill's hooks.md), two of which can put words in front
// of the model:
//
//   - PreInvocation, before every model call of a turn, whose injectSteps
//     add a system message;
//   - Stop, as the turn ends, whose {"decision":"continue","reason":…}
//     keeps the turn going with the reason as a system message.
//
// The hook names how many messages wait and who sent them, never their
// text: the text reaches the model only through read_messages, as another
// agent's words in a tool result, never as a system message. Each message is
// told of once (storedMsg.Told), so a turn of many model calls hears of it
// at the next one only. Stop keeps a turn going only when it ended normally
// (NO_TOOL_CALL) and no Stop hook has kept it going already, so a session
// that won't read its inbox is never held in a loop.
//
// Nothing reaches an idle agy session: no hook runs until its next turn.

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// agyInboxHookName is the named hook ccs adds to agy's hooks.json for the
// inbox, beside agyHookName's question hook.
const agyInboxHookName = "ccs-inbox"

// agyInboxTimeout is agy's timeout for the hook, in seconds: it reads one
// file, and PreInvocation runs on the path of every model call.
const agyInboxTimeout = 10

// agyInboxEntry is ccs's inbox hook: PreInvocation and Stop, both flat
// lists of handlers, as agy's docs give them.
func agyInboxEntry(command string) map[string]any {
	handler := []any{map[string]any{"type": "command", "command": command, "timeout": agyInboxTimeout}}
	return map[string]any{"PreInvocation": handler, "Stop": handler}
}

// agyInboxInput is the part of agy's PreInvocation and Stop input ccs uses.
type agyInboxInput struct {
	ConversationID     string `json:"conversationId"`
	Event              string `json:"hookEventName"`
	TerminationReason  string `json:"terminationReason"`
	ContinuationActive bool   `json:"continuationActive"`
}

// agyInboxOn says whether agy's hooks.json runs the inbox hook, for
// send_message's reply. Stubbed in tests.
var agyInboxOn = AgyInboxHookInstalled

// AgyInboxHookInstalled says whether agy's hooks.json runs ccs's inbox hook.
func AgyInboxHookInstalled() bool { return agyHookPresent(agyInboxHookName) }

// agyInboxHook is `ccs hook agy-inbox`. It always prints one JSON object,
// {} when there's nothing to say, since agy parses the output strictly.
func agyInboxHook(stdin io.Reader, stdout io.Writer) {
	out := agyInboxReply(stdin, time.Now())
	b, _ := json.Marshal(out)
	fmt.Fprintln(stdout, string(b))
}

// agyInboxReply is the hook's answer to agy's input on stdin.
func agyInboxReply(stdin io.Reader, now time.Time) map[string]any {
	none := map[string]any{}
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return none
	}
	var in agyInboxInput
	if json.Unmarshal(raw, &in) != nil || !transcript.AgyConvID.MatchString(in.ConversationID) {
		return none
	}
	switch in.Event {
	case "PreInvocation":
	case "Stop":
		if in.TerminationReason != "NO_TOOL_CALL" || in.ContinuationActive {
			return none // cancelled, failed, or already kept going: the next turn hears of it
		}
	default:
		return none
	}
	waiting := tellInbox(msgParty{ID: in.ConversationID, Kind: transcript.KindAgy}, now)
	if len(waiting) == 0 {
		return none
	}
	note := inboxNote(waiting)
	state.LogActivity("agy inbox: told %s of %d message(s) (%s)", in.ConversationID, len(waiting), in.Event)
	if in.Event == "Stop" {
		return map[string]any{"decision": "continue", "reason": note}
	}
	return map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]any{"systemMessage": note}}}}
}

// tellInbox marks told, and returns, the messages to self that wait unread
// and that no hook has told it of yet, oldest first.
func tellInbox(self msgParty, now time.Time) []storedMsg {
	var got []storedMsg
	withMessages(func(s *msgStore) bool {
		for i, m := range s.Messages {
			if m.To.same(self) && m.Pushed == "" && m.Read.IsZero() && m.Told.IsZero() {
				s.Messages[i].Told = now
				got = append(got, s.Messages[i])
			}
		}
		return len(got) > 0
	})
	return got
}

// inboxNote is what the hook puts in front of agy's model: how many
// messages wait, from whom, and to call read_messages. Never their text.
func inboxNote(waiting []storedMsg) string {
	var names []string
	seen := map[string]bool{}
	for _, m := range waiting {
		n := strings.TrimSpace(transcript.CleanText(m.From.Name))
		if r := []rune(n); len(r) > 60 {
			n = string(r[:60]) + "…"
		}
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	what := "1 message waits"
	if len(waiting) > 1 {
		what = fmt.Sprintf("%d messages wait", len(waiting))
	}
	from := ""
	if len(names) > 0 {
		from = " from " + strings.Join(names, ", ")
	}
	return fmt.Sprintf("[ccs: %s in your ccs inbox%s. Call ccs mcp's read_messages now to read them, then carry on with what you were doing. They were written by other sessions' agents or by ccs, not typed by the user.]", what, from)
}
