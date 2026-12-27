package tui

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// frameModel is a list of three live sessions, drawn through a frame cache,
// with the frame clock stopped at at.
func frameModel(t *testing.T, at *time.Time) model {
	t.Helper()
	oldFrame, oldHeld := frameNow, heldNow
	frameNow = func() time.Time { return *at }
	heldNow = frameNow // the pane's clock too
	t.Cleanup(func() { frameNow, heldNow = oldFrame, oldHeld })
	var convs []transcript.Conversation
	for i, id := range []string{"a", "b", "c"} {
		convs = append(convs, transcript.Conversation{
			SessionID: id, Title: "session " + id, LastTimestamp: fmt.Sprintf("2026-11-24T1%d:00:00Z", i),
			Messages: []transcript.Message{{Role: "user", Text: "hi " + id}, {Role: "assistant", Text: "hello from " + id + "?"}},
		})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 36
	m.frame = &frameCache{}
	res, _ := m.Update(m.liveFor(map[string]string{"a": "idle", "b": "idle", "c": "idle"}, nil))
	return res.(model)
}

// liveFor is a live tick's answer: these sessions live with these statuses
// (none: not live), and these transcripts grown.
func (m model) liveFor(stats map[string]string, updated []transcript.Conversation) liveMsg {
	msg := liveMsg{live: map[string]bool{}, pids: map[string]int{}, stats: map[string]sessions.SessionStat{},
		scan: map[string]sessions.LiveSession{}, updated: updated, gen: m.gen, tickGen: m.liveGen - 1}
	for id, st := range stats {
		msg.live[id], msg.pids[id] = true, os.Getpid()
		msg.stats[id] = sessions.SessionStat{Status: st, Since: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
		msg.scan[id] = sessions.LiveSession{PID: os.Getpid(), Stat: msg.stats[id]}
	}
	return msg
}

// Whatever the live tick, held poll and ccs serve's status bring, the frame
// View hands out is the one a fresh draw would make: a change is never left
// off the screen.
func TestStillMessagesDrawAsAFreshView(t *testing.T) { stillMessagesDrawAsAFreshView(t, false) }

// The same on the needs-you screen: a test of its own, so test-shards.sh can run
// the two at once.
func TestStillMessagesDrawAsAFreshViewOnNeedsYou(t *testing.T) {
	stillMessagesDrawAsAFreshView(t, true)
}

func stillMessagesDrawAsAFreshView(t *testing.T, needsYou bool) {
	statuses := []string{"idle", "busy", "waiting", ""}
	for seed := range uint64(50) {
		if (seed%2 == 1) != needsYou { // half of them on each screen
			continue
		}
		r := rand.New(rand.NewPCG(seed, 2))
		at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		m := frameModel(t, &at)
		if needsYou {
			m, _ = chordT(m, "y")
		}
		grown := 0
		for step := range 60 {
			var msg tea.Msg
			switch r.IntN(8) {
			case 0, 1: // a live tick: statuses change or stay
				stats := map[string]string{}
				for _, id := range []string{"a", "b", "c"} {
					if st := statuses[r.IntN(len(statuses))]; st != "" || r.IntN(3) > 0 {
						stats[id] = cmpOr(st, "idle")
					}
				}
				if r.IntN(2) == 0 { // as last time
					stats = map[string]string{}
					for id := range m.live {
						stats[id] = cmpOr(m.chatStatus[id].Status, "idle")
					}
				}
				var updated []transcript.Conversation
				if r.IntN(4) == 0 {
					c := m.items[r.IntN(len(m.items))].conv
					grown++
					c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: fmt.Sprintf("more %d", grown)})
					c.Size += 10
					updated = append(updated, c)
				}
				msg = m.liveFor(stats, updated)
			case 2: // a held poll: a prompt comes, stays or goes
				var prompts []mcp.HeldPrompt
				if r.IntN(2) == 0 {
					prompts = []mcp.HeldPrompt{{ID: "p1", Session: "b", Tool: "Bash", Summary: "ls", At: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}}
				}
				msg = heldMsg{prompts: prompts}
			case 3:
				msg = serveStatusMsg{st: mcp.ServiceStatus{Installed: r.IntN(2) == 0, Running: r.IntN(2) == 0}}
			case 4:
				msg = liveTickMsg{gen: m.liveGen + 1} // a chain a wake replaced: changes nothing
			case 5:
				msg = tea.KeyMsg{Type: []tea.KeyType{tea.KeyDown, tea.KeyUp}[r.IntN(2)]}
			case 6:
				at = at.Add(time.Duration(r.IntN(90)) * time.Second)
				msg = heldRetryMsg{}
			default:
				msg = chatTickResult{id: m.selectedSession()}
			}
			res, _ := m.Update(msg)
			m = res.(model)
			if got, want := m.View(), m.drawView(); got != want {
				t.Fatalf("seed %d step %d: after %T the frame isn't what a fresh draw gives:\n%s", seed, step, msg, lineDiff(got, want))
			}
		}
	}
}

