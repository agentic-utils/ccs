package tui

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func units(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

type choice struct{ value, why string }

// Numeric ranges can have thousands of choices. Only format visible ones.
type choices struct {
	count, current int
	normal         string
	at             func(int) choice
}

func (r preference) options(m model) choices { return r.optionsFor(m, r.value(m)) }
func fixed(def string, items ...choice) func(model, string) choices {
	return func(_ model, v string) choices {
		current := 0
		for i, item := range items {
			if item.value == v {
				current = i
			}
		}
		return choices{len(items), current, def, func(i int) choice { return items[i] }}
	}
}
func toggle(def, off, on string) func(model, string) choices {
	return fixed(def, choice{"off", off}, choice{"on", on})
}
func widthChoices(m model, _ string) choices {
	lo, hi := sidebarBounds(m.width)
	return choices{hi - lo + 1, sidebarSized(m.width, m.sidebarOffset) - lo, units(sidebarCols(m.width), "column"), func(i int) choice { return choice{units(lo+i, "column"), "Set the width of the session list."} }}
}
func retentionChoices(_ model, _ string) choices {
	return choices{36500, state.BinDays() - 1, "30 days", func(i int) choice { return choice{units(i+1, "day"), "Keep deleted sessions for this long."} }}
}
func folderChoices(m model, v string) choices {
	return fixed("0 folders", choice{v, "Edit agy_trusted_roots in settings.json."})(m, v)
}

func (m model) choiceKey(r preference, k string) (tea.Model, tea.Cmd) {
	p := m.prefs
	o := r.options(m)
	p.pick = min(p.pick, o.count-1)
	switch k {
	case "esc", " ":
		p.choosing = false
	case "up":
		p.pick = max(0, p.pick-1)
	case "down":
		p.pick = min(o.count-1, p.pick+1)
	case "pgup":
		p.pick = max(0, p.pick-10)
	case "pgdown":
		p.pick = min(o.count-1, p.pick+10)
	case "home":
		p.pick = 0
	case "end":
		p.pick = o.count - 1
	case "enter":
		p.choosing = false
		// The disk setting can change while the chooser is open. Honour
		// the value the user explicitly picked, even if it looks unchanged.
		if r.id == "auto_update" {
			cmd := m.setAutoUpdate(o.at(p.pick).value == "on")
			return m, cmd
		}
		if p.pick == o.current {
			return m, nil
		}
		if r.change == nil {
			if r.open != nil {
				m.prefs = nil
				r.open(&m)
			}
			return m, nil
		}
		cmd := r.change(&m, p.pick-o.current)
		return m, cmd
	}
	return m, nil
}

func (m model) preferencesPopup() string {
	p := m.prefs
	w := min(88, max(30, m.width-8))
	n := max(5, m.height-7)
	var lines []string
	group := ""
	pos, last := 0, 0
	for i, r := range p.rows() {
		if group != r.group {
			group = r.group
			lines = append(lines, "\033[1;36m"+group+"\033[0m")
		}
		raw := r.value(m)
		o := r.optionsFor(m, raw)
		value := transcript.CleanText(raw)
		if value != o.normal {
			value += " (default " + o.normal + ")"
		}
		value = ansi.Truncate(value, max(8, w-3-ansi.StringWidth(r.name)), "…")
		line := r.name + strings.Repeat(" ", max(1, w-2-ansi.StringWidth(r.name+value))) + value
		if i != p.cursor {
			lines = append(lines, "  "+line, "")
			continue
		}
		pos = len(lines)
		lines = append(lines, cursorFill("› "+line, w, true)+"\033[0m")
		if p.choosing {
			limit := min(o.count, n-2, 7)
			pick := min(p.pick, o.count-1)
			first := max(0, min(pick-limit/2, o.count-limit))
			for j := first; j < first+limit; j++ {
				c := o.at(j)
				mark := "  "
				if j == o.current {
					mark = "* "
				}
				text := ansi.Truncate(mark+c.value+"  "+c.why, w-6, "…")
				if j == pick {
					lines = append(lines, "    "+cursorFill("› "+text, w-4, true)+"\033[0m")
				} else {
					lines = append(lines, "      "+text)
				}
			}
		} else {
			lines = append(lines, "    "+ansi.Truncate(cmp.Or(p.warning, r.tip), w-4, "…"))
		}
		last = len(lines)
	}
	if len(lines) == 0 {
		lines = []string{"  No matching settings"}
	}
	start := max(0, min(max(last-n, pos-n/2), len(lines)-n))
	end := min(start+n, len(lines))
	hint := "↑↓ move  ←→ change  Space choices  Enter more  / filter  esc close"
	if p.typing {
		hint = "Type to filter   Enter finish   esc close"
	} else if p.choosing {
		hint = "* current   ↑↓ move   Enter choose   Space or esc cancel"
	}
	filter := ansi.Truncate(p.filter.Value(), w-16, "…")
	if p.typing {
		filter = fitBox(p.filter, w-16).View()
	}
	body := "\033[1mSettings\033[0m   / " + filter + "\n" + strings.Join(lines[start:end], "\n") + "\n" + ansi.Truncate(hint, w, "…")
	return borderBar(lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(palAccent).Padding(0, 1).Render(body), 2, len(lines), start, end-start)
}
