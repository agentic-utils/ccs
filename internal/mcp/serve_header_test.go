package mcp

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A session page's header gives the TUI preview header's facts: model,
// context of its window, PR counts and the open ones' status from the
// watcher's saved state (never GitHub), the latest artifact as a link, and
// what runs in the background. Every value is escaped.
func TestServeSessionHeaderFacts(t *testing.T) {
	t.Cleanup(func() { os.Remove(github.PRWatchStatePath()) })
	oldGH := github.RunGH
	github.RunGH = func(args ...string) ([]byte, error) {
		t.Errorf("a page request asked GitHub: %v", args)
		return nil, errors.New("no network in tests")
	}
	t.Cleanup(func() { github.RunGH = oldGH })
	ready, fix, merged := "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2", "https://github.com/o/r/pull/3"
	draft := "https://github.com/o/r/pull/4"
	if err := github.SavePRWatchState(github.PRWatchState{Author: "me", PRs: map[string]*github.WatchedPR{
		draft:  {Repo: "o/r", Number: 4, Title: "d", State: "open", Draft: true},
		ready:  {Repo: "o/r", Number: 1, Title: "a", State: "open", Checks: "success", Review: "approved"},
		fix:    {Repo: "o/r", Number: 2, Title: "b", State: "open", Checks: "failing", Failing: []string{"<b>lint</b>"}},
		merged: {Repo: "o/r", Number: 3, Title: "c", State: "merged"},
	}}); err != nil {
		t.Fatal(err)
	}
	conv := chatConv()
	conv.ActiveModel, conv.ContextTokens, conv.Window = "claude-opus-5-5", 50_000, 200_000
	conv.PRs = []string{ready, fix, merged, draft}
	conv.Artifacts = []transcript.Artifact{{URL: "https://claude.ai/artifact/abc-1", Title: "Plan <i>x</i>", Ts: "2026-11-18T10:03:00Z", Published: true}}
	conv.Tasks = []transcript.BgTask{{ID: "t1", Kind: "Bash", Desc: "go test <./...>", Started: time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339)}}
	s, _ := testServer(t, false, []transcript.Conversation{conv})
	liveAs(t, "busy")
	page := request(s, "GET", "/session?id=s-1", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	for _, want := range []string{
		"opus",                           // the model, short
		`class="chip ok">25% of 200k`,    // context of its window, graded
		"PRs ✓1 ✗1 ◇1 &#43;1",            // counts by group (html/template escapes +)
		`class="chip ready">r#1 · ready`, // an open PR's status, from the saved state
		"checks failing: &lt;b&gt;lint&lt;/b&gt;",
		"1 merged or closed",
		`href="https://claude.ai/artifact/abc-1"`, // the latest artifact, linked
		"Plan &lt;i&gt;x&lt;/i&gt;",
		"⧗1 running", "go test &lt;./...&gt;", // a running task
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the session page lacks %q", want)
		}
	}
	if strings.Contains(page, "<b>lint") || strings.Contains(page, "<i>x") {
		t.Error("header values are escaped")
	}
}

