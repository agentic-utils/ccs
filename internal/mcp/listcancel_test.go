package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// list_cancel closes an item as cancelled, with or without a reason;
// list_items counts the cancelled apart from the done, include_done shows
// both, and list_done with reopen opens a cancelled item again.
func TestListCancelTool(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "orch", ID: "id-o"}, true)
	for _, text := range []string{"merge the auth PR", "write the docs", "port the parser", "still to do"} {
		if _, err := listTool(t, "list_add", map[string]any{"text": text}); err != nil {
			t.Fatal(err)
		}
	}
	listTool(t, "list_done", map[string]any{"id": 1})
	out, err := listTool(t, "list_cancel", map[string]any{"id": 2, "reason": "superseded by #592"})
	if err != nil || !strings.Contains(out, "cancelled #2 on orch's todos: ⊘ write the docs") || !strings.Contains(out, "cancelled now by orch: superseded by #592") {
		t.Fatalf("cancel: %q %v", out, err)
	}
	if out, err := listTool(t, "list_cancel", map[string]any{"id": 3}); err != nil || !strings.HasSuffix(out, "⊘ port the parser · cancelled now by orch") {
		t.Fatalf("cancel without a reason: %q %v", out, err)
	}
	if _, err := listTool(t, "list_cancel", nil); err == nil {
		t.Error("list_cancel with no id")
	}
	out, _ = listTool(t, "list_items", nil)
	if !strings.Contains(out, "orch's todos: 1 open, 1 done, 2 cancelled") || strings.Contains(out, "write the docs") {
		t.Errorf("counts:\n%s", out)
	}
	out, _ = listTool(t, "list_items", map[string]any{"include_done": true})
	for _, want := range []string{"#1 ☒ merge the auth PR", "#2 ⊘ write the docs", "#3 ⊘ port the parser", "#4 ☐ still to do"} {
		if !strings.Contains(out, want) {
			t.Errorf("include_done lacks %q:\n%s", want, out)
		}
	}
	if out, err := listTool(t, "list_done", map[string]any{"id": 2, "reopen": true}); err != nil || !strings.Contains(out, "reopened #2") || !strings.Contains(out, "☐ write the docs") {
		t.Errorf("reopen: %q %v", out, err)
	}
	out, _ = listTool(t, "list_items", nil)
	if !strings.Contains(out, "2 open, 1 done, 1 cancelled") {
		t.Errorf("after reopen:\n%s", out)
	}
	// With nothing cancelled, the count line is as it was.
	listSetup(t, sessions.Caller{Name: "orch", ID: "id-o"}, true)
	listTool(t, "list_add", map[string]any{"text": "x"})
	if out, _ := listTool(t, "list_items", nil); !strings.Contains(out, "orch's todos: 1 open, 0 done\n") {
		t.Errorf("no cancelled count when none:\n%s", out)
	}
}

// Only the list's session, those above it and the item's assignee may
// cancel through the tool.
func TestListCancelToolPermission(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker-a", ID: "id-w"}, true)
	if err := sessions.SetParents([]sessions.ParentRec{{Child: "worker-a", Parent: "orch"}}); err != nil {
		t.Fatal(err)
	}
	orch := sessions.ListActor{Name: "orch"}
	sessions.AddItem(orch, sessions.ListOwner{Name: "orch"}, "yours", "", "worker-a", time.Now())
	sessions.AddItem(orch, sessions.ListOwner{Name: "orch"}, "not yours", "", "", time.Now())
	if _, err := listTool(t, "list_cancel", map[string]any{"id": 1, "session": "orch", "reason": "not needed"}); err != nil {
		t.Fatalf("the assignee may cancel its item: %v", err)
	}
	if _, err := listTool(t, "list_cancel", map[string]any{"id": 2, "session": "orch"}); err == nil || !strings.Contains(err.Error(), "may not change") {
		t.Fatalf("cancelled another's item: %v", err)
	}
}

// Cancelled todos are closed for triage, so they neither hold a session
// open against the reaper nor count as open work.
func TestCancelledTodosAreClosedForTriage(t *testing.T) {
	listSetup(t, sessions.Caller{}, false)
	defer stubOwned(nil)()
	me, own := sessions.ListActor{Name: "orch"}, sessions.ListOwner{Name: "orch"}
	sessions.AddItem(me, own, "open one", "", "", time.Now())
	sessions.AddItem(me, own, "cancelled one", "", "", time.Now())
	if _, err := sessions.CancelItem(me, own, 2, "superseded", time.Now()); err != nil {
		t.Fatal(err)
	}
	convs := []transcript.Conversation{{SessionID: "id-o", Title: "orch", IsCustomTitle: true, Cwd: "/x"}}
	live := map[string]sessions.LiveSession{"id-o": {PID: 1, Stat: sessions.SessionStat{Status: "idle", Name: "orch"}}}
	if rows := TriageRows(convs, live, time.Now(), DefaultStallAfter); len(rows) != 1 || rows[0].TodosOpen != 1 {
		t.Fatalf("triage counts the cancelled one: %+v", rows)
	}
	sessions.TickItem(me, own, 1, false, time.Now())
	rows := TriageRows(convs, live, time.Now(), DefaultStallAfter)
	if len(rows) != 1 || rows[0].TodosOpen != 0 {
		t.Fatalf("only cancelled and done left, yet open: %+v", rows)
	}
	stubReap(t)
	if why := reapBlock(rows[0], newReapContext(rows), 10*time.Minute); strings.Contains(why, "todo") {
		t.Errorf("a cancelled todo holds the reaper: %s", why)
	}
}

// A cancel is told as one, with its reason, never as an edit; a cancel
// undone at once is not news; and it brings the reopen hint.
func TestListNoticeCancel(t *testing.T) {
	c := change("orch", "cancelled", 2, "write the docs", "top", "worker-a")
	c.Detail = "superseded by #592"
	ns := listNotices([]sessions.ListChange{c, change("orch", "cancelled", 3, "no reason", "top")})
	if len(ns) != 2 {
		t.Fatalf("notices %+v", ns)
	}
	for _, want := range []string{`- top cancelled #2 on todos (superseded by #592): "write the docs"`, `- top cancelled #3 on todos: "no reason"`, "If you disagree with a tick or a cancel"} {
		if !strings.Contains(ns[0].Text, want) {
			t.Errorf("owner's notice lacks %q:\n%s", want, ns[0].Text)
		}
	}
	if strings.Contains(ns[0].Text, "edited") {
		t.Errorf("a cancel told as an edit:\n%s", ns[0].Text)
	}
	if ns := listNotices([]sessions.ListChange{change("orch", "cancelled", 5, "slip", "top"), change("orch", "reopened", 5, "slip", "top")}); len(ns) != 0 {
		t.Errorf("a cancel undone at once was told: %+v", ns)
	}
}
