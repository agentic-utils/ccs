package tui

import (
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// withTheme runs setupTheme with env and puts the theme, the selection's
// style and lipgloss's settings back after the test.
func withTheme(t *testing.T, env map[string]string, out *termenv.Output) {
	t.Helper()
	oldTheme, oldSel := theme, selectedStyle
	oldProfile, oldDark := lipgloss.ColorProfile(), lipgloss.HasDarkBackground()
	t.Cleanup(func() {
		theme, selectedStyle = oldTheme, oldSel
		lipgloss.SetColorProfile(oldProfile)
		lipgloss.SetHasDarkBackground(oldDark)
	})
	setupTheme(func(k string) string { return env[k] }, out)
}

var sgrSeq = regexp.MustCompile(`\x1b\[([0-9;:]*)m`)

// colourUnits are the colour parameters of every SGR sequence in s.
func colourUnits(s string) []string {
	var units []string
	for _, m := range sgrSeq.FindAllStringSubmatch(s, -1) {
		all, _ := sgrParams(m[1], false, nil)
		kept, _ := sgrParams(m[1], true, nil)
		if all != kept {
			units = append(units, m[1])
		}
	}
	return units
}

func TestPaletteEntriesHaveLightAndDark(t *testing.T) {
	names, darks := map[string]bool{}, map[string]string{}
	for _, e := range colourPalette {
		if names[e.name] {
			t.Errorf("colourPalette has %q twice", e.name)
		}
		names[e.name] = true
		if e.colour.Dark == "" || e.colour.Light == "" {
			t.Errorf("%s: dark %q, light %q: it needs both", e.name, e.colour.Dark, e.colour.Light)
			continue
		}
		for _, c := range []string{e.colour.Dark, e.colour.Light} {
			if sgrOf(c, false) == "" {
				t.Errorf("%s: %q isn't a colour paint can write", e.name, c)
			}
		}
		// Two entries with one dark value would leave paint to pick a light one.
		if other, ok := darks[e.colour.Dark]; ok {
			t.Errorf("%s and %s are both %q on dark", e.name, other, e.colour.Dark)
		}
		darks[e.colour.Dark] = e.name
	}
}

// The colours drawn as raw escapes are palette colours, so a light terminal
// gets their light values.
func TestNamedColoursAreInThePalette(t *testing.T) {
	dark := map[string]bool{}
	for _, e := range colourPalette {
		dark[sgrOf(e.colour.Dark, false)], dark[sgrOf(e.colour.Dark, true)] = true, true
	}
	for name, sgr := range map[string]string{
		"busyColour": busyColour, "amber": amber, "prPurple": prPurple, "todoColour": todoColour, "blockedColour": blockedColour, "foldColour": foldColour,
		"codeSpanColour": codeSpanColour, "waitColour": waitColour, "askedColour": askedColour, "stuckColour": stuckColour,
		"doneColour": doneColour, "TaskColour": transcript.TaskColour, "SubagentColour": transcript.SubagentColour,
		"userBg": strings.TrimSuffix(strings.TrimPrefix(userBg, "\033["), "m"),
	} {
		for _, u := range colourUnits("\033[" + sgr + "m") {
			for _, part := range splitColourUnits(u) {
				if !dark[part] {
					t.Errorf("%s: %s isn't a palette colour", name, part)
				}
			}
		}
	}
}

// splitColourUnits is the colour parameters in one SGR parameter list.
func splitColourUnits(params string) []string {
	var units []string
	ps := strings.Split(params, ";")
	for i := 0; i < len(ps); {
		n := 1
		if (ps[i] == "38" || ps[i] == "48") && i+1 < len(ps) {
			n = map[string]int{"5": 3, "2": 5}[ps[i+1]]
		}
		n = max(min(n, len(ps)-i), 1)
		u := strings.Join(ps[i:i+n], ";")
		if k, _ := sgrParams(u, true, nil); k == "" {
			units = append(units, u)
		}
		i += n
	}
	return units
}

// Text on a light terminal reads: 4.5:1 or more on an off-white background,
// the least WCAG asks of small text. Left out are the message box's border,
// what is drawn as a background or on one of ccs's own, and bash mode's
// pink, which is Claude Code's.
func TestLightTextHasEnoughContrast(t *testing.T) {
	exempt := map[string]bool{"border": true, "selText": true, "selBusy": true, "userBg": true, "userText": true, "bash": true}
	luminance := func(c string) float64 {
		r, g, b := termenv.ConvertToRGB(termenv.TrueColor.Color(c)).RGB255()
		lin := func(v uint8) float64 {
			f := float64(v) / 255
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
	}
	paper := luminance("#eceff4")
	for _, e := range colourPalette {
		if ratio := (paper + 0.05) / (luminance(e.colour.Light) + 0.05); !exempt[e.name] && ratio < 4.5 {
			t.Errorf("%s (%s) is %.2f:1 on a light background", e.name, e.colour.Light, ratio)
		}
	}
	if got := newTextBox().PlaceholderStyle.GetForeground(); got != palGrey {
		t.Errorf("a text box's placeholder is %v, want ccs's grey", got)
	}
}

// A light value written as a hex comes down to one of the 256 colours on a
// terminal without truecolour.
func TestLightHexFollowsTheTerminal(t *testing.T) {
	if got := lightMap(termenv.TrueColor)["38;5;208"]; got != "38;2;176;72;0" {
		t.Errorf("truecolour: %q", got)
	}
	if got := lightMap(termenv.ANSI256)["38;5;208"]; !strings.HasPrefix(got, "38;5;") {
		t.Errorf("256 colours: %q", got)
	}
}

func TestRepaint(t *testing.T) {
	toLight := lightMap(termenv.TrueColor)
	for _, c := range []struct{ in, noColour, light string }{
		{"plain", "plain", "plain"},
		{"\033[90mhint\033[0m", "hint\033[0m", "\033[38;5;242mhint\033[0m"},
		{"\033[1;33mwarn\033[0m", "\033[1mwarn\033[0m", "\033[1;38;5;94mwarn\033[0m"},
		{"\033[48;5;237;38;5;252m❯ hi\033[0m", "❯ hi\033[0m", "\033[48;5;254;38;5;235m❯ hi\033[0m"},
		{"\033[22;90mx\033[49;39m", "\033[22mx", "\033[22;38;5;242mx\033[49;39m"},
		{"\033[38;2;253;93;177m█\033[0m", "█\033[0m", "\033[38;2;255;0;135m█\033[0m"},
		{"\033[7msel\033[27m", "\033[7msel\033[27m", "\033[7msel\033[27m"},
		{"\033[38;5;99mnot ours\033[m", "not ours\033[m", "\033[38;5;99mnot ours\033[m"},
		{"\033]8;;https://x\033\\l\033]8;;\033\\", "\033]8;;https://x\033\\l\033]8;;\033\\", "\033]8;;https://x\033\\l\033]8;;\033\\"},
		{"\033[2K\033[31m", "\033[2K", "\033[2K\033[38;5;160m"},
	} {
		if got := repaint(c.in, true, nil); got != c.noColour {
			t.Errorf("NO_COLOR %q = %q, want %q", c.in, got, c.noColour)
		}
		if got := repaint(c.in, false, toLight); got != c.light {
			t.Errorf("light %q = %q, want %q", c.in, got, c.light)
		}
	}
}

func TestDarkThemeLeavesTheFrameAlone(t *testing.T) {
	withTheme(t, map[string]string{"CCS_THEME": "dark"}, nil)
	m := mouseModel(t)
	frame := m.drawView()
	theme.light, theme.noColor, theme.toLight = false, false, nil
	if paint(frame) != frame {
		t.Error("paint changed a dark frame")
	}
}

func TestCCSThemeLight(t *testing.T) {
	withTheme(t, map[string]string{"CCS_THEME": "light"}, nil)
	if !theme.light || theme.toLight["90"] != "38;5;242" {
		t.Errorf("CCS_THEME=light: light %v, grey becomes %q", theme.light, theme.toLight["90"])
	}
	if !lipgloss.HasDarkBackground() {
		t.Error("lipgloss should draw the dark values, which paint makes light")
	}
}

func TestNoColorListHasNoColourAndShowsTheSelection(t *testing.T) {
	withTheme(t, map[string]string{"NO_COLOR": "1", "CCS_THEME": "light"}, nil)
	if theme.light {
		t.Error("NO_COLOR wins over CCS_THEME")
	}
	m := mouseModel(t)
	frame := m.View()
	if u := colourUnits(frame); len(u) > 0 {
		t.Errorf("NO_COLOR frame has colour: %q", u)
	}
	var sel string
	for _, l := range strings.Split(frame, "\n") {
		if strings.Contains(strip2(l), transcript.GetTopic(m.filtered[m.cursor].conv)) && reversed(l) {
			sel = l
		}
	}
	if sel == "" {
		t.Errorf("no row shows the selection in reverse:\n%s", frame)
	}
}

// reversed says whether any SGR sequence in s turns reverse on.
func reversed(s string) bool {
	for _, m := range sgrSeq.FindAllStringSubmatch(s, -1) {
		for _, p := range strings.Split(m[1], ";") {
			if p == "7" {
				return true
			}
		}
	}
	return false
}

func TestLimitedTerminal(t *testing.T) {
	for _, profile := range []termenv.Profile{termenv.ANSI, termenv.Ascii} {
		withTheme(t, map[string]string{"CCS_THEME": "dark"}, &termenv.Output{Profile: profile})
		got := paint(userBg + "hello\033[0m")
		if got != "hello\033[0m" || !reversed(selectedStyle.Render("row")) {
			t.Errorf("profile %v: message %q, selection %q", profile, got, selectedStyle.Render("row"))
		}
	}
}
