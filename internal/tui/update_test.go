package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/selfupdate"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

func TestUpdatePopupFlow(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	upgraded := false
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 100, 30
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(_ string, step func(string), _ func() bool) (string, error) {
		step("brew upgrade")
		upgraded = true
		return "/bin/ccs", nil
	}}

	res, cmd := m.Update(latestMsg{tag: "v0.25.0"})
	m = res.(model)
	if !m.updateOpen || cmd == nil {
		t.Fatal("newer release should open the popup and schedule the next check")
	}
	if !strings.Contains(m.View(), "v0.25.0 is available") {
		t.Error("popup should render in the view")
	}

	// Keys straight after it opens are swallowed, so typing can't answer it.
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m = res.(model); !m.updateOpen || m.updating {
		t.Fatal("enter inside the grace period must be ignored")
	}

	m.updateShownAt = time.Now().Add(-2 * updateKeyGrace)
	res, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m = res.(model); !m.updating || cmd == nil {
		t.Fatal("enter should start the upgrade")
	}
	res, _ = m.Update(firstOfBatch(cmd))
	if m = res.(model); !upgraded || m.restart != "/bin/ccs" || !m.quitting {
		t.Error("a successful upgrade should quit for restart")
	}
}

func TestUpdatePopupLaterAndFailure(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	m := initialModel(nil, "", nil)
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { return "", fmt.Errorf("network down") }}

	res, _ := m.Update(latestMsg{tag: "v0.25.0"})
	m = res.(model)
	m.updateShownAt = time.Now().Add(-2 * updateKeyGrace)
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m = res.(model); m.updateOpen || m.quitting {
		t.Fatal("esc should dismiss the popup, not quit ccs")
	}
	res, _ = m.Update(latestMsg{tag: "v0.25.0"})
	if m = res.(model); m.updateOpen {
		t.Error("a dismissed version should not pop up again this session")
	}
	res, _ = m.Update(latestMsg{tag: "v0.26.0"})
	if m = res.(model); !m.updateOpen {
		t.Error("an even newer version should pop up again")
	}

	m.updateShownAt = time.Now().Add(-2 * updateKeyGrace)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	res, _ = m.Update(firstOfBatch(cmd))
	if m = res.(model); m.restart != "" || !m.updateOpen || !strings.Contains(m.updateErr, "network down") {
		t.Errorf("failed upgrade should reopen the popup with the error, got open=%v err=%q", m.updateOpen, m.updateErr)
	}
	m.width, m.height = 100, 30
	if v := m.View(); !strings.Contains(v, "network down") || !strings.Contains(v, "retry") {
		t.Error("popup should show the failure and offer a retry")
	}
}

func TestUpdatePopupWithoutBrew(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	m := initialModel(nil, "", nil)
	m.width, m.height = 100, 30
	res, _ := m.Update(latestMsg{tag: "v0.25.0"})
	m = res.(model)
	if !strings.Contains(m.View(), "package manager") {
		t.Error("non-Homebrew installs should be told to update themselves")
	}
}

func TestUpdatingHeaderShowsStep(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 140, 30
	m.updating, m.updateTo = true, "v0.27.0"
	m.progress = &updateProgress{step: "brew upgrade", started: time.Now().Add(-5 * time.Second)}
	if v := m.View(); !strings.Contains(v, "updating to v0.27.0: brew upgrade (5s)") {
		t.Errorf("header should show step and elapsed time")
	}
}

