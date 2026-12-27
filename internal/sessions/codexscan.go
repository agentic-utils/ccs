package sessions

import (
	"fmt"
	"os"
	"sync"
)

// CodexInputScan indexes one queue record for a pass over the session
// list. A concurrent sender replaces that file, invalidating the index.
// The final guards before handing over or stopping use CheckCodexInputs
// independently of this scan.
type CodexInputScan struct {
	mu      sync.Mutex
	file    os.FileInfo
	threads map[string][]codexInputHold
	err     error
}

func (s *CodexInputScan) Check(id string) error {
	if s == nil {
		return CheckCodexInputs(id)
	}
	saved, err := s.holds(id)
	if err != nil {
		return fmt.Errorf("could not check queued Codex inputs: %w", err)
	}
	// Match and persist outside the index lock. A successful update
	// changes the file and will be visible on the next check.
	return checkCodexInputs(id, saved)
}

func (s *CodexInputScan) holds(id string) ([]codexInputHold, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(inputHoldsPath())
	if os.IsNotExist(err) {
		s.file, s.threads, s.err = nil, nil, nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.file == nil || !os.SameFile(info, s.file) || s.file.Size() != info.Size() || !s.file.ModTime().Equal(info.ModTime()) {
		saved, err := inputHolds()
		s.file, s.err = info, err
		s.threads = make(map[string][]codexInputHold, len(saved))
		for _, h := range saved {
			s.threads[h.Thread] = append(s.threads[h.Thread], h)
		}
	}
	return s.threads[id], s.err
}
