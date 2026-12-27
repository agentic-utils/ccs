package tui

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A pasted image shows as [Image #N] in the message box and in the transcript.
// A session's message socket takes text only, so the session gets the path of
// a copy, in a note after the text, and opens it with its own tools. The copy
// is taken at the paste: macOS deletes its screenshot temp files within moments.

const (
	maxPastedImage = 30 << 20
	pastedImageAge = 30 * 24 * time.Hour
)

var (
	imagePlaceholder = regexp.MustCompile(`\[Image #(\d+)\]`)
	imageExt         = regexp.MustCompile(`(?i)\.(png|jpe?g|gif|webp)$`)
	sweepPasted      sync.Once
)

type pastedImage struct {
	n    int
	path string
}

// sessionImages is what a session's message boxes hold; next keeps numbers
// rising through the session, as Claude Code's do.
type sessionImages struct {
	next   int
	images []pastedImage
}

// clipImageMsg is ^V's look at the clipboard; path is "" with no image there.
type clipImageMsg struct {
	target clipTarget
	path   string
	err    error
}

type clipTextMsg struct {
	target clipTarget
	text   tea.Msg
}

func clipTextCmd(target clipTarget) tea.Cmd {
	return func() tea.Msg { return clipTextMsg{target: target, text: textinput.Paste()} }
}

// A clipboard read can outlive a draft, or even a trip to another
// session and back. Both the image and text reads belong to one paste.
type clipTarget struct {
	serial               uint64
	focus, draft, query  string
	cursor, searchCursor int
	menu                 *heldMenu
}

func (m model) pasteTarget() clipTarget {
	return clipTarget{serial: m.clipSerial, focus: m.webListFocus() + "/" + m.webFocus(), draft: m.chatInput.Value(), query: m.textInput.Value(), cursor: m.chatInput.Position(), searchCursor: m.textInput.Position()}
}

// A permission note or custom answer takes text only. Bind its paste to
// this prompt, question, row, editor and cursor, even across a round trip
// to another box on the same prompt.
func (m *model) menuPasteTarget(mn *heldMenu) clipTarget {
	return clipTarget{serial: m.clipSerial, focus: m.webQuestion(), menu: mn, draft: mn.box.Value(), cursor: mn.box.Position()}
}

func (m *model) pasteCurrent(p clipTarget) bool {
	if mn := p.menu; mn != nil {
		return m.heldKeysActive() && m.keyboardBox() == &mn.box && p == m.menuPasteTarget(mn)
	}
	return m.takesImages() && p == m.pasteTarget()
}

// Keep Enter available as soon as the user cancels the paste by editing.
// Invalidate the old result even if the same draft is restored later.
func (m *model) checkPaste() {
	if p := m.clipPending; p != nil && !m.pasteCurrent(*p) {
		m.clipPending = nil
		m.clipSerial++
		if p.menu != nil && m.heldNote == pasteWaiting {
			m.setHeldNote("")
		}
		if m.errorMsg == "" || m.errorMsg == pasteWaiting {
			m.errorMsg = pasteMoved
		}
	}
}

func (m *model) finishPaste(target clipTarget) {
	if p := m.clipPending; p != nil && *p == target {
		m.clipPending = nil
		if m.errorMsg == pasteWaiting {
			m.errorMsg = ""
		}
	}
}

const pasteWaiting = "Waiting for the paste · try again when it appears"

const pasteMoved = "Paste cancelled because the destination changed"

func pastedDir() string { return filepath.Join(filepath.Dir(state.SettingsPath), "pasted") }

// withImages adds the note naming the files behind text's placeholders. It
// stays on one line: a message typed into a terminal can't hold a newline.
func withImages(text string, images []pastedImage) string {
	wire, _ := imageDelivery(text, images)
	return wire
}

// imageDelivery snapshots just the files included in this send. The user
// can paste more images or switch drafts before the queue replies.
func imageDelivery(text string, images []pastedImage) (string, []pastedImage) {
	var named []string
	var sent []pastedImage
	for _, n := range placeholderNumbers(text) {
		if i := slices.IndexFunc(images, func(p pastedImage) bool { return p.n == n }); i >= 0 {
			named = append(named, fmt.Sprintf("[Image #%d] %s", n, images[i].path))
			sent = append(sent, images[i])
		}
	}
	if len(named) == 0 {
		return text, nil
	}
	return text + " " + transcript.ImageNoteStart + strings.Join(named, ", ") + "]", sent
}

func placeholderNumbers(text string) []int {
	var out []int
	for _, m := range imagePlaceholder.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// pastedImagePaths reads pasted text as image files: one or more paths as a
// terminal pastes or drops them (shell-escaped or quoted, or file:// addresses),
// or one path with bare spaces. Nil unless all of it is image paths.
func pastedImagePaths(s string) []string {
	s = strings.TrimSpace(s)
	if len(s) < 5 || len(s) > 8192 || !strings.ContainsAny(s[:1], `/~'"f`) {
		return nil
	}
	var out []string
	for _, tok := range shellWords(s) {
		p := imagePath(tok)
		if p == "" {
			out = nil
			break
		}
		out = append(out, p)
	}
	if out != nil {
		return out
	}
	if p := imagePath(s); p != "" && !strings.Contains(s, "\n") {
		if _, err := os.Stat(p); err == nil {
			return []string{p}
		}
	}
	return nil
}

// imagePath is tok as an absolute path if it names an image by its extension.
func imagePath(tok string) string {
	if rest, ok := strings.CutPrefix(tok, "file://"); ok {
		var err error
		if tok, err = url.PathUnescape(rest); err != nil {
			return ""
		}
	}
	if rest, ok := strings.CutPrefix(tok, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		tok = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(tok) || !imageExt.MatchString(tok) {
		return ""
	}
	return tok
}

// shellWords splits s as a shell would: on bare whitespace, with backslashes
// and quotes kept out of the words.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	in, quote := false, rune(0)
	esc := false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case quote != 0:
			if r == quote {
				quote = 0
			} else if r == '\\' && quote == '"' {
				esc = true
			} else {
				cur.WriteRune(r)
			}
		case r == '\\':
			esc, in = true, true
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		words = append(words, cur.String())
	}
	return words
}

// newPastedFile is a fresh private path in pastedDir, clearing out old copies
// the first time.
func newPastedFile(ext string) (string, error) {
	dir := pastedDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	sweepPasted.Do(func() { go sweepPastedDir(dir) })
	var b [8]byte
	rand.Read(b[:])
	return filepath.Join(dir, hex.EncodeToString(b[:])+ext), nil
}

func sweepPastedDir(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > pastedImageAge {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// copyPastedImage copies src to pastedDir, checking by its bytes it's an image.
func copyPastedImage(src string) (string, error) {
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a file")
	}
	if info.Size() > maxPastedImage {
		return "", fmt.Errorf("over %dMB", maxPastedImage>>20)
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[http.DetectContentType(head[:n])]
	if ext == "" {
		return "", errors.New("not an image")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	dst, err := newPastedFile(ext)
	if err != nil {
		return "", err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, io.LimitReader(f, maxPastedImage))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
		return "", err
	}
	return dst, nil
}

// clipboardImage writes the clipboard's image to a new file; "" with none there.
var clipboardImage = func() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", nil
	}
	dst, err := newPastedFile(".png")
	if err != nil {
		return "", err
	}
	_, err = proc.RunBounded(5*time.Second, nil, "osascript",
		"-e", "on run argv",
		"-e", "set d to the clipboard as «class PNGf»",
		"-e", "set f to open for access POSIX file (item 1 of argv) with write permission",
		"-e", "write d to f",
		"-e", "close access f",
		"-e", "end run", dst)
	if err != nil { // osascript fails the same way for "no image there"
		os.Remove(dst)
		return "", nil
	}
	return dst, nil
}

func (m model) clipImageCmd() tea.Cmd {
	target := m.pasteTarget()
	return func() tea.Msg {
		path, err := clipboardImage()
		return clipImageMsg{target: target, path: path, err: err}
	}
}

// imageBox is the message box a pasted image goes to: the selected live
// session's. why says why there's none.
func (m *model) imageBox() (in *textinput.Model, id, why string) {
	switch {
	case len(m.filtered) == 0 || !m.selectedLive():
		return nil, "", "Select a running session to paste an image"
	case m.boxHidden():
		return nil, "", "It's waiting on you: answer its question first (" + keyEnter + " opens its tab)"
	}
	return &m.chatInput, m.filtered[m.cursor].conv.SessionID, ""
}

// takesImages: no prompt or popup has the keyboard, so a paste can be an image.
func (m model) takesImages() bool {
	return !m.screenCovers() && (m.needs == nil || m.prScr.pane) && !m.chording() && !m.prompting() && !slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open })
}

