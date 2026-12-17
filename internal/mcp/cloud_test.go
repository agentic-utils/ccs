package mcp

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// cloudRecords points the cloud records at a file of the test's own holding
// list.
func cloudRecords(t *testing.T, list ...sessions.CloudSession) {
	t.Helper()
	old := sessions.CloudPath
	path := filepath.Join(t.TempDir(), "cloud-sessions.json")
	sessions.CloudPath = func() string { return path }
	t.Cleanup(func() { sessions.CloudPath = old })
	if err := sessions.WithCloud(func(c *sessions.CloudFile) bool { c.Sessions = list; return true }); err != nil {
		t.Fatal(err)
	}
}

func madeUpCloud(now time.Time) sessions.CloudSession {
	return sessions.CloudSession{Name: "made-up-cloud", ID: "session_01MadeUpAbcDEF123", URL: "https://claude.ai/code/session_01MadeUpAbcDEF123",
		Parent: "made-up-boss", ParentID: "boss-id", Started: now.Add(-time.Hour), Cwd: "/made/up/widgets", Repo: "example-org/widgets"}
}

func TestCloudSessionsInCcsSessions(t *testing.T) {
	now := time.Now()
	old := madeUpCloud(now)
	old.Name, old.ID, old.Started = "made-up-old", "session_01MadeUpOld00001", now.Add(-cloudShowFor-time.Hour)
	cloudRecords(t, madeUpCloud(now), old)

	rows := withCloudRows(nil, now)
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.Kind != KindCloud || r.Status != KindCloud || r.URL != "https://claude.ai/code/session_01MadeUpAbcDEF123" || r.Parent != "made-up-boss" || r.Repo != "example-org/widgets" || r.Live {
		t.Errorf("row: %+v", r)
	}
	text := sessionsText(rows, now)
	for _, want := range []string{"made-up-cloud · cloud, launched 1h ago", "under made-up-boss", r.URL} {
		if !strings.Contains(text, want) {
			t.Errorf("ccs sessions doesn't say %q:\n%s", want, text)
		}
	}
	data, _ := json.Marshal(r)
	if !strings.Contains(string(data), `"kind":"cloud"`) || !strings.Contains(string(data), `"url":"https://claude.ai/code/`) {
		t.Errorf("json: %s", data)
	}

	if l := cloudList("", now); !strings.Contains(l, "made-up-cloud (cloud, example-org/widgets)") || !strings.Contains(l, "parent: made-up-boss") {
		t.Errorf("list_sessions: %q", l)
	}
	if l := cloudList("someone-else", now); l != "" {
		t.Errorf("list_sessions under another parent: %q", l)
	}

	tr := withCloudTriage(nil, now)
	if len(tr) != 1 || tr[0].Kind != KindCloud || tr[0].Bucket != BucketWaitingOnExternal || tr[0].URL == "" || tr[0].Parent != "made-up-boss" {
		t.Errorf("triage: %+v", tr)
	}
}

func TestLaunchSessionCloud(t *testing.T) {
	old := cloudLaunchFn
	t.Cleanup(func() { cloudLaunchFn = old })
	var got sessions.LaunchOpts
	cloudLaunchFn = func(o sessions.LaunchOpts) (sessions.CloudSession, error) {
		got = o
		return madeUpCloud(time.Now()), nil
	}
	text, err := call(t, "launch_session", map[string]any{"name": "made-up-cloud", "brief": "fix it", "cwd": "/made/up/widgets", "cloud": true})
	if err != nil || !strings.Contains(text, "https://claude.ai/code/session_01MadeUpAbcDEF123") {
		t.Fatalf("%q %v", text, err)
	}
	if !got.Cloud || !got.RecordParent || got.Brief != "fix it" || got.Cwd != "/made/up/widgets" || got.NoHandback {
		t.Errorf("opts: %+v", got)
	}
	if _, err := call(t, "launch_session", map[string]any{"name": "made-up-cloud", "brief": "fix it", "cwd": "/made/up/widgets", "cloud": true, "no_handback": true}); err != nil || !got.NoHandback {
		t.Errorf("no_handback: %v %+v", err, got)
	}
	if _, err := call(t, "launch_session", map[string]any{"name": "x", "brief": "b", "cwd": "/made/up", "no_handback": true}); err == nil {
		t.Error("no_handback without cloud launched")
	}
	if _, err := call(t, "launch_session", map[string]any{"name": "x", "brief": "b", "cwd": "/made/up", "cloud": true, "agent": "codex"}); err == nil {
		t.Error("cloud with codex launched")
	}
}