func TestUpdatePopupWaitsBehindPrompts(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.27.1"
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s", Title: "old"}}}, "", nil)
	m.width, m.height = 100, 30
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { return "", nil }}
	m.renaming = true
	m.renameInput = textinput.New()
	m.renameInput.Focus()

	res, _ := m.Update(latestMsg{tag: "v0.27.2"})
	m = res.(model)
	m.updateShownAt = time.Now().Add(-time.Hour) // grace long gone
	if strings.Contains(m.View(), "is available") {
		t.Error("popup must not show over the rename prompt")
	}
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m = res.(model); !strings.HasSuffix(m.renameInput.Value(), "x") {
		t.Error("typing should reach the rename input, not the popup")
	}
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m = res.(model); m.renaming || !m.updateOpen {
		t.Fatal("esc should cancel the rename and leave the update pending")
	}
	if !strings.Contains(m.View(), "is available") {
		t.Error("popup should show once the prompt closes")
	}
	// First key after it appears is swallowed by a fresh grace period.
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m = res.(model); m.updating {
		t.Error("enter straight after the prompt closed must not start the update")
	}
}

func TestUpdateCheckFailureShowsInHeader(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 160, 30
	res, _ := m.Update(latestMsg{err: fmt.Errorf("dns")})
	if m = res.(model); !strings.Contains(m.View(), "update check failed") {
		t.Error("a failed update check should be visible")
	}
	res, _ = m.Update(latestMsg{tag: "v0.0.1"})
	if m = res.(model); strings.Contains(m.View(), "update check failed") {
		t.Error("a later successful check clears it")
	}
}

// Why a check failed goes to the update log once, not at every retry.
func TestUpdateCheckErrorLoggedOncePerChange(t *testing.T) {
	defer func(p string) { state.UpdateLogPath = p }(state.UpdateLogPath)
	state.UpdateLogPath = t.TempDir() + "/update.log"
	m := initialModel(nil, "", nil)
	for _, err := range []error{
		nil, // a check that works says nothing
		errors.New("read tcp 10.0.0.2:50001->192.0.2.1:443: reset"),
		errors.New("read tcp 10.0.0.2:50002->192.0.2.1:443: reset"), // the same, from another port
		errors.New("no such host"),
		errors.New("no such host"),
		nil,
		nil,
		errors.New("no such host"),
	} {
		res, _ := m.Update(latestMsg{tag: "v0.0.1", err: err})
		m = res.(model)
	}
	b, _ := os.ReadFile(state.UpdateLogPath)
	var got []string
	for _, l := range strings.Split(string(b), "\n") {
		if i := strings.Index(l, "update check "); i >= 0 {
			got = append(got, l[i:])
		}
	}
	want := []string{
		"update check failed: read tcp 10.0.0.2:50001->192.0.2.1:443: reset",
		"update check failed: no such host",
		"update check works again",
		"update check failed: no such host",
	}
	if !slices.Equal(got, want) {
		t.Errorf("logged:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestQuitBlockedDuringUpdate(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.updating = true
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if m = res.(model); m.quitting || cmd != nil || m.errorMsg == "" {
		t.Error("ctrl+c during an update must not quit")
	}
}

func TestFailedUpdatePopupPointsAtLog(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 120, 30
	m.updateTo, m.updateErr, m.updateOpen = "v9.9.9", "brew upgrade: curl: (35) Recv failure", true
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { return "", nil }}
	if !strings.Contains(m.View(), state.UpdateLogPath) {
		t.Error("a failed update should point at the update log")
	}
}

func TestUpdatePopupOverlaysEveryScreen(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.36.0"
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Title: "Some session", Messages: []transcript.Message{{Role: "user", Text: "x"}}}}), "", nil)
	m.width, m.height = 140, 40
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { return "", nil }}
	res, _ := m.Update(latestMsg{tag: "v0.37.0"})
	m = res.(model)
	strip := regexp.MustCompile("\033\\[[0-9;]*m")
	v := strip.ReplaceAllString(m.View(), "")
	if !strings.Contains(v, "v0.37.0 is available") {
		t.Error("popup not shown")
	}
	if !strings.Contains(v, "sessions ") {
		t.Error("the screen behind the popup should stay visible")
	}
	for i, line := range strings.Split(v, "\n") {
		if !strings.ContainsAny(line, "│╭╰") { // only the rows the popup covers
			continue
		}
		if w := utf8.RuneCountInString(line); w > m.width {
			t.Errorf("line %d is %d wide, over the %d-column screen", i, w, m.width)
		}
	}
}

