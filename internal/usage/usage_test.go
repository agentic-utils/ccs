package usage

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

var noon = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

// fresh gives the test no transcripts and no record, with the time at noon.
func fresh(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	projects, codex, agy, rec, now := transcript.GetProjectsDir, transcript.CodexHome, transcript.AgyHome, Dir, timeNow
	pointAt(dir)
	timeNow = func() time.Time { return noon }
	t.Cleanup(func() {
		transcript.GetProjectsDir, transcript.CodexHome, transcript.AgyHome, Dir, timeNow = projects, codex, agy, rec, now
	})
	return filepath.Join(dir, "projects", "-work-shop")
}

func write(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
	info, _ := f.Stat() // a time of its own even when two writes share a tick
	if err := os.Chtimes(path, noon, timeNow().Add(time.Duration(info.Size())*time.Microsecond)); err != nil {
		t.Fatal(err)
	}
}

// said is one of Claude's lines: 1M tokens re-read at $0.4, out tokens written.
func said(id string, at time.Time, read, out int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"requestId":"r","message":{"id":%q,"model":"claude-opus-5-6","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":0,"cache_read_input_tokens":%d,"cache_creation_input_tokens":0,"output_tokens":%d}}}`, at.Format(time.RFC3339), id, read, out)
}

func resent(id string, at time.Time, wrote int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":"claude-opus-5-6","usage":{"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d},"output_tokens":0}}}`, at.Format(time.RFC3339), id, wrote, wrote)
}

func typed(text string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"2026-11-18T09:00:00Z","cwd":"/work/shop","origin":{"kind":"human"},"message":{"role":"user","content":%q}}`, text)
}

func notice(text string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"2026-11-18T09:00:00Z","isMeta":true,"origin":{"kind":"channel"},"message":{"role":"user","content":%q}}`, text)
}

func read(t *testing.T, accounts map[string]string) (ReadResult, Record) {
	t.Helper()
	r, err := Read(func() map[string]string { return accounts }, nil)
	if err != nil || r.Busy {
		t.Fatalf("Read: %+v, %v", r, err)
	}
	rec, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return r, rec
}

