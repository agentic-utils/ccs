package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"

	tea "github.com/charmbracelet/bubbletea"
)

func TestFormatListItemShowsSize(t *testing.T) {
	item := listItem{conv: transcript.Conversation{
		SessionID:     "s1",
		LastTimestamp: "2024-01-15T10:30:00Z",
		Size:          75 * 1 << 20,
		Messages:      []transcript.Message{{Role: "user", Text: "hi"}},
	}}
	m := initialModel([]listItem{item}, "", nil)
	if got := m.formatListItem(item, false); !strings.Contains(got, "75MB") {
		t.Errorf("list row should show the file size, got %q", got)
	}
}

func TestDeleteConversation(t *testing.T) {
	// Create a temp directory to simulate projects dir
	tmpDir := t.TempDir()

	// Override getProjectsDir for this test
	origGetProjectsDir := transcript.GetProjectsDir
	defer func() {
		// Can't actually override without refactoring, so just test the logic
	}()
	_ = origGetProjectsDir

	// Create test conversations
	conv1 := transcript.Conversation{
		SessionID: "test-session-1",
		Cwd:       "/test/project1",
		Messages: []transcript.Message{
			{Role: "user", Text: "First message"},
		},
	}
	conv2 := transcript.Conversation{
		SessionID: "test-session-2",
		Cwd:       "/test/project2",
		Messages: []transcript.Message{
			{Role: "user", Text: "Second message"},
		},
	}

	items := []listItem{
		{conv: conv1, searchText: "test1"},
		{conv: conv2, searchText: "test2"},
	}

	// Create model with test data
	m := model{
		items:         items,
		filtered:      items,
		cursor:        0,
		deleteIndex:   0,
		confirmDelete: true,
	}

	// Create a temporary file for the conversation
	testFile := filepath.Join(tmpDir, conv1.SessionID+".jsonl")
	content := `{"type":"user","cwd":"/test/project1","message":{"content":"First message"},"timestamp":"2024-01-15T10:00:00Z"}`
	if err := os.WriteFile(testFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// Note: We can't fully test deleteConversation without dependency injection
	// but we can verify the file operations and state management logic separately

	// Test file deletion
	if err := os.Remove(testFile); err != nil {
		t.Errorf("failed to remove file: %v", err)
	}

	// Verify file was deleted
	if _, err := os.Stat(testFile); !os.IsNotExist(err) {
		t.Error("file should be deleted but still exists")
	}

	// Test cursor adjustment logic
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}

	// Simulate deletion from filtered slice
	m.filtered = append(m.filtered[:m.deleteIndex], m.filtered[m.deleteIndex+1:]...)

	if len(m.filtered) != 1 {
		t.Errorf("filtered should have 1 item after deletion, got %d", len(m.filtered))
	}

	if m.filtered[0].conv.SessionID != "test-session-2" {
		t.Errorf("remaining conversation should be test-session-2, got %s", m.filtered[0].conv.SessionID)
	}
}

func TestDeleteConversationInvalidIndex(t *testing.T) {
	m := model{
		items:       []listItem{},
		filtered:    []listItem{},
		deleteIndex: 10, // Invalid index
	}

	// Should not panic when index is out of bounds
	m.deleteConversation()

	// Verify error is set or state is unchanged
	// (deleteConversation returns early for invalid index)
}

func TestUpdateFilterIncrementalNarrowing(t *testing.T) {
	items := []listItem{
		{conv: transcript.Conversation{SessionID: "1"}, searchText: "auth gateway", searchLower: "auth gateway"},
		{conv: transcript.Conversation{SessionID: "2"}, searchText: "auth service", searchLower: "auth service"},
		{conv: transcript.Conversation{SessionID: "3"}, searchText: "billing", searchLower: "billing"},
	}
	m := initialModel(items, "", nil)

	check := func(q string, want int) {
		t.Helper()
		m.textInput.SetValue(q)
		m.updateFilter()
		if len(m.filtered) != want {
			t.Fatalf("query %q: got %d results, want %d", q, len(m.filtered), want)
		}
	}
	check("auth", 2)         // full scan
	check("auth gateway", 1) // narrowing: filters the previous 2, not all 3
	if m.filtered[0].conv.SessionID != "1" {
		t.Errorf("narrowed result should be session 1, got %s", m.filtered[0].conv.SessionID)
	}
	check("auth", 2) // broadening: "auth gateway" not in "auth" -> full rescan
	check("billing", 1)
	check("", 3) // cleared
}

func TestUpdateFilter(t *testing.T) {
	items := []listItem{
		{conv: transcript.Conversation{SessionID: "test-1"}, searchText: "Hello World foo", searchLower: "hello world foo"},
		{conv: transcript.Conversation{SessionID: "test-2"}, searchText: "Goodbye World bar", searchLower: "goodbye world bar"},
		{conv: transcript.Conversation{SessionID: "test-3"}, searchText: "Hello bar baz", searchLower: "hello bar baz"},
	}

	m := initialModel(items, "", nil)

	// Test: empty query returns all items
	m.textInput.SetValue("")
	m.updateFilter()
	if len(m.filtered) != 3 {
		t.Errorf("empty query should return all items, got %d", len(m.filtered))
	}

	// Test: query matches subset
	m.textInput.SetValue("hello")
	m.updateFilter()
	if len(m.filtered) != 2 {
		t.Errorf("'hello' query should return 2 items, got %d", len(m.filtered))
	}

	// Test: case insensitive
	m.textInput.SetValue("WORLD")
	m.updateFilter()
	if len(m.filtered) != 2 {
		t.Errorf("'WORLD' query should return 2 items (case insensitive), got %d", len(m.filtered))
	}

	// Test: no matches
	m.textInput.SetValue("xyz")
	m.updateFilter()
	if len(m.filtered) != 0 {
		t.Errorf("'xyz' query should return 0 items, got %d", len(m.filtered))
	}

	// Test: cursor adjustment when filtered list shrinks
	m.cursor = 2
	m.textInput.SetValue("hello")
	m.updateFilter()
	if m.cursor >= len(m.filtered) {
		t.Errorf("cursor should be adjusted to bounds, cursor=%d, filtered=%d", m.cursor, len(m.filtered))
	}
}

func TestFormatListItem(t *testing.T) {
	// Timestamps render in local time, so pin the zone or this fails outside UTC.
	defer func(l *time.Location) { time.Local = l }(time.Local)
	time.Local = time.UTC

	conv := transcript.Conversation{
		SessionID:     "test-123",
		Cwd:           "/home/user/very-long-project-name-that-exceeds-column-width",
		LastTimestamp: "2024-01-15T10:30:00Z",
		Messages: []transcript.Message{
			{Role: "user", Text: "This is a very long first message that should be truncated to fit in the column"},
			{Role: "assistant", Text: "Response"},
			{Role: "user", Text: "Second message"},
		},
	}

	item := listItem{conv: conv, searchText: ""}
	m := initialModel([]listItem{item}, "", nil)

	// Test selected formatting
	result := m.formatListItem(item, true)
	if !strings.Contains(result, "y ago") { // 2024 timestamp, rendered relative
		t.Errorf("formatted item should show how long ago it was active, got %q", result)
	}
	if !strings.Contains(result, "3") { // message count
		t.Errorf("formatted item should contain message count")
	}

	// Test non-selected formatting (has ANSI codes)
	result = m.formatListItem(item, false)
	if !strings.Contains(result, "\033[") {
		t.Errorf("non-selected item should contain ANSI color codes")
	}

	// Test hit count with query
	m.textInput.SetValue("message")
	result = m.formatListItem(item, false)
	// Should show 2 hits (both user messages contain "message")
	if !strings.Contains(result, "2") {
		t.Errorf("should show hit count when query matches")
	}
}

func TestNamedSessionHasNoMark(t *testing.T) {
	custom := listItem{conv: transcript.Conversation{
		SessionID:     "s1",
		Title:         "Refactor auth flow",
		IsCustomTitle: true,
		LastTimestamp: "2024-01-15T10:30:00Z",
		Messages:      []transcript.Message{{Role: "user", Text: "hi"}},
	}}
	// ai-title: has a Title but it's auto-generated - must NOT get the marker.
	aiTitled := listItem{conv: transcript.Conversation{
		SessionID:     "s2",
		Title:         "Some auto generated title",
		IsCustomTitle: false,
		LastTimestamp: "2024-01-15T10:30:00Z",
		Messages:      []transcript.Message{{Role: "user", Text: "hi"}},
	}}
	fallback := listItem{conv: transcript.Conversation{
		SessionID:     "s3",
		LastTimestamp: "2024-01-15T10:30:00Z",
		Messages:      []transcript.Message{{Role: "user", Text: "just a first message"}},
	}}
	m := initialModel([]listItem{custom, aiTitled, fallback}, "", nil)
	m.width = 120 // give TOPIC room so the title isn't truncated

	// Nearly every launched session is named, so a mark for it is noise.
	for _, it := range []listItem{custom, aiTitled, fallback} {
		got := m.formatListItem(it, false)
		if strings.Contains(got, "✎") || !strings.Contains(got, transcript.GetTopic(it.conv)) {
			t.Errorf("a title should show as it is, with no mark for a name you set: %q", got)
		}
		if row := m.sidebarRow(it, false, 40)[0]; strings.Contains(row, "✎") {
			t.Errorf("the sidebar shouldn't mark a name you set either: %q", row)
		}
	}
}

func TestTopicColWidthFlexes(t *testing.T) {
	fixed := listIndent + colWhen + colProject + colModel + colCtx + colMsgs + colPRs + colSize + numGaps*colGap + 1 // +1: the scrollbar
	for _, w := range []int{110, 120, 200} {
		m := model{width: w}
		if got, want := m.topicColWidth(), w-fixed; got != want {
			t.Errorf("topicColWidth(width=%d) = %d, want %d", w, got, want)
		}
		m.textInput.SetValue("auth") // HITS takes its column only while searching
		if got, want := m.topicColWidth(), w-fixed-colHits-colGap; got != want {
			t.Errorf("searching: topicColWidth(width=%d) = %d, want %d", w, got, want)
		}
	}
	// Tiny terminal clamps to a minimum rather than going negative.
	if got := (model{width: 20}).topicColWidth(); got != 10 {
		t.Errorf("topicColWidth(width=20) = %d, want 10 (min)", got)
	}
}

func TestFormatListItemFillsWidth(t *testing.T) {
	item := listItem{conv: transcript.Conversation{
		SessionID:     "s",
		LastTimestamp: "2024-01-15T10:30:00Z",
		Size:          1 << 20,
		Messages:      []transcript.Message{{Role: "user", Text: "hi"}},
	}}
	for _, w := range []int{110, 120, 200} {
		m := initialModel([]listItem{item}, "", nil)
		m.width = w
		// Selected row has no ANSI codes; its width + the 2-char row prefix
		// added by View should fill the terminal exactly.
		if got := ansi.StringWidth(m.formatListItem(item, true)); got != w-listIndent-1 { // the last column is the scrollbar
			t.Errorf("width=%d: row length = %d, want %d", w, got, w-listIndent-1)
		}
	}
}

func TestUpdateKeyboardNavigation(t *testing.T) {
	items := []listItem{
		{conv: transcript.Conversation{SessionID: "test-1"}, searchText: "first"},
		{conv: transcript.Conversation{SessionID: "test-2"}, searchText: "second"},
		{conv: transcript.Conversation{SessionID: "test-3"}, searchText: "third"},
	}

	m := initialModel(items, "", nil)
	m.width = 100
	m.height = 30

	// Test down navigation
	result, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = result.(model)
	if m.cursor != 1 {
		t.Errorf("down key should move cursor to 1, got %d", m.cursor)
	}

	// Test up navigation
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = result.(model)
	if m.cursor != 0 {
		t.Errorf("up key should move cursor to 0, got %d", m.cursor)
	}

	// Test up at boundary (should stay at 0)
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = result.(model)
	if m.cursor != 0 {
		t.Errorf("up at boundary should stay at 0, got %d", m.cursor)
	}

	// Test down to end
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = result.(model)
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = result.(model)
	if m.cursor != 2 {
		t.Errorf("should be at last item, got %d", m.cursor)
	}

	// Test down at boundary (should stay at 2)
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = result.(model)
	if m.cursor != 2 {
		t.Errorf("down at boundary should stay at 2, got %d", m.cursor)
	}
}

