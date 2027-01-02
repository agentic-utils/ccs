package tui

import "fmt"

func (m model) runChoice() bool { return m.run != nil && m.run.asking && m.runShown() }

// A terminal redraw clamps revTop and marks the last answer seen. Keep
// the browser's position separate and require the end in the submitted
// frame itself, even when another window has already seen it.
func (m model) webReview() *heldMenu {
	h, _, ok := m.heldDrawn()
	if !ok || m.screenCovers() || len(h.Questions) == 0 {
		return nil
	}
	menu := m.menus[h.ID]
	if menu == nil || menu.step != len(h.Questions) {
		return nil
	}
	return menu
}

func (m model) reviewSuffix(cols, rows int) string {
	if menu := m.webReview(); menu != nil {
		m.paneCols, m.height = cols, rows
		h, _, _ := m.heldDrawn()
		body, _, room, _ := m.heldParts(h)
		return fmt.Sprintf("/review/%d/%d/%d/%d/%d", menu.webRevTop, cols, rows, len(body), room)
	}
	return ""
}

func (m *model) pageReview() func() {
	menu := m.webReview()
	if menu == nil {
		return func() {}
	}
	step, top, seen := menu.step, menu.revTop, menu.revSeen
	menu.revTop, menu.revSeen = menu.webRevTop, false
	m.noteReview()
	return func() {
		if menu.step == step {
			menu.webRevTop = menu.revTop
			menu.revTop, menu.revSeen = top, seen
		}
	}
}

func (m model) webHeldMouse(w webKeyMsg) (model, bool) {
	focus := m.webListFocus()
	if m.needsSession() {
		focus = m.webFocus()
	}
	h, _, ok := m.heldDrawn()
	if !ok || m.prompting() || m.chording() || m.resizing || m.screenCovers() || w.focus != focus || w.size.rows <= 0 || w.size.pane <= 0 || w.after != "" || w.activate != "" {
		return m, false
	}
	height, cols := m.height, m.paneCols
	m.height, m.paneCols = w.size.rows, w.size.pane
	defer m.pageReview()()
	switch w.mouse.Action {
	case "focus":
		m.focusHeldPane(h)
	case "up", "down":
		delta := 3
		if w.mouse.Action == "up" {
			delta = -3
		}
		x := w.mouse.Col
		if sw := m.sidebarWidth(); sw > 0 {
			x += sw + 1
		}
		if m.overPreviewBox(x, m.paneEnd()-m.chatRows()+w.mouse.Line) {
			m.scrollPreview(h, m.menuFor(h), delta)
		} else {
			m.scrollHeld(h, delta)
			m.noteReview()
		}
	default:
		m.height, m.paneCols = height, cols
		return m, false
	}
	m.height, m.paneCols = height, cols
	m.viewGen++
	return m, true
}

type webHeldEvent struct {
	Action    string
	Line, Col int
}
