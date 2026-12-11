package tui

// ansiHTML turns one line the TUI drew, with its terminal colours and OSC 8
// links, into HTML for the web UI. It is the web page's trust boundary for
// text: everything that isn't an escape sequence it understands is escaped,
// every other escape sequence is dropped, colours become inline styles from
// a fixed set of values, and a link becomes an <a> only for http(s)
// addresses, escaped, opening in a new tab with no referrer.

import (
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
)

// ansiStyle is the SGR state.
type ansiStyle struct {
	bold, dim, italic, under, reverse, strike bool
	fg, bg                                    string // CSS colours, "" for the default
}

func (s ansiStyle) css() string {
	var b []string
	fg, bg := s.fg, s.bg
	if s.reverse {
		fg, bg = bg, fg
		if fg == "" {
			fg = "var(--bg)"
		}
		if bg == "" {
			bg = "var(--fg)"
		}
	}
	if fg != "" {
		b = append(b, "color:"+fg)
	}
	if bg != "" {
		b = append(b, "background:"+bg)
	}
	if s.bold {
		b = append(b, "font-weight:bold")
	}
	if s.dim {
		b = append(b, "opacity:.6")
	}
	if s.italic {
		b = append(b, "font-style:italic")
	}
	switch {
	case s.under && s.strike:
		b = append(b, "text-decoration:underline line-through")
	case s.under:
		b = append(b, "text-decoration:underline")
	case s.strike:
		b = append(b, "text-decoration:line-through")
	}
	return strings.Join(b, ";")
}

// ansiBasic are the 16 colours, as CSS variables the page's theme sets.
func ansiBasic(n int) string { return fmt.Sprintf("var(--c%d)", n) }

// ansi256 is xterm's 256-colour palette as CSS.
func ansi256(n int) string {
	switch {
	case n < 0 || n > 255:
		return ""
	case n < 16:
		return ansiBasic(n)
	case n < 232:
		n -= 16
		lv := func(v int) int {
			if v == 0 {
				return 0
			}
			return 55 + v*40
		}
		return fmt.Sprintf("#%02x%02x%02x", lv(n/36), lv(n/6%6), lv(n%6))
	default:
		g := 8 + (n-232)*10
		return fmt.Sprintf("#%02x%02x%02x", g, g, g)
	}
}

// apply sets the style from one SGR sequence's parameters.
func (s *ansiStyle) apply(params string) {
	if params == "" {
		*s = ansiStyle{}
		return
	}
	ps := strings.FieldsFunc(params, func(r rune) bool { return r == ';' || r == ':' })
	num := func(i int) int {
		if i >= len(ps) {
			return -1
		}
		n, err := strconv.Atoi(ps[i])
		if err != nil {
			return -1
		}
		return n
	}
	for i := 0; i < len(ps); i++ {
		n := num(i)
		switch {
		case n == 0:
			*s = ansiStyle{}
		case n == 1:
			s.bold = true
		case n == 2:
			s.dim = true
		case n == 3:
			s.italic = true
		case n == 4:
			s.under = true
		case n == 7:
			s.reverse = true
		case n == 9:
			s.strike = true
		case n == 22:
			s.bold, s.dim = false, false
		case n == 23:
			s.italic = false
		case n == 24:
			s.under = false
		case n == 27:
			s.reverse = false
		case n == 29:
			s.strike = false
		case n >= 30 && n <= 37:
			s.fg = ansiBasic(n - 30)
		case n == 39:
			s.fg = ""
		case n >= 40 && n <= 47:
			s.bg = ansiBasic(n - 40)
		case n == 49:
			s.bg = ""
		case n >= 90 && n <= 97:
			s.fg = ansiBasic(n - 90 + 8)
		case n >= 100 && n <= 107:
			s.bg = ansiBasic(n - 100 + 8)
		case n == 38 || n == 48:
			var c string
			switch num(i + 1) {
			case 5:
				c = ansi256(num(i + 2))
				i += 2
			case 2:
				r, g, b := num(i+2), num(i+3), num(i+4)
				if r >= 0 && r < 256 && g >= 0 && g < 256 && b >= 0 && b < 256 {
					c = fmt.Sprintf("#%02x%02x%02x", r, g, b)
				}
				i += 4
			}
			if n == 38 {
				s.fg = c
			} else {
				s.bg = c
			}
		}
	}
}

// webLink is href for an OSC 8 target the page may link to: http(s) only.
func webLink(target string) (string, bool) {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	return u.String(), true
}

func ansiHTML(line string) string {
	var b strings.Builder
	var st ansiStyle
	open := false // a span is open
	link := ""    // the open link's href
	var text strings.Builder
	flush := func() {
		if text.Len() == 0 {
			return
		}
		b.WriteString(html.EscapeString(text.String()))
		text.Reset()
	}
	closeSpan := func() {
		flush()
		if open {
			b.WriteString("</span>")
			open = false
		}
	}
	openSpan := func() {
		if css := st.css(); css != "" {
			b.WriteString(`<span style="` + html.EscapeString(css) + `">`)
			open = true
		}
	}
	closeLink := func() {
		if link != "" {
			closeSpan()
			b.WriteString("</a>")
			link = ""
			openSpan()
		}
	}
	for i := 0; i < len(line); {
		c := line[i]
		if c != 0x1b {
			if c < 0x20 && c != '\t' {
				i++ // other control characters are never drawn
				continue
			}
			text.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(line) {
			break
		}
		switch line[i+1] {
		case '[': // CSI: parameters, then a final byte
			j := i + 2
			for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
				j++
			}
			if j >= len(line) {
				i = len(line)
				continue
			}
			if line[j] == 'm' {
				closeSpan()
				st.apply(line[i+2 : j])
				openSpan()
			}
			i = j + 1
		case ']': // OSC, to BEL or ESC \
			j := i + 2
			end := -1
			for ; j < len(line); j++ {
				if line[j] == 0x07 {
					end = j + 1
					break
				}
				if line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\' {
					end = j + 2
					break
				}
			}
			if end < 0 {
				i = len(line)
				continue
			}
			body := line[i+2 : j]
			if rest, ok := strings.CutPrefix(body, "8;"); ok {
				_, target, _ := strings.Cut(rest, ";")
				closeLink()
				if href, ok := webLink(target); ok {
					closeSpan()
					b.WriteString(`<a href="` + html.EscapeString(href) + `" target="_blank" rel="noopener noreferrer">`)
					link = href
					openSpan()
				}
			}
			i = end
		case 'P', 'X', '^', '_': // a string to ST (or BEL), dropped
			end := strings.Index(line[i+2:], "\x1b\\")
			if bel := strings.IndexByte(line[i+2:], 0x07); bel >= 0 && (end < 0 || bel < end) {
				i += 2 + bel + 1
			} else if end >= 0 {
				i += 2 + end + 2
			} else {
				i = len(line)
			}
		default: // any other escape, whole: intermediate bytes, then its final byte
			j := i + 1
			for j < len(line) && line[j] >= 0x20 && line[j] <= 0x2f {
				j++
			}
			i = j + 1
		}
	}
	closeSpan()
	if link != "" {
		b.WriteString("</a>")
	}
	return b.String()
}