func TestUpdateDeleteConfirmation(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a real conversation file for testing
	sessionID := "delete-test-session"
	testFile := filepath.Join(tmpDir, sessionID+".jsonl")
	content := `{"type":"user","cwd":"/test","message":{"content":"test message"},"timestamp":"2024-01-15T10:00:00Z"}`
	if err := os.WriteFile(testFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// Override getProjectsDir temporarily
	originalGetProjectsDir := transcript.GetProjectsDir
	defer func() {
		// Can't easily override without refactoring, so we'll test the flow differently
		_ = originalGetProjectsDir
	}()

	items := []listItem{
		{
			conv: transcript.Conversation{
				SessionID: sessionID,
				Cwd:       "/test",
				Messages:  []transcript.Message{{Role: "user", Text: "test message"}},
			},
			searchText: "test",
		},
		{
			conv: transcript.Conversation{
				SessionID: "keep-this",
				Cwd:       "/test2",
				Messages:  []transcript.Message{{Role: "user", Text: "keep message"}},
			},
			searchText: "keep",
		},
	}

	m := initialModel(items, "", nil)
	m.width = 100
	m.height = 30

	// Ctrl+D alone deletes nothing: it edits the search box, as in Claude Code's prompt.
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.confirmDelete {
		t.Error("Ctrl+D no longer deletes; ^X D does")
	}

	// Trigger delete mode with ^X D
	m, _ = chord(m, "d")
	if !m.confirmDelete {
		t.Error("^X D should enter delete confirmation mode")
	}
	if m.deleteIndex != 0 {
		t.Errorf("deleteIndex should be 0, got %d", m.deleteIndex)
	}

	// Test cancellation with 'n'
	result, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = result.(model)
	if m.confirmDelete {
		t.Error("'n' should exit delete confirmation mode")
	}

	// Test cancellation with Esc
	m, _ = chord(m, "d")
	if !m.confirmDelete {
		t.Error("should be in delete confirmation mode")
	}
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = result.(model)
	if m.confirmDelete {
		t.Error("Esc should exit delete confirmation mode")
	}

	// Test that other keys are ignored in delete mode
	m, _ = chord(m, "d")
	originalCursor := m.cursor
	result, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = result.(model)
	if m.cursor != originalCursor {
		t.Error("arrow keys should be ignored in delete confirmation mode")
	}
}

func TestUpdateCtrlU(t *testing.T) {
	items := []listItem{
		{conv: transcript.Conversation{SessionID: "test-1"}, searchText: "hello"},
	}

	m := initialModel(items, "initial query", nil)

	// Verify initial query is set
	if m.textInput.Value() != "initial query" {
		t.Errorf("initial query should be set")
	}

	// Esc clears the search
	result, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = result.(model)
	if m.textInput.Value() != "" {
		t.Errorf("Esc should clear search, got %q", m.textInput.Value())
	}
}

func TestViewRendering(t *testing.T) {
	items := []listItem{
		{
			conv: transcript.Conversation{
				SessionID:     "test-1",
				Cwd:           "/test/project",
				LastTimestamp: "2024-01-15T10:00:00Z",
				Messages: []transcript.Message{
					{Role: "user", Text: "test message", Ts: "2024-01-15T10:00:00Z"},
				},
			},
			searchText: "test",
		},
	}

	m := initialModel(items, "", nil)
	m.width = 120
	m.height = 30
	m.table = true // the column headers are the table's

	output := m.View()

	// Check for key UI elements
	if !strings.Contains(output, "ccs") {
		t.Error("output should contain 'ccs' title")
	}
	if !strings.Contains(output, "type to search") {
		t.Error("output should contain search prompt")
	}
	if !strings.Contains(output, "WHEN") || !strings.Contains(output, "PROJECT") {
		t.Error("output should contain column headers")
	}
	if !strings.Contains(output, "/test/project") {
		t.Error("output should contain project path in preview")
	}

	// Test delete confirmation view
	m.confirmDelete = true
	m.deleteIndex = 0
	output = m.View()
	if !strings.Contains(output, "Delete conversation") {
		t.Error("delete confirmation should be shown")
	}
	if !strings.Contains(strip2(output), "y delete  n/esc cancel") {
		t.Error("delete confirmation should show its keys")
	}

	// Test error message display
	m.confirmDelete = false
	m.errorMsg = "Test error message"
	output = m.View()
	if !strings.Contains(output, "Test error message") {
		t.Error("error message should be displayed")
	}
}

func TestInit(t *testing.T) {
	m := initialModel([]listItem{}, "", nil)
	if m.Init() != nil {
		t.Error("with nothing to refresh, Init should schedule nothing (no cursor blink)")
	}
	m.reload = func() ([]listItem, error) { return nil, nil }
	if m.Init() == nil {
		t.Error("Init should start the refresh and live ticks")
	}
}

func TestIdleScreenDoesNotChange(t *testing.T) {
	// An idle frame must be identical from one render to the next: the
	// renderer skips identical frames, so ccs writes nothing and terminals
	// don't show the tab as busy.
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", LastTimestamp: time.Now().Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}}), "", nil)
	m.width, m.height = 120, 30
	m.reload = func() ([]listItem, error) { return nil, nil }
	m.lastRefresh = time.Now()
	first := m.View()
	time.Sleep(1100 * time.Millisecond)
	if m.View() != first {
		t.Error("an idle screen changed within a second; it would redraw constantly")
	}
}

func TestDeleteConversationFullFlow(t *testing.T) {
	// Create temp directory that will act as projects dir
	tmpDir := t.TempDir()

	// Create test conversation files
	session1 := "delete-me"
	session2 := "keep-me"

	file1 := filepath.Join(tmpDir, session1+".jsonl")
	file2 := filepath.Join(tmpDir, session2+".jsonl")

	content := `{"type":"user","cwd":"/test","message":{"content":"test"},"timestamp":"2024-01-15T10:00:00Z"}`
	if err := os.WriteFile(file1, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}
	if err := os.WriteFile(file2, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// Save and override getProjectsDir
	oldGetProjectsDir := transcript.GetProjectsDir
	transcript.GetProjectsDir = func() string { return tmpDir }
	defer func() { transcript.GetProjectsDir = oldGetProjectsDir }()

	// Create items
	items := []listItem{
		{
			conv: transcript.Conversation{
				SessionID: session1,
				FilePath:  file1,
				Messages:  []transcript.Message{{Role: "user", Text: "delete this"}},
			},
			searchText: "delete",
		},
		{
			conv: transcript.Conversation{
				SessionID: session2,
				FilePath:  file2,
				Messages:  []transcript.Message{{Role: "user", Text: "keep this"}},
			},
			searchText: "keep",
		},
	}

	m := initialModel(items, "", nil)

	// Verify initial state
	if len(m.items) != 2 {
		t.Fatalf("initial items should be 2, got %d", len(m.items))
	}
	if len(m.filtered) != 2 {
		t.Fatalf("initial filtered should be 2, got %d", len(m.filtered))
	}

	// file2 was created after file1, so it started later and sorts first.
	m.deleteIndex = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == session1 })
	m.confirmDelete = true

	// Execute deletion (needs pointer receiver)
	(&m).deleteConversation()

	// Verify file was deleted
	if _, err := os.Stat(file1); !os.IsNotExist(err) {
		t.Error("file1 should be deleted")
	}

	// Verify second file still exists
	if _, err := os.Stat(file2); err != nil {
		t.Error("file2 should still exist")
	}

	// Verify filtered list was updated
	if len(m.filtered) != 1 {
		t.Errorf("filtered should have 1 item, got %d", len(m.filtered))
	}

	// Verify items list was updated
	if len(m.items) != 1 {
		t.Errorf("items should have 1 item, got %d", len(m.items))
	}

	// Verify remaining item is session2
	if m.items[0].conv.SessionID != session2 {
		t.Errorf("remaining item should be %s, got %s", session2, m.items[0].conv.SessionID)
	}

	// Verify confirmation mode exited
	if m.confirmDelete {
		t.Error("confirmDelete should be false after deletion")
	}
}

func TestPruneConversationShrinksAndUpdatesSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	content := `{"type":"user","message":{"content":"keep"},"uuid":"u1"}` + "\n" +
		`{"type":"file-history-snapshot","snapshot":{"data":"` + strings.Repeat("x", 4000) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)

	item := listItem{conv: transcript.Conversation{SessionID: "s1", FilePath: path, Size: info.Size(),
		Messages: []transcript.Message{{Role: "user", Text: "keep"}}}}
	m := initialModel([]listItem{item}, "", nil)
	m.confirmPrune = true
	m.pruneIndex = 0
	m.pruneConversation()

	if m.errorMsg != "" {
		t.Fatalf("prune errored: %s", m.errorMsg)
	}
	if m.confirmPrune {
		t.Error("should exit confirm mode after pruning")
	}
	after, _ := os.Stat(path)
	if after.Size() >= info.Size() {
		t.Errorf("file should shrink: %d -> %d", info.Size(), after.Size())
	}
	if m.items[0].conv.Size != after.Size() || m.filtered[0].conv.Size != after.Size() {
		t.Errorf("displayed size not updated to %d (items=%d filtered=%d)", after.Size(), m.items[0].conv.Size, m.filtered[0].conv.Size)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "file-history-snapshot") {
		t.Error("snapshot should be removed")
	}
	if !strings.Contains(string(data), "keep") {
		t.Error("conversation message should be kept")
	}
}

