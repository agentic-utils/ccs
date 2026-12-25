package mcp

import (
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// loginNotice is the one notice a parent got for one lapsed login: when, and
// the sessions it named, by id.
type loginNotice struct {
	At    time.Time `json:"at"`
	Named []string  `json:"named"`
}

// loginNoticeKeep is how long a loginNotice is kept; a login stays lapsed
// until the user is back.
const loginNoticeKeep = 7 * 24 * time.Hour

// loginFailed: the turn ended because its login no longer works, by the
// hook's own words or the transcript's.
func loginFailed(req stopRequest, tail turnTail) bool {
	return req.failed() && (transcript.LoginLapsed(rawText(req.ErrorType), "", rawText(req.LastMessage)+" "+rawText(req.ErrorDetails)) || tail.Conv.LoginLapsed)
}

// loginSiblings is the other running sessions under parent on the account id
// runs on, or on one ccs doesn't know, by id with their names: one login runs
// them all, so each of their next turns ends the same way.
func loginSiblings(file sessions.ParentsFile, running map[string]string, live map[string]sessions.LiveSession, parent, id string) map[string]string {
	account := func(id string) transcript.Owner { return sessions.ClaudeOwner(transcript.Conversation{SessionID: id}) }
	mine, out := account(id), map[string]string{}
	parents := file.Current(running).Parents
	for sib, name := range running {
		if l := live[sib]; sib == id || l.Codex || l.Agy || parents[name].Parent != parent {
			continue
		}
		if o := account(sib); o == mine || !o.Known() || !mine.Known() {
			out[sib] = name
		}
	}
	return out
}

// loginNoticeKey is parent's lapsed login: one notice for each.
func loginNoticeKey(parent, id string) string {
	o := sessions.ClaudeOwner(transcript.Conversation{SessionID: id})
	return parent + "|" + o.Account + "|" + o.Org
}

// loginTold: a notice already named id for this lapse. One that has replied
// since then had its login back, so this is another lapse. When it isn't
// told, the notice about to go is recorded with everyone it names.
func (n *childNotices) loginTold(key, id string, worked, now time.Time, siblings map[string]string) bool {
	last, ok := n.Login[key]
	again := ok && worked.After(last.At)
	if ok && !again && slices.Contains(last.Named, id) {
		return true
	}
	if !ok || again {
		last = loginNotice{At: now}
	}
	last.Named = append(slices.Clone(last.Named), id)
	for sib := range siblings {
		if !slices.Contains(last.Named, sib) {
			last.Named = append(last.Named, sib)
		}
	}
	slices.Sort(last.Named)
	if n.Login == nil {
		n.Login = map[string]loginNotice{}
	}
	n.Login[key] = last
	return false
}

// loginText is what the notice adds for a lapsed login: who else it stops,
// and who can do what about it.
func loginText(siblings []string) string {
	var b strings.Builder
	if len(siblings) > 0 {
		b.WriteString("The same login runs " + strings.Join(siblings, ", ") + ": their turns will end the same way, and you won't get a notice for each.\n")
	}
	b.WriteString("Only the user can fix it, with /login in any one of these sessions; ccs never logs in. After that, each session whose turn ended needs a message to carry on. Until then, messages to them fail the same way.\n")
	return b.String()
}
