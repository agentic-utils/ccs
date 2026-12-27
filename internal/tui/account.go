package tui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/agentic-utils/ccs/internal/usage"
)

// The search row's account and allowance, and the account switcher (^T U).

// ---- allowance (GET /api/oauth/usage, the same numbers `/usage` shows) ----

var (
	allowanceURL = "https://api.anthropic.com/api/oauth/usage"
	// keychainRead returns Claude Code's stored OAuth credential JSON, nil if
	// there is none. A var so tests can inject it. Read-only: ccs never
	// refreshes or writes the credential.
	keychainRead = readClaudeCredential
)

const allowanceRefresh = time.Minute

// errAllowanceLogin means there's no usable token; Claude Code refreshes it.
var errAllowanceLogin = errors.New("open claude to refresh the allowance")

type allowanceLimit struct {
	Kind     string  `json:"kind"`
	Percent  float64 `json:"percent"`
	ResetsAt string  `json:"resets_at"`
}

type allowanceMsg struct {
	limits    []allowanceLimit
	err       error
	account   string
	key       string
	gemini    string
	installed []launchAgent
}

// Keep the identity and display label together. Two organisations can
// use one email address and even the same display name.
type allowanceLogin struct{ key, email, org string }

func claudeLogin() allowanceLogin {
	key, email, org := sessions.AccountLogin(sessions.DefaultClaudeJSON())
	return allowanceLogin{key, email, org}
}

func (l allowanceLogin) label() string {
	if l.email != "" && l.org != "" {
		return l.email + " [" + l.org + "]"
	}
	return l.email
}

// The phone setup form needs the address alone.
var accountEmail = func() string { return claudeLogin().email }

// claudeConfigHome is where Claude Code keeps its profile (CLAUDE_CONFIG_DIR
// moves it, e.g. cswap).
func claudeConfigHome() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// keychainService names this profile's Keychain item the way Claude Code
// does: a hash of the raw CLAUDE_CONFIG_DIR (or CLAUDE_SECURESTORAGE_CONFIG_DIR
// when set, empty meaning the default). ponytail: Claude Code NFC-normalises
// the path first; that needs golang.org/x/text, so a non-NFC path (rare: only
// decomposed accents) would read the wrong item and show the login message.
func keychainService() string {
	const base = "Claude Code-credentials"
	cfg, ok := os.LookupEnv("CLAUDE_SECURESTORAGE_CONFIG_DIR")
	if !ok {
		cfg = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if cfg == "" {
		return base
	}
	sum := sha256.Sum256([]byte(cfg))
	return base + "-" + hex.EncodeToString(sum[:])[:8]
}

// keychainAccount mirrors Claude Code's username lookup: $USER, else the OS user.
func keychainAccount() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "user"
}

