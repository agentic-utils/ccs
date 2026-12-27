package mcp

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

const (
	probeStarted = `{"timestamp":"2026-12-08T11:00:00Z","type":"event_msg","payload":{"type":"task_started"}}` + "\n"
	probeDone    = `{"timestamp":"2026-12-08T11:05:00Z","type":"event_msg","payload":{"type":"task_complete"}}`
)

func probeConv(t *testing.T, id, body string) transcript.Conversation {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return transcript.Conversation{SessionID: id, FilePath: path, Kind: transcript.KindCodex}
}

func TestReapWakeUsesOnlyFreshEligibleChildren(t *testing.T) {
	for _, mode := range []string{"idle", "different parent", "busy again", "new task", "cancelled", "unknown id", "new parent copy", "pinned"} {
		t.Run(mode, func(t *testing.T) {
			closed := stubReap(t)
			t.Cleanup(func() { os.Remove(github.PREventsPath()) })
			parent := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: "busy", Bucket: BucketWorking}
			a, b := idleRow("w"), idleRow("sibling")
			unrelated := idleRow("unrelated")
			unrelated.TodosOpen = 1
			rows := []TriageRow{unrelated, a, b, parent}
			waiting := map[string]string{}
			now := time.Now()
			started := reapScan{waiting: waiting}.start(rows, DefaultReapAfter, now)
			DrainReaps()
			if len(started) != 0 || !maps.Equal(waiting, map[string]string{a.Session: parent.Session, b.Session: parent.Session}) {
				t.Fatalf("early start %v or wrong candidates %v", started, waiting)
			}
			c := probeConv(t, parent.Session, probeStarted+probeDone) // incomplete final line is not a turn boundary
			checks := 0
			probe := reapWake(rows, []transcript.Conversation{c}, waiting, func(ctx context.Context, only map[string]string) {
				checks++
				parent.Status, parent.Bucket = "idle", BucketIdle
				switch mode {
				case "busy again":
					parent.Status = "busy"
				case "unknown id":
					parent.Session = ""
				case "different parent":
					parent.Session = "id-other"
				case "new parent copy":
					parent.copies = true
				case "new task":
					a.Tasks = 1
					b.TodosOpen = 1
				case "pinned":
					pinnedSessions = func() map[string]bool { return map[string]bool{a.Session: true, b.Session: true} }
				}
				unrelated.TodosOpen = 0 // newly eligible, but outside this check
				reapScan{only: only}.start([]TriageRow{unrelated, a, b, parent}, DefaultReapAfter, now.Add(5*time.Second))
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if probe == nil || !probe(ctx) || checks != 0 {
				t.Fatal("partial completion or missing probe")
			}
			f, err := os.OpenFile(c.FilePath, os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString("\n")
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "cancelled" {
				cancel()
			}
			if probe(ctx) || probe(ctx) {
				t.Error("an observed transition must not start repeated checks")
			}
			DrainReaps()
			if mode == "idle" {
				if checks != 1 || len(*closed) != 1 || (*closed)[0] != a.Name {
					t.Errorf("expected one eligible sibling: scans %d, closed %v", checks, *closed)
				}
			} else if len(*closed) != 0 || (mode == "cancelled") != (checks == 0) {
				t.Errorf("stale wake: scans %d, closed %v", checks, *closed)
			}
		})
	}
}

func TestReapWakeCoalescesAndBoundsParents(t *testing.T) {
	var rows []TriageRow
	var convs []transcript.Conversation
	waiting := map[string]string{}
	for i := range reapProbeBatch + 2 {
		id := fmt.Sprintf("lead%d", i)
		rows = append(rows, TriageRow{Session: id, Kind: "codex", Status: "busy"})
		c := probeConv(t, id, probeStarted+probeDone+"\n")
		convs = append(convs, c, c)
		waiting[id+"a"] = id
		waiting[id+"b"] = id
	}
	ctx := context.Background()
	calls := 0
	got := map[string]string{}
	probe := reapWake(rows, convs, waiting, func(_ context.Context, only map[string]string) {
		calls++
		maps.Copy(got, only)
	})
	if probe == nil || !probe(ctx) || calls != 1 || len(got) != 2*reapProbeBatch {
		t.Fatalf("first batch %d %v", calls, got)
	}
	if probe(ctx) || calls != 2 || !maps.Equal(got, waiting) {
		t.Fatalf("final batch %d %v", calls, got)
	}
}

func TestReapWakeOnlyForKnownBusyParents(t *testing.T) {
	p := TriageRow{Session: "lead", Name: "lead", Kind: "codex", Status: "busy"}
	c := probeConv(t, p.Session, probeStarted)
	for _, mode := range []string{"waiting", "unknown", "idle", "ambiguous", "missing path", "other id", "not codex"} {
		r, v := p, c
		switch mode {
		case "waiting":
			r.Status = "waiting"
		case "unknown":
			r.Status = ""
		case "idle":
			r.Status = "idle"
		case "ambiguous":
			r.copies = true
		case "missing path":
			v.FilePath = ""
		case "other id":
			v.SessionID = "other"
		case "not codex":
			r.Kind = "claude"
		}
		if reapWake([]TriageRow{r}, []transcript.Conversation{v}, map[string]string{"worker": "lead"}, nil) != nil {
			t.Errorf("unexpected probe: %s", mode)
		}
	}
}

func TestReapWakeCancelsAfterReservation(t *testing.T) {
	closed := stubReap(t)
	t.Cleanup(func() { os.Remove(github.PREventsPath()) })
	parent := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: "idle", Bucket: BucketIdle}
	child := idleRow("worker")
	rows := []TriageRow{child, parent}
	scan := reapScan{only: map[string]string{child.Session: parent.Session}, stopping: func() bool {
		_, err := os.Stat(reapDelayPath())
		return err == nil
	}}
	now := time.Now()
	started := scan.start(rows, DefaultReapAfter, now)
	DrainReaps()
	if len(started) != 0 || len(*closed) != 0 || len(reapBusy) != 0 || len(reapParents) != 0 {
		t.Errorf("started during shutdown or left reserved: %v %v %v %v", started, *closed, reapBusy, reapParents)
	}
	started = reapIdle(rows, DefaultReapAfter, now.Add(time.Second))
	DrainReaps()
	if len(started) != 1 || len(*closed) != 1 {
		t.Errorf("unsent notice backed off: %v %v", started, *closed)
	}
}

func TestReapWakeHoldsTheSameParentAcrossRename(t *testing.T) {
	stubReap(t)
	t.Cleanup(func() { os.Remove(github.PREventsPath()) })
	parent := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: "idle", Bucket: BucketIdle}
	a, b := idleRow("a"), idleRow("b")
	release := make(chan struct{})
	reapClose = func(name, id, why string) (string, error) { <-release; return "closed", nil }
	now := time.Now()
	first := reapIdle([]TriageRow{a, parent}, DefaultReapAfter, now)
	parent.Name = "new-name"
	b.Parent = parent.Name
	overlap := reapScan{only: map[string]string{b.Session: parent.Session}}.start([]TriageRow{b, parent}, DefaultReapAfter, now.Add(time.Second))
	close(release)
	DrainReaps()
	if len(first) != 1 || len(overlap) != 0 {
		t.Errorf("parent renamed while receiving a report: %v then %v", first, overlap)
	}
}

