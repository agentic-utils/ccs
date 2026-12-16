package sessions

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Sessions on another claude.ai account. `cswap run <account> -- <claude
// args>` starts claude with CLAUDE_CONFIG_DIR set to that account's profile,
// <cswap backup>/sessions/<n>-<email>/. The profile shares projects/ with
// ~/.claude (a link), so transcripts are where ccs reads them, but Claude
// Code writes the session file (<pid>.json, its socket's key) into the
// profile's own sessions/ folder. ccs reads those folders too, so such a
// session is live in the list like any other.
//
// Which account a session runs on is what Claude Code itself records: the
// session-owner lines in its transcript (transcript.Owner: account and
// organisation ids). An email can't say it: one login can be in several
// organisations, and cswap keeps each as a slot of its own, so cswap refuses
// a shared email as ambiguous. A resume maps the owner to the cswap slot that
// has it now (CswapSlots), never to an email, and refuses when no slot does.

// ProfileHomes is every cswap account profile: the folder that is
// CLAUDE_CONFIG_DIR for a `cswap run` session. Stubbed in tests.
var ProfileHomes = func() []string {
	home, _ := os.UserHomeDir()
	dirs, _ := filepath.Glob(filepath.Join(home, ".claude-swap-backup", "sessions", "*"))
	return dirs
}

// CswapSequencePath is cswap's record of its slots (sequence.json): each
// slot's number, email, account and organisation. Stubbed in tests.
var CswapSequencePath = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude-swap-backup", "sequence.json")
}

// DefaultClaudeJSON is the default login's config, whose oauthAccount is the
// account claude uses without cswap run. Stubbed in tests.
var DefaultClaudeJSON = func() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, ".claude.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude.json")
}

// SessionsDirs is every folder Claude Code writes session files into: the
// default profile's, then each cswap profile's.
func SessionsDirs() []string {
	dirs := []string{GetSessionsDir()}
	for _, h := range ProfileHomes() {
		dirs = append(dirs, filepath.Join(h, "sessions"))
	}
	return dirs
}

// SessionFiles is every <pid>.json session file, in every profile.
func SessionFiles() []string {
	var files []string
	for _, d := range SessionsDirs() {
		f, _ := filepath.Glob(filepath.Join(d, "*.json"))
		files = append(files, f...)
	}
	return files
}

// sessionFilePath is pid's session file: in the first profile that has
// one, else where the default profile would keep it.
func sessionFilePath(pid int) string {
	name := strconv.Itoa(pid) + ".json"
	for _, d := range SessionsDirs() {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return filepath.Join(GetSessionsDir(), name)
}

// AccountName is what --account takes: a cswap slot number, email or alias,
// never starting with '-' (cswap would read it as an option).
var AccountName = regexp.MustCompile(`^[A-Za-z0-9_.@+][A-Za-z0-9_.@+-]{0,127}$`)

// LookCswap finds cswap. Stubbed in tests.
var LookCswap = func() (string, error) { return LookBin("cswap") }

// ErrAccount marks a launch or resume refused because ccs can't tell which
// account to start it on, or the one given is ambiguous.
var ErrAccount = errors.New("account")

// accountErr is an ErrAccount with its reason.
func accountErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrAccount, fmt.Sprintf(format, a...))
}

// fileCache keeps what was read from small config files by path, until the
// file's size or time changes: the list asks on every draw.
var fileCache = struct {
	sync.Mutex
	m map[string]cachedFile
}{m: map[string]cachedFile{}}

type cachedFile struct {
	size int64
	mod  time.Time
	v    any
}

// readCached is parse(path's bytes), from the cache while the file is
// unchanged; ok false when it can't be read.
func readCached[T any](path string, parse func([]byte) (T, bool)) (T, bool) {
	var zero T
	info, err := os.Stat(path)
	if err != nil {
		return zero, false
	}
	fileCache.Lock()
	c, hit := fileCache.m[path]
	fileCache.Unlock()
	if hit && c.size == info.Size() && c.mod.Equal(info.ModTime()) {
		v, ok := c.v.(T)
		return v, ok
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, false
	}
	v, ok := parse(data)
	if !ok {
		return zero, false
	}
	fileCache.Lock()
	fileCache.m[path] = cachedFile{info.Size(), info.ModTime(), v}
	fileCache.Unlock()
	return v, true
}

