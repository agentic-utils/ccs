package github

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// localWorld points the transcripts at a fresh folder and forgets what was read.
func localWorld(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return dir }
	forget := func() {
		localCache.Lock()
		localCache.files = map[string]*localFile{}
		localCache.Unlock()
	}
	forget()
	t.Cleanup(func() { transcript.GetProjectsDir = old; forget() })
	return dir
}

// say appends lines to a session's transcript (rel under the projects folder).
func say(t *testing.T, rel string, lines ...string) {
	t.Helper()
	path := filepath.Join(transcript.GetProjectsDir(), rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString(strings.Join(lines, "\n") + "\n")
}

// ran is a Bash call's line and answered its result's, as Claude Code writes them.
func ran(id, cmd string, at time.Time) string {
	in, _ := json.Marshal(map[string]string{"command": cmd})
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":%s}]}}`, at.UTC().Format(time.RFC3339), id, in)
}

func answered(id, out string, failed bool, at time.Time) string {
	text, _ := json.Marshal(out)
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":%t,"content":%s}]}}`, at.UTC().Format(time.RFC3339), id, failed, text)
}

func prLink(u string) string { return fmt.Sprintf(`{"type":"pr-link","prUrl":%q}`, u) }

func named(name string) string {
	return fmt.Sprintf(`{"type":"custom-title","customTitle":%q}`, name)
}

func TestGhActsReadsCreateAndMergeCommands(t *testing.T) {
	type want struct {
		merge, auto, bare, disable, mixed bool
		urls                              []string
		nums                              []int
	}
	for cmd, wants := range map[string][]want{
		"gh pr create --fill":                                 {{}},
		"gh pr merge 12 --merge":                              {{merge: true, nums: []int{12}}},
		"gh pr merge --auto --merge":                          {{merge: true, auto: true, bare: true}},
		`gh pr merge "$PR" --merge 2>&1 | tail -1`:            {{merge: true, bare: true}},
		"gh pr merge https://github.com/o/r/pull/3 --squash":  {{merge: true, urls: []string{"https://github.com/o/r/pull/3"}}},
		"gh pr merge 7 --repo o/r --merge --delete-branch":    {{merge: true, urls: []string{"https://github.com/o/r/pull/7"}}},
		"gh pr merge -R o/r --match-head-commit abc123 7":     {{merge: true, urls: []string{"https://github.com/o/r/pull/7"}}},
		"gh pr merge --repo=o/r 7 --body 'ship it' --merge":   {{merge: true, urls: []string{"https://github.com/o/r/pull/7"}}},
		"gh pr create --fill && gh pr merge --auto --merge":   {{}, {merge: true, auto: true, bare: true}},
		"gh pr merge 1 --merge; gh pr merge 2 --merge":        {{merge: true, nums: []int{1}}, {merge: true, nums: []int{2}}},
		"gh pr view 5 --json state && git log --merges":       nil,
		"gh pr merge 7 --disable-auto":                        {{merge: true, disable: true, nums: []int{7}}},
		"gh pr create --fill; gh pr view 3 --json url":        {{mixed: true}},
		"gh pr create --fill || gh pr create --draft --fill":  {{mixed: true}},
		"cd /tmp && gh pr checks 9 --watch && gh pr merge 9 ": {{merge: true, nums: []int{9}}},
		// Only a gh that is the command counts: never one in a quoted pattern,
		// a message, a comment or a here-document.
		"grep -ciE 'pulls/[0-9]+/merge|merge-async|gh pr merge' /tmp/x.output": nil,
		`grep -c "gh pr merge" log; echo 'gh pr create --fill'`:                nil,
		`git commit -m "fix: say gh pr merge 3 merged it"`:                     nil,
		"echo gh pr merge 3":      nil,
		"ls # then gh pr merge 3": nil,
		"cat <<'EOF' > notes.md\ngh pr merge 3 --merge\nEOF\nwc -l notes.md": nil,
		"cat <<EOF\ngh pr create\nEOF\ngh pr merge 5 --merge":                {{merge: true, nums: []int{5}}},
		"xgh pr merge 3": nil,
		// …and one run through a variable, a wrapper or a subshell does.
		"GH_TOKEN=x gh pr merge 6 --merge":                     {{merge: true, nums: []int{6}}},
		"timeout 60 gh pr merge 6 --merge":                     {{merge: true, nums: []int{6}}},
		"env A=1 B=2 gh pr merge 6":                            {{merge: true, nums: []int{6}}},
		`url=$(gh pr create --fill) && echo "$url"`:            {{}},
		`echo "made $(gh pr create --fill)"`:                   {{}},
		"(cd r && gh pr merge 6 --merge)":                      {{merge: true, nums: []int{6}}},
		"for p in 1 2; do gh pr merge \"$p\" --merge; done":    {{merge: true, nums: []int{1, 2}}},
		"if true; then { gh pr merge 6; }; fi":                 {{merge: true, nums: []int{6}}},
		"gh pr view 6 >/dev/null 2>&1 && gh pr merge 6 --auto": {{merge: true, auto: true, nums: []int{6}}},
	} {
		got := ghActs(cmd)
		if len(got) != len(wants) {
			t.Errorf("%q: %d acts, want %d: %+v", cmd, len(got), len(wants), got)
			continue
		}
		for i, w := range wants {
			a := got[i]
			if a.Merge != w.merge || a.Auto != w.auto || a.Bare != w.bare || a.Disable != w.disable || a.Mixed != w.mixed || !slices.Equal(a.URLs, w.urls) || !slices.Equal(a.Nums, w.nums) {
				t.Errorf("%q: act %d is %+v, want %+v", cmd, i, a, w)
			}
		}
	}
}

// A gh pr merge in a loop names each item of the loop's literal list, with
// --repo/-R as given; a list built at run time names nothing ccs can read.
func TestGhActsExpandLoopLists(t *testing.T) {
	u := func(ns ...int) []string {
		var out []string
		for _, n := range ns {
			out = append(out, fmt.Sprintf("https://github.com/o/r/pull/%d", n))
		}
		return out
	}
	type want struct {
		bare bool
		urls []string
		nums []int
	}
	for cmd, w := range map[string]want{
		"for n in 101 102 103; do gh pr merge $n --repo o/r --merge; done":                              {urls: u(101, 102, 103)},
		"for pr in 7 8\ndo\n  gh pr merge \"${pr}\" -R o/r --squash && echo ok\ndone":                   {urls: u(7, 8)},
		"for n in {7..9}; do gh pr merge \"$n\" -R o/r; done":                                           {urls: u(7, 8, 9)},
		"for n in '#4' \"5\"; do gh pr merge $n --repo=o/r; done":                                       {urls: u(4, 5)},
		"for u in https://github.com/o/r/pull/3 https://github.com/o/r/pull/4; do gh pr merge $u; done": {urls: u(3, 4)},
		"for n in 1 2; do gh pr merge $n --merge; done":                                                 {nums: []int{1, 2}},
		"echo 11 12 | xargs -n1 gh pr merge --repo o/r --merge":                                         {urls: u(11, 12)},
		"printf '%s\\n' 11 12 | xargs -I{} gh pr merge {} -R o/r --merge":                               {urls: u(11, 12)},
		"while read -r n; do gh pr merge $n -R o/r; done <<< \"21 22\"":                                 {urls: u(21, 22)},
		"while read n; do gh pr merge \"$n\" -R o/r; done <<EOF\n21\n22\nEOF":                           {urls: u(21, 22)},
		"printf '%s\\n' 21 22 | while IFS= read -r n; do gh pr merge $n -R o/r; done":                   {urls: u(21, 22)},
		// Partly literal: the rest may be any PR, so it stays Bare as well.
		"for n in 101 $MORE; do gh pr merge $n -R o/r; done": {bare: true, urls: u(101)},
		// Lists built at run time, a file, or a variable from elsewhere.
		"for n in $(seq 101 103); do gh pr merge $n -R o/r; done":                       {bare: true},
		"for n in $(gh pr list -R o/r -q '.[].number'); do gh pr merge $n -R o/r; done": {bare: true},
		"gh pr list -R o/r -q '.[].number' | xargs -n1 gh pr merge -R o/r":              {bare: true},
		"while read n; do gh pr merge $n -R o/r; done < prs.txt":                        {bare: true},
		"for m in 1 2; do echo; done; gh pr merge $n -R o/r":                            {bare: true},
	} {
		got := ghActs(cmd)
		if len(got) != 1 {
			t.Errorf("%q: %d acts, want 1: %+v", cmd, len(got), got)
			continue
		}
		if a := got[0]; !a.Merge || a.Bare != w.bare || !slices.Equal(a.URLs, w.urls) || !slices.Equal(a.Nums, w.nums) {
			t.Errorf("%q: %+v, want %+v", cmd, a, w)
		}
	}
	// xargs running something else that only prints the words merged nothing.
	if got := ghActs("echo 1 2 | xargs -n1 echo gh pr merge -R o/r"); len(got) != 0 {
		t.Errorf("xargs echo: %+v", got)
	}
}

func TestTextNamesAPR(t *testing.T) {
	p := &WatchedPR{URL: "https://github.com/o/widget/pull/12", Repo: "o/widget", Number: 12}
	for text, want := range map[string]bool{
		"merged https://github.com/o/widget/pull/12":  true,
		"https://github.com/o/widget/pull/12.":        true,
		"https://github.com/o/widget/pull/123":        false,
		"REPO = 'o/widget'\nPRS = [10, 12, 14]":       true,
		"gh pr merge $n -R O/Widget\nmerging #12 ...": true,
		"REPO = 'o/widget'\nPRS = [120, 112, 1.12]":   false,
		"REPO = 'o/widget-ui'\nPRS = [12]":            false,
		"REPO = 'foo/widget'\nPRS = [12]":             false,
		"PRS = [12]":                                  false,
		"":                                            false,
	} {
		if got := textNames(text, p); got != want {
			t.Errorf("%q: %t, want %t", text, got, want)
		}
	}
}

// The merges a session ran from a loop with literal numbers and --repo are
// its own, outright; a PR no transcript names stays not_local.
func TestLocalActsCreditALoopsMerges(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	say(t, "p/s-sweep.jsonl", named("sweep"),
		ran("t1", "for n in 201 202 203; do gh pr merge $n --repo o/widget --merge --delete-branch; done", now),
		answered("t1", "", false, now.Add(30*time.Second)))
	l := LocalActs(now)
	for _, n := range []int{201, 202, 203} {
		p := &WatchedPR{URL: fmt.Sprintf("https://github.com/o/widget/pull/%d", n), Repo: "o/widget", Number: n}
		if by, how := l.merger(p, now.Add(time.Duration(n-200)*8*time.Second)); by == nil || by.Name != "sweep" || by.Inferred || how != MergeLocal {
			t.Errorf("#%d, listed in the loop: %+v %q", n, by, how)
		}
	}
	for _, p := range []*WatchedPR{
		{URL: "https://github.com/o/widget/pull/204", Repo: "o/widget", Number: 204},
		{URL: "https://github.com/o/gadget/pull/202", Repo: "o/gadget", Number: 202},
	} {
		if by, how := l.merger(p, now.Add(10*time.Second)); by != nil || how != MergeNotLocal {
			t.Errorf("%s, which no transcript names, merged as the loop ran: %+v %q", p.URL, by, how)
		}
	}
	p := &WatchedPR{URL: "https://github.com/o/widget/pull/201", Repo: "o/widget", Number: 201}
	if by, how := l.merger(p, now.Add(time.Hour)); by != nil || how != MergeNotLocal {
		t.Errorf("merged an hour after the loop ended: %+v %q", by, how)
	}
}

// A script the session wrote with Write and then ran merged the PRs it names,
// by inference; one it doesn't name, or merged at another time, it didn't.
func TestLocalActsInferAScriptsMerges(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	script := "/tmp/scratch/merge_ready.py"
	body := "import subprocess\nREPO = \"o/widget\"\nfor n in [301, 302]:\n" +
		"    subprocess.run([\"gh\", \"pr\", \"merge\", str(n), \"-R\", REPO, \"--merge\"], check=True)\n"
	say(t, "p/s-tidy.jsonl", named("tidy"), wrote("w1", script, body, now.Add(-time.Minute)),
		ran("t1", "python3 "+script, now))
	p := &WatchedPR{URL: "https://github.com/o/widget/pull/301", Repo: "o/widget", Number: 301}
	if by, how := LocalActs(now).merger(p, now.Add(5*time.Second)); by != nil || how != "" {
		t.Errorf("a script still running has said nothing yet: %+v %q", by, how)
	}
	say(t, "p/s-tidy.jsonl", answered("t1", "done\n", false, now.Add(20*time.Second)))
	l := LocalActs(now)
	for _, n := range []int{301, 302} {
		p := &WatchedPR{URL: fmt.Sprintf("https://github.com/o/widget/pull/%d", n), Repo: "o/widget", Number: n}
		if by, how := l.merger(p, now.Add(10*time.Second)); by == nil || by.Name != "tidy" || !by.Inferred || how != MergeLocal {
			t.Errorf("#%d, named by the script it ran: %+v %q", n, by, how)
		}
	}
	for _, p := range []*WatchedPR{
		{URL: "https://github.com/o/widget/pull/303", Repo: "o/widget", Number: 303},
		{URL: "https://github.com/o/gadget/pull/301", Repo: "o/gadget", Number: 301},
	} {
		if by, how := l.merger(p, now.Add(10*time.Second)); by != nil || how != MergeNotLocal {
			t.Errorf("%s, which the script doesn't name: %+v %q", p.URL, by, how)
		}
	}
	if by, how := l.merger(p, now.Add(time.Hour)); by != nil || how != MergeNotLocal {
		t.Errorf("merged an hour after the script ended: %+v %q", by, how)
	}
	// Another session's script naming it too: can't tell whose.
	say(t, "p/s-other.jsonl", wrote("w1", "/tmp/other/m.sh", "gh pr merge 301 -R o/widget\n", now),
		ran("t1", "bash /tmp/other/m.sh", now), answered("t1", "", false, now.Add(20*time.Second)))
	if by, how := LocalActs(now).merger(p, now.Add(10*time.Second)); by != nil || how != MergeNotLocal {
		t.Errorf("two sessions' scripts name it: %+v %q", by, how)
	}
	// …unless a session's own gh pr merge names it outright.
	say(t, "p/s-sure.jsonl", named("sure"), ran("t1", "gh pr merge 301 -R o/widget --merge", now.Add(5*time.Second)),
		answered("t1", "", false, now.Add(12*time.Second)))
	if by, how := LocalActs(now).merger(p, now.Add(10*time.Second)); by == nil || by.Name != "sure" || by.Inferred || how != MergeLocal {
		t.Errorf("a gh pr merge naming it wins over scripts: %+v %q", by, how)
	}
	// A file of another name, or one rewritten to merge nothing, merges nothing.
	localWorld(t)
	say(t, "p/s-tidy.jsonl", wrote("w1", script, body, now.Add(-time.Minute)),
		ran("t1", "python3 /tmp/scratch/my_merge_ready.py", now), answered("t1", "", false, now.Add(20*time.Second)),
		wrote("w2", script, "print('o/widget 301')\n", now.Add(time.Minute)),
		ran("t2", "python3 "+script, now.Add(2*time.Minute)), answered("t2", "", false, now.Add(3*time.Minute)))
	for _, at := range []time.Time{now.Add(10 * time.Second), now.Add(150 * time.Second)} {
		if by, how := LocalActs(now).merger(p, at); by != nil || how != MergeNotLocal {
			t.Errorf("at %v no merge script ran: %+v %q", at.Sub(now), by, how)
		}
	}
}

// A loop over a list ccs can't read merges by inference what its command or
// output names, and nothing else.
func TestLocalActsInferAnUnreadLoopsMerges(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	say(t, "p/s-loop.jsonl", named("loop"),
		ran("t1", "for n in $(gh pr list -R o/widget --json number -q '.[].number'); do echo \"merging $n\"; gh pr merge $n -R o/widget --merge; done", now),
		answered("t1", "merging 401\nmerging 402\n", false, now.Add(20*time.Second)))
	l := LocalActs(now)
	p := &WatchedPR{URL: "https://github.com/o/widget/pull/402", Repo: "o/widget", Number: 402}
	if by, how := l.merger(p, now.Add(10*time.Second)); by == nil || by.Name != "loop" || !by.Inferred || how != MergeLocal {
		t.Errorf("printed by the loop as it ran: %+v %q", by, how)
	}
	p = &WatchedPR{URL: "https://github.com/o/widget/pull/403", Repo: "o/widget", Number: 403}
	if by, how := l.merger(p, now.Add(10*time.Second)); by != nil || how != MergeNotLocal {
		t.Errorf("named nowhere: %+v %q", by, how)
	}
}

func TestLocalActsFindWhoOpenedAPR(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	pr := "https://github.com/o/r/pull/1"
	say(t, "p/s-alpha.jsonl", named("alpha"),
		ran("t1", "gh pr create --fill", now), answered("t1", "Creating pull request\n"+pr+"\n", false, now.Add(3*time.Second)))
	// beta only looked at it: no gh pr create, so never its opener.
	say(t, "p/s-beta.jsonl", ran("t1", "gh pr view "+pr, now), answered("t1", pr, false, now), prLink(pr))
	l := LocalActs(now)
	created := now.Add(2 * time.Second).UTC().Format(time.RFC3339)
	if by := l.opener(&WatchedPR{URL: pr, CreatedAt: created}); by == nil || by.Session != "s-alpha" || by.Name != "alpha" {
		t.Errorf("the session whose gh pr create printed it opened it: %+v", by)
	}
	if by := l.opener(&WatchedPR{URL: pr}); by == nil || by.Session != "s-alpha" {
		t.Errorf("with no creation time the address alone decides: %+v", by)
	}
	// A create that printed the address of a PR made at another time (a list
	// in the same command) didn't open it.
	if by := l.opener(&WatchedPR{URL: pr, CreatedAt: now.Add(-time.Hour).UTC().Format(time.RFC3339)}); by != nil {
		t.Errorf("a PR created an hour before the command wasn't opened by it: %+v", by)
	}
	if by := l.opener(&WatchedPR{URL: "https://github.com/o/r/pull/2"}); by != nil {
		t.Errorf("nobody here opened #2: %+v", by)
	}
	// A subagent's gh pr create is its session's.
	sub := "https://github.com/o/r/pull/9"
	say(t, "p/s-alpha/subagents/agent-a1.jsonl", ran("t1", "gh pr create --fill", now), answered("t1", sub, false, now))
	if by := LocalActs(now).opener(&WatchedPR{URL: sub}); by == nil || by.Session != "s-alpha" || by.Name != "alpha" {
		t.Errorf("a subagent's PR belongs to the session that started it: %+v", by)
	}
	// A create beside another gh command: the address printed may be the
	// other's (the create may not even have run), so it opened nothing.
	seen := "https://github.com/o/r/pull/7"
	say(t, "p/s-beta.jsonl", ran("t3", "false && gh pr create --fill; gh pr view 7 --json url --jq .url", now), answered("t3", seen, false, now))
	if by := LocalActs(now).opener(&WatchedPR{URL: seen}); by != nil {
		t.Errorf("an address another gh command may have printed isn't a create's: %+v", by)
	}
	// A refused or failed create opened nothing.
	failed := "https://github.com/o/r/pull/8"
	say(t, "p/s-beta.jsonl", ran("t2", "gh pr create --fill", now), answered("t2", "a pull request already exists:\n"+failed, true, now))
	if by := LocalActs(now).opener(&WatchedPR{URL: failed}); by != nil {
		t.Errorf("a failed gh pr create opened nothing: %+v", by)
	}
}

// answeredCreated is a Bash result on which Claude Code recorded the call
// creating pr (toolUseResult.gitOperation).
func answeredCreated(id, out, pr string, at time.Time) string {
	text, _ := json.Marshal(out)
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":false,"content":%s}]},"toolUseResult":{"stdout":%s,"gitOperation":{"pr":{"url":%q,"action":"created"}}}}`,
		at.UTC().Format(time.RFC3339), id, text, text, pr)
}

