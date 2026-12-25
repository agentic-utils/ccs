package transcript

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fat makes conv's transcript one that shrinks: a line of dialogue and a
// rewind snapshot. It returns what is in it.
func fat(t *testing.T, conv Conversation) string {
	t.Helper()
	body := `{"type":"user","message":{"content":"keep"},"uuid":"u1"}` + "\n" +
		`{"type":"file-history-snapshot","snapshot":{"data":"` + strings.Repeat("x", 4000) + `"}}` + "\n"
	os.Remove(conv.FilePath)
	if err := os.WriteFile(conv.FilePath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return body
}

func read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func TestShrinkKeepsTheOriginalAndPutsItBack(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	e, err := ShrinkConversation(conv, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := read(conv.FilePath); len(got) >= len(body) || !strings.Contains(got, "keep") {
		t.Errorf("shrunk to %q", got)
	}
	if info, _ := os.Stat(conv.FilePath); info.Mode().Perm() != 0o600 {
		t.Errorf("a private transcript stays private: %v", info.Mode())
	}
	in, _ := Bin()
	if len(in) != 1 || in[0].Shrunk == nil || read(filepath.Join(e.Dir, "transcript-0")) != body {
		t.Fatalf("the original is in the bin: %+v", in)
	}
	var out bytes.Buffer
	RunBin(nil, strings.NewReader(""), &out, &out, time.Now())
	if !strings.Contains(out.String(), "original from before it was shrunk") {
		t.Errorf("ccs bin says which it is: %q", out.String())
	}
	if err := in[0].Restore(); err != nil {
		t.Fatal(err)
	}
	if read(conv.FilePath) != body || has(e.Dir) {
		t.Error("the original is back, and out of the bin")
	}
}

func TestUnshrinkRefusedOnceUsedSince(t *testing.T) {
	conv, _ := binFixture(t)
	fat(t, conv)
	e, err := ShrinkConversation(conv, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(conv.FilePath, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","message":{"content":"later"}}` + "\n")
	f.Close()
	if err := e.Restore(); err == nil || !strings.Contains(err.Error(), "used since") {
		t.Errorf("what was said since would be lost: %v", err)
	}
	if !strings.Contains(read(conv.FilePath), "later") {
		t.Error("it was lost")
	}
	os.Remove(conv.FilePath)
	if err := e.Restore(); err == nil {
		t.Error("nor does it bring back a conversation that has gone")
	}
}

func TestShrinkLeavesAloneWhatItCantShrink(t *testing.T) {
	conv, _ := binFixture(t)
	os.WriteFile(conv.FilePath, []byte(`{"type":"user","message":{"content":"keep"}}`+"\n"), 0o600)
	before, _ := os.Stat(conv.FilePath)
	if _, err := ShrinkConversation(conv, time.Now()); !errors.Is(err, ErrNothingToShrink) {
		t.Errorf("nothing to drop: %v", err)
	}
	after, _ := os.Stat(conv.FilePath)
	if !os.SameFile(before, after) || has(conv.FilePath+".pruned") {
		t.Error("the file isn't touched, and nothing is left beside it")
	}
	if in, _ := Bin(); len(in) != 0 {
		t.Errorf("nor is anything in the bin: %+v", in)
	}
}

// A line written while the file is being shrunk is never lost.
func TestShrinkGivesUpWhenItIsWrittenTo(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	_, err := pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) error {
		f, _ := os.OpenFile(conv.FilePath, os.O_APPEND|os.O_WRONLY, 0)
		defer f.Close()
		_, err := f.WriteString("late\n")
		return err
	})
	if err == nil || read(conv.FilePath) != body+"late\n" || has(conv.FilePath+".pruned") {
		t.Errorf("%v, now %d bytes", err, len(read(conv.FilePath)))
	}
}

func TestSweepKeepsOriginalsForDaysAndToASize(t *testing.T) {
	conv, _ := binFixture(t)
	old := OriginalsMax
	t.Cleanup(func() { OriginalsMax = old })
	now := time.Now()
	shrink := func(at time.Time) {
		t.Helper()
		fat(t, conv)
		if _, err := ShrinkConversation(conv, at); err != nil {
			t.Fatal(err)
		}
	}
	shrink(now.Add(-4 * 24 * time.Hour))
	shrink(now.Add(-2 * time.Hour))
	shrink(now.Add(-time.Hour))
	SweepBin(now)
	if in, _ := Bin(); len(in) != 2 {
		t.Errorf("the one from 4 days ago goes: %d left", len(in))
	}
	OriginalsMax = 10
	SweepBin(now)
	if in, _ := Bin(); len(in) != 1 || !in[0].Deleted.Equal(now.Add(-time.Hour)) {
		t.Errorf("past the limit only the latest stays: %+v", in)
	}
}
