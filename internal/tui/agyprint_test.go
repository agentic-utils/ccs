package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

const agyRunA = "0f1e2d3c-1111-4aaa-8bbb-000000000001"

// agyPrintFixture is an agy -p run as agy 1.5.29 writes it: no title, its
// preview the prompt's start, and a long prompt record cut in the middle,
// taking </USER_REQUEST> with it.
func agyPrintFixture(t *testing.T, id string, sum transcript.AgySummary) string {
	t.Helper()
	sum.ID = id
	uris, _ := json.Marshal([]string{"file:///w/flux-site/.claude/worktrees/revamp"})
	sum.WorkspaceURIs = string(uris)
	agyEnv(t, map[string]transcript.AgySummary{id: sum})
	return writeAgyTranscript(t, id,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-22T02:39:41Z","content":"<USER_REQUEST>\n/plan # Review brief: the flux site\n\nYou are reviewing the design\n<truncated 3592 bytes>\nwalkthrough.</PLAN>\n</ADDITIONAL_METADATA>","truncated_fields":["content"]}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-22T02:39:50Z","model":"gemini-4-neon-xhigh","content":"Here is my review."}`,
	)
}

func writeAgyLog(t *testing.T, name string, lines ...string) {
	t.Helper()
	dir := filepath.Join(transcript.AgyHome(), "log")
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func parseAgy(t *testing.T, path string) *transcript.Conversation {
	t.Helper()
	transcript.ParseCacheMu.Lock()
	delete(transcript.ParseCache, path)
	transcript.ParseCacheMu.Unlock()
	c, err := transcript.ParseAgyFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatalf("parse: %v %v", c, err)
	}
	return c
}

// agy's own log names each conversation print mode opened: that run is
// headless and spawned, and its topic is its prompt, not its id, though agy
// cut the record's closing tag.
func TestAgyPrintRunIsHeadlessAndTitledByItsPrompt(t *testing.T) {
	path := agyPrintFixture(t, agyRunA, transcript.AgySummary{Title: "Flux Review"}) // titled: only the log says it's -p
	writeAgyLog(t, "cli-20261122_023900.log",
		`I1122 02:39:38.000000       1 printmode.go:209] Print mode: starting (promptLength=3336, model="", conversationID="")`,
		`I1122 02:39:40.000000       1 session.go:214] Print mode: conversation=`+agyRunA+`, sending message`)
	c := parseAgy(t, path)
	if !c.AgyPrint || !c.Spawned || !c.Headless() {
		t.Fatalf("agy -p run: AgyPrint %v Spawned %v Headless %v", c.AgyPrint, c.Spawned, c.Headless())
	}
	if got := c.Messages[0].Text; got != "/plan # Review brief: the flux site\n\nYou are reviewing the design" {
		t.Errorf("prompt before agy's cut: %q", got)
	}
	untitled := *c
	untitled.Title = ""
	if got := transcript.GetTopic(untitled); !strings.HasPrefix(got, "/plan # Review brief") {
		t.Errorf("topic is the prompt, not the id: %q", got)
	}

	// Resumed and talked to: no longer a one-shot run.
	appendTo(t, path, `{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-22T03:00:00Z","content":"<USER_REQUEST>\nand the fonts?\n</USER_REQUEST>"}`+"\n")
	if c := parseAgy(t, path); !c.AgyPrint || c.Headless() {
		t.Errorf("a second prompt makes it a conversation: AgyPrint %v Headless %v", c.AgyPrint, c.Headless())
	}
}

// agy keeps only its latest logs: a run whose log is gone is one agy never
// titled, whose preview is still its prompt and which no typed prompt
// reached (history.jsonl).
func TestAgyPrintRunWithoutItsLog(t *testing.T) {
	sum := transcript.AgySummary{Preview: "/plan # Review brief: the flux site"}
	if c := parseAgy(t, agyPrintFixture(t, agyRunA, sum)); !c.AgyPrint || !c.Headless() {
		t.Errorf("untitled, prompt as preview, never typed in: AgyPrint %v", c.AgyPrint)
	}

	path := agyPrintFixture(t, agyRunA, sum)
	hist, _ := json.Marshal(map[string]any{"display": "hello", "workspace": "/w/flux-site", "conversationId": agyRunA})
	os.WriteFile(filepath.Join(transcript.AgyHome(), "history.jsonl"), append(hist, '\n'), 0o600)
	if c := parseAgy(t, path); c.AgyPrint || c.Spawned || c.Headless() {
		t.Errorf("a prompt typed into it: interactive, AgyPrint %v", c.AgyPrint)
	}

	if c := parseAgy(t, agyPrintFixture(t, agyRunA, transcript.AgySummary{Title: "Flux Review", Preview: "Flux Review"})); c.AgyPrint || c.Headless() {
		t.Errorf("titled by agy: interactive, AgyPrint %v", c.AgyPrint)
	}
	if c := parseAgy(t, agyPrintFixture(t, agyRunA, transcript.AgySummary{Preview: "I will look at the CLAUDE.md file"})); c.AgyPrint {
		t.Error("a preview that isn't the prompt: not taken for a -p run")
	}
}

