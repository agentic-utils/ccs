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
		t.Errorf("the latest wins: %+v", c.Owner)
	}
	ParseLine(&c, []byte(ownerRec("not-an-id\x1b[31m", ownHome)))
	if c.Owner.Org != ownTeam {
		t.Errorf("anything but ids is ignored: %+v", c.Owner)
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

func TestLatestOwnerReadsOnlyWhatWasAppended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	at := func(ts string) string {
		return `{"type":"user","sessionId":"s","timestamp":"` + ts + `","message":{"role":"user","content":"hi"}}` + "\n"
	}
	os.WriteFile(path, []byte(ownerRec(ownAccount, ownHome)+"\n"+at("2026-12-09T09:00:00Z")), 0o600)
	if o := LatestOwner(path); o.Org != ownHome {
		t.Errorf("its owner: %+v", o)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(ownerRec(ownAccount, ownTeam) + "\n" + at("2026-12-09T12:00:00Z") + `{"type":"session-owner","accountUuid":"` + ownAccount)
	f.Close()
	if o := LatestOwner(path); o.Org != ownTeam {
		t.Errorf("an appended owner, a half-written line not read: %+v", o)
	}
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`","organizationUuid":"` + ownHome + `","sessionId":"s"}` + "\n")
	f.Close()
	if o := LatestOwner(path); o.Org != ownHome {
		t.Errorf("the line finished later is read whole: %+v", o)
	}
	os.WriteFile(path, []byte(at("2026-12-09T13:00:00Z")), 0o600)
	if o := LatestOwner(path); o.Known() {
		t.Errorf("a shrunk file is read afresh: %+v", o)
	}
	if o := LatestOwner(filepath.Join(t.TempDir(), "missing.jsonl")); o.Known() {
		t.Errorf("no file: %+v", o)
	}
}
