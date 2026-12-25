package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"sync"
)

// Owner is a claude.ai account and organisation. A Claude Code transcript's
// session-owner lines name the one its conversation belongs to: Claude Code
// writes them all through a session and never changes them, so on a resume
// on another account they still name the first. The account a session runs
// on is its process's login (sessions.ClaudeOwner).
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

// noteOwner records a session-owner line.
func noteOwner(conv *Conversation, account, org string) {
	if IsUUID(account) && IsUUID(org) {
		conv.Owner = Owner{Account: account, Org: org}
	}
}

// planRE is a Codex plan_type's shape (self_serve_business, pro, plus…).
var planRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func notePlan(conv *Conversation, plan string) {
	if planRE.MatchString(plan) {
		conv.Plan = plan
	}
}

var ownerMarker = []byte(`"type":"session-owner"`)

// ownerScan is how far back from its end LatestOwner starts reading a
// transcript it hasn't read before, or one that grew by more since: Claude
// Code writes session-owner lines all through a session, so the latest is
// near the end.
const ownerScan = 1 << 20

// ownerScanState is what LatestOwner has read of one transcript.
type ownerScanState struct {
	off   int64 // the end of the last complete line read
	owner Owner // the latest session-owner read
}

var ownerScans = struct {
	sync.Mutex
	m map[string]*ownerScanState
}{m: map[string]*ownerScanState{}}

// LatestOwner is the latest session-owner in the transcript at path. Each
// call reads only what was appended since the last (at most ownerScan
// bytes). Zero when there is none in what was read.
func LatestOwner(path string) Owner {
	info, err := os.Stat(path)
	if err != nil {
		return Owner{}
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
	}
	if size == start {
		return s.owner
	}
	f, err := os.Open(path)
	if err != nil {
		return s.owner
	}
	defer f.Close()
	data, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
	if err != nil {
		return s.owner
	}
	if !aligned && start > 0 { // landed mid-line: start at the next one
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return s.owner
		}
		data, start = data[i+1:], start+int64(i)+1
	}
	end := bytes.LastIndexByte(data, '\n') + 1 // complete lines only
	s.off = start + int64(end)
	for line := range bytes.SplitSeq(data[:end], []byte{'\n'}) {
		if !bytes.Contains(line, ownerMarker) {
			continue
		}
		var raw struct {
			Type             string `json:"type"`
			AccountUUID      string `json:"accountUuid"`
			OrganizationUUID string `json:"organizationUuid"`
		}
		if json.Unmarshal(line, &raw) == nil && raw.Type == "session-owner" && IsUUID(raw.AccountUUID) && IsUUID(raw.OrganizationUUID) {
			s.owner = Owner{Account: raw.AccountUUID, Org: raw.OrganizationUUID}
		}
	}
	return s.owner
}