func TestUIStateSurvivesRestart(t *testing.T) {
	mk := func(id, text string) transcript.Conversation {
		c := transcript.Conversation{SessionID: id, LastTimestamp: "2026-09-29T10:00:00Z"}
		for i := 0; i < 50; i++ {
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: text + fmt.Sprint(i)})
		}
		return c
	}
	before := initialModel(buildItems([]transcript.Conversation{mk("a", "apple"), mk("b", "banana"), mk("c", "bandana")}), "", nil)
	before.width, before.height = 120, 40
	before.textInput.SetValue("band")
	before.textInput.SetCursor(2)
	before.updateFilter()
	before.cursor = 0 // "band" matches only "c" (bandana)
	before.previewScroll = 7
	saved, err := json.Marshal(before.uiState())
	if err != nil {
		t.Fatal(err)
	}

	// The new version's list comes back in a different order.
	after := initialModel(buildItems([]transcript.Conversation{mk("c", "bandana"), mk("b", "banana"), mk("a", "apple")}), "", nil)
	var state uiState
	if err := json.Unmarshal(saved, &state); err != nil {
		t.Fatal(err)
	}
	after.restore(state)
	if after.textInput.Value() != "band" || after.textInput.Position() != 2 {
		t.Errorf("query/cursor = %q/%d", after.textInput.Value(), after.textInput.Position())
	}
	if len(after.filtered) != 1 || after.filtered[after.cursor].conv.SessionID != "c" {
		t.Errorf("selection not restored: %+v", after.filtered)
	}
	if after.previewScroll != 7 || after.screenName() != "list" {
		t.Errorf("scroll=%d screen=%s", after.previewScroll, after.screenName())
	}

	// A state saved by a ccs that had the usage screen restores onto the list.
	old := initialModel(buildItems([]transcript.Conversation{mk("z", "zebra")}), "", nil)
	old.width, old.height = 120, 40
	old.restore(uiState{Screen: "usage", Selected: "z"})
	if old.screenName() != "list" || old.filtered[old.cursor].conv.SessionID != "z" || !strings.Contains(strip2(old.View()), "sessions ") {
		t.Errorf("an old usage state lands on the list: screen %s", old.screenName())
	}

	// A conversation that no longer exists is skipped, not an error.
	gone := initialModel(buildItems([]transcript.Conversation{mk("z", "zebra")}), "", nil)
	gone.restore(uiState{Screen: "list", Selected: "missing"})
	if gone.cursor != 0 {
		t.Error("restoring a missing selection should leave a sane default")
	}
}

func TestUpdatePopupShowsChangelog(t *testing.T) {
	old := state.Version
	state.Version = "0.24.1"
	defer func() { state.Version = old }()
	m := model{width: 100, fetchChangelog: func(tag string) ([]string, error) {
		lines := []string{tag}
		for i := range 20 {
			lines = append(lines, fmt.Sprintf("  fix: change %d", i))
		}
		return lines, nil
	}}
	nm, cmd := m.Update(latestMsg{tag: "v9.0.0"})
	m = nm.(model)
	if cmd == nil {
		t.Fatal("expected a changelog fetch")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("expected the changelog fetch alongside the next check")
	}
	nm, _ = m.Update(batch[0]()) // the fetch; batch[1] is the 2-minute tick
	m = nm.(model)
	v := strip2(m.updatePopup())
	if !strings.Contains(v, "fix: change 0") || !strings.Contains(v, "… and 10 more") || strings.Contains(v, "change 19") {
		t.Errorf("popup should list the changes, capped:\n%s", v)
	}
}

