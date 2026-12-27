package tui

import (
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func writePNG(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
}

func TestPastedImagePaths(t *testing.T) {
	dir := t.TempDir()
	spaced := filepath.Join(dir, "Screenshot 2026 at 17.20.png")
	writePNG(t, spaced)
	home, _ := os.UserHomeDir()
	for in, want := range map[string][]string{
		`/tmp/x/Screenshot\ 2026\ at\ 17.20.png`: {"/tmp/x/Screenshot 2026 at 17.20.png"},
		`'/tmp/a b.PNG'`:                         {"/tmp/a b.PNG"},
		`"/tmp/a b.jpg" /tmp/c.webp`:             {"/tmp/a b.jpg", "/tmp/c.webp"},
		"/tmp/a.png\n/tmp/b.gif\n":               {"/tmp/a.png", "/tmp/b.gif"},
		"file:///tmp/a%20b.png":                  {"/tmp/a b.png"},
		"~/shot.jpeg":                            {filepath.Join(home, "shot.jpeg")},
		spaced:                                   {spaced}, // bare spaces, only when it exists
		"/tmp/gone with spaces.png":              nil,
		"/tmp/notes.txt":                         nil,
		"see /tmp/a.png":                         nil,
		"relative.png":                           nil,
		"fix the bug":                            nil,
		"/tmp/a.png and more":                    nil,
	} {
		if got := pastedImagePaths(in); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestWithImagesAndStrip(t *testing.T) {
	images := []pastedImage{{1, "/p/a.png"}, {2, "/p/b.png"}, {3, "/p/deleted.png"}}
	text := "[Image #1] and [Image #2] and [Image #1] again, [Image #9] is typed"
	wire := withImages(text, images)
	if strings.Contains(wire, "\n") {
		t.Errorf("must stay on one line for typing: %q", wire)
	}
	if !strings.Contains(wire, "[Image #1] /p/a.png, [Image #2] /p/b.png]") || strings.Contains(wire, "deleted") {
		t.Errorf("wire: %q", wire)
	}
	if got := transcript.StripImageNote(wire); got != text {
		t.Errorf("strip: %q", got)
	}
	if got := withImages("no images", images); got != "no images" {
		t.Errorf("got %q", got)
	}
	// through the socket's wrapper, as peerParts sees it
	from, body, ok := transcript.PeerParts("<cross-session-message from-name=\"" + ccsSender + "\">\n" + transcript.CcsNote + wire + "\n</cross-session-message>")
	if !ok || from != ccsSender || body != text {
		t.Errorf("peerParts: %q %q %v", from, body, ok)
	}
}

func TestCopyPastedImage(t *testing.T) {
	src := filepath.Join(t.TempDir(), "Screenshot 1.png")
	writePNG(t, src)
	dst, err := copyPastedImage(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil { // macOS deleting the temp file
		t.Fatal(err)
	}
	info, err := os.Stat(dst)
	if err != nil || info.Mode().Perm() != 0o600 || filepath.Dir(dst) != pastedDir() || strings.Contains(dst, " 1") {
		t.Errorf("copy %q: %v %v", dst, info, err)
	}
	fake := filepath.Join(t.TempDir(), "fake.png")
	os.WriteFile(fake, []byte("not an image at all"), 0o600)
	if _, err := copyPastedImage(fake); err == nil {
		t.Error("named .png but isn't one")
	}
}

func TestSweepPastedDir(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, "old.png"), filepath.Join(dir, "new.png")
	os.WriteFile(old, nil, 0o600)
	os.WriteFile(fresh, nil, 0o600)
	when := time.Now().Add(-pastedImageAge - time.Hour)
	os.Chtimes(old, when, when)
	sweepPastedDir(dir)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Error("an old copy should go")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a new copy stays")
	}
}

func paste(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true}
}

// From the search, a pasted screenshot lands in the selected live session's
// box as a placeholder, sends with its path behind it, and the copy outlives
// the temp file; sending clears it for the next.
func TestPasteLandsInLiveSessionAndSends(t *testing.T) {
	m := chatModel(t)
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "live" })
	m.syncChatDraft()
	id := "live"
	src := filepath.Join(t.TempDir(), "TemporaryItems", "Screen Shot.png")
	os.MkdirAll(filepath.Dir(src), 0o700)
	writePNG(t, src)
	r, _ := m.Update(paste(strings.ReplaceAll(src, " ", `\ `)))
	m = r.(model)
	os.Remove(src)
	if m.textInput.Value() != "" {
		t.Errorf("the path went into the search: %q", m.textInput.Value())
	}
	if !m.chatFocus || m.chatInput.Value() != "[Image #1] " {
		t.Fatalf("box %q focus %v", m.chatInput.Value(), m.chatFocus)
	}
	r, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m = r.(model)
	if m.chatInput.Value() != "[Image #1] x" {
		t.Errorf("typing continues after it: %q", m.chatInput.Value())
	}
	wire := withImages(m.chatInput.Value(), m.pasted[id].images)
	path := m.pasted[id].images[0].path
	if !strings.Contains(wire, path) {
		t.Fatalf("wire %q", wire)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the copy should be there: %v", err)
	}
	r, _ = m.Update(sendDoneMsg{id: id, text: "[Image #1] x", images: slices.Clone(m.pasted[id].images), note: "✓ Sent via its message socket"})
	m = r.(model)
	if len(m.pasted[id].images) != 0 {
		t.Error("sent images should be forgotten")
	}
	m.chatInput.SetValue("")
	writePNG(t, src)
	r, _ = m.Update(paste(src))
	m = r.(model)
	if m.chatInput.Value() != "[Image #2] " {
		t.Errorf("numbers keep rising: %q", m.chatInput.Value())
	}
	// Nothing delivered: the text comes back, so its image must stay.
	r, _ = m.Update(sendDoneMsg{id: id, text: "[Image #2]", images: slices.Clone(m.pasted[id].images), err: sessions.ErrUnsent, note: "✗"})
	m = r.(model)
	if len(m.pasted[id].images) != 1 {
		t.Error("an unsent image should stay")
	}
}

