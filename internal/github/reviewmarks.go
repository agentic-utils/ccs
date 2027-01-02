package github

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"path/filepath"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Only digests and dates go to disk. The key identifies the PR and path,
// while the value identifies the exact change last read there.
type FileReview struct {
	Patch string
	At    time.Time
}
type FileReviews map[string]FileReview

func reviewPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "reviewed-files.json")
}
func reviewDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
func ReviewKey(pr, path string) string { return reviewDigest(pr + "\x00" + path) }
func patchID(status, previous, patch, blob string) string {
	if patch == "" && blob == "" {
		return ""
	}
	if patch != "" {
		blob = ""
	}
	return reviewDigest(status + "\x00" + previous + "\x00" + blob + "\x00" + patch)
}
func (f PRFile) ReviewID() string {
	if f.reviewID != "" {
		return f.reviewID
	}
	return patchID(f.Status, f.Previous, f.Patch, "")
}

const reviewLife = 90 * 24 * time.Hour

func pruneReviews(m FileReviews, now time.Time) bool {
	n := len(m)
	maps.DeleteFunc(m, func(_ string, r FileReview) bool { return now.Sub(r.At) >= reviewLife })
	return len(m) != n
}

func LoadFileReviews() (FileReviews, error) {
	var m FileReviews
	if err := state.ReadRecord(reviewPath(), &m); err != nil {
		return nil, err
	}
	if !pruneReviews(m, time.Now()) {
		return m, nil
	}
	// Re-read under lock before pruning so another window's write survives.
	var fresh FileReviews
	err := state.UpdateRecord(reviewPath(), &fresh, func() bool { return pruneReviews(fresh, time.Now()) })
	return fresh, err
}

func ToggleFileReview(key, id string, seen FileReview) (FileReviews, error) {
	var m FileReviews
	if id == "" {
		return nil, errors.New("no patch or file ID to mark")
	}
	stale := false
	err := state.UpdateRecord(reviewPath(), &m, func() bool {
		pruneReviews(m, time.Now())
		if m[key] != seen {
			stale = true
			return false
		}
		if seen.Patch == id {
			delete(m, key)
		} else {
			if m == nil {
				m = FileReviews{}
			}
			m[key] = FileReview{id, time.Now().UTC()}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if stale {
		return m, errors.New("review mark changed in another window · try again")
	}
	return m, nil
}
