package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// midTurn is a parsed transcript of a turn begun at at; open leaves its tool
// call without a result.
func midTurn(t *testing.T, id string, at time.Time, open bool) transcript.Conversation {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+".jsonl")
	lines := []any{userLine(at.Add(-2*time.Second), "run the build", false),
		assistantLine(at.Add(-time.Second), map[string]any{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": "make"}})}
	if !open {
		lines = append(lines, toolResultLine(at, "t1", "built", false))
	}
	writeLines(t, path, lines...)
	c, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatalf("parse: %v", err)
	}
	c.SessionID = id
	return *c
}

func TestTurnWithNoAnswerIsStuckAndALongToolIsNot(t *testing.T) {
	defer stubOwned(nil)()
	at := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	busy := sessions.LiveSession{PID: 4242, Stat: sessions.SessionStat{Status: "busy", Since: at.Add(-time.Minute)}}
	row := func(open bool, after time.Duration) TriageRow {
		return triageOf(midTurn(t, "id-build", at, open), busy, nil, nil, at.Add(after), DefaultStallAfter)
	}
	if r := row(false, 10*time.Minute); r.Bucket != BucketWorking {
		t.Errorf("10m without an answer is no sign yet: %s %s", r.Bucket, r.Reason)
	}
	if r := row(false, 25*time.Minute); r.Bucket != BucketStalled || !strings.Contains(r.Reason, "no answer from Claude for 25m") || !strings.Contains(r.Reason, "probably") {
		t.Errorf("25m without an answer: stuck, and why: %s %s", r.Bucket, r.Reason)
	}
	if r := row(true, 55*time.Minute); r.Bucket != BucketWorking {
		t.Errorf("a tool that has run quietly for 55m is work: %s %s", r.Bucket, r.Reason)
	}
	asleepFrom(t, at.Add(time.Minute), at.Add(9*time.Hour))
	if r := row(false, 9*time.Hour+10*time.Minute); r.Bucket != BucketWorking {
		t.Errorf("11m awake over a night asleep: %s %s", r.Bucket, r.Reason)
	}
}

func lapsedConv(id string, at time.Time) transcript.Conversation {
	ts := at.UTC().Format(time.RFC3339Nano)
	return transcript.Conversation{SessionID: id, Title: id, LastTimestamp: ts, LastError: "authentication_failed", LastErrorTs: ts, LoginLapsed: true,
		Messages: []transcript.Message{{Role: "assistant", Text: "Login expired · Please run /login", Ts: ts}}}
}

func TestLapsedLoginWaitsOnTheUserUntilItWorks(t *testing.T) {
	defer stubOwned(nil)()
	at := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	now := at.Add(30 * time.Minute)
	idle := sessions.LiveSession{PID: 4242, Stat: sessions.SessionStat{Status: "idle", Since: at}}
	live := map[string]sessions.LiveSession{"w1": idle, "w2": idle, "w3": idle}
	ok := transcript.Conversation{SessionID: "w3", Title: "w3", LastTimestamp: at.Format(time.RFC3339Nano), LoginWorkedTs: at.Add(-time.Hour).Format(time.RFC3339Nano)}
	bucket := func(convs ...transcript.Conversation) map[string]TriageRow {
		out := map[string]TriageRow{}
		for _, r := range triageRows(convs, live, now, DefaultStallAfter, false) {
			out[r.Session] = r
		}
		return out
	}
	rows := bucket(lapsedConv("w1", at), lapsedConv("w2", at), ok)
	for _, id := range []string{"w1", "w2"} {
		if r := rows[id]; r.Bucket != BucketWaitingOnUser || !r.LoginLapsed || !strings.Contains(r.Reason, "/login") {
			t.Errorf("%s waits on the user's login: %s %s", id, r.Bucket, r.Reason)
		}
	}
	if rows["w3"].LoginLapsed {
		t.Error("w3's turn didn't end on it")
	}
	ok.LoginWorkedTs = at.Add(20 * time.Minute).Format(time.RFC3339Nano)
	rows = bucket(lapsedConv("w1", at), lapsedConv("w2", at), ok)
	if r := rows["w1"]; r.Bucket != BucketStalled || !strings.Contains(r.Reason, "works again") {
		t.Errorf("another session's reply since: only a message is missing: %s %s", r.Bucket, r.Reason)
	}
}

func TestNoNudgeForASessionThatCannotTakeOne(t *testing.T) {
	listSetup(t, sessions.Caller{Name: "worker", ID: "w1"}, true)
	sent := stubTodoNudges(t, nil)
	now := time.Now()
	sessions.AddItem(sessions.ListActor{Name: "worker", ID: "w1"}, sessions.ListOwner{Name: "worker", ID: "w1"}, "fix the flaky test", "", "", now)
	row := TriageRow{Name: "worker", Session: "w1", Kind: "claude", Status: "busy", Bucket: BucketStalled, Idle: "2h", TodosOpen: 1}
	for h := range 5 {
		nudgeTodos([]TriageRow{row}, now.Add(time.Duration(h)*time.Hour))
	}
	if len(*sent) != 0 {
		t.Errorf("stuck mid-turn, it was nudged %d times", len(*sent))
	}
}

func TestOneNoticePerLapsedLogin(t *testing.T) {
	path, sent := childTurnFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	hookSessions = func() map[string]sessions.LiveSession {
		out := map[string]sessions.LiveSession{"b1": {PID: 10, Stat: sessions.SessionStat{Status: "idle", Name: "boss"}}}
		for i, n := range []string{"kid", "kid-two", "kid-three", "stranger"} {
			out["k"+string(rune('1'+i))] = sessions.LiveSession{PID: 11 + i, Stat: sessions.SessionStat{Status: "busy", Name: n}}
		}
		return out
	}
	parents := sessions.ParentsFile{Parents: map[string]sessions.ParentRec{}}
	for id, n := range map[string]string{"k1": "kid", "k2": "kid-two", "k3": "kid-three"} {
		parents.Parents[n] = sessions.ParentRec{Child: n, ChildID: id, Parent: "boss", ParentID: "b1"}
	}
	data, _ := json.Marshal(parents)
	os.WriteFile(sessions.ParentsPath(), data, 0o600)

	turn(t, path, now.Add(-time.Hour), "rename the helper", say("Renamed the helper."))
	expired := map[string]any{"error": "authentication_failed", "last_assistant_message": "Login expired · Please run /login"}
	fail := func(id string, at time.Time) (ChildTurnEvent, bool) {
		req := failure(path, expired)
		req.SessionID = id
		return childTurn(req, at)
	}
	e, ok := fail("k1", now)
	if !told(e, ok) || !e.LoginLapsed || strings.Join(e.Also, " ") != "kid-three kid-two" {
		t.Fatalf("the first one tells, naming the others: %+v", e)
	}
	text := (*sent)[0].text
	for _, want := range []string{"kid stopped, as its login has lapsed", "kid-three, kid-two", "/login", "needs a message to carry on"} {
		if !strings.Contains(text, want) {
			t.Errorf("the notice lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "stranger") {
		t.Errorf("another parent's session isn't named:\n%s", text)
	}
	for i, id := range []string{"k2", "k3", "k1"} {
		if e, ok := fail(id, now.Add(time.Duration(i+1)*time.Hour)); told(e, ok) || !strings.Contains(e.Skipped, "already named it") {
			t.Errorf("%s was named already: %+v", id, e)
		}
	}
	if len(*sent) != 1 {
		t.Errorf("one lapsed login, %d notices", len(*sent))
	}

	// It replied since, so its login was back: this is another lapse.
	turn(t, path, now.Add(5*time.Hour), "carry on", say("Carried on."))
	replied, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": now.Add(5*time.Hour + 2*time.Minute).Format(time.RFC3339Nano),
		"message": map[string]any{"id": "m9", "content": []any{say("Done.")}, "usage": map[string]any{"input_tokens": 5, "output_tokens": 3}}})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(append(replied, '\n'))
	f.Close()
	if e, ok := fail("k1", now.Add(6*time.Hour)); !told(e, ok) || len(*sent) != 2 {
		t.Errorf("a second lapse is told: %+v", e)
	}
}
