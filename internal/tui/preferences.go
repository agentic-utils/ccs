package tui

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type preferences struct {
	cursor  int
	filter  string
	typing  bool
	warning string
}
type preference struct {
	group, id, name, tip string
	value                func(model) string
	change               func(*model, int) tea.Cmd
	open                 func(*model)
}

func nextChoice(options []string, v string, d int) string {
	return options[(max(0, slices.Index(options, v))+d+len(options))%len(options)]
}
func prefOn(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
func (m *model) preferenceError(err error) {
	if err != nil {
		m.prefs.warning = err.Error()
	}
}
func openFocusOptions(m *model) {
	m.autoFocusOpen = true
	m.autoFocusCursor = slices.Index(focusRows, m.focusNow())
}
func openRemoteOptions(m *model) { m.rcOpen = true }

func preferenceRows() []preference {
	return []preference{
		{"When a session needs you", "auto_focus", "Auto-focus", "Switch to a waiting session once you stop typing.",
			func(m model) string { return prefOn(m.autoFocus) },
			func(m *model, d int) tea.Cmd {
				m.autoFocus = !m.autoFocus
				m.focusHeld = ""
				saveSettings(m.settings())
				return nil
			}, openFocusOptions},
		{"When a session needs you", "auto_focus_target", "Focus target", "Choose ccs, the session tab or both.",
			func(m model) string { return m.focusTarget() },
			func(m *model, d int) tea.Cmd {
				m.autoFocusTarget = nextChoice(focusTargets, m.focusTarget(), d)
				m.focusHeld = ""
				saveSettings(m.settings())
				return nil
			}, openFocusOptions},
		{"When a session needs you", "notify", "Notifications", "Alert you while away. Mac also sends a terminal alert.",
			func(m model) string { return cmp.Or(m.notify, "off") },
			func(m *model, d int) tea.Cmd { m.setNotify(nextChoice(notifyModes, m.notify, d)); return nil }, func(m *model) { m.notifyOpen = true; m.notifyCursor = max(0, slices.Index(notifyModes, m.notify)) }},
		{"When a session needs you", "no_away_summary", "Away summary", "Show what happened when you come back.",
			func(m model) string { return prefOn(!m.away.off) },
			func(m *model, d int) tea.Cmd { m.away.off = !m.away.off; saveSettings(m.settings()); return nil }, nil},
		{"Updates", "auto_update", "Auto-update", "Install new ccs releases while you are away.",
			func(m model) string { return prefOn(m.autoUpdate) },
			func(m *model, d int) tea.Cmd { return m.changeAutoUpdate() }, nil},
		{"Updates", "restart_outdated", "Auto-restart", "Restart idle Claude sessions after an upgrade (tmux only).",
			func(m model) string { return prefOn(m.restartOutdated) },
			func(m *model, d int) tea.Cmd { return m.toggleOutdated() }, nil},
		{"List and conversation", "hide_sidebar", "Hide list", "Give the conversation the full width.",
			func(m model) string { return prefOn(m.hideSidebar) },
			func(m *model, d int) tea.Cmd { m.toggleList(); return nil }, nil},
		{"List and conversation", "list_offset", "List width", "Adjust the divider in columns. Enter opens resize mode.",
			func(m model) string { return fmt.Sprint(sidebarSized(m.width, m.sidebarOffset)) },
			func(m *model, d int) tea.Cmd {
				m.setSidebarWidth(sidebarSized(m.width, m.sidebarOffset)+d, 0)
				saveSettings(m.settings())
				return nil
			}, (*model).startResize},
		{"List and conversation", "real_pane", "Real pane", "Use the live tmux pane beside the list.",
			func(m model) string { return prefOn(m.realPane) },
			func(m *model, d int) tea.Cmd {
				if m.fromPage {
					m.prefs.warning = "Use the terminal to change the real pane."
					return nil
				}
				return m.toggleRealPane()
			}, nil},
		{"List and conversation", "show_steps", "Show steps", "Expand tool calls in each turn.",
			func(m model) string { return prefOn(!m.foldSteps) },
			func(m *model, d int) tea.Cmd { m.toggleSteps(); return nil }, nil},
		{"List and conversation", "header_open", "Show details", "Expand the conversation header.",
			func(m model) string { return prefOn(!m.headerCollapsed) },
			func(m *model, d int) tea.Cmd { m.toggleHeader(); return nil }, nil},
		{"New sessions", "launch_agent", "Agent", "Choose the preferred agent for new sessions.",
			func(m model) string { return cmp.Or(m.launchAgent, "claude") },
			func(m *model, d int) tea.Cmd {
				m.launchAgent = nextChoice([]string{"claude", "codex", "agy"}, m.launchAgent, d)
				saveSettings(m.settings())
				return nil
			}, nil},
		{"New sessions", "remote_control", "Remote Control", "Enter opens the menu for Claude launches and resumes.",
			func(m model) string { return prefOn(m.remoteControl) },
			nil, openRemoteOptions},
		{"New sessions", "agy_trusted_roots", "Trusted agy folders", "Edit agy_trusted_roots in settings.json to change trust.",
			func(m model) string { return fmt.Sprint(len(state.AgyTrustedRoots())) },
			nil, nil},
		{"Browser and phone", "web", "Browser on this Mac", "Enter opens the browser menu for this Mac.",
			func(m model) string { return prefOn(m.webOn) },
			nil, (*model).openWebMenu},
		{"Browser and phone", "serve", "Web for phone", "Enter opens Remote Control. Choose W for ccs serve.",
			func(m model) string { return prefOn(m.serve.Running) },
			nil, openRemoteOptions},
		{"Storage and activity", "feature_stats", "Feature stats", "Keep local counts of features you use.",
			func(m model) string { return prefOn(stats.Enabled()) },
			func(m *model, d int) tea.Cmd { m.preferenceError(stats.SetEnabled(!stats.Enabled())); return nil }, nil},
		{"Storage and activity", "bin_days", "Days in the bin", "Keep deleted conversations for this many days.",
			func(m model) string { return fmt.Sprint(state.BinDays()) },
			func(m *model, d int) tea.Cmd {
				m.preferenceError(setPreference(state.BinDaysKey, min(36500, max(1, state.BinDays()+d))))
				return nil
			}, nil},
		{"Storage and activity", "watch_streams", "Watch streams", "Use GitHub Event Streams by default for ccs watch.",
			func(m model) string { return prefOn(state.WatchStreams()) },
			func(m *model, d int) tea.Cmd {
				m.preferenceError(setPreference(state.WatchStreamsKey, !state.WatchStreams()))
				return nil
			}, nil},
	}
}

func (m *model) openPreferences(id string) {
	m.helpOpen = false
	m.prefs = &preferences{cursor: max(0, slices.IndexFunc(preferenceRows(), func(r preference) bool { return r.id == id }))}
}
func (p preferences) rows() []preference {
	var rows []preference
	for _, r := range preferenceRows() {
		if strings.Contains(strings.ToLower(r.group+" "+r.name+" "+r.id), strings.ToLower(p.filter)) {
			rows = append(rows, r)
		}
	}
	return rows
}
func (m model) preferencesPopup() string {
	p := m.prefs
	w := min(72, max(30, m.width-8))
	var lines []string
	group, tip := "", "No matching settings"
	pos := 0
	for i, r := range p.rows() {
		if group != r.group {
			group = r.group
			lines = append(lines, "\033[1;36m"+group+"\033[0m")
		}
		v := ansi.Truncate(transcript.CleanText(r.value(m)), max(8, w-25), "…")
		line := r.name + strings.Repeat(" ", max(1, w-2-ansi.StringWidth(r.name+v))) + v
		if i == p.cursor {
			tip = r.tip
			pos = len(lines)
			lines = append(lines, cursorFill("› "+line, w, true)+"\033[0m")
		} else {
			lines = append(lines, "  "+line)
		}
	}
	n := max(1, m.height-9)
	start := min(max(0, pos-n/2), max(0, len(lines)-n))
	hint := "↑↓ move   ←→/Space change   Enter menu   / filter   esc close"
	if p.typing {
		hint = "Type to filter   Enter finish   esc close"
	}
	body := "\033[1mSettings\033[0m   / " + ansi.Truncate(p.filter, w-16, "…") + "\n\n" + strings.Join(lines[start:min(len(lines), start+n)], "\n") + "\n\n" + ansi.Truncate(cmp.Or(p.warning, tip), w, "…") + "\n" + ansi.Truncate(hint, w, "…")
	return borderBar(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(palAccent).Padding(0, 1).Render(body), 3, len(lines), start, min(n, len(lines)))
}
func (m model) preferenceKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := *m.prefs
	m.prefs = &p
	p.warning = ""
	k := msg.String()
	rows := p.rows()
	switch {
	case k == "esc":
		m.prefs = nil
	case k == "up":
		p.cursor = max(0, p.cursor-1)
		p.typing = false
	case k == "down":
		p.cursor = max(0, min(len(rows)-1, p.cursor+1))
		p.typing = false
	case p.typing && k == "enter":
		p.typing = false
	case p.typing && k == "backspace":
		if a := []rune(p.filter); len(a) > 0 {
			p.filter = string(a[:len(a)-1])
		}
		p.cursor = 0
	case p.typing && (msg.Type == tea.KeyRunes || k == " "):
		p.filter += strings.Map(func(r rune) rune {
			if r < 32 {
				return -1
			}
			return r
		}, transcript.CleanText(k))
		p.cursor = 0
	case k == "/":
		p = preferences{typing: true}
	case len(rows) > 0 && (k == "left" || k == "right" || k == " " || k == "enter"):
		p.typing = false
		r := rows[p.cursor]
		if k == "enter" {
			if r.open != nil {
				m.prefs = nil
				r.open(&m)
			}
		} else if r.change != nil {
			d := 1
			if k == "left" {
				d = -1
			}
			cmd := r.change(&m, d)
			return m, cmd
		}
	}
	return m, nil
}

func setPreference(id string, value any) error {
	var raw map[string]json.RawMessage
	if err := state.ReadRecord(state.SettingsPath, &raw); state.Unreadable(err) {
		return err
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	raw[id], _ = json.Marshal(value)
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return state.ReplaceRecord(state.SettingsPath, data, &map[string]json.RawMessage{})
}
