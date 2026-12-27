package transcript

import (
	"strings"
	"testing"
)

func TestPeerKeyKeepsTheFullMessage(t *testing.T) {
	prefix := strings.Repeat("界", 121)
	for _, pair := range [][2]string{{prefix + "yes", prefix + "no"}, {"line\nbreak", "line break"}, {"a  b", "a b"}} {
		if peerKey(pair[0]) == peerKey(pair[1]) {
			t.Errorf("confusable receipts for distinct messages ending in %q and %q", strings.TrimPrefix(pair[0], prefix), strings.TrimPrefix(pair[1], prefix))
		}
	}
}

func TestPeerProofOrderAndOwners(t *testing.T) {
	socket := make(PeerSockets)
	for i, id := range []string{"owner", "target", "other"} {
		socket.Add(i+1, id, "", false)
	}
	name := func(id string) string { return id }
	a := Conversation{SessionID: "owner"}
	b := Conversation{SessionID: "target"}
	event := func(c *Conversation, ts string, p PeerRef) PeerRef {
		p.Idx = len(c.Messages)
		p.Key = peerKey("ok")
		c.Messages = append(c.Messages, Message{Ts: ts, Text: "ok"})
		c.notePeer(p)
		return c.Peers[p.Idx]
	}
	s := event(&a, "2026-12-27T04:00:01.050Z", PeerRef{Sent: true, Addr: "uds:/2.sock"})
	r := event(&b, "2026-12-27T12:00:01.100+08:00", PeerRef{Addr: "uds:/1.sock"})
	after := event(&a, "2026-12-27T04:00:01.200Z", PeerRef{Sent: true, Addr: "uds:/2.sock"})
	x := make(PeerIndex)
	x.Add("owner", s)
	x.Add("owner", after)
	x.Add("target", r)
	if x.Other("owner", s, socket, name) != "target" || x.Other("owner", after, socket, name) != "" || x.Other("target", r, socket, name) != "owner" {
		t.Fatal("arrival belongs to the earlier send, even with a different time zone")
	}
	x.Add("other", s)
	if x.Other("owner", s, socket, name) != "target" || x.Other("other", s, socket, name) != "" {
		t.Fatal("an unrelated sender borrowed a receipt")
	}
	x = make(PeerIndex)
	s.Addr = "target"
	r.Addr = ""
	r.Name = "owner"
	x.Add("owner", s)
	x.Add("wrong", r)
	if x.Other("owner", s, socket, name) != "" {
		t.Fatal("named send matched the wrong destination")
	}
	x.Add("target", r)
	if x.Other("owner", s, socket, name) != "target" {
		t.Fatal("named send did not match its recipient")
	}
}

func TestPersonCannotConfirmAgentMessage(t *testing.T) {
	for _, envelope := range []string{
		"<cross-session-message from-name=\"" + CcsSender + "\">\nok\n</cross-session-message>",
		"<cross-session-message>\n" + CcsNote + "ok\n</cross-session-message>",
	} {
		c := Conversation{Messages: []Message{{Text: envelope}}}
		noteReceived(&c, envelope)
		if len(c.Peers) != 0 || len(c.Messages) != 1 {
			t.Fatalf("user message became a receipt: %+v", c.Peers)
		}
	}
}

func TestPeerSocketBelongsToTheProcessAtSend(t *testing.T) {
	readName := func(id string) string { return id }
	fresh := PeerRef{Sent: true, Addr: "uds:/tmp/one/42.sock", at: 1_798_400_000_000_000_000}
	stale := fresh
	stale.at = 1
	for _, tc := range []struct {
		name                 string
		uncertain, duplicate bool
	}{
		{"normal", false, false}, {"unverified", true, false}, {"ambiguous", false, true},
	} {
		s := make(PeerSockets)
		s.Add(42, "receiver", "Fri Jan  2 00:00:00 2026", tc.uncertain)
		if tc.duplicate {
			s.Add(42, "other", "", false)
		}
		want := "receiver"
		if tc.uncertain || tc.duplicate {
			want = ""
		}
		if got := s.LabelID(fresh, readName); got != want {
			t.Errorf("%s: live label %q, want %q", tc.name, got, want)
		}
		if got := s.LabelID(stale, readName); got != "" {
			t.Errorf("%s: stale label %q", tc.name, got)
		}
		for _, p := range []PeerRef{fresh, stale} {
			x := make(PeerIndex)
			p.Key = "ok"
			x.Add("sender", p)
			x.Add("receiver", PeerRef{Key: p.Key, Name: "sender"})
			if got := x.Other("sender", p, s, readName); (got != "") != (want != "" && p.at == fresh.at) {
				t.Errorf("%s: receipt %q", tc.name, got)
			}
		}
	}
}
