package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	ownAccount = "aaaaaaaa-0000-4000-8000-000000000001"
	ownHome    = "11111111-0000-4000-8000-000000000001"
	ownTeam    = "22222222-0000-4000-8000-000000000002"
)

func ownerRec(account, org string) string {
	return `{"type":"session-owner","accountUuid":"` + account + `","organizationUuid":"` + org + `","sessionId":"s"}`
}

func TestSessionOwnerIsTheLatestOneRecorded(t *testing.T) {
	var c Conversation
	ParseLine(&c, []byte(ownerRec(ownAccount, ownHome)))
	ParseLine(&c, []byte(`{"type":"user","sessionId":"s","message":{"role":"user","content":"hi"}}`))
	ParseLine(&c, []byte(ownerRec(ownAccount, ownTeam)))
	if c.Owner != (Owner{Account: ownAccount, Org: ownTeam}) || !c.Owner.Known() {
		t.Errorf("a resume on another organisation appends its own: the latest wins: %+v", c.Owner)
	}
	ParseLine(&c, []byte(ownerRec("not-an-id\x1b[31m", ownHome)))
	if c.Owner.Org != ownTeam {
		t.Errorf("anything but ids is ignored: %+v", c.Owner)
	}
}

func TestOwnerOfReadsTheTranscriptsTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := ownerRec(ownAccount, ownHome) + "\n" +
		`{"type":"user","sessionId":"s","message":{"role":"user","content":"mentions \"type\":\"session-owner\" in passing"}}` + "\n" +
		ownerRec(ownAccount, ownTeam) + "\n" +
		`{"type":"assistant","sessionId":"s","message":{"role":"assistant","content":"says \"type\":\"session-owner\" too"}}` + "\n"
	os.WriteFile(path, []byte(body), 0o600)
	if o := OwnerOf(path); o != (Owner{Account: ownAccount, Org: ownTeam}) {
		t.Errorf("the latest session-owner line, not a message quoting one: %+v", o)
	}
	os.WriteFile(path, []byte(`{"type":"user","sessionId":"s","message":{"role":"user","content":"hi"}}`+"\n"), 0o600)
	if o := OwnerOf(path); o.Known() {
		t.Errorf("none recorded: %+v", o)
	}
	if o := OwnerOf(filepath.Join(t.TempDir(), "missing.jsonl")); o.Known() {
		t.Errorf("no file: %+v", o)
	}
}

func TestCodexPlanFromItsRateLimits(t *testing.T) {
	ownCodexHome(t) // never TestMain's shared CodexHome, which other tests scan
	path := writeCodexRollout(t, csOther, "", "", false)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"timestamp":"2026-11-03T10:00:04.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"plan_type":"plus"}}}` + "\n")
	f.WriteString(`{"timestamp":"2026-11-03T10:00:05.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"plan_type":"Not A Plan!"}}}` + "\n")
	f.Close()
	c, err := ParseCodexFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatal(err)
	}
	if c.Plan != "plus" || strings.Contains(c.Plan, " ") {
		t.Errorf("the plan its rate limits name, only in a plan's shape: %q", c.Plan)
	}
}