// wrote is a Write call's line.
func wrote(id, path, content string, at time.Time) string {
	in, _ := json.Marshal(map[string]string{"file_path": path, "content": content})
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","id":%q,"name":"Write","input":%s}]}}`, at.UTC().Format(time.RFC3339), id, in)
}

func TestGhCreateCallFindsCreatesInScripts(t *testing.T) {
	for text, want := range map[string]bool{
		"gh pr create --fill":                      true,
		`url = gh("pr", "create", "-R", repo)`:     true,
		`subprocess.run(["gh", "pr", "create"])`:   true,
		`{"content":"gh(\"pr\", \"create\", x)"}`:  true, // as a raw transcript line holds it
		`gh("pr", "list", "--head", BRANCH)`:       false,
		"gh pr view 3":                             false,
		"ghpr create":                              false,
		`gh api repos/o/r/pulls -f title=x create`: false,
	} {
		if got := ghCreateCall.MatchString(text); got != want {
			t.Errorf("%q: %t, want %t", text, got, want)
		}
	}
}

// A create beside another gh command takes Claude Code's own record of the
// PR it created.
func TestLocalActsTakeTheCreateClaudeCodeRecorded(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	pr := "https://github.com/o/infra/pull/41"
	created := now.Add(5 * time.Second).UTC().Format(time.RFC3339)
	say(t, "p/s-folders.jsonl", named("folders"),
		ran("t1", "gh run view 5 --log | grep -a 'Apply complete'; gh pr create --fill", now),
		answeredCreated("t1", "Apply complete!\n"+pr, pr, now.Add(8*time.Second)))
	if by := LocalActs(now).opener(&WatchedPR{URL: pr, CreatedAt: created}); by == nil || by.Name != "folders" {
		t.Errorf("the PR Claude Code recorded the call creating: %+v", by)
	}
	// Without that record a Mixed create still takes no address.
	other := "https://github.com/o/infra/pull/42"
	say(t, "p/s-folders.jsonl", ran("t2", "gh pr view 42 --json url; gh pr create --fill", now),
		answered("t2", other, false, now.Add(8*time.Second)))
	if by := LocalActs(now).opener(&WatchedPR{URL: other, CreatedAt: created}); by != nil {
		t.Errorf("an address beside another gh command, with no record: %+v", by)
	}
}

