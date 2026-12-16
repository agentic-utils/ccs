package mcp

import (
	"bufio"
	"cmp"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// `ccs hook session-start` is Claude Code's SessionStart hook. When a new
// session starts (source "startup"), it records the session's parent at
// once, however it was started, so it never shows up without one:
//
//   - a claude run from another session's shell descends from that session's
//     process, so the first running session among its ancestors is the parent;
//   - one opened in a new tab or window (session-handoff's open-tab.sh, or
//     osascript or tmux by hand) has no such ancestor, so the parent is the
//     running session whose transcript, in the last startEvidenceWindow, ran a
//     command that names it (open-tab.sh <name>, claude --name <name>,
//     ccs launch --name <name>) or called launch_session with its name.
//
// ccs launch and launch_session record their own parent just after, and win.
// An env var wouldn't do: a tab opened through osascript or tmux starts a
// fresh login shell, so nothing set in the parent reaches it.
//
// It prints nothing: SessionStart output becomes the session's context.

type sessionStartRequest struct {
	Event     string `json:"hook_event_name"`
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
}

var (
	// sessionStartDeadline is the most the hook spends: its real limit, since
	// its timeout in the settings is hookTimeout (hookWatchdog is behind it).
	sessionStartDeadline = 4 * time.Second
	// startFileWait is how long it waits for the new session's own file,
	// which Claude Code may write just after the hook starts.
	startFileWait = 2 * time.Second
	// startEvidenceWindow is how far back a launching command counts.
	startEvidenceWindow = 15 * time.Minute
	// startPPID, startTranscript and startEntrypoint are stubbed in tests.
	startPPID       = os.Getppid
	startTranscript = transcript.TranscriptPath
	// startEntrypoint is how the new session was started, from the
	// environment Claude Code passes its hooks: sdk-cli is claude -p.
	startEntrypoint = func() string { return os.Getenv("CLAUDE_CODE_ENTRYPOINT") }
)

// viaWhy is the activity log's words for each ParentRec.Via.
var viaWhy = map[string]string{
	sessions.ViaProcess:       "its process runs under that session's",
	sessions.ViaLaunchSession: "that session called launch_session for it",
	sessions.ViaCommand:       "its transcript ran the command that started it",
}

func sessionStartHook(stdin io.Reader, now time.Time) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return
	}
	var req sessionStartRequest
	if json.Unmarshal(raw, &req) != nil || req.Event != "SessionStart" || req.SessionID == "" || req.Source != "startup" {
		return // a resume, /clear or compaction keeps the parent it has
	}
	done := make(chan struct{})
	go func() {
		recordStartParent(req.SessionID, now)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(sessionStartDeadline):
		state.LogActivity("ccs hook session-start: gave up on session %s after %s", req.SessionID, sessionStartDeadline)
	}
}

// recordStartParent works out and records the parent of the session id that
// just started, if it can tell.
func recordStartParent(id string, now time.Time) {
	var live map[string]sessions.LiveSession
	me, found := sessions.LiveSession{}, false
	for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		live = hookSessions()
		if me, found = live[id]; found || time.Since(start) >= startFileWait {
			break
		}
	}
	name := me.Stat.Name
	key := cmp.Or(name, id)
	if e := startEntrypoint(); e == "sdk-cli" && name == "" {
		// claude -p: a one-shot run some session's Bash started, never a
		// session it launched. The list nests it by its prompt
		// (findSpawnParent); a record would make its parent an
		// orchestrator, and send it the daily scorecard.
		state.LogActivity("ccs hook session-start: %s is a claude -p run, so no parent is recorded", key)
		return
	}
	if r, ok := sessions.LoadParents().Parents[key]; ok {
		if r.ChildID == id {
			return // launch_session or ccs launch got there first
		}
		if pendingLaunch(r, name, now) {
			// ccs launch or launch_session recorded it by name before the
			// tab opened, and fills in the id once the session registers,
			// unless the caller stops waiting first: fill it in now, so it
			// stays their record and isn't replaced by a weaker guess.
			r.ChildID = id
			if err := sessions.SetParents([]sessions.ParentRec{r}); err != nil {
				state.LogActivity("ccs hook session-start: couldn't fill in %s's id under %s: %v", key, r.Parent, err)
			}
			return
		}
	}
	parent, via := startParent(id, name, me.PID, live, now)
	if parent.ID == "" {
		return
	}
	rec := sessions.ParentRec{Child: name, ChildID: id, Parent: parent.Name, ParentID: parent.ID, ParentKind: parent.Kind, Source: "start", Via: via}
	if err := sessions.SetParents([]sessions.ParentRec{rec}); err != nil {
		state.LogActivity("ccs hook session-start: couldn't record %s under %s: %v", key, parent.Name, err)
		return
	}
	state.LogActivity("ccs hook session-start: %s is under %s (%s)", key, parent.Name, viaWhy[via])
}