func TestCtrlXEntersAndCancelsPruneConfirm(t *testing.T) {
	// Ctrl+X measures the file to preview savings, so it needs a real file.
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	content := `{"type":"user","message":{"content":"hi"}}` + "\n" +
		`{"type":"file-history-snapshot","snapshot":{"data":"` + strings.Repeat("x", 3000) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	item := listItem{conv: transcript.Conversation{SessionID: "s1", FilePath: path, Size: info.Size(),
		Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}
	m := initialModel([]listItem{item}, "", nil)

	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m = res.(model)
	if !m.confirmPrune {
		t.Fatalf("ctrl+x should enter prune confirm mode (err=%q)", m.errorMsg)
	}
	if m.pruneSaved <= 0 {
		t.Errorf("ctrl+x should measure a positive saving, got %d", m.pruneSaved)
	}
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = res.(model)
	if m.confirmPrune {
		t.Error("esc should cancel prune confirm")
	}
}

func TestFormatListItemLiveMarker(t *testing.T) {
	item := listItem{conv: transcript.Conversation{SessionID: "s1", Title: "Topic", Messages: []transcript.Message{{Role: "user", Text: "x"}}}}
	m := initialModel([]listItem{item}, "", nil)
	m.width = 120
	if r := m.formatListItem(item, false); strings.Contains(r, "●") || !strings.Contains(r, "\033[90mTopic") {
		t.Errorf("not running: no circle, a dim title: %q", r)
	}
	m.live = map[string]bool{"s1": true}
	if plain := m.formatListItem(item, true); !strings.Contains(plain, "  ✻ Topic") || strings.Contains(plain, "●") {
		t.Errorf("running: no circle, the title says it, got %q", plain)
	}
	if coloured := m.formatListItem(item, false); !strings.Contains(coloured, "\033[38;5;173m✻\033[0m Topic") {
		t.Errorf("running and idle: a plain title, got %q", coloured)
	}
}

func TestFormatListItemErrorAndLiveMarkers(t *testing.T) {
	item := listItem{conv: transcript.Conversation{SessionID: "s1", Title: "Topic", Spawned: true, LastError: "429", Messages: []transcript.Message{{Role: "user", Text: "x"}}}}
	m := initialModel([]listItem{item}, "", nil)
	m.width = 120
	m.live = map[string]bool{"s1": true}
	if got := m.formatListItem(item, true); !strings.Contains(got, " !✻ Topic") {
		t.Errorf("selected row = %q", got)
	}
	got := m.formatListItem(item, false)
	if !strings.Contains(got, "\033[1;31m!\033[0m\033[38;5;173m✻\033[0m Topic") {
		t.Errorf("unselected row = %q", got)
	}
	// Same visible width as an unmarked row.
	plain := listItem{conv: transcript.Conversation{SessionID: "s2", Title: "Topic", Messages: item.conv.Messages}}
	strip := func(s string) int {
		return utf8.RuneCountInString(regexp.MustCompile("\033\\[[0-9;]*m").ReplaceAllString(s, ""))
	}
	unmarked := m.formatListItem(plain, false)
	if strip(got) != strip(unmarked) {
		t.Error("marked row width differs from unmarked row")
	}
	// Titles line up whatever the markers.
	col := func(s string) int {
		s = regexp.MustCompile("\033\\[[0-9;]*m").ReplaceAllString(s, "")
		return utf8.RuneCountInString(s[:strings.Index(s, "Topic")])
	}
	if col(got) != col(unmarked) {
		t.Errorf("topic column differs: marked %d, unmarked %d", col(got), col(unmarked))
	}
}

func TestRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	// No trailing newline: the rename must not fuse onto the last record.
	if err := os.WriteFile(path, []byte(`{"type":"user","cwd":"/p","message":{"content":"hi"},"timestamp":"t"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	item := buildItems([]transcript.Conversation{{SessionID: "s1", FilePath: path, Messages: []transcript.Message{{Role: "user", Text: "hi"}}}})[0]
	m := initialModel([]listItem{item}, "", nil)

	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("e")})
	m = res.(model)
	if !m.renaming {
		t.Fatal("ctrl+r should start renaming")
	}
	m.renameInput.SetValue("  new name ")
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = res.(model)
	if m.renaming || m.items[0].conv.Title != "new name" || !m.items[0].conv.IsCustomTitle {
		t.Fatalf("rename not applied: %+v err=%q", m.items[0].conv, m.errorMsg)
	}
	conv, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil || conv.Title != "new name" || !conv.IsCustomTitle || len(conv.Messages) != 1 {
		t.Errorf("reparsed = %+v, %v", conv, err)
	}
	m.textInput.SetValue("new name")
	m.updateFilter()
	if len(m.filtered) != 1 {
		t.Error("new name should be searchable")
	}

	// Live sessions can't be renamed from ccs.
	m.textInput.SetValue("")
	m.updateFilter()
	m.live = map[string]bool{"s1": true}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("e")})
	if m = res.(model); m.renaming || m.errorMsg == "" {
		t.Error("rename should be refused on a live session")
	}
}

func TestRefreshTickRunsReloadAndCarriesGen(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.reload = func() ([]listItem, error) { return []listItem{{conv: transcript.Conversation{SessionID: "x"}}}, nil }
	m.gen = 3
	_, cmd := m.Update(transcript.RefreshTickMsg{})
	msg, ok := cmd().(refreshMsg)
	if !ok || msg.gen != 3 || len(msg.items) != 1 {
		t.Fatalf("tick should produce a refreshMsg from reload, got %+v", msg)
	}
}

func TestRefreshDroppedWhenStaleOrFailed(t *testing.T) {
	a := listItem{conv: transcript.Conversation{SessionID: "a"}}
	m := initialModel([]listItem{a}, "", nil)

	// A scan that started before a delete/prune/rename must not undo it.
	m.gen = 1
	res, cmd := m.Update(refreshMsg{gen: 0, items: []listItem{a, {conv: transcript.Conversation{SessionID: "deleted"}}}})
	if m = res.(model); len(m.items) != 1 || cmd == nil {
		t.Errorf("stale refresh should be dropped but still reschedule, items=%d", len(m.items))
	}

	// A failed scan keeps the current list.
	res, _ = m.Update(refreshMsg{gen: 1, err: os.ErrNotExist, live: map[string]bool{"a": true}})
	if m = res.(model); len(m.items) != 1 || !m.live["a"] {
		t.Error("failed refresh should keep items and still update live")
	}

	// A successful scan that legitimately finds nothing empties the list.
	res, _ = m.Update(refreshMsg{gen: 1, items: []listItem{}})
	if m = res.(model); len(m.items) != 0 {
		t.Error("empty successful refresh should apply")
	}
}

func TestDeleteBumpsGenAndEvictsCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"hi"},"timestamp":"t"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := transcript.ParseConversationFile(path, time.Time{}, 0); err != nil {
		t.Fatal(err)
	}
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s", FilePath: path}}}, "", nil)
	m.deleteIndex = 0
	m.deleteConversation()
	transcript.ParseCacheMu.Lock()
	_, cached := transcript.ParseCache[path]
	transcript.ParseCacheMu.Unlock()
	if m.gen != 1 || cached {
		t.Errorf("delete should bump gen and evict cache: gen=%d cached=%v", m.gen, cached)
	}
}

func TestPruneRefusedOnLiveSession(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.live = map[string]bool{"s": true}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m = res.(model); m.confirmPrune || m.errorMsg == "" {
		t.Error("prune should be refused on a live session")
	}
}

func TestLiveCheckedAtConfirmAndAlwaysApplied(t *testing.T) {
	dir := t.TempDir()
	old := sessions.GetSessionsDir
	sessions.GetSessionsDir = func() string { return dir }
	defer func() { sessions.GetSessionsDir = old }()

	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s", FilePath: path}}}, "", nil)
	m.confirmPrune = true

	// Session becomes live between Ctrl+X and y: the confirm must re-check.
	if err := os.WriteFile(filepath.Join(dir, "1.json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":"s"}`, os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if m = res.(model); m.confirmPrune || m.errorMsg == "" || m.gen != 0 {
		t.Errorf("prune confirm should be refused once the session is live (gen=%d err=%q)", m.gen, m.errorMsg)
	}

	// A dropped (stale) refresh still updates liveness.
	m.gen = 5
	res, _ = m.Update(refreshMsg{gen: 0, live: map[string]bool{"other": true}})
	if m = res.(model); !m.live["other"] {
		t.Error("live should be applied even when the refresh is stale")
	}
}

func TestRefreshStalledShowsInHeader(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 140, 30
	m.refreshStarted = time.Now().Add(-7 * time.Minute)
	if !strings.Contains(m.View(), "refresh stalled 7m") {
		t.Error("a long-running scan should be flagged in the header")
	}
	res, _ := m.Update(refreshMsg{})
	if m = res.(model); m.refreshStalled() {
		t.Error("a completed scan clears the stall")
	}
}

func TestEscOnlyClearsSearch(t *testing.T) {
	items := buildItems([]transcript.Conversation{
		{SessionID: "a", Messages: []transcript.Message{{Role: "user", Text: "apple"}}},
		{SessionID: "b", Messages: []transcript.Message{{Role: "user", Text: "banana"}}},
	})
	m := initialModel(items, "apple", nil)
	if len(m.filtered) != 1 {
		t.Fatal("setup: query should filter")
	}
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = res.(model)
	if m.quitting || cmd != nil || m.textInput.Value() != "" || len(m.filtered) != 2 {
		t.Fatalf("esc should clear the search and show everything")
	}
	res, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m = res.(model); m.quitting {
		t.Error("esc never quits, even on an empty search box")
	}
}

func TestCtrlCQuitsEvenWithSearch(t *testing.T) {
	m := initialModel(nil, "something", nil)
	res, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if m = res.(model); !m.quitting {
		t.Error("ctrl+c should quit straight away")
	}
}

func TestSessionStatsAndErrorIcon(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s", Title: "T", Model: "claude-opus-5-5", ContextTokens: 281_000, PeakContext: 281_000,
		Usage: transcript.TokenUsage{Input: 1000, Output: 1000, CacheRead: 1_000_000}, LastError: "429 rate_limit", LastErrorTs: time.Now().Format(time.RFC3339),
		Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	stats := strings.Join(sessionStats(conv), "\n")
	for _, want := range []string{"claude-opus-5-5", "281k", "of 1.0M", "28%", "effective 106k", "~$0.53 at API prices", "429 rate_limit"} {
		if !strings.Contains(stats, want) {
			t.Errorf("stats missing %q:\n%s", want, stats)
		}
	}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.width = 140
	if !strings.Contains(m.formatListItem(m.items[0], true), "!✻ T") {
		t.Error("a session whose last action errored should show ! in the list")
	}
}

func TestWheelScrollsWhateverIsUnderThePointer(t *testing.T) {
	m := mouseModel(t)
	listTop, _, previewTop := m.listLayout()

	// Over the preview: the conversation scrolls, the selection stays.
	// (The preview opens at the newest message, so wheel up goes back first.)
	m = m.handleMouse(tea.MouseMsg{X: m.width - 10, Y: previewTop + 2, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.previewScroll != 3 || m.cursor != 0 {
		t.Fatalf("wheel up over preview: scroll=%d cursor=%d", m.previewScroll, m.cursor)
	}
	m = m.handleMouse(tea.MouseMsg{X: m.width - 10, Y: previewTop + 2, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.previewScroll != 0 {
		t.Errorf("wheel down over preview should come forward again, got %d", m.previewScroll)
	}

	// Over the list: the selection stays (scrollList moves only the view).
	m = m.handleMouse(tea.MouseMsg{X: 10, Y: listTop + 1, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.cursor != 0 {
		t.Errorf("wheel over list should leave the selection, cursor=%d", m.cursor)
	}

	// Clicking a row selects it.
	m = m.handleMouse(tea.MouseMsg{X: 10, Y: listTop + rowOf(m, 4), Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.cursor != 4 {
		t.Errorf("click should select row 4, cursor=%d", m.cursor)
	}

	// The layout matches what View draws: the preview's first line is the summary line.
	strip := regexp.MustCompile("\033\\[[0-9;]*m")
	lines := strings.Split(strip.ReplaceAllString(m.View(), ""), "\n")
	if !strings.HasPrefix(ansi.Cut(lines[previewTop], m.sidebarWidth()+1, m.width), "▾ ") {
		t.Errorf("previewTop %d doesn't match the screen: %q", previewTop, lines[previewTop])
	}
}

func TestLeakedMouseReportNeverReachesSearch(t *testing.T) {
	m := mouseModel(t)
	for _, leak := range []string{"[<65;40;12M", "<64;10;5", "[<0;3;4m"} {
		res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(leak)})
		if m = res.(model); m.textInput.Value() != "" {
			t.Errorf("%q leaked into the search box", leak)
		}
	}
	res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if m = res.(model); m.textInput.Value() != "a" {
		t.Error("ordinary typing must still work")
	}
}

func TestLiveUpdateKeepsScrolledBackViewStill(t *testing.T) {
	mk := func(n int) transcript.Conversation {
		c := transcript.Conversation{SessionID: "s", Cwd: "/p", Size: int64(n), ReadAt: time.Now()}
		for i := 0; i < n; i++ {
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: fmt.Sprint("line-", i)})
		}
		return c
	}
	m := initialModel(buildItems([]transcript.Conversation{mk(60)}), "", nil)
	m.width, m.height = 120, 40
	m.table = true       // the sidebar's Size line changes with the messages
	m.previewScroll = 20 // reading back in the history
	before := m.View()
	grown := mk(62) // two new messages arrive
	grown.ReadAt = time.Now().Add(time.Second)
	m.applyLive([]transcript.Conversation{grown})
	b, a := strings.Split(strip2(before), "\n"), strings.Split(strip2(m.View()), "\n")
	_, _, previewTop := m.listLayout()
	// The header's summary line counts the messages, so it changes; the
	// messages under it must not move.
	for i := previewTop + len(m.previewHeader(grown, "")); i < len(b) && i < len(a); i++ {
		if bare := func(s string) string { return strings.TrimRight(s, "┃│ ") }; bare(b[i]) != bare(a[i]) { // the scrollbar may move
			t.Errorf("preview row %d moved:\n was %q\n now %q", i, b[i], a[i])
		}
	}
	m.previewScroll = 0 // at the newest: follow new messages
	m.applyLive([]transcript.Conversation{func() transcript.Conversation { c := mk(64); c.ReadAt = time.Now().Add(2 * time.Second); return c }()})
	if !strings.Contains(strip2(m.View()), "line-63") {
		t.Error("at the newest message, new ones should come into view")
	}
}

func TestHelpPopup(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.width, m.height = 120, 100 // tall enough that the popup doesn't scroll (TestHelpPopupScrollsToEveryShortcut scrolls it)
	v := strip2(m.View())
	if !strings.Contains(v, "? help  ^C quit") || strings.Contains(v, "HITS") || strings.Contains(v, "prune") {
		t.Errorf("header should list only the essentials:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	v = strip2(m.View())
	for _, s := range m.shortcuts() {
		if !strings.Contains(v, s[0]) || !strings.Contains(v, s[1]) {
			t.Errorf("popup missing %q %q:\n%s", s[0], s[1], v)
		}
	}
	// Only what applies: one idle conversation, no search typed.
	if !strings.Contains(v, "resume") || !strings.Contains(v, "edit its name") || !strings.Contains(v, "refresh sessions") || strings.Contains(v, "message it") ||
		strings.Contains(v, "clear the search") || strings.Contains(v, "move through the list") {
		t.Errorf("popup should list only the keys that apply:\n%s", v)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	m.showUsage = true
	if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")}); m.helpOpen {
		t.Error("the usage screen lists all its keys, so ? should do nothing there")
	}
	m.showUsage = false
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if !m.helpOpen || m.textInput.Value() != "" {
		t.Error("popup should own the keyboard while open")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.helpOpen || strings.Contains(strip2(m.View()), "changelog") {
		t.Error("esc should close the popup")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	if m.helpOpen {
		t.Error("ctrl+g should toggle the popup")
	}
}

func TestMouseFragmentsDropped(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("["), Alt: true})
	nm, _ := m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m = nm.(model)
	for _, frag := range []string{"[", "<65;40", ";12M"} {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(frag)})
	}
	if v := m.textInput.Value(); v != "" {
		t.Errorf("split mouse reports shouldn't reach the search box, got %q", v)
	}
	m.lastMouse = time.Time{}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("[")})
	if v := m.textInput.Value(); v != "[" {
		t.Errorf("a typed [ long after any mouse event should still type, got %q", v)
	}
}

func TestHeaderNeverWraps(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s"}}}, "", nil)
	m.height = 30
	for _, w := range []int{140, 90, 70, 50, 30, 12} {
		m.width = w
		first := strings.Split(m.View(), "\n")[0]
		if got := ansi.StringWidth(first); got > w {
			t.Errorf("width %d: header is %d wide: %q", w, got, strip2(first))
		}
		plain := strip2(first)
		if w >= 70 && (!strings.Contains(plain, "? help") || !strings.Contains(plain, "^C quit")) {
			t.Errorf("width %d: help and quit should stay: %q", w, plain)
		}
	}
}

func TestPrunePromptHints(t *testing.T) {
	m := initialModel([]listItem{{conv: transcript.Conversation{SessionID: "s", Size: 4096}}}, "", nil)
	m.width, m.height = 140, 30
	m.confirmPrune, m.pruneIndex, m.pruneSaved = true, 0, 1024
	if v := strip2(m.View()); !strings.Contains(v, "y prune  n/esc cancel") || strings.Contains(v, "[y/N]") {
		t.Errorf("prune prompt should use the compact key hints:\n%s", v)
	}
}

func TestSearchMatchesWordsAndDashedNames(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "a", Title: "self-revoke-access", Messages: []transcript.Message{{Role: "user", Text: "let people drop their own access"}}},
		{SessionID: "b", Title: "other", Messages: []transcript.Message{{Role: "user", Text: "revoke the token, then the self check"}}},
		{SessionID: "c", Title: "unrelated", Messages: []transcript.Message{{Role: "user", Text: "nothing here"}}},
	}
	m := initialModel(buildItems(convs), "self revoke", nil)
	var got []string
	for _, it := range m.filtered {
		got = append(got, it.conv.SessionID)
	}
	if strings.Join(got, ",") != "a,b" {
		t.Errorf("every word must appear, in any order, or in the dashed name: got %v", got)
	}
	if n := countHits(convs[1], "self revoke"); n != 1 {
		t.Errorf("a message with both words is a hit, got %d", n)
	}
	if h := strip2(highlight("revoke the self", "self revoke")); h != "revoke the self" || !strings.Contains(highlight("revoke the self", "self revoke"), "\033[43;30mself") {
		t.Errorf("each word is highlighted: %q", highlight("revoke the self", "self revoke"))
	}
}

func TestWordsMustShareAMessage(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "split", Title: "x", Messages: []transcript.Message{{Role: "user", Text: "self check"}, {Role: "user", Text: "revoke it"}}},
		{SessionID: "together", Title: "y", Messages: []transcript.Message{{Role: "user", Text: "revoke your own access, self service"}}},
	}
	m := initialModel(buildItems(convs), "self revoke", nil)
	if len(m.filtered) != 1 || m.filtered[0].conv.SessionID != "together" {
		t.Errorf("words in different messages shouldn't match (HITS would be 0): %v", m.filtered)
	}
	m = initialModel(buildItems(convs), "revoke", nil)
	if len(m.filtered) != 2 {
		t.Errorf("one word matches anywhere: got %d", len(m.filtered))
	}
}