// A session that opens PRs with a script it wrote (a loop over repos) opened
// the ones the script printed while it ran.
func TestLocalActsCreditAScriptTheSessionWrote(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	script := "/tmp/scratch/scripts/open_prs.py"
	body := "def gh(*a):\n    return subprocess.run([\"gh\", *a]).stdout\n" +
		"existing = gh(\"pr\", \"list\", \"--head\", BRANCH)\nurl = gh(\"pr\", \"create\", \"-R\", repo)\n"
	a, b := "https://github.com/o/widget/pull/182", "https://github.com/o/gadget/pull/38"
	say(t, "p/s-owners.jsonl", named("owners"), wrote("w1", script, body, now),
		ran("t1", "S="+script+"; python3 $S team widget gadget", now.Add(time.Second)))
	at := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	if by := LocalActs(now).opener(&WatchedPR{URL: a, CreatedAt: at(10 * time.Second)}); by != nil {
		t.Errorf("a script still running has opened nothing yet: %+v", by)
	}
	say(t, "p/s-owners.jsonl", answered("t1", "widget\tmain\t"+a+"\ngadget\tmain\t"+b+"\n", false, now.Add(time.Minute)))
	l := LocalActs(now)
	for _, u := range []string{a, b} {
		if by := l.opener(&WatchedPR{URL: u, CreatedAt: at(20 * time.Second)}); by == nil || by.Name != "owners" {
			t.Errorf("%s, printed by the session's own script as it ran: %+v", u, by)
		}
	}
	if by := l.opener(&WatchedPR{URL: a}); by != nil {
		t.Errorf("with no creation time a script's output decides nothing: %+v", by)
	}
	if by := l.opener(&WatchedPR{URL: a, CreatedAt: at(-time.Hour)}); by != nil {
		t.Errorf("a PR made an hour before the script ran (its gh pr list) wasn't its: %+v", by)
	}
	// Another session's script printed it too: can't tell whose, so nobody's.
	say(t, "p/s-other.jsonl", wrote("w1", "/tmp/other/mk.sh", "for r in x y; do gh pr create -R o/$r; done\n", now),
		ran("t1", "cd /tmp/other && bash mk.sh", now), answered("t1", a, false, now.Add(time.Minute)))
	if by := LocalActs(now).opener(&WatchedPR{URL: a, CreatedAt: at(20 * time.Second)}); by != nil {
		t.Errorf("two sessions' scripts printed it: %+v", by)
	}
	// …unless a sure create says whose it is.
	say(t, "p/s-sure.jsonl", named("sure"), ran("t1", "gh pr create --fill", now), answered("t1", a, false, now.Add(time.Minute)))
	if by := LocalActs(now).opener(&WatchedPR{URL: a, CreatedAt: at(20 * time.Second)}); by == nil || by.Name != "sure" {
		t.Errorf("a plain gh pr create that printed it wins over scripts: %+v", by)
	}
	// A file of another name, or one that opens no PRs, isn't a create.
	localWorld(t)
	say(t, "p/s-owners.jsonl", wrote("w1", script, body, now), wrote("w2", "/tmp/scratch/list.py", "gh(\"pr\", \"list\")\n", now),
		ran("t1", "python3 /tmp/scratch/my_open_prs.py; python3 /tmp/scratch/list.py", now),
		answered("t1", a, false, now.Add(time.Minute)))
	if by := LocalActs(now).opener(&WatchedPR{URL: a, CreatedAt: at(20 * time.Second)}); by != nil {
		t.Errorf("neither command runs the script that opens PRs: %+v", by)
	}
}