// attachImage puts an image already in pastedDir into its box as a placeholder.
func (m *model) attachImage(path string) bool {
	in, id, why := m.imageBox()
	if in == nil {
		os.Remove(path)
		m.errorMsg = why
		return false
	}
	box := m.pasted[id]
	if box == nil {
		box = &sessionImages{next: 1}
	}
	n := box.next

	v, pos := []rune(in.Value()), in.Position()
	text := fmt.Sprintf("[Image #%d] ", n)
	if pos > 0 && v[pos-1] != ' ' {
		text = " " + text
	}
	// SetValue silently clips the end. Never lose the marker or the
	// existing text that follows it.
	if in.CharLimit > 0 && len(v)+len(text) > in.CharLimit { // marker is ASCII
		os.Remove(path)
		m.errorMsg = "No room for an image marker. Shorten the message and paste again."
		return false
	}
	if m.pasted == nil {
		m.pasted = make(map[string]*sessionImages)
	}
	m.pasted[id] = box
	box.next++
	box.images = append(box.images, pastedImage{n: n, path: path})
	in.SetValue(string(v[:pos]) + text + string(v[pos:]))
	in.SetCursor(pos + len(text))
	m.chatFocus = true
	return true
}

// pasteImages handles text pasted as image paths; false leaves it to be text.
func (m *model) pasteImages(text string) bool {
	// An existing command takes literal arguments, including a terminal's
	// shell-escaped image paths. Doubled prefixes still send a message.
	if m.chatFocus {
		line := strings.TrimSpace(m.chatInput.Value())
		if bashMode(line) || strings.HasPrefix(line, "/") && !strings.HasPrefix(line, "//") {
			return false
		}
	}
	paths := pastedImagePaths(text)
	if paths == nil {
		return false
	}
	if in, _, why := m.imageBox(); in == nil {
		m.errorMsg = why
		return true
	}
	var copies []string
	for _, p := range paths {
		dst, err := copyPastedImage(p)
		switch {
		case err == nil:
			copies = append(copies, dst)
		case errors.Is(err, os.ErrNotExist) && strings.Contains(p, "/TemporaryItems/"):
			m.errorMsg = "That screenshot has already gone from disk: copy it again and press ^V"
			return true
		case errors.Is(err, os.ErrNotExist) || err.Error() == "not an image" || err.Error() == "not a file":
			for _, c := range copies {
				os.Remove(c)
			}
			return false // only named like an image: it's text
		default:
			m.errorMsg = "Couldn't take that image: " + err.Error()
		}
	}
	for _, c := range copies {
		m.attachImage(c)
	}
	return true
}