func TestReapWakeUsesFreshProcessesWithoutCountingAnotherMiss(t *testing.T) {
	closed := stubReap(t)
	defer stubOwned(nil)()
	events := filepath.Join(t.TempDir(), "session-events.json")
	prevEvents, prevLive, prevConvs := sessionEventsPath, liveSessions, watchConvs
	sessionEventsPath = func() string { return events }
	watchConvs = map[string]*transcript.Conversation{}
	sessions.CodexLiveCache.Lock()
	old := sessions.CodexLiveCache.Out
	sessions.CodexLiveCache.Out = map[string]sessions.LiveSession{"stale": {}}
	sessions.CodexLiveCache.Unlock()
	defer func() {
		sessionEventsPath, liveSessions, watchConvs = prevEvents, prevLive, prevConvs
		sessions.CodexLiveCache.Lock()
		sessions.CodexLiveCache.Out = old
		sessions.CodexLiveCache.Unlock()
	}()
	const record = `{"another":{"missed":1}}`
	if err := os.WriteFile(events, []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	liveSessions = func() map[string]sessions.LiveSession {
		calls++
		sessions.CodexLiveCache.Lock()
		defer sessions.CodexLiveCache.Unlock()
		if sessions.CodexLiveCache.Out != nil {
			t.Error("used cached process state at a turn boundary")
		}
		return nil
	}
	lead := TriageRow{Name: "lead", Session: "id-lead", Kind: "codex", Status: "busy", Bucket: BucketWorking}
	c := probeConv(t, lead.Session, probeStarted+probeDone+"\n")
	var probe github.ReapProbe
	watchReap([]TriageRow{lead, idleRow("worker")}, []transcript.Conversation{c}, github.SessionTickOpts{Now: time.Now(), ReapAfter: DefaultReapAfter, ArmReap: func(p github.ReapProbe) { probe = p }})
	if probe == nil || calls != 0 || probe(context.Background()) {
		t.Fatal("failed to arm one single-use check")
	}
	DrainReaps()
	b, err := os.ReadFile(events)
	if err != nil || string(b) != record || calls != 1 || len(*closed) != 0 {
		t.Fatalf("events %s (%v), scans %d, closes %v", b, err, calls, *closed)
	}
}
