package transcript

import (
	"slices"
	"testing"
)

// Only a pattern symbol makes a search a pattern: names, code, prices, keys
// and punctuation are words.
func TestParseSearchPatternOrWords(t *testing.T) {
	for q, pattern := range map[string]bool{
		"main.go": false, "foo()": false, "foo(x)": false, "arr[0]": false, "C++": false, "why?": false, "is it foo(x)?": false,
		"$HOME": false, "a || b": false, "^X M": false, "wait...": false, "*.go": false, "v1.2": false, "50%": false, "a{b}": false,
		`"a|b"`: false, `"api.*" shut`: false, `C:\Users`: false,
		"shrink.*table": true, "build|test": true, "^build": true, "test$": true, `\bcat\b`: true, `main\.go`: true, "(?-i)Build": true,
		"[a-z]+": true, "(ab)+": true, `"a" b|c`: true,
	} {
		s, err := ParseSearch(q)
		if err != nil || s == nil || s.Pattern() != pattern {
			t.Errorf("%q: %+v %v, want a pattern %v", q, s, err, pattern)
		}
	}
	for _, q := range []string{"", " ", `"`, `""`} {
		if s, err := ParseSearch(q); s != nil || err != nil {
			t.Errorf("%q: %+v %v, want none", q, s, err)
		}
	}
	if _, err := ParseSearch("(a|"); err == nil {
		t.Error("a broken pattern is an error")
	}
}

func TestSearchMatch(t *testing.T) {
	for _, tc := range []struct {
		q, text string
		want    bool
	}{
		{"shrink table", "The Table was big, so we SHRINK it", true},
		{"shrink table", "shrink it", false},
		{"rink", "shrink it", false}, // from the start of a word
		{"main.go", "see src/main.go", true},
		{"main.go", "see src/mainXgo", false},
		{"foo()", "call foo() twice", true},
		{"()", "call foo() twice", true},
		{`"too big"`, "it is too\n big", true}, // any spaces between them
		{`"big too"`, "it is too big", false},
		{`"too big" it`, "it is too big", true},
		{`"too bi`, "it is too big", true}, // still being typed
		{"猫", "黒猫", true},
		{"big.*it", "big, shrink it", true},
		{"a*|", "bcd", false}, // matches nothing
	} {
		s, err := ParseSearch(tc.q)
		if err != nil {
			t.Fatal(tc.q, err)
		}
		if got := s.Match(tc.text); got != tc.want {
			t.Errorf("%q in %q: %v", tc.q, tc.text, got)
		}
		if got := len(s.Spans(tc.text)) > 0; tc.want && !got {
			t.Errorf("%q in %q: nothing to highlight", tc.q, tc.text)
		}
	}
}

func TestSearchMatchSession(t *testing.T) {
	c := Conversation{SessionID: "s1", Title: "checkout-pdf-gate", Cwd: "/w/shop", Messages: []Message{{Text: "fix the parser"}, {Text: "then the receipt page"}}}
	lower := SearchLowerOf(c)
	for _, tc := range []struct {
		q    string
		rank int
		ok   bool
	}{
		{"gate checkout", 0, true}, {"checkout pdf gate", RankExact, true}, {"Shop-Bot", RankExact, true}, {"checkout-pdf", 0, true}, {"bot", 0, true},
		{"fix parser", 2, true}, {"fix the parser", 1, true}, {"parser receipt", 0, false}, {"shop", 2, true}, {"shop|zoo", 0, true}, {"receipt|zoo", 1, true},
	} {
		s, _ := ParseSearch(tc.q)
		if rank, ok := s.MatchSession(c, lower, "shop-bot"); ok != tc.ok || ok && rank != tc.rank && tc.q != "shop" {
			t.Errorf("%q: rank %d %v, want %d %v", tc.q, rank, ok, tc.rank, tc.ok)
		}
	}
	s, _ := ParseSearch("parser receipt")
	a := s.Apart()
	if _, ok := a.MatchSession(c, lower, ""); !ok || !a.Match("fix the parser") || a.Match("neither") {
		t.Error("apart: a conversation with every word, a message with any")
	}
	if s, _ := ParseSearch("parser|receipt"); s.Apart() != nil {
		t.Error("a pattern is never apart")
	}
}

func TestSplitQueryKeepsQuotes(t *testing.T) {
	q := SplitQuery(`is:busy "is:closed now" Foo  bar kind:codex`)
	if !slices.Equal(q.Words, []string{`"is:closed now" Foo  bar`}) || len(q.Filters) != 2 {
		t.Errorf("%q %+v", q.Words, q.Filters)
	}
}