func TestLocalActsFindHowAPRMerged(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	p := &WatchedPR{URL: "https://github.com/o/r/pull/4", Repo: "o/r", Number: 4}
	merged := now.Add(time.Minute)
	if by, how := LocalActs(now).merger(p, merged); by != nil || how != MergeNotLocal {
		t.Errorf("no session merged it: %+v %q", by, how)
	}
	// alpha turned on auto-merge earlier; gh named the current branch, and
	// the PR is one of alpha's.
	say(t, "p/s-alpha.jsonl", named("alpha"), prLink(p.URL),
		ran("t1", "gh pr merge --auto --merge", now), answered("t1", "", false, now.Add(time.Second)))
	if by, how := LocalActs(now).merger(p, merged); by == nil || by.Name != "alpha" || how != MergeAuto {
		t.Errorf("auto-merge alpha turned on: %+v %q", by, how)
	}
	// beta ran gh pr merge 4 as it merged: beta merged it, whatever was armed.
	say(t, "p/s-beta.jsonl", named("beta"), prLink(p.URL),
		ran("t1", "gh pr merge 4 --merge", merged.Add(-2*time.Second)), answered("t1", "", false, merged.Add(time.Second)))
	if by, how := LocalActs(now).merger(p, merged); by == nil || by.Name != "beta" || how != MergeLocal {
		t.Errorf("the session whose gh pr merge ran when it merged: %+v %q", by, how)
	}
	// The same command at another time, a refused one, and a number that is
	// another repo's PR don't account for a merge.
	other := &WatchedPR{URL: "https://github.com/o/other/pull/4", Repo: "o/other", Number: 4}
	if by, how := LocalActs(now).merger(other, merged); by != nil || how != MergeNotLocal {
		t.Errorf("gh pr merge 4 isn't a merge of another repo's #4 that merged at the same moment: %+v %q", by, how)
	}
	if by, how := LocalActs(now).merger(p, merged.Add(time.Hour)); by == nil || by.Name != "alpha" || how != MergeAuto {
		t.Errorf("a gh pr merge an hour before it merged didn't merge it: %+v %q", by, how)
	}
	// Auto-merge turned off again: a later merge isn't alpha's auto-merge,
	// and turning it off merges nothing.
	say(t, "p/s-alpha.jsonl", ran("t9", "gh pr merge --disable-auto", merged.Add(2*time.Hour)), answered("t9", "", false, merged.Add(2*time.Hour)))
	if by, how := LocalActs(now).merger(p, merged.Add(2*time.Hour)); by != nil || how != MergeNotLocal {
		t.Errorf("auto-merge turned off, then merged elsewhere: %+v %q", by, how)
	}
	localWorld(t)
	say(t, "p/s-gamma.jsonl", ran("t1", "gh pr merge 4 --merge", merged), answered("t1", "Permission for this action was denied", true, merged))
	if by, how := LocalActs(now).merger(p, merged); by != nil || how != MergeNotLocal {
		t.Errorf("a refused gh pr merge merged nothing: %+v %q", by, how)
	}
	// A gh pr merge that hasn't come back (waiting on a permission prompt)
	// merged nothing yet: not said either way until it does.
	say(t, "p/s-gamma.jsonl", prLink(p.URL), ran("t2", "gh pr merge 4 --merge", merged))
	if by, how := LocalActs(now).merger(p, merged.Add(time.Minute)); by != nil || how != "" {
		t.Errorf("a merge command still running decides nothing: %+v %q", by, how)
	}
	say(t, "p/s-gamma.jsonl", answered("t2", "", false, merged.Add(2*time.Minute)))
	if by, how := LocalActs(now).merger(p, merged.Add(time.Minute)); by == nil || by.Session != "s-gamma" || how != MergeLocal {
		t.Errorf("once it comes back, it merged it: %+v %q", by, how)
	}
	if by, how := LocalActs(now).merger(p, time.Time{}); by != nil || how != "" {
		t.Errorf("with no merge time nothing is said: %+v %q", by, how)
	}
}

