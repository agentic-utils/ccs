package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Sessions on another claude.ai account. `cswap run <account> -- <claude
// args>` starts claude with CLAUDE_CONFIG_DIR set to that account's profile,
// <cswap backup>/sessions/<n>-<email>/. The profile shares projects/ with
// ~/.claude (a link), so transcripts are where ccs reads them, but Claude
// Code writes the session file (<pid>.json, its socket's key) into the
// profile's own sessions/ folder. ccs reads those folders too, so such a
// session is live in the list like any other, and remembers the account
// each one ran on, so a resume or restart starts it on the same account.

// ProfileHomes is every cswap account profile: the folder that is
// CLAUDE_CONFIG_DIR for a `cswap run` session. Stubbed in tests.
var ProfileHomes = func() []string {
	home, _ := os.UserHomeDir()
	dirs, _ := filepath.Glob(filepath.Join(home, ".claude-swap-backup", "sessions", "*"))
	return dirs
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

// AccountOf is the claude.ai account pid's session runs on, as cswap run
// knows it: the email its profile is logged in as, else the profile's slot
// number. "" for a session on the default login, or none.
func AccountOf(pid int) string {
	path := sessionFilePath(pid)
	dir := filepath.Dir(path)
	if dir == GetSessionsDir() {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return cachedProfileAccount(filepath.Dir(dir))
}

// profileAccount is the account a cswap profile folder is for: the email in
// its .claude.json (stable when slots are renumbered), else the slot number
// that starts the folder's name (<n>-<email slug>).
func profileAccount(home string) string {
	var cfg struct {
		OAuthAccount struct {
			Email string `json:"emailAddress"`
		} `json:"oauthAccount"`
	}
	if data, err := os.ReadFile(filepath.Join(home, ".claude.json")); err == nil && json.Unmarshal(data, &cfg) == nil && AccountName.MatchString(cfg.OAuthAccount.Email) {
		return cfg.OAuthAccount.Email
	}
	base := filepath.Base(home)
	for i, r := range base {
		if r < '0' || r > '9' {
			if i > 0 && r == '-' {
				return base[:i]
			}
			break
		}
	}
	return ""
}

// profileAccounts caches profileAccount by folder: a profile's login
// doesn't change under it, and its .claude.json is large.
var profileAccounts sync.Map

func cachedProfileAccount(home string) string {
	if a, ok := profileAccounts.Load(home); ok {
		return a.(string)
	}
	a := profileAccount(home)
	if a != "" {
		profileAccounts.Store(home, a)
	}
	return a
}

// accountRec is the account one session last ran on.
type accountRec struct {
	Account string    `json:"account"`
	At      time.Time `json:"at"`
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

// AccountFor is the account session id last ran on, "" for the default
// login or one ccs never saw.
func AccountFor(id string) string {
	if id == "" {
		return ""
	}
	return loadAccounts()[id].Account
}

// noted is the session accounts this process has written, so each is
// written once, not on every scan.
var noted sync.Map

// NoteAccount remembers that session id runs on account ("" for the default
// login, which forgets a record). Written only when it changes.
func NoteAccount(id, account string) {
	if id == "" {
		return
	}
	if prev, ok := noted.Load(id); ok && prev == account {
		return
	}
	err := withAccounts(func(m map[string]accountRec) bool {
		if account == "" {
			if _, ok := m[id]; !ok {
				return false
			}
			delete(m, id)
			return true
		}
		if m[id].Account == account && time.Since(m[id].At) < 24*time.Hour {
			return false
		}
		m[id] = accountRec{Account: account, At: time.Now().UTC()}
		for k, r := range m {
			if time.Since(r.At) > accountKeep {
				delete(m, k)
			}
		}
		return true
	})
	if err == nil {
		noted.Store(id, account)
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

// noteProfileSessions remembers the account of each session whose file is
// in a cswap profile, so a resume after it ends goes to the same account.
func noteProfileSessions(found map[string]string) {
	for id, acct := range found {
		if acct != "" {
			NoteAccount(id, acct)
		}
	}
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

// ResumeArgs is the command that resumes Claude Code session id: claude
// itself, or through cswap run on the account it last ran on, so a resume
// never puts it on the default login by mistake. extra follows --resume id.
func ResumeArgs(claudePath, id string, extra []string) []string {
	args := append([]string{claudePath, "--resume", id}, extra...)
	acct := AccountFor(id)
	if acct == "" || !AccountName.MatchString(acct) {
		return args
	}
	cswap, err := LookCswap()
	if err != nil {
		return args
	}
	state.LogActivity("resume %s: on account %s, through cswap run", id, acct)
	return append([]string{cswap, "run", acct, "--"}, args[1:]...)
}
