package transcript

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
)

// Owner is the claude.ai account and organisation a Claude Code session runs
// on, as its own session-owner lines say: Claude Code writes one, with both
// ids, as the session starts and again as it goes on. Its latest wins, but a
// resume on another account doesn't always append one, so ccs prefers the
// account of the process it saw the session run in (sessions.ClaudeOwner).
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