func TestChangelogPopup(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.2.0"
	var lines []string
	for v := 30; v > 0; v-- {
		lines = append(lines, fmt.Sprintf("v0.%d.0", v), fmt.Sprintf("  feat: thing %d", v))
	}
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 100, 30
	m.fetchNotes = func() ([]string, error) { return lines, nil }
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlL})
	if !m.notesOpen || cmd == nil {
		t.Fatal("Ctrl+L should open the changelog and fetch it")
	}
	if v := strip2(m.View()); !strings.Contains(v, "fetching…") {
		t.Errorf("should say it's fetching:\n%s", v)
	}
	nm, _ := m.Update(cmd())
	m = nm.(model)
	v := strip2(m.View())
	if !strings.Contains(v, "v0.30.0 (new)") || !strings.Contains(v, "feat: thing 30") || strings.Contains(v, "thing 1\n") {
		t.Errorf("should show the newest releases first, marked:\n%s", v)
	}
	for range 100 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if want := len(lines) - m.notesRows(); m.notesScroll != want {
		t.Errorf("scroll should stop at the end: %d, want %d", m.notesScroll, want)
	}
	if v := strip2(m.View()); !strings.Contains(v, "v0.2.0 (installed)") || !strings.Contains(v, "feat: thing 1") {
		t.Errorf("scrolled to the end should show the oldest, installed marked:\n%s", v)
	}
	nm, _ = m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if nm.(model).notesScroll != m.notesScroll-3 {
		t.Error("the wheel should scroll the changelog")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.notesOpen {
		t.Error("esc should close it")
	}
	if m, cmd = key(m, tea.KeyMsg{Type: tea.KeyCtrlL}); cmd != nil || !m.notesOpen || m.notesScroll != 0 {
		t.Error("reopening should reuse the fetched changelog, from the top")
	}
}

func TestChangelogRetry(t *testing.T) {
	calls := 0
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 100, 30
	m.fetchNotes = func() ([]string, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("timed out")
		}
		return []string{"v1.0.0", "  • fix: x"}, nil
	}
	m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlL})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlL}) // close
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlL}) // reopen while the fetch is in flight
	nm, _ := m.Update(cmd())
	m = nm.(model)
	if calls != 1 {
		t.Errorf("reopening while a fetch is in flight shouldn't start another: %d fetches", calls)
	}
	if v := strip2(m.View()); !strings.Contains(v, "couldn't fetch the changelog: timed out") || !strings.Contains(v, "enter retry") {
		t.Errorf("should say it failed and offer a retry:\n%s", v)
	}
	m, cmd = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter should retry")
	}
	nm, _ = m.Update(cmd())
	if v := strip2(nm.(model).View()); !strings.Contains(v, "fix: x") {
		t.Errorf("retry should show the changelog:\n%s", v)
	}
}

func TestChangelogScrollHintOnlyWhenScrollable(t *testing.T) {
	m := model{width: 100, height: 30, notesOpen: true, notes: []string{"v1.0.0", "  • fix: x"}}
	if v := strip2(m.notesPopup()); strings.Contains(v, "scroll") {
		t.Errorf("a changelog that fits shouldn't offer scrolling:\n%s", v)
	}
	for range 40 {
		m.notes = append(m.notes, "  • more")
	}
	if v := strip2(m.notesPopup()); !strings.Contains(v, "↑↓ scroll") {
		t.Errorf("a long changelog should offer scrolling:\n%s", v)
	}
}

func TestChangelogWidthSteady(t *testing.T) {
	m := model{width: 120, height: 20, notesOpen: true}
	for i := range 30 {
		m.notes = append(m.notes, fmt.Sprintf("v0.%d.0", i), "  • "+strings.Repeat("x", i*3))
	}
	width := func() int { return ansi.StringWidth(strings.Split(m.notesPopup(), "\n")[0]) }
	w := width()
	for range 40 {
		m.scrollNotes(1)
		if got := width(); got != w {
			t.Fatalf("popup width changed while scrolling: %d then %d", w, got)
		}
	}
}

