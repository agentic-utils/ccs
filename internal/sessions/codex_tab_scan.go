package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// codexTabScan belongs to one process listing. Multiple tabs can consider
// the same file, but the next listing must see a new turn or a new fork.
type codexTabScan struct {
	paths []string // newest name first, as returned by CodexRollouts
	files []tabFile
}

type tabFile struct {
	checked bool
	mod     time.Time
	statOK  bool
	meta    *tabMeta
}

type tabMeta struct {
	id, cwd, timestamp string
	roots              []string
}

// Explicit resumes need no stats or metadata to identify their thread.
func (s *codexTabScan) file(i int) *tabFile {
	if s.files == nil {
		s.files = make([]tabFile, len(s.paths))
	}
	f := &s.files[i]
	if !f.checked {
		f.checked = true
		if info, err := os.Stat(s.paths[i]); err == nil {
			f.mod, f.statOK = info.ModTime(), true
		}
	}
	return f
}

// Read the first record only if the start time admits this file. An empty
// result also sticks for the scan, including for non-interactive threads.
func (f *tabFile) identity(path string) *tabMeta {
	if f.meta == nil {
		f.meta = &tabMeta{}
		if m, ok := transcript.ReadCodexMeta(path); ok && m.CanIdentifyTab() {
			*f.meta = tabMeta{id: m.ID, cwd: m.Cwd, timestamp: m.Timestamp, roots: m.Roots}
		}
	}
	return f.meta
}

// Match CodexRollout's rollout-*-<thread>.jsonl without walking the date
// folders again for every tab. The first match has the newest name.
func (s *codexTabScan) path(thread string) string {
	if !transcript.CodexThreadID.MatchString(thread) {
		return ""
	}
	suffix := "-" + thread + ".jsonl"
	for _, p := range s.paths {
		if strings.HasSuffix(p, suffix) && len(filepath.Base(p)) >= len("rollout-")+len(suffix) {
			return p
		}
	}
	return ""
}
