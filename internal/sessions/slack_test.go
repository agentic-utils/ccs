package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSlackSubs writes a made-up subscription file for id under dir, as the
// slack-inbox plugin writes one.
func writeSlackSubs(t *testing.T, dir, id, body string) {
	t.Helper()
	subs := filepath.Join(dir, "subscriptions")
	if err := os.MkdirAll(subs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subs, id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSlackSubsOf(t *testing.T) {
	dir := t.TempDir()
	old := SlackStateDir
	t.Cleanup(func() { SlackStateDir = old })
	SlackStateDir = func() string { return dir }

	writeSlackSubs(t, dir, "sess-a", `{"inbox":true,"inbox_own":true,"offset":120,"ino":7,"state":"connected","conversations":[
		{"conversation":"D0AAAA111"},
		{"conversation":"G0BBBB222","include_own":true},
		{"conversation":"C0CCCC333"},
		{"conversation":"C0CCCC333","thread_ts":"1765000000.000100"},
		{"conversation":"D0AAAA111","thread_ts":"1765000001.000200"},
		{"conversation":"\u001b[31mX","thread_ts":"1765000000.000100"},
		{"conversation":"C0DDDD444","thread_ts":"not-a-ts"},
		{"conversation":42}
	]}`)
	s := SlackSubsOf("sess-a")
	if s == nil || !s.Inbox || !s.InboxOwn || s.Conversations != 3 || s.Threads != 2 || s.WholeDMs != 2 || len(s.Subs) != 5 {
		t.Fatalf("counts, with bad ids and timestamps dropped: %+v", s)
	}
	if !s.Subs[0].WholeDM || !s.Subs[1].WholeDM || !s.Subs[1].Own || s.Subs[2].WholeDM || s.Subs[4].WholeDM {
		t.Errorf("a whole DM or group DM is flagged, a channel or a DM's thread isn't: %+v", s.Subs)
	}
	lines := strings.Join(s.Lines(), "\n")
	for _, want := range []string{"inbox (with own messages)", "3 conversation(s) (D0AAAA111, G0BBBB222, C0CCCC333)", "2 thread(s) (C0CCCC333:1765000000.000100, D0AAAA111:1765000001.000200)", "⚠ 2 whole DM or group DM"} {
		if !strings.Contains(lines, want) {
			t.Errorf("lines miss %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "\x1b") {
		t.Errorf("an escape reached the text: %q", lines)
	}

	if s := SlackSubsOf("sess-none"); s != nil {
		t.Errorf("no file is nil: %+v", s)
	}
	writeSlackSubs(t, dir, "sess-bad", `{not json`)
	if s := SlackSubsOf("sess-bad"); s != nil {
		t.Errorf("an unreadable file is nil: %+v", s)
	}
	writeSlackSubs(t, dir, "sess-odd", `{"inbox":"yes","inbox_own":true,"conversations":"C0AAAA111"}`)
	if s := SlackSubsOf("sess-odd"); s == nil || !s.Empty() || s.InboxOwn {
		t.Errorf("wrong-typed fields count for nothing, as the plugin reads them: %+v", s)
	}
	writeSlackSubs(t, dir, "sess-inbox", `{"inbox":true,"conversations":7}`)
	if s := SlackSubsOf("sess-inbox"); s == nil || !s.Inbox || len(s.Subs) != 0 {
		t.Errorf("a bad conversations field keeps the inbox: %+v", s)
	}
	writeSlackSubs(t, dir, "sess-empty", `{"inbox":false,"conversations":[]}`)
	if s := SlackSubsOf("sess-empty"); !s.Empty() || s.Lines() != nil {
		t.Errorf("a file holding nothing is empty: %+v", s)
	}
	if s := SlackSubsOf("../sess-a"); s == nil {
		// the plugin strips everything but word characters and dashes from the id, as here
		t.Errorf("the id is cleaned as the plugin cleans it")
	}

	many := `{"inbox":false,"conversations":[`
	for i := range 10 {
		if i > 0 {
			many += ","
		}
		many += `{"conversation":"D0EEEE00` + string(rune('0'+i)) + `"}`
	}
	writeSlackSubs(t, dir, "sess-many", many+`]}`)
	if got := strings.Join(SlackSubsOf("sess-many").Lines(), "\n"); !strings.Contains(got, "10 conversation(s)") || !strings.Contains(got, "+2 more") || !strings.Contains(got, "⚠ 10 whole DM") {
		t.Errorf("long lists are cut: %s", got)
	}
}

func TestSlackStateDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SLACK_INBOX_STATE_DIR", "")
	t.Setenv("SLACK_INBOX_CONFIG", "")
	if got := defaultSlackStateDir(); got != filepath.Join(home, ".local", "state", "slack-inbox") {
		t.Errorf("default: %s", got)
	}
	cfg := filepath.Join(home, ".config", "slack-inbox")
	os.MkdirAll(cfg, 0o700)
	os.WriteFile(filepath.Join(cfg, "config.json"), []byte(`{"state_dir":"~/elsewhere"}`), 0o600)
	if got := defaultSlackStateDir(); got != filepath.Join(home, "elsewhere") {
		t.Errorf("the config's state_dir: %s", got)
	}
	other := filepath.Join(home, "other.json")
	os.WriteFile(other, []byte(`{"state_dir":"/tmp/x-slack"}`), 0o600)
	t.Setenv("SLACK_INBOX_CONFIG", other)
	if got := defaultSlackStateDir(); got != "/tmp/x-slack" {
		t.Errorf("SLACK_INBOX_CONFIG: %s", got)
	}
	t.Setenv("SLACK_INBOX_STATE_DIR", "~/env-dir")
	if got := defaultSlackStateDir(); got != filepath.Join(home, "env-dir") {
		t.Errorf("SLACK_INBOX_STATE_DIR wins: %s", got)
	}
}