// gh pr merge on a base with a merge queue only queues the PR; GitHub merges
// it minutes later, and it's still that session's merge.
func TestLocalActsCreditAQueuedMerge(t *testing.T) {
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	p := &WatchedPR{URL: "https://github.com/o/r/pull/4", Repo: "o/r", Number: 4}
	say(t, "p/s-alpha.jsonl", named("alpha"), prLink(p.URL),
		ran("t1", "gh pr merge 4 --merge", now), answered("t1", "! The merge strategy for main is set by the merge queue", false, now.Add(time.Second)))
	if by, how := LocalActs(now).merger(p, now.Add(10*time.Minute)); by == nil || by.Name != "alpha" || how != MergeAuto {
		t.Errorf("alpha queued it: %+v %q", by, how)
	}
}

// A session that links a PR and, seconds after it merged in the browser,
// searched a file for the words "gh pr merge" didn't merge it.
func TestLocalActsIgnoreAMergeOnlyMentioned(t *testing.T) {
	localWorld(t)
	merged := time.Now().Truncate(time.Second)
	p := &WatchedPR{URL: "https://github.com/o/widget/pull/12", Repo: "o/widget", Number: 12}
	say(t, "p/s-delta.jsonl", named("delta"), prLink(p.URL),
		ran("t1", "grep -ciE 'mergePullRequest|pulls/[0-9]+/merge|gh pr merge' /tmp/task.output", merged.Add(8*time.Second)),
		answered("t1", "0", false, merged.Add(9*time.Second)))
	if by, how := LocalActs(merged).merger(p, merged); by != nil || how != MergeNotLocal {
		t.Errorf("a grep for the words isn't a merge: %+v %q", by, how)
	}
	// The same session really merging it, by the current branch, still is.
	say(t, "p/s-delta.jsonl", ran("t2", "gh pr merge --merge", merged.Add(-time.Second)), answered("t2", "", false, merged.Add(time.Second)))
	if by, how := LocalActs(merged).merger(p, merged); by == nil || by.Name != "delta" || how != MergeLocal {
		t.Errorf("a bare gh pr merge of its own PR as it merged: %+v %q", by, how)
	}
}

