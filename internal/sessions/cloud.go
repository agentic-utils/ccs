package sessions

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Cloud sessions: Claude Code sessions that run on claude.ai/code, started
// with `claude --cloud "<brief>"` (ccs launch --cloud, launch_session's
// cloud). claude --cloud wants a terminal, so ccs runs it under a pseudo-
// terminal (`script`), reads the session's address from what it prints and
// lets it exit: nothing runs on this machine afterwards. Each one is kept in
// cloud-sessions.json beside the settings, with the session that launched
// it, so the list nests it under that session and ccs watch credits it with
// the PRs it opens (their body links its claude.ai/code address).
//
// Claude Code keeps no local record of a cloud session's progress that ccs
// can read (claude agents --json lists only local ones), so its state is
// only "cloud": follow it through its address or its PRs.

// CloudSession is one cloud session ccs launched.
type CloudSession struct {
	Name     string `json:"name"`
	ID       string `json:"id"`  // session_…, as its address names it
	URL      string `json:"url"` // https://claude.ai/code/session_…
	Parent   string `json:"parent,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
	// ParentBridgeID is the claude.ai id (its Remote Control bridgeSessionId)
	// of the session it hands back to, "" when launched with NoHandback.
	ParentBridgeID string    `json:"parent_bridge_id,omitempty"`
	Started        time.Time `json:"started"`
	Cwd            string    `json:"cwd,omitempty"`  // the folder it was launched from
	Repo           string    `json:"repo,omitempty"` // owner/repo of that folder's GitHub remote
	// Source is how it was found: "" for ccs launch --cloud, SourceTranscript
	// for a launch read from its parent's transcript (RecordTranscriptClouds).
	Source string `json:"source,omitempty"`
	// Dismissed is when the user put it away (^X K on its row): it still
	// runs on claude.ai, but nothing lists it. The record stays, so the
	// transcript that launched it doesn't add it again.
	Dismissed time.Time `json:"dismissed,omitzero"`
}

// CloudFile is cloud-sessions.json.
type CloudFile struct {
	Sessions []CloudSession `json:"sessions"`
}

// Shown is f less the sessions the user dismissed: what every view lists.
func (f CloudFile) Shown() CloudFile {
	return CloudFile{Sessions: slices.DeleteFunc(slices.Clone(f.Sessions), func(s CloudSession) bool { return !s.Dismissed.IsZero() })}
}

// DismissCloud puts the recorded cloud session id away: it carries on on
// claude.ai (nothing here can stop it), but no view lists it again.
func DismissCloud(id string) (CloudSession, error) {
	var got CloudSession
	err := WithCloud(func(c *CloudFile) bool {
		for i, s := range c.Sessions {
			if s.ID == id {
				if s.Dismissed.IsZero() {
					c.Sessions[i].Dismissed = time.Now().UTC()
				}
				got = c.Sessions[i]
				return true
			}
		}
		return false
	})
	if err == nil && got.ID == "" {
		err = fmt.Errorf("no cloud session %s is recorded", id)
	}
	if err == nil {
		state.LogActivity("cloud %s dismissed: no longer listed (%s)", got.Name, got.URL)
	}
	return got, err
}

// CloudKeep is how long a cloud session stays recorded after it started.
const CloudKeep = 30 * 24 * time.Hour

// CloudPath is cloud-sessions.json beside the session marks. Stubbed in tests.
var CloudPath = func() string { return filepath.Join(filepath.Dir(state.MarksPath), "cloud-sessions.json") }

// LoadCloud reads the records without the lock (a reader sees the old or the
// new file, never half of one). The text claude printed is cleaned as it
// enters (transcript.CleanText).
func LoadCloud() CloudFile {
	var f CloudFile
	if data, err := os.ReadFile(CloudPath()); err == nil {
		json.Unmarshal(data, &f)
	}
	for i, s := range f.Sessions {
		s.Name, s.Parent, s.Cwd, s.Repo = transcript.CleanText(s.Name), transcript.CleanText(s.Parent), transcript.CleanText(s.Cwd), transcript.CleanText(s.Repo)
		if s.Source == SourceTranscript && s.Name == oldShortName(s.ID) {
			s.Name = idName(s.ID) // named before idName: every id starts alike
		}
		f.Sessions[i] = s
	}
	f.Sessions = slices.DeleteFunc(f.Sessions, func(s CloudSession) bool { return !cloudID.MatchString(s.ID) })
	return f
}

// CloudByID is the recorded cloud session with id (session_…).
func CloudByID(id string) (CloudSession, bool) {
	for _, s := range LoadCloud().Sessions {
		if s.ID == id {
			return s, true
		}
	}
	return CloudSession{}, false
}

// WithCloud changes the records under a flock, written through a unique temp
// file; f returns whether to save. Records older than CloudKeep go.
func WithCloud(f func(c *CloudFile) bool) error {
	path := CloudPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	c := LoadCloud()
	if !f(&c) {
		return nil
	}
	cut := time.Now().Add(-CloudKeep)
	c.Sessions = slices.DeleteFunc(c.Sessions, func(s CloudSession) bool { return s.Started.Before(cut) })
	data, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "cloud-sessions-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// cloudID is a cloud session's id, and cloudURL its address in what claude
// --cloud prints ("View: https://claude.ai/code/session_…?from=cli") and in
// the PRs it opens (a footer link to the same address).
var (
	cloudID  = regexp.MustCompile(`^session_[A-Za-z0-9]{8,64}$`)
	cloudURL = regexp.MustCompile(`https://claude\.ai/code/(session_[A-Za-z0-9]{8,64})`)
)

