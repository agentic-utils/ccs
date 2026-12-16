package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

const inboxConv = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

// agyInboxTest sends one message from alice to the agy session bob.
func agyInboxTest(t *testing.T, text string) {
	t.Helper()
	msgTest(t, sessions.Caller{ID: "c-alice", Name: "alice", Kind: "claude"}, map[string]msgParty{"bob": {ID: inboxConv, Name: "bob", Kind: "agy"}})
	if _, err := call(t, "send_message", map[string]string{"to": "bob", "text": text}); err != nil {
		t.Fatal(err)
	}
}

// hookSays runs the hook on input and gives its output as one JSON line.
func hookSays(t *testing.T, input map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(input)
	var out bytes.Buffer
	agyInboxHook(bytes.NewReader(raw), &out)
	return strings.TrimSpace(out.String())
}

// Before a model call, agy is told once how many messages wait and from
// whom, never their text, and read_messages still returns them.
func TestAgyInboxHookTellsBeforeAModelCallOnce(t *testing.T) {
	agyInboxTest(t, "the secret plan is in notes.txt")
	pre := map[string]any{"conversationId": inboxConv, "hookEventName": "PreInvocation", "invocationNum": 2}
	got := hookSays(t, pre)
	var out struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil || len(out.InjectSteps) != 1 {
		t.Fatalf("PreInvocation should inject one system message, got %s (%v)", got, err)
	}
	note := out.InjectSteps[0].SystemMessage.SystemMessage
	if !strings.Contains(note, "1 message waits") || !strings.Contains(note, "from alice") || !strings.Contains(note, "read_messages") {
		t.Errorf("the note should say what waits, from whom, and to call read_messages: %q", note)
	}
	if strings.Contains(note, "secret plan") {
		t.Errorf("the note must never carry the message's text: %q", note)
	}
	if again := hookSays(t, pre); again != "{}" {
		t.Errorf("a message is told of once, got %s", again)
	}
	setMe(sessions.Caller{ID: inboxConv, Name: "bob", Kind: "agy"})
	if read, _ := call(t, "read_messages", map[string]any{}); !strings.Contains(read, "secret plan") {
		t.Errorf("being told of a message doesn't read it: %q", read)
	}
}

// At a turn's end agy is kept going to read its inbox, but only when the
// turn ended normally and no Stop hook kept it going already.
func TestAgyInboxHookKeepsANormalTurnGoingOnce(t *testing.T) {
	agyInboxTest(t, "ping")
	stop := func(reason string, active bool) string {
		return hookSays(t, map[string]any{"conversationId": inboxConv, "hookEventName": "Stop", "terminationReason": reason, "continuationActive": active})
	}
	if got := stop("NO_TOOL_CALL", true); got != "{}" {
		t.Errorf("a turn a Stop hook already kept going must end: %s", got)
	}
	if got := stop("USER_CANCELED", false); got != "{}" {
		t.Errorf("a cancelled turn must end: %s", got)
	}
	got := stop("NO_TOOL_CALL", false)
	var out struct{ Decision, Reason string }
	if json.Unmarshal([]byte(got), &out) != nil || out.Decision != "continue" || !strings.Contains(out.Reason, "read_messages") {
		t.Fatalf("a normal turn's end with a message waiting should continue to read it, got %s", got)
	}
	if again := stop("NO_TOOL_CALL", false); again != "{}" {
		t.Errorf("once told, the next turn's end isn't held again: %s", again)
	}
}

// Only unread, unpushed messages to that very conversation are told of, and
// anything unexpected prints {}.
func TestAgyInboxHookTellsOnlyItsOwnUnreadMessages(t *testing.T) {
	agyInboxTest(t, "first")
	setMe(sessions.Caller{ID: inboxConv, Name: "bob", Kind: "agy"})
	call(t, "read_messages", map[string]any{}) // read already
	other := "ffffffff-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	withMessages(func(s *msgStore) bool {
		s.Messages = append(s.Messages,
			storedMsg{ID: "m-pushed", From: msgParty{ID: "c-x", Name: "x", Kind: "claude"}, To: msgParty{ID: inboxConv, Kind: "agy"}, At: time.Now(), Text: "p", Pushed: "socket"},
			storedMsg{ID: "m-other", From: msgParty{ID: "c-x", Name: "x", Kind: "claude"}, To: msgParty{ID: other, Kind: "agy"}, At: time.Now(), Text: "o"},
			storedMsg{ID: "m-codex", From: msgParty{ID: "c-x", Name: "x", Kind: "claude"}, To: msgParty{ID: inboxConv, Kind: "codex"}, At: time.Now(), Text: "c"},
		)
		return true
	})
	for name, in := range map[string]map[string]any{
		"read, pushed or another's": {"conversationId": inboxConv, "hookEventName": "PreInvocation"},
		"not a conversation id":     {"conversationId": "../x", "hookEventName": "PreInvocation"},
		"another event":             {"conversationId": other, "hookEventName": "PostToolUse"},
	} {
		if got := hookSays(t, in); got != "{}" {
			t.Errorf("%s: got %s", name, got)
		}
	}
	var out bytes.Buffer
	agyInboxHook(strings.NewReader("not json"), &out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Errorf("bad input should print {}, got %q", out.String())
	}
	if got := hookSays(t, map[string]any{"conversationId": other, "hookEventName": "PreInvocation"}); !strings.Contains(got, "from x") {
		t.Errorf("the other conversation's own message is told of to it: %s", got)
	}
}

// send_message's reply says when an agy recipient will see the message, so
// the sender can tell the user.
func TestSendMessageToAgySaysWhenItIsSeen(t *testing.T) {
	old := agyInboxOn
	t.Cleanup(func() { agyInboxOn = old })
	for _, on := range []bool{true, false} {
		agyInboxOn = func() bool { return on }
		msgTest(t, sessions.Caller{ID: "c-alice", Name: "alice", Kind: "claude"}, map[string]msgParty{"bob": {ID: inboxConv, Name: "bob", Kind: "agy"}})
		out, err := call(t, "send_message", map[string]string{"to": "bob", "text": "hi"})
		if err != nil {
			t.Fatal(err)
		}
		if on && (!strings.Contains(out, "before its next model call") || !strings.Contains(out, "idle agy session")) {
			t.Errorf("with the hook: %q", out)
		}
		if !on && (!strings.Contains(out, "until bob next calls read_messages") || !strings.Contains(out, "ccs hook install --agy")) {
			t.Errorf("without the hook: %q", out)
		}
		if !strings.Contains(out, "tell the user") {
			t.Errorf("the reply should say to tell the user if it's urgent: %q", out)
		}
	}
}