// CswapSlot is one account cswap manages.
type CswapSlot struct {
	Number  int
	Email   string
	Owner   transcript.Owner // its account and organisation ids
	OrgName string
}

// cswapState is cswap's slots, in number order, and the active one: the
// default login, as cswap switch last set it.
type cswapState struct {
	Slots  []CswapSlot
	Active int
}

// emailRE is the only shape an email ccs shows or passes on takes.
var emailRE = regexp.MustCompile(`^[^\s@]{1,64}@[^\s@]{1,190}$`)

// CswapSlots is cswap's slots and its active one; ok false with no cswap
// record (cswap not set up, or its file unreadable).
func CswapSlots() (slots []CswapSlot, active int, ok bool) {
	st, ok := readCached(CswapSequencePath(), func(data []byte) (cswapState, bool) {
		var f struct {
			Active   int `json:"activeAccountNumber"`
			Accounts map[string]struct {
				Email   string `json:"email"`
				UUID    string `json:"uuid"`
				OrgUUID string `json:"organizationUuid"`
				OrgName string `json:"organizationName"`
			} `json:"accounts"`
		}
		if json.Unmarshal(data, &f) != nil {
			return cswapState{}, false
		}
		st := cswapState{Active: f.Active}
		for k, a := range f.Accounts {
			n, err := strconv.Atoi(k)
			if err != nil || n <= 0 {
				continue
			}
			s := CswapSlot{Number: n, OrgName: transcript.CleanText(a.OrgName)}
			if e := transcript.CleanText(a.Email); emailRE.MatchString(e) {
				s.Email = e
			}
			if transcript.IsUUID(a.UUID) && transcript.IsUUID(a.OrgUUID) {
				s.Owner = transcript.Owner{Account: a.UUID, Org: a.OrgUUID}
			}
			st.Slots = append(st.Slots, s)
		}
		slices.SortFunc(st.Slots, func(a, b CswapSlot) int { return a.Number - b.Number })
		return st, true
	})
	return st.Slots, st.Active, ok
}

// slotFor is the cswap slot holding owner's account in owner's organisation.
func slotFor(o transcript.Owner) (CswapSlot, bool) {
	if !o.Known() {
		return CswapSlot{}, false
	}
	slots, _, _ := CswapSlots()
	for _, s := range slots {
		if s.Owner == o {
			return s, true
		}
	}
	return CswapSlot{}, false
}

// login is the account a Claude Code config (.claude.json) is logged in as.
type login struct {
	Owner          transcript.Owner
	Email, OrgName string
}

func readLogin(claudeJSON string) (login, bool) {
	return readCached(claudeJSON, func(data []byte) (login, bool) {
		var cfg struct {
			OAuthAccount struct {
				AccountUUID string `json:"accountUuid"`
				OrgUUID     string `json:"organizationUuid"`
				Email       string `json:"emailAddress"`
				OrgName     string `json:"organizationName"`
			} `json:"oauthAccount"`
		}
		if json.Unmarshal(data, &cfg) != nil {
			return login{}, false
		}
		a := cfg.OAuthAccount
		l := login{OrgName: transcript.CleanText(a.OrgName)}
		if e := transcript.CleanText(a.Email); emailRE.MatchString(e) {
			l.Email = e
		}
		if transcript.IsUUID(a.AccountUUID) && transcript.IsUUID(a.OrgUUID) {
			l.Owner = transcript.Owner{Account: a.AccountUUID, Org: a.OrgUUID}
		}
		return l, true
	})
}

// loginOf is a config on disk logged in as o: the default login, else a
// cswap profile's.
func loginOf(o transcript.Owner) (login, bool) {
	if !o.Known() {
		return login{}, false
	}
	homes := append([]string{filepath.Dir(DefaultClaudeJSON())}, ProfileHomes()...)
	for i, h := range homes {
		path := filepath.Join(h, ".claude.json")
		if i == 0 {
			path = DefaultClaudeJSON()
		}
		if l, ok := readLogin(path); ok && l.Owner == o {
			return l, true
		}
	}
	return login{}, false
}

