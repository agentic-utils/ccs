package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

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
		if got := shortTitle(github.PRInfo{Title: c.title, Draft: c.draft}); got != c.want {
			t.Errorf("shortTitle(%q, draft %v) = %q, want %q", c.title, c.draft, got, c.want)
		}
	}
	p := github.PRInfo{Title: "feat: \x1b]0;pwned\x07water\u009b2J it"}
	if got := shortTitle(p); got != "Water it" {
		t.Errorf("a title is cleaned before its prefix goes: %q", got)
	}
}

const gardenURL = "https://github.com/example/"

// gardenModel is a made-up orchestrator with a PR of its own and four
// children: the most recently active has only drafts, the next one waiting
// on a review, the oldest something ready and failing.
func gardenModel(t *testing.T, width int) model {
	t.Helper()
	at := func(h int) string { return time.Now().UTC().Add(-time.Duration(h) * time.Hour).Format(time.RFC3339) }
	conv := func(id, name string, h int, prs ...string) transcript.Conversation {
		for i := range prs {
			prs[i] = gardenURL + prs[i]
		}
		return transcript.Conversation{SessionID: id, Title: name, IsCustomTitle: true, LastTimestamp: at(h), PRs: prs}
	}
	m := initialModel(buildItems([]transcript.Conversation{
		conv("o", "head-gardener", 0, "garden-docs/pull/3"),
		conv("d", "trellis-ideas", 1, "garden-web/pull/20", "garden-web/pull/21"),
		conv("w", "autumn-planting-plan", 2, "garden-web/pull/30"),
		conv("a", "garden-api-fixes-and-a-name-over-28-columns", 5, "garden-infra/pull/7", "garden-api/pull/15", "garden-api/pull/12"),
	}), "", nil)
	m.width, m.height = width, 40
	m.launchRecs = sessions.ParentsFile{Parents: map[string]sessions.ParentRec{}}
	for _, k := range []string{"trellis-ideas", "autumn-planting-plan", "garden-api-fixes-and-a-name-over-28-columns"} {
		m.launchRecs.Parents[k] = sessions.ParentRec{Child: k, Parent: "head-gardener"}
	}
	m.launchLoaded, m.launchResN = true, -1
	m.sortList()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "o" })
	m.fetchPRs = func([]string) (map[string]github.PRInfo, error) { return nil, nil }
	m.prs = map[string]github.PRInfo{
		gardenURL + "garden-docs/pull/3": {State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Title: "docs: say when to prune"},
		gardenURL + "garden-web/pull/20": {State: "OPEN", Draft: true, Title: "[DRAFT] ABC-9/feat: a taller trellis"},
		gardenURL + "garden-web/pull/21": {State: "OPEN", Draft: true, Title: "feat: a wider trellis"},
		gardenURL + "garden-web/pull/30": {State: "OPEN", MergeState: "BLOCKED", Review: "REVIEW_REQUIRED", Title: "feat: plan the autumn beds"},
		gardenURL + "garden-api/pull/12": {State: "OPEN", MergeState: "CLEAN", Title: "ABC-123/feat: replace the sample plant names"},
		gardenURL + "garden-api/pull/15": {State: "OPEN", MergeState: "BLOCKED", Checks: "FAILURE", Title: "fix(api): refuse a second watering on the same day",
			Failing: []string{"Integration tests: greenhouse north", "Integration tests: greenhouse south"}},
		gardenURL + "garden-infra/pull/7": {State: "OPEN", Draft: true, Title: "ABC-124/feat: let the shed read the tap schedule"},
	}
	m.prsGen++
	return openPop(m)
}

func popLines(m model) []string { return strings.Split(strip2(m.linkTabBody(m.linksView())), "\n") }