// CloudIDIn is the first cloud session address in text (a PR's body, claude
// --cloud's output), by id, "" if none.
func CloudIDIn(text string) string {
	if m := cloudURL.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

// CloudURL is the address of the cloud session id.
func CloudURL(id string) string { return "https://claude.ai/code/" + id }

// IsCloudLaunch: a process with command line args is claude --cloud, which
// writes a session file of its own (an auto-named one, in the repo's folder)
// for the few seconds it runs. It isn't a session anyone works in, so the
// scan leaves it out.
func IsCloudLaunch(args []string) bool {
	if len(args) < 2 {
		return false
	}
	bin := filepath.Base(args[0])
	if !strings.Contains(bin, "claude") && bin != "node" && bin != "bun" {
		return false
	}
	for _, a := range args[1:] {
		if a == "--cloud" || strings.HasPrefix(a, "--cloud=") {
			return true
		}
	}
	return false
}

// cloudLaunchPIDs is which of pids run claude --cloud, from each one's
// own arguments (proc.Argv), never a process listing's text: split on
// spaces, that turns a running session's brief into words, and a brief that
// mentions --cloud would drop the session from the scan. A process whose
// arguments can't be read isn't a launch: a launcher shown for its few
// seconds is better than a session hidden.
func cloudLaunchPIDs(pids map[int]bool) map[int]bool {
	var found map[int]bool
	for pid := range pids {
		args, err := proc.Argv(pid)
		if err != nil || !IsCloudLaunch(args) {
			continue
		}
		if found == nil {
			found = map[int]bool{}
		}
		found[pid] = true
	}
	return found
}

// GitHubRepoOf is the owner/repo of dir's origin remote on github.com, ""
// with an error when dir isn't a git checkout or its origin isn't on GitHub.
// Stubbed in tests.
var GitHubRepoOf = func(dir string) (string, error) {
	out, err := proc.RunCommandIn(dir, 5*time.Second, nil, true, "git", "remote", "get-url", "origin")
	if err != nil {
		return "", fmt.Errorf("%s has no git origin remote: a cloud session clones the repo from GitHub", dir)
	}
	return githubRepo(strings.TrimSpace(string(out)), dir)
}

// githubRepo is owner/repo from a GitHub remote address (https or ssh).
func githubRepo(remote, dir string) (string, error) {
	r := remote
	for _, p := range []string{"https://github.com/", "http://github.com/", "ssh://git@github.com/", "git@github.com:"} {
		if rest, ok := strings.CutPrefix(r, p); ok {
			rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
			if parts := strings.Split(rest, "/"); len(parts) == 2 && parts[0] != "" && parts[1] != "" {
				return rest, nil
			}
		}
	}
	return "", fmt.Errorf("%s's origin (%s) isn't a GitHub repo: a cloud session clones the repo from GitHub", dir, remote)
}

// CloudWait is how long claude --cloud may take to create the session and
// print its address.
var CloudWait = 3 * time.Minute

// cloudArgs is claude's arguments for a cloud launch. --permission-mode auto
// starts it in auto mode, so it runs without asking for each tool call (a
// cloud session otherwise starts in Accept edits; the same mode given
// through --settings' defaultMode is ignored).
func cloudArgs(brief, name string) []string {
	return []string{"--cloud", brief, "--name", name, "--permission-mode", "auto"}
}

// RunCloudCLI runs bin with cloudArgs in dir under a pseudo-terminal, since
// claude --cloud wants one, writing what it prints to log, and returns that
// text. Stubbed in tests: the real one creates a session on claude.ai.
var RunCloudCLI = func(bin, dir, name, brief, log string) (string, error) {
	var args []string
	if runtime.GOOS == "linux" { // util-linux: the command is one shell string
		words := []string{proc.ShellQuote(bin)}
		for _, a := range cloudArgs(brief, name) {
			words = append(words, proc.ShellQuote(a))
		}
		args = []string{"-q", "-e", "-c", strings.Join(words, " "), log}
	} else { // BSD script: the file, then the command's own words, no shell between
		args = append([]string{"-q", log, bin}, cloudArgs(brief, name)...)
	}
	out, err := proc.RunCommandIn(dir, CloudWait, nil, true, "script", args...)
	text := string(out)
	if b, rerr := os.ReadFile(log); rerr == nil {
		text = string(b)
	}
	return text, err
}

// LaunchCloud starts o as a cloud session: claude --cloud with the brief
// (after the launch preamble, as a local launch's), named o.Name, from the
// GitHub checkout o.Cwd. The calling session is recorded as its parent.
// Nothing runs locally once it returns.
func LaunchCloud(o LaunchOpts) (CloudSession, error) {
	switch {
	case o.Codex || o.Agy:
		return CloudSession{}, errors.New("--cloud starts Claude Code on claude.ai: not with --codex or --agy")
	case o.Resume != "":
		return CloudSession{}, errors.New("--cloud starts a new session: open an existing one at its claude.ai address")
	case o.Account != "":
		return CloudSession{}, errors.New("--cloud runs on the account claude is logged in to: not with --account")
	case !state.SessionName.MatchString(o.Name):
		return CloudSession{}, fmt.Errorf("name %q: use letters, digits, '.', '_' and '-' (at most 64)", o.Name)
	case o.Brief == "":
		return CloudSession{}, errors.New("a cloud session needs a brief")
	}
	if o.Cwd == "" {
		o.Cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(o.Cwd); err == nil {
		o.Cwd = abs
	}
	if info, err := os.Stat(o.Cwd); err != nil || !info.IsDir() {
		return CloudSession{}, fmt.Errorf("no folder %s", o.Cwd)
	}
	repo, err := GitHubRepoOf(o.Cwd)
	if err != nil {
		return CloudSession{}, err
	}
	for _, s := range LoadCloud().Sessions {
		if s.Name == o.Name && time.Since(s.Started) < 24*time.Hour {
			return CloudSession{}, fmt.Errorf("a cloud session named %s was launched %s: %s", o.Name, transcript.FormatAgo(s.Started.UTC().Format(time.RFC3339), time.Now()), s.URL)
		}
	}
	parent, hasParent := cloudParent(o.Name)
	var bridge string
	if !o.NoHandback {
		if !hasParent {
			return CloudSession{}, errors.New("a cloud session hands back to the session that launched it, and this launch runs under none: launch it from a session with Remote Control on, or pass --no-handback (launch_session's no_handback)")
		}
		if parent.Kind != "" && parent.Kind != "claude" {
			return CloudSession{}, fmt.Errorf("%s is a %s session, which a cloud session can't hand back to: launch it from a Claude Code session with Remote Control on, or pass --no-handback (launch_session's no_handback)", cmp.Or(parent.Name, parent.ID), parent.Kind)
		}
		if bridge = BridgeIDOf(parent.ID); bridge == "" {
			return CloudSession{}, fmt.Errorf("%s has Remote Control off, so a cloud session can't hand back to it: turn it on there with /remote-control and launch again, or pass --no-handback (launch_session's no_handback)", cmp.Or(parent.Name, parent.ID))
		}
		o.Brief = handbackText(o.Name, cmp.Or(parent.Name, parent.ID), bridge) + "\n\n" + o.Brief
	}
	bin, err := LookBin("claude")
	if err != nil {
		return CloudSession{}, fmt.Errorf("claude isn't installed: %v", err)
	}
	dir := filepath.Join(state.LaunchDir(), o.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return CloudSession{}, err
	}
	brief := briefText(o)
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte(brief), 0o600); err != nil {
		return CloudSession{}, err
	}
	log := filepath.Join(dir, "cloud.log")
	state.LogActivity("launch %s: starting a cloud session for %s from %s", o.Name, repo, o.Cwd)
	out, runErr := RunCloudCLI(bin, o.Cwd, o.Name, brief, log)
	id := CloudIDIn(transcript.CleanText(out))
	if id == "" {
		why := "it printed no claude.ai/code session address"
		if runErr != nil {
			why = runErr.Error()
		}
		state.LogActivity("launch %s: no cloud session: %s", o.Name, why)
		return CloudSession{}, fmt.Errorf("claude --cloud didn't start a session (%s): see %s", why, TildePath(log))
	}
	s := CloudSession{Name: o.Name, ID: id, URL: CloudURL(id), Started: time.Now().UTC(), Cwd: o.Cwd, Repo: repo, ParentBridgeID: bridge}
	if o.RecordParent && hasParent {
		s.Parent, s.ParentID = parent.Name, parent.ID
	}
	if err := WithCloud(func(c *CloudFile) bool {
		c.Sessions = slices.DeleteFunc(c.Sessions, func(x CloudSession) bool { return x.ID == id })
		c.Sessions = append(c.Sessions, s)
		return true
	}); err != nil {
		state.LogActivity("launch %s: couldn't record cloud session %s: %v", o.Name, id, err)
		return s, fmt.Errorf("started %s but couldn't record it: %v", s.URL, err)
	}
	state.LogActivity("launch %s: cloud session %s (%s), parent %q, hands back to %q", o.Name, id, repo, s.Parent, bridge)
	return s, nil
}

// cloudParent is the session a cloud launch of name runs under: the calling
// session, else the orchestrator a launch from outside any session goes
// under (DefaultLaunchParent).
func cloudParent(name string) (Caller, bool) {
	if me, ok := CallingSession(); ok && me.Name != name {
		return me, true
	}
	return DefaultLaunchParent(name)
}

// BridgeIDOf is the claude.ai id of the running Claude Code session id: its
// session file's bridgeSessionId, set while Remote Control is on; "" when it
// isn't running here or Remote Control is off. Stubbed in tests.
var BridgeIDOf = bridgeIDOfFile

func bridgeIDOfFile(id string) string {
	s, ok := ScanSessions(nil)[id]
	if !ok || s.Codex || s.Agy {
		return ""
	}
	f, err := ReadSessionFile(s.PID)
	if err != nil || f.SessionID != id {
		return ""
	}
	return f.BridgeSessionID
}

// handbackText is the part of a cloud session's brief, after the preamble
// and before the ask, that has it report to the session that launched it.
// SendMessage by name reaches only sessions on its own machine; the
// claude-code-remote MCP server's send_message reaches a local session with
// Remote Control on by its claude.ai id. Its first send is refused until the
// user approves it on a trusted device (one card per cloud session), so it
// sends "started" at once, while the user who launched it is likely there.
func handbackText(name, parent, bridge string) string {
	return fmt.Sprintf(`## Hand-back

You were launched by the local Claude Code session %[2]s, whose claude.ai id is %[3]s. Report to it with the claude-code-remote MCP server's send_message tool, session_id %[3]s (SendMessage by name can't reach it: it runs on another machine).

1. Your very first step, before anything else: send it "started: %[1]s". If that is refused with a content_digest (elevated_session_untrusted_device), call confirm_repository_trust with that content_digest at once, which asks the user to approve on a trusted device, then send it again once approved: a refused send is not repeated by itself.
2. When you have finished, send it your hand-back: what you finished, with PR links; what is left; and anything it must do.
3. If a send still fails, say so in your final message.`, name, parent, bridge)
}

// SourceCloud is a ParentRec's Source for a cloud session's parent
// (CloudParents): never written to launch-parents.json.
const SourceCloud = "cloud"

// CloudText says what a cloud launch came to.
func CloudText(s CloudSession) string {
	t := fmt.Sprintf("launched %s in the cloud for %s: %s", s.Name, s.Repo, s.URL)
	if s.Parent != "" {
		t += " (under " + s.Parent + ")"
	}
	return t + "\nIts state isn't known on this machine: follow it at that address or through its PRs, which ccs watch credits to it."
}

// CloudParents is f with a record for each cloud session that has a parent,
// keyed and resolved by rowID(its id) so it never meets a local session's
// name: what the list nests cloud rows by.
func CloudParents(f ParentsFile, c CloudFile, rowID func(string) string) ParentsFile {
	if len(c.Sessions) == 0 {
		return f
	}
	out := ParentsFile{Parents: make(map[string]ParentRec, len(f.Parents)+len(c.Sessions)), Detached: f.Detached}
	for k, v := range f.Parents {
		out.Parents[k] = v
	}
	for _, s := range c.Sessions {
		if s.Parent == "" && s.ParentID == "" {
			continue
		}
		key := rowID(s.ID)
		out.Parents[key] = ParentRec{ChildID: key, Parent: s.Parent, ParentID: s.ParentID, At: s.Started, Source: SourceCloud}
	}
	return out
}

// SourceTranscript is a CloudSession's Source when RecordTranscriptClouds
// found it in the transcript of the session that launched it.
const SourceTranscript = "transcript"

// transcriptClouds is a record for each cloud launch in convs
// (Conversation.CloudLaunches) that c doesn't hold yet: an id ccs launch
// --cloud recorded, or one recorded before, keeps its record. The session
// whose transcript shows the launch is its parent; it is named by the
// launch's --name or brief file, else cloud- and the start of its id.
func transcriptClouds(convs []transcript.Conversation, c CloudFile, now time.Time) []CloudSession {
	have := map[string]bool{}
	for _, s := range c.Sessions {
		have[s.ID] = true
	}
	var out []CloudSession
	for _, conv := range convs {
		for _, l := range conv.CloudLaunches {
			if have[l.ID] || !cloudID.MatchString(l.ID) {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, l.At)
			if err != nil || now.Sub(at) > CloudKeep {
				continue
			}
			have[l.ID] = true
			s := CloudSession{Name: cloudShortName(l), ID: l.ID, URL: CloudURL(l.ID), ParentID: conv.SessionID, Started: at.UTC(), Cwd: conv.Cwd, Source: SourceTranscript}
			if conv.IsCustomTitle && state.SessionName.MatchString(conv.Title) {
				s.Parent = conv.Title
			}
			out = append(out, s)
		}
	}
	return out
}

// cloudShortName is l's name when it is a session name, else idName.
func cloudShortName(l transcript.CloudLaunch) string {
	if l.Name != "" && state.SessionName.MatchString(l.Name) {
		return l.Name
	}
	return idName(l.ID)
}

// idName is cloud- and the last 8 characters of id: ids start alike
// (session_01QUnP8 on every one seen), so their start named many sessions
// the same.
func idName(id string) string {
	id = strings.TrimPrefix(id, "session_")
	return "cloud-" + id[max(0, len(id)-8):]
}

// oldShortName is the name an older ccs gave a launch with none: cloud- and
// the first 8 characters of its id.
func oldShortName(id string) string {
	id = strings.TrimPrefix(id, "session_")
	return "cloud-" + id[:min(8, len(id))]
}

// RecordTranscriptClouds adds to cloud-sessions.json the cloud sessions
// convs launched themselves (claude --cloud run from their Bash, not
// through ccs launch --cloud), worked out again under the lock so a record
// written meanwhile wins. It returns the records it added. Reading only, and
// taking no lock, when there is nothing new.
func RecordTranscriptClouds(convs []transcript.Conversation) ([]CloudSession, error) {
	now := time.Now()
	if !slices.ContainsFunc(convs, func(c transcript.Conversation) bool { return len(c.CloudLaunches) > 0 }) ||
		len(transcriptClouds(convs, LoadCloud(), now)) == 0 {
		return nil, nil
	}
	var added []CloudSession
	err := WithCloud(func(c *CloudFile) bool {
		added = transcriptClouds(convs, *c, now)
		c.Sessions = append(c.Sessions, added...)
		return len(added) > 0
	})
	if err != nil {
		return nil, err
	}
	for _, s := range added {
		state.LogActivity("cloud %s: %s launched it (read from its transcript): %s", s.Name, cmp.Or(s.Parent, s.ParentID), s.URL)
	}
	return added, nil
}