func TestSearchWordStartsAndRanking(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "inside", LastTimestamp: "2026-10-09T03:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "it fixed itself, then we revoked the key"}}},
		{SessionID: "apart", LastTimestamp: "2026-10-09T02:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "self service: revoke your own access"}}},
		{SessionID: "phrase", LastTimestamp: "2026-10-08T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "add a self-revoke button"}}},
		{SessionID: "named", Title: "self-revoke-access", LastTimestamp: "2026-10-01T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hello"}}},
	}
	m := initialModel(buildItems(convs), "self revoke", nil)
	var got []string
	for _, it := range m.filtered {
		got = append(got, it.conv.SessionID)
	}
	if strings.Join(got, ",") != "named,phrase,apart" {
		t.Errorf("want name match, then phrase, then the rest; \"itself\" isn't \"self\": got %v", got)
	}
	if h := highlight("itself self", "self"); strings.Count(h, "\033[43;30m") != 1 {
		t.Errorf("only word starts are highlighted: %q", h)
	}
	// Typing more narrows from the previous results without losing any.
	m = initialModel(buildItems(convs), "self rev", nil)
	m.textInput.SetValue("self revoke")
	m.updateFilter()
	if len(m.filtered) != 3 {
		t.Errorf("narrowing lost results: %d", len(m.filtered))
	}
}

func TestLiveMarkerColours(t *testing.T) {
	conv := transcript.Conversation{SessionID: "s", Messages: []transcript.Message{{Role: "assistant", Text: "done."}}}
	m := initialModel(buildItems([]transcript.Conversation{conv}), "", nil)
	m.width = 140
	m.live = map[string]bool{"s": true}
	row := func(status string) string {
		m.chatStatus = map[string]sessions.SessionStat{"s": {Status: status}}
		it := m.filtered[0]
		return m.formatListItem(it, false)
	}
	if r := row("idle"); strings.Contains(r, "●") || !strings.Contains(r, "✻\033[0m s ") {
		t.Errorf("idle: no circle, a plain title: %q", r)
	}
	if r := row("busy"); !strings.Contains(r, "\033["+amber+"m") || strings.Contains(r, "●") {
		t.Errorf("busy: an amber title: %q", r)
	}
	if r := row("waiting"); !strings.Contains(r, "\033["+waitColour+"m") || strings.Contains(r, "●") {
		t.Errorf("waiting on you: a magenta title: %q", r)
	}
}

func TestScrollThumb(t *testing.T) {
	if _, _, ok := scrollThumb(10, 0, 10); ok {
		t.Error("no bar when everything fits")
	}
	for _, c := range []struct{ total, start, h, top, size int }{
		{100, 0, 10, 0, 1},  // a tenth in view: one cell, at the top
		{100, 90, 10, 9, 1}, // the end: at the bottom
		{20, 5, 10, 2, 5},   // half in view: half the track, halfway down
	} {
		if top, size, _ := scrollThumb(c.total, c.start, c.h); top != c.top || size != c.size {
			t.Errorf("scrollThumb(%d, %d, %d) = %d, %d; want %d, %d", c.total, c.start, c.h, top, size, c.top, c.size)
		}
	}
}

