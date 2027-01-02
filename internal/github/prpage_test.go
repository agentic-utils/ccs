package github

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

const pageURL = "https://github.com/acme/widgets/pull/9"

const pageAnswer = `{"data":{"repository":{"pullRequest":{"body":"the description","updatedAt":"2026-01-02T10:00:00Z","headRefOid":"abc","author":null,
"comments":{"totalCount":101,"nodes":[{"author":{"login":"bob"},"body":"hi","createdAt":"2026-01-02T09:00:00Z"}]},
"reviews":{"totalCount":2,"nodes":[{"author":{"login":"cy"},"state":"APPROVED","body":"ok","submittedAt":"2026-01-02T09:30:00Z"},{"author":{"login":"me"},"state":"PENDING","body":"draft","submittedAt":""}]},
"reviewThreads":{"totalCount":1,"nodes":[{"isResolved":true,"isOutdated":false,"path":"a.go","line":3,"originalLine":3,"diffSide":"RIGHT","comments":{"totalCount":1,"nodes":[{"author":{"login":"di"},"body":"nit","createdAt":"2026-01-02T09:10:00Z"}]}}]}}}}}`

// A PR's page is one GraphQL query, saved by its updatedAt: asked again
// with the same updatedAt it makes no call, forced or with another it
// does, and a failed query gives back the saved page with the error.
func TestFetchPRPageIsSavedByUpdatedAt(t *testing.T) {
	old, oldRun := state.SettingsPath, RunGH
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath, RunGH = old, oldRun })
	calls := 0
	fail := false
	RunGH = func(args ...string) ([]byte, error) {
		calls++
		if len(args) < 2 || args[0] != "api" || args[1] != "graphql" {
			t.Errorf("one GraphQL query: %v", args)
		}
		if fail {
			return nil, errors.New("gh: boom")
		}
		return []byte(pageAnswer), nil
	}
	p, err := FetchPRPage(pageURL, "", false)
	if err != nil || calls != 1 {
		t.Fatalf("read: %v, %d calls", err, calls)
	}
	if p.Body != "the description" || p.Author != "ghost" || p.Head != "abc" || len(p.Comments) != 1 || p.MoreComments != 100 {
		t.Errorf("page: %+v", p)
	}
	if len(p.Reviews) != 1 || p.Reviews[0].State != "APPROVED" {
		t.Errorf("a pending review left out: %+v", p.Reviews)
	}
	if len(p.Threads) != 1 || !p.Threads[0].Resolved || p.Threads[0].Line != 3 || p.Threads[0].Comments[0].Body != "nit" {
		t.Errorf("threads: %+v", p.Threads)
	}
	if _, err := FetchPRPage(pageURL, "2026-01-02T10:00:00Z", false); err != nil || calls != 1 {
		t.Errorf("unchanged: no call (%d, %v)", calls, err)
	}
	if _, err := FetchPRPage(pageURL, "2026-01-03T10:00:00Z", false); err != nil || calls != 2 {
		t.Errorf("changed: one call (%d, %v)", calls, err)
	}
	if _, err := FetchPRPage(pageURL, "2026-01-02T10:00:00Z", true); err != nil || calls != 3 {
		t.Errorf("forced: one call (%d, %v)", calls, err)
	}
	fail = true
	p, err = FetchPRPage(pageURL, "", true)
	if err == nil || p.Body != "the description" {
		t.Errorf("a failed read gives back the saved page with the error: %v %+v", err, p)
	}
}

// A PR's files come from REST through the ETag cache, every page, cleaned.
func TestFetchPRFilesReadsTheFilesList(t *testing.T) {
	old, oldRun := state.SettingsPath, RunGH
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath, RunGH = old, oldRun })
	var paths []string
	RunGH = func(args ...string) ([]byte, error) {
		paths = append(paths, args[1])
		return []byte(`[{"filename":"a.go","status":"renamed","previous_filename":"b.go","additions":2,"deletions":1,"patch":"@@ -1 +1 @@\n-x\n+y"},{"filename":"logo.png","status":"added"}]`), nil
	}
	fs, err := FetchPRFiles(pageURL)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 2 || fs[0].Previous != "b.go" || fs[0].Additions != 2 || !strings.Contains(fs[0].Patch, "+y") || fs[1].Patch != "" {
		t.Errorf("files: %+v", fs)
	}
	if len(paths) != 1 || !strings.HasPrefix(paths[0], "repos/acme/widgets/pulls/9/files?per_page=100") {
		t.Errorf("one REST page: %v", paths)
	}
}

func TestPageLatestOpinions(t *testing.T) {
	raw := strings.Replace(pageAnswer, `"author":null`, `"author":{"login":"dev","name":"Dev Example"},
 "latestOpinionatedReviews":{"totalCount":5,"nodes":[
 {"author":{"login":"cy"},"state":"DISMISSED"},
 {"author":{"login":"bob"},"state":"CHANGES_REQUESTED"},
 {"author":{"login":"z"},"state":"APPROVED","commit":{"oid":"gone"}},
 {"author":{"login":"a"},"state":"APPROVED","commit":{"oid":"old"}},
 {"author":{"login":"b"},"state":"APPROVED","commit":{"oid":"abc"}}]},
 "commits":{"nodes":[{"commit":{"oid":"abc","parents":{"totalCount":1,"nodes":[{"oid":"old"}]}}}]}`, 1)
	p, err := parsePRPage(pageURL, []byte(raw), time.Time{})
	if err != nil || p.AuthorName != "Dev Example" || p.Incomplete || len(p.Approvals) != 3 || p.Approvals[0].Login != "a" || p.Approvals[0].Behind != 1 || p.Approvals[1].Behind != 0 || p.Approvals[2].Behind != -1 {
		t.Fatalf("%+v %v", p, err)
	}
}

