package sessions

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	"golang.org/x/sys/unix"
)

type Document struct {
	ID, Title, Path  string
	Owner            ListActor
	Created, Missing time.Time
	Unavailable      bool `json:"-"`
}

func documentsPath() string { return filepath.Join(filepath.Dir(ListsPath()), "documents.json") }

func markdown(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".md" || ext == ".markdown"
}

const maxDocuments = 50
const documentLimit = 2 << 20

// Pin each directory before looking up the next component. Only declaration
// follows symlinks. Editor saves by rename are allowed at the resolved path.
func openDocument(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !markdown(path) {
		return nil, errors.New("expected an absolute Markdown path")
	}
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
	fd, err := unix.Open("/", flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(path[1:], "/")
	for i, p := range parts {
		f := flags
		if i < len(parts)-1 {
			f |= unix.O_DIRECTORY
		}
		next, e := unix.Openat(fd, p, f, 0)
		unix.Close(fd)
		if e != nil {
			return nil, e
		}
		fd = next
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size > documentLimit {
		unix.Close(fd)
		return nil, errors.New("expected a regular file up to 2 MiB without hard links")
	}
	return os.NewFile(uintptr(fd), path), nil
}

func readDocuments() ([]Document, error) {
	var ds []Document
	err := state.ReadRecord(documentsPath(), &ds)
	return ds, err
}

// ReadDocument never takes a path from a browser.
func ReadDocument(id string) (Document, []byte, error) {
	ds, err := readDocuments()
	if err != nil {
		return Document{}, nil, err
	}
	for _, d := range ds {
		if d.ID != id {
			continue
		}
		b, err := readMarkdown(d.Path)
		return d, b, err
	}
	return Document{}, nil, os.ErrNotExist
}

func readMarkdown(path string) ([]byte, error) {
	f, err := openDocument(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, documentLimit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > documentLimit || !utf8.Valid(b) {
		return nil, errors.New("expected UTF-8 Markdown up to 2 MiB")
	}
	return b, nil
}

func changeDocuments(fn func([]Document) ([]Document, bool, error)) error {
	path := documentsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	unlock, err := state.LockRecord(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	ds, err := readDocuments()
	if err != nil {
		return err
	}
	ds, changed, err := fn(ds)
	if err != nil || !changed {
		return err
	}
	return state.SaveRecord(path, ds)
}

func AddDocument(owner ListActor, path, title string) (Document, error) {
	title = strings.TrimSpace(transcript.CleanText(title))
	if title == "" || strings.ContainsAny(title, "\n\t") || utf8.RuneCountInString(title) > 120 {
		return Document{}, errors.New("give a one-line title up to 120 characters")
	}
	if !filepath.IsAbs(path) || !markdown(path) {
		return Document{}, errors.New("give an absolute .md or .markdown path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Document{}, err
	}
	if !utf8.ValidString(resolved) || transcript.CleanText(resolved) != resolved || strings.ContainsAny(resolved, "\n\t") {
		return Document{}, errors.New("invalid path")
	}
	if _, err := readMarkdown(resolved); err != nil {
		return Document{}, err
	}
	d := Document{ID: rand.Text(), Owner: owner, Title: title, Path: resolved, Created: time.Now()}
	x := newIdentities(LoadParents())
	err = changeDocuments(func(ds []Document) ([]Document, bool, error) {
		count := 0
		for i, old := range ds {
			if !x.same(owner, old.Owner) {
				continue
			}
			if old.Path == resolved {
				d.ID = old.ID
				ds = slices.Delete(ds, i, i+1)
				break
			}
			count++
		}
		if count >= maxDocuments {
			return ds, false, errors.New("50 documents per session, drop one with document_drop first")
		}
		return append([]Document{d}, ds...), true, nil
	})
	return d, err
}

func DropDocument(owner ListActor, id string) error {
	x := newIdentities(LoadParents())
	return changeDocuments(func(ds []Document) ([]Document, bool, error) {
		for i, d := range ds {
			if d.ID == id && x.same(owner, d.Owner) {
				return slices.Delete(ds, i, i+1), true, nil
			}
		}
		return ds, false, errors.New("no such document in this session")
	})
}

// CheckDocuments records the first observed absence. Access errors and
// unsafe replacements disable opening but aren't evidence of deletion.
func CheckDocuments(now time.Time) ([]Document, error) {
	ds, err := readDocuments()
	if err != nil {
		return nil, err
	}
	// File I/O can stall on a remote volume. Only merge observed changes
	// under the lock, and only into declarations that still match the scan.
	changes := map[Document]time.Time{}
	var out []Document
	for _, old := range ds {
		d := old
		f, e := openDocument(d.Path)
		if e == nil {
			f.Close()
		}
		d.Unavailable = e != nil
		if errors.Is(e, os.ErrNotExist) {
			if d.Missing.IsZero() {
				d.Missing = now
			}
			if now.Sub(d.Missing) >= 30*24*time.Hour {
				changes[old] = d.Missing
				continue
			}
		} else {
			d.Missing = time.Time{}
		}
		if d.Missing != old.Missing {
			changes[old] = d.Missing
		}
		out = append(out, d)
	}
	if len(changes) == 0 {
		return out, nil
	}
	return out, mergeDocumentChecks(changes)
}

// A matching, unchanged missing timestamp means the grace period expired.
// A concurrent add, drop, rename or recovery takes precedence.
func mergeDocumentChecks(changes map[Document]time.Time) error {
	return changeDocuments(func(ds []Document) ([]Document, bool, error) {
		kept := ds[:0]
		changed := false
		for _, d := range ds {
			if missing, ok := changes[d]; ok {
				changed = true
				if missing == d.Missing {
					continue
				}
				d.Missing = missing
			}
			kept = append(kept, d)
		}
		return kept, changed, nil
	})
}

func DocumentsOf(ds []Document, owner ListActor, p ParentsFile) []Document {
	if owner.ID == "" {
		return nil
	}
	x := newIdentities(p)
	var out []Document
	for _, d := range ds {
		if x.same(owner, d.Owner) {
			out = append(out, d)
		}
	}
	return out
}
