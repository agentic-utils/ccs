package transcript

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func usageRecord(at time.Time, id string, used int) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":%q,"primary":{"used_percent":%d,"window_minutes":10080,"resets_at":%d}}}}`, at.Format(time.RFC3339Nano), id, used, at.Add(24*time.Hour).Unix())
}

func TestRecentLimitsAfterToolOutput(t *testing.T) {
	for _, mode := range []string{"huge output", "split", "partial EOF", "invalid windows", "equal timestamp", "no final newline", "newer session started earlier"} {
		t.Run(mode, func(t *testing.T) {
			ownCodexHome(t)
			now := time.Now().UTC().Truncate(time.Second)
			old, current := now.Add(-10*time.Minute), now.Add(-time.Minute)
			first, second := csKidA, csKidB
			if mode == "newer session started earlier" {
				first, second = second, first
			}
			a := writeCodexRollout(t, first, "", "", false)
			b := writeCodexRollout(t, second, "", "", false)
			writeMoreCodex(t, a, usageRecord(old, "codex", 20)+"\n")
			// The fast tail has no usable reading, but the full parser sees 91%.
			record := usageRecord(current, "", 91)
			tail := codexOutput(now.Format(time.RFC3339), "result", strings.Repeat("x", 600<<10)) + "\n" + usageRecord(now, "other", 12) + "\n"
			switch mode {
			case "split":
				tail = strings.Repeat(" ", (256<<10)-len(record)/2) + "\n"
			case "partial EOF":
				tail += `{"type":"event_msg","payload":{"rate_limits":`
			case "invalid windows":
				tail += usageRecord(now, "codex", 101) + "\n"
			case "equal timestamp":
				writeMoreCodex(t, b, usageRecord(current, "codex", 30)+"\n")
			case "no final newline":
				tail = ""
			}
			writeMoreCodex(t, b, strings.TrimSuffix(record+"\n"+tail, "\n"))
			if err := os.Chtimes(a, old, old); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(b, now, now); err != nil {
				t.Fatal(err)
			}
			full, err := ParseCodexFile(b, time.Time{}, 0)
			if err != nil || full == nil || full.CodexLimits == nil || len(full.CodexLimits.Windows) != 1 || *full.CodexLimits.Windows[0].Used != 91 {
				t.Fatalf("bad full parse %v %v", full, err)
			}
			if got := RecentLimits(now); !reflect.DeepEqual(got, full.CodexLimits) {
				t.Errorf("bounded %v, full %v", got.Lines(now), full.CodexLimits.Lines(now))
			}
		})
	}
}

type countedTail struct {
	*strings.Reader
	bytes int
	next  int64
}

func (r *countedTail) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) != r.next {
		panic("non-contiguous limits read")
	}
	r.next = off
	r.bytes += len(p)
	return r.Reader.ReadAt(p, off)
}

func TestLimitScanBoundariesAndBudget(t *testing.T) {
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	record := usageRecord(at, "codex", 91)
	read := func(s *limitScan, data string) (*CodexLimits, int, bool) {
		r := &countedTail{Reader: strings.NewReader(data), next: int64(len(data))}
		limits, ok := s.read(r, r.next)
		return limits, r.bytes, ok
	}
	scan := limitScan{left: limitLookback}
	for _, delta := range []int{-1, 0, 1, 2, len(record) / 2, len(record) - 1, len(record), len(record) + 1} {
		tail := strings.Repeat("x", limitBlock-delta)
		data := "earlier\n" + record + "\n" + tail
		got, n, ok := read(&scan, data)
		if !ok || got == nil || len(got.Windows) != 1 || *got.Windows[0].Used != 91 {
			t.Fatalf("split %d %v (%d bytes)", delta, got, n)
		}
	}
	// A partial last line cannot acquire a valid JSON prefix by truncation.
	if got, _, ok := read(&scan, "incomplete"+strings.Repeat("x", 2*limitBlock)+record); got != nil || !ok {
		t.Fatal("parsed a fragment", got)
	}
	scan.left = limitBlock
	huge := strings.Repeat("x", 3*limitBlock)
	for i, want := range []int{2 * limitBlock, limitBlock} {
		if got, n, ok := read(&scan, huge); ok || got != nil || n != want {
			t.Fatalf("file %d got %v after %d bytes ok=%v", i, got, n, ok)
		}
	}
	// A complete record remains available in the first block after the
	// extra budget has gone, including when it ends without a newline.
	if got, n, ok := read(&scan, huge+"\n"+record); !ok || got == nil || n != limitBlock {
		t.Fatalf("fast path %v bytes %d ok=%v", got, n, ok)
	}
	if got, ok := scan.read(strings.NewReader("short"), limitBlock); ok || got != nil {
		t.Fatal("short read was complete")
	}
}

func TestRecentLimitsUnreadNewerHistory(t *testing.T) {
	ownCodexHome(t)
	now := time.Now().UTC().Truncate(time.Second)
	a, b := writeCodexRollout(t, csKidA, "", "", false), writeCodexRollout(t, csKidB, "", "", false)
	writeMoreCodex(t, a, usageRecord(now.Add(-time.Minute), "codex", 20)+"\n")
	writeMoreCodex(t, b, usageRecord(now, "codex", 91)+"\n")
	if err := os.Truncate(b, limitLookback+2*limitBlock); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(b, now, now); err != nil {
		t.Fatal(err)
	}
	if got := RecentLimits(now); got != nil {
		t.Fatalf("older reading looked current: %+v", got)
	}
	then := now.Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(b, then, then); err != nil {
		t.Fatal(err)
	}
	if got := RecentLimits(now); got == nil || *got.Windows[0].Used != 20 {
		t.Fatalf("old files exhausted lookback: %v", got)
	}
}