// A thread keeps what says where it is: a range's start, the side, whether
// it is on the whole file, and the last lines of the code it was written on.
func TestThreadsKeepTheirPlaceAndCode(t *testing.T) {
	hunk := `@@ -10,6 +10,7 @@ func a()\n one\n-two\n+2\n+extra\n three\n four\n+five`
	nodes := `{"id":"T1","isOutdated":true,"path":"a.go","line":null,"originalLine":15,"originalStartLine":null,"diffSide":"RIGHT","subjectType":"LINE","first":{"nodes":[{"diffHunk":"` + hunk + `"}]},"comments":{"totalCount":0,"nodes":[]}},
{"id":"T2","path":"a.go","line":15,"startLine":11,"originalLine":15,"originalStartLine":11,"diffSide":"RIGHT","subjectType":"LINE","first":{"nodes":[{"diffHunk":"` + hunk + `"}]},"comments":{"totalCount":0,"nodes":[]}},
{"id":"T3","path":"a.go","diffSide":"RIGHT","subjectType":"FILE","first":{"nodes":[{"diffHunk":""}]},"comments":{"totalCount":0,"nodes":[]}}`
	raw := pageAnswer[:strings.Index(pageAnswer, `"nodes":[{"isResolved"`)] + `"nodes":[` + nodes + `]}}}}}`
	p, err := parsePRPage(pageURL, []byte(raw), time.Time{})
	if err != nil || len(p.Threads) != 3 || !p.HunksRead {
		t.Fatalf("%+v %v", p, err)
	}
	one, two, three := p.Threads[0], p.Threads[1], p.Threads[2]
	if one.ID != "T1" || one.Line != 0 || one.OriginalLine != 15 || one.Hunk != "@@ -12 +12 @@\n+extra\n three\n four\n+five" {
		t.Errorf("an outdated thread keeps its last lines, numbered: %+v", one)
	}
	if two.StartLine != 11 || two.Hunk != "@@ -12 +11 @@\n+2\n+extra\n three\n four\n+five" {
		t.Errorf("one on a range keeps all of it: %+v", two)
	}
	if !three.WholeFile || three.Hunk != "" {
		t.Errorf("one on the whole file: %+v", three)
	}
}

// A page an older ccs saved has no hunks, so it is read again when it has
// threads.
func TestSavedPageWithoutHunksIsReadAgain(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath = old })
	p := PRPage{URL: pageURL, OpinionsRead: true, Newest: true, Threads: []PRThread{{Path: "a.go"}}}
	if err := WriteJSON(prPageFile(pageURL), p); err != nil {
		t.Fatal(err)
	}
	if _, ok := CachedPRPage(pageURL); ok {
		t.Error("threads without their code are read again")
	}
	p.HunksRead = true
	if err := WriteJSON(prPageFile(pageURL), p); err != nil {
		t.Fatal(err)
	}
	if _, ok := CachedPRPage(pageURL); !ok {
		t.Error("with it, the saved page serves")
	}
}

func TestApprovalAfterBaseUpdates(t *testing.T) {
	raw := strings.Replace(pageAnswer, `"author":null`, `"author":null, "baseRefName":"main","baseRef":{"target":{"history":{"nodes":[{"oid":"base"}]}}},
 "latestOpinionatedReviews":{"totalCount":2,"nodes":[{"state":"APPROVED","author":{"login":"ana"},"commit":{"oid":"old"}},{"state":"APPROVED","author":{"login":"checks","__typename":"Bot"},"commit":{"oid":"abc"}}]},
 "commits":{"nodes":[{"commit":{"oid":"abc","parents":{"totalCount":2,"nodes":[{"oid":"old"},{"oid":"base"}]}}}]}`, 1)
	for _, base := range []string{"base", "unrelated"} {
		p, err := parsePRPage(pageURL, []byte(strings.Replace(raw, `"oid":"base"`, `"oid":"`+base+`"`, 1)), time.Time{})
		if err != nil || len(p.Approvals) != 2 || p.Approvals[0].Behind != 1 || !p.Approvals[1].Bot || (p.Approvals[0].OnlyBase == "main") != (base == "base") {
			t.Fatalf("%+v %v", p.Approvals, err)
		}
	}
}

func TestOldApprovalsNeedAccountTypes(t *testing.T) {
	old := state.SettingsPath
	state.SettingsPath = t.TempDir() + "/settings.json"
	t.Cleanup(func() { state.SettingsPath = old })
	p := PRPage{URL: pageURL, OpinionsRead: true, Approvals: []PageApproval{{Login: "checks", Bot: true}}}
	for _, known := range []bool{false, true} {
		p.ApprovalKindsRead = known
		if err := WriteJSON(prPageFile(pageURL), p); err != nil {
			t.Fatal(err)
		}
		if _, ok := CachedPRPage(pageURL); ok != known {
			t.Fatalf("known=%v cached=%v", known, ok)
		}
	}
}

func TestApprovalFromDeletedAccount(t *testing.T) {
	raw := strings.Replace(pageAnswer, `"author":null`, `"author":null,"latestOpinionatedReviews":{"totalCount":1,"nodes":[{"author":null,"state":"APPROVED","commit":{"oid":"abc"}}]}`, 1)
	p, err := parsePRPage(pageURL, []byte(raw), time.Time{})
	if err != nil || len(p.Approvals) != 1 || !p.Approvals[0].Deleted {
		t.Fatalf("%+v %v", p.Approvals, err)
	}
}