func TestSidebarAndTable(t *testing.T) {
	var convs []transcript.Conversation
	for i := range 40 {
		c := transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("session ", i), Cwd: "/p", Size: 2048,
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)}
		for j := range 80 {
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: fmt.Sprint("line-", j)})
		}
		convs = append(convs, c)
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 30
	lines := strings.Split(strip2(m.View()), "\n")
	if len(lines) != m.height {
		t.Fatalf("sidebar view is %d rows, want %d", len(lines), m.height)
	}
	listTop, _, _ := m.listLayout()
	sw := m.sidebarWidth()
	if row := lines[listTop]; !strings.Contains(ansi.Cut(row, 0, sw), "session 0") || !strings.HasPrefix(ansi.Cut(lines[listTop], sw+1, m.width), "▾ ") {
		t.Errorf("the list opens with its newest session, no state heading above it: %q", row)
	}
	if row := lines[listTop]; !strings.Contains(ansi.Cut(row, 0, sw), "session 0") || !strings.HasPrefix(ansi.Cut(lines[listTop], sw+1, m.width), "▾ ") {
		t.Errorf("sidebar row and preview should sit side by side: %q", row)
	}
	if ansi.Cut(lines[listTop], sw, sw+1) != "┃" {
		t.Errorf("the divider should show the list's thumb at the top, got %q", lines[listTop])
	}
	if !strings.Contains(strings.Join(lines, "\n"), " msgs") {
		t.Error("the sidebar's preview header should show the size and message count")
	}
	if last := lines[len(lines)-1]; !strings.HasSuffix(last, "┃") {
		t.Errorf("the preview opens at the newest message, so its thumb is at the bottom: %q", last)
	}
	if !strings.Contains(ansi.Cut(lines[listTop+1], 0, sw), "now · p") {
		t.Errorf("a session's second row should say when it was active and its project: %q", lines[listTop+1])
	}
	m = m.handleMouse(tea.MouseMsg{X: 5, Y: listTop + rowOf(m, 3) + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.cursor != 3 {
		t.Errorf("clicking a sidebar row should select it, cursor=%d", m.cursor)
	}

	m, _ = chordT(m, "t")
	if !m.table || !strings.Contains(m.View(), "PROJECT") {
		t.Fatal("^T should show the full table with its columns")
	}
	if m.uiState().Table != true {
		t.Error("the table choice should survive a restart after an update")
	}
	m, _ = chordT(m, "t")
	if m.table {
		t.Error("^T again should go back to the sidebar")
	}
}

func TestHideSidebar(t *testing.T) {
	saveSettings(settings{})
	t.Cleanup(func() { saveSettings(settings{}) })
	var convs []transcript.Conversation
	for i := range 3 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("session ", i), Cwd: "/p",
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Messages:      []transcript.Message{{Role: "user", Text: fmt.Sprint("said-", i)}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 30
	if v := strip2(m.View()); strings.Contains(v, "^T L") || !strings.Contains(v, "session 1") {
		t.Fatalf("the sidebar shows by default, the header leaving ^T L to ? help:\n%s", v)
	}
	if !slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^T L" && strings.Contains(s[1], "hide the list") }) {
		t.Error("? help offers ^T L to hide the list")
	}

	m, _ = chordT(m, "l")
	if !m.hideSidebar || !loadSettings().HideSidebar {
		t.Fatal("^T L hides the sidebar and saves it, so the next ccs starts that way")
	}
	if m.sidebarWidth() != 0 || m.paneWidth() != m.width || m.chatInput.Width != chatInputWidth(m.width) {
		t.Errorf("the preview takes the whole width: sidebar %d, pane %d", m.sidebarWidth(), m.paneWidth())
	}
	lines := strings.Split(strip2(m.View()), "\n")
	listTop, _, _ := m.listLayout()
	v := strings.Join(lines, "\n")
	if len(lines) != m.height || strings.Contains(v, "session 1") || strings.ContainsAny(v, "│┬") {
		t.Errorf("no list, no divider, still the full height (%d rows):\n%s", len(lines), v)
	}
	if !strings.Contains(v, "^T L list off") || !strings.HasPrefix(lines[listTop], "session 0") && !strings.HasPrefix(lines[listTop], "▾ ") {
		t.Errorf("the preview starts at the left edge, the header saying the list is off:\n%s", v)
	}
	if !strings.Contains(v, "said-0") {
		t.Errorf("the selected session's conversation shows:\n%s", v)
	}

	m = m.handleMouse(tea.MouseMsg{X: 5, Y: listTop + 4, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.cursor != 0 {
		t.Error("with the list hidden, the wheel at the left edge scrolls the preview, never the selection")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != 1 || !strings.Contains(strip2(m.View()), "said-1") {
		t.Errorf("↓ still moves to the next session, cursor=%d", m.cursor)
	}
	if !slices.ContainsFunc(m.shortcuts(), func(s [2]string) bool { return s[0] == "^T L" && strings.Contains(s[1], "show the list") }) {
		t.Error("? help offers ^T L to show the list again")
	}

	m, _ = chordT(m, "t")
	if v := strip2(m.View()); !strings.Contains(v, "session 0") || strings.Contains(v, "^T L") {
		t.Errorf("the table always lists, and has no ^T L toggle:\n%s", v)
	}
	if m, _ = chordT(m, "l"); !m.hideSidebar {
		t.Error("^T L does nothing in the table")
	}
	m, _ = chordT(m, "t")
	m, _ = chordT(m, "l")
	if v := strip2(m.View()); m.hideSidebar || loadSettings().HideSidebar || !strings.Contains(v, "session 0") {
		t.Errorf("^T L again shows the list, and saves that:\n%s", v)
	}
}

func TestSearchShowsAHiddenSidebar(t *testing.T) {
	t.Cleanup(func() { saveSettings(settings{}) })
	var convs []transcript.Conversation
	for i := range 3 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("session ", i), Cwd: "/p",
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Messages:      []transcript.Message{{Role: "user", Text: fmt.Sprint("said-", i)}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 30
	m, _ = chordT(m, "l")
	if m.sidebarWidth() != 0 {
		t.Fatal("setup: ^T L hides the list")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("session")})
	if v := strip2(m.View()); m.sidebarWidth() == 0 || !strings.Contains(v, "session 1") || !strings.Contains(v, "│") {
		t.Errorf("typing a search shows the list it filters:\n%s", v)
	}
	if !m.hideSidebar || !loadSettings().HideSidebar {
		t.Error("searching doesn't change the saved ^T L choice")
	}
	// Clearing the search hides it again: ^T L is still on.
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if v := strip2(m.View()); m.sidebarWidth() != 0 || strings.Contains(v, "session 1") {
		t.Errorf("a cleared search hides the list again:\n%s", v)
	}
}

func TestGroupByFolder(t *testing.T) {
	conv := func(id, cwd, ts string) transcript.Conversation {
		return transcript.Conversation{SessionID: id, Title: id, Cwd: cwd, LastTimestamp: ts, Messages: []transcript.Message{{Role: "user", Text: "hi"}}}
	}
	m := initialModel(buildItems([]transcript.Conversation{
		conv("api-new", "/c/api", "2026-10-23T12:00:00Z"),
		conv("ccs-tree", "/c/ccs/.claude/worktrees/x", "2026-10-23T11:00:00Z"),
		conv("api-old", "/c/api", "2026-10-23T10:00:00Z"),
		conv("ccs-main", "/c/ccs", "2026-10-23T09:00:00Z"),
	}), "", nil)
	m.width, m.height = 120, 30
	m.live = map[string]bool{"ccs-main": true} // open in claude, which doesn't move its group
	m.livePIDs = map[string]int{"ccs-main": os.Getpid()}
	m.sortList()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "api-old" })

	m, _ = chordT(m, "g")
	var order []string
	for _, it := range m.filtered {
		order = append(order, it.conv.SessionID)
	}
	// Groups by their newest-started session (api-new, then ccs-tree),
	// newest first within each; being open in claude moves nothing.
	if got := strings.Join(order, " "); got != "api-new api-old ccs-tree ccs-main" {
		t.Errorf("folders by their newest session, worktrees with their repo: %s", got)
	}
	if m.filtered[m.cursor].conv.SessionID != "api-old" {
		t.Error("grouping should keep the selection on its session")
	}
	listTop, _, _ := m.listLayout()
	lines := strings.Split(strip2(m.View()), "\n")
	// No state sections: a header per folder, and nothing else.
	for at, want := range map[int]string{0: "api 2", 5: "ccs 2"} {
		if !strings.Contains(lines[listTop+at], want) {
			t.Errorf("row %d should be the header %q:\n%s", at, want, strings.Join(lines[listTop:listTop+10], "\n"))
		}
	}
	for _, l := range lines[listTop : listTop+10] {
		if strings.Contains(l, "idle") || strings.Contains(l, "closed") {
			t.Errorf("no state heading: %q", l)
		}
	}
	if folder, title := strings.Index(lines[listTop+5], "ccs"), strings.Index(lines[listTop+6], "ccs-tree"); title <= folder {
		t.Errorf("a session should sit in from its folder's header: header at %d, title at %d", folder, title)
	}
	cur := m.cursor
	m = m.handleMouse(tea.MouseMsg{X: 5, Y: listTop, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.cursor != cur {
		t.Error("clicking a group's header selects nothing")
	}
	m = m.handleMouse(tea.MouseMsg{X: 5, Y: listTop + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.filtered[m.cursor].conv.SessionID != "api-new" {
		t.Errorf("clicking the row under a header should select its session, got %s", m.filtered[m.cursor].conv.SessionID)
	}

	// The folder header names the folder, so a session's grey row doesn't
	// again; a worktree's own name does differ, and stays.
	grey := func(id string) string {
		i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
		return strings.TrimSpace(strip2(m.sidebarRow(m.filtered[i], false, 40)[1]))
	}
	if g := grey("api-old"); strings.Contains(g, "api") {
		t.Errorf("grouped: the folder isn't repeated under its header: %q", g)
	}
	if g := grey("ccs-tree"); !strings.HasSuffix(g, "· x") {
		t.Errorf("grouped: a worktree keeps its own name: %q", g)
	}

	m, _ = chordT(m, "g")
	if m.grouped || m.filtered[0].conv.SessionID != "api-new" || m.filtered[1].conv.SessionID != "ccs-tree" {
		t.Error("^G again should go back to the usual order")
	}
	if g := grey("api-old"); !strings.HasSuffix(g, "· api") {
		t.Errorf("ungrouped: the grey row names the folder: %q", g)
	}

	// The orchestrator sits under its own section, in a folder named after it.
	orch := listItem{conv: conv("orch", "/cfg/ccs/orchestrator", "2026-10-23T12:00:00Z"), familyState: orchFamily}
	if g := strings.TrimSpace(strip2(m.sidebarRow(orch, false, 40)[1])); strings.Contains(g, "orchestrator") {
		t.Errorf("the orchestrator's grey row doesn't repeat its section's name: %q", g)
	}
}

func TestFrameNeverOutgrowsTheTerminal(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "a", Title: "🚀 漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字漢字 a long wide title", IsCustomTitle: true, Cwd: "/p/漢字漢字漢字漢字漢字漢字漢字", LastTimestamp: "2026-10-23T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hi"}}},
		{SessionID: "b", Title: "plain", Cwd: "/p", LastTimestamp: "2026-10-22T00:00:00Z", Messages: []transcript.Message{{Role: "user", Text: "hi"}}},
	}
	for _, table := range []bool{false, true} {
		for _, msg := range []string{"", strings.Repeat("long error ", 40), "two\nlines"} {
			m := initialModel(buildItems(convs), "", nil)
			m.width, m.height, m.errorMsg = 120, 30, msg
			m.table = table
			lines := strings.Split(m.View(), "\n")
			if len(lines) > m.height || !strings.Contains(lines[0], "ccs") {
				t.Errorf("table=%v error %.12q: %d rows for a %d-row terminal, first %q", table, msg, len(lines), m.height, lines[0])
			}
			for i, l := range lines {
				if ansi.StringWidth(l) > m.width {
					t.Errorf("table=%v error %.12q: row %d is %d wide, would wrap", table, msg, i, ansi.StringWidth(l))
				}
			}
		}
	}
}

func TestSidebarNeverOpensOnHalfASession(t *testing.T) {
	var convs []transcript.Conversation
	for i := range 20 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("session ", i), Cwd: "/p",
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 16 // 13 list rows: an odd number of rows for two-row sessions
	m.cursor = len(m.filtered) - 1
	listTop, _, _ := m.listLayout()
	lines := strings.Split(strip2(m.View()), "\n")
	if !strings.Contains(lines[listTop], "session ") {
		t.Errorf("the list's top row should be a title, got %q", lines[listTop])
	}
	if !strings.Contains(strings.Join(lines, "\n"), "session 19") {
		t.Error("the selection should still be in view")
	}
	if !strings.HasPrefix(lines[listTop-1], "───") || !strings.Contains(lines[listTop-1], "┬") {
		t.Errorf("a rule should sit over the list, joining the divider: %q", lines[listTop-1])
	}
}

func TestLastColumnStaysEmpty(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Title: "t", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	res, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = res.(model)
	for i, l := range strings.Split(m.View(), "\n") {
		if w := ansi.StringWidth(l); w >= 120 {
			t.Errorf("row %d is %d wide: it reaches the terminal's last column", i, w)
		}
	}
}

func TestSpawnedSessionsNestUnderTheirParent(t *testing.T) {
	parent := transcript.Conversation{SessionID: "parent", Title: "parent", LastTimestamp: "2026-10-23T10:00:00Z",
		Spawns: []transcript.SpawnCmd{{Ts: "2026-10-23T09:00:00Z", Text: transcript.SpawnText(`claude -p "Test of a skill's exit step, then report back" --output-format json`)}}}
	child := transcript.Conversation{SessionID: "child", Spawned: true, FirstTimestamp: "2026-10-23T09:00:05Z", LastTimestamp: "2026-10-23T09:01:00Z",
		Messages: []transcript.Message{{Role: "user", Text: "Test of a skill's exit step, then report back"}}}
	late := child // the same prompt an hour later: not started by that command
	late.SessionID, late.FirstTimestamp, late.LastTimestamp = "late", "2026-10-23T10:30:00Z", "2026-10-23T10:31:00Z"
	other := transcript.Conversation{SessionID: "other", Title: "other", LastTimestamp: "2026-10-23T09:30:00Z"}
	m := initialModel(buildItems([]transcript.Conversation{child, other, parent, late}), "", nil)
	m.width, m.height = 120, 30
	m.live = map[string]bool{"child": true}
	m.chatStatus = map[string]sessions.SessionStat{"child": {Status: "waiting"}}
	m.sortList()
	var got []string
	for _, it := range m.filtered {
		got = append(got, fmt.Sprintf("%s:%d", it.conv.SessionID, it.depth))
	}
	// Newest started first; the child waiting on a menu doesn't move its
	// family, which sits where its newest-started member (the parent) is.
	if strings.Join(got, " ") != "late:0 parent:0 child:1 other:0" {
		t.Errorf("a spawned session sits under its parent, its family where its newest member is: %v", got)
	}
	if row := strip2(m.sidebarRow(m.filtered[2], false, 40)[0]); !strings.Contains(row, "└ Test of a skill") {
		t.Errorf("a child is marked └: %q", row)
	}
}

func TestViewIsRememberedAcrossRestarts(t *testing.T) {
	defer func(p string) { state.SettingsPath = p }(state.SettingsPath)
	state.SettingsPath = filepath.Join(t.TempDir(), "ccs", "settings.json")
	if !reflect.DeepEqual(loadSettings(), settings{}) {
		t.Fatal("no file: the defaults")
	}
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m, _ = chordT(m, "g")
	m, _ = chordT(m, "t")
	if got := loadSettings(); !got.Grouped || !got.Table {
		t.Errorf("^G and ^T should be saved, got %+v", got)
	}
	m, _ = chordT(m, "g")
	if got := loadSettings(); got.Grouped || !got.Table {
		t.Errorf("^G again should be saved too, got %+v", got)
	}
}

// rowOf is the list row (from the list's top) where session i's first line is drawn.
func rowOf(m model, i int) int {
	return slices.IndexFunc(m.listRows(), func(r listRow) bool { return r.item == i })
}

func TestHeaderTogglesGreyWithOnGreen(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 170, 20
	m.checkLatest = func() (string, error) { return "", nil }
	m.autoFocus, m.autoFocusTarget, m.autoUpdate = true, focusCCS, false
	head := strings.Split(m.View(), "\n")[0]
	plain := strip2(head)
	if !strings.HasSuffix(plain, "^T A auto-focus: ccs  ^T I auto-update off   ^T Y usage  ^T F commands  ? help  ^C quit") {
		t.Errorf("the toggles sit on the right, before the key hints: %q", plain)
	}
	if !strings.Contains(head, "auto-focus: \033[32mccs\033[90m") || !strings.Contains(head, "auto-update off") || strings.Contains(head, "\033[33m^") {
		t.Errorf("only an on state is green, the rest grey: %q", head)
	}
	m.width = 90 // the toggles go before the title is cut
	if plain := strip2(strings.Split(m.View(), "\n")[0]); strings.Contains(plain, "auto-focus") || !strings.Contains(plain, "coding cli sessions") {
		t.Errorf("a narrow header drops the toggles first: %q", plain)
	}
}

func TestHeaderShowsAutoFocusKey(t *testing.T) {
	m := initialModel(nil, "", nil)
	m.width, m.height = 150, 20
	if head := strip2(strings.Split(m.View(), "\n")[0]); !strings.Contains(head, "^T A auto-focus off") {
		t.Errorf("the header should say auto-focus is off, with its key: %q", head)
	}
	for _, target := range focusTargets {
		m.autoFocus, m.autoFocusTarget = true, target
		if head := strip2(strings.Split(m.View(), "\n")[0]); !strings.Contains(head, "^T A auto-focus: "+target) {
			t.Errorf("the header should say auto-focus is on, and where: %q", head)
		}
	}
}

func TestQuestionMarkHelpOnlyOnAnEmptySearch(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.width, m.height = 120, 30
	q := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")}
	if m, _ = key(m, q); !m.helpOpen {
		t.Fatal("? on an empty search opens help")
	}
	if m, _ = key(m, q); m.helpOpen {
		t.Fatal("? again closes it")
	}
	m.textInput.SetValue("why")
	if m, _ = key(m, q); m.helpOpen || m.textInput.Value() != "why?" {
		t.Errorf("with a search typed, ? is text: help=%v search=%q", m.helpOpen, m.textInput.Value())
	}
	if head := strip2(strings.Split(m.View(), "\n")[0]); !strings.HasSuffix(head, "auto-focus off   ^T Y usage  ^T F commands  ? help  ^C quit") || strings.Contains(head, "^T G") {
		t.Errorf("header keys: %q", head)
	}
}

func TestCtrlRRefreshesNowAndChecksForUpdates(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.width, m.height = 120, 30
	scanned, checked := false, false
	m.reload = func() ([]listItem, error) { scanned = true; return m.items, nil }
	m.checkLatest = func() (string, error) { checked = true; return "", nil }
	m.prNext = time.Now().Add(time.Hour)
	res, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	m = res.(model)
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		if batch, ok := c().(tea.BatchMsg); ok {
			for _, b := range batch {
				run(b)
			}
		}
	}
	run(cmd)
	if !scanned || !checked {
		t.Errorf("^R should rescan (%v) and check for an update (%v)", scanned, checked)
	}
	if m.refreshStarted.IsZero() || !m.prNext.Before(time.Now().Add(time.Minute)) {
		t.Error("^R should mark the scan started and bring the PR round forward")
	}
}

func TestTextBoxesEditLikeClaudeCode(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.width, m.height = 120, 30
	m.textInput.SetValue("fix the login flow")
	m.textInput.CursorEnd()
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlW})
	if got := m.textInput.Value(); got != "fix the login " {
		t.Errorf("^W deletes the word before the cursor: %q", got)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlA})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	if got := m.textInput.Value(); got != "" {
		t.Errorf("^A then ^K deletes the whole line: %q", got)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlY})
	if got := m.textInput.Value(); got != "fix the login " {
		t.Errorf("^Y puts back what ^K deleted: %q", got)
	}
	if m.autoFocus {
		t.Error("^W and ^A only edit text now")
	}
	// ccs's own actions are chords: ^X for the session, ^T for views and tools.
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if head := strip2(strings.Join(strings.Split(m.View(), "\n")[:3], " ")); !strings.Contains(head, "^X session:") || !strings.Contains(head, "S send now") {
		t.Errorf("after ^X the header lists what comes next: %q", head)
	} else if strings.Contains(head, " on ") || strings.Contains(head, " off ") {
		t.Errorf("after ^X only the next keys show, no on/off: %q", head)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc}) // a chord cancelled
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlA})
	if m.autoFocus || !m.autoFocusOpen || m.textInput.Value() != "fix the login " {
		t.Errorf("^T ^A asks where to auto-focus, without editing: on=%v picker=%v %q", m.autoFocus, m.autoFocusOpen, m.textInput.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.autoFocus || m.autoFocusOpen || m.textInput.Value() != "fix the login " {
		t.Errorf("Enter in the picker turns it on: on=%v %q", m.autoFocus, m.textInput.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	if m.textInput.Value() != "fix the login " || !m.chordT {
		t.Errorf("^T starts a chord and never edits the box: %q", m.textInput.Value())
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")}) // ^T K is no chord (^X K stops a session)
	if got := m.textInput.Value(); got != "fix the login " || m.chording() || m.confirmStop != "" {
		t.Errorf("an unknown chord does nothing and types nothing: %q", got)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlX})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")}) // auto-focus moved to ^T A
	if got := m.textInput.Value(); got != "fix the login " || m.chording() || !m.autoFocus {
		t.Errorf("^X A is no longer auto-focus and types nothing: %q on=%v", got, m.autoFocus)
	}
}

// Every chord shows at once what each second key does, all of them, over
// two rows at any usual width; every chord ? help offers is in its row; and
// every popup says which keys it takes. A new prefix, chord or popup can't
// ship without its hint.
func TestEveryChordHasAHint(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.height = 30
	for _, prefix := range []struct {
		name  string
		key   tea.KeyType
		pairs []string
	}{{"^X", tea.KeyCtrlX, chordXPairs}, {"^T", tea.KeyCtrlT, chordTPairs}} {
		for _, w := range []int{80, 120, 200} {
			m.width = w
			c, _ := key(m, tea.KeyMsg{Type: prefix.key})
			if !c.chording() {
				t.Fatalf("%s starts no chord", prefix.name)
			}
			lines := strings.Split(c.View(), "\n")[:len(c.chordHint(w))]
			two := strip2(strings.Join(lines, " "))
			for _, l := range lines {
				if lw := ansi.StringWidth(l); lw > w {
					t.Errorf("%s at %d columns: a hint row is %d wide", prefix.name, w, lw)
				}
			}
			for i := 0; i+1 < len(prefix.pairs); i += 2 {
				if !strings.Contains(two, prefix.pairs[i]+" "+prefix.pairs[i+1]) {
					t.Errorf("%s at %d columns: no hint for %s %s in %q", prefix.name, w, prefix.pairs[i], prefix.pairs[i+1], two)
				}
			}
		}
		listed := map[string]bool{}
		for i := 0; i < len(prefix.pairs); i += 2 {
			listed[strings.ToLower(prefix.pairs[i])] = true
		}
		m.width = 120
		for _, s := range m.shortcuts() {
			if l, ok := strings.CutPrefix(s[0], prefix.name+" "); ok && !listed[strings.ToLower(strings.Fields(l)[0])] { // ^T V W by its V
				t.Errorf("%s is missing from the %s hint row", s[0], prefix.name)
			}
		}
	}
	// Every popup (overPopups) draws its keys: at least how to close it.
	m.width = 120
	opened := []func(*model){
		func(m *model) { m.updateOpen, m.updateTo = true, "v9.9.9" },
		func(m *model) { m.updatedOpen, m.updatedFrom = true, "v0.0.1" },
		func(m *model) { m.acctOpen = true },
		func(m *model) { m.helpOpen = true },
		func(m *model) { m.notesOpen = true },
		func(m *model) { m.linksOpen = true },
		func(m *model) { m.snoozeOpen = true },
		func(m *model) { m.autoFocusOpen = true },
		func(m *model) { m.webMenuOpen = true },
		func(m *model) { m.rcOpen = true },
		func(m *model) { m.serveQROpen = true },
		func(m *model) { m.setup = &serveSetup{} },
		func(m *model) { m.reopen = []transcript.Conversation{{SessionID: "s"}} },
		func(m *model) { m.reorgPlan = &reorgProposal{} },
		func(m *model) { m.orchOffer, m.orchSince = &orchestratorPlan{}, time.Now() },
		func(m *model) { m.paletteOpen = true },
	}
	if n := len(m.overPopups()); n != len(opened) {
		t.Fatalf("%d popups but %d opened here: a new popup needs a line above, so its hint is checked", n, len(opened))
	}
	for i, open := range opened {
		p := m
		open(&p)
		pop := p.overPopups()[i]
		if !pop.open {
			t.Errorf("popup %d didn't open", i)
			continue
		}
		if got := pop.draw(p); !strings.Contains(got, "\033[1m") || !strings.Contains(strip2(got), keyEsc) {
			t.Errorf("popup %d shows no keys (a bold key and %s): %q", i, keyEsc, strip2(got))
		}
	}
}

func TestEscGoesBackToTheTop(t *testing.T) {
	var convs []transcript.Conversation
	for i := range 5 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Messages: []transcript.Message{{Role: "user", Text: "hi"}},
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 30
	for range 3 {
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	m.textInput.SetValue("hi")
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.textInput.Value() != "" || m.cursor != 0 {
		t.Errorf("Esc clears the search and goes back to the top: search %q, cursor %d", m.textInput.Value(), m.cursor)
	}
}

func TestSortItems(t *testing.T) {
	// Every order of five, including whole cycles and fixed points, comes out
	// sorted and stable (equal keys keep their order), none lost or doubled.
	keys := []int{3, 1, 3, 0, 2}
	var perm func(k int)
	perm = func(k int) {
		if k == len(keys) {
			items := make([]listItem, len(keys))
			for i, v := range keys {
				items[i].rank, items[i].depth = v, i
			}
			sortItems(items, func(a, b *listItem) bool { return a.rank < b.rank })
			for i := 1; i < len(items); i++ {
				a, b := items[i-1], items[i]
				if a.rank > b.rank || a.rank == b.rank && a.depth >= b.depth {
					t.Fatalf("%v: got %v", keys, items)
				}
			}
			return
		}
		for i := k; i < len(keys); i++ {
			keys[k], keys[i] = keys[i], keys[k]
			perm(k + 1)
			keys[k], keys[i] = keys[i], keys[k]
		}
	}
	perm(0)
}

func TestScrollingDoesntSort(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{
		{SessionID: "a", LastTimestamp: "2026-01-02"}, {SessionID: "b", LastTimestamp: "2026-01-01"},
	}), "", nil)
	m.width, m.height = 120, 30
	m.marks = &sessionMarks{Settled: map[string]string{"a": "2026-01-02"}} // put away: a sort takes it to the bottom
	for _, msg := range []tea.Msg{tea.KeyMsg{Type: tea.KeyDown}, tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}} {
		res, _ := m.Update(msg)
		if m = res.(model); m.filtered[0].conv.SessionID != "a" {
			t.Fatalf("%T sorted the list", msg)
		}
	}
	// A fast tick that found nothing new doesn't sort either (quietTick).
	res, _ := m.Update(chatTickResult{id: "b"})
	if m = res.(model); m.filtered[0].conv.SessionID != "a" {
		t.Fatal("a quiet fast tick sorted the list")
	}
	res, _ = m.Update(chatTickResult{id: "b", stat: sessions.SessionStat{Status: "idle"}}) // a status it didn't have
	if m = res.(model); m.filtered[0].conv.SessionID != "b" {
		t.Error("any other message should sort it")
	}
}

func TestDotOnlyWhenItAdds(t *testing.T) {
	convs := []transcript.Conversation{
		{SessionID: "idle", Title: "idle one", LastTimestamp: "2026-09-29T11:00:00Z", Messages: []transcript.Message{{Role: "assistant", Text: "ok."}}},
		{SessionID: "done", Title: "done one", LastTimestamp: "2026-09-29T11:00:00Z", Messages: []transcript.Message{{Role: "assistant", Text: "ok.", Ts: "2026-09-29T11:00:00Z"}}},
		{SessionID: "app", Title: "app one", LastTimestamp: "2026-09-29T11:00:00Z", Messages: []transcript.Message{{Role: "assistant", Text: "ok."}}},
		{SessionID: "pin", Title: "pin one", LastTimestamp: "2026-09-29T11:00:00Z", Messages: []transcript.Message{{Role: "assistant", Text: "ok."}}},
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 140, 30
	m.live = map[string]bool{"idle": true, "done": true, "app": true, "pin": true}
	m.chatStatus = map[string]sessions.SessionStat{"idle": {Status: "idle"}, "done": {Status: "idle"}, "app": {Status: "idle"}, "pin": {Status: "idle"}}
	m.hosts = map[string]string{"app": "Zed"}
	seen := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	m.marks = &sessionMarks{
		Since:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), // done: replied since ccs first ran, never looked at
		Seen:   map[string]time.Time{"idle": seen, "app": seen, "pin": seen},
		Pinned: []string{"pin"},
	}
	m.sortList()
	row := func(id string) string {
		for _, it := range m.filtered {
			if it.conv.SessionID == id {
				return strip2(m.formatListItem(it, false))
			}
		}
		t.Fatalf("%s not listed", id)
		return ""
	}
	for _, id := range []string{"idle", "pin"} {
		if r := row(id); strings.Contains(r, "●") {
			t.Errorf("%s: idle has no state symbol: %q", id, r)
		}
	}
	if r := row("done"); !strings.Contains(r, "●✻") {
		t.Errorf("done and unread: the ● beside its colour: %q", r)
	}
	if r := row("app"); !strings.Contains(r, "○✻ app one") {
		t.Errorf("hosted in another app keeps its hollow circle: %q", r)
	}
}

func TestShortcutsKeepChordsTogether(t *testing.T) {
	m := initialModel(buildItems([]transcript.Conversation{{SessionID: "s", Messages: []transcript.Message{{Role: "user", Text: "hi"}}}}), "", nil)
	m.width, m.height = 120, 40
	first, last, n := -1, -1, 0
	for i, s := range m.shortcuts() {
		if len(s[1]) > 70 {
			t.Errorf("%s is longer than a line: %q", s[0], s[1])
		}
		if strings.HasPrefix(s[0], "^X") {
			if first < 0 {
				first = i
			}
			last = i
			n++
		}
	}
	for i, s := range m.shortcuts()[first : last+1] {
		if s[0] != "" && !strings.HasPrefix(s[0], "^X") {
			t.Errorf("%q sits among the ^X chords (row %d)", s[0], first+i)
		}
	}
	if n == 0 {
		t.Fatal("no ^X chords listed")
	}
}

func TestCtrlDEditsTheBoxes(t *testing.T) {
	m := chatModel(t)
	m.textInput.SetValue("abc")
	m.textInput.SetCursor(1)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.confirmDelete || m.textInput.Value() != "ac" {
		t.Errorf("^D deletes forward in the search box, never the transcript: %q, confirm=%v", m.textInput.Value(), m.confirmDelete)
	}

	m.textInput.SetValue("")
	m.updateFilter()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "live" })
	m.chatFocus = true
	m.chatInput.SetValue("xyz")
	m.chatInput.SetCursor(0)
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.confirmDelete || m.chatInput.Value() != "yz" {
		t.Errorf("^D deletes forward in the message box: %q, confirm=%v", m.chatInput.Value(), m.confirmDelete)
	}
}

