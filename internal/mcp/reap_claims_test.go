package mcp

import (
	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/state"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReapExplainsUnconfirmedMerge(t *testing.T) {
	for _, mode := range []string{"missing", "unknown", "closed", "open", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			stubReap(t)
			old := state.SettingsPath
			state.SettingsPath = t.TempDir() + "/settings.json"
			t.Cleanup(func() { state.SettingsPath = old })
			r := idleRow("sprout")
			r.Kind, r.Status, r.PID = "codex", "idle", 101
			lead := TriageRow{Kind: "claude", Name: r.Parent, Session: "lead-id", Status: "idle"}
			stubReapParents(t, lead, r)
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(github.ClaimsPath(), `{"claims":{"https://github.com/o/r/pull/7":[{"thread":"id-sprout"}]}}`)
			status := func(value string) {
				write(github.PRWatchStatePath(), `{"prs":{"https://github.com/o/r/pull/7":{"state":"`+value+`"}}}`)
			}
			switch mode {
			case "missing":
			case "unreadable":
				write(github.PRWatchStatePath(), "{")
			default:
				status(mode)
			}
			rows := []TriageRow{r, lead}
			markReapable(rows, DefaultReapAfter)
			if rows[0].Reapable == nil || *rows[0].Reapable || !strings.Contains(rows[0].ReapBlockedBy, "merge") || !strings.Contains(triageText(rows), "#7") {
				t.Errorf("missing hold: %s", triageText(rows))
			}
			if started := reapIdle(rows, DefaultReapAfter, time.Now()); len(started) != 0 {
				DrainReaps()
				t.Errorf("reserved before merge: %v", started)
			}
			status("merged")
			next := newReapContext(rows)
			next.now = next.now.Add(time.Minute)
			if why := reapStartBlock(r, next, DefaultReapAfter); why != "" {
				t.Error("merged but still held:", why)
			}
			status("closed")
			if err := codexClaims(r.Session); err == nil {
				t.Error("final check skipped")
			}
		})
	}
}

func TestReapRequiresAnIdentifiedClaim(t *testing.T) {
	v := codexClaimView{claims: github.ClaimsFile{Claims: map[string][]github.PRClaim{"": {{Thread: "worker"}}}}, watch: func() github.PRWatchState { return github.PRWatchState{} }}
	if why := v.block("worker"); why == "" {
		t.Fatal("ignored empty PR identity")
	}
	if why := v.block("someone else"); why != "" {
		t.Fatalf("blocked unrelated worker: %s", why)
	}
}
