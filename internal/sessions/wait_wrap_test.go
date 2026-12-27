package sessions

import (
	"errors"
	"github.com/agentic-utils/ccs/internal/proc"
	"testing"
	"time"
)

// Reading the result of a wrap-up never authorises a stop. Even if the
// process exits by itself a reader leaves its terminal alone.
func TestWaitForWrapLeavesTabAlone(t *testing.T) {
	for _, mode := range []string{"ready", "unanswered", "disconnected", "changed", "busy", "check failed", "exited"} {
		t.Run(mode, func(t *testing.T) {
			g := newGracefulFixture(t)
			sent := 0
			SendCloseNotice = func(pid int, f SessionFile, body string) error {
				sent++
				if pid != g.pid || f.SessionID != g.id {
					t.Fatal("wrong worker")
				}
				switch mode {
				case "unanswered":
					return nil
				case "disconnected":
					return ErrNotConnected
				case "exited":
					g.exit()
					return nil
				}
				g.say("user", "<cross-session-message from-name=\"ccs close\">\n"+CloseNote+body+"\n</cross-session-message>")
				g.say("assistant", "Ready for handover.")
				g.setStatus("idle", time.Now().Add(time.Second))
				return nil
			}
			finalCheck := func() error {
				switch mode {
				case "check failed":
					return errors.New("new work")
				case "changed":
					g.say("user", "Please wait")
				case "busy":
					g.setStatus("busy", time.Now())
				}
				return nil
			}
			_, turn, err := waitForWrap("worker", CloseOpts{ID: g.id, Timeout: time.Second / 10}, func(ref string) string { return "Wrap up " + ref }, finalCheck)
			if len(g.tabs) != 0 || g.signalled != 0 {
				t.Fatalf("stopped worker or closed tab: %v", err)
			}
			if mode != "exited" && !proc.PIDAlive(g.pid) {
				t.Fatal("worker stopped")
			}
			switch mode {
			case "ready":
				if err != nil || sent != 1 {
					t.Fatal(err, sent)
				}
				if answer, err := turn.claudeReport(); err != nil || answer != "Ready for handover." {
					t.Fatal(answer, err)
				}
			case "unanswered":
				if err != nil || !turn.ranOut || sent != 1 {
					t.Fatal(err, sent, turn.how)
				}
				if _, e := turn.claudeReport(); e == nil {
					t.Fatal("timeout returned a report")
				}
			case "disconnected":
				if err == nil || sent != 1 {
					t.Fatal(err, sent)
				}
			case "exited":
				if err != nil || !turn.exited || sent != 1 {
					t.Fatal(err, sent)
				}
			default:
				if err == nil || sent != 0 {
					t.Fatal(err, sent)
				}
			}
		})
	}
}
