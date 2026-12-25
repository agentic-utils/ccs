package transcript

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// loginText is Claude Code's own words for a login it can't use.
var loginText = regexp.MustCompile(`(?i)\b(login (has )?expired|login reached its time limit|not logged in|sign in again to continue|(please )?run /login)\b`)

// LoginLapsed: an API error (its type, the kind Claude Code adds when it
// knows more, and the text it shows) says the login itself no longer works,
// so only the user can fix it, with /login. Not every authentication_failed
// is one: a proxy's 403 or a model the account can't use says so too, and
// logging in again changes nothing there.
func LoginLapsed(errType, kind, text string) bool {
	switch kind {
	case "token_revoked", "no_credential", "stored_login_refused":
		return true
	}
	return errType == "authentication_failed" && loginText.MatchString(text)
}

// loggedIn is what /login writes once it worked.
const loggedIn = "<local-command-stdout>Login successful"

// noteReplied: a reply came back, so the login works.
func noteReplied(conv *Conversation, ts string) {
	conv.LoginLapsed = false
	conv.LoginWorkedTs = ts
}

// noteLoggedIn: the user ran /login here. The turn the lapsed login ended is
// still over, so LoginLapsed stands until a reply.
func noteLoggedIn(conv *Conversation, text, ts string) {
	if strings.Contains(text, loggedIn) {
		conv.LoginWorkedTs = ts
	}
}

// LoginWorked is the last time its login is known to have worked: a reply,
// or a /login; zero when never.
func (c Conversation) LoginWorked() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, c.LoginWorkedTs)
	return t
}

// LastTurnLine is when its last user or assistant line was written, tool
// calls and results included; what Claude Code queues or notes besides a turn
// isn't one.
func (c Conversation) LastTurnLine() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, c.lastTurnTs)
	return t
}

// ToolRunning: a tool call of its hasn't a result yet, whichever of several
// at once.
func (c Conversation) ToolRunning() bool { return len(c.openTools) > 0 }

func noteToolOpen(conv *Conversation, id string) {
	id = CleanText(id)
	if id != "" && !slices.Contains(conv.openTools, id) {
		conv.openTools = append(slices.Clone(conv.openTools), id)
	}
}

func noteToolClosed(conv *Conversation, id string) {
	id = CleanText(id)
	if i := slices.Index(conv.openTools, id); i >= 0 {
		conv.openTools = slices.Delete(slices.Clone(conv.openTools), i, i+1)
	}
}
