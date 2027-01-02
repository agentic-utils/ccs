package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// actionKeys lists actual Bubble Tea key names. A help label is never
// parsed as input. A sequence runs in order, alternatives run separately.
var actionKeys = map[string][]string{
	"^X":        {"ctrl+x"},
	"^T":        {"ctrl+t"},
	"^C":        {"ctrl+c"},
	"^R":        {"ctrl+r"},
	"^L":        {"ctrl+l"},
	"^O":        {"ctrl+o"},
	"^G":        {"ctrl+g"},
	"^Y":        {"ctrl+y"},
	"^F":        {"ctrl+f"},
	"^S":        {"ctrl+s"},
	"^Z":        {"ctrl+z"},
	"^X A":      {"ctrl+x", "a"},
	"^X C":      {"ctrl+x", "c"},
	"^X D":      {"ctrl+x", "d"},
	"^X E":      {"ctrl+x", "e"},
	"^X F":      {"ctrl+x", "f"},
	"^X K":      {"ctrl+x", "k"},
	"^X M":      {"ctrl+x", "m"},
	"^X N":      {"ctrl+x", "n"},
	"^X O":      {"ctrl+x", "o"},
	"^X P":      {"ctrl+x", "p"},
	"^X R":      {"ctrl+x", "r"},
	"^X S":      {"ctrl+x", "s"},
	"^X W":      {"ctrl+x", "w"},
	"^X X":      {"ctrl+x", "x"},
	"^X Y":      {"ctrl+x", "y"},
	"^X B":      {"ctrl+x", "b"}, // message history or send a decision back
	"^T C":      {"ctrl+t", "c"},
	"^T D":      {"ctrl+t", "d"},
	"^T E":      {"ctrl+t", "e"},
	"^T F":      {"ctrl+t", "f"},
	"^T H":      {"ctrl+t", "h"},
	"^T J":      {"ctrl+t", "j"},
	"^T M":      {"ctrl+t", "m"},
	"^T N":      {"ctrl+t", "n"},
	"^T O":      {"ctrl+t", "o"},
	"^T Q":      {"ctrl+t", "q"},
	"^T U":      {"ctrl+t", "u"},
	"^T Z":      {"ctrl+t", "z"},
	"^O ^X M":   {"ctrl+o", "ctrl+x", "m"},
	"^O ^X D":   {"ctrl+o", "ctrl+x", "d"},
	"^O ^X C":   {"ctrl+o", "ctrl+x", "c"},
	"^O ^X O":   {"ctrl+o", "ctrl+x", "o"},
	"^O ^X S":   {"ctrl+o", "ctrl+x", "s"},
	"^O ^X A":   {"ctrl+o", "ctrl+x", "a"},
	"enter":     {"enter"},
	"esc":       {"esc"},
	"tab":       {"tab"},
	"?":         {"?"},
	"space":     {"space"},
	"ctrl+b":    {"ctrl+b"},
	"a":         {"a"},
	"x":         {"x"},
	"c":         {"c"},
	"R":         {"R"},
	"i":         {"i"},
	"m":         {"m"},
	"M":         {"M"},
	"o":         {"o"},
	"f":         {"f"},
	"v":         {"v"},
	"V":         {"V"},
	"d":         {"d"},
	"t":         {"t"},
	"n":         {"n"},
	"p":         {"p"},
	"]":         {"]"},
	"[":         {"["},
	"}":         {"}"},
	"{":         {"{"},
	"/":         {"/"},
	"s":         {"s"},
	"r":         {"r"},
	"g":         {"g"},
	"G":         {"G"},
	"b":         {"b"},
	"A":         {"A"},
	"D":         {"D"},
	"1":         {"1"},
	"2":         {"2"},
	"3":         {"3"},
	"4":         {"4"},
	"5":         {"5"},
	"6":         {"6"},
	"7":         {"7"},
	"8":         {"8"},
	"9":         {"9"},
	"^X ^C":     {"ctrl+x", "ctrl+c"},
	"^T V W":    {"ctrl+t", "v", "w"},
	"^X D/esc":  {"ctrl+x", "d"},
	"⇧tab":      {"shift+tab"},
	"^O enter":  {"ctrl+o"},
	"^O space":  {"ctrl+o"},
	"↑":         {"up"},
	"Alt+↑":     {"alt+up"},
	"shift+↑":   {"shift+up"},
	"↓":         {"down"},
	"Alt+↓":     {"alt+down"},
	"shift+↓":   {"shift+down"},
	"←":         {"left"},
	"Alt+←":     {"alt+left"},
	"→":         {"right"},
	"Alt+→":     {"alt+right"},
	"^]":        {"ctrl+]"},
	"^\\":       {"ctrl+\\"},
	"^P":        {"ctrl+p"},
	"^N":        {"ctrl+n"},
	"^D":        {"ctrl+d"},
	"^U":        {"ctrl+u"},
	"pgup":      {"pgup"},
	"pgdn":      {"pgdown"},
	"shift+tab": {"shift+tab"},
}

var actionChoices = map[string][]string{
	"↑↓ ^P/N":       {"↑", "↓"},
	"↑↓ j k":        {"↑", "↓"},
	"pgup/dn":       {"pgup", "pgdn"},
	"pgup pgdn":     {"pgup", "pgdn"},
	"shift+↑↓":      {"shift+↑", "shift+↓"},
	"Alt+↑↓":        {"Alt+↑", "Alt+↓"},
	"Alt+←→":        {"Alt+←", "Alt+→"},
	"1-9":           {"1", "2", "3", "4", "5", "6", "7", "8", "9"},
	"enter 1-9":     {"enter", "1", "2", "3", "4", "5", "6", "7", "8", "9"},
	"^] ^\\":        {"^]", "^\\"},
	"^P ^N":         {"^P", "^N"},
	"^D ^U":         {"^D", "^U"},
	"A D":           {"A", "D"},
	"esc ←":         {"esc", "←"},
	"enter →":       {"enter", "→"},
	"tab shift+tab": {"tab", "shift+tab"},
	"enter esc":     {"enter", "esc"},
	"tab f":         {"tab", "f", "shift+tab"},
	"space b":       {"space", "b"},
	"n p":           {"n", "p"},
	"] [":           {"]", "["},
	"} {":           {"}", "{"},
	"g G":           {"g", "G"},
}

// actionKeyNames maps bubbletea's names for keys ("ctrl+x", "enter",
// "shift+tab", "pgup") to their types.
var actionKeyNames = func() map[string]tea.KeyType {
	out := map[string]tea.KeyType{}
	for t := tea.KeyType(-200); t <= 127; t++ {
		if t == tea.KeyRunes {
			continue
		}
		if n := (tea.Key{Type: t}).String(); n != "" {
			if _, dup := out[n]; !dup {
				out[n] = t
			}
		}
	}
	return out
}()

func parseKeyName(s string) (tea.KeyMsg, error) {
	rest, alt := strings.CutPrefix(s, "alt+")
	if rest == " " || rest == "space" {
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}, Alt: alt}, nil
	}
	if t, ok := actionKeyNames[rest]; ok {
		return tea.KeyMsg{Type: t, Alt: alt}, nil
	}
	if utf8.RuneCountInString(rest) == 1 {
		r, _ := utf8.DecodeRuneInString(rest)
		if r >= 0x20 && r != 0x7f {
			return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: alt}, nil
		}
	}
	return tea.KeyMsg{}, fmt.Errorf("unknown key %q", s)
}