func total(rows []Row, keep func(Row) bool) Sums {
	var s Sums
	for _, r := range rows {
		if keep == nil || keep(r) {
			s.Add(r.Sums)
		}
	}
	return s
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

// A reply is many lines with one id, the early ones with part of its output,
// and a read can end between them.
func TestReplyCountsOnceWithItsWholeOutput(t *testing.T) {
	dir := fresh(t)
	path := filepath.Join(dir, "a.jsonl")
	at := noon.Add(-time.Hour)
	write(t, path, typed("fix the till"), said("m1", at, 1_000_000, 3), said("m1", at, 1_000_000, 50_000))
	_, rec := read(t, nil)
	near(t, "first read", total(rec.Rows, nil).Cost, 0.4+1)
	write(t, path, said("m1", at, 1_000_000, 100_000))
	_, rec = read(t, nil)
	s := total(rec.Rows, nil)
	near(t, "the rest of its output", s.Cost, 0.4+2)
	if s.Replies != 1 || s.Turns != 1 {
		t.Errorf("%d replies in %d turns, want 1 in 1", s.Replies, s.Turns)
	}
	write(t, path, said("m1", at, 1_000_000, 125_000), said("m1", at, 1_000_000, 150_000), said("m2", at, 1_000_000, 0))
	_, rec = read(t, nil)
	near(t, "more of it, then another", total(rec.Rows, nil).Cost, 0.4+3+0.4)
	if r, again := read(t, nil); r.Files != 0 || total(again.Rows, nil) != total(rec.Rows, nil) {
		t.Errorf("a read with nothing new changed something: %+v", r)
	}
}

// Branches and forked subagents copy earlier replies, mostly unmarked.
func TestCopiedRepliesCountOnce(t *testing.T) {
	dir := fresh(t)
	at := noon.Add(-2 * time.Hour)
	write(t, filepath.Join(dir, "a.jsonl"), typed("one"), said("m1", at, 1_000_000, 0), said("m2", at, 1_000_000, 0))
	write(t, filepath.Join(dir, "a", "subagents", "agent-x.jsonl"), said("m1", at, 1_000_000, 0), said("s1", at, 1_000_000, 0))
	_, rec := read(t, nil)
	near(t, "with a forked subagent", total(rec.Rows, nil).Cost, 1.2)
	near(t, "the subagent's own", total(rec.Rows, func(r Row) bool { return r.Sub }).Cost, 0.4)
	for _, r := range rec.Rows {
		if r.Session != "a" {
			t.Errorf("a subagent's use is its session's, not %q's", r.Session)
		}
	}
	// A branch made later, seen by a later read.
	write(t, filepath.Join(dir, "b.jsonl"), typed("one"), said("m1", at, 1_000_000, 0), said("m2", at, 1_000_000, 0), said("m3", noon, 1_000_000, 0))
	_, rec = read(t, nil)
	near(t, "the branch's own", total(rec.Rows, func(r Row) bool { return r.Session == "b" }).Cost, 0.4)
	near(t, "in all", total(rec.Rows, nil).Cost, 1.6)
}

func TestWhatMadeItExpensive(t *testing.T) {
	dir := fresh(t)
	write(t, filepath.Join(dir, "a.jsonl"),
		typed("start"), said("m1", noon.Add(-4*time.Hour), 1_000_000, 0),
		notice("a check passed"), resent("m2", noon.Add(-2*time.Hour), 200_000), // two hours idle
		said("m3", noon.Add(-2*time.Hour), 1_000_000, 0),
		typed("thanks"), resent("m4", noon.Add(-110*time.Minute), 200_000), // ten minutes: not idling
	)
	_, rec := read(t, nil)
	s := total(rec.Rows, nil)
	near(t, "sent again after idling", s.Resent, 1.6)
	if s.Resends != 1 {
		t.Errorf("%d times, want 1", s.Resends)
	}
	near(t, "in the notice's turn", total(rec.Rows, func(r Row) bool { return r.Notice }).Cost, 1.6+0.4)
}

// The account is known only for replies made while ccs was looking.
func TestAccountOnlyWhenSeenAtTheTime(t *testing.T) {
	dir := fresh(t)
	path := filepath.Join(dir, "a.jsonl")
	write(t, path, said("m1", noon.Add(-time.Hour), 1_000_000, 0), said("m2", noon.Add(-time.Minute), 1_000_000, 0))
	read(t, map[string]string{"a": "first"})
	timeNow = func() time.Time { return noon.Add(20 * time.Minute) }
	write(t, path, said("m3", noon.Add(19*time.Minute), 1_000_000, 0))
	_, rec := read(t, map[string]string{"a": "second"})
	got := map[string]int{}
	for _, r := range rec.Rows {
		got[r.Account] += r.Replies
	}
	if got[""] != 1 || got["first"] != 1 || got["second"] != 1 {
		t.Errorf("replies by account: %v", got)
	}
}

func TestOldUseGoesAndHoursMerge(t *testing.T) {
	dir := fresh(t)
	path := filepath.Join(dir, "a.jsonl")
	day := noon.Add(-24 * time.Hour)
	write(t, path, said("old", noon.Add(-Keep-time.Hour), 1_000_000, 0),
		said("m1", day, 1_000_000, 0), said("m2", day.Add(20*time.Minute), 1_000_000, 0), said("m3", noon.Add(-30*time.Minute), 1_000_000, 0), said("m4", noon, 1_000_000, 0))
	_, rec := read(t, nil)
	if len(rec.Rows) != 3 || total(rec.Rows, nil).Replies != 4 {
		t.Errorf("want yesterday's hour as one row and today's two apart: %+v", rec.Rows)
	}
	timeNow = func() time.Time { return noon.Add(Keep + 2*time.Hour) }
	write(t, path, said("m5", noon.Add(Keep), 1_000_000, 0))
	_, rec = read(t, nil)
	if n := total(rec.Rows, nil).Replies; n != 1 {
		t.Errorf("%d replies kept two weeks on, want only the new one", n)
	}
	if fi, err := os.Stat(seenPath()); err != nil || fi.Size() != seenSize {
		t.Errorf("the ids kept: %v, %v", fi, err)
	}
}

// A last line still being written is left for the next read, a pruned file
// is read again without counting twice, and a damaged record is made again.
func TestReadsCarryOn(t *testing.T) {
	dir := fresh(t)
	path := filepath.Join(dir, "a.jsonl")
	l1, l2 := said("m1", noon, 1_000_000, 0), said("m2", noon, 1_000_000, 0)
	write(t, path, `{"type":"custom-title","customTitle":"till-fixes","sessionId":"a"}`, l1, l2[:40])
	os.Truncate(path, int64(len(l1)+40+len(`{"type":"custom-title","customTitle":"till-fixes","sessionId":"a"}`)+2))
	_, rec := read(t, nil)
	if total(rec.Rows, nil).Replies != 1 || rec.Names["a"].Name != "till-fixes" {
		t.Fatalf("half a line: %+v %+v", rec.Rows, rec.Names)
	}
	os.Remove(path)
	write(t, path, l1, l2)
	_, rec = read(t, nil)
	if total(rec.Rows, nil).Replies != 2 || rec.Names["a"].Name != "till-fixes" {
		t.Errorf("a rewritten file: %+v %+v", rec.Rows, rec.Names)
	}
	os.WriteFile(recordPath(), []byte(`{"version":1,"rows":[{`), 0o600)
	_, rec = read(t, nil)
	if total(rec.Rows, nil).Replies != 2 {
		t.Errorf("after damage: %+v", rec.Rows)
	}
}

func TestPrices(t *testing.T) {
	for model, want := range map[string]float64{
		"claude-opus-5-6": 4, "claude-opus-5": 5, "claude-opus-4-8": 5, "claude-sonnet-5-6": 2, "claude-sonnet-4-6": 3,
		"claude-haiku-4-5-20251001": 1, "claude-fable-5-2": 8, "claude-fable-5-1": 10, "claude-unheard-of-9": 4,
	} {
		in, _, _, _ := tokens{Input: 1_000_000}.cost(model)
		near(t, model, in, want)
	}
	in, _, _, _ := tokens{Input: 100_000}.cost("claude-haiku-5-5")
	near(t, "a short prompt", in, 0.01)
	in, _, _, _ = tokens{Input: 200_000}.cost("claude-haiku-5-5")
	near(t, "a long prompt", in, 0.1)
}

func TestReadingsKeepWhatMoved(t *testing.T) {
	fresh(t)
	week := noon.Add(48 * time.Hour)
	note := func(at time.Duration, account string, pct float64) {
		t.Helper()
		if err := NoteReading(Reading{At: noon.Add(at), Account: account, Week: Limit{Percent: pct, Resets: week.Add(at / 1000)}}); err != nil {
			t.Fatal(err)
		}
	}
	note(0, "a", 10)
	note(time.Minute, "a", 10) // nothing new
	note(2*time.Minute, "b", 70)
	note(3*time.Minute, "a", 11)
	note(40*time.Minute, "a", 11) // still so, half an hour on
	if got := Readings("a"); len(got) != 3 || got[2].Week.Percent != 11 {
		t.Errorf("a's readings: %+v", got)
	}
	if got := Readings("b"); len(got) != 1 {
		t.Errorf("b's readings: %+v", got)
	}
	note(Keep+time.Hour, "a", 5)
	if got := Readings("a"); len(got) != 1 {
		t.Errorf("old readings stay: %+v", got)
	}
}

func TestReadingKeepsMeasuredZero(t *testing.T) {
	fresh(t)
	r := Reading{At: noon, Account: "a", Week: Limit{Percent: 30}}
	if err := NoteReading(r); err != nil {
		t.Fatal(err)
	}
	r.At = noon.Add(time.Minute)
	r.Session.Measured = true
	if err := NoteReading(r); err != nil {
		t.Fatal(err)
	}
	got := Readings("a")
	if len(got) != 2 || got[0].Session.Known() || !got[1].Session.Known() || !got[0].Week.Known() {
		t.Errorf("readings: %+v", got)
	}
}
