package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestRegexInitialSearchAndEdits(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "one", Title: "Build-api"}}, {conv: transcript.Conversation{SessionID: "two", Title: "notes", Messages: []transcript.Message{{Role: "user", Text: "build-web"}}}}}, "^build-(api|web)$", nil)
	if len(m.filtered) != 2 || m.filtered[0].conv.SessionID != "one" || m.hitCount(m.filtered[1]) != 1 {
		t.Fatalf("initial results: %v", m.filtered)
	}
	if got := search(&m, "(?-i)^build-api$"); len(got) != 0 {
		t.Fatal(got)
	}
	search(&m, "(")
	if !strings.Contains(m.filterHint(60), "Invalid regex") {
		t.Fatal(m.filterHint(60))
	}
	if got := search(&m, "(api)"); !slices.Equal(got, []string{"one"}) || m.filterHint(60) != "" {
		t.Fatal(got)
	}
	if got := search(&m, "(api)|web"); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestRegexPreview(t *testing.T) {
	m := filterModel(t)
	q := "^FIXING (the|a) login$"
	if got := search(&m, q); !slices.Equal(got, []string{"worker"}) {
		t.Fatal(got)
	}
	c := m.filtered[0].conv
	lines := buildPreviewLines(c, q, 80)
	if countHits(c, q) != 1 || len(hitLinesIn(lines)) != 1 || !strings.Contains(strings.Join(lines, "\n"), "\033[43;30mfixing the login") {
		t.Fatal(lines)
	}
	for _, zero := range []string{"^", "$", "("} {
		if countHits(c, zero) != 0 || highlight("abc", zero) != "abc" {
			t.Fatal(zero)
		}
	}
	if got := highlight("λ猫猫", "猫+"); got != "λ\033[43;30m猫猫\033[49;39m" {
		t.Fatal(got)
	}
	if got := search(&m, "^/w/delta$"); !slices.Contains(got, "cx") {
		t.Fatal(got)
	}
	if got := search(&m, "is:busy login"); !slices.Equal(got, []string{"worker"}) {
		t.Fatal(got)
	}
}

func TestDirectRegexAndOrdinarySearch(t *testing.T) {
	m := filterModel(t)
	for q, want := range map[string][]string{
		"^work":        {"waiter", "worker"},
		"waiter|quiet": {"quiet", "waiter"},
		"login fixing": nil,
		"is:busy ^fix": {"worker"},
	} {
		if got := search(&m, q); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", q, got, want)
		}
	}
	if q := sessionQuery("is:busy (?-i)Foo  BAR kind:claude"); q.Free() != "(?-i)Foo  BAR" || len(q.Filters) != 2 {
		t.Fatal(q)
	}
	m = initialModel([]listItem{{conv: transcript.Conversation{SessionID: "file", Cwd: "src/mainXgo"}}}, "src/main.go", nil)
	if len(m.filtered) != 1 {
		t.Fatal("dot in path must match any character")
	}
	if len(search(&m, "src/[")) != 1 || !strings.Contains(m.filterHint(60), "Invalid regex") {
		t.Fatal("invalid edit lost results")
	}
	if len(search(&m, `src/main\.go`)) != 0 {
		t.Fatal("escaped dot matched X")
	}
}