// pendingLaunch: r is a launch's record for the session called name,
// written by name before its tab opened (no id yet) within
// startEvidenceWindow of now.
func pendingLaunch(r sessions.ParentRec, name string, now time.Time) bool {
	return name != "" && r.ChildID == "" && (r.Source == "" || r.Source == sessions.SourceDefault) &&
		now.Sub(r.At) <= startEvidenceWindow && r.At.Before(now.Add(time.Minute))
}

// startParent is the session that started id: by process ancestry, else by
// the newest command in a running session's transcript naming it; via is
// which (a ParentRec.Via).
func startParent(id, name string, myPID int, live map[string]sessions.LiveSession, now time.Time) (sessions.Caller, string) {
	byPID := map[int]string{}
	for sid, s := range live {
		if !s.Codex && sid != id {
			byPID[s.PID] = sid
		}
	}
	if tree, err := proc.PsTree(); err == nil {
		ppid := map[int]int{}
		for _, line := range strings.Split(tree, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			pid, e1 := strconv.Atoi(f[0])
			pp, e2 := strconv.Atoi(f[1])
			if e1 == nil && e2 == nil {
				ppid[pid] = pp
			}
		}
		pid := startPPID()
		for range 40 {
			if pid <= 1 {
				break
			}
			if sid, ok := byPID[pid]; ok && pid != myPID {
				return sessions.Caller{ID: sid, Name: live[sid].Stat.Name}, sessions.ViaProcess
			}
			pid = ppid[pid]
		}
	}
	if name == "" {
		return sessions.Caller{}, ""
	}
	var best sessions.Caller
	var bestAt time.Time
	bestVia := ""
	for sid, s := range live {
		if sid == id || s.Codex {
			continue
		}
		if at, via, ok := launchedIn(startTranscript(sid), name, now); ok && at.After(bestAt) {
			best, bestAt, bestVia = sessions.Caller{ID: sid, Name: s.Stat.Name}, at, via
		}
	}
	if best.ID == "" {
		return best, ""
	}
	return best, bestVia
}

// startTailBytes is how much of a transcript's end launchedIn reads.
const startTailBytes = 2 << 20

// launchedIn is when the transcript at path last started a session called
// name within startEvidenceWindow, and how (a ParentRec.Via): a
// launch_session call with that name (ViaLaunchSession), or a Bash command
// transcript.LaunchNames finds it in (ViaCommand).
func launchedIn(path, name string, now time.Time) (time.Time, string, bool) {
	f, err := os.Open(path)
	if path == "" || err != nil {
		return time.Time{}, "", false
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > startTailBytes {
		f.Seek(info.Size()-startTailBytes, io.SeekStart)
	}
	var last time.Time
	via := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), name) || !strings.Contains(string(line), `"tool_use"`) {
			continue
		}
		var rec struct {
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, rec.Timestamp)
		if err != nil || now.Sub(at) > startEvidenceWindow || at.After(now.Add(time.Minute)) {
			continue
		}
		var blocks []struct {
			Type  string `json:"type"`
			Name  string `json:"name"`
			Input struct {
				Command string `json:"command"`
				Name    string `json:"name"`
			} `json:"input"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			how := ""
			switch {
			case strings.HasSuffix(b.Name, "launch_session") && b.Input.Name == name:
				how = sessions.ViaLaunchSession
			case b.Name == "Bash" && slices.Contains(transcript.LaunchNames(b.Input.Command), name):
				how = sessions.ViaCommand
			}
			if how != "" && at.After(last) {
				last, via = at, how
			}
		}
	}
	return last, via, !last.IsZero()
}
