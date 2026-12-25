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
func ShrinkConversation(conv Conversation, now time.Time) (e BinEntry, err error) {
	err = withBin(func(string) error { return nil }) // the folder; the lock isn't held while the file is read
	if err != nil {
		return e, err
	}
	opts := PruneOpts{DropSnapshots: true, StripToolResults: true}
	_, err = pruneFile(conv.FilePath, true, opts, func(st pruneStats, shrunk os.FileInfo) error {
		if st.BytesOut >= st.BytesIn {
			return ErrNothingToShrink
		}
		return withBin(func(dir string) error {
			made := BinEntry{SessionID: conv.SessionID, Topic: ShortTopic(conv), Cwd: conv.Cwd, Size: st.BytesIn, Deleted: now,
				Parts:  []BinPart{{"transcript-0", conv.FilePath}},
				Shrunk: &FileStamp{shrunk.Size(), shrunk.ModTime()},
				Dir:    filepath.Join(dir, now.UTC().Format("20060102T150405.000000000")+"-"+safeID(conv.SessionID))}
			if err := os.Mkdir(made.Dir, 0o700); err != nil {
				return err
			}
			e = made
			meta, err := json.Marshal(e)
			if err == nil {
				err = os.WriteFile(filepath.Join(e.Dir, "meta.json"), meta, 0o600)
			}
			if err == nil {
				err = os.Link(conv.FilePath, filepath.Join(e.Dir, "transcript-0"))
			}
			return err
		})
	})
	if err != nil && e.Dir != "" {
		os.RemoveAll(e.Dir) // only ever a second link to a file still in its place
	}
	return e, err
}

// unshrink puts the original back in the place of the shrunk file, only while
// that file is as shrinking left it: anything said since would be lost.
func (e BinEntry) unshrink() error {
	return withBin(func(string) error {
		if len(e.Parts) != 1 || !e.has(e.Parts[0]) {
			return ErrNotInBin
		}
		p := e.Parts[0]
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