func TestLocalActsReadOnlyWhatWasAppended(t *testing.T) {
	dir := localWorld(t)
	now := time.Now().Truncate(time.Second)
	a, b := "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	say(t, "p/s-alpha.jsonl", ran("t1", "gh pr create --fill", now))
	if by := LocalActs(now).opener(&WatchedPR{URL: a}); by != nil {
		t.Errorf("a call still running has opened nothing: %+v", by)
	}
	say(t, "p/s-alpha.jsonl", answered("t1", a, false, now)) // its result, on a later read
	if by := LocalActs(now).opener(&WatchedPR{URL: a}); by == nil {
		t.Error("the result of a call read earlier is matched to it")
	}
	path := filepath.Join(dir, "p", "s-alpha.jsonl")
	localCache.Lock()
	off := localCache.files[path].off
	localCache.Unlock()
	if info, _ := os.Stat(path); off != info.Size() {
		t.Errorf("read up to %d of %d", off, info.Size())
	}
	// A transcript nobody wrote to for days isn't read, and is forgotten.
	say(t, "p/s-old.jsonl", ran("t1", "gh pr create --fill", now), answered("t1", b, false, now))
	old := now.Add(-localLookback - time.Hour)
	os.Chtimes(filepath.Join(dir, "p", "s-old.jsonl"), old, old)
	if by := LocalActs(now).opener(&WatchedPR{URL: b}); by != nil {
		t.Errorf("an old transcript isn't read: %+v", by)
	}
	os.Chtimes(path, old, old)
	LocalActs(now)
	localCache.Lock()
	n := len(localCache.files)
	localCache.Unlock()
	if n != 0 {
		t.Errorf("transcripts gone quiet are forgotten: %d kept", n)
	}
}

