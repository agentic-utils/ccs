package mcp

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// No ccs serve page or /api/ request asks GitHub: a phone reloading a page
// must never spend GitHub quota or wait on it. Each reads ccs watch's saved
// state only, even when that state is old enough that ccs prs would fetch,
// and even when it calls a claimed PR ready, which triage's recheck would
// ask GitHub about.
func TestServePagesNeverAskGitHub(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, what)
	}
	oldGH, oldEnded := github.RunGH, prEnded
	github.RunGH = func(args ...string) ([]byte, error) {
		note("gh " + strings.Join(args, " "))
		return nil, errors.New("no network in tests")
	}
	// TestMain's prEnded stub answers without gh; put back one that says
	// so, as the real one would reach GitHub.
	prEnded = func(pr string) (string, error) {
		note("recheck " + pr)
		return "", errors.New("no network in tests")
	}
	t.Cleanup(func() { github.RunGH, prEnded = oldGH, oldEnded })

	ready := "https://github.com/o/r/pull/7"
	t.Cleanup(func() { os.Remove(github.PRWatchStatePath()) })
	if err := github.SavePRWatchState(github.PRWatchState{Author: "me", Updated: time.Now().Add(-2 * time.Hour), PRs: map[string]*github.WatchedPR{
		ready: {Repo: "o/r", Number: 7, Title: "a ready one", State: "open", Checks: "success", Review: "approved"},
	}}); err != nil {
		t.Fatal(err)
	}
	defer stubOwned(map[string][]github.PRRow{ownerKey("claude", "s-1"): {{PR: ready, Repo: "o/r", Number: 7, Group: "ready", Status: "ready to merge"}}})()

	conv := chatConv()
	conv.PRs = []string{ready}
	for _, write := range []bool{false, true} {
		s, _ := testServer(t, write, []transcript.Conversation{conv})
		stubSend(t, "idle")
		tok := signJWT(t, testKey, "RS256", goodClaims())
		for _, path := range []string{"/", "/session?id=s-1", "/prs", "/launch", "/api/triage", "/api/session?id=s-1", "/api/prs", "/manifest.webmanifest", "/icon.svg", "/icon/192"} {
			if w := request(s, "GET", path, tok, nil, nil); w.Code >= 500 {
				t.Errorf("%s (write %v): %d %s", path, write, w.Code, w.Body)
			}
		}
		if write {
			// An unconfirmed action draws its confirm page, which carries the
			// waiting badge, and sends nothing.
			if w := postAct(t, s, url.Values{"action": {"send"}, "id": {"s-1"}, "name": {"worker"}, "text": {"hello"}}); w.Code != http.StatusOK {
				t.Errorf("confirm page: %d %s", w.Code, w.Body)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) > 0 {
		t.Errorf("a page request asked GitHub:\n%s", strings.Join(asked, "\n"))
	}
}
