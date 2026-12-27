package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func lostProjects(t *testing.T) string {
	t.Helper()
	codexEnv(t)
	agyEnv(t, nil)
	old := transcript.GetProjectsDir
	projects := filepath.Join(t.TempDir(), "projects")
	transcript.GetProjectsDir = func() string { return projects }
	t.Cleanup(func() { transcript.GetProjectsDir = old; transcript.ReleaseScanSlot() })
	if err := os.Mkdir(projects, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := transcript.ClaudeTranscripts(nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(projects); err != nil {
		t.Fatal(err)
	}
	return projects
}

func TestHistoryMissingOnRestart(t *testing.T) {
	for _, agent := range []string{"Codex", "agy"} {
		t.Run(agent, func(t *testing.T) {
			lostProjects(t)
			id, path := "", ""
			if agent == "Codex" {
				id = cxA
				path = codexFixture(t, id, "/test", "cli")
			} else {
				id = agyConvA
				path = agyFixture(t, id, "/test", "Test", "", "CASCADE_RUN_STATUS_IDLE")
			}
			now := time.Now()
			old := now.AddDate(0, 0, -20)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			plan, partial, err := planHistory(time.Time{}, now.AddDate(0, 0, -7), 0, nil, nil)
			if err != nil || partial == nil || plan.Rest != 0 {
				t.Fatalf("startup would leave the restored draft behind: %v, pending %d", err, plan.Rest)
			}
			convs, err := transcript.ScanFiles(plan.Files, time.Time{}, 0)
			if err != nil || len(convs) != 1 || convs[0].SessionID != id {
				t.Fatalf("unavailable session %s: %d rows, %v", id, len(convs), err)
			}
			m := initialModel(buildItems(convs), "", nil)
			m.width, m.height = 80, 24
			m.partial = partial
			m.restore(uiState{Selected: id, Drafts: map[string]string{id: "unfinished"}})
			if !strings.Contains(strip2(m.View()), "Claude history unavailable") {
				t.Error("no warning at 80 columns")
			}
			m.dropDrafts()
			if m.selectedSession() != id || m.chatDrafts[id] != "unfinished" {
				t.Fatal("draft missing during registration gap")
			}
			m.live = map[string]bool{id: true}
			m.livePIDs = map[string]int{id: 123}
			m.dropDrafts()
			if m.keepOfflineDraft(id) || m.chatDrafts[id] != "unfinished" {
				t.Fatal("draft not returned at registration")
			}
		})
	}
}

func TestHistoryMissingRefreshAndRecovery(t *testing.T) {
	projects := lostProjects(t)
	if _, _, err := planHistory(time.Time{}, time.Time{}, 0, nil, nil); err == nil {
		t.Fatal("missing all history must still fail")
	}
	codexFixture(t, cxA, "/one", "cli")
	_, partial, err := planHistory(time.Time{}, time.Time{}, 0, nil, nil)
	if err != nil || partial == nil {
		t.Fatalf("missing fallback: %v", err)
	}
	m := initialModel(nil, "", nil)
	m.partial = partial
	m.reload = func() ([]listItem, error) {
		cs, e := transcript.GetConversations(time.Time{}, 0, nil)
		transcript.ReleaseScanSlot()
		return buildItems(cs), e
	}
	refresh := func() { t.Helper(); m = update(m, m.startRefresh(true)()) }
	codexFixture(t, cxB, "/two", "cli")
	refresh()
	if len(m.items) != 2 || m.partial == nil || m.refreshFailed {
		t.Fatalf("partial refresh %d, failed %v", len(m.items), m.refreshFailed)
	}
	if err := os.Mkdir(projects, 0700); err != nil {
		t.Fatal(err)
	}
	refresh()
	if m.partial != nil || m.refreshFailed {
		t.Fatal("did not clear warning on recovery")
	}
	if err := os.Remove(projects); err != nil {
		t.Fatal(err)
	}
	refresh()
	if !m.refreshFailed || len(m.items) != 2 || m.partial != nil {
		t.Fatal("later failed refresh replaced the full list")
	}
}

func TestPartialHistoryHonoursScope(t *testing.T) {
	projects := lostProjects(t)
	codexFixture(t, cxA, "/one", "cli")
	for _, e := range []error{
		&os.PathError{Op: "stat", Path: projects, Err: os.ErrPermission},
		&os.PathError{Op: "stat", Path: projects + "-other", Err: os.ErrNotExist},
	} {
		if files := otherHistory(e); len(files) != 0 {
			t.Fatalf("masked %v", e)
		}
	}
	for _, p := range []partialHistory{{maxSize: 1}, {cutoff: time.Now().Add(time.Hour)}} {
		items, err := p.scan(transcript.CodexRollouts())
		if err != nil || len(items) != 0 {
			t.Fatalf("ignored scope %+v: %d rows, %v", p, len(items), err)
		}
	}
}

func TestPartialHistoryStaleRefreshKeepsFallback(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.partial = &partialHistory{}
	m = update(m, refreshMsg{gen: m.gen - 1})
	if m.partial == nil {
		t.Fatal("stale refresh lost fallback")
	}
	m = update(m, refreshMsg{gen: m.gen, err: os.ErrPermission})
	if m.partial == nil {
		t.Fatal("failed refresh lost fallback")
	}
	m = update(m, refreshMsg{gen: m.gen})
	if m.partial != nil {
		t.Fatal("successful scan did not clear warning")
	}
}