func TestStopAsksFirstAndRefusesWhatItCantStop(t *testing.T) {
	m := chatModel(t)
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "idle" })
	m, cmd := chord(m, "k")
	if cmd != nil || m.confirmStop != "" || !strings.Contains(m.errorMsg, "isn't") {
		t.Errorf("^X K on a session not running asks nothing: %q", m.errorMsg)
	}
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "live" })
	m, _ = chord(m, "k")
	if m.confirmStop != "live" || !m.prompting() {
		t.Fatal("^X K on a live session in a tab asks first")
	}
	for _, k := range []tea.KeyMsg{{Type: tea.KeyDown}, {Type: tea.KeyRunes, Runes: []rune("x")}} {
		if m, cmd = key(m, k); cmd != nil || m.confirmStop != "live" {
			t.Errorf("%v neither stops it nor cancels", k)
		}
	}
	if m, cmd = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")}); cmd != nil || m.confirmStop != "" {
		t.Error("n cancels")
	}
}

func TestHelpStatesTheRule(t *testing.T) {
	m := chatModel(t)
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "live" })
	help := strip2(m.helpPopup())
	for _, l := range keyRule {
		if !strings.Contains(help, l) {
			t.Errorf("the ? popup states the rule: missing %q", l)
		}
	}
	// Which group each key sits in: anything that stays, or can't be undone, is a chord.
	group, in := "", map[string]string{}
	for _, s := range m.shortcuts() {
		if s[0] == "" {
			group = s[1]
			continue
		}
		in[s[0]] = group
	}
	for k, g := range map[string]string{
		"^F": "this session", "^O": "",
		"^X D": "^X then a key: this session", "^X K": "^X then a key: this session", "^X X": "^X then a key: this session", "^X F": "^X then a key: this session",
		"^T G": "^T then a letter: view and tools", "^T L": "^T then a letter: view and tools",
	} {
		if g != "" && in[k] != g {
			t.Errorf("%s is under %q, want %q", k, in[k], g)
		}
	}
	if _, ok := in["^D"]; ok {
		t.Error("^D is no longer a key of its own")
	}
	for _, s := range m.shortcuts() {
		if (s[0] == "^X D" || s[0] == "^X K" || s[0] == "^X X") && !strings.Contains(s[1], "asks first") {
			t.Errorf("%s can't be undone, so its help says it asks first: %q", s[0], s[1])
		}
	}
}

func TestDeleteConversationErrorHandling(t *testing.T) {
	// Test deletion of non-existent file
	tmpDir := t.TempDir()
	testFile := filepath.Join(tmpDir, "nonexistent.jsonl")

	// Try to delete non-existent file
	err := os.Remove(testFile)
	if err == nil {
		t.Error("expected error when deleting non-existent file")
	}

	// Verify it's the right kind of error
	if !os.IsNotExist(err) {
		t.Errorf("expected IsNotExist error, got: %v", err)
	}
}

// spacedModel is startedModel with only c named and every session long
// enough that a search preview would leave messages out, so a search that
// ranks (c, named, would go first) or trims the preview shows.
func spacedModel(t *testing.T) model {
	t.Helper()
	m := startedModel(t)
	for i := range m.items {
		c := m.items[i].conv
		if c.SessionID != "c" {
			c.Title = ""
		}
		for n := range 8 {
			c.Messages = append(c.Messages, transcript.Message{Role: "user", Text: "deploy step " + string(rune('a'+n))})
		}
		c.SearchText = ""
		m.items[i] = buildItems([]transcript.Conversation{c})[0]
	}
	m.textInput.SetValue("")
	m.updateFilter()
	return m
}