func TestPasteNotImageOrNoSession(t *testing.T) {
	m := chatModel(t)
	m.cursor = 1
	m.syncChatDraft()
	r, _ := m.Update(paste("/tmp/some/notes.txt"))
	m = r.(model)
	if strings.Contains(m.chatInput.Value(), "Image") || m.textInput.Value() != "/tmp/some/notes.txt" {
		t.Errorf("plain text stays plain: box %q search %q", m.chatInput.Value(), m.textInput.Value())
	}
	m.textInput.SetValue("")
	m.updateFilter()
	m.cursor = slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == "live" })

	gone := "/var/folders/x/TemporaryItems/NSIRD/Screenshot.png"
	r, _ = m.Update(paste(gone))
	m = r.(model)
	if m.textInput.Value() != "" || !strings.Contains(m.errorMsg, "gone") {
		t.Errorf("gone temp file: search %q error %q", m.textInput.Value(), m.errorMsg)
	}

	// A session that isn't open: told so, and the search stays clean.
	m.live = nil
	src := filepath.Join(t.TempDir(), "a.png")
	writePNG(t, src)
	r, _ = m.Update(paste(src))
	m = r.(model)
	if m.textInput.Value() != "" || !strings.Contains(m.errorMsg, "running session") {
		t.Errorf("search %q error %q", m.textInput.Value(), m.errorMsg)
	}
}

func TestCtrlVClipboard(t *testing.T) {
	old := clipboardImage
	defer func() { clipboardImage = old }()
	m := chatModel(t)
	m.cursor = 1
	m.syncChatDraft()
	path := filepath.Join(pastedDir(), "clip.png")
	os.MkdirAll(pastedDir(), 0o700)
	writePNG(t, path)
	clipboardImage = func() (string, error) { return path, nil }
	r, _ := m.Update(m.clipImageCmd()())
	m = r.(model)
	if m.chatInput.Value() != "[Image #1] " || !m.chatFocus {
		t.Errorf("box %q", m.chatInput.Value())
	}
	// With no image there, ^V is the usual text paste.
	clipboardImage = func() (string, error) { return "", nil }
	if _, then := m.Update(m.clipImageCmd()()); then == nil {
		t.Error("should fall back to a text paste")
	}
}

