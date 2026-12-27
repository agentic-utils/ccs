package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// OriginalKeep is how long the bin keeps the original of a conversation that
// was shrunk, and OriginalsMax how much of them in all: they run to hundreds
// of MB each, and shrinking is there to free the space.
const OriginalKeep = 3 * 24 * time.Hour

var OriginalsMax int64 = 2 << 30 // a var for tests

// ErrNothingToShrink: the file has nothing in it that shrinking drops.
var ErrNothingToShrink = errors.New("there is nothing in it to drop")

// ShrinkConversation prunes conv's transcript and keeps the original in the
// bin, as a second link to the same file: nothing is copied, and the original
// has its place until the shrunk file takes it in one step.
func ShrinkConversation(conv Conversation, clock func() time.Time, checkClosed func(string) error) (e BinEntry, err error) {
	opts := PruneOpts{DropSnapshots: true, StripToolResults: true, CheckClosed: checkClosed}
	_, err = pruneFile(conv.FilePath, true, opts, func(st pruneStats, shrunk os.FileInfo) (func() error, error) {
		if st.BytesOut >= st.BytesIn {
			return nil, ErrNothingToShrink
		}
		// Order originals by when the swap commits. A slower shrink may
		// have started before a different original entered the bin.
		now := clock()
		dir := BinDir()
		made := BinEntry{SessionID: conv.SessionID, Topic: ShortTopic(conv), Cwd: conv.Cwd, Size: st.BytesIn, Deleted: now,
			Parts:  []BinPart{{"transcript-0", conv.FilePath}},
			Shrunk: &FileStamp{shrunk.Size(), shrunk.ModTime()},
			Dir:    filepath.Join(dir, now.UTC().Format("20060102T150405.000000000")+"-"+safeID(conv.SessionID))}
		if err := os.Mkdir(made.Dir, 0o700); err != nil {
			return nil, err
		}
		e = made
		meta, err := json.Marshal(e)
		if err == nil {
			err = os.WriteFile(filepath.Join(e.Dir, "meta.json"), meta, 0o600)
		}
		if err == nil {
			err = os.Link(conv.FilePath, filepath.Join(e.Dir, "transcript-0"))
		}
		return func() error { return os.RemoveAll(made.Dir) }, err
	})
	if err != nil {
		return BinEntry{}, err
	}
	return e, nil
}

// unshrink puts the original back in the place of the shrunk file, only while
// that file is as shrinking left it: anything said since would be lost.
func (e BinEntry) unshrink(checkClosed func(string) error) error {
	return withBin(func(string) error {
		if len(e.Parts) != 1 || !e.has(e.Parts[0]) {
			return ErrNotInBin
		}
		p := e.Parts[0]
		if checkClosed != nil {
			if err := checkClosed(e.SessionID); err != nil {
				return err
			}
		}
		info, err := os.Lstat(p.From)
		if err != nil {
			return fmt.Errorf("the conversation isn't where it was: %w", err)
		}
		if info.Size() != e.Shrunk.Size || !info.ModTime().Equal(e.Shrunk.ModTime) {
			return errors.New("it has been used since, and the original lacks what was said")
		}
		if err := os.Rename(filepath.Join(e.Dir, p.Name), p.From); err != nil {
			return err
		}
		return os.RemoveAll(e.Dir)
	})
}
