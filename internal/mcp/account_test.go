package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A session's account shows in list_sessions and ccs sessions, while its
// resume command is plain claude, on the default login, whichever it is.
func TestSessionsShowTheirAccountAndResumeOnTheDefaultLogin(t *testing.T) {
	const acct, home, team = "aaaaaaaa-0000-4000-8000-000000000001", "11111111-0000-4000-8000-000000000001", "22222222-0000-4000-8000-000000000002"
	seq := filepath.Join(t.TempDir(), "sequence.json")
	os.WriteFile(seq, []byte(`{"activeAccountNumber":1,"accounts":{
 "1":{"email":"pat@example.test","uuid":"`+acct+`","organizationUuid":"`+home+`","organizationName":"Example Home"},
 "2":{"email":"pat@example.test","uuid":"`+acct+`","organizationUuid":"`+team+`","organizationName":"Example Team"}}}`), 0o600)
	old := sessions.CswapSequencePath
	sessions.CswapSequencePath = func() string { return seq }
	t.Cleanup(func() { sessions.CswapSequencePath = old })

	convs := mcpConvs()
	convs[0].Owner = transcript.Owner{Account: acct, Org: team}
	text := mcpList(convs, nil, nil, nil, 20)
	for _, want := range []string{
		"account: claude · slot 2 · Example Team",
		"resume: cd /code/payments && claude --resume aaaa-1111",
		"account: claude · unknown",
		"resume: cd /code/infra && claude --resume aaab-2222",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("list_sessions lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "pat@example.test") {
		t.Errorf("never the shared email:\n%s", text)
	}

	var onTeam transcript.Conversation // mcpList sorts convs in place
	for _, c := range convs {
		if c.SessionID == "aaaa-1111" {
			onTeam = c
		}
	}
	row := sessionRow(onTeam, sessions.LiveSession{}, false, time.Now())
	if row.Account.Slot != 2 || row.Account.Plan != "Example Team" || row.Account.Agent != "claude" {
		t.Errorf("ccs sessions --json carries the account: %+v", row.Account)
	}
	if s := sessionsText([]SessionRow{row}, time.Now()); !strings.Contains(s, "claude · slot 2 · Example Team · session aaaa-1111") {
		t.Errorf("ccs sessions names it:\n%s", s)
	}
}