// Without the watcher's state the PRs are named with no status, and an
// artifact address that isn't a claude.ai artifact is never linked.
func TestServeSessionHeaderWithoutWatchState(t *testing.T) {
	conv := chatConv()
	conv.PRs = []string{"https://github.com/o/r/pull/9"}
	conv.Artifacts = []transcript.Artifact{{URL: "javascript:alert(1)", Title: "bad", Published: true}}
	s, _ := testServer(t, false, []transcript.Conversation{conv})
	liveAs(t, "idle")
	page := request(s, "GET", "/session?id=s-1", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	if !strings.Contains(page, "PRs: r#9 (no ccs watch state") {
		t.Errorf("PRs named without status:\n%s", page)
	}
	if strings.Contains(page, "javascript:") || strings.Contains(page, "Artifact:") {
		t.Error("only a claude.ai artifact address is linked")
	}
}

// Messages queued mid-turn show after the latest message, marked queued,
// only while the session runs a turn.
func TestServeSessionShowsQueued(t *testing.T) {
	conv := chatConv()
	conv.Queue = []transcript.QueuedMessage{{Text: "also check <the> docs", Ts: "2026-11-18T10:06:00Z"}}
	s, _ := testServer(t, false, []transcript.Conversation{conv})
	tok := signJWT(t, testKey, "RS256", goodClaims())
	liveAs(t, "busy")
	page := request(s, "GET", "/session?id=s-1", tok, nil, nil).Body.String()
	if !strings.Contains(page, "also check &lt;the&gt; docs") || !strings.Contains(page, "⎿ Queued") {
		t.Errorf("a busy session's queue is shown:\n%s", page)
	}
	liveAs(t, "idle")
	if page := request(s, "GET", "/session?id=s-1", tok, nil, nil).Body.String(); strings.Contains(page, "⎿ Queued") {
		t.Error("an idle session takes a message in at once: no queue")
	}
}

// A sent message says "✓ arrived" once the recipient's transcript holds
// it, naming the recipient; one not found there doesn't.
func TestServeSentMessageArrived(t *testing.T) {
	conv := chatConv()
	conv.Messages = append(conv.Messages,
		transcript.Message{Role: "sent", Text: "please review", To: "uds:/tmp/x/99.sock", Ts: "2026-11-18T10:06:00Z"},
		transcript.Message{Role: "sent", Text: "and this", To: "uds:/tmp/x/98.sock", Ts: "2026-11-18T10:07:00Z"})
	conv.Peers = []transcript.PeerRef{
		{Idx: len(conv.Messages) - 2, Key: "please review", Sent: true, Addr: "uds:/tmp/x/99.sock"},
		{Idx: len(conv.Messages) - 1, Key: "and this", Sent: true, Addr: "uds:/tmp/x/98.sock"},
	}
	other := transcript.Conversation{SessionID: "s-2", Title: "reviewer <x>", Messages: []transcript.Message{{Role: "user", Text: "please review"}},
		Peers: []transcript.PeerRef{{Idx: 0, Key: "please review", Addr: "uds:/tmp/x/42.sock"}}}
	s, _ := testServer(t, false, []transcript.Conversation{conv, other})
	liveAs(t, "idle")
	page := request(s, "GET", "/session?id=s-1", signJWT(t, testKey, "RS256", goodClaims()), nil, nil).Body.String()
	if !strings.Contains(page, `To reviewer &lt;x&gt; · <span class="arrived">✓ arrived</span>`) {
		t.Errorf("the arrived message names its recipient:\n%s", page)
	}
	if n := strings.Count(page, "✓ arrived"); n != 1 {
		t.Errorf("%d arrived marks, want 1", n)
	}
}

func TestServeReceiptBelongsToJustOneRecipient(t *testing.T) {
	a := transcript.Conversation{SessionID: "a", Title: "sender", Peers: []transcript.PeerRef{
		{Idx: 0, Sent: true, Key: "done", Addr: "uds:/x/11.sock"},
		{Idx: 1, Sent: true, Key: "done", Addr: "uds:/x/12.sock"},
	}}
	b := transcript.Conversation{SessionID: "b", Title: "one", Peers: []transcript.PeerRef{{Key: "done", Addr: "uds:/x/10.sock"}}}
	c := transcript.Conversation{SessionID: "c", Title: "two"}
	live := map[string]sessions.LiveSession{"a": {PID: 10}, "b": {PID: 11}, "c": {PID: 12}}
	for _, convs := range [][]transcript.Conversation{{a, b, c}, {c, b, a}} {
		got := sentLabels(a, convs, live, nil)
		if got[0] != (peerLabel{To: "one", Arrived: true}) || got[1] != (peerLabel{To: "two"}) {
			t.Errorf("one reply to two addresses: %+v", got)
		}
	}
}

func TestServeReceiptsNeverUseTopicsAsAddresses(t *testing.T) {
	a := transcript.Conversation{SessionID: "a", Title: "sender", Peers: []transcript.PeerRef{{Key: "ok", Sent: true, Addr: "reviewer"}}}
	b := transcript.Conversation{SessionID: "b", Messages: []transcript.Message{{Text: "reviewer", Role: "user"}}, Peers: []transcript.PeerRef{{Name: "sender", Key: "ok"}}}
	if got := sentLabels(a, []transcript.Conversation{a, b}, nil, map[string]string{"b": "reviewer"}); got[0].Arrived {
		t.Error("a matching conversation topic is not an agent name")
	}
}