func TestAutoUpdateInstallsWhileAway(t *testing.T) {
	savedAutomaticUpdates(t, true)
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	installs := 0
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 100, 30
	m.autoUpdate = true
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { installs++; return "/bin/ccs", nil }}

	res, cmd := m.Update(latestMsg{tag: "v0.25.0"})
	m = res.(model)
	if m.updateOpen || cmd == nil || m.updateTo != "v0.25.0" {
		t.Fatal("with auto-update on, a new version is prepared without an offer")
	}

	m.lastKeyAt = time.Now() // typing just now
	res, cmd = m.Update(autoUpdateTickMsg{})
	if m = res.(model); m.updating || cmd == nil {
		t.Fatal("not while you're at it: check again later")
	}

	m.blurred = true
	m.chatDrafts = map[string]string{"s": strings.Repeat("x", draftCarryMax+1)}
	res, _ = m.Update(autoUpdateTickMsg{})
	if m = res.(model); m.updating {
		t.Fatal("never while a message box holds more unsent text than the restart carries")
	}
	m.chatDrafts = map[string]string{"s": "half a thought"} // carried across, so it waits for nothing

	res, cmd = m.Update(autoUpdateTickMsg{})
	if m = res.(model); !m.updating || !m.autoInstalling {
		t.Fatal("away and nothing to lose: install")
	}
	res, _ = m.Update(firstOfBatch(cmd))
	if m = res.(model); installs != 1 || m.restart != "/bin/ccs" {
		t.Error("installed and restarting")
	}
}

// A failed automatic install opens no popup (which would stop every later
// update while you're away): the header says so and when it tries again,
// it retries after autoRetryDelay, and a newer release goes at once.
func TestAutoUpdateFailureRetries(t *testing.T) {
	savedAutomaticUpdates(t, true)
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	fail := true
	tried := []string{}
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 160, 30
	m.autoUpdate, m.blurred = true, true
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(tag string, _ func(string), _ func() bool) (string, error) {
		tried = append(tried, tag)
		if fail {
			return "", fmt.Errorf("network down")
		}
		return "/bin/ccs", nil
	}}
	install := func() {
		t.Helper()
		res, cmd := m.Update(autoUpdateTickMsg{})
		if m = res.(model); !m.updating {
			t.Fatal("away: installing")
		}
		res, _ = m.Update(firstOfBatch(cmd))
		m = res.(model)
	}
	res, _ := m.Update(latestMsg{tag: "v0.25.0"})
	m = res.(model)
	install()
	if m.updateOpen || m.autoFailTag != "v0.25.0" || m.autoFails != 1 {
		t.Fatalf("no popup, the failure noted (open %v, tag %q, fails %d)", m.updateOpen, m.autoFailTag, m.autoFails)
	}
	if h := strip2(m.View()); !strings.Contains(h, "update to v0.25.0 failed, trying again in 10m") {
		t.Errorf("the header says it failed and when it tries again:\n%s", h)
	}
	if !m.autoTickArmed {
		t.Error("the retry keeps its tick going")
	}
	m.autoTickArmed = false
	res, _ = m.Update(autoUpdateTickMsg{})
	if m = res.(model); m.updating {
		t.Fatal("not again before its retry time")
	}

	m.autoRetryAt = time.Now().Add(-time.Second) // its time comes: tried again, failing again
	install()
	if m.autoFails != 2 || time.Until(m.autoRetryAt) < 29*time.Minute {
		t.Errorf("second failure waits 30m, got fails %d, retry in %s", m.autoFails, time.Until(m.autoRetryAt))
	}

	res, _ = m.Update(latestMsg{tag: "v0.26.0"}) // a newer release goes at once
	m = res.(model)
	fail = false
	install()
	if !m.quitting || m.restart != "/bin/ccs" || tried[len(tried)-1] != "v0.26.0" {
		t.Errorf("the newer release installed and restarts (tried %v)", tried)
	}
}

