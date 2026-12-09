package tui

import (
	"strings"
	"sync"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
)

// A fenced code block with a language tag is coloured by chroma's lexer for
// it, as Claude Code colours one. Colours are the terminal's own 16 (keywords
// magenta, strings green, comments grey, a diff's added lines green and
// removed ones red), so they follow its theme, dark or light. Only foreground
// codes are used and every line ends with \033[39m, so a user message's
// background (userRows) and carryStyles' wrapping keep working.

// codeSpan is a run of one token's text and the foreground code it's drawn in
// ("" for the terminal's default).
type codeSpan struct{ fg, text string }

// codeColourMax bounds codeColourCache; when full it starts again.
const codeColourMax = 256

var (
	codeColourMu    sync.Mutex
	codeColourCache = map[string][][]codeSpan{}
)

// codeSpans splits a fenced block's lines into coloured spans, or returns nil
// when lang names no language chroma knows (then the block is drawn in one
// colour as before). Lexing is memoised by language and text, since a live
// session's preview is built again as each message arrives.
func codeSpans(lang string, body []string) [][]codeSpan {
	name := strings.ToLower(firstField(lang))
	if name == "" || len(body) == 0 {
		return nil
	}
	key := name + "\x00" + strings.Join(body, "\n")
	codeColourMu.Lock()
	spans, ok := codeColourCache[key]
	codeColourMu.Unlock()
	if ok {
		return spans
	}
	spans = lexSpans(name, body)
	codeColourMu.Lock()
	if len(codeColourCache) >= codeColourMax {
		codeColourCache = map[string][][]codeSpan{}
	}
	codeColourCache[key] = spans
	codeColourMu.Unlock()
	return spans
}

func firstField(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

func lexSpans(name string, body []string) [][]codeSpan {
	lexer := lexers.Get(name)
	if lexer == nil || lexer == lexers.Fallback || strings.EqualFold(lexer.Config().Name, "plaintext") {
		return nil
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, strings.Join(body, "\n"))
	if err != nil {
		return nil
	}
	lines := make([][]codeSpan, len(body))
	cur := 0
	for tok := it(); tok != chroma.EOF && cur < len(lines); tok = it() {
		fg := tokenColour(tok.Type)
		for i, part := range strings.Split(tok.Value, "\n") {
			if i > 0 {
				if cur++; cur >= len(lines) {
					break
				}
			}
			if part == "" {
				continue
			}
			if n := len(lines[cur]); n > 0 && lines[cur][n-1].fg == fg {
				lines[cur][n-1].text += part
			} else {
				lines[cur] = append(lines[cur], codeSpan{fg, part})
			}
		}
	}
	// The lexer must give back exactly the text it was given: anything else
	// and the block is drawn plain rather than wrong.
	for i, l := range lines {
		var b strings.Builder
		for _, s := range l {
			b.WriteString(s.text)
		}
		if b.String() != body[i] {
			return nil
		}
	}
	return lines
}

// tokenColour is the foreground SGR code for a token, "" for the default.
func tokenColour(t chroma.TokenType) string {
	switch {
	case t == chroma.GenericInserted:
		return "32"
	case t == chroma.GenericDeleted || t == chroma.GenericError || t == chroma.Error:
		return "31"
	case t == chroma.GenericHeading || t == chroma.GenericSubheading:
		return "36"
	case t.InCategory(chroma.Comment):
		return "90"
	case t.InCategory(chroma.Keyword):
		return "35"
	case t.InSubCategory(chroma.LiteralString):
		return "32"
	case t.InSubCategory(chroma.LiteralNumber):
		return "36"
	case t == chroma.NameFunction || t == chroma.NameClass || t == chroma.NameTag:
		return "34"
	case t == chroma.NameBuiltin || t == chroma.NameAttribute || t == chroma.NameDecorator:
		return "36"
	}
	return ""
}

// colourCodeLine draws one line of spans, with the search query highlighted
// inside them and each span's colour put back after a highlight.
func colourCodeLine(spans []codeSpan, query string) string {
	var b strings.Builder
	for _, s := range spans {
		fg := "\033[39m"
		if s.fg != "" {
			fg = "\033[" + s.fg + "m"
		}
		b.WriteString(fg)
		b.WriteString(strings.ReplaceAll(highlight(s.text, query), "\033[49;39m", "\033[49;39m"+fg))
	}
	b.WriteString("\033[39m")
	return b.String()
}