// A real send carries the path over the socket; the session's transcript line
// reads back as the placeholder, and the pending message clears.
func TestImageNoteReachesSocketAndClearsPending(t *testing.T) {
	wire := withImages("[Image #1] look", []pastedImage{{1, "/p/a.png"}})
	line, _ := json.Marshal("<cross-session-message from-name=\"" + ccsSender + "\">\n" + transcript.CcsNote + wire + "\n</cross-session-message>")
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := `{"type":"user","isMeta":true,"cwd":"/p","message":{"content":` + string(line) + `},"timestamp":"2026-09-29T10:01:00Z"}` + "\n"
	os.WriteFile(path, []byte(body), 0o600)
	c, err := transcript.ParseConversationFile(path, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	plain := strip2(strings.Join(buildPreviewLines(*c, "", 80), "\n"))
	if !strings.Contains(plain, "[Image #1] look") || strings.Contains(plain, "/p/a.png") {
		t.Errorf("preview:\n%s", plain)
	}
	typed := transcript.Conversation{Messages: []transcript.Message{{Role: "user", Text: wire}}}
	plain = strip2(strings.Join(buildPreviewLines(typed, "", 80), "\n"))
	if strings.Contains(plain, "/p/a.png") {
		t.Errorf("a typed one hides it too:\n%s", plain)
	}
}

func TestCtrlVRetainsItsTarget(t *testing.T) {
	for _, kind := range []string{"image", "text", "popup"} {
		t.Run(kind, func(t *testing.T) {
			old := clipboardImage
			t.Cleanup(func() { clipboardImage = old })
			m := moveTo(t, chatModel(t), "live")
			m.live["idle"] = true
			path := ""
			if kind != "text" {
				path = filepath.Join(t.TempDir(), "clip.png")
				writePNG(t, path)
			}
			clipboardImage = func() (string, error) { return path, nil }
			m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlV})
			if cmd == nil {
				t.Fatal("no clipboard read")
			}
			if kind == "popup" {
				m.helpOpen = true
			} else {
				m = moveTo(t, m, "idle")
			}
			m.chatInput.SetValue("draft")
			res, next := m.Update(cmd())
			m = res.(model)
			if next != nil || len(m.pasted) != 0 || m.chatInput.Value() != "draft" || m.errorMsg == "" {
				t.Fatalf("misdirected %s paste: draft %q, further command %t, error %q", kind, m.chatInput.Value(), next != nil, m.errorMsg)
			}
			if path != "" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("unused image remains: %v", err)
				}
			}
		})
	}
}

func TestCtrlVTextFallbackAlsoChecksFocus(t *testing.T) {
	m := moveTo(t, chatModel(t), "live")
	target := m.pasteTarget()
	m.chatFocus = false
	res, _ := m.Update(clipTextMsg{target: target, text: paste("private draft")})
	m = res.(model)
	if m.errorMsg != pasteMoved || m.textInput.Value() != "" || m.chatInput.Value() != "" {
		t.Fatalf("text went to the wrong input: %q %q %q", m.errorMsg, m.textInput.Value(), m.chatInput.Value())
	}
}