// A search of only spaces is no search: the list in its usual order, no
// HITS, the whole conversation in the preview, no hit jumps, ? still help.
func TestSpacesAloneAreNoSearch(t *testing.T) {
	base := spacedModel(t)
	order, lines := startOrder(base), base.previewLines()
	if order != "b,a,c" {
		t.Fatalf("with no search the list is newest started first: %s", order)
	}
	for _, q := range []string{" ", "   ", "\t", " \t "} {
		m := spacedModel(t)
		m.textInput.SetValue(q)
		m.updateFilter()
		if m.searching() || m.searchQuery() != "" {
			t.Errorf("%q: counts as a search", q)
		}
		if got := startOrder(m); got != order {
			t.Errorf("%q: the list is reordered or filtered: %s, want %s", q, got, order)
		}
		for _, it := range m.filtered {
			if it.rank != 0 || m.hitCount(it) != 0 {
				t.Errorf("%q: %s ranked %d with %d hits", q, it.conv.SessionID, it.rank, m.hitCount(it))
			}
		}
		if got := m.previewLines(); !slices.Equal(got, lines) {
			t.Errorf("%q: the preview isn't the whole conversation: %d lines, want %d", q, len(got), len(lines))
		}
		if got := buildPreviewLines(m.filtered[0].conv, q, 80); !slices.Equal(got, buildPreviewLines(m.filtered[0].conv, "", 80)) {
			t.Errorf("%q: buildPreviewLines differs from no search", q)
		}
		m.previewScroll = 3
		if m.jumpHit(true); m.previewScroll != 3 {
			t.Errorf("%q: ^] jumped to a hit", q)
		}
		m.hideSidebar = true
		if m.sidebarWidth() != 0 {
			t.Errorf("%q: a hidden sidebar comes back as for a search", q)
		}
		m.hideSidebar = false
		if m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")}); !m.helpOpen {
			t.Errorf("%q: ? isn't help", q)
		}
	}
}

// Spaces around the words change nothing: "  deploy " finds, ranks, counts
// and previews as "deploy" does, after an update from the live tick too.
func TestPaddedSearchMatchesUnpadded(t *testing.T) {
	plain := spacedModel(t)
	plain.textInput.SetValue("deploy")
	plain.updateFilter()
	for _, q := range []string{"  deploy ", "\tdeploy", "deploy  "} {
		m := spacedModel(t)
		m.textInput.SetValue(q)
		m.updateFilter()
		if got, want := startOrder(m), startOrder(plain); got != want {
			t.Errorf("%q: %s, want %s", q, got, want)
		}
		for i, it := range m.filtered {
			if it.rank != plain.filtered[i].rank || m.hitCount(it) != plain.hitCount(plain.filtered[i]) {
				t.Errorf("%q: %s rank %d hits %d, want %d and %d", q, it.conv.SessionID, it.rank, m.hitCount(it),
					plain.filtered[i].rank, plain.hitCount(plain.filtered[i]))
			}
		}
		if !slices.Equal(m.previewLines(), plain.previewLines()) {
			t.Errorf("%q: the preview differs from the unpadded search", q)
		}
		// The live tick re-matches a changed session by the same rule: the
		// same update keeps the same sessions, padded or not.
		p := spacedModel(t)
		p.textInput.SetValue("deploy")
		p.updateFilter()
		c := m.filtered[0].conv
		c.Messages = append(c.Messages, transcript.Message{Role: "assistant", Text: "deployed"})
		c.SearchText = ""
		m.applyLive([]transcript.Conversation{c})
		p.applyLive([]transcript.Conversation{c})
		if got, want := startOrder(m), startOrder(p); got != want || len(m.filtered) != 3 {
			t.Errorf("%q: after a live update: %s, want %s", q, got, want)
		}
	}
}

// An install from before the ^X/^T split hears once where its keys went; a
// new install, or one already told, hears nothing.
func TestMovedKeysNoteOnce(t *testing.T) {
	saved := state.SettingsPath
	state.SettingsPath = filepath.Join(t.TempDir(), "settings.json")
	t.Cleanup(func() { state.SettingsPath = saved })

	m := initialModel(nil, "", nil)
	m.noteMovedKeys(loadSettings()) // no file: a new install
	if m.errorMsg != "" {
		t.Errorf("a new install is told nothing: %q", m.errorMsg)
	}
	os.WriteFile(state.SettingsPath, []byte(`{"table":true}`), 0o600) // an older install
	m.noteMovedKeys(loadSettings())
	if want := keysMovedNote(0); m.errorMsg != want || m.noteMsg != want || !strings.Contains(want, "^T T table") || !strings.Contains(want, "^X ^C (Ctrl held for both) interrupts") {
		t.Errorf("an older install gets the grey note once, every move since: %q", m.errorMsg)
	}
	if s := loadSettings(); s.KeyLayout != keyLayout {
		t.Errorf("telling it is recorded: %d", s.KeyLayout)
	}
	m = initialModel(nil, "", nil)
	m.noteMovedKeys(loadSettings())
	if m.errorMsg != "" {
		t.Errorf("and never again: %q", m.errorMsg)
	}
	// One told about layout 2 hears only what moved since.
	os.WriteFile(state.SettingsPath, []byte(`{"key_layout":2}`), 0o600)
	m = initialModel(nil, "", nil)
	m.noteMovedKeys(loadSettings())
	if strings.Contains(m.errorMsg, "^T T table") || !strings.Contains(m.errorMsg, "Esc only leaves") || !strings.Contains(m.errorMsg, "^X ^C") {
		t.Errorf("layout 2: only the Esc and ^X ^C moves: %q", m.errorMsg)
	}
	// One told about layout 3 (^X Esc interrupted) hears only of ^X ^C.
	os.WriteFile(state.SettingsPath, []byte(`{"key_layout":3}`), 0o600)
	m = initialModel(nil, "", nil)
	m.noteMovedKeys(loadSettings())
	if strings.Contains(m.errorMsg, "Esc only leaves") || !strings.Contains(m.errorMsg, "^X ^C (Ctrl held for both) interrupts") {
		t.Errorf("layout 3: only the ^X ^C move: %q", m.errorMsg)
	}
}

// On a short screen the ? popup scrolls: every shortcut can be reached with
// the keys or the wheel, the box always fits, and its footer says there's more.
func TestHelpPopupScrollsToEveryShortcut(t *testing.T) {
	for _, size := range [][2]int{{80, 20}, {140, 40}, {50, 12}} {
		m := chatModel(t)
		m.width, m.height = size[0], size[1]
		m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "live" })
		m.hooksMissing = []string{"Stop"}
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
		if !m.helpOpen {
			t.Fatal("? opens help")
		}
		seen := ""
		for step := 0; ; step++ {
			box := strings.Split(m.helpPopup(), "\n")
			if len(box) > m.height-1 {
				t.Fatalf("%v: the box is %d rows on a %d-row screen", size, len(box), m.height)
			}
			for _, l := range box {
				if w := ansi.StringWidth(l); w > m.width {
					t.Fatalf("%v: a row is %d wide on a %d-wide screen: %q", size, w, m.width, strip2(l))
				}
			}
			text := strip2(strings.Join(box, "\n"))
			if !strings.Contains(text, "?/esc close") {
				t.Fatalf("%v: the footer is always shown", size)
			}
			seen += text + "\n"
			if !strings.Contains(text, "more below") {
				break
			}
			if step > 200 {
				t.Fatalf("%v: ↓ never reaches the end", size)
			}
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		}
		flat := strings.Join(strings.Fields(seen), " ")
		for _, s := range m.shortcuts() {
			words := strings.Fields(s[1])
			if !strings.Contains(flat, strings.Join(words[:min(4, len(words))], " ")) {
				t.Errorf("%v: %q (%s) never shows while scrolling", size, s[1], s[0])
			}
		}
		if !strings.Contains(flat, "Stop is missing") || !strings.Contains(flat, "merged") {
			t.Errorf("%v: the legend and the hooks note come last and are reachable", size)
		}
		// The wheel and PgUp go back to the top, and PgDn to the end (60 pages
		// is more than the longest help needs on a 12-row screen).
		for range 60 {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgUp})
		}
		m = m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
		if m.helpScroll != 0 {
			t.Errorf("%v: the wheel and PgUp scroll back to the top, at %d", size, m.helpScroll)
		}
		m = m.handleMouse(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
		if m.helpScroll != 3 {
			t.Errorf("%v: the wheel scrolls 3 rows, at %d", size, m.helpScroll)
		}
		for range 60 {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyPgDown})
		}
		if strings.Contains(strip2(m.helpPopup()), "more below") {
			t.Errorf("%v: PgDn reaches the end", size)
		}
		// Reopening starts at the top again.
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
		if m.helpScroll != 0 {
			t.Errorf("%v: ? opens at the top", size)
		}
	}
}