// Neither the offer nor "ccs updated itself" stops the next automatic
// update: the note waited for a key after every update, so a release that
// came out while you were away never installed.
func TestUpdatedNoteDoesntHoldTheNextUpdate(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.25.0"
	installs := 0
	m := autoModel(t, &installs)
	m.updatedFrom, m.updatedOpen = "0.24.1", true
	res, _ := m.Update(latestMsg{tag: "v0.26.0"})
	m = res.(model)
	if why := m.waitReason(); why != "" {
		t.Fatalf("the updated note holds nothing, got %q", why)
	}
	m.helpOpen = true
	if why := m.waitReason(); why != "a popup open" {
		t.Errorf("another popup still does, got %q", why)
	}
}

// Every reason an update waits goes to the activity log once, when it
// changes, so a lag can be explained afterwards.
func TestUpdateWaitReasonsLogged(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	os.Remove(state.ActivityLogPath)
	installs := 0
	m := autoModel(t, &installs)
	m.helpOpen = true
	for range 3 {
		res, _ := m.Update(autoUpdateTickMsg{})
		m = res.(model)
	}
	m.helpOpen, m.blurred, m.lastKeyAt = false, false, time.Now()
	res, _ := m.Update(autoUpdateTickMsg{})
	m = res.(model)
	log, _ := os.ReadFile(state.ActivityLogPath)
	if strings.Count(string(log), "update waits: a popup open") != 1 || strings.Count(string(log), "update waits: "+reasonActive) != 1 {
		t.Errorf("each reason once:\n%s", log)
	}
	if h := strip2(m.View()); strings.Contains(h, "update waiting") {
		t.Errorf("using ccs isn't worth a header note:\n%s", h)
	}
	if installs != 0 {
		t.Error("nothing installed")
	}
}

// Brew upgraded ccs already (by hand, or from another ccs) while this one
// runs on: it restarts into that once you're away, installing nothing.
func TestRestartsIntoInstalledVersion(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	installs := 0
	m := autoModel(t, &installs)
	res, _ := m.Update(latestMsg{tag: "v0.25.0", installed: "0.25.0", path: "/brew/bin/ccs"})
	m = res.(model)
	if m.restartReady != "/brew/bin/ccs" || m.readyTag != "v0.25.0" {
		t.Fatalf("noticed it: ready %q %q", m.restartReady, m.readyTag)
	}
	m.lastKeyAt, m.blurred = time.Now(), false
	res, _ = m.Update(autoUpdateTickMsg{})
	if m = res.(model); m.quitting {
		t.Fatal("not while you're using ccs")
	}
	m.blurred = true
	res, _ = m.Update(autoUpdateTickMsg{})
	if m = res.(model); !m.quitting || m.restart != "/brew/bin/ccs" || installs != 0 || !m.autoInstalling {
		t.Errorf("restarts into it, saying it updated (quitting %v, restart %q, installs %d)", m.quitting, m.restart, installs)
	}
}

// Even when the release check fails (offline, rate limited), an installed
// newer ccs is noticed; and a release newer than it is installed instead.
func TestInstalledVersionOfflineAndNewerRelease(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	installs := 0
	m := autoModel(t, &installs)
	res, _ := m.Update(latestMsg{err: fmt.Errorf("offline"), installed: "0.25.0", path: "/brew/bin/ccs"})
	if m = res.(model); !m.readyNow() {
		t.Fatal("offline: still restarts into what's installed")
	}
	res, _ = m.Update(latestMsg{tag: "v0.26.0", installed: "0.25.0", path: "/brew/bin/ccs"})
	m = res.(model)
	if m.readyNow() || m.updateTo != "v0.26.0" {
		t.Fatalf("a newer release replaces it: updateTo %q", m.updateTo)
	}
	res, _ = m.Update(autoUpdateTickMsg{})
	if m = res.(model); !m.updating {
		t.Error("installs v0.26.0 rather than restarting into v0.25.0")
	}
}

