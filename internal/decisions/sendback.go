package decisions

import (
	"errors"
	"strings"
	"time"
)

// Recipient is the session a decision was sent back to.
type Recipient struct{ Session, SessionID, Agent, Cwd string }

// SendBack keeps what the user would rather have than old, in their words,
// as a decision of theirs that replaces it. Call it only once they've sent
// it: until then nothing has changed. to is the session it went to, which
// may not be the one that asked: the new decision is kept as that one's,
// since that is who acts on it.
func SendBack(old Decision, to Recipient, words string, at time.Time) error {
	words = strings.TrimSpace(words)
	if words == "" {
		return errors.New("nothing to save")
	}
	d := Decision{
		ID: NewID("sent back", old.ID, at.UTC().Format(time.RFC3339Nano)), Title: words, Other: words,
		Context: old.Context, Question: old.Question,
		By: ByUser, Via: ViaSentBack, At: at,
		Session: to.Session, SessionID: to.SessionID, Agent: to.Agent, Cwd: to.Cwd, Link: old.Link, Replaces: old.ID,
	}
	for _, o := range old.Options {
		o.Chosen = false
		d.Options = append(d.Options, o)
	}
	_, err := Add(d)
	return err
}
