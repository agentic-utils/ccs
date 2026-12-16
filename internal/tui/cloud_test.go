package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A cloud session ccs launched has a row of its own, nested under the
// session that launched it, with a cloud glyph; its preview gives its
// address, Enter opens that in the browser, and nothing else can be done to
// it.
func TestCloudSessionsAreListedUnderTheirParent(t *testing.T) {
	oldPath, oldOpen := sessions.CloudPath, openURL
	records := filepath.Join(t.TempDir(), "cloud-sessions.json")
	sessions.CloudPath = func() string { return records }
	opened := ""
	openURL = func(u string) error { opened = u; return nil }
	t.Cleanup(func() { sessions.CloudPath, openURL = oldPath, oldOpen })
	now := time.Now().UTC()
	url := "https://claude.ai/code/session_01MadeUpAbcDEF123"
	if err := sessions.WithCloud(func(c *sessions.CloudFile) bool {
		c.Sessions = []sessions.CloudSession{{Name: "made-up-cloud", ID: "session_01MadeUpAbcDEF123", URL: url,
			Parent: "made-up-boss", ParentID: "boss-id", Started: now.Add(-time.Hour), Cwd: "/tmp/demo-widgets", Repo: "example-org/widgets"}}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	at := now.Add(-2 * time.Hour).Format(time.RFC3339)
	m := initialModel(buildItems([]transcript.Conversation{{
		SessionID: "boss-id", Title: "made-up-boss", IsCustomTitle: true, Cwd: "/tmp/demo-project",
		FirstTimestamp: at, LastTimestamp: at,
		Messages: []transcript.Message{{Role: "user", Text: "hello", Ts: at}},
	}}), "", nil)
	m.width, m.height = 160, 40
	res, _ := m.Update(liveMsg{live: map[string]bool{"boss-id": true}})
	m = res.(model)

	row := cloudRowID("session_01MadeUpAbcDEF123")
	if m.cursorOf(row) < 0 {
		t.Fatalf("the cloud session has a row: %+v", m.filtered)
	}
	if p := m.launchParents()[row]; p != "boss-id" {
		t.Errorf("nested under the session that launched it: %q", p)
	}
	if !m.running(m.items[mustItem(t, m, row)].conv) {
		t.Error("a cloud session launched an hour ago isn't folded away as closed")
	}
	m.cursor = m.cursorOf(row)
	m.selectedAt = time.Time{}
	v := strip2(m.View())
	for _, want := range []string{"☁", "made-up-cloud", "cloud", url} {
		if !strings.Contains(v, want) {
			t.Errorf("the list or preview lacks %q:\n%s", want, v)
		}
	}

	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	if cmd == nil {
		t.Fatalf("Enter did nothing: %q", m.errorMsg)
	}
	m = run(m, cmd)
	if opened != url {
		t.Errorf("Enter opens its address: %q", opened)
	}

	m.cursor = m.cursorOf(row)
	if !m.refuseSubagent() || m.errorMsg != cloudNote {
		t.Errorf("pin, delete, rename and prune are refused: %q", m.errorMsg)
	}

	// A refresh's scan never lists it: the row stays.
	m.applyRefresh(refreshMsg{items: buildItems([]transcript.Conversation{m.items[mustItem(t, m, "boss-id")].conv})})
	if m.cursorOf(row) < 0 {
		t.Error("a refresh dropped the cloud row")
	}
}

func mustItem(t *testing.T, m model, id string) int {
	t.Helper()
	i, ok := m.itemAt(id)
	if !ok {
		t.Fatalf("no item %s", id)
	}
	return i
}

func TestCloudActiveFor(t *testing.T) {
	recent := cloudRowConv(sessions.CloudSession{ID: "session_01MadeUpAbcDEF123", Started: time.Now().Add(-time.Hour)})
	old := cloudRowConv(sessions.CloudSession{ID: "session_01MadeUpAbcDEF124", Started: time.Now().Add(-cloudActiveFor - time.Hour)})
	if !cloudActive(recent) || cloudActive(old) {
		t.Errorf("active: recent %v old %v", cloudActive(recent), cloudActive(old))
	}
	if g, _ := transcript.AgentGlyph(recent); g != "☁" {
		t.Errorf("glyph %q", g)
	}
}