// profileOwner is the account a cswap profile folder is logged in as. Kept
// once known, by folder: a profile's login doesn't change under it, and its
// .claude.json is large and rewritten often, while the scan asks every tick.
func profileOwner(home string) transcript.Owner {
	if o, ok := profileOwners.Load(home); ok {
		return o.(transcript.Owner)
	}
	l, _ := readLogin(filepath.Join(home, ".claude.json"))
	if l.Owner.Known() {
		profileOwners.Store(home, l.Owner)
	}
	return l.Owner
}

var profileOwners sync.Map

// accountRec is the account one session was seen running on. ProcStart is
// the claude process the scan saw it in (its session file's procStart): the
// account comes from where that process runs (its cswap profile's login, or
// the default login as it was when ccs first saw the process), and wins over
// the transcript's session-owner lines, which a resume on another account
// doesn't always add to, unless one was written since that process started
// (laterOwner, ownerSince): that is Claude Code's own word on where the
// process runs, newer than ccs's. A record without it is an older ccs's, kept only
// for a session whose transcript doesn't say. Account is an even older
// record: an email or slot, read only when there are no ids.
type accountRec struct {
	Account     string    `json:"account,omitempty"`
	AccountUUID string    `json:"account_uuid,omitempty"`
	OrgUUID     string    `json:"organization_uuid,omitempty"`
	ProcStart   string    `json:"proc_start,omitempty"`
	At          time.Time `json:"at"`
}

// fromProcess: the record is of a claude process the scan saw, so it says
// where the session last ran.
func (r accountRec) fromProcess() bool { return r.ProcStart != "" && r.owner().Known() }

func (r accountRec) owner() transcript.Owner {
	if transcript.IsUUID(r.AccountUUID) && transcript.IsUUID(r.OrgUUID) {
		return transcript.Owner{Account: r.AccountUUID, Org: r.OrgUUID}
	}
	return transcript.Owner{}
}

// AccountsPath is where each session's account is kept (session-accounts.json
// beside the settings). Stubbed in tests through state.SettingsPath.
func AccountsPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "session-accounts.json")
}

// accountKeep is how long an account is remembered after it was last seen.
const accountKeep = 180 * 24 * time.Hour

func loadAccounts() map[string]accountRec {
	m := map[string]accountRec{}
	if data, err := os.ReadFile(AccountsPath()); err == nil {
		json.Unmarshal(data, &m)
	}
	return m
}

// cachedAccounts is the records for reading only, kept while the file is
// unchanged: the list asks for every session it draws.
func cachedAccounts() map[string]accountRec {
	m, _ := readCached(AccountsPath(), func(data []byte) (map[string]accountRec, bool) {
		m := map[string]accountRec{}
		return m, json.Unmarshal(data, &m) == nil
	})
	return m
}

// noted is the session accounts this process has written, so each is
// written once, not on every scan.
var noted sync.Map

// processOwner is one session's account as the scan saw its process.
type processOwner struct {
	owner     transcript.Owner
	procStart string
}

// NoteOwner remembers that session id runs on owner. Written only when it
// changes.
func NoteOwner(id string, o transcript.Owner) { noteOwner(id, processOwner{owner: o}) }

func noteOwner(id string, p processOwner) {
	o := p.owner
	if id == "" || !transcript.IsUUID(o.Account) || !transcript.IsUUID(o.Org) {
		return
	}
	if prev, ok := noted.Load(id); ok && prev == p {
		return
	}
	err := withAccounts(func(m map[string]accountRec) bool {
		if m[id].owner() == o && m[id].ProcStart == p.procStart && time.Since(m[id].At) < 24*time.Hour {
			return false
		}
		m[id] = accountRec{AccountUUID: o.Account, OrgUUID: o.Org, ProcStart: p.procStart, At: time.Now().UTC()}
		for k, r := range m {
			if time.Since(r.At) > accountKeep {
				delete(m, k)
			}
		}
		return true
	})
	if err == nil {
		noted.Store(id, p)
	}
}

// withAccounts changes the records under a flock, written through a unique
// temp file; f returns whether to save.
func withAccounts(f func(m map[string]accountRec) bool) error {
	path := AccountsPath()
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
	m := loadAccounts()
	if !f(m) {
		return nil
	}
	data, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "session-accounts-*.tmp")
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

