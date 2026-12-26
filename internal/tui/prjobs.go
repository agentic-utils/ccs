package tui

import (
	"slices"

	"github.com/agentic-utils/ccs/internal/github"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Freeze the targets while choosing. A refresh must never redirect Enter.
type jobMenu struct {
	items []github.FailedJob
	at    int
}

func (m model) jobTargets() []github.FailedJob {
	u := m.prScr.sel
	items := []github.FailedJob{{Name: "Pull request", URL: u}}
	for _, j := range m.prs[u].FailedJobs() {
		if j.URL != "" {
			items = append(items, j)
		}
	}
	return items
}

func (m model) jobKey(k string) (tea.Model, tea.Cmd) {
	sc := m.prScr
	menu := sc.jobs
	switch k {
	case "esc":
		sc.jobs = nil
	case "up", "k", "ctrl+p":
		menu.at = max(0, menu.at-1)
	case "down", "j", "ctrl+n":
		menu.at = min(len(menu.items)-1, menu.at+1)
	case "enter":
		sc.jobs = nil
		if slices.Equal(menu.items, m.jobTargets()) {
			return m, openLinkCmd(menu.items[menu.at].URL)
		}
	}
	return m, nil
}

func (menu *jobMenu) lines(width, rows int) []string {
	out := []string{ansi.Truncate(" Open · ↑↓ choose · Enter open · Esc back", width, "…")}
	count := max(1, rows-1)
	start := max(0, menu.at-count+1)
	for i := start; i < min(start+count, len(menu.items)); i++ {
		j := menu.items[i]
		mark := "   "
		if i == menu.at {
			mark = " › "
		}
		name := j.Name
		if j.Optional {
			name = "(optional) " + name
		}
		out = append(out, mark+linkOn+hyperlink(j.URL, ansi.Truncate(name, max(1, width-3), "…"))+linkOff)
	}
	return out
}