func TestStartsAgyPrint(t *testing.T) {
	for cmd, want := range map[string]bool{
		`cd /w/x && agy -p "$(cat brief.md)" --mode plan --output-format text`: true,
		`agy --mode plan -p "review this"`:                                     true,
		`/usr/local/bin/agy --print 'hi'`:                                      true,
		`agy --prompt="hi"`:                                                    true,
		`agy --prompt-interactive "hi"`:                                        false,
		`agy --help; agy models`:                                               false,
		`agy -i "hi"`:                                                          false,
		`legacy -p x`:                                                          false,
		`echo agy; claude -p hi`:                                               false,
	} {
		if got := transcript.StartsAgyPrint(cmd); got != want {
			t.Errorf("StartsAgyPrint(%q) = %v, want %v", cmd, got, want)
		}
	}
	if !transcript.IsSpawn(`agy -p "$(cat brief.md)"`) || transcript.IsSpawn(`agy --prompt-interactive "hi"`) {
		t.Error("IsSpawn counts agy -p and only that")
	}
}

// An agy -p run nests under the session whose Bash ran it: by its prompt
// when the command holds it (less the /plan --mode adds), else by time, its
// prompt being in a file, the session's own Bash or a subagent's.
func TestAgyPrintRunNestsUnderTheSessionThatRanIt(t *testing.T) {
	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339) }
	child := transcript.Conversation{SessionID: agyRunA, Kind: transcript.KindAgy, AgyPrint: true, Spawned: true, FirstTimestamp: at(0),
		Messages: []transcript.Message{{Role: "user", Text: "/plan Review the flux capacitor wiring diagram for faults"}}}

	inline := `cd /w/flux && agy -p "Review the flux capacitor wiring diagram for faults" --mode plan`
	dir := t.TempDir()
	conv := func(id, cmd string, spawnAt time.Duration) transcript.Conversation {
		return transcript.Conversation{SessionID: id, FilePath: filepath.Join(dir, id+".jsonl"), FirstTimestamp: at(-time.Hour), LastTimestamp: at(time.Minute),
			Spawns: []transcript.SpawnCmd{{Ts: at(spawnAt), Text: transcript.SpawnText(cmd)}}}
	}
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{conv("byprompt", inline, -90*time.Second), child})); p != "byprompt" {
		t.Errorf("matched by its prompt, /plan aside: %q", p)
	}

	file := `cd /w/flux && agy -p "$(cat /tmp/x/brief.md)" --mode plan --output-format text < /dev/null > answer.md`
	far, near := conv("far", file, -100*time.Second), conv("near", file, -17*time.Second)
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{far, near, child})); p != "near" {
		t.Errorf("the closest agy -p before it began: %q", p)
	}
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{conv("old", file, -5*time.Minute), child})); p != "" {
		t.Errorf("an agy -p long before isn't its parent: %q", p)
	}
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{conv("codexer", `codex exec -f x.md`, -5*time.Second), child})); p != "" {
		t.Errorf("a codex run doesn't start agy: %q", p)
	}

	quiet := transcript.Conversation{SessionID: "quiet", FilePath: filepath.Join(dir, "quiet.jsonl"), FirstTimestamp: at(-time.Hour), LastTimestamp: at(time.Minute)}
	sub := filepath.Join(dir, "quiet", "subagents")
	os.MkdirAll(sub, 0o755)
	line, _ := json.Marshal(map[string]any{"timestamp": at(-9 * time.Second), "message": map[string]any{"content": []map[string]any{{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": file}}}}})
	os.WriteFile(filepath.Join(sub, "agent-1.jsonl"), append(line, '\n'), 0o644)
	if p := findSpawnParent(child, buildItems([]transcript.Conversation{far, quiet, child})); p != "quiet" {
		t.Errorf("a subagent's agy -p counts for its session: %q", p)
	}

	typed := child
	typed.AgyPrint = false
	if p := findSpawnParent(typed, buildItems([]transcript.Conversation{near, typed})); p != "" {
		t.Errorf("only an agy -p run is matched by time: %q", p)
	}
}
