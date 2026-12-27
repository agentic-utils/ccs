package transcript

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	e, err := ShrinkConversation(conv, time.Now, nil)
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
	RunBin(nil, strings.NewReader(""), &out, &out, time.Now(), nil)
	if !strings.Contains(out.String(), "original from before it was shrunk") {
		t.Errorf("ccs bin says which it is: %q", out.String())
	}
	if err := in[0].Restore(nil); err != nil {
		t.Fatal(err)
	}
	if read(conv.FilePath) != body || has(e.Dir) {
		t.Error("the original is back, and out of the bin")
	}
}

func TestUnshrinkRefusedOnceUsedSince(t *testing.T) {
	conv, _ := binFixture(t)
	fat(t, conv)
	e, err := ShrinkConversation(conv, time.Now, nil)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(conv.FilePath, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","message":{"content":"later"}}` + "\n")
	f.Close()
	if err := e.Restore(nil); err == nil || !strings.Contains(err.Error(), "used since") {
		t.Errorf("what was said since would be lost: %v", err)
	}
	if !strings.Contains(read(conv.FilePath), "later") {
		t.Error("it was lost")
	}
	os.Remove(conv.FilePath)
	if err := e.Restore(nil); err == nil {
		t.Error("nor does it bring back a conversation that has gone")
	}
}

func TestShrinkLeavesAloneWhatItCantShrink(t *testing.T) {
	conv, _ := binFixture(t)
	os.WriteFile(conv.FilePath, []byte(`{"type":"user","message":{"content":"keep"}}`+"\n"), 0o600)
	before, _ := os.Stat(conv.FilePath)
	if _, err := ShrinkConversation(conv, time.Now, nil); !errors.Is(err, ErrNothingToShrink) {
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
	_, err := pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) (func() error, error) {
		f, _ := os.OpenFile(conv.FilePath, os.O_APPEND|os.O_WRONLY, 0)
		defer f.Close()
		_, err := f.WriteString("late\n")
		return nil, err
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
		if _, err := ShrinkConversation(conv, func() time.Time { return at }, nil); err != nil {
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
	_, err := pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) (func() error, error) {
		// A second writer starts its own output before the first replaces the file.
		return nil, os.WriteFile(legacy, nil, 0600)
	})
	if err != nil || read(conv.FilePath) != strings.SplitN(body, "\n", 2)[0]+"\n" || !has(legacy) {
		t.Errorf("shared output replaced the dialogue or was removed, err %v, got %q", err, read(conv.FilePath))
	}
}

func TestPruneRefusesAnEditOfTheSameSize(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	changed := strings.Replace(body, "keep", "edit", 1)
	_, err := pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) (func() error, error) {
		if err := os.WriteFile(conv.FilePath, []byte(changed), 0600); err != nil {
			return nil, err
		}
		future := time.Now().Add(time.Minute)
		return nil, os.Chtimes(conv.FilePath, future, future)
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
			_, err := ShrinkConversation(conv, func() time.Time { return now.Add(time.Duration(i)) }, nil)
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
	if err := entries[0].Restore(nil); err != nil || read(conv.FilePath) != body {
		t.Fatalf("did not restore intact original: %v", err)
	}
}

func TestSweepDoesNotDeleteOnlyRemainingOriginal(t *testing.T) {
	a, _ := binFixture(t)
	oldMax := OriginalsMax
	OriginalsMax = 10
	t.Cleanup(func() { OriginalsMax = oldMax })
	now := time.Now()
	fat(t, a)
	first, err := ShrinkConversation(a, func() time.Time { return now.Add(-time.Minute) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b.FilePath, b.SessionID = filepath.Join(filepath.Dir(a.FilePath), "s2.jsonl"), "s2"
	fat(t, b)
	last, err := ShrinkConversation(b, func() time.Time { return now }, nil)
	if err != nil {
		t.Fatal(err)
	}
	// If the sweep releases the lock between listing and deciding what
	// to erase, restore the newest entry in that gap.
	originalDir := BinDir
	calls := 0
	BinDir = func() string {
		calls++
		if calls == 2 {
			if err := last.Restore(nil); err != nil {
				t.Fatal(err)
			}
		}
		return originalDir()
	}
	SweepBin(now)
	BinDir = originalDir
	if !has(last.Dir) && !has(first.Dir) {
		t.Error("stale rotation discarded the only remaining original")
	}
	if calls != 1 {
		t.Errorf("sweep acquired %d snapshots", calls)
	}
}

func TestPruneLeavesStaleSourceOutOfBin(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	original, err := os.Open(conv.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	was, _ := original.Stat()
	fat(t, conv) // same bytes, a newly selected file
	tmp := conv.FilePath + ".tmp"
	if err := os.WriteFile(tmp, []byte("smaller"), 0600); err != nil {
		t.Fatal(err)
	}
	offered := false
	err = swapIn(was, pruneStats{BytesIn: int64(len(body))}, tmp, conv.FilePath, func(pruneStats, os.FileInfo) (func() error, error) { offered = true; return nil, nil }, nil)
	if err == nil || offered || read(conv.FilePath) != body {
		t.Errorf("stale replacement reached backup: %v, err=%v", offered, err)
	}
}

func TestPruneReportsOnlyRealSavings(t *testing.T) {
	conv, _ := binFixture(t)
	// JSON escaping costs more than removing this field saves.
	line := `{"type":"user","message":{"content":"<<<<<<<<<<"},"toolUseResult":"ok"}` + "\n"
	if err := os.WriteFile(conv.FilePath, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(conv.FilePath)
	for _, write := range []bool{false, true} {
		st, err := PruneFile(conv.FilePath, write, PruneOpts{StripToolResults: true})
		after, _ := os.Stat(conv.FilePath)
		if err != nil || st.BytesOut != int64(len(line)) || st.BytesIn != st.BytesOut || !os.SameFile(before, after) || read(conv.FilePath) != line {
			t.Errorf("apply=%v: no change, got %+v, %v", write, st, err)
		}
	}
}

func TestFailedShrinkRollsBackBeforeUnlock(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	fail := errors.New("writer opened")
	now := time.Now()
	inside := func() {
		lock, err := os.OpenFile(filepath.Join(BinDir(), ".lock"), os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("no lock: %v", err)
		}
	}
	// The clock is read once this writer has the lock. The new entry
	// exists at the last check and must be removed if the check fails.
	e, err := ShrinkConversation(conv, func() time.Time { inside(); return now }, func(id string) error {
		inside()
		entries, err := Bin()
		if err != nil || len(entries) != 1 || !entries[0].Deleted.Equal(now) || id != conv.SessionID {
			t.Fatalf("check ran at wrong time %q %v %v", id, entries, err)
		}
		return fail
	})
	if !errors.Is(err, fail) || e.Dir != "" || read(conv.FilePath) != body {
		t.Fatalf("refusal: %+v, %v", e, err)
	}
	if entries, err := Bin(); err != nil || len(entries) != 0 {
		t.Errorf("failed backup still visible: %v, %v", entries, err)
	}
	rolledBack := false
	_, err = pruneFile(conv.FilePath, true, PruneOpts{DropSnapshots: true}, func(pruneStats, os.FileInfo) (func() error, error) {
		return func() error { inside(); rolledBack = true; return nil }, fail
	})
	if !errors.Is(err, fail) || !rolledBack {
		t.Fatalf("partial backup: rolled back %v, err %v", rolledBack, err)
	}
}

func TestPruneChecksSubagentWriterOnlyForReplacement(t *testing.T) {
	conv, root := binFixture(t)
	conv.FilePath = filepath.Join(root, "-a", conv.SessionID, "subagents", "x.jsonl")
	body := fat(t, conv)
	calls := 0
	held := errors.New("still open")
	opts := PruneOpts{DropSnapshots: true, CheckClosed: func(id string) error {
		calls++
		if id != conv.SessionID {
			t.Errorf("checked %q, want %q", id, conv.SessionID)
		}
		return held
	}}
	if _, err := PruneFile(conv.FilePath, false, opts); err != nil || calls != 0 {
		t.Fatal("dry run checked for a writer")
	}
	if _, err := PruneFile(conv.FilePath, true, opts); !errors.Is(err, held) || calls != 1 || read(conv.FilePath) != body {
		t.Fatalf("refusal %v, checks %d", err, calls)
	}
	opts.DropSnapshots = false
	if _, err := PruneFile(conv.FilePath, true, opts); err != nil || calls != 1 {
		t.Fatal("checked for a writer without a change")
	}
}

func TestRunBinRechecksBeforeReplacement(t *testing.T) {
	conv, _ := binFixture(t)
	body := fat(t, conv)
	e, err := ShrinkConversation(conv, time.Now, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	guard := func(id string) error {
		if id != conv.SessionID {
			t.Fatalf("guard called with %q", id)
		}
		return errors.New("still open")
	}
	run := func() int {
		out.Reset()
		return RunBin([]string{"restore", conv.SessionID}, strings.NewReader(""), &out, &out, time.Now(), guard)
	}
	if run() != 1 || !strings.Contains(out.String(), "still open") || read(conv.FilePath) == body || !has(e.Dir) {
		t.Fatalf("failed restore lost the entry: %s", out.String())
	}
	guard = func(string) error { return nil }
	if run() != 0 || read(conv.FilePath) != body || has(e.Dir) {
		t.Fatalf("couldn't retry: %s", out.String())
	}
}
