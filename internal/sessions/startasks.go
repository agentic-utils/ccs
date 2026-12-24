package sessions

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// StartQuestion is what a claude that stopped before registering a session
// most likely asks in its tab. Its zero value, folder trust, is the only one
// a new session can meet; a resume can also be asked whether to continue on
// another account (ResumeAsks).
type StartQuestion int

const (
	AsksTrust   StartQuestion = iota
	AsksAccount               // "This session belongs to another account"
	AsksEither                // one of the two: ccs can't tell which
	AsksOther                 // neither: the folder is trusted and the account question turned off
)

// String is the question as it reads after "most likely".
func (q StartQuestion) String() string {
	switch q {
	case AsksAccount:
		return "the question whether to continue a session that belongs to another account"
	case AsksEither:
		return "a folder-trust question, or the one whether to continue a session that belongs to another account"
	case AsksOther:
		return "a question ccs can't name"
	}
	return "a folder-trust question"
}

// ResumeAsks is what the resume of conv in cwd, running as claude process
// pid with no session registered yet, most likely asks. It compares the
// account conv last ran on with the login in the config that process was
// started on, and looks up whether that config trusts cwd.
func ResumeAsks(pid int, conv transcript.Conversation, cwd string) StartQuestion {
	config, accountOff, ok := startedOn(pid)
	if !ok {
		return AsksEither
	}
	trust := TrustUnknown
	if filepath.IsAbs(cwd) {
		trust = ClaudeTrusts(config, cwd)
	}
	if accountOff {
		if trust == TrustYes {
			return AsksOther
		}
		return AsksTrust
	}
	owner := ClaudeOwner(conv)
	if !owner.Known() { // conv may be no more than its id
		if p := ownerTranscript(conv.SessionID); p != "" {
			owner, _ = transcript.LatestOwner(p)
		}
	}
	l, _ := readLogin(config)
	if !owner.Known() || !l.Owner.Known() {
		return AsksEither
	}
	switch moved := owner != l.Owner; {
	case moved && trust == TrustYes:
		return AsksAccount
	case !moved && trust == TrustNo:
		return AsksTrust
	}
	return AsksEither
}

// startedOn is the .claude.json claude process pid uses, and whether its
// environment turns the account question off
// (CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG). ok false when its environment can't
// be read or it isn't claude itself: a cswap run or a shell in front of
// claude doesn't have the config folder claude gets.
func startedOn(pid int) (config string, accountOff, ok bool) {
	env, ok := ClaudeEnv(pid)
	if !ok {
		return "", false, false
	}
	switch strings.ToLower(env["CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"]) {
	case "1", "true", "yes", "on":
		accountOff = true
	}
	dir := env["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		dir = env["HOME"]
	}
	if !filepath.IsAbs(dir) {
		return "", false, false
	}
	return filepath.Join(dir, ".claude.json"), accountOff, true
}

// ClaudeEnv is the environment of pid when it is a claude process, only the
// variables startedOn reads; ok false when it isn't one or can't be read.
// From /proc on Linux, else ps -E, whose text can't show where a value with
// a space ends: such a path comes out cut short, and its config unreadable.
// Stubbed in tests.
var ClaudeEnv = func(pid int) (map[string]string, bool) {
	if pid <= 0 {
		return nil, false
	}
	args, err := proc.Argv(pid)
	if err != nil || len(args) == 0 || filepath.Base(args[0]) != "claude" {
		return nil, false
	}
	var vars []string
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ"); err == nil {
		vars = strings.Split(string(b), "\x00")
	} else {
		out, err := proc.RunBounded(2*time.Second, nil, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid))
		if err != nil {
			return nil, false
		}
		vars = strings.Fields(string(out)) // the environment follows the command, so the last wins
	}
	env := map[string]string{}
	for _, kv := range vars {
		switch k, v, _ := strings.Cut(kv, "="); k {
		case "HOME", "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG":
			env[k] = v
		}
	}
	return env, len(env) > 0
}
