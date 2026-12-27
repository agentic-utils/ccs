package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func reviewWebPress(t *testing.T, m *model, reader, focus, k string, want bool) tea.Cmd {
	t.Helper()
	key, err := parseWebKey(k)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	out, cmd := m.Update(webKeyMsg{key: key, reader: reader, focus: focus, size: webSize{170, 50, 118, 42}, done: done})
	*m = out.(model)
	select {
	case got := <-done:
		if got != want {
			t.Fatalf("key %s accepted = %v, want %v", k, got, want)
		}
	default:
		t.Fatal("key not acknowledged")
	}
	return cmd
}

func TestWebReviewDraftRevisions(t *testing.T) {
	for _, mode := range []string{"enter", "esc", "x", "second reader", "earlier batch", "reopened", "cursor", "undo text", "approval", "filter", "other filter", "filter reopened", "paste"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			posts := stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			start := m.webFocus()
			press := func(reader, seen, k string, want bool) { t.Helper(); reviewWebPress(t, &m, reader, seen, k, want) }
			local := func(k string) {
				t.Helper()
				keyMsg, err := parseWebKey(k)
				if err != nil {
					t.Fatal(err)
				}
				m, _ = key(m, keyMsg)
			}
			if mode == "approval" {
				press("A", start, "a", true)
				local("enter")
				ask := m.webFocus()
				local("n")
				local("enter")
				press("A", ask, "y", false)
				if m.prScr.review == nil || !m.prScr.review.asking || len(*posts) != 0 {
					t.Fatal("accepted a replaced question")
				}
				return
			}
			if mode == "filter" || mode == "filter reopened" {
				press("A", start, "/", true)
				if mode == "filter" {
					local("q")
				} else {
					local("esc")
					local("/")
				}
				want := m.prScr.filter.Value()
				press("A", start, "z", false)
				if m.prScr.filter.Value() != want {
					t.Fatal("changed filter")
				}
				return
			}
			press("A", start, "c", true)
			press("A", start, "a", true)
			seen := m.webFocus()
			stale := "enter"
			switch mode {
			case "second reader":
				press("B", seen, "z", true)
				seen, stale = start, "x"
			case "earlier batch":
				local("z")
				seen, stale = start, "x"
			case "reopened":
				local("esc")
				local("c")
				local("a")
			case "cursor":
				local("left")
				stale = "x"
			case "undo text":
				local("z")
				local("backspace")
			case "other filter":
				local("esc")
				press("A", m.webFocus(), "/", true)
				press("A", seen, "x", false)
				if m.prScr.filter.Value() != "" {
					t.Fatal("old review typed into a filter")
				}
				return
			case "paste":
				m.prScr.review.box.SetValue("pasted")
			default:
				local("z")
				stale = mode
			}
			before := m.prScr.review.box.Value()
			press("A", seen, stale, false)
			if r := m.prScr.review; r == nil || r.box.Value() != before || m.prPosting != "" || len(*posts) > 0 {
				t.Fatal("a stale browser key touched the draft")
			}
		})
	}
}

func TestWebReviewTypingAcrossFrames(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	posts := stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	press := func(seen, k string, want bool) tea.Cmd { t.Helper(); return reviewWebPress(t, &m, "A", seen, k, want) }
	board := m.webFocus()
	press(board, "c", true)
	box := m.webFocus()
	press(board, "a", true)
	midway := m.webFocus()
	press(box, "b", true)
	press(box, "c", true)
	press(midway, "d", true)
	press(midway, "e", true)
	press(midway, "enter", false)
	if r := m.prScr.review; r == nil || r.box.Value() != "abcde" {
		t.Fatal("lost text")
	}
	cmd := press(m.webFocus(), "enter", true)
	if cmd == nil || m.prPosting == "" {
		t.Fatal("fresh enter did not start posting")
	}
	runCmd(t, m, cmd)
	if len(*posts) != 1 || (*posts)[0].Body != "abcde" {
		t.Fatal("wrong post", *posts)
	}
}

