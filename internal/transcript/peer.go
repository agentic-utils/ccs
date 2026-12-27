package transcript

import (
	"hash/maphash"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// An append can share its prefix with the old preview. Keep a fingerprint of
// the prefix on each ref so replacing a transcript with one of the same
// length, even with the same last message, invalidates the preview's index.
var peerSeed = maphash.MakeSeed()

func (c *Conversation) notePeer(p PeerRef) {
	if n := len(c.Peers); n > 0 {
		p.previous = maphash.Comparable(peerSeed, c.Peers[n-1])
	}
	if t, err := time.Parse(time.RFC3339Nano, c.Messages[p.Idx].Ts); err == nil {
		p.at = t.UnixNano()
	}
	c.Peers = append(c.Peers, p)
}

type peerSide struct {
	key  string
	sent bool
}
type peerCopy struct {
	owner string
	ref   PeerRef
}

// PeerIndex keeps individual occurrences. Repeated messages must not
// overwrite each other or borrow one another's acknowledgement.
type PeerIndex map[peerSide][]peerCopy

func (x PeerIndex) Add(id string, p PeerRef) {
	if id == "" || p.Key == "" || (!p.Sent && p.Name == CcsSender) {
		return
	}
	k := peerSide{p.Key, p.Sent}
	x[k] = append(x[k], peerCopy{id, p})
}

// Other returns the session holding the other copy when each copy uniquely
// identifies its counterpart. An address on a send is the destination, but
// an address on a receipt is the source. Compare each against the opposite
// owner, never against the other address. An unresolved old socket can still
// pair two unique offline copies.
func (x PeerIndex) Other(id string, p PeerRef, socket PeerSockets, name func(string) string) string {
	if id == "" || p.Key == "" || (!p.Sent && p.Name == CcsSender) {
		return ""
	}
	one := func(a peerCopy) peerCopy {
		var hit peerCopy
		for _, b := range x[peerSide{a.ref.Key, !a.ref.Sent}] {
			if a.owner == b.owner {
				continue
			}
			sent, got := a, b
			if !sent.ref.Sent {
				sent, got = got, sent
			}
			if got.ref.at != 0 && sent.ref.at != 0 && got.ref.at < sent.ref.at {
				continue
			}
			if !pointsTo(sent.ref, got.owner, socket, name) || !pointsTo(got.ref, sent.owner, socket, name) {
				continue
			}
			if hit.owner != "" {
				return peerCopy{}
			}
			hit = b
		}
		return hit
	}
	original := peerCopy{id, p}
	if other := one(original); other.owner != "" && one(other) == original {
		return other.owner
	}
	return ""
}

func pointsTo(p PeerRef, id string, socket PeerSockets, name func(string) string) bool {
	if strings.HasPrefix(p.Addr, "uds:") {
		if live, known := socket.resolve(p); known && live != id {
			return false
		}
	} else if p.Sent && p.Addr != "" {
		return p.Addr == id || p.Addr == name(id)
	}
	if !p.Sent && p.Name != "" {
		n := name(id)
		return n == "" || p.Name == n
	}
	return true
}

// PeerSockets distinguishes an old, now offline address from a known
// conflict. A live PID may have been reused since a message was sent.
type PeerSockets map[string]peerListener

type peerListener struct {
	id    string
	since int64
}

func (s PeerSockets) Add(pid int, id, start string, uncertain bool) {
	if pid <= 0 {
		return
	}
	key := strconv.Itoa(pid) + ".sock"
	listener := peerListener{id: id}
	if t, err := time.Parse(time.ANSIC, strings.Join(strings.Fields(start), " ")); err == nil {
		listener.since = t.UnixNano()
	}
	if old, ok := s[key]; uncertain || ok && old.id != id {
		listener.id = ""
	}
	s[key] = listener
}

func (s PeerSockets) resolve(p PeerRef) (string, bool) {
	path, ok := strings.CutPrefix(p.Addr, "uds:")
	if !ok {
		return "", false
	}
	l, seen := s[filepath.Base(path)]
	if p.at != 0 && p.at < l.since {
		return "", true
	}
	return l.id, seen
}

// LabelID is the fallback when the other copy isn't known. A recorded
// sender name also takes precedence over a conflicting current socket.
func (s PeerSockets) LabelID(p PeerRef, name func(string) string) string {
	if id, _ := s.resolve(p); id != "" && pointsTo(p, id, s, name) {
		return id
	}
	return ""
}
