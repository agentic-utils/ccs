package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	tea "github.com/charmbracelet/bubbletea"
)

// Delay dispatch until after the HTTP request has failed. A matching
// screen alone must never let an abandoned Enter or yes post a review.
func TestWebReviewKeyAfterRequestEnds(t *testing.T) {
	for _, mode := range []string{"enter", "approval", "escape", "timer", "active"} {
		t.Run(mode, func(t *testing.T) {
			stubBoard(t, false)
			stubPage(t)
			stubReview(t, nil)
			m := openBoardKey(t, listModel(t))
			kind, k := "c", "enter"
			if mode == "approval" {
				kind, k = "a", "y"
			}
			if mode == "escape" {
				k = "esc"
			}
			m.prReviewStart(kind)
			m.prScr.review.box.SetValue("unpublished")
			if mode == "approval" {
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			}
			seen := m.webFocus()
			s := testWeb(t)
			original := webSend
			t.Cleanup(func() { webSend = original })
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				body := fmt.Sprintf(`{"keys":[%q],"focus":%q,"reader":"my-page"}`, k, seen)
				r := httptest.NewRequestWithContext(ctx, "POST", "/key?tcols=170&rows=42", strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				captured := make(chan webKeyMsg, 1)
				webSend = func(v tea.Msg) {
					captured <- v.(webKeyMsg)
					if mode != "timer" && mode != "active" {
						cancel()
					}
				}
				finished := make(chan struct{})
				go func() { defer close(finished); s.postKey(w, r) }()
				msg := <-captured
				if mode != "active" {
					<-finished
					if w.Code != http.StatusServiceUnavailable {
						t.Fatalf("request still active: %d", w.Code)
					}
				}
				res, cmd := m.Update(msg)
				after := res.(model)
				if mode == "active" {
					<-finished
					if w.Code != http.StatusNoContent || after.prPosting != boardReady || cmd == nil {
						t.Fatal("blocked current comment")
					}
					return
				}
				if cmd != nil || after.prPosting != "" || after.prScr.review == nil || after.prScr.review.box.Value() != "unpublished" {
					t.Errorf("applied %q after HTTP %d", k, w.Code)
				}
			})
		})
	}
}