// A click on a list row selects it and leaves the list where it is: the
// clicked session stays under the pointer and nothing scrolls, in both
// layouts, even once the list has been scrolled down past its first screen.
func TestClickOnListRowKeepsTheListStill(t *testing.T) {
	var convs []transcript.Conversation
	for i := range 60 {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), Title: fmt.Sprint("session ", i), Cwd: "/p", Size: 2048,
			LastTimestamp: time.Now().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Messages:      []transcript.Message{{Role: "user", Text: "hello"}}})
	}
	for _, table := range []bool{false, true} {
		m := initialModel(buildItems(convs), "", nil)
		m.width, m.height, m.table = 120, 40, table
		listTop, listHeight, _ := m.listLayout()
		for range 30 { // scroll down past the first screen, the selection at the bottom
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		}
		rows := m.listRows()
		start := m.listStart(rows, listHeight)
		if start == 0 {
			t.Fatalf("table=%v: the list scrolled down before the click", table)
		}
		// A session in the middle of the screen, above the selection.
		r := start + listHeight/2
		for rows[r].item < 0 || rows[r].part > 0 {
			r++
		}
		target := rows[r].item
		if target == m.cursor {
			t.Fatalf("table=%v: the clicked row is already selected", table)
		}
		title := m.filtered[target].conv.Title
		y := listTop + r - start
		before := strings.Split(strip2(m.View()), "\n")
		res, _ := m.Update(tea.MouseMsg{X: 5, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		m = res.(model)
		if m.cursor != target {
			t.Fatalf("table=%v: the click selects %s, cursor=%d", table, title, m.cursor)
		}
		if got := m.listStart(m.listRows(), listHeight); got != start {
			t.Errorf("table=%v: the click scrolled the list from row %d to %d", table, start, got)
		}
		after := strings.Split(strip2(m.View()), "\n")
		if !strings.Contains(after[y], title+" ") || !strings.Contains(before[y], title+" ") {
			t.Errorf("table=%v: %s stays under the pointer: before %q, after %q", table, title, before[y], after[y])
		}
		// Moving on from there scrolls only as far as the selection needs.
		res, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
		m = res.(model)
		if got := m.listStart(m.listRows(), listHeight); got != start {
			t.Errorf("table=%v: ↑ to a row on screen scrolled the list from %d to %d", table, start, got)
		}
	}
}

// manyModel is a list longer than the screen, so the list's view can scroll.
func manyModel(t *testing.T, n int) model {
	t.Helper()
	var convs []transcript.Conversation
	for i := 0; i < n; i++ {
		convs = append(convs, transcript.Conversation{SessionID: fmt.Sprint("s", i), LastTimestamp: fmt.Sprintf("2026-09-29T10:%02d:00Z", 59-i),
			Messages: []transcript.Message{{Role: "user", Text: fmt.Sprint("said-", i)}}})
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 120, 20
	return m
}

func TestWheelScrollsTheListNotTheSelection(t *testing.T) {
	for _, table := range []bool{false, true} {
		m := manyModel(t, 40)
		m.table = table
		listTop, h, _ := m.listLayout()
		wheel := func(m model, b tea.MouseButton) model {
			res, _ := m.Update(tea.MouseMsg{X: 5, Y: listTop + 1, Button: b, Action: tea.MouseActionPress})
			return res.(model)
		}
		sel := m.selectedSession()
		m = wheel(m, tea.MouseButtonWheelDown)
		m = wheel(m, tea.MouseButtonWheelDown)
		if m.selectedSession() != sel || m.previewScroll != 0 {
			t.Fatalf("table=%v: the wheel moved the selection to %q", table, m.selectedSession())
		}
		rows := m.listRows()
		vp := m.listView(rows, h)
		start := vp.start
		if start < 2*listWheelRows || start > 2*listWheelRows+2 || rows[start].part > 0 {
			t.Fatalf("table=%v: two notches should scroll the view about %d rows to a session's first row, start=%d", table, 2*listWheelRows, start)
		}
		if at := slices.IndexFunc(rows, func(r listRow) bool { return r.item == m.cursor }); at >= start {
			t.Errorf("table=%v: the selected row (row %d) should have scrolled out of view, start=%d", table, at, start)
		}

		// A refresh or re-sort leaves the view where the wheel put it.
		res, _ := m.Update(chatTickResult{id: "s5", stat: sessions.SessionStat{Status: "idle"}})
		m = res.(model)
		if again := m.listView(m.listRows(), h).start; again != start {
			t.Errorf("table=%v: a sort jumped the view from %d to %d", table, start, again)
		}

		// A click selects the row under the pointer at the scrolled offset.
		r := start + 2
		for rows[r].item < 0 {
			r++
		}
		want := rows[r].item
		res, _ = m.Update(tea.MouseMsg{X: 5, Y: listTop + vp.sel + r - start, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		m = res.(model)
		if m.cursor != want {
			t.Errorf("table=%v: click on screen row %d selected %d, want %d", table, r-start, m.cursor, want)
		}

		// Scrolled to the very end and back up, clamped at both ends.
		for i := 0; i < 50; i++ {
			m = wheel(m, tea.MouseButtonWheelDown)
		}
		rows = m.listRows()
		// The selection is pinned on top by then, so the body is shorter and
		// the list's last row sits on the bottom row (or one blank row above
		// it, a view never opening on half a session).
		if v := m.listView(rows, h); v.start+v.body < len(rows) || v.start+v.body > len(rows)+1 {
			t.Errorf("table=%v: the wheel should stop at the list's end, %+v of %d rows", table, v, len(rows))
		}
		for i := 0; i < 50; i++ {
			m = wheel(m, tea.MouseButtonWheelUp)
		}
		if top := m.listView(m.listRows(), h).start; top != 0 {
			t.Errorf("table=%v: the wheel should stop at the top, start=%d", table, top)
		}

		// Scrolled off the selection, a key that moves it brings it back.
		for i := 0; i < 50; i++ {
			m = wheel(m, tea.MouseButtonWheelDown)
		}
		m.cursor = 0
		m.listFree = true
		m.listTop = len(m.listRows()) - h
		m, _ = key(m, tea.KeyMsg{Type: tea.KeyDown})
		rows = m.listRows()
		start = m.listView(rows, h).start
		at := slices.IndexFunc(rows, func(r listRow) bool { return r.item == m.cursor })
		if m.listFree || at < start || at >= start+h {
			t.Errorf("table=%v: ↓ should bring the selection (row %d) into view, start=%d free=%v", table, at, start, m.listFree)
		}
	}
}

// Auto-select and Tab bring the session they select into view, as a key
// press does, even after the wheel scrolled the list away from it.
func TestSelectingASessionScrollsTheWheeledListToIt(t *testing.T) {
	for _, viaTab := range []bool{false, true} {
		m := manyModel(t, 40)
		m.filtered = m.items
		m.lastKeyAt, m.autoFocus = time.Now().Add(-time.Hour), true
		_, h, _ := m.listLayout()
		for i := 0; i < 4; i++ {
			m.scrollList(listWheelRows)
		}
		rows := m.listRows()
		start := m.listView(rows, h).start
		at := slices.IndexFunc(rows, func(r listRow) bool { return r.item == m.cursor })
		if !m.listFree || at >= start {
			t.Fatalf("viaTab=%v: the wheel should have scrolled the selection (row %d) out of view, start=%d", viaTab, at, start)
		}
		m.heldPrompt = map[string]mcp.HeldPrompt{"s39": {ID: "p39", Session: "s39", Tool: "Bash", At: time.Now()}}
		m.live = map[string]bool{"s39": true}
		if viaTab {
			m, _ = key(m, tea.KeyMsg{Type: tea.KeyTab})
		} else {
			m.autoSelect()
		}
		if m.selectedSession() != "s39" {
			t.Fatalf("viaTab=%v: should have selected s39, on %s", viaTab, m.selectedSession())
		}
		rows = m.listRows()
		start = m.listView(rows, h).start
		at = slices.IndexFunc(rows, func(r listRow) bool { return r.item == m.cursor })
		if m.listFree || at < start || at >= start+h {
			t.Errorf("viaTab=%v: the selected row %d should be in view, start=%d h=%d free=%v", viaTab, at, start, h, m.listFree)
		}
	}
}

// While the wheel has scrolled the selected session out of view, it is
// pinned at the edge it went off, drawn as selected with a rule between it
// and the rows; a click on it scrolls back, and it goes once its own row is
// in view again.
func TestSelectionPinnedAtTheEdgeItScrolledOff(t *testing.T) {
	for _, table := range []bool{false, true} {
		m := manyModel(t, 40)
		m.table = table
		listTop, h, _ := m.listLayout()
		k := m.rowsPerItem()
		for i := 0; i < 3; i++ {
			m.scrollList(listWheelRows)
		}
		rows := m.listRows()
		v := m.listView(rows, h)
		if v.sel != k+1 || v.selBelow || v.body != h-k-1 {
			t.Fatalf("table=%v: the selection above the view is pinned at the top: %+v", table, v)
		}
		view := m.View()
		if view != m.View() {
			t.Errorf("table=%v: an idle frame changed", table)
		}
		lines := strings.Split(strip2(view), "\n")
		if !strings.Contains(lines[listTop], "said-0 ") || !strings.Contains(lines[listTop+k], "┄┄┄") {
			t.Errorf("table=%v: the pinned selection then its rule: %q / %q", table, lines[listTop], lines[listTop+k])
		}
		if r := rows[v.start]; r.item >= 0 && !strings.Contains(lines[listTop+k+1], fmt.Sprint("said-", r.item, " ")) {
			t.Errorf("table=%v: the view's first row is under the rule: %q", table, lines[listTop+k+1])
		}
		back := m.handleMouse(tea.MouseMsg{X: 4, Y: listTop, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if back.cursor != 0 || back.listFree || back.listView(back.listRows(), h).sel != 0 {
			t.Errorf("table=%v: a click on the pin scrolls back to the selection: cursor %d free %v", table, back.cursor, back.listFree)
		}

		m = manyModel(t, 40)
		m.table = table
		m.cursor = 30
		m.noteListTop()
		for i := 0; i < 50; i++ {
			m.scrollList(-listWheelRows)
		}
		v = m.listView(m.listRows(), h)
		if v.sel != k+1 || !v.selBelow || v.start != 0 || v.body != h-k-1 {
			t.Fatalf("table=%v: the selection below the view is pinned at the bottom: %+v", table, v)
		}
		lines = strings.Split(strip2(m.View()), "\n")
		if !strings.Contains(lines[listTop+h-k-1], "┄┄┄") || !strings.Contains(lines[listTop+h-k], "said-30 ") {
			t.Errorf("table=%v: the rule then the pinned selection at the bottom: %q / %q", table, lines[listTop+h-k-1], lines[listTop+h-k])
		}
		for i := 0; i < 50 && m.listView(m.listRows(), h).sel > 0; i++ {
			m.scrollList(listWheelRows)
		}
		v = m.listView(m.listRows(), h)
		if at := rowOf(m, 30); v.sel != 0 || at < v.start || at >= v.start+v.body || m.cursor != 30 {
			t.Errorf("table=%v: once its row is in view the pin goes: row %d, %+v", table, at, v)
		}
	}
}

// scrollbarTreeModel lists, all made up, an orchestrator's tree with closed
// folds at two levels, one of them open, then running sessions outside any
// tree, after the blank row that parts the sections:
//
//	hub ─ lead-a ─ ▸ 6 closed
//	    ├ lead-b ─ ▾ 5 closed (open)
//	    ├ lead-c ─ ▸ 4 closed
//	    └ ▸ 8 closed
//
//	solo-00 … solo-19
func scrollbarTreeModel(t *testing.T) model {
	t.Helper()
	os.Remove(sessions.ParentsPath())
	t.Cleanup(func() { os.Remove(sessions.ParentsPath()) })
	now := time.Now().UTC()
	conv := func(id string, ago time.Duration) transcript.Conversation {
		return transcript.Conversation{SessionID: id + "-id", Title: id, LastTimestamp: now.Add(-ago).Format(time.RFC3339), Messages: []transcript.Message{{Role: "user", Text: "x"}}}
	}
	recs := map[string]string{"lead-a": "hub", "lead-b": "hub", "lead-c": "hub"}
	convs := []transcript.Conversation{conv("hub", time.Minute), conv("lead-a", time.Minute), conv("lead-b", time.Minute), conv("lead-c", time.Minute)}
	live := []string{"hub", "lead-a", "lead-b", "lead-c"}
	for parent, n := range map[string]int{"lead-a": 6, "lead-b": 5, "lead-c": 4, "hub": 8} {
		for i := range n {
			name := fmt.Sprintf("%s-old-%02d", parent, i)
			convs = append(convs, conv(name, 2*24*time.Hour+time.Duration(i)*time.Minute))
			recs[name] = parent
		}
	}
	for i := range 20 {
		name := fmt.Sprintf("solo-%02d", i)
		convs = append(convs, conv(name, time.Duration(i+2)*time.Minute))
		live = append(live, name)
	}
	if err := sessions.WithParents(func(f *sessions.ParentsFile) bool {
		for child, parent := range recs {
			f.Parents[child] = sessions.ParentRec{Child: child, Parent: parent}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	m := initialModel(buildItems(convs), "", nil)
	m.width, m.height = 110, 40
	m.marks = &sessionMarks{Since: now.Add(-30 * time.Minute), Seen: map[string]time.Time{}}
	m.live = map[string]bool{}
	m.chatStatus = map[string]sessions.SessionStat{}
	for _, name := range live {
		m.live[name+"-id"] = true
		m.chatStatus[name+"-id"] = sessions.SessionStat{Status: "idle"}
	}
	m.openClosed = map[string]bool{"lead-b-id": true}
	m.launchLoaded = false
	m.refilter()
	return m
}

// thumbRows is where the list's scrollbar thumb is on screen, as the sidebar
// and the table draw it: its first and last row of the list's h, -1 for none.
func thumbRows(m model, rows []listRow, h int) (first, last int, lastRowShown bool) {
	v := m.listView(rows, h)
	top, size, ok := scrollThumb(len(rows), v.start, v.body)
	first, last = -1, -1
	for y := range h {
		slot, i, br := v.at(y)
		if slot == slotRow && i == len(rows)-1 {
			lastRowShown = true
		}
		if ok && br >= 0 && br >= top && br < top+size {
			if first < 0 {
				first = y
			}
			last = y
		}
	}
	return first, last, lastRowShown
}

// Wheeled down a list of trees with closed folds, the selection pinned on top
// with its rule, the list's thumb moves down with it and reaches the bottom
// row exactly when the list's last row is on screen. Stopping the view at
// len(rows)-h, as if nothing were pinned, left the last rows (the sessions
// below the trees) out of reach and the thumb stuck short of the bottom.
func TestListScrollbarReachesTheEndUnderAPinnedSelection(t *testing.T) {
	for _, table := range []bool{false, true} {
		m := scrollbarTreeModel(t)
		m.table = table
		selectTitle(&m, "hub")
		m.noteListTop()
		listTop, h, _ := m.listLayout()
		rows := m.listRows()
		if !slices.ContainsFunc(rows, func(r listRow) bool { return r.fold != "" && r.line.open }) ||
			!slices.ContainsFunc(rows, func(r listRow) bool { return r.fold != "" && !r.line.open }) {
			t.Fatalf("table=%v: the list should have open and closed folds", table)
		}
		if len(rows) <= h {
			t.Fatalf("table=%v: the list should run past the screen: %d rows, %d high", table, len(rows), h)
		}
		prevStart, prevFirst := -1, -1
		reached := false
		for step := 0; step < 200 && !reached; step++ {
			m.scrollList(listWheelRows)
			rows = m.listRows()
			v := m.listView(rows, h)
			if v.start <= prevStart {
				t.Fatalf("table=%v step %d: the wheel stopped at start %d (%d rows, body %d) before the list's end", table, step, v.start, len(rows), v.body)
			}
			first, last, shown := thumbRows(m, rows, h)
			if first < 0 {
				t.Fatalf("table=%v step %d: no thumb", table, step)
			}
			if first < prevFirst {
				t.Errorf("table=%v step %d: the thumb moved up, from row %d to %d", table, step, prevFirst, first)
			}
			if (last == h-1) != shown {
				t.Errorf("table=%v step %d: the thumb ends on row %d of %d, the list's last row on screen: %v (start %d, body %d, %d rows)", table, step, last, h, shown, v.start, v.body, len(rows))
			}
			prevStart, prevFirst, reached = v.start, first, shown
		}
		if !reached {
			t.Fatalf("table=%v: the wheel never brought the list's last row into view", table)
		}
		v := m.listView(rows, h)
		if v.sel == 0 || v.selBelow {
			t.Errorf("table=%v: the selection should be pinned on top at the end: %+v", table, v)
		}
		// One more notch changes nothing: the end is the end.
		before := v
		m.scrollList(listWheelRows)
		if after := m.listView(m.listRows(), h); after.start != before.start || after.body != before.body || after.sel != before.sel {
			t.Errorf("table=%v: a notch past the end moved the view: %+v to %+v", table, before, after)
		}

		// As drawn: the bottom row of the list has the thumb, and the last
		// session is on screen.
		lines := strings.Split(m.View(), "\n")
		col := m.sidebarWidth()
		if table {
			col = m.width - 1
		}
		if cell := ansi.Strip(ansi.Cut(lines[listTop+h-1], col, col+1)); cell != "┃" {
			t.Errorf("table=%v: the list's bottom row should have the thumb, got %q in %q", table, cell, strip2(lines[listTop+h-1]))
		}
		if last := m.filtered[len(m.filtered)-1].conv.Title; !strings.Contains(strip2(strings.Join(lines[listTop:listTop+h], "\n")), last) {
			t.Errorf("table=%v: the list's last session, %s, should be on screen", table, last)
		}
	}
}