// With automatic updates off, an installed newer ccs is offered: Enter
// restarts into it.
func TestInstalledVersionOffered(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 120, 30
	installs := 0
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { installs++; return "/bin/ccs", nil }}
	res, _ := m.Update(latestMsg{tag: "v0.25.0", installed: "0.25.0", path: "/brew/bin/ccs"})
	m = res.(model)
	if v := strip2(m.View()); !m.updateOpen || !strings.Contains(v, "ccs v0.25.0 is installed (this one is v0.24.1)") {
		t.Fatalf("offered:\n%s", v)
	}
	m.updateShownAt = time.Now().Add(-2 * updateKeyGrace)
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m = res.(model); !m.quitting || m.restart != "/brew/bin/ccs" || installs != 0 {
		t.Errorf("Enter restarts into it without installing (restart %q, installs %d)", m.restart, installs)
	}
}

// ^T N looks now and installs at once, away or not, with auto-update off.
func TestUpdateNowKey(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 120, 30
	m.lastKeyAt = time.Now()
	installs := 0
	m.upgrade = &selfupdate.Upgrader{InstallFunc: func(string, func(string), func() bool) (string, error) { installs++; return "/bin/ccs", nil }}
	m.checkLatest = func() (string, error) { return "v0.24.1", nil }
	m, cmd := chordT(m, "n")
	if cmd == nil {
		t.Fatal("^T N looks for a release")
	}
	msg := cmd().(latestMsg)
	if msg.kind != checkNow {
		t.Fatalf("a look of its own, got %v", msg.kind)
	}
	res, next := m.Update(msg)
	if m = res.(model); m.updating || !strings.Contains(m.errorMsg, "ccs v0.24.1 is the newest") || next != nil {
		t.Fatalf("nothing newer: says so, and starts no second check chain (%q)", m.errorMsg)
	}
	res, cmd = m.Update(latestMsg{tag: "v0.25.0", kind: checkNow})
	if m = res.(model); !m.updating || m.autoInstalling {
		t.Fatal("newer: installs now")
	}
	res, _ = m.Update(firstOfBatch(cmd))
	if m = res.(model); !m.quitting || installs != 1 {
		t.Error("and restarts")
	}
}

// Only the chained check schedules the next one: ^R's look adds no chain.
func TestRefreshCheckStartsNoChain(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.24.1"
	m := initialModel(nil, "", nil)
	if _, cmd := m.Update(latestMsg{tag: "v0.24.1", kind: checkOnce}); cmd != nil {
		t.Error("^R's check schedules nothing")
	}
	if _, cmd := m.Update(latestMsg{tag: "v0.24.1"}); cmd == nil {
		t.Error("the chain schedules its next check")
	}
}

// Unsent drafts, the open box's too, go across the restart.
func TestDraftsCarriedAcrossRestart(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}, {conv: transcript.Conversation{SessionID: "t"}}}, "", nil)
	m.chatDrafts = map[string]string{"t": "for t", "u": "  "}
	m.chatFor = "s"
	m.chatInput.SetValue("for s")
	saved := m.uiState()
	if len(saved.Drafts) != 2 || saved.Drafts["s"] != "for s" || saved.Drafts["t"] != "for t" {
		t.Fatalf("drafts saved: %v", saved.Drafts)
	}
	n := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}, {conv: transcript.Conversation{SessionID: "t"}}}, "", nil)
	n.restore(saved)
	if n.chatDrafts["s"] != "for s" || n.chatDrafts["t"] != "for t" {
		t.Errorf("drafts restored: %v", n.chatDrafts)
	}
}

func TestUpdatedPopupAfterRestart(t *testing.T) {
	defer func(v string) { state.Version = v }(state.Version)
	state.Version = "0.25.0"
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 100, 30
	m.updatedFrom, m.updatedOpen = "0.24.1", true
	res, _ := m.Update(updatedChangelogMsg{[]string{"v0.25.0", "  feat: something new"}})
	m = res.(model)
	if v := strip2(m.View()); !strings.Contains(v, "ccs updated itself from v0.24.1 to v0.25.0") || !strings.Contains(v, "something new") {
		t.Errorf("says it updated, with what changed:\n%s", v)
	}
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m = res.(model); m.updatedOpen {
		t.Error("esc closes it")
	}
}

