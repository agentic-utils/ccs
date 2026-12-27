package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A large queue record belonging to other threads must not be parsed
// separately for every idle candidate.
func BenchmarkCodexInputScan(b *testing.B) {
	before := state.SettingsPath
	b.Cleanup(func() { state.SettingsPath = before })
	state.SettingsPath = filepath.Join(b.TempDir(), "settings.json")
	holds := make([]codexInputHold, 5000)
	now := time.Now()
	for i := range holds {
		key := fmt.Sprint(i)
		holds[i] = codexInputHold{Key: key, Thread: "other-" + key, At: now, Digest: transcript.CodexInputDigest(key)}
	}
	if err := state.SaveRecord(inputHoldsPath(), holds); err != nil {
		b.Fatal(err)
	}
	ids := make([]string, 100)
	for i := range ids {
		ids[i] = fmt.Sprintf("idle-%d", i)
	}
	for _, mode := range []string{"individual", "shared"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				check := CheckCodexInputs
				if mode == "shared" {
					check = new(CodexInputScan).Check
				}
				for _, id := range ids {
					if err := check(id); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestCodexInputScanSharesOnlyUnchangedRecords(t *testing.T) {
	setupDirectInput(t)
	var scan CodexInputScan
	if err := scan.Check(cxMain); err != nil {
		t.Fatal(err)
	}
	send := func(id string) {
		t.Helper()
		if err := queueDirectInput(id, "work"); err != nil {
			t.Fatal(err)
		}
	}
	send(cxMain)
	if scan.Check(cxMain) != errInputPending {
		t.Fatal("missed first queue entry")
	}
	old, _ := scan.holds(cxMain)
	if len(old) != 1 {
		t.Fatal("expected one record")
	}
	for range 100 {
		if err := scan.Check(cxSub); err != nil {
			t.Fatal(err)
		}
	}
	next, _ := scan.holds(cxMain)
	if len(next) != 1 || &old[0] != &next[0] {
		t.Fatal("loaded an unchanged record again")
	}
	// Replace it with a different thread while keeping size and time.
	before := scan.file
	changed := append([]codexInputHold(nil), old...)
	changed[0].Thread = cxSub
	if err := state.SaveRecord(inputHoldsPath(), changed); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(inputHoldsPath(), before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if scan.Check(cxSub) != errInputPending || scan.Check(cxMain) != nil {
		t.Fatal("missed atomic replacement")
	}
	if old[0].Thread != cxMain {
		t.Fatal("altered prior snapshot")
	}
}
