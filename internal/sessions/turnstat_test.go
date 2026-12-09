package sessions

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// endTurn writes the turn_duration line Claude Code records when a turn ends.
func (g *gracefulFixture) endTurn(t *testing.T, at time.Time) {
	t.Helper()
	f, err := os.OpenFile(g.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, `{"type":"system","subtype":"turn_duration","durationMs":4000,"sessionId":%q,"timestamp":%q}`+"\n", g.id, at.UTC().Format(time.RFC3339Nano))
}

func TestRestartTakesABusyLeftAfterTheTurnEndedAsIdle(t *testing.T) {
	r := newRestartFixture(t)
	r.setStatus("busy", time.Now().Add(-112*time.Hour)) // Claude Code never moved it off busy
	r.endTurn(t, time.Now().Add(-111*time.Hour))
	msg, err := RestartSession(RestartOpts{Name: "worker"})
	if err != nil {
		t.Fatalf("idle by its transcript, so restarted without force: %v", err)
	}
	if r.signalled != 1 || len(r.launches) != 1 || !strings.Contains(msg, "restarted worker") {
		t.Errorf("stopped and resumed: %d, %d, %s", r.signalled, len(r.launches), msg)
	}
}

func TestRestartStillRefusesASessionReallyMidTurn(t *testing.T) {
	r := newRestartFixture(t)
	r.endTurn(t, time.Now().Add(-10*time.Minute))
	r.setStatus("busy", time.Now().Add(-20*time.Minute)) // stale time, but a new turn began
	r.say("user", "next thing")
	_, err := RestartSession(RestartOpts{Name: "worker"})
	if err == nil || !strings.Contains(err.Error(), "mid-turn") {
		t.Errorf("a user line after the turn end is a new turn, still refused: %v", err)
	}
	if r.signalled != 0 || len(r.launches) != 0 {
		t.Errorf("nothing stopped or launched: %d, %d", r.signalled, len(r.launches))
	}

	r2 := newRestartFixture(t)
	r2.endTurn(t, time.Now().Add(-10*time.Minute))
	r2.setStatus("busy", time.Now().Add(-time.Minute)) // busy since after the last turn end
	if _, err := RestartSession(RestartOpts{Name: "worker"}); err == nil || !strings.Contains(err.Error(), "mid-turn") {
		t.Errorf("busy since after the last turn end: refused: %v", err)
	}
}

func TestStatNow(t *testing.T) {
	end := time.Date(2026, 12, 1, 10, 0, 5, 0, time.UTC)
	conv := transcript.Conversation{SessionID: "s"}
	for _, line := range []string{
		`{"type":"user","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","timestamp":"2026-12-01T10:00:04Z","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
		`{"type":"system","subtype":"turn_duration","durationMs":5000,"timestamp":"2026-12-01T10:00:05Z"}`,
	} {
		transcript.ParseLine(&conv, []byte(line))
	}
	transcript.FinishParse(&conv)
	busy := SessionStat{Status: "busy", Since: end.Add(-5 * time.Second)}
	if st := StatNow(busy, &conv); st.Status != "idle" || !st.Since.Equal(end) {
		t.Errorf("busy before the turn end: idle since the end, got %+v", st)
	}
	if st := StatNow(busy, nil); st.Status != "busy" {
		t.Errorf("no transcript: as the file says, got %+v", st)
	}
	if st := StatNow(SessionStat{Status: "busy", Since: end.Add(time.Second)}, &conv); st.Status != "busy" {
		t.Errorf("busy since after the end: busy, got %+v", st)
	}
	if st := StatNow(SessionStat{Status: "waiting", Since: end.Add(-time.Second)}, &conv); st.Status != "waiting" {
		t.Errorf("waiting is never overridden, got %+v", st)
	}
	codex := conv
	codex.Kind = transcript.KindCodex
	if st := StatNow(busy, &codex); st.Status != "busy" {
		t.Errorf("codex keeps its own status, got %+v", st)
	}
}

func TestFileStat(t *testing.T) {
	g := newGracefulFixture(t)
	g.setStatus("busy", time.Now().Add(-time.Hour))
	g.endTurn(t, time.Now().Add(-30*time.Minute))
	f, err := ReadSessionFile(g.pid)
	if err != nil {
		t.Fatal(err)
	}
	if st := FileStat(f); st.Status != "idle" {
		t.Errorf("turn end in the transcript after the busy: idle, got %+v", st)
	}
	g.say("assistant", strings.Repeat("x", statTail+10)) // a line after the end, and one that pushes it out of the tail
	if st := FileStat(f); st.Status != "busy" {
		t.Errorf("a line after the end: busy again, got %+v", st)
	}
}
