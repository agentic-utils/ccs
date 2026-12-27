package tui

import (
	"os"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// The palette is every colour ccs draws in the terminal, each with the value
// it has on a dark background (what ccs has always drawn) and one that reads
// on a light one. Code draws the dark value, as a lipgloss colour from here
// or a raw escape with the same value (\033[90m is palGrey's "8"), and the
// finished frame goes through paint once: on a dark terminal it is left as
// it is, on a light one each palette colour becomes its light value, and
// with NO_COLOR every colour goes and bold, dim, italic, underline and
// reverse stay. A colour that isn't here is drawn as written on every
// background, so a new colour goes in the palette first.
//
// Values are lipgloss colours: "0" to "15" the terminal's own 16, "16" to
// "255" the xterm 256, "#rrggbb" truecolour. The light values have
// at least 4.5:1 contrast on an off-white background
// (TestLightTextHasEnoughContrast). The web
// view's (webansi.go) are its own.
var (
	palRed       = lipgloss.AdaptiveColor{Dark: "1", Light: "160"}           // \033[31m: errors, failing checks
	palGreen     = lipgloss.AdaptiveColor{Dark: "2", Light: "22"}            // \033[32m: live, passing, ready
	palYellow    = lipgloss.AdaptiveColor{Dark: "3", Light: "94"}            // \033[33m: warnings, gauges
	palBlue      = lipgloss.AdaptiveColor{Dark: "4", Light: "25"}            // \033[34m: code
	palMagenta   = lipgloss.AdaptiveColor{Dark: "5", Light: "127"}           // \033[35m: code
	palCyan      = lipgloss.AdaptiveColor{Dark: "6", Light: "24"}            // \033[36m: done, hits, headings
	palWhite     = lipgloss.AdaptiveColor{Dark: "7", Light: "238"}           // \033[37m: section headings, Codex's glyph
	palGrey      = lipgloss.AdaptiveColor{Dark: "8", Light: "242"}           // \033[90m: dim text, hints
	palLink      = lipgloss.AdaptiveColor{Dark: "12", Light: "26"}           // \033[94m: links
	palAccent    = lipgloss.AdaptiveColor{Dark: "39", Light: "25"}           // popup borders
	palIndigo    = lipgloss.AdaptiveColor{Dark: "62", Light: "61"}           // the selection, focused borders, folds
	palSelText   = lipgloss.AdaptiveColor{Dark: "230", Light: "230"}         // the selection's text, on palIndigo
	palSelBusy   = lipgloss.AdaptiveColor{Dark: "222", Light: "222"}         // busy on the indigo selection
	palBorder    = lipgloss.AdaptiveColor{Dark: "240", Light: "248"}         // the message box's border
	palSoft      = lipgloss.AdaptiveColor{Dark: "250", Light: "240"}         // a soft error
	palAmber     = lipgloss.AdaptiveColor{Dark: "214", Light: "94"}          // busy (amber)
	palOrange    = lipgloss.AdaptiveColor{Dark: "208", Light: "#b04800"}     // gauges and context past 80%
	palBrightRed = lipgloss.AdaptiveColor{Dark: "196", Light: "160"}         // update errors
	palWait      = lipgloss.AdaptiveColor{Dark: "201", Light: "126"}         // waiting on you (waitColour)
	palAsked     = lipgloss.AdaptiveColor{Dark: "213", Light: "128"}         // asked something (askedColour)
	palTodo      = lipgloss.AdaptiveColor{Dark: "180", Light: "94"}          // todos (todoColour)
	palBlocked   = lipgloss.AdaptiveColor{Dark: "136", Light: "94"}          // blocked list items (blockedColour)
	palCode      = lipgloss.AdaptiveColor{Dark: "153", Light: "24"}          // inline code (codeSpanColour)
	palPurple    = lipgloss.AdaptiveColor{Dark: "141", Light: "92"}          // merged PRs (prPurple)
	palClaude    = lipgloss.AdaptiveColor{Dark: "173", Light: "#b04800"}     // Claude's ✻
	palTask      = lipgloss.AdaptiveColor{Dark: "75", Light: "25"}           // tasks, agy's ✦ (transcript.TaskColour)
	palSubagent  = lipgloss.AdaptiveColor{Dark: "211", Light: "125"}         // subagents (transcript.SubagentColour)
	palUserBg    = lipgloss.AdaptiveColor{Dark: "237", Light: "254"}         // behind what the user typed (userBg)
	palUserText  = lipgloss.AdaptiveColor{Dark: "252", Light: "235"}         // what the user typed, on palUserBg
	bashColour   = lipgloss.AdaptiveColor{Dark: "#fd5db1", Light: "#ff0087"} // the message box in bash mode, Claude Code's bashBorder
)

// colourPalette lists every entry above, by name, for paint and the tests.
var colourPalette = []struct {
	name   string
	colour lipgloss.AdaptiveColor
}{
	{"red", palRed}, {"green", palGreen}, {"yellow", palYellow}, {"blue", palBlue},
	{"magenta", palMagenta}, {"cyan", palCyan}, {"white", palWhite}, {"grey", palGrey},
	{"link", palLink}, {"accent", palAccent}, {"indigo", palIndigo}, {"selText", palSelText}, {"selBusy", palSelBusy},
	{"border", palBorder}, {"soft", palSoft}, {"amber", palAmber}, {"orange", palOrange},
	{"brightRed", palBrightRed}, {"wait", palWait}, {"asked", palAsked}, {"todo", palTodo}, {"blocked", palBlocked},
	{"code", palCode}, {"purple", palPurple}, {"claude", palClaude}, {"task", palTask},
	{"subagent", palSubagent}, {"userBg", palUserBg}, {"userText", palUserText}, {"bash", bashColour},
}

// newTextBox is a text box whose placeholder is ccs's own dim grey: the
// library's is fainter, and nearly invisible on a light background.
func newTextBox() textinput.Model {
	t := textinput.New()
	t.PlaceholderStyle = lipgloss.NewStyle().Foreground(palGrey)
	return t
}

// theme is how paint changes a frame: set once by setupTheme, before the
// program starts, and read only after.
var theme struct {
	light   bool              // the terminal's background is light
	noColor bool              // NO_COLOR is set
	toLight map[string]string // a dark colour's SGR parameters to its light value's
}

// setupTheme reads NO_COLOR and CCS_THEME, and failing that asks the
// terminal for its background (termenv: OSC 11, then COLORFGBG; dark when it
// can't tell). It must run before bubbletea takes the terminal, which would
// read the terminal's answer as keys.
func setupTheme(getenv func(string) string, out *termenv.Output) {
	theme.light, theme.noColor, theme.toLight = false, false, nil
	// lipgloss always draws the dark value; paint makes it light.
	lipgloss.SetHasDarkBackground(true)
	// Raw colours such as userBg bypass lipgloss. On limited terminals
	// use reverse video throughout instead of leaking extended SGR codes.
	limited := out != nil && (out.Profile == termenv.ANSI || out.Profile == termenv.Ascii)
	if getenv("NO_COLOR") != "" || limited {
		theme.noColor = true
		// termenv reads NO_COLOR as no styling at all, bold and reverse
		// included, which would leave the selection invisible: draw
		// everything and let paint take the colours out.
		lipgloss.SetColorProfile(termenv.ANSI256)
		selectedStyle = lipgloss.NewStyle().Reverse(true).Bold(true)
		return
	}
	switch strings.ToLower(getenv("CCS_THEME")) {
	case "light":
		theme.light = true
	case "dark":
	default:
		theme.light = out != nil && !out.HasDarkBackground()
	}
	if theme.light {
		theme.toLight = lightMap(lipgloss.ColorProfile())
	}
}

// setupThemeFromEnv is setupTheme for Main.
func setupThemeFromEnv() { setupTheme(os.Getenv, termenv.NewOutput(os.Stdout)) }

// lightMap is each palette colour's SGR parameters, foreground and
// background, to its light value's: as raw escapes write them, and as
// lipgloss draws them in this terminal's profile (a hex colour comes down
// to the nearest of 256 on a terminal without truecolour).
func lightMap(p termenv.Profile) map[string]string {
	m := map[string]string{}
	for _, bg := range []bool{false, true} {
		for _, e := range colourPalette {
			if d := sgrOf(e.colour.Dark, bg); d != "" {
				m[d] = sgrOf(e.colour.Light, bg)
				if l := p.Color(e.colour.Light); strings.HasPrefix(e.colour.Light, "#") && l != nil && l.Sequence(bg) != "" {
					m[d] = l.Sequence(bg) // a terminal without truecolour can't draw the hex
				}
			}
		}
		for _, e := range colourPalette {
			d, l := p.Color(e.colour.Dark), p.Color(e.colour.Light)
			if d == nil || l == nil {
				continue
			}
			if ds := d.Sequence(bg); ds != "" {
				if _, ok := m[ds]; !ok {
					m[ds] = l.Sequence(bg)
				}
			}
		}
	}
	return m
}

// sgrOf is a lipgloss colour as the SGR parameters a raw escape writes it
// with: 31 for "1", 90 for "8", 38;5;214 for "214", 38;2;r;g;b for a hex.
func sgrOf(c string, bg bool) string {
	base, ext := 30, "38"
	if bg {
		base, ext = 40, "48"
	}
	if strings.HasPrefix(c, "#") && len(c) == 7 {
		v, err := strconv.ParseUint(c[1:], 16, 32)
		if err != nil {
			return ""
		}
		return ext + ";2;" + strconv.Itoa(int(v>>16)) + ";" + strconv.Itoa(int(v>>8&0xff)) + ";" + strconv.Itoa(int(v&0xff))
	}
	n, err := strconv.Atoi(c)
	switch {
	case err != nil || n < 0 || n > 255:
		return ""
	case n < 8:
		return strconv.Itoa(base + n)
	case n < 16:
		return strconv.Itoa(base + 60 + n - 8)
	}
	return ext + ";5;" + strconv.Itoa(n)
}

// paint is a frame as the theme draws it; see the palette. On a dark
// terminal with colour it is the frame itself.
func paint(s string) string {
	if !theme.noColor && theme.toLight == nil {
		return s
	}
	return repaint(s, theme.noColor, theme.toLight)
}

// paintLines is paint over each line.
func paintLines(lines []string) []string {
	if !theme.noColor && theme.toLight == nil {
		return lines
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = paint(l)
	}
	return out
}

// repaint rewrites every SGR sequence in s: with noColor it drops the colour
// parameters (and the sequence, when nothing else was in it), else it swaps
// each colour toLight has. Other escapes (OSC 8 links, cursor moves) and
// the text are copied as they are.
func repaint(s string, noColor bool, toLight map[string]string) string {
	if !strings.Contains(s, "\x1b[") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for {
		i := strings.Index(s, "\x1b[")
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		s = s[i:]
		j := 2
		for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == ';' || s[j] == ':') {
			j++
		}
		if j >= len(s) || s[j] != 'm' {
			b.WriteString(s[:2]) // not SGR: copy the introducer and carry on after it
			s = s[2:]
			continue
		}
		if out, keep := sgrParams(s[2:j], noColor, toLight); keep {
			b.WriteString("\x1b[" + out + "m")
		}
		s = s[j+1:]
	}
}

