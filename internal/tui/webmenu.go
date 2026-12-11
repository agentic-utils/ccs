package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
)

// ^T B's menu rows (webMenuRows): what each one does to the web UI.
const (
	webRowOpen = "open" // open the page in the browser, turning it on first if it's off
	webRowOn   = "on"   // turn it on without opening a page (only while off)
	webRowOff  = "off"  // stop serving (only while on)
)

// webRowFeatures count each row's choice.
var webRowFeatures = map[string]stats.Feature{webRowOpen: "tui.web_open", webRowOn: "tui.web_on", webRowOff: "tui.web_off"}

// webMenuRows are ^T B's rows for the web UI as it is now: open first,
// then turn it on (while off) or off (while on).
func (m model) webMenuRows() []string {
	if m.webOn {
		return []string{webRowOpen, webRowOff}
	}
	return []string{webRowOpen, webRowOn}
}

// webRowText says what a row does.
func (m model) webRowText(row string) string {
	switch row {
	case webRowOpen:
		if m.webOn {
			return "Open in browser"
		}
		return "Open in browser (turns it on first)"
	case webRowOn:
		return "Turn on without opening"
	case webRowOff:
		return "Turn off (any open page stops)"
	}
	return row
}

// webMenuPopup is ^T B's menu, every time ^T B is pressed, on or off.
func (m model) webMenuPopup() string {
	var b strings.Builder
	b.WriteString("\033[1mWeb UI: this ccs in a browser on this Mac\033[0m\n")
	if m.webOn {
		b.WriteString("\033[90mon; it starts with ccs while on\033[0m\n\n")
	} else {
		b.WriteString("\033[90moff\033[0m\n\n")
	}
	rows := m.webMenuRows()
	for i, r := range rows {
		row := fmt.Sprintf("%d %s", i+1, m.webRowText(r))
		if i == m.webMenuCursor {
			row = "\033[1m› " + row + "\033[0m"
		} else {
			row = "  " + row
		}
		b.WriteString(row + "\n")
	}
	b.WriteString("\n\033[90m" + hints("↑↓", "move", keyEnter, "choose", fmt.Sprintf("1-%d", len(rows)), "pick", keyEsc, "leave it as it is") + "\033[0m")
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("39")).
		Padding(1, 3).
		Render(b.String())
}

// openWebMenu is ^T B: the menu, on or off, the cursor on Open.
func (m *model) openWebMenu() {
	m.webMenuOpen, m.webMenuCursor = true, 0
}

// webMenuKey handles a key while ^T B's menu is open.
func (m model) webMenuKey(k string) (tea.Model, tea.Cmd) {
	rows := m.webMenuRows()
	pick := -1
	switch k {
	case "esc", "^t b":
		m.webMenuOpen = false
	case "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "up", "ctrl+p", "k":
		m.webMenuCursor = max(m.webMenuCursor-1, 0)
	case "down", "ctrl+n", "j":
		m.webMenuCursor = min(m.webMenuCursor+1, len(rows)-1)
	case "enter":
		pick = m.webMenuCursor
	default:
		if len(k) == 1 && k[0] >= '1' && int(k[0]-'1') < len(rows) {
			pick = int(k[0] - '1')
		}
	}
	if pick < 0 {
		return m, nil
	}
	m.webMenuOpen = false
	row := rows[pick]
	stats.Record(webRowFeatures[row], stats.Key)
	switch row {
	case webRowOpen:
		m.webTurnOn(true)
	case webRowOn:
		m.webTurnOn(false)
	case webRowOff:
		return m, m.webTurnOff()
	}
	return m, nil
}

// webTurnOn starts the web UI, if it isn't running, and saves that, so ccs
// starts it with itself; open also opens the page in the browser.
func (m *model) webTurnOn(open bool) {
	s, err := webStart("", "")
	if err != nil {
		m.errorMsg = "Couldn't start the web UI: " + err.Error()
		return
	}
	was := m.webOn
	if !was {
		m.webOn = true
		saveSettings(m.settings())
	}
	switch {
	case open:
		webOpen(s.link())
		if was {
			m.note("Opened the web UI in your browser: " + s.link())
		} else {
			m.note("Web UI on, this Mac only, opened in your browser: " + s.link() + " (it starts with ccs while on; ^T B turns it off)")
		}
	case !was:
		m.note("Web UI on, this Mac only, not opened: " + s.link() + " (it starts with ccs while on; ^T B opens it)")
	}
}

// webByeWait is how long a turned-off web UI keeps serving, so each open
// page's stream can tell it it was turned off (webServer.bye) rather than
// leaving it to reconnect to nothing. A few webTicks.
var webByeWait = 4 * webTick

// webTurnOff stops serving and saves that. Open pages, the one the menu
// was chosen from included, are told it was turned off and stop
// reconnecting; then, after webByeWait, the server closes.
func (m *model) webTurnOff() tea.Cmd {
	m.webOn = false
	saveSettings(m.settings())
	m.note("Web UI off (^T B turns it on again)")
	webMu.Lock()
	s := webSrv
	webMu.Unlock()
	if s == nil {
		return nil
	}
	s.bye.Store(true)
	state.LogActivity("web: turning off")
	return func() tea.Msg {
		time.Sleep(webByeWait)
		webStopIfBye(s)
		return nil
	}
}

// webStopIfBye stops s if it is still the running web UI and still turning
// off: turned on again meanwhile (webStart clears bye), it keeps serving.
func webStopIfBye(s *webServer) {
	webMu.Lock()
	if webSrv != s || !s.bye.Load() { // checked and cleared under one lock, so webStart can't slip between
		webMu.Unlock()
		return
	}
	webSrv = nil
	webMu.Unlock()
	s.srv.Close()
	state.LogActivity("web: stopped")
}