func TestWebReviewLongTypingBurst(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	stubReview(t, nil)
	m := openBoardKey(t, listModel(t))
	board := m.webFocus()
	reviewWebPress(t, &m, "reader", board, "c", true)
	drawn := m.webFocus()
	for range 130 {
		reviewWebPress(t, &m, "reader", board, "a", true)
	}
	reviewWebPress(t, &m, "reader", drawn, "b", true)
	if text := m.prScr.review.box.Value(); len(text) != 131 || text[130] != 'b' {
		t.Fatal("dropped the next batch")
	}
	reviewWebPress(t, &m, "reader", drawn, "enter", false)
	reviewWebPress(t, &m, "reader", drawn, "esc", false)
}

func TestWebRapidCorrections(t *testing.T) {
	for _, open := range []string{"c", "/"} {
		for _, test := range []struct {
			name string
			keys []string
			want string
		}{
			{"backspace", []string{"a", "x", "backspace", "b"}, "ab"},
			{"replace", []string{"a", "x", "c", "left", "left", "delete", "b"}, "abc"},
			{"insert", []string{"b", "home", "a", "end", "c"}, "abc"},
			{"question", []string{"a", "?"}, "a?"},
		} {
			t.Run(open+test.name, func(t *testing.T) {
				stubBoard(t, false)
				stubPage(t)
				posts := stubReview(t, nil)
				m := openBoardKey(t, listModel(t))
				start := m.webFocus()
				reviewWebPress(t, &m, "A", start, open, true)
				seen := m.webFocus()
				reviewWebPress(t, &m, "A", start, "backspace", false)
				for _, k := range test.keys {
					reviewWebPress(t, &m, "A", seen, k, true)
				}
				for _, k := range []string{"esc", "enter", "down", "ctrl+g"} {
					reviewWebPress(t, &m, "A", seen, k, false)
				}
				reviewWebPress(t, &m, "B", seen, "backspace", false)
				var text string
				if open == "c" {
					if m.prScr.review == nil || m.prScr.review.asking {
						t.Fatal("editor lost")
					}
					text = m.prScr.review.box.Value()
				} else {
					if !m.prScr.filtering {
						t.Fatal("filter lost")
					}
					text = m.prScr.filter.Value()
				}
				if text != test.want || len(*posts) > 0 || m.prPosting != "" {
					t.Fatalf("got %q instead of %q", text, test.want)
				}
			})
		}
	}
}

func TestWebUndoTargetsTheDisplayedChange(t *testing.T) {
	stubPRAct(t, "CLOSED", nil)
	m, second := twoPRModel(t)
	m = rowTo(t, m, hubPR)
	m, closeFirst := chord(m, "c")
	m = runCmd(t, m, closeFirst)
	m = rowTo(t, m, second)
	shown := m.webFocus()
	m, closeSecond := chord(m, "c")
	if closeSecond == nil || len(m.undos) != 2 || !m.undos[1].busy {
		t.Fatal("second close did not start")
	}
	reviewWebPress(t, &m, "reader", shown, "ctrl+z", false)
	if m.undos[1].wanted || m.undos[0].wanted {
		t.Fatal("queued an undo for an unseen change")
	}
	fresh := m.webFocus()
	reviewWebPress(t, &m, "reader", fresh, "ctrl+z", true)
	if !m.undos[1].wanted {
		t.Fatal("could not undo the displayed close")
	}
	reviewWebPress(t, &m, "reader", fresh, "ctrl+z", false)
	if m.undos[0].wanted || len(m.undos) != 2 {
		t.Fatal("an old second undo reached the earlier PR")
	}
}

func TestWebUndoSameLabel(t *testing.T) {
	m := historyModel(t)
	calls := 0
	change := func(m *model) tea.Cmd { calls++; return nil }
	m.didUndoable("pinned it", change)
	shown := m.webListFocus()
	m.didUndoable("pinned it", change)
	reviewWebPress(t, &m, "reader", shown, "ctrl+z", false)
	if calls != 0 {
		t.Fatal("undid a different pin")
	}
	fresh := m.webListFocus()
	reviewWebPress(t, &m, "reader", fresh, "ctrl+z", true)
	reviewWebPress(t, &m, "reader", fresh, "ctrl+z", false)
	if calls != 1 {
		t.Fatal(calls)
	}
	m, _ = ctrlZ(m)
	if calls != 2 {
		t.Fatal("terminal undo changed")
	}
}
