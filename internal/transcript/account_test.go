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

func TestOwnerAfterIsTheLatestTimestampBeforeTheOwnerLine(t *testing.T) {
	var c Conversation
	ParseLine(&c, []byte(ownerRec(ownAccount, ownHome)))
	if c.OwnerAfter != "" {
		t.Errorf("nothing timestamped before it: %q", c.OwnerAfter)
	}
	ParseLine(&c, []byte(`{"type":"user","sessionId":"s","timestamp":"2026-12-09T11:00:00.000Z","message":{"role":"user","content":"hi"}}`))
	ParseLine(&c, []byte(ownerRec(ownAccount, ownTeam)))
	ParseLine(&c, []byte(`{"type":"assistant","sessionId":"s","timestamp":"2026-12-09T11:05:00.000Z","message":{"role":"assistant","content":"ok"}}`))
	if c.Owner.Org != ownTeam || c.OwnerAfter != "2026-12-09T11:00:00.000Z" {
		t.Errorf("the latest owner, after the line before it, not a later one: %+v %q", c.Owner, c.OwnerAfter)
	}
}

func TestLatestOwnerReadsOnlyWhatWasAppended(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	at := func(ts string) string {
		return `{"type":"user","sessionId":"s","timestamp":"` + ts + `","message":{"role":"user","content":"hi"}}` + "\n"
	}
	os.WriteFile(path, []byte(ownerRec(ownAccount, ownHome)+"\n"+at("2026-12-09T09:00:00Z")), 0o600)
	o, after := LatestOwner(path)
	if o.Org != ownHome || !after.IsZero() {
		t.Errorf("an owner with nothing timestamped before it has no time: %+v %v", o, after)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(ownerRec(ownAccount, ownTeam) + "\n" + at("2026-12-09T12:00:00Z") + `{"type":"session-owner","accountUuid":"` + ownAccount)
	f.Close()
	o, after = LatestOwner(path)
	if o.Org != ownTeam || !after.Equal(time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("an appended owner, timed by the line before it, a half-written line not read: %+v %v", o, after)
	}
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`","organizationUuid":"` + ownHome + `","sessionId":"s"}` + "\n")
	f.Close()
	if o, after = LatestOwner(path); o.Org != ownHome || !after.Equal(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("the line finished later is read whole: %+v %v", o, after)
	}
	os.WriteFile(path, []byte(at("2026-12-09T13:00:00Z")), 0o600)
	if o, _ = LatestOwner(path); o.Known() {
		t.Errorf("a shrunk file is read afresh: %+v", o)
	}
	if o, _ = LatestOwner(filepath.Join(t.TempDir(), "missing.jsonl")); o.Known() {
		t.Errorf("no file: %+v", o)
	}
}