func TestAutoUpdateToggle(t *testing.T) {
	savedAutomaticUpdates(t, true)
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.autoUpdate = true
	m, _ = chordT(m, "i")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.autoUpdate || loadSettings().autoUpdateOn() {
		t.Error("^T I turns it off, and that's saved")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRight})
	if !m.autoUpdate || !loadSettings().autoUpdateOn() {
		t.Error("again turns it back on")
	}
}

func TestRemoteControlToggle(t *testing.T) {
	t.Cleanup(func() { os.Remove(state.SettingsPath) })
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 200, 30
	m, _ = useSetting(m, "v")
	if !m.rcOpen || m.remoteControl {
		t.Fatal("^T V opens its popup and changes nothing yet")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("v")})
	if m.rcOpen || !m.remoteControl || !state.RemoteControl() {
		t.Error("v in it turns the setting on, and that's saved")
	}
	if v := strip2(m.View()); strings.Contains(v, "^T V remote control on") {
		t.Errorf("the header should omit Remote Control:\n%s", v)
	}
	saveSettings(m.settings()) // another toggle's save keeps it
	if !state.RemoteControl() {
		t.Error("a save of the list's own settings keeps remote_control")
	}
	m, _ = useSetting(m, "v")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("v")})
	if m.remoteControl || state.RemoteControl() {
		t.Error("again turns it off")
	}
}

func TestHeaderShowsAutoUpdate(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 200, 30
	m.checkLatest = func() (string, error) { return "", nil }
	m.autoUpdate = true
	if v := strip2(m.View()); strings.Contains(v, "^T I auto-update on") {
		t.Errorf("the header says auto-update is on:\n%s", v)
	}
	m.autoUpdate = false
	if v := strip2(m.View()); strings.Contains(v, "auto-update") {
		t.Errorf("and nothing while it's off:\n%s", v)
	}
}

func TestAutoUpdateOptIn(t *testing.T) {
	defer func(p string) { state.SettingsPath = p }(state.SettingsPath)
	state.SettingsPath = t.TempDir() + "/settings.json"
	for _, c := range []struct {
		name, file string
		missing    bool
		want       bool
	}{
		{"new install, no file", "", true, false},
		{"empty legacy object", `{}`, false, true},
		{"legacy manual mode disabled", `{"manual_update":false}`, false, true},
		{"explicit choice wins", `{"auto_update":true,"manual_update":true}`, false, true},
		{"older install, never turned off", `{"auto_focus":true}`, false, true},
		{"older install, turned off", `{"manual_update":true}`, false, false},
		{"chose on", `{"auto_update":true}`, false, true},
		{"chose off", `{"auto_update":false}`, false, false},
	} {
		os.Remove(state.SettingsPath)
		if !c.missing {
			os.WriteFile(state.SettingsPath, []byte(c.file), 0o600)
		}
		if got := loadSettings().autoUpdateOn(); got != c.want {
			t.Errorf("%s: auto-update %v, want %v", c.name, got, c.want)
		}
	}
	if err := state.SetPreference("auto_update", true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(state.SettingsPath); !strings.Contains(string(b), `"auto_update":true`) {
		t.Errorf("the choice is saved explicitly: %s", b)
	}
	if err := state.SetPreference("auto_update", false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(state.SettingsPath); !strings.Contains(string(b), `"auto_update":false`) {
		t.Errorf("off is saved too, so it isn't read as an older install: %s", b)
	}
}

func TestLossManualRestart(t *testing.T) {
	m := boxModel(t, "waiting", t.TempDir())
	m.sessionJobs = 1
	m.restartReady = "/new"
	if got, _ := m.restartIntoReady(); got.quitting {
		t.Error("ready restart during job")
	}
	res, _ := m.Update(upgradeDoneMsg{path: "/new"})
	if res.(model).quitting {
		t.Error("install restart during job")
	}
}