// noteLiveOwners remembers the account each live session's process runs
// on, so the list, a resume and a restart know it whatever its transcript
// says.
func noteLiveOwners(found map[string]processOwner) {
	for id, p := range found {
		noteOwner(id, p)
	}
}

// processRun names one claude process for an account record: its session
// file's procStart, else (an older Claude Code writes none) its pid.
func processRun(pid int, procStart string) string {
	if procStart != "" {
		return procStart
	}
	return "pid " + strconv.Itoa(pid)
}

// ownerAt is the account the claude process whose session file is at path
// (session id, procStart) runs on: a cswap profile's login; else the
// transcript's latest session-owner when that process wrote it (laterOwner);
// else the default login, as it was when ccs first saw that process (a
// record of the same procStart), since cswap switch changes the default
// login under a running session. Zero when nothing says.
func ownerAt(path, id, procStart string) transcript.Owner {
	dir := filepath.Dir(path)
	if dir != GetSessionsDir() {
		return profileOwner(filepath.Dir(dir))
	}
	r := cachedAccounts()[id]
	if o := laterOwner(id, procStart, r); o.Known() {
		return o
	}
	if procStart != "" && r.ProcStart == procStart && r.owner().Known() {
		return r.owner()
	}
	l, _ := readLogin(DefaultClaudeJSON())
	return l.Owner
}

// runStart is when the claude process run (a procStart, ANSIC in UTC)
// started; for an older Claude Code's "pid N", when ccs first recorded it
// (r, when it is that run's record). ok false when nothing says.
func runStart(run string, r accountRec) (time.Time, bool) {
	if t, err := time.ParseInLocation(time.ANSIC, strings.Join(strings.Fields(run), " "), time.UTC); err == nil {
		return t, true
	}
	if run != "" && r.ProcStart == run && !r.At.IsZero() {
		return r.At, true
	}
	return time.Time{}, false
}

// ownerSince: a session-owner line whose latest earlier timestamp is after
// is later than the start of run. procStart is to the second, so a line
// within that second isn't counted: it could be the process before's.
func ownerSince(after time.Time, run string, r accountRec) bool {
	since, ok := runStart(run, r)
	return ok && !after.IsZero() && !after.Before(since.Add(time.Second))
}

// transcriptPaths keeps each live session's transcript path, so the scan
// doesn't list the projects folder for each one every tick.
var transcriptPaths sync.Map

func ownerTranscript(id string) string {
	if p, ok := transcriptPaths.Load(id); ok {
		if _, err := os.Stat(p.(string)); err == nil {
			return p.(string)
		}
	}
	p := transcript.TranscriptPath(id)
	if p != "" {
		transcriptPaths.Store(id, p)
	}
	return p
}

// laterOwner is session id's latest session-owner when its transcript shows
// it was written after the claude process run started, so by that process:
// Claude Code's own record of the account it runs on, which beats the
// default login as ccs read it when it first saw the process. r is the
// session's record. Zero otherwise.
func laterOwner(id, run string, r accountRec) transcript.Owner {
	if _, ok := runStart(run, r); !ok {
		return transcript.Owner{}
	}
	p := ownerTranscript(id)
	if p == "" {
		return transcript.Owner{}
	}
	if o, after := transcript.LatestOwner(p); o.Known() && ownerSince(after, run, r) {
		return o
	}
	return transcript.Owner{}
}

// ClaudeOwner is the account Claude Code session conv runs on, or last ran
// on: the account of the claude process ccs last saw it in, unless its
// transcript's latest session-owner was written since that process started;
// else its transcript's latest session-owner; else an older ccs's record of
// the cswap profile it ran in.
func ClaudeOwner(conv transcript.Conversation) transcript.Owner {
	r := cachedAccounts()[conv.SessionID]
	if r.fromProcess() {
		if conv.Owner.Known() && conv.Owner != r.owner() {
			if after, err := time.Parse(time.RFC3339Nano, conv.OwnerAfter); err == nil && ownerSince(after, r.ProcStart, r) {
				return conv.Owner
			}
		}
		return r.owner()
	}
	if conv.Owner.Known() {
		return conv.Owner
	}
	return r.owner()
}