func TestCtrlVPasteBeforeSend(t *testing.T) {
	for _, mode := range []string{"message", "command", "web", "changed", "text"} {
		t.Run(mode, func(t *testing.T) {
			m := boxModel(t, "idle", t.TempDir())
			draft := "draft"
			if mode == "command" {
				draft = "!pwd"
			}
			m.chatInput.SetValue(draft)
			path := filepath.Join(t.TempDir(), "clip.png")
			writePNG(t, path)
			old := clipboardImage
			t.Cleanup(func() { clipboardImage = old })
			clipboardImage = func() (string, error) { return path, nil }
			m, cmd := key(m, tea.KeyMsg{Type: tea.KeyCtrlV})
			if cmd == nil {
				t.Fatal("missing clipboard read")
			}
			delayed := cmd()
			switch mode {
			case "web":
				done := make(chan webSendReply, 1)
				n, _ := m.Update(webSendMsg{id: "live", base: draft, text: draft, done: done})
				m = n.(model)
				if reply := <-done; !strings.Contains(reply.Error, "paste") {
					t.Errorf("send despite pending image: %+v", reply)
				}
			case "changed":
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyBackspace})
			case "text":
				img := delayed.(clipImageMsg)
				img.path = ""
				n, next := m.Update(img)
				m = n.(model)
				if next == nil {
					t.Fatal("no text fallback")
				}
				delayed = clipTextMsg{target: img.target, text: paste("from clipboard")}
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			default:
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
			}
			if m.sending || m.run != nil || m.chatInput.Value() != draft {
				t.Errorf("early send: draft %q sending %v", m.chatInput.Value(), m.sending)
			}
			n, _ := m.Update(delayed)
			m = n.(model)
			if mode == "changed" {
				if len(m.pasted) != 0 || m.chatInput.Value() != draft || m.errorMsg != pasteMoved {
					t.Errorf("paste after draft replacement: %q %q", m.chatInput.Value(), m.errorMsg)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Error("unused image kept")
				}
				return
			}
			want := "[Image #1]"
			if mode == "text" {
				want = "from clipboard"
			}
			if !strings.Contains(m.chatInput.Value(), want) || !strings.Contains(m.chatInput.Value(), draft) || m.sending {
				t.Fatalf("wrong draft: %q", m.chatInput.Value())
			}
			if mode == "message" {
				m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
				if !m.sending {
					t.Error("Enter did not resume after the paste")
				}
			}
		})
	}
}

func TestCtrlVRetryAfterEdit(t *testing.T) {
	m := boxModel(t, "idle", t.TempDir())
	m.chatInput.SetValue("draft")
	old := clipboardImage
	t.Cleanup(func() { clipboardImage = old })
	path := filepath.Join(t.TempDir(), "old.png")
	writePNG(t, path)
	clipboardImage = func() (string, error) { return path, nil }
	pasteKey := tea.KeyMsg{Type: tea.KeyCtrlV}
	m, read := key(m, pasteKey)
	first := read()
	m, second := key(m, pasteKey)
	if second != nil || m.errorMsg != pasteWaiting {
		t.Fatalf("duplicate paste accepted or invisible: %q", m.errorMsg)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyBackspace})
	clipboardImage = func() (string, error) { return "", os.ErrNotExist }
	m, retry := key(m, pasteKey)
	if retry == nil {
		t.Fatal("could not retry")
	}
	n, _ := m.Update(first)
	m = n.(model)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("cancelled image remains")
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.sending || m.chatInput.Value() != "draft" || m.errorMsg != pasteWaiting {
		t.Fatal("old paste interfered with the retry")
	}
	n, _ = m.Update(retry())
	m = n.(model)
	if !strings.Contains(m.errorMsg, "clipboard") {
		t.Fatalf("missing read error: %s", m.errorMsg)
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.sending {
		t.Fatal("clipboard failure blocked sending")
	}
}

func TestPasteMarkerMustFitWithoutLosingTheEnd(t *testing.T) {
	m := moveTo(t, chatModel(t), "live")
	const marker = " [Image #1] "
	text := strings.Repeat("界", m.chatInput.CharLimit-len(marker)) + "!"
	src := filepath.Join(t.TempDir(), "copy.png")
	writePNG(t, src)
	m.chatInput.SetValue(text)
	m.chatInput.SetCursor(1)
	m.attachImage(src)
	if m.chatInput.Value() != text || m.chatInput.Position() != 1 || m.pasted["live"] != nil || m.errorMsg == "" {
		t.Fatal("oversized marker displaced text or claimed an image number")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("abandoned copy retained")
	}
	writePNG(t, src)
	m.chatInput.SetValue(text[:len(text)-1])
	m.chatInput.SetCursor(1)
	m.attachImage(src)
	if m.chatInput.Value() != "界"+marker+strings.Repeat("界", m.chatInput.CharLimit-len(marker)-1) {
		t.Fatal("marker did not fit at the exact limit")
	}
}