// sgrParams is one SGR sequence's parameters as repaint writes them, and
// whether to write the sequence at all.
func sgrParams(params string, noColor bool, toLight map[string]string) (string, bool) {
	if params == "" {
		return params, true // a reset
	}
	ps := strings.Split(params, ";")
	out := make([]string, 0, len(ps))
	for i := 0; i < len(ps); {
		n := 1
		p := ps[i]
		colour := false
		switch {
		case strings.Contains(p, ":"): // 38:5:n and the like, one parameter
			colour = strings.HasPrefix(p, "38") || strings.HasPrefix(p, "48") || strings.HasPrefix(p, "58")
		case p == "38" || p == "48" || p == "58":
			colour = true
			if i+1 < len(ps) && ps[i+1] == "5" {
				n = 3
			} else if i+1 < len(ps) && ps[i+1] == "2" {
				n = 5
			}
		default:
			v, err := strconv.Atoi(p)
			colour = err == nil && (v >= 30 && v <= 39 || v >= 40 && v <= 49 || v >= 90 && v <= 97 || v >= 100 && v <= 107 || v == 59)
		}
		n = min(n, len(ps)-i)
		unit := strings.Join(ps[i:i+n], ";")
		i += n
		switch {
		case colour && noColor:
		case colour && toLight[unit] != "":
			out = append(out, toLight[unit])
		default:
			out = append(out, unit)
		}
	}
	if len(out) == 0 {
		return "", false
	}
	return strings.Join(out, ";"), true
}
