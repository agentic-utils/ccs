package decisions

import (
	"errors"
	"strings"
	"time"
)

// SendBack keeps what the user would rather have than old, in their words,
// as a decision of theirs that replaces it. Call it only once they've sent
// it: until then nothing has changed.
func SendBack(old Decision, words string, at time.Time) error {
	words = strings.TrimSpace(words)
	if words == "" {
		return errors.New("nothing to save")
	}
	d := Decision{
		ID: NewID("sent back", old.ID, at.UTC().Format(time.RFC3339Nano)), Title: words, Other: words,
		Context: old.Context, Question: old.Question,
		By: ByUser, Via: ViaSentBack, At: at,
		Session: old.Session, SessionID: old.SessionID, Agent: old.Agent, Cwd: old.Cwd, Link: old.Link, Replaces: old.ID,
	}
	for _, o := range old.Options {
		o.Chosen = false
		d.Options = append(d.Options, o)
	}
	_, err := Add(d)
	return err
}