func TestQueuedImageCleanupUsesSentFiles(t *testing.T) {
	old := sessions.CodexQueue
	t.Cleanup(func() { sessions.CodexQueue = old })
	for _, mode := range []string{"literal", "other reply", "attached", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			m := moveTo(t, chatModel(t), "live")
			conv := m.filtered[m.cursor].conv
			conv.Kind = transcript.KindCodex
			const text = "[Image #1] hello"
			var queued string
			sessions.CodexQueue = func(id, body string) error { queued = body; return nil }
			dir := t.TempDir()
			first, next := filepath.Join(dir, "first.png"), filepath.Join(dir, "next.png")
			if mode == "attached" || mode == "replacement" {
				writePNG(t, first)
				m.attachImage(first)
			}
			m.chatInput.SetValue(text)
			done := sendDoneMsg{id: "live", text: text, keepDraft: true}
			if mode != "other reply" {
				cmd := m.sendLine(conv, text, text)
				done = cmd().(sendDoneMsg)
				if done.err != nil || !strings.Contains(queued, text) || strings.Contains(queued, first) != (mode == "attached" || mode == "replacement") {
					t.Fatalf("send %v, queued %q", done.err, queued)
				}
			}
			if mode == "replacement" {
				delete(m.pasted, "live")
			}
			m.chatInput.SetValue("")
			writePNG(t, next)
			if !m.attachImage(next) {
				t.Fatal(m.errorMsg)
			}
			m = update(m, done)
			images := m.pasted["live"].images
			if len(images) != 1 || !strings.Contains(withImages(m.chatInput.Value(), images), next) {
				t.Errorf("lost next image or kept sent file: %q %v", m.chatInput.Value(), images)
			}
		})
	}
}

func TestDraftImagesSurviveUpdate(t *testing.T) {
	m := moveTo(t, chatModel(t), "live")
	m.syncChatDraft()
	dir := pastedDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := func(name string) string { p := filepath.Join(dir, name+".png"); writePNG(t, p); return p }
	first, second, third, other := file("first"), file("second"), file("dropped"), file("other")
	if !m.attachImage(first) || !m.attachImage(second) || !m.attachImage(third) {
		t.Fatal(m.errorMsg)
	}
	m.chatInput.SetValue("current [Image #2] [Image #77]")
	m.chatDrafts = map[string]string{"idle": "other [Image #1]"}
	m.returnedDrafts = map[string][]string{"live": {"returned [Image #1]"}}
	m.pasted["idle"] = &sessionImages{next: 2, images: []pastedImage{{n: 1, path: other}}}
	data, err := json.Marshal(m.uiState())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "dropped.png") {
		t.Errorf("removed attachment was saved: %s", data)
	}
	var state uiState
	if err = json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	n := chatModel(t)
	n.restore(state)
	n.chatFor = ""
	n.syncChatDraft()
	b, c := n.pasted["live"], n.pasted["idle"]
	if b == nil || c == nil || len(b.images) != 2 || len(c.images) != 1 || b.next != 4 {
		t.Fatalf("lost attachments: %s", data)
	}
	for _, tc := range []struct {
		text string
		box  *sessionImages
		path string
	}{
		{n.chatInput.Value(), b, second}, {n.returnedDrafts["live"][0], b, first}, {n.chatDrafts["idle"], c, other},
	} {
		wire, images := imageDelivery(tc.text, tc.box.images)
		if len(images) != 1 || images[0].path != tc.path {
			t.Errorf("wrong attachments in %q for %s", wire, tc.path)
		}
	}
	if !n.attachImage(file("added")) || !strings.Contains(n.chatInput.Value(), "[Image #4]") {
		t.Fatalf("new marker collided after restart: %q", n.chatInput.Value())
	}
}

func TestDraftImageUpdateSize(t *testing.T) {
	m := moveTo(t, chatModel(t), "live")
	m.syncChatDraft()
	m.blurred = true
	m.chatInput.SetValue("[Image #1]")
	m.chatDrafts = map[string]string{"idle": strings.Repeat("x", draftCarryMax-20)}
	if !m.awayForUpdate() {
		t.Fatalf("without attachments: %v", m.waitReason())
	}
	m.pasted = map[string]*sessionImages{"live": {next: 2, images: []pastedImage{{n: 1, path: filepath.Join(pastedDir(), "1234567890abcdef.png")}}}}
	if m.awayForUpdate() {
		t.Fatal("image metadata exceeded the restart allowance")
	}
}
