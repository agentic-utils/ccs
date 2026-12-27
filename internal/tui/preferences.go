package tui

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

type preferences struct {
	cursor   int
	choosing bool
	pick     int
	filter   textinput.Model
	typing   bool
	warning  string
}
type preference struct {
	group, id, name, tip string
	optionsFor           func(model, string) choices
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

var settingsRows []preference

func init() {
	settingsRows = []preference{
		{"When a session needs you", "auto_focus", "Auto-focus", "Switch when a session needs you and you stop typing.",
			fixed("off", choice{"off", "Keep your current selection."}, choice{"ccs", "Select the waiting session in ccs."}, choice{"tab", "Switch to its terminal tab or pane."}, choice{"both", "Select it in ccs and switch tabs."}),
			model.focusNow, func(m *model, d int) tea.Cmd {
				v := nextChoice([]string{"off", "ccs", "tab", "both"}, m.focusNow(), d)
				m.autoFocus = v != "off"
				if m.autoFocus {
					m.autoFocusTarget = v
				}
				m.focusHeld = ""
				saveSettings(m.settings())
				return nil
			}, openFocusOptions},
		{"When a session needs you", "notify", "Notifications", "Alert you while away. Mac also sends a terminal alert.",
			fixed("off", choice{"off", "Stay silent when you are away."}, choice{"terminal", "Send a terminal alert and ring the bell."}, choice{"mac", "Also send a macOS notification."}),
			func(m model) string { return cmp.Or(m.notify, "off") },
			func(m *model, d int) tea.Cmd { m.setNotify(nextChoice(notifyModes, m.notify, d)); return nil }, func(m *model) { m.notifyOpen = true; m.notifyCursor = max(0, slices.Index(notifyModes, m.notify)) }},
		{"When a session needs you", "no_away_summary", "Away summary", "Show what happened when you come back.",
			toggle("on", "Open the summary yourself with ^T H.", "Show what happened when you return."),
			func(m model) string { return prefOn(!m.away.off) },
			func(m *model, d int) tea.Cmd { m.away.off = !m.away.off; saveSettings(m.settings()); return nil }, nil},
		{"Updates", "auto_update", "Update ccs automatically", "Install new ccs releases while you are away.",
			toggle("off", "Ask before installing a release.", "Install new releases while you are away."),
			func(m model) string { return prefOn(m.autoUpdate) },
			func(m *model, d int) tea.Cmd { return m.changeAutoUpdate() }, nil},
		{"Updates", "restart_outdated", "Restart idle Claude sessions", "Restart idle Claude sessions after an upgrade (tmux only).",
			toggle("off", "Leave sessions on their current version.", "Restart idle sessions after Claude updates in tmux."),
			func(m model) string { return prefOn(m.restartOutdated) },
			func(m *model, d int) tea.Cmd { return m.toggleOutdated() }, nil},
		{"List and conversation", "hide_sidebar", "Session list", "Hide the list to give the conversation the full width.",
			fixed("shown", choice{"shown", "See sessions beside the conversation."}, choice{"hidden", "Give the conversation the full width."}),
			func(m model) string { return map[bool]string{true: "hidden", false: "shown"}[m.hideSidebar] },
			func(m *model, d int) tea.Cmd { m.toggleList(); return nil }, nil},
		{"List and conversation", "list_offset", "List width", "Adjust the divider in columns. Enter opens resize mode.",
			widthChoices,
			func(m model) string { return units(sidebarSized(m.width, m.sidebarOffset), "column") },
			func(m *model, d int) tea.Cmd {
				m.setSidebarWidth(sidebarSized(m.width, m.sidebarOffset)+d, 0)
				saveSettings(m.settings())
				return nil
			}, (*model).startResize},
		{"List and conversation", "real_pane", "Live session beside list", "Show the session’s terminal instead of a preview (tmux only).",
			toggle("off", "Read the conversation preview.", "Show the live terminal in tmux."),
			func(m model) string { return prefOn(m.realPane) },
			func(m *model, d int) tea.Cmd {
				if m.fromPage {
					m.prefs.warning = "Use the terminal to change the real pane."
					return nil
				}
				return m.toggleRealPane()
			}, nil},
		{"List and conversation", "show_steps", "Show tool calls", "Expand tool calls in each turn.",
			toggle("off", "Fold each turn into a summary.", "Show each tool call in the conversation."),
			func(m model) string { return prefOn(!m.foldSteps) },
			func(m *model, d int) tea.Cmd { m.toggleSteps(); return nil }, nil},
		{"List and conversation", "header_open", "Show session details", "Expand the conversation header.",
			toggle("off", "Keep the header to one line.", "Show full session details."),
			func(m model) string { return prefOn(!m.headerCollapsed) },
			func(m *model, d int) tea.Cmd { m.toggleHeader(); return nil }, nil},
		{"New sessions", "launch_agent", "Agent for new sessions", "Choose the preferred agent for new sessions.",
			fixed("claude", choice{"claude", "Start Claude Code when available."}, choice{"codex", "Start Codex when available."}, choice{"agy", "Start agy when available."}),
			func(m model) string { return cmp.Or(m.launchAgent, "claude") },
			func(m *model, d int) tea.Cmd {
				m.launchAgent = nextChoice([]string{"claude", "codex", "agy"}, cmp.Or(m.launchAgent, "claude"), d)
				saveSettings(m.settings())
				return nil
			}, nil},
		{"New sessions", "remote_control", "Remote Control", "Enter opens the menu for Claude launches and resumes.",
			toggle("off", "Leave new sessions local.", "Use Claude Remote Control for new sessions."),
			func(m model) string { return prefOn(m.remoteControl) },
			nil, openRemoteOptions},
		{"New sessions", "agy_trusted_roots", "Folders agy may use", "Edit agy_trusted_roots in settings.json to change trust.",
			folderChoices,
			func(m model) string { return units(len(state.AgyTrustedRoots()), "folder") },
			nil, nil},
		{"Browser and phone", "web", "Browser on this Mac", "Enter opens the browser menu for this Mac.",
			toggle("off", "Stop the page on this Mac via the menu.", "Open the menu to start the local page."),
			func(m model) string { return prefOn(m.webOn) },
			nil, (*model).openWebMenu},
		{"Browser and phone", "serve", "Phone access", "Enter opens Remote Control. Choose W for ccs serve.",
			toggle("off", "Use W in the menu to review and stop access.", "Use W to set up or start phone access."),
			func(m model) string { return prefOn(m.serve.Running) },
			nil, openRemoteOptions},
		{"Storage and activity", "feature_stats", "Count feature use", "Keep local counts of features you use.",
			toggle("on", "Stop recording feature use.", "Count features used on this machine."),
			func(m model) string { return prefOn(stats.Enabled()) },
			func(m *model, d int) tea.Cmd { m.preferenceError(stats.SetEnabled(!stats.Enabled())); return nil }, nil},
		{"Storage and activity", "bin_days", "Days in the bin", "Keep deleted conversations for this many days.",
			retentionChoices,
			func(m model) string { return units(state.BinDays(), "day") },
			func(m *model, d int) tea.Cmd {
				m.preferenceError(setPreference(state.BinDaysKey, min(36500, max(1, state.BinDays()+d))))
				return nil
			}, nil},
		{"Storage and activity", "watch_streams", "Live GitHub updates", "Receive GitHub events as they happen when ccs watch starts.",
			toggle("off", "Check GitHub periodically.", "Use GitHub Event Streams when available."),
			func(m model) string { return prefOn(state.WatchStreams()) },
			func(m *model, d int) tea.Cmd {
				m.preferenceError(setPreference(state.WatchStreamsKey, !state.WatchStreams()))
				return nil
			}, nil},
	}
}

func (m *model) openPreferences(id string) {
	m.prefsRound++
	m.helpOpen = false
	if id == "" {
		switch {
		case m.realPane:
			id = "real_pane"
		case m.hideSidebar:
			id = "hide_sidebar"
		}
	}
	m.prefs = &preferences{cursor: max(0, slices.IndexFunc(settingsRows, func(r preference) bool { return r.id == id }))}
}
func (p preferences) rows() []preference {
	var rows []preference
	for _, r := range settingsRows {
		if strings.Contains(strings.ToLower(r.group+" "+r.name+" "+r.id), strings.ToLower(p.filter.Value())) {
			rows = append(rows, r)
		}
	}
	return rows
}

// Keep an asynchronous clipboard result with the filter that requested it.
type preferenceEditMsg struct {
	target *preferences
	result tea.Msg
}

func (m model) preferenceKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := *m.prefs
	m.prefs = &p
	p.warning = ""
	k := msg.String()
	rows := p.rows()
	if p.choosing {
		return m.choiceKey(rows[p.cursor], k)
	}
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
	case p.typing:
		// The filter owns editing keys, including Left and Right. Only
		// after leaving it can the same keys change and save a setting.
		if msg.Type == tea.KeyRunes {
			msg.Runes = []rune(transcript.CleanText(string(msg.Runes)))
		}
		var cmd tea.Cmd
		p.filter, cmd = editKey(p.filter, msg)
		p.cursor = 0
		if cmd != nil {
			return m, func() tea.Msg { return preferenceEditMsg{target: &p, result: cmd()} }
		}
	case k == "/":
		p = preferences{typing: true, filter: newTextBox()}
		p.filter.Prompt = ""
		p.filter.Cursor.SetMode(cursor.CursorStatic)
		p.filter.Focus()
	case len(rows) > 0 && (k == "left" || k == "right" || k == " " || k == "enter"):
		p.typing = false
		r := rows[p.cursor]
		if k == " " || k == "enter" && r.open == nil {
			p.choosing = true
			p.pick = r.options(m).current
		} else if k == "enter" {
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
		raw = state.NewSettings()
	}
	raw[id], _ = json.Marshal(value)
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return state.ReplaceRecord(state.SettingsPath, data, &map[string]json.RawMessage{})
}