// dropSentImages forgets the exact attachments dispatched with this message.
func (m *model) dropSentImages(id string, sent []pastedImage) {
	if box := m.pasted[id]; box != nil && len(sent) > 0 {
		box.images = slices.DeleteFunc(box.images, func(p pastedImage) bool { return slices.Contains(sent, p) })
	}
}

// savedImages carries only references to private copies for a session's
// unsent text. Sent or removed attachments need no space in the restart.
type savedImages struct {
	Next  int            `json:"next"`
	Files map[int]string `json:"files,omitempty"`
}

func (m model) draftImages(drafts map[string]string) map[string]savedImages {
	var out map[string]savedImages
	for id, box := range m.pasted {
		if box == nil || drafts[id] == "" && len(m.returnedDrafts[id]) == 0 {
			continue
		}
		saved := savedImages{Next: box.next, Files: make(map[int]string)}
		keep := func(text string) {
			for _, n := range placeholderNumbers(text) {
				for _, p := range box.images {
					if p.n == n && filepath.Dir(p.path) == pastedDir() {
						saved.Files[n] = filepath.Base(p.path)
						break
					}
				}
			}
		}
		keep(drafts[id])
		for _, d := range m.returnedDrafts[id] {
			keep(d)
		}
		if out == nil {
			out = make(map[string]savedImages)
		}
		out[id] = saved
	}
	return out
}

func (m *model) restoreImages(saved map[string]savedImages) {
	for id, s := range saved {
		if s.Next < 1 {
			continue
		}
		box := &sessionImages{next: s.Next}
		for n, file := range s.Files {
			if n > 0 && n < s.Next && filepath.IsLocal(file) && file != "." && filepath.Base(file) == file {
				box.images = append(box.images, pastedImage{n: n, path: filepath.Join(pastedDir(), file)})
			}
		}
		if m.pasted == nil {
			m.pasted = make(map[string]*sessionImages)
		}
		m.pasted[id] = box
	}
}