// ResumeAccount is what to start Claude Code session id on, as --account
// takes it: its cswap slot number, or "" for claude itself (the default
// login is that account, or ccs can't tell and nothing says otherwise). An
// ErrAccount when the session ran on an account no cswap slot holds now, or
// an older record names an email several slots share.
func ResumeAccount(id string, o transcript.Owner) (string, error) {
	if r := cachedAccounts()[id]; !o.Known() && r.fromProcess() {
		o = r.owner() // where it last ran, over a transcript a resume elsewhere didn't add to
		if l := laterOwner(id, r.ProcStart, r); l.Known() {
			o = l // unless that process wrote a session-owner since it started
		}
	}
	if !o.Known() {
		if p := transcript.TranscriptPath(id); p != "" {
			o = transcript.OwnerOf(p)
		}
	}
	return resumeAccount(id, o)
}

// ResumeAccountOf is ResumeAccount for a parsed conversation, whose owner
// the parse already read: its transcript isn't read again.
func ResumeAccountOf(conv transcript.Conversation) (string, error) {
	return resumeAccount(conv.SessionID, ClaudeOwner(conv))
}

func resumeAccount(id string, o transcript.Owner) (string, error) {
	if !o.Known() {
		rec := cachedAccounts()[id]
		if o = rec.owner(); !o.Known() {
			if rec.Account == "" {
				return "", nil // never seen on another account
			}
			return resolveAccountName(rec.Account) // an older ccs's record
		}
	}
	if l, ok := readLogin(DefaultClaudeJSON()); ok && l.Owner == o {
		return "", nil // the default login is that account: claude itself
	}
	if s, ok := slotFor(o); ok {
		return strconv.Itoa(s.Number), nil
	}
	if _, _, ok := CswapSlots(); !ok {
		state.LogActivity("resume %s: it ran on another account than the default login, and there is no cswap to start it on that one", id)
		return "", nil
	}
	org := "an organisation"
	if l, ok := loginOf(o); ok && l.OrgName != "" {
		org = l.OrgName
	}
	return "", accountErr("session %s ran on an account in %s that no cswap slot holds: add it to cswap, or give the account to start it on", id, org)
}

// resolveAccountName is the --account to pass cswap for a: an email only one
// cswap slot has becomes that slot's number, so cswap never has to choose;
// an email several have is refused, naming them. Slot numbers, aliases and
// emails cswap has no record of pass as given.
func resolveAccountName(a string) (string, error) {
	if !strings.Contains(a, "@") {
		return a, nil
	}
	slots, _, ok := CswapSlots()
	if !ok {
		return a, nil
	}
	var match []CswapSlot
	for _, s := range slots {
		if strings.EqualFold(s.Email, a) {
			match = append(match, s)
		}
	}
	switch len(match) {
	case 0:
		return a, nil
	case 1:
		return strconv.Itoa(match[0].Number), nil
	}
	var names []string
	for _, s := range match {
		names = append(names, slotLabel(s))
	}
	return "", accountErr("%s is in %d cswap slots (%s): give the slot number", a, len(match), strings.Join(names, ", "))
}

// slotLabel is a slot as ccs shows it: "2 · Example Org".
func slotLabel(s CswapSlot) string {
	if s.OrgName == "" {
		return strconv.Itoa(s.Number)
	}
	return strconv.Itoa(s.Number) + " · " + s.OrgName
}

// checkAccount refuses an account cswap can't be given, or a launch that
// can't take one.
func checkAccount(o LaunchOpts) error {
	if o.Account == "" {
		return nil
	}
	if o.Codex || o.Agy {
		return errors.New("--account picks a claude.ai account for a Claude Code session: not with --codex or --agy")
	}
	if !AccountName.MatchString(o.Account) {
		return fmt.Errorf("account %q: give a cswap slot number, email or alias", o.Account)
	}
	if _, err := LookCswap(); err != nil {
		return fmt.Errorf("--account starts the session through cswap run, and cswap isn't installed: %v", err)
	}
	return nil
}