// eventsSince runs one pass and returns its events, decoded.
func eventsSince(t *testing.T, now time.Time) []PREvent {
	t.Helper()
	before, _ := os.ReadFile(PREventsPath())
	if err := WatchPass("me", "o", now); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(PREventsPath())
	var out []PREvent
	for _, line := range bytes.Split(bytes.TrimSpace(after[len(before):]), []byte("\n")) {
		var e PREvent
		if len(line) > 0 && json.Unmarshal(line, &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func TestWatchClaimsAPRForTheSessionThatOpenedIt(t *testing.T) {
	g := watchWorld(t)
	live := claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	passEvents(t, now) // the watch starts with nothing open

	mine := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean", createdAt: now.Add(time.Minute)}
	routine := &fakePR{repo: "o/a", number: 2, state: "open", head: "h2", mergeable: "clean", createdAt: now.Add(time.Minute)}
	pending(mine)
	pending(routine)
	g.prs = []*fakePR{mine, routine}
	say(t, "p/s-alpha.jsonl", ran("t1", "gh pr create --fill", now.Add(time.Minute)), answered("t1", mine.url(), false, now.Add(time.Minute)))

	events := eventsSince(t, now.Add(3*time.Minute))
	byPR := map[string]PREvent{}
	for _, e := range events {
		byPR[e.Event+" "+e.PR] = e
	}
	if e := byPR["new "+mine.url()]; e.Origin != OriginLocal || e.OpenedBy == nil || e.OpenedBy.Session != "s-alpha" {
		t.Errorf("new says which session opened it: %+v", e)
	}
	if e := byPR["new "+routine.url()]; e.Origin != OriginNotLocal || e.OpenedBy != nil {
		t.Errorf("new says no local session opened the other: %+v", e)
	}
	if e := byPR["claimed "+mine.url()]; !e.Auto || e.Session != "alpha" || e.SessionID != "s-alpha" || e.Head != "h1" {
		t.Errorf("the running session that opened it is given the claim: %+v", e)
	}
	if _, ok := byPR["claimed "+routine.url()]; ok {
		t.Error("a PR no local session opened is claimed for nobody")
	}
	c := LoadClaims().Claims[mine.url()]
	if len(c) != 1 || !c[0].Auto || c[0].Session != "s-alpha" || c[0].PID != os.Getppid() || c[0].ProcStart == "" {
		t.Errorf("the claim is the live session's: %+v", c)
	}
	rep, err := PRsList("me", "o", true, now.Add(4*time.Minute))
	if err != nil || len(rep.PRs) != 2 {
		t.Fatalf("prs: %+v %v", rep, err)
	}
	for _, r := range rep.PRs {
		switch r.PR {
		case mine.url():
			if r.Unowned || !slices.Equal(r.Owners, []string{"alpha"}) || r.Origin != OriginLocal {
				t.Errorf("owned by the session that opened it: %+v", r)
			}
		case routine.url():
			if !r.Unowned || r.Origin != OriginNotLocal {
				t.Errorf("unowned, and not a local session's: %+v", r)
			}
		}
	}
	if text := rep.Text(); !strings.Contains(text, "UNOWNED: no local session opened it") {
		t.Errorf("the list says why it's unowned:\n%s", text)
	}

	// Claimed once: nothing more is said while it stays owned.
	if got := eventsSince(t, now.Add(6*time.Minute)); len(got) != 0 {
		t.Errorf("no second claim: %+v", got)
	}
	// Released by its session: not claimed back.
	if _, err := Claim(mine.url(), true, now); err != nil {
		t.Fatal(err)
	}
	if got := eventsSince(t, now.Add(9*time.Minute)); len(got) != 0 || len(LoadClaims().Claims) != 0 {
		t.Errorf("a released PR stays released: %+v %+v", got, LoadClaims().Claims)
	}
	// The session gone: nobody to claim it for, and the list says who opened it.
	delete(live, os.Getppid())
	rep, _ = PRsList("me", "o", true, now.Add(10*time.Minute))
	if text := rep.Text(); !strings.Contains(text, "UNOWNED: s-alpha opened it and isn't running") {
		t.Errorf("an unowned PR names the session that opened it:\n%s", text)
	}
	// The release ends with the PR.
	mine.state, mine.mergedAt = "merged", now.Add(11*time.Minute)
	eventsSince(t, now.Add(12*time.Minute))
	if rel := LoadClaims().Released; len(rel) != 0 {
		t.Errorf("a release is forgotten once its PR ends: %+v", rel)
	}
}

func TestWatchLeavesAnOwnedPRAndCanBeToldNotToClaim(t *testing.T) {
	g := watchWorld(t)
	live := claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	passEvents(t, now)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	say(t, "p/s-alpha.jsonl", ran("t1", "gh pr create --fill", now), answered("t1", a.url(), false, now))

	old := AutoClaim
	AutoClaim = false
	t.Cleanup(func() { AutoClaim = old })
	if got := passEvents(t, now.Add(3*time.Minute)); !slices.Equal(got, []string{"new " + a.url()}) || len(LoadClaims().Claims) != 0 {
		t.Errorf("--no-auto-claim claims nothing: %v", got)
	}
	AutoClaim = true
	// beta took it over by hand: the opener isn't added beside it.
	// (alpha runs on as another process; the claiming one is beta's.)
	alpha := live[os.Getppid()]
	alpha.PID = 4242
	live[4242] = alpha
	live[os.Getppid()] = PRClaim{Session: "s-beta", Name: "beta", PID: os.Getppid(), ProcStart: "Tue Nov  3 08:00:00 2026"}
	if _, err := Claim(a.url(), false, now); err != nil {
		t.Fatal(err)
	}
	if got := passEvents(t, now.Add(6*time.Minute)); len(got) != 0 {
		t.Errorf("an owned PR is left alone: %v", got)
	}
	if c := LoadClaims().Claims[a.url()]; len(c) != 1 || c[0].Session != "s-beta" {
		t.Errorf("one owner: %+v", c)
	}
}

func TestWatchLearnsLateWhoOpenedAPR(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	passEvents(t, now)
	a := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	pending(a)
	g.prs = []*fakePR{a}
	// GitHub lists the PR before the gh pr create that made it has come back.
	say(t, "p/s-alpha.jsonl", ran("t1", "gh pr create --fill", now))
	if got := eventsSince(t, now.Add(3*time.Minute)); len(got) != 1 || got[0].Event != "new" || got[0].Origin != OriginNotLocal {
		t.Errorf("not known to be local yet: %+v", got)
	}
	say(t, "p/s-alpha.jsonl", answered("t1", a.url(), false, now.Add(4*time.Minute)))
	got := eventsSince(t, now.Add(6*time.Minute))
	if len(got) != 1 || got[0].Event != "claimed" || got[0].SessionID != "s-alpha" {
		t.Errorf("the late result gives it its opener and its owner: %+v", got)
	}
	if s, _ := LoadPRWatchState(); s.PRs[a.url()].Origin != OriginLocal || s.PRs[a.url()].OpenedBy == nil {
		t.Errorf("the state is corrected: %+v", s.PRs[a.url()])
	}
	// A release of a PR this watch doesn't cover is kept.
	if err := WithClaims(func(c *ClaimsFile) bool {
		c.Released = map[string][]string{"https://github.com/other/r/pull/5": {"s-alpha"}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	eventsSince(t, now.Add(9*time.Minute))
	if rel := LoadClaims().Released; len(rel) != 1 {
		t.Errorf("a release outside this watch's PRs stays: %+v", rel)
	}
	// ccs prs asking GitHub itself (the state gone stale) still says who opened it.
	FetchOpenPRs = func(string, string) (map[string]*WatchedPR, error) {
		return map[string]*WatchedPR{a.url(): {URL: a.url(), Repo: "o/a", Number: 1, State: "open"}}, nil
	}
	rep, err := PRsList("me", "o", false, now.Add(time.Hour))
	if err != nil || len(rep.PRs) != 1 || rep.PRs[0].Origin != OriginLocal || rep.PRs[0].OpenedBy == nil {
		t.Errorf("a fresh list keeps the opener: %+v %v", rep, err)
	}
}

func TestClaimIsAnEvent(t *testing.T) {
	watchWorld(t)
	claimEnv(t)
	now := time.Now()
	if _, err := Claim(claimA, false, now); err != nil {
		t.Fatal(err)
	}
	Claim(claimA, false, now) // again: the same owner, nothing new to say
	data, _ := os.ReadFile(PREventsPath())
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var e PREvent
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &e) != nil {
		t.Fatalf("one claimed event: %q", data)
	}
	want := PREvent{At: e.At, Event: "claimed", PR: claimA, Repo: "o/r", Number: 1, Session: "alpha", SessionID: "s-alpha"}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got %+v, want %+v", e, want)
	}
}

func TestWatchSaysHowAPRMerged(t *testing.T) {
	g := watchWorld(t)
	claimEnv(t)
	localWorld(t)
	now := time.Now().Truncate(time.Second)
	byHand := &fakePR{repo: "o/a", number: 1, state: "open", head: "h1", mergeable: "clean"}
	auto := &fakePR{repo: "o/a", number: 2, state: "open", head: "h2", mergeable: "clean"}
	browser := &fakePR{repo: "o/a", number: 3, state: "open", head: "h3", mergeable: "clean"}
	gone := &fakePR{repo: "o/a", number: 4, state: "open", head: "h4", mergeable: "clean"}
	g.prs = []*fakePR{byHand, auto, browser, gone}
	passEvents(t, now)

	at := now.Add(time.Minute)
	say(t, "p/s-alpha.jsonl", named("alpha"), prLink(auto.url()), prLink(byHand.url()),
		ran("t1", "gh pr merge --auto --merge", now), answered("t1", "", false, now),
		ran("t2", "gh pr merge 1 --merge", at.Add(-time.Second)), answered("t2", "", false, at.Add(time.Second)),
		ran("t3", "gh pr merge 4 --repo o/a --merge", at.Add(-time.Second)), answered("t3", "", false, at.Add(time.Second)))
	for _, p := range []*fakePR{byHand, auto, browser, gone} {
		p.state, p.mergedAt = "merged", at
	}
	// #4 merged without the merged search listing it: asked about directly.
	g.hideMerged = gone.url()
	got := map[string]PREvent{}
	for _, e := range eventsSince(t, now.Add(3*time.Minute)) {
		if e.Event == "merged" {
			got[e.PR] = e
		}
	}
	for p, want := range map[*fakePR][2]string{byHand: {MergeLocal, "alpha"}, auto: {MergeAuto, "alpha"}, browser: {MergeNotLocal, ""}, gone: {MergeLocal, "alpha"}} {
		e, who := got[p.url()], ""
		if e.MergedBy != nil {
			who = e.MergedBy.Name
		}
		if e.Merge != want[0] || who != want[1] {
			t.Errorf("#%d merged %q by %q, want %q by %q", p.number, e.Merge, who, want[0], want[1])
		}
	}
	rows := MergedList()
	if len(rows) != 4 {
		t.Fatalf("ccs prs --merged lists what merged: %+v", rows)
	}
	text := mergedText(rows)
	for _, want := range []string{"a#1", "merged by alpha", "auto-merge, turned on by alpha", "not merged by a local session"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q missing from:\n%s", want, text)
		}
	}
	var out, errs bytes.Buffer
	if RunPRs([]string{"--merged", "--json"}, &out, &errs) != 0 {
		t.Fatalf("ccs prs --merged --json: %s", errs.String())
	}
	var decoded []MergedRow
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || len(decoded) != 4 {
		t.Errorf("JSON rows: %v %s", err, out.String())
	}
}
