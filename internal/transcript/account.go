package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"sync"
	"time"
)

// Owner is the claude.ai account and organisation a Claude Code session runs
// on, as its own session-owner lines say: Claude Code writes one, with both
// ids, as the session starts and again as it goes on. Its latest wins, but a
// resume on another account doesn't always append one, so ccs prefers the
// account of the process it saw the session run in (sessions.ClaudeOwner),
// unless a session-owner line was written since that process started.
type Owner struct {
	Account string `json:"account_uuid"`
	Org     string `json:"organization_uuid"`
}

// Known: both ids are set.
func (o Owner) Known() bool { return o.Account != "" && o.Org != "" }

// uuidRE is the only shape an owner id takes. Anything else is ignored, so
// what reaches a launcher or a match is never free text.
var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsUUID: s is a UUID, the shape of an owner id.
func IsUUID(s string) bool { return uuidRE.MatchString(s) }

// noteOwner records a session-owner line; after is the timestamp of the
// latest timestamped line before it (Conversation.OwnerAfter).
func noteOwner(conv *Conversation, account, org, after string) {
	if IsUUID(account) && IsUUID(org) {
		conv.Owner = Owner{Account: account, Org: org}
		conv.OwnerAfter = after
	}
}

// planRE is a Codex plan_type's shape (self_serve_business, pro, plus…).
var planRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func notePlan(conv *Conversation, plan string) {
	if planRE.MatchString(plan) {
		conv.Plan = plan
	}
}

// ownerTail is how far back from its end OwnerOf reads a transcript: the
// lines repeat through a session, so the latest is near the end.
const ownerTail = 16 << 20

var ownerMarker = []byte(`"type":"session-owner"`)

// OwnerOf is the latest session-owner a transcript records, from its last
// ownerTail bytes, without parsing the rest: for a resume, which has only the
// session's id. Zero when there is none (an older Claude Code, or a file
// too long since its last one).
func OwnerOf(path string) Owner {
	f, err := os.Open(path)
	if err != nil {
		return Owner{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Owner{}
	}
	start := max(info.Size()-ownerTail, 0)
	data, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return Owner{}
	}
	for len(data) > 0 {
		i := bytes.LastIndex(data, ownerMarker)
		if i < 0 {
			return Owner{}
		}
		lineStart := bytes.LastIndexByte(data[:i], '\n') + 1
		end := bytes.IndexByte(data[i:], '\n')
		line := data[lineStart:]
		if end >= 0 {
			line = data[lineStart : i+end]
		}
		var raw RawMessage
		if json.Unmarshal(line, &raw) == nil && raw.Type == "session-owner" && IsUUID(raw.AccountUUID) && IsUUID(raw.OrganizationUUID) {
			return Owner{Account: raw.AccountUUID, Org: raw.OrganizationUUID}
		}
		data = data[:lineStart]
		if lineStart == 0 {
			break
		}
	}
	return Owner{}
}

// ownerScan is how far back from its end LatestOwner starts reading a
// transcript it hasn't read before, or one that grew by more since: Claude
// Code writes session-owner lines all through a session, so the latest is
// near the end.
const ownerScan = 1 << 20

// ownerScanState is what LatestOwner has read of one transcript.
type ownerScanState struct {
	off    int64     // the end of the last complete line read
	owner  Owner     // the latest session-owner read
	after  time.Time // the latest timestamp before owner's line
	lastTs time.Time // the latest timestamp read
}

var ownerScans = struct {
	sync.Mutex
	m map[string]*ownerScanState
}{m: map[string]*ownerScanState{}}

// LatestOwner is the latest session-owner in the transcript at path, and
// the time of the latest timestamped line before it: a lower bound on when
// it was written, zero when nothing read precedes it. Each call reads only
// what was appended since the last (at most ownerScan bytes), since the
// scan asks for each live session every tick. Zero when there is none in
// what was read.
func LatestOwner(path string) (Owner, time.Time) {
	info, err := os.Stat(path)
	if err != nil {
		return Owner{}, time.Time{}
	}
	ownerScans.Lock()
	defer ownerScans.Unlock()
	s := ownerScans.m[path]
	size := info.Size()
	if s == nil || size < s.off { // new, or shrunk (a prune): read afresh
		s = &ownerScanState{}
		ownerScans.m[path] = s
	}
	start, aligned := s.off, true
	if size-start > ownerScan {
		start, aligned = size-ownerScan, false
		s.lastTs = time.Time{} // what was skipped may be later than it
	}
	if size == start {
		return s.owner, s.after
	}
	f, err := os.Open(path)
	if err != nil {
		return s.owner, s.after
	}
	defer f.Close()
	data, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
	if err != nil {
		return s.owner, s.after
	}
	if !aligned && start > 0 { // landed mid-line: start at the next one
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return s.owner, s.after
		}
		data, start = data[i+1:], start+int64(i)+1
	}
	end := bytes.LastIndexByte(data, '\n') + 1 // complete lines only
	s.off = start + int64(end)
	for line := range bytes.SplitSeq(data[:end], []byte{'\n'}) {
		isOwner := bytes.Contains(line, ownerMarker)
		if !isOwner && !bytes.Contains(line, []byte(`"timestamp"`)) {
			continue
		}
		var raw struct {
			Type             string `json:"type"`
			Timestamp        string `json:"timestamp"`
			AccountUUID      string `json:"accountUuid"`
			OrganizationUUID string `json:"organizationUuid"`
		}
		if json.Unmarshal(line, &raw) != nil {
			continue
		}
		if raw.Type == "session-owner" {
			if IsUUID(raw.AccountUUID) && IsUUID(raw.OrganizationUUID) {
				s.owner, s.after = Owner{Account: raw.AccountUUID, Org: raw.OrganizationUUID}, s.lastTs
			}
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, raw.Timestamp); err == nil {
			s.lastTs = t
		}
	}
	return s.owner, s.after
}