// ^O's PRs tab: the session's own PRs first, then each child named once, in
// full, over its PRs; children with something to act on first, drafts-only
// ones last; mark, name, title and status in columns.
func TestPRTabGroupsAndColumns(t *testing.T) {
	m := gardenModel(t, 120)
	var got []string
	for _, l := range popLines(m)[2:] {
		if strings.TrimSpace(l) == "" {
			break
		}
		got = append(got, strings.TrimRight(l, " "))
	}
	want := []string{
		"  ◷ garden-docs#3   Say when to prune                        review required",
		"garden-api-fixes-and-a-name-over-28-columns · 3",
		"  ✓ garden-api#12   Replace the sample plant names           ready to merge",
		"  ✗ garden-api#15   Refuse a second watering on the same day 2 checks failing",
		"  ○ garden-infra#7  Let the shed read the tap schedule       draft",
		"autumn-planting-plan · 1",
		"  ◷ garden-web#30   Plan the autumn beds                     review required",
		"trellis-ideas · 2",
		"  ○ garden-web#20   A taller trellis                         draft",
		"  ○ garden-web#21   A wider trellis                          draft",
	}
	for i := range want { // two columns between title and status
		for _, s := range []string{"review required", "ready to merge", "2 checks failing", "draft"} {
			if strings.HasPrefix(want[i], "  ") && strings.HasSuffix(want[i], s) {
				want[i] = strings.TrimSuffix(want[i], s) + " " + s
			}
		}
	}
	if len(got) > 0 {
		got[0] = strings.Replace(got[0], "› ", "  ", 1)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A long status is cut to its column, so it never squeezes a title out, and
// at every width a row fits and keeps most of its room for the title.
func TestPRTabTitleKeepsItsRoom(t *testing.T) {
	for _, width := range []int{50, 80, 120, 200} {
		m := gardenModel(t, width)
		u := gardenURL + "garden-api/pull/15"
		p := m.prs[u]
		p.Title = "fix: refuse a second watering on the same day, unless the soil sensor in that bed has read dry for more than three hours in a row"
		p.Failing = []string{"a check whose name is far longer than any title ought to be"}
		m.prs[u] = p
		l := m.linksView()
		for i, it := range l.shown {
			rows := m.prRowDrawn(it, l.prCols, i == l.cur)
			for _, r := range rows {
				if w := ansi.StringWidth(r); w > l.width-1 {
					t.Errorf("%d: %d columns in %d: %q", width, w, l.width-1, strip2(r))
				}
			}
			if it.url != u {
				continue
			}
			all := strip2(strings.Join(rows, "\n"))
			if !strings.Contains(all, "✗ ") || !strings.Contains(all, "1 check failing") || !strings.Contains(all, "garden-api#15") {
				t.Errorf("%d: the mark, name and status: %q", width, all)
			}
			at := strings.Index(all, "Refuse")
			title, _, _ := strings.Cut(all[max(at, 0):], "…")
			if at < 0 || ansi.StringWidth(title) < min(prTitleMin, l.width/2)-1 {
				t.Errorf("%d: the title keeps its room: %q", width, all)
			}
		}
		if v := strings.Join(popLines(m), "\n"); strings.Count(v, "garden-api-fixes") != 1 {
			t.Errorf("%d: the child named once:\n%s", width, v)
		}
	}
}

// A narrow popup gives a PR two lines; the keys and a click take it as one
// row, and a status landing changes no row's height.
func TestPRTabStacked(t *testing.T) {
	m := gardenModel(t, 50)
	l := m.linksView()
	if !l.prCols.stacked || len(l.shown) != 7 {
		t.Fatalf("stacked at 50 columns: %+v", l.prCols)
	}
	for i := range l.shown {
		if l.lines(i) != 2 {
			t.Errorf("row %d takes %d lines", i, l.lines(i))
		}
	}
	m.prs[gardenURL+"garden-api/pull/12"] = github.PRInfo{}
	if after := m.linksView(); !slices.Equal(after.disp, l.disp) {
		t.Error("a status or title not known changes no row's height")
	}
	m.moveLinks(1)
	if m.prRow() != gardenURL+"garden-api/pull/12" {
		t.Errorf("down goes to the next PR, over the heading: %s", m.prRow())
	}
	m.height = 14
	seen := map[int]bool{}
	for range 10 {
		v := m.linksView()
		if v.at < v.start || v.at+v.curLines() > v.end {
			t.Fatalf("the highlighted PR isn't all in view: %+v", v)
		}
		for r := v.start; r < v.end; r++ {
			if v.disp[r] >= 0 {
				seen[v.disp[r]] = true
			}
		}
		m.pageLinks(1)
	}
	if len(seen) != 7 {
		t.Errorf("paging down passes over none: %v", seen)
	}
}

// The order is the one the popup opened with: a PR that turns ready, or
// merges, changes where it is.
func TestPRTabOrderHoldsWhileOpen(t *testing.T) {
	m := gardenModel(t, 120)
	urls := func(m model) (out []string) {
		for _, l := range m.linksShown() {
			out = append(out, l.url)
		}
		return
	}
	before := urls(m)
	m.linksCursor = 6
	at := m.prRow()
	m.applyPRs(prDoneMsg{infos: map[string]github.PRInfo{
		at:                               {State: "OPEN", MergeState: "CLEAN", Title: "feat: a wider trellis"},
		gardenURL + "garden-api/pull/12": {State: "MERGED", Title: "feat: replace the sample plant names"},
	}})
	if after := urls(m); !slices.Equal(before, after) || m.prRow() != at {
		t.Errorf("rows moved: %v then %v, on %s", before, after, m.prRow())
	}
	if v := strip2(m.View()); !strings.Contains(v, "› ✓ garden-web#21") || !strings.Contains(v, "+ garden-api#12") {
		t.Errorf("each row shows its status now:\n%s", v)
	}
}

// The filter finds a PR by what its row leaves out too, and heads what it
// finds with the session's name.
func TestPRTabFilterFindsWhatRowsLeaveOut(t *testing.T) {
	for query, want := range map[string]string{
		"abc-123":            "garden-api/pull/12", // the ticket
		"greenhouse south":   "garden-api/pull/15", // a failing check
		"checks failing":     "garden-api/pull/15",
		"garden-infra":       "garden-infra/pull/7",
		"garden-api#15":      "garden-api/pull/15",
		"autumn-planting":    "garden-web/pull/30", // the session
		"fix(api): refuse a": "garden-api/pull/15", // the full title
	} {
		m := gardenModel(t, 120)
		m.linksInput.SetValue(query)
		if rows := m.linksShown(); len(rows) != 1 || rows[0].url != gardenURL+want {
			t.Errorf("%q finds %+v, want %s", query, rows, want)
		}
	}
	m := gardenModel(t, 120)
	m.linksInput.SetValue("taller")
	if v := strip2(m.View()); !strings.Contains(v, "trellis-ideas · 2") {
		t.Errorf("a match keeps its session's heading:\n%s", v)
	}
}

func TestPRTabFinishedReadTheSame(t *testing.T) {
	m := gardenModel(t, 120)
	m.closePopup()
	u := gardenURL + "garden-docs/pull/3"
	m.prs[u] = github.PRInfo{State: "MERGED", Title: "ABC-1/docs: say when to prune"}
	m.prsGen++
	m = openPop(m)
	if v := strip2(m.View()); !strings.Contains(v, "▸ 1 finished") || strings.Contains(v, "Say when to prune") {
		t.Fatalf("folded away:\n%s", v)
	}
	m.linksCursor = len(m.linksShown()) - 1
	m = pressKey(m, tea.KeyEnter)
	if v := strip2(m.View()); !strings.Contains(v, "+ garden-docs#3   Say when to prune ") {
		t.Errorf("a finished PR is a row like the others:\n%s", v)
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
		if got := sameNumber(a, b) && samePR(a, b, created); got != c.want {
			t.Errorf("%s and %s: same %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// A PR two sessions touched under its repo's old and new names is one row,
// one count and one PR in the preview and on ^G.
func TestRenamedRepoPRListedOnce(t *testing.T) {
	m := gardenModel(t, 120)
	m.closePopup()
	oldURL, newURL := gardenURL+"Garden.Shed/pull/5", gardenURL+"garden-shed/pull/5"
	for _, list := range [][]listItem{m.items, m.filtered} {
		for i := range list {
			switch list[i].conv.SessionID {
			case "w":
				list[i].conv.PRs = []string{newURL}
			case "a":
				list[i].conv.PRs = []string{oldURL, newURL}
			}
		}
	}
	m.listGen++
	p := github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "feat: a shed door", CreatedAt: "2026-03-01T10:00:00Z"}
	m.prs[oldURL], m.prs[newURL] = p, p
	m.prsGen++
	n := 0
	boss := m.filtered[m.cursor].conv
	for _, l := range m.prLinks(boss) {
		if l.url == oldURL || l.url == newURL {
			n++
		}
	}
	if n != 1 {
		t.Errorf("listed %d times: %+v", n, m.prLinks(boss))
	}
	if line := strip2(m.childPRLine(boss)); !strings.Contains(line, "✓1 ") {
		t.Errorf("counted once: %q", line)
	}
	both := transcript.Conversation{PRs: []string{oldURL, newURL}}
	if c := m.prCounts(both); c[github.PRReady] != 1 || len(m.sessionPRs(both)) != 1 {
		t.Errorf("once in a session that holds both: %v %v", c, m.sessionPRs(both))
	}
	m.board = []github.PRRow{{PR: oldURL, Group: "ready"}, {PR: newURL, Group: "ready", Owners: []string{"shed"}}}
	if rows := m.boardItems(); len(rows) != 1 || rows[0].url != newURL {
		t.Errorf("^G lists the one with an owner: %+v", rows)
	}
	if _, ok := m.boardRow(oldURL); !ok {
		t.Error("the other address still finds its row")
	}
}

// ^G's list: the short title on a line of its own, then what it is and how
// it stands, a long list of failing checks not pushing the owner off.
func TestPRScreenRowsReadAtAGlance(t *testing.T) {
	m := gardenModel(t, 120)
	now := time.Now()
	r := github.PRRow{PR: gardenURL + "garden-api/pull/15", Owners: []string{"garden-api-fixes"}, CreatedAt: now.Add(-50 * time.Hour).UTC().Format(time.RFC3339)}
	first, second := m.boardLines(r, now, 70)
	if got := strip2(first); got != "✗ Refuse a second watering on the same day" {
		t.Errorf("first line %q", got)
	}
	if got := strip2(second); got != "  garden-api#15 · 2 checks failing · garden-api-fixes · 2d ago" {
		t.Errorf("second line %q", got)
	}
	m.prs[r.PR] = github.PRInfo{}
	if first, _ := m.boardLines(r, now, 70); !strings.Contains(strip2(first), "garden-api#15") {
		t.Errorf("named while its title isn't known: %q", first)
	}
}

func TestShortNameKeepsTheNumber(t *testing.T) {
	if got := shortName("a-very-long-repository-name#1234", 16); got != "a-very-lon…#1234" {
		t.Errorf("got %q", got)
	}
}

func BenchmarkPRTab(b *testing.B) {
	m := model{width: 120, height: 40, linksOpen: true, linksTab: tabPRs, prs: map[string]github.PRInfo{}}
	for i := range 300 {
		u := fmt.Sprintf("%sgarden-api/pull/%d", gardenURL, i+1)
		m.links = append(m.links, linkItem{url: u, from: "kid", group: "kid", groupN: 300})
		m.prs[u] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "ABC-123/feat: replace the sample plant names"}
	}
	m.linkTabs = map[string]*linkTab{tabPRs: {items: m.links, nameW: prNameWidth(m.links)}}
	for b.Loop() {
		m.linkTabBody(m.linksView())
	}
}