// ResumeArgs is the command that resumes Claude Code session conv: claude
// itself, or through cswap run on the slot holding the account it ran on,
// so a resume never puts it on another organisation by mistake. extra
// follows --resume id. An ErrAccount when ResumeAccount can't tell.
func ResumeArgs(claudePath string, conv transcript.Conversation, extra []string) ([]string, error) {
	args := append([]string{claudePath, "--resume", conv.SessionID}, extra...)
	o := ClaudeOwner(conv)
	if !o.Known() {
		o = transcript.Owner{} // ResumeAccount reads its transcript's tail: a copy not parsed whole
	}
	acct, err := ResumeAccount(conv.SessionID, o)
	if err != nil {
		return nil, err
	}
	if acct == "" || !AccountName.MatchString(acct) {
		return args, nil
	}
	cswap, err := LookCswap()
	if err != nil {
		return nil, accountErr("session %s ran on cswap account %s, and cswap isn't installed", conv.SessionID, acct)
	}
	state.LogActivity("resume %s: on account %s, through cswap run", conv.SessionID, acct)
	return append([]string{cswap, "run", acct, "--"}, args[1:]...), nil
}

// Account is the account a session runs on, the same shape for every agent:
// who (a cswap slot, an email, "API key", a Google Cloud project) and the
// plan or organisation. Name is "unknown" when the agent doesn't say.
type Account struct {
	Agent string `json:"agent"`          // claude, codex or agy
	Name  string `json:"name"`           // claude: "slot 2", or the login's email when no cswap slot holds it; codex: the login's email or "API key"; agy: "project <id>" or the Google account
	Plan  string `json:"plan,omitempty"` // claude: the organisation; codex: the plan; agy: Vertex AI and its location
	Slot  int    `json:"slot,omitempty"` // claude: the cswap slot, 0 when none holds it
}

// Unknown is Name for an account an agent doesn't expose.
const Unknown = "unknown"

// String is "<agent> · <account> · <plan>".
func (a Account) String() string {
	parts := []string{a.Agent, a.Name}
	if a.Plan != "" {
		parts = append(parts, a.Plan)
	}
	return strings.Join(parts, " · ")
}

// AccountOf is the account conv runs (or last ran) on, from what the agent
// itself records: Claude Code's session-owner lines against cswap's slots,
// Codex's login and the plan its rate limits name, agy's settings.
func AccountOf(conv transcript.Conversation) Account {
	switch conv.Kind {
	case transcript.KindCodex:
		return codexAccount(conv)
	case transcript.KindAgy:
		return agyAccount()
	}
	a := Account{Agent: "claude", Name: Unknown}
	o := ClaudeOwner(conv)
	if s, ok := slotFor(o); ok {
		a.Name, a.Plan, a.Slot = "slot "+strconv.Itoa(s.Number), s.OrgName, s.Number
	} else if l, ok := loginOf(o); ok && l.Email != "" {
		a.Name, a.Plan = l.Email, l.OrgName
	}
	return a
}

// LoginName is the account the Claude Code config claudeJSON (a
// .claude.json) is logged in as, as ccs shows it: "cswap slot 2 · Example
// Org" when a cswap slot holds it, else its email and organisation; "" when
// it can't tell.
func LoginName(claudeJSON string) string {
	l, ok := readLogin(claudeJSON)
	if !ok {
		return ""
	}
	if s, ok := slotFor(l.Owner); ok {
		return "cswap slot " + slotLabel(s)
	}
	if l.Email == "" {
		return ""
	}
	if l.OrgName != "" {
		return l.Email + " [" + l.OrgName + "]"
	}
	return l.Email
}

// OnDefaultLogin: conv is a Claude Code session on the account the default
// login is now (the cswap slot that's active), so the preview needn't say
// which account it runs on. False when ccs can't tell, and for Codex and
// agy, which keep one login each.
func OnDefaultLogin(conv transcript.Conversation) bool {
	if conv.Kind == transcript.KindCodex || conv.Kind == transcript.KindAgy {
		return false
	}
	o := ClaudeOwner(conv)
	l, ok := readLogin(DefaultClaudeJSON())
	return ok && o.Known() && l.Owner == o
}

// codexAuth is the login in Codex's auth.json: its mode, and the claims of
// its id token (email, plan). The tokens themselves are never kept.
type codexAuth struct {
	apiKey      bool
	email, plan string
}

