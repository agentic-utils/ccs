package github

import "testing"

const gardenURL = "https://github.com/example/"

func TestShortTitle(t *testing.T) {
	for _, c := range []struct {
		title string
		draft bool
		want  string
	}{
		{"ABC-123/feat: replace the sample names", false, "Replace the sample names"},
		{"ABC-123/DEF-4/fix: two tickets", false, "Two tickets"},
		{"fix(watering can): refuse a second watering", false, "Refuse a second watering"},
		{"chore: Already a capital", false, "Already a capital"},
		{"[DRAFT] ABC-123/feat: try a trellis", true, "Try a trellis"},
		{"feat: [draft] try a trellis", true, "Try a trellis"},
		{"fix: iTerm tabs keep their place", false, "iTerm tabs keep their place"},
		{"build: go.mod drops a module", false, "go.mod drops a module"},
		{"docs: élan", false, "Élan"},
		// Not sure of these, so as they are.
		{"[DRAFT] not marked a draft", false, "[DRAFT] not marked a draft"},
		{"ABC-123: the number may be the subject", false, "ABC-123: the number may be the subject"},
		{"UTF-8 names in the plant list", false, "UTF-8 names in the plant list"},
		{"feat!: drop the old tap", false, "feat!: drop the old tap"},
		{"garden: water the beds", false, "garden: water the beds"},
		{"fixes: more than one", false, "fixes: more than one"},
		{`Revert "feat: a trellis"`, false, `Revert "feat: a trellis"`},
		{"lower case as written", false, "lower case as written"},
		{"feat: ", false, "feat:"},
		{"", false, ""},
	} {
		if got := ShortTitle(PRInfo{Title: c.title, Draft: c.draft}); got != c.want {
			t.Errorf("ShortTitle(%q, draft %v) = %q, want %q", c.title, c.draft, got, c.want)
		}
	}
	p := PRInfo{Title: "feat: \x1b]0;pwned\x07water\u009b2J it"}
	if got := ShortTitle(p); got != "Water it" {
		t.Errorf("a title is cleaned before its prefix goes: %q", got)
	}
}

func TestSamePR(t *testing.T) {
	when := map[string]string{
		gardenURL + "Some.Repo/pull/7": "2026-03-01T10:00:00Z", gardenURL + "some-repo/pull/7": "2026-03-01T10:00:00Z",
		gardenURL + "some_repo/pull/7": "2026-03-01T10:00:01Z", gardenURL + "other/pull/7": "2026-03-01T10:00:00Z",
	}
	created := func(u string) string { return when[u] }
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Some.Repo/pull/7", "some-repo/pull/7", true},   // a rename: alike, opened in the same second
		{"SOME-repo/pull/8", "some-repo/pull/8", true},   // case only: GitHub ignores it
		{"some_repo/pull/7", "some-repo/pull/7", false},  // alike, but opened apart: two repos
		{"other/pull/7", "some-repo/pull/7", false},      // same number and second, another repo
		{"Some.Repo/pull/9", "some-repo/pull/9", false},  // not looked up yet
		{"some-repo/pull/7", "some-repo/pull/17", false}, // another number
	} {
		a, b := gardenURL+c.a, gardenURL+c.b
		if got := SameNumber(a, b) && SamePR(a, b, created); got != c.want {
			t.Errorf("%s and %s: same %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestShortNameKeepsTheNumber(t *testing.T) {
	if got := ShortName("a-very-long-repository-name#1234", 16); got != "a-very-lon…#1234" {
		t.Errorf("got %q", got)
	}
}
