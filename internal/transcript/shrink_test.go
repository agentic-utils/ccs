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

func TestPruneKeepsAnotherWritersOutputSeparate(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	legacy := conv.FilePath + ".pruned"
	_, err := pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) error {
		// A second writer starts its own output before the first replaces the file.
		return os.WriteFile(legacy, nil, 0600)
	})
	if err != nil || read(conv.FilePath) != strings.SplitN(body, "\n", 2)[0]+"\n" || !has(legacy) {
		t.Errorf("shared output replaced the dialogue or was removed, err %v, got %q", err, read(conv.FilePath))
	}
}

func TestPruneRefusesAnEditOfTheSameSize(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	changed := strings.Replace(body, "keep", "edit", 1)
	_, err := pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) error {
		if err := os.WriteFile(conv.FilePath, []byte(changed), 0600); err != nil {
			return err
		}
		future := time.Now().Add(time.Minute)
		return os.Chtimes(conv.FilePath, future, future)
	})
	if err == nil || read(conv.FilePath) != changed {
		t.Errorf("overwrote a concurrent edit: %v", err)
	}
	if names, _ := os.ReadDir(filepath.Dir(conv.FilePath)); len(names) != 2 {
		t.Errorf("temporary file left behind: %v", names)
	}
}

func TestPrunePreservesTheNewestConversation(t *testing.T) {
	conv, root := binFixture(t)
	body := fat(t, conv)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(conv.FilePath, old, old); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(root, "-b", "s1.jsonl")
	hidden := filepath.Join(root, ".moved", "s1.jsonl")
	writeTranscript(t, hidden, body, time.Now())
	files, err := findPrunableFiles(100)
	if err != nil || len(files) != 1 || files[0] != conv.FilePath {
		t.Errorf("unexpected candidates: %v %v", files, err)
	}
	if _, err := PruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}); err != nil {
		t.Fatal(err)
	}
	shrunk, err := os.Stat(conv.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !shrunk.ModTime().Equal(old) || TranscriptPath("s1") != current {
		t.Errorf("shrinking made the old copy current: %v %s", shrunk.ModTime(), TranscriptPath("s1"))
	}
	if _, err := PruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(conv.FilePath)
	if err != nil || !os.SameFile(after, shrunk) {
		t.Fatal("a second prune needlessly replaced the transcript")
	}
}

func TestConcurrentShrinkKeepsOneRestorableOriginal(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	const writers = 8
	start := make(chan struct{})
	results := make(chan error, writers)
	now := time.Now()
	for i := range writers {
		go func() {
			<-start
			_, err := ShrinkConversation(conv, now.Add(time.Duration(i)))
			results <- err
		}()
	}
	close(start)
	successes := 0
	for range writers {
		err := <-results
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrNothingToShrink) && !strings.Contains(err.Error(), "changed meanwhile") {
			t.Errorf("unexpected error %v", err)
		}
	}
	entries, err := Bin()
	if err != nil || len(entries) != 1 || successes != 1 || !strings.Contains(read(conv.FilePath), "keep") {
		t.Fatalf("originals %d, successes %d, err %v", len(entries), successes, err)
	}
	if err := entries[0].Restore(); err != nil || read(conv.FilePath) != body {
		t.Fatalf("did not restore intact original: %v", err)
	}
}
