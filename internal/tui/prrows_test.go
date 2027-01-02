package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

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

func TestSessionWorkersByReadiness(t *testing.T) {
	for _, width := range []int{80, 120, 190} {
		m := gardenModel(t, width)
		rows := m.screenRows()
		if len(rows) != 7 || rows[0].section != "ready" || rows[1].section != "needs you" || rows[6].section != "draft" {
			t.Fatalf("readiness order: %+v", rows)
		}
		for _, r := range rows {
			if r.worker != "" && !slices.Contains(m.screenPR(r).Owners, r.worker) {
				t.Fatalf("missing worker %s", r.worker)
			}
		}
		for _, line := range strings.Split(m.View(), "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatal(line)
			}
		}
	}
}

func TestPRTabRegroupsWithoutLosingSelection(t *testing.T) {
	m := gardenModel(t, 120)
	urls := func(m model) (out []string) {
		for _, l := range m.screenRows() {
			out = append(out, l.url)
		}
		return
	}
	before := urls(m)
	m.selectPR(gardenURL + "garden-web/pull/21")
	at := m.prRow()
	m.applyPRs(prDoneMsg{infos: map[string]github.PRInfo{
		at:                               {State: "OPEN", MergeState: "CLEAN", Title: "feat: a wider trellis"},
		gardenURL + "garden-api/pull/12": {State: "MERGED", Title: "feat: replace the sample plant names"},
	}})
	// The last draft is now ready and the first ready PR is merged.
	// Only those two rows change places.
	want := slices.Clone(before)
	want[0], want[len(want)-1] = want[len(want)-1], want[0]
	rows := m.screenRows()
	if after := urls(m); !slices.Equal(want, after) || m.prRow() != at || rows[0].section != "ready" || rows[len(rows)-1].section != "done" {
		t.Errorf("rows moved: %v then %v, on %s", before, after, m.prRow())
	}
	if v := strip2(m.View()); !strings.Contains(v, "garden-web#21") || !strings.Contains(v, "garden-api#12") {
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
		m.prScr.filter.SetValue(query)
		if rows := m.screenRows(); len(rows) != 1 || rows[0].url != gardenURL+want {
			t.Errorf("%q finds %+v, want %s", query, rows, want)
		}
	}
	m := gardenModel(t, 120)
	m.width = 190
	m.prScr.filter.SetValue("taller")
	m.moveScreen(0)
	if v := strip2(m.View()); !strings.Contains(v, "trellis-ideas") {
		t.Errorf("a match names its session:\n%s", v)
	}
}

func TestPRTabFinishedReadTheSame(t *testing.T) {
	m := gardenModel(t, 120)
	m.closePopup()
	u := gardenURL + "garden-docs/pull/3"
	m.prs[u] = github.PRInfo{State: "MERGED", Title: "ABC-1/docs: say when to prune"}
	m.prsGen++
	m = openPop(m)
	rows := m.screenRows()
	if last := rows[len(rows)-1]; last.url != u || last.section != "done" {
		t.Fatalf("finished PR last: %+v", last)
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
	first, second := m.boardLines(r, "", now, 70)
	if got := strip2(first); got != "✗ Refuse a second watering on the same day" {
		t.Errorf("first line %q", got)
	}
	if got := strip2(second); got != "  garden-api#15 · 2 checks failing · garden-api-fixes"+strings.Repeat(" ", 15)+"2d" {
		t.Errorf("second line %q", got)
	}
	m.prs[r.PR] = github.PRInfo{}
	if first, _ := m.boardLines(r, "", now, 70); !strings.Contains(strip2(first), "garden-api#15") {
		t.Errorf("named while its title isn't known: %q", first)
	}
}

func BenchmarkPRTab(b *testing.B) {
	m := model{width: 120, height: 40, linksOpen: true, linksTab: tabPRs, prs: map[string]github.PRInfo{}}
	for i := range 300 {
		u := fmt.Sprintf("%sgarden-api/pull/%d", gardenURL, i+1)
		m.links = append(m.links, linkItem{url: u, from: "kid", group: "kid", groupN: 300})
		m.prs[u] = github.PRInfo{State: "OPEN", MergeState: "CLEAN", Title: "ABC-123/feat: replace the sample plant names"}
	}
	m.linkTabs = map[string]*linkTab{tabPRs: {items: m.links}}
	m.beginTabs(transcript.Conversation{}, m.links)
	m.switchTab(tabPRs)
	for b.Loop() {
		m.prListPane(50, 32)
	}
}
