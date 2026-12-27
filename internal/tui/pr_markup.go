package tui

import "strings"

// prBodyText is the text to show and quote. GitHub templates and review
// bots put bookkeeping in HTML comments. Never change the stored response,
// the diff, the draft, or any code examples in the rendered text.
func prBodyText(text string) string {
	if !strings.Contains(text, "<!--") && !strings.Contains(text, "<details") {
		return text
	}
	var lines []string
	var fence string
	var inline int
	for text != "" {
		line, rest, _ := strings.Cut(text, "\n")
		text = rest
		trimmed := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
		case strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t"):
		case inline == 0 && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")):
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
		case inline == 0 && (trimmed == "<details>" || trimmed == "<details open>" || trimmed == "</details>"):
			continue // show the contents without the browser controls
		default:
			if trimmed == "" {
				inline = 0
			}
			var clean strings.Builder
			from := 0
			removed := false
			for i := 0; i < len(line); {
				switch {
				case line[i] == '\\' && inline == 0:
					i += 2
				case line[i] == '`':
					n := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
					if inline == 0 {
						inline = n
					} else if inline == n {
						inline = 0
					}
					i += n
				case inline == 0 && strings.HasPrefix(line[i:], "<!--"):
					if end := strings.Index(line[i+4:], "-->"); end >= 0 {
						clean.WriteString(line[from:i])
						i += 4 + end + 3
						from = i
					} else if end := strings.Index(text, "-->"); end >= 0 {
						clean.WriteString(line[from:i])
						line, text, _ = strings.Cut(text[end+3:], "\n")
						i, from = 0, 0
					} else {
						// No closing marker remains. Preserve the literal text and
						// avoid rescanning the suffix for every unfinished opener.
						if text != "" {
							line += "\n" + text
							text = ""
						}
						i = len(line)
						continue
					}
					removed = true
				default:
					i++
				}
			}
			if removed {
				clean.WriteString(line[from:])
				line = clean.String()
				trimmed = strings.TrimSpace(line)
				if trimmed == "" {
					continue
				}
			}
			if inline == 0 && strings.HasPrefix(trimmed, "<summary>") && strings.HasSuffix(trimmed, "</summary>") {
				line = strings.TrimSuffix(strings.TrimPrefix(trimmed, "<summary>"), "</summary>")
			}
		}
		lines = append(lines, line)
	}
	return strings.Trim(strings.Join(lines, "\n"), "\r\n")
}