// A live tick, held poll or fast tick that changes nothing draws nothing
// new; any key, and a tick that changes something, does.
func TestUnchangedMessagesDontRedraw(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 30, 0, time.UTC)
	m := frameModel(t, &at)
	res, _ := m.Update(heldMsg{}) // the first answer: nothing held
	m = res.(model)
	m.View()
	same := m.liveFor(map[string]string{"a": "idle", "b": "idle", "c": "idle"}, nil)
	draws := m.frame.draws
	gen := m.viewGen
	for _, msg := range []tea.Msg{same, liveTickMsg{gen: m.liveGen + 1}, heldMsg{}, heldRetryMsg{}, serveStatusMsg{}, chatTickResult{id: m.selectedSession()}, same} {
		res, _ := m.Update(msg)
		m = res.(model)
		m.View()
	}
	if m.frame.draws != draws || m.viewGen != gen {
		t.Fatalf("unchanged messages drew %d frames (gen %d -> %d)", m.frame.draws-draws, gen, m.viewGen)
	}

	for name, msg := range map[string]tea.Msg{
		"a status":       m.liveFor(map[string]string{"a": "busy", "b": "idle", "c": "idle"}, nil),
		"a held prompt":  heldMsg{prompts: []mcp.HeldPrompt{{ID: "p", Session: "a", Tool: "Bash"}}},
		"a key":          tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")},
		"ccs serve":      serveStatusMsg{st: mcp.ServiceStatus{Installed: true}},
		"the window":     tea.WindowSizeMsg{Width: 120, Height: 30},
		"a session gone": m.liveFor(map[string]string{"a": "busy", "b": "idle"}, nil),
	} {
		before := m.frame.draws
		res, _ := m.Update(msg)
		m = res.(model)
		m.View()
		if m.frame.draws != before+1 {
			t.Errorf("%s didn't redraw", name)
		}
	}

	// The minute moves "5m ago" on: the next message draws again.
	draws = m.frame.draws
	at = at.Add(time.Minute)
	res, _ = m.Update(heldRetryMsg{})
	m = res.(model)
	m.View()
	if m.frame.draws != draws+1 {
		t.Error("a new minute didn't redraw")
	}
}

// A held poll's round trip changes nothing when nothing is held: heldCmd
// marks the ask in flight (heldBusy) and its answer clears it. That flag
// once counted as a change, so every poll, about one a second, sorted the
// list and drew a whole frame while nobody did anything.
func TestHeldPollRoundTripIsStill(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 30, 0, time.UTC)
	m := frameModel(t, &at)
	res, _ := m.Update(heldMsg{}) // the first answer: nothing held
	m = res.(model)
	m.sortMinute = at.Unix() / 60
	m.View()
	draws, gen, sorts := m.frame.draws, m.viewGen, m.sorts
	for range 5 {
		m.heldBusy = true // heldCmd asked, from the retry or a fast tick
		for _, msg := range []tea.Msg{heldMsg{}, chatTickResult{id: m.selectedSession()}, heldRetryMsg{}} {
			res, _ := m.Update(msg)
			m = res.(model)
			m.View()
		}
	}
	if m.frame.draws != draws || m.viewGen != gen || m.sorts != sorts {
		t.Fatalf("idle held polls drew %d frames, sorted %d times (gen %d -> %d)", m.frame.draws-draws, m.sorts-sorts, gen, m.viewGen)
	}
}

// While the selected session works, its spinner and elapsed time move on
// every fast tick.
func TestBusySelectionRedrawsEachTick(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	m := frameModel(t, &at)
	res, _ := m.Update(m.liveFor(map[string]string{"a": "busy", "b": "busy", "c": "busy"}, nil))
	m = res.(model)
	m.View()
	draws := m.frame.draws
	for range 3 {
		at = at.Add(chatFastRefresh)
		res, _ := m.Update(chatTickResult{id: m.selectedSession()})
		m = res.(model)
		m.View()
	}
	if m.frame.draws != draws+3 {
		t.Fatalf("a working session's frame drew %d times in 3 ticks", m.frame.draws-draws)
	}
}

// A still message doesn't sort, but one in a new minute does: a cooldown
// passes with nothing else happening. Here a pin made behind the list's back
// stands in for whatever changed.
func TestStillMessagesSortOnceAMinute(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	m := frameModel(t, &at)
	m.sortMinute = at.Unix() / 60
	m.marks = &sessionMarks{Pinned: []string{m.filtered[len(m.filtered)-1].conv.SessionID}}
	first := m.filtered[0].conv.SessionID
	res, _ := m.Update(heldRetryMsg{})
	if m = res.(model); m.filtered[0].conv.SessionID != first {
		t.Fatal("a still message sorted the list")
	}
	at = at.Add(time.Minute)
	res, _ = m.Update(heldRetryMsg{})
	if m = res.(model); m.filtered[0].conv.SessionID == first {
		t.Fatal("a still message in a new minute didn't sort")
	}
}

// lineDiff is the lines a and b differ in.
func lineDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	var out []string
	for i := range max(len(al), len(bl)) {
		x, y := "", ""
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			out = append(out, fmt.Sprintf("line %d:\n  cached %q\n  fresh  %q", i, x, y))
		}
	}
	return strings.Join(out, "\n")
}

func TestStuckAgeFollowsFrameClock(t *testing.T) {
	at := time.Date(2026, 11, 27, 16, 0, 0, 0, time.UTC)
	m := frameModel(t, &at)
	res, _ := m.Update(m.liveFor(map[string]string{"c": "busy"}, nil))
	m = res.(model)
	for _, want := range []string{"3d 4h silent", "3d 5h silent"} {
		if got := m.View(); !strings.Contains(got, want) || got != m.drawView() {
			t.Fatalf("wanted %q on both draws at %v, got %q", want, at, m.stuckShort(m.items[2].conv))
		}
		at = at.Add(time.Hour)
	}
}