func readCodexAuth() (codexAuth, bool) {
	return readCached(filepath.Join(transcript.CodexHome(), "auth.json"), func(data []byte) (codexAuth, bool) {
		var f struct {
			Mode   string  `json:"auth_mode"`
			APIKey *string `json:"OPENAI_API_KEY"`
			Tokens *struct {
				IDToken string `json:"id_token"`
			} `json:"tokens"`
		}
		if json.Unmarshal(data, &f) != nil {
			return codexAuth{}, false
		}
		var a codexAuth
		if f.Mode == "apikey" || (f.Tokens == nil && f.APIKey != nil && *f.APIKey != "") {
			a.apiKey = true
			return a, true
		}
		if f.Tokens == nil {
			return a, true
		}
		a.email, a.plan = idTokenClaims(f.Tokens.IDToken)
		return a, true
	})
}

// idTokenClaims reads a JWT's payload for the email and ChatGPT plan it
// states. The signature isn't checked: these are shown, never trusted.
func idTokenClaims(tok string) (email, plan string) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "", ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", ""
	}
	var c struct {
		Email string `json:"email"`
		Auth  struct {
			Plan string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(payload, &c) != nil {
		return "", ""
	}
	if e := transcript.CleanText(c.Email); emailRE.MatchString(e) {
		email = e
	}
	if planRE.MatchString(c.Auth.Plan) {
		plan = c.Auth.Plan
	}
	return email, plan
}

// planRE is a plan name's shape, as Codex states it.
var planRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// codexAccount is Codex's login (its CODEX_HOME's auth.json: Codex keeps one
// login for every thread) and the plan conv's own rate limits named, else
// the login's.
func codexAccount(conv transcript.Conversation) Account {
	a := Account{Agent: "codex", Name: Unknown, Plan: conv.Plan}
	auth, ok := readCodexAuth()
	switch {
	case !ok:
	case auth.apiKey:
		a.Name = "API key"
	case auth.email != "":
		a.Name = auth.email
	}
	if a.Plan == "" && ok {
		a.Plan = auth.plan
	}
	return a
}

// gcpProjectRE and gcpLocationRE are the shapes a Google Cloud project id
// and location take.
var (
	gcpProjectRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,61}[a-z0-9]$`)
	gcpLocationRE = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// agyLogin is what agy runs on: the Google Cloud project its settings send
// requests to (Vertex AI), else the Google account it's signed in as.
type agyLogin struct {
	project, location, email string
}

// agyAccount is agy's account: from its settings.json (gcp.project, its
// location) and Gemini's google_accounts.json (the active Google account).
// agy keeps one for every conversation and records none per conversation.
func agyAccount() Account {
	a := Account{Agent: "agy", Name: Unknown}
	s, _ := readCached(filepath.Join(transcript.AgyHome(), "settings.json"), func(data []byte) (agyLogin, bool) {
		var f struct {
			GCP struct {
				Project  string `json:"project"`
				Location string `json:"location"`
			} `json:"gcp"`
		}
		if json.Unmarshal(data, &f) != nil {
			return agyLogin{}, false
		}
		var l agyLogin
		if gcpProjectRE.MatchString(f.GCP.Project) {
			l.project = f.GCP.Project
			if gcpLocationRE.MatchString(f.GCP.Location) {
				l.location = f.GCP.Location
			}
		}
		return l, true
	})
	if s.project != "" {
		a.Name, a.Plan = "project "+s.project, strings.TrimSpace("Vertex AI "+s.location)
		return a
	}
	g, _ := readCached(filepath.Join(filepath.Dir(transcript.AgyHome()), "google_accounts.json"), func(data []byte) (agyLogin, bool) {
		var f struct {
			Active *string `json:"active"`
		}
		if json.Unmarshal(data, &f) != nil {
			return agyLogin{}, false
		}
		var l agyLogin
		if f.Active != nil {
			if e := transcript.CleanText(*f.Active); emailRE.MatchString(e) {
				l.email = e
			}
		}
		return l, true
	})
	if g.email != "" {
		a.Name, a.Plan = g.email, "Google account"
	}
	return a
}
