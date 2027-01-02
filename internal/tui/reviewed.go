package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/stats"
)

// Every reply belongs to one file list. A late tick cannot overwrite a
// key press or move a reader looking at another PR.
type fileReviewsMsg struct {
	at      time.Time
	url     string
	files   *prFilesState
	version uint64
	marks   github.FileReviews
	err     error
}

func (m model) fileReviewsCmd() tea.Cmd {
	sc := m.prScr
	if sc == nil || !m.showingDiff() {
		return nil
	}
	st := m.prFiles[sc.sel]
	if st == nil || st.at.IsZero() || st.marking {
		return nil
	}
	before, files := st.marks, st.files
	msg := fileReviewsMsg{at: st.at, url: sc.sel, files: st, version: st.markVersion}
	return func() tea.Msg {
		marks, err := github.LoadFileReviews()
		if err != nil {
			return nil
		}
		for _, f := range files {
			key := github.ReviewKey(msg.url, f.Path)
			if before[key] != marks[key] {
				msg.marks = marks
				return msg
			}
		}
		return nil
	}
}

func (m *model) applyFileReviews(msg fileReviewsMsg) {
	st := m.prFiles[msg.url]
	if st == nil || st != msg.files || st.at != msg.at || st.markVersion != msg.version {
		return
	}
	st.marking = false
	if msg.err != nil && m.prScr != nil && m.prScr.sel == msg.url {
		m.prActNote, m.prActBad = "could not update local review mark", true
		if msg.marks != nil {
			m.prActNote = "review mark changed in another window · try again"
		}
	}
	if msg.err != nil && msg.marks == nil {
		return
	}
	old := st.marks
	st.marks = msg.marks
	st.markVersion++
	sc := m.prScr
	if sc == nil || sc.sel != msg.url {
		return
	}
	m.sel = previewSel{}
	if sc.remaining {
		for _, f := range st.files {
			key := github.ReviewKey(sc.sel, f.Path)
			if old[key] != st.marks[key] {
				sc.diffTop()
				break
			}
		}
	}
}

func (m *model) reviewFile(k string) tea.Cmd {
	sc := m.prScr
	if k == "V" {
		sc.remaining = !sc.remaining
		sc.diffTop()
		m.sel = previewSel{}
		stats.Record("tui.pr_remaining", stats.Key)
		return nil
	}
	st := m.prFiles[sc.sel]
	if st == nil || st.marking || st.busy || st.err != "" || st.at.IsZero() || st.head != m.pageHead(sc.sel) {
		m.prActBad, m.prActNote = true, "wait for the current diff before marking"
		return nil
	}
	m.diffLines(m.prPaneWidth())
	c := sc.diffCache
	i := stopIndex(c.files, sc.diffPosition())
	if i < 0 || i >= len(c.source) {
		return nil
	}
	f := st.files[c.source[i]]
	key, id := github.ReviewKey(sc.sel, f.Path), f.ReviewID()
	if id == "" {
		m.prActBad, m.prActNote = true, "no patch or file ID to mark"
		return nil
	}
	expected := st.marks[key]
	st.marking = true
	st.markVersion++
	msg := fileReviewsMsg{at: st.at, url: sc.sel, files: st, version: st.markVersion}
	stats.Record("tui.pr_reviewed", stats.Key)
	return func() tea.Msg {
		msg.marks, msg.err = github.ToggleFileReview(key, id, expected)
		return msg
	}
}