// readClaudeCredential reads the credential from the login Keychain on macOS,
// falling back to the profile's .credentials.json (where Claude Code writes
// when the Keychain is unusable, and on other platforms).
func readClaudeCredential() ([]byte, error) {
	if runtime.GOOS == "darwin" {
		out, err := proc.RunBounded(5*time.Second, nil, "/usr/bin/security", "find-generic-password",
			"-s", keychainService(), "-a", keychainAccount(), "-w")
		if err == nil {
			return out, nil
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 44 { // 44: item not found
			return nil, fmt.Errorf("keychain: %w", err)
		}
	}
	data, err := os.ReadFile(filepath.Join(claudeConfigHome(), ".credentials.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	return data, err
}

// fetchAllowance reads the stored token and asks Anthropic for the live
// 5-hour and weekly utilisation. An expired or missing token is reported as
// errAllowanceLogin rather than refreshed: refreshing would mean writing
// Claude Code's credential, which ccs never does.
func fetchAllowance(now time.Time) ([]allowanceLimit, error) {
	raw, err := keychainRead()
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errAllowanceLogin
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // epoch ms
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &creds); err != nil {
		return nil, fmt.Errorf("reading the stored credential: %w", err)
	}
	oa := creds.ClaudeAiOauth
	if oa.AccessToken == "" || (oa.ExpiresAt > 0 && now.UnixMilli() >= oa.ExpiresAt) {
		return nil, errAllowanceLogin
	}
	req, err := http.NewRequest(http.MethodGet, allowanceURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+oa.AccessToken)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", "claude-cli/cache-monitor")
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errAllowanceLogin
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("allowance: HTTP %d", resp.StatusCode)
	}
	return decodeAllowance(resp.Body)
}

func decodeAllowance(r io.Reader) ([]allowanceLimit, error) {
	var body struct {
		Limits []struct {
			Kind     string   `json:"kind"`
			Percent  *float64 `json:"percent"`
			ResetsAt string   `json:"resets_at"`
		} `json:"limits"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("allowance: %w", err)
	}
	var limits []allowanceLimit
	for _, l := range body.Limits {
		if l.Percent != nil {
			limits = append(limits, allowanceLimit{Kind: l.Kind, Percent: *l.Percent, ResetsAt: l.ResetsAt})
		}
	}
	return limits, nil
}

// readAllowance is fetchAllowance, kept for ccs usage and ^T E: how the
// percentages moved says whether they last.
func readAllowance(login func() allowanceLogin, fetch func(time.Time) ([]allowanceLimit, error)) allowanceMsg {
	before := login()
	limits, err := fetch(time.Now())
	current := login()
	msg := allowanceMsg{account: current.label(), key: current.key, limits: limits, err: err}
	if current != before {
		msg.limits, msg.err = nil, errors.New("Claude account changed while checking the allowance")
		return msg
	}
	if err != nil || current.key == "" {
		return msg
	}
	r := usage.Reading{At: time.Now(), Account: current.key}
	for _, l := range limits {
		at, _ := time.Parse(time.RFC3339, l.ResetsAt)
		switch l.Kind {
		case "session":
			r.Session = usage.Limit{Percent: l.Percent, Resets: at, Measured: true}
		case "weekly_all":
			r.Week = usage.Limit{Percent: l.Percent, Resets: at, Measured: true}
		}
	}
	if r.Session.Known() || r.Week.Known() {
		if err := usage.NoteReading(r); err != nil {
			state.LogActivity("usage: the allowance wasn't kept: %v", err)
		}
	}
	return msg
}

// A previous login's report may still be computing. Discard its result
// before running another, so an older result cannot replace the new one.
func (m *model) clearAllowance() {
	m.account, m.allowanceKey, m.allowance, m.allowanceErr = "", "", nil, nil
	u := &m.usage
	*u = usageState{open: u.open, period: u.period, flat: u.flat, loading: u.loading, stale: u.loading}
}

// allowanceCmd fetches the allowance at most once a minute.
func (m *model) allowanceCmd() tea.Cmd {
	if m.allowanceLoading || time.Since(m.allowanceAt) < allowanceRefresh {
		return nil
	}
	m.allowanceLoading = true
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = allowanceMsg{err: fmt.Errorf("internal error, logged to %s", transcript.WorkerPanicLog())}
			}
		}()
		out := readAllowance(claudeLogin, fetchAllowance)
		g := accountOf(transcript.Conversation{Kind: transcript.KindAgy}).Name
		if g == sessions.Unknown {
			g = ""
		}
		out.gemini, out.installed = g, availableAgents()
		return out
	}
}

// gaugeColour grades an allowance gauge like claude-dashboard: green <= 70,
// yellow <= 80, amber <= 90, red <= 95, flashing red above.
func gaugeColour(pct float64) (string, bool) {
	switch {
	case pct > 95:
		return "1;31", true
	case pct > 90:
		return "31", false
	case pct > 80:
		return "38;5;208", false
	case pct > 70:
		return "33", false
	}
	return "32", false
}

// ---- account switcher (Ctrl+X U), backed by the cswap CLI ----

// cswapAccount is one entry of `cswap list --json`.
type cswapAccount struct {
	Number           int         `json:"number"`
	Email            string      `json:"email"`
	OrganizationName string      `json:"organizationName"`
	Active           bool        `json:"active"`
	UsageStatus      string      `json:"usageStatus"`
	Usage            *cswapUsage `json:"usage"`
	LastGoodUsage    *cswapUsage `json:"lastGoodUsage"`
}

type cswapUsage struct {
	FiveHour *struct {
		Pct *float64 `json:"pct"`
	} `json:"fiveHour"`
	SevenDay *struct {
		Pct *float64 `json:"pct"`
	} `json:"sevenDay"`
}

type acctListMsg struct {
	accts []cswapAccount
	err   error
}

type acctActionMsg struct {
	what, done string
	err        error
}

// cswapPath finds the cswap binary; "" means the switcher isn't available.
// A var so tests can point it at a fake.
var cswapPath = func() string {
	p, _ := exec.LookPath("cswap")
	return p
}

// cswapUsageLabel is "5h 20% · 7d 56%" for an account, as claude-dashboard
// shows it: live usage, else the last good reading, "re-login" if cswap needs
// a fresh login to read it.
func cswapUsageLabel(a cswapAccount) string {
	if a.UsageStatus == "relogin_required" {
		return "re-login"
	}
	u := a.Usage
	if u == nil {
		u = a.LastGoodUsage
	}
	if u == nil {
		return ""
	}
	var parts []string
	if u.FiveHour != nil && u.FiveHour.Pct != nil {
		parts = append(parts, fmt.Sprintf("5h %.0f%%", *u.FiveHour.Pct))
	}
	if u.SevenDay != nil && u.SevenDay.Pct != nil {
		parts = append(parts, fmt.Sprintf("7d %.0f%%", *u.SevenDay.Pct))
	}
	return strings.Join(parts, " · ")
}

func (m model) openAccounts() (tea.Model, tea.Cmd) {
	m.acctOpen = true
	if m.acctBusy {
		return m, nil
	} // reopening while the current command is still running
	m.acctReadOnly = cswapPath() == ""
	if m.acctReadOnly {
		m.accts = nil
		m.acctMsg = "install cswap to switch Claude accounts"
		return m, nil
	}
	m.acctMsg, m.acctCursor = "", 0
	return m, m.acctListCmd()
}

// acctListCmd reads `cswap list --json` off the UI goroutine.
func (m *model) acctListCmd() tea.Cmd {
	bin := cswapPath()
	// Account numbers are meaningful only in the list that supplied them.
	m.accts = nil
	m.acctReadOnly = false
	m.acctBusy = true
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = acctListMsg{err: fmt.Errorf("internal error, logged to %s", transcript.WorkerPanicLog())}
			}
		}()
		out, err := proc.RunBounded(15*time.Second, nil, bin, "list", "--json")
		if err != nil {
			return acctListMsg{err: err}
		}
		var list struct {
			ActiveAccountNumber int            `json:"activeAccountNumber"`
			Accounts            []cswapAccount `json:"accounts"`
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return acctListMsg{err: fmt.Errorf("unexpected output: %w", err)}
		}
		for i := range list.Accounts { // either marker means active
			if list.Accounts[i].Number == list.ActiveAccountNumber {
				list.Accounts[i].Active = true
			}
		}
		return acctListMsg{accts: list.Accounts}
	}
}

// cswapActionCmd runs a cswap command that changes the live login (switch,
// add), detached so it can't prompt behind the TUI.
func (m *model) cswapActionCmd(what, done string, args ...string) tea.Cmd {
	bin := cswapPath()
	m.acctMissed = ""
	m.acctBusy, m.acctMsg = true, what+"…"
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				transcript.RecoverWorkerValue(r)
				msg = acctActionMsg{what: what, err: fmt.Errorf("internal error, logged to %s", transcript.WorkerPanicLog())}
			}
		}()
		out, err := proc.RunCommand(60*time.Second, nil, true, bin, args...)
		if err != nil && !errors.Is(err, proc.ErrTimedOut) {
			if lines := strings.Split(strings.TrimSpace(string(out)), "\n"); lines[len(lines)-1] != "" {
				err = errors.New(transcript.AnsiCodes.ReplaceAllString(lines[len(lines)-1], ""))
			}
		}
		return acctActionMsg{what: what, done: done, err: err}
	}
}

// acctKey handles keys while the switcher is open; it owns the keyboard.
func (m model) acctKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch {
	case key == "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case key == "esc":
		m.acctOpen = false
		m.acctMissed = ""
		return m, nil
	case m.acctReadOnly:
		return m, nil
	case m.acctBusy: // one cswap command at a time
		return m, nil
	case key == "up" || key == "ctrl+p":
		m.acctCursor = max(m.acctCursor-1, 0)
	case key == "down" || key == "ctrl+n":
		m.acctCursor = min(m.acctCursor+1, max(len(m.accts)-1, 0))
	case key == "enter":
		if m.acctCursor < len(m.accts) {
			return m, m.switchTo(m.accts[m.acctCursor])
		}
	case key == "+":
		stats.Record("tui.account_add", stats.Key)
		return m, m.cswapActionCmd("adding the current login", "Added the current login", "add")
	case len(key) == 1 && key[0] >= '1' && key[0] <= '9':
		n := int(key[0] - '0')
		for i, a := range m.accts {
			if a.Number == n {
				m.acctCursor = i
				return m, m.switchTo(a)
			}
		}
		m.acctMsg = fmt.Sprintf("✗ no account %d", n)
	}
	return m, nil
}

func (m *model) switchTo(a cswapAccount) tea.Cmd {
	label := fmt.Sprintf("Claude account %d · %s", a.Number, a.Email)
	if a.OrganizationName != "" {
		label += " [" + a.OrganizationName + "]"
	}
	label = strings.Join(strings.Fields(transcript.CleanText(label)), " ")
	if a.Active {
		m.acctMsg = label + " is already active"
		return nil
	}
	stats.Record("tui.account_switch", stats.Key)
	return m.cswapActionCmd("switching to "+label, "Switched to "+label, "switch", strconv.Itoa(a.Number))
}

// acctPopup renders the switcher; View overlays it on any screen.
func (m model) acctPopup() string {
	g := m.geminiLogin
	if g == "" {
		g = "not known"
	}
	// Use the same login as the session preview. The plan recorded in
	// a selected transcript can belong to an earlier login.
	a := accountOf(transcript.Conversation{Kind: transcript.KindCodex})
	codex := a.Name
	if codex == "" || codex == sessions.Unknown {
		codex = "not known"
	} else if a.Plan != "" {
		codex += " · " + a.Plan
	}
	const heading = "\033[1mAgent accounts\033[0m"
	logins := []string{"Claude " + m.account, "Codex " + codex, "Gemini " + g}
	head := []string{heading, ""}
	if m.acctReadOnly && m.acctMissed != "" {
		head = append(head, wrapPlain(m.acctMissed, max(10, m.width-10))...)
	}
	head = append(head, logins...)
	head = append(head, "")
	if m.acctReadOnly {
		return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Render(strings.Join(head, "\n") + "\n" + m.acctMsg + " · Esc close")
	}

	keys := hints(keyEsc, "close")
	if !m.acctBusy {
		keys = hints("1-9 / ↑↓ "+keyEnter, "switch", "+", "add current login", keyEsc, "close")
	}
	padX := 3
	if m.width < 64 {
		padX = 1
	}
	w := max(1, m.width-2*padX-2)
	if ansi.StringWidth(keys) > w && !m.acctBusy {
		keys = hints("↑↓ "+keyEnter, "switch", "+", "add", keyEsc, "close")
	}
	var notices []string
	for _, msg := range []string{m.acctMissed, m.acctMsg} {
		if msg != "" {
			notices = append(notices, wrapPlain(msg, max(w, 10))...)
		}
	}
	if len(m.accts) == 0 {
		if m.acctBusy {
			notices = append(notices, "reading accounts…")
		} else {
			notices = append(notices, "no accounts yet: + adds the current login")
		}
	}
	// The overlay leaves the top row free. Spend the rest on the
	// selection, the result of the last switch and the keys before padding.
	padY := 1
	room := m.height - 3 // two borders and the top row
	if len(head)+len(m.accts)+len(notices)+5 > room {
		padY = 0
		head = append([]string{heading}, logins...)
		if len(head)+len(notices)+3 > room {
			head = nil
		}
	}
	room -= 2*padY + len(head) + 2 // heading and keys
	if padY != 0 {
		room-- // blank before keys
	}
	if len(notices) > max(1, room-1) {
		notices = clampLines(strings.Join(notices, " "), max(w, 10), max(1, room-1))
	}
	n := min(len(m.accts), max(1, room-len(notices)))
	first := min(max(0, m.acctCursor-n/2), len(m.accts)-n)
	title := "Claude accounts"
	if n < len(m.accts) {
		title += fmt.Sprintf(" · %d of %d", m.acctCursor+1, len(m.accts))
	}
	lines := append(head, title)
	emailW, orgW := 0, 0
	for _, a := range m.accts {
		emailW = max(emailW, lipgloss.Width(a.Email))
		orgW = max(orgW, lipgloss.Width(transcript.Truncate(a.OrganizationName, 30)))
	}
	for i := first; i < first+n; i++ {
		a := m.accts[i]
		mark := "  "
		if a.Active {
			mark = "\033[32m●\033[0m "
		}
		row := fmt.Sprintf("%s%d  %s  \033[90m%s\033[0m  %s", mark, a.Number,
			padRight(a.Email, emailW), padRight(transcript.Truncate(a.OrganizationName, 30), orgW), cswapUsageLabel(a))
		if i == m.acctCursor {
			row = "\033[7m" + transcript.AnsiCodes.ReplaceAllString(row, "") + "\033[0m"
		}
		lines = append(lines, row)
	}
	lines = append(lines, notices...)
	if padY != 0 {
		lines = append(lines, "")
	}
	lines = append(lines, "\033[90m"+keys+"\033[0m")
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, w, "…")
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(padY, padX).
		Render(strings.Join(lines, "\n"))
}

// searchRowParts splits the search row into the search box plus padding, the
// account/allowance summary, and the match count, so a click can tell where
// the account email is.
func (m model) searchRowParts() (prefix, usage, count string) {
	prefix, usage, count, _ = m.searchRowLayout()
	return
}

func (m model) searchRowLayout() (prefix, usage, count string, offset int) {
	count = fmt.Sprintf("(%d/%d)", len(m.filtered), len(m.items))
	usage, offset = m.agentSummary(m.width - 49 - len(count))
	if usage == "" && errors.Is(m.allowanceErr, errAllowanceLogin) {
		usage = "open Claude to see usage"
	}
	if hint := m.filterHint(m.width - 2 - 2 - 40 - len(count) - 1 - 3); hint != "" {
		offset = -1
		usage = hint // in the account's place while a filter's value is typed
	}
	if room := m.width - 2 - 2 - 40 - len(count) - 2 - 3; lipgloss.Width(usage) > room { // the count stays whole
		usage = ansi.Truncate(usage, max(room, 0), "…")
	}
	if usage != "" {
		usage += "   "
	}
	pad := m.width - 2 - 2 - 40 - lipgloss.Width(usage) - len(count) - 1 // 2 for indent, 2 for "> ", 40 for textInput, -1 to shift left
	search := m.textInput
	if !m.searchHasKeys() {
		search.Blur() // typing goes to a message box or a held menu; one cursor on screen
	}
	return "  " + search.View() + strings.Repeat(" ", max(pad, 1)), usage, count, offset
}

// filterHint is the values a search filter takes while its value is being
// typed ("is:", "pr:re"), dim, at most w wide: "is: waiting asked busy …".
// While a message box or a question has the keyboard, how to get back to the
// search typed. "" otherwise.
func (m model) filterHint(w int) string {
	if w < 10 {
		return ""
	}
	if !m.searchHasKeys() { // a message box or a question has them
		if m.textInput.Value() == "" || m.popupOpen() {
			return ""
		}
		return "\033[90m" + transcript.Truncate(keyEsc+": back to this search", w) + "\033[0m"
	}
	if p := patternFor(sessionQuery(m.searchQuery()).Free()); p != nil {
		if p.err != nil {
			return "\033[31m" + transcript.Truncate("Invalid pattern: "+strings.TrimPrefix(p.err.Error(), "error parsing regexp: "), w) + "\033[0m"
		}
	}
	key, values := transcript.PendingFilter(m.textInput.Value())
	if key == "" && m.apart {
		return "\033[90m" + transcript.Truncate("no one message has all of these words", w) + "\033[0m"
	}
	if key == "" {
		return ""
	}
	return "[90m" + transcript.Truncate(key+": "+strings.Join(values, " "), w) + "[0m"
}

// searchHasKeys: typing goes to the search, so it draws its cursor; not
// while the message box or a question has the keys.
func (m model) searchHasKeys() bool {
	return !m.tabQuestion() && !m.chatFocus && !m.heldKeysActive()
}

// accountSpan is the screen columns [start, end) of the account email in the
// search row, or ok=false when it isn't shown.
func (m model) accountSpan() (start, end int, ok bool) {
	if m.account == "" || m.prompting() {
		return 0, 0, false
	}
	prefix, _, _, offset := m.searchRowLayout()
	if offset < 0 {
		return 0, 0, false
	}
	start = lipgloss.Width(prefix) + offset
	return start, start + lipgloss.Width(m.account), true
}

// resetLabel is a reset time as "ends 14:10" today or "ends Mon 09:00".
func resetLabel(iso string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return ""
	}
	lt := t.Local()
	if lt.Format("2006-01-02") == now.Local().Format("2006-01-02") {
		return "ends " + lt.Format("15:04")
	}
	return "ends " + lt.Format("Mon 15:04")
}
