package tui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

func TestAllowanceNeverFollowsTheWrongAccount(t *testing.T) {
	const first = "me@example.org [First]"
	amounts := []allowanceLimit{{Kind: "weekly_all", Percent: 99}}
	for _, next := range []string{first, "me@example.org [Second]", "another@example.org", ""} {
		m := chatModel(t)
		m = update(m, allowanceMsg{account: first, limits: amounts})
		m.usage.loaded = true
		m.usage.report = usageFixture()
		m = update(m, allowanceMsg{account: next, err: errors.New("offline")})
		if m.account != next || (len(m.allowance) > 0) != (first == next) || m.usage.loaded != (first == next) {
			t.Errorf("after switching to %q, login %q, old limits %v, old report %t", next, m.account, m.allowance, m.usage.loaded)
		}
	}
}

func TestAllowanceSwitchDropsAnOlderReport(t *testing.T) {
	m := chatModel(t)
	m.account = "first@example.org"
	m.allowance = []allowanceLimit{{Kind: "session", Percent: 97}}
	m.allowanceLoading, m.usage.loading = true, true
	// Inspect the transition only. Never run the account commands.
	m = update(m, acctActionMsg{done: "switched"})
	if m.account != "" || len(m.allowance) != 0 || !m.allowanceStale {
		t.Error("old login remained on screen while switching")
	}
	m = update(m, usageMsg{report: usageFixture()})
	if m.usage.loaded || m.usage.loading {
		t.Error("an earlier report appeared under a new login")
	}
}

func TestAllowanceChangesDuringFetch(t *testing.T) {
	l := allowanceLogin{"person/first", "me@example.org", "Work"}
	m := chatModel(t)
	m = update(m, allowanceMsg{account: l.label(), key: l.key, limits: []allowanceLimit{{Kind: "session", Percent: 88}}})
	msg := readAllowance(func() allowanceLogin { return l }, func(time.Time) ([]allowanceLimit, error) {
		l.key = "person/second"
		return []allowanceLimit{{Kind: "session", Percent: 91}}, nil
	})
	m = update(m, msg)
	if msg.err == nil || m.account != "me@example.org [Work]" || m.allowanceKey != l.key || len(m.allowance) != 0 {
		t.Errorf("mixed identities: %+v, %v", msg, m.allowance)
	}
}

func TestAllowanceKeepsOrgOutOfPhoneEmail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claude.json")
	if err := os.WriteFile(path, []byte(`{"oauthAccount":{"emailAddress":"me@example.org","organizationName":"Work","accountUuid":"11111111-1111-4111-8111-111111111111","organizationUuid":"22222222-2222-4222-8222-222222222222"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	prev := sessions.DefaultClaudeJSON
	sessions.DefaultClaudeJSON = func() string { return path }
	t.Cleanup(func() { sessions.DefaultClaudeJSON = prev })
	l := claudeLogin()
	if l.key == "" || l.key != sessions.AccountKey(path) || l.label() != "me@example.org [Work]" {
		t.Fatal(l)
	}
	m := chatModel(t)
	m.openServeSetup()
	if got := m.setup.fields[fieldEmail].Value(); got != "me@example.org" {
		t.Errorf("phone email %q", got)
	}
}

func TestAllowanceRefreshesOpenReportAfterSwitch(t *testing.T) {
	m := chatModel(t)
	m.account = "first@example.org"
	m.usage.open, m.usage.loading, m.usage.loaded = true, true, true
	m.usage.report = usageFixture()
	m = update(m, allowanceMsg{account: "second@example.org", err: errors.New("unavailable")})
	if m.usage.loaded || !m.usage.open || !m.usage.stale {
		t.Fatal("old report should be hidden until the refresh")
	}
	res, cmd := m.Update(usageMsg{report: usageFixture()})
	m = res.(model)
	if m.usage.loaded || m.usage.stale || !m.usage.loading || cmd == nil {
		t.Fatal("a late reply should schedule the current report")
	}
}
