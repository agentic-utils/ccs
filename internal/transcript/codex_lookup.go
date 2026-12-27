package transcript

import (
	"path/filepath"
	"strings"
)

// CodexLookup is local to one scan. Resolve several threads without
// walking the same date folders or reading the title index per thread.
// Start with its zero value. Never reuse it for a later identity check.
type CodexLookup struct {
	paths map[string]string
	names map[string]string
}

// Rollout matches CodexRollout's rollout-*-<id>.jsonl, taking the newest
// name when a thread has several files. Look only at filenames here.
func (l *CodexLookup) Rollout(id string) string {
	if !CodexThreadID.MatchString(id) {
		return ""
	}
	if l.paths == nil {
		l.paths = make(map[string]string)
		for _, path := range CodexRollouts() {
			stem := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			i := len(stem) - len(id)
			if i <= len("rollout-") || stem[i-1] != '-' {
				continue
			}
			key := stem[i:]
			if l.paths[key] == "" {
				l.paths[key] = path
			}
		}
	}
	return l.paths[id]
}

// Name prefers the launch folder and then the last non-empty title.
// Take a fresh index snapshot even for same-size renames between scans.
func (l *CodexLookup) Name(id string) string {
	if path := l.Rollout(id); path != "" {
		if meta, ok := ReadCodexMeta(path); ok {
			if name := CodexLaunchName(meta); name != "" {
				return name
			}
		}
	}
	if l.names == nil {
		l.names = readCodexNames(filepath.Join(CodexHome(), "session_index.jsonl"))
	}
	return l.names[id]
}
