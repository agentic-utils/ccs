package tui

import (
	"errors"
	"io/fs"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Only a TUI which started without Claude history may refresh without
// it. After the first complete scan a missing folder must leave the
// existing Claude rows alone, like any other refresh error.
type partialHistory struct {
	cutoff  time.Time
	maxSize int64
}

func planHistory(cutoff, recent time.Time, maxSize int64, exclude []string, live map[string]bool) (transcript.FirstLoad, *partialHistory, error) {
	plan, err := transcript.PlanFirstLoad(cutoff, recent, maxSize, exclude, live)
	if files := otherHistory(err); len(files) > 0 {
		// Include older chats in this pass too. The restored selection may
		// need one of them and the ordinary background scan would fail.
		return transcript.FirstLoad{Files: files}, &partialHistory{cutoff, maxSize}, nil
	}
	return plan, nil, err
}

func otherHistory(err error) []string {
	var path *fs.PathError
	if !errors.Is(err, fs.ErrNotExist) || !errors.As(err, &path) || path.Path != transcript.GetProjectsDir() {
		return nil
	}
	return append(transcript.CodexRollouts(), transcript.AgyTranscripts()...)
}

func (p *partialHistory) scan(files []string) ([]listItem, error) {
	convs, err := transcript.ScanFiles(files, p.cutoff, p.maxSize)
	transcript.ReleaseScanSlot()
	if err != nil {
		return nil, err
	}
	github.WarmPRs(convs)
	return buildItems(convs), nil
}
