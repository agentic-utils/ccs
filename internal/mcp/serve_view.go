package mcp

// What the ccs serve pages show, shaped for a phone: sessions grouped by
// what they need, a session's messages as bubbles, the "waiting on you"
// count, when a page refreshes itself (no scripts: a meta refresh), and the
// web app manifest and icons that let it be added to a home screen.

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// msgPage is how many messages a session page shows.
const msgPage = 40

// msgFoldLines is how long a message gets before it's folded.
const msgFoldLines = 12

// bucketView is one triage bucket's sessions.
type bucketView struct {
	Key, Title string
	Rows       []TriageRow
}

var bucketTitles = map[string]string{
	BucketWaitingOnUser:     "May be waiting on you",
	BucketWorking:           "Working",
	BucketWaitingOnExternal: "Waiting on others",
	BucketStalled:           "Stalled",
	BucketIdle:              "Idle",
	BucketDone:              "Done",
}

// buckets groups rows by bucket, in the order the buckets first appear
// (TriageRows sorts the most urgent first).
func buckets(rows []TriageRow) []bucketView {
	var out []bucketView
	at := map[string]int{}
	for _, r := range rows {
		i, ok := at[r.Bucket]
		if !ok {
			title := bucketTitles[r.Bucket]
			if title == "" {
				title = strings.ReplaceAll(r.Bucket, "_", " ")
			}
			at[r.Bucket] = len(out)
			out = append(out, bucketView{Key: r.Bucket, Title: title})
			i = len(out) - 1
		}
		out[i].Rows = append(out[i].Rows, r)
	}
	return out
}

// msgView is one item of a session's page: a message as a bubble, a tool
// call, a turn's end, an answered question, or a fold of a turn's steps.
type msgView struct {
	Kind     string // you, claude, peer, sent, note, tool, end, fold
	Who      string
	Time     string // 15:04
	Day      string // set on the first item of a day
	Segments []segment
	Lines    int
	Long     bool
	Summary  string // the first lines, for a folded message
	// A fold: N steps, drawn inside it. Folds come from
	// transcript.PlanFolds, as the TUI preview's do.
	N     int
	Steps []msgView
	// Idx is the message it draws (a message's view only), for its peer
	// label; Arrived: a sent message the recipient's transcript holds;
	// Queued: a message queued mid-turn and not taken in yet; note is a
	// sent message's summary, kept for labelSent.
	Idx     int
	Arrived bool
	Queued  bool
	note    string
}

// segment is prose or a fenced code block.
type segment struct {
	Code bool
	Text string
}

// segments splits text on ``` fences; a code block drops its language line.
func segments(text string) []segment {
	parts := strings.Split(text, "```")
	var out []segment
	for i, p := range parts {
		code := i%2 == 1 && i < len(parts)-1 // an unclosed fence stays prose
		if code {
			if nl := strings.IndexByte(p, '\n'); nl >= 0 && !strings.ContainsAny(p[:nl], " \t") {
				p = p[nl+1:]
			}
			p = strings.TrimRight(p, "\n")
		} else {
			p = strings.Trim(p, "\n")
		}
		if strings.TrimSpace(p) == "" {
			continue
		}
		out = append(out, segment{Code: code, Text: p})
	}
	return out
}

// agentOf is who answers in conv: Claude, Codex or agy.
func agentOf(conv transcript.Conversation) string {
	switch conv.Kind {
	case transcript.KindCodex:
		return "Codex"
	case transcript.KindAgy:
		return "agy"
	}
	return "Claude"
}

// messageViews is conv's messages from start to end, and the tool calls
// among them, every step shown (?steps=all).
func messageViews(conv transcript.Conversation, start, end int) []msgView {
	return pageViews(conv, start, end, false)
}

// pageViews is the page's items for messages [start, end): each message,
// with the tool calls placed before it as the TUI preview places them
// (transcript.FoldItems). With fold, each turn's steps fold into one
// <details> as the preview folds them (transcript.PlanFolds): start and end
// must then be stretch bounds (foldBounds), so no fold is split.
func pageViews(conv transcript.Conversation, start, end int, fold bool) []msgView {
	nextTool := sort.Search(len(conv.Tools), func(t int) bool { return conv.Tools[t].At >= start })
	items := transcript.FoldItems(conv, start, nextTool, end)
	var plan transcript.FoldPlan
	if fold {
		conv.OpenSteps = nil // the page opens folds itself, with <details>
		plan = transcript.PlanFolds(conv, start, nextTool, end)
	}
	var out []msgView
	folds := map[int]int{} // a fold's mark place -> its index in out
	lastDay := ""
	for _, it := range items {
		v, ts, ok := itemView(conv, it)
		if !ok {
			continue
		}
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			t = t.Local()
			v.Time = t.Format("15:04")
			if day := t.Format("Mon 2 Jan"); day != lastDay {
				v.Day, lastDay = day, day
			}
		}
		if mk, ok := plan.Marks[it.Place]; ok {
			folds[it.Place] = len(out)
			out = append(out, msgView{Kind: "fold", N: mk.N})
		}
		if plan.Hide[it.Place] {
			if i, ok := folds[plan.In[it.Place]]; ok {
				out[i].Steps = append(out[i].Steps, v)
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

// itemView is one item as the page draws it, and its time; ok is false for
// one with nothing to show.
func itemView(conv transcript.Conversation, it transcript.FoldItem) (v msgView, ts string, ok bool) {
	if it.Tool >= 0 {
		t := conv.Tools[it.Tool]
		switch {
		case t.Took > 0:
			glyph, _ := transcript.AgentGlyph(conv)
			return msgView{Kind: "end", Who: glyph + " " + transcript.FormatDuration(t.Took)}, t.Ts, true
		case t.Ask > 0 && t.Ask <= len(conv.Asks):
			title, lines := transcript.AskAnswerText(conv.Asks[t.Ask-1], agentOf(conv))
			v = msgView{Kind: "note", Who: title}
			v.Segments = segments(transcript.CleanText(strings.Join(lines, "\n")))
			return v, t.Ts, true
		}
		text := t.Name
		if arg := transcript.CleanText(t.Arg); arg != "" {
			text += "(" + arg + ")"
		}
		return msgView{Kind: "tool", Segments: []segment{{Code: true, Text: text}}, Lines: 1}, t.Ts, true
	}
	m := conv.Messages[it.At]
	v, ok = messageView(conv, m)
	v.Idx = it.At
	return v, m.Ts, ok
}

// messageView is message m as a bubble.
func messageView(conv transcript.Conversation, m transcript.Message) (msgView, bool) {
	text := transcript.CleanText(m.Text)
	v := msgView{}
	switch m.Role {
	case "assistant":
		v.Kind, v.Who = "claude", agentOf(conv)
	case "sent":
		v.Kind, v.Who = "sent", "To another session"
		if to := transcript.ShortAddr(m.To); to != "" {
			v.Who = "To " + to
		}
		if m.Note != "" {
			v.note = " · " + transcript.CleanText(m.Note)
			v.Who += v.note
		}
	case transcript.RoleCompact:
		// A compaction's summary: nobody typed it, so one folded note, as the
		// preview draws it (transcript.CompactNote).
		v.Kind, v.Who = "note", "compacted"
		text = "summary of the conversation before"
	case "channel":
		if ev, ok := transcript.ChannelParts(text); ok {
			// Pushed in by a channel plugin: one line, as the preview draws it.
			v.Kind, v.Who, text = "note", ev.Line(), ev.Link
			break
		}
		v.Kind, v.Who = "claude", agentOf(conv)
	default:
		text = transcript.StripArtifactNotice(text) // for the model, not the person on the page
		if blocks := transcript.TeammateBlocks(text); blocks != nil {
			// From teammate agents: each sender's part under its name.
			v.Kind, v.Who = "peer", "From "+blocks[0].From
			var parts []string
			for _, b := range blocks {
				if len(blocks) > 1 || b.Note != "" {
					parts = append(parts, b.From+" · "+b.Note)
				}
				if b.Body != "" {
					parts = append(parts, b.Body)
				}
			}
			text = strings.Join(parts, "\n\n")
		} else if run, ok := transcript.ShellParts(text); ok {
			// A ! command run in its tab, and what it printed.
			v.Kind, v.Who, text = "you", "You, in its tab", ""
			if run.Cmd != "" {
				text = "```\n! " + run.Cmd + "\n```\n"
			} else {
				v.Who = "Its output"
			}
			if run.Ran {
				out := strings.Trim(run.Out+"\n"+run.Err, "\n")
				if out == "" {
					out = "(no output)"
				}
				text += "```\n" + strings.ReplaceAll(out, "```", "` ` `") + "\n```"
			}
			if run.Exit != 0 {
				text += "\nexit " + strconv.Itoa(run.Exit)
			}
		} else if tag, summary, ok := transcript.HarnessNote(text); ok {
			v.Kind, v.Who = "note", tag
			text = summary
		} else if from, body, ok := transcript.PeerParts(text); ok {
			v.Kind, text = "peer", transcript.StripImageNote(body)
			v.Who = "From " + from
			if from == remoteSender && !transcript.CodexNotice(m.Text) {
				v.Kind, v.Who = "you", "You, via ccs"
			}
		} else {
			v.Kind, v.Who = "you", "You"
			text = transcript.StripImageNote(text)
		}
	}
	v.Segments = segments(text)
	v.Lines = strings.Count(text, "\n") + 1
	if v.Kind != "note" && v.Lines > msgFoldLines {
		v.Long = true
		lines := strings.SplitN(strings.TrimLeft(text, "\n"), "\n", 4)
		v.Summary = strings.Join(lines[:min(3, len(lines))], "\n")
	}
	if len(v.Segments) == 0 && v.Kind != "note" {
		return v, false
	}
	return v, true
}

// pageOf is the window of n messages an offset asks for: negative counts
// from the end (-40 is the latest page).
func pageOf(n, offset int) (start, end int) {
	if offset < 0 {
		start = max(0, n+offset)
	} else {
		start = min(offset, n)
	}
	return start, min(start+msgPage, n)
}

// foldBounds widens the page [start, end) of conv's messages to stretch
// bounds, so a fold is never split between pages (what it hides depends on
// all of its stretch): start goes back to just after an anchor (as the
// TUI's cutBefore does with steps folded), end on to just after one. A
// page's Newer link is its end, so the next page starts where this ended.
func foldBounds(conv transcript.Conversation, start, end int) (int, int) {
	n := len(conv.Messages)
	for start > 0 && !transcript.AnchorMsg(conv.Messages[start-1]) {
		start--
	}
	for end > start && end < n && !transcript.AnchorMsg(conv.Messages[end-1]) {
		end++
	}
	return start, end
}

// refreshes says whether a page reloads itself: the sessions page always,
// a waiting session only until a held prompt offers editable answers or notes.
func refreshes(name string, body any) bool {
	switch name {
	case "triage":
		return true
	case "session":
		v, _ := body.(sessionView)
		return v.Waiting() && len(v.Prompts) == 0
	}
	return false
}

// Waiting: a prompt is held for the page, or the session waits on a menu.
func (v sessionView) Waiting() bool { return len(v.Prompts) > 0 || v.Status == "waiting" }

// The installable bits: a manifest and icons, served through the same
// checks as every page (Access, or the preview's path).

const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="100" height="100" rx="22" fill="#2563eb"/><path d="M30 33 L50 50 L30 67" fill="none" stroke="#fff" stroke-width="9" stroke-linecap="round" stroke-linejoin="round"/><rect x="55" y="60" width="18" height="8" rx="4" fill="#fff"/></svg>`

func (s *server) manifest(w http.ResponseWriter, r *http.Request) {
	base := s.base()
	icons := []map[string]string{{"src": base + "/icon.svg", "sizes": "any", "type": "image/svg+xml"}}
	for _, n := range []int{192, 512} {
		icons = append(icons, map[string]string{"src": base + "/icon/" + strconv.Itoa(n), "sizes": strconv.Itoa(n) + "x" + strconv.Itoa(n), "type": "image/png"})
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	json.NewEncoder(w).Encode(map[string]any{
		"name": "ccs", "short_name": "ccs", "description": "Your Claude Code and Codex sessions",
		"start_url": base + "/", "scope": base + "/", "display": "standalone",
		"background_color": "#0f1115", "theme_color": "#0f1115", "icons": icons,
	})
}

func (s *server) iconSVG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Write([]byte(iconSVG))
}

var iconPNGs sync.Map // size -> []byte

// iconPNG draws the icon (the SVG's shapes) at 180, 192 or 512 pixels
// (/icon/<size>):
// home screens want a PNG.
func (s *server) iconPNG(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.PathValue("size"))
	if err != nil || (n != 180 && n != 192 && n != 512) {
		http.NotFound(w, r)
		return
	}
	b, ok := iconPNGs.Load(n)
	if !ok {
		b = drawIcon(n)
		iconPNGs.Store(n, b)
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(b.([]byte))
}

func drawIcon(n int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	bg := color.RGBA{0x25, 0x63, 0xeb, 0xff}
	fg := color.RGBA{0xff, 0xff, 0xff, 0xff}
	u := float64(n) / 100
	seg := func(px, py, ax, ay, bx, by float64) float64 { // distance from p to segment ab
		dx, dy := bx-ax, by-ay
		t := math.Max(0, math.Min(1, ((px-ax)*dx+(py-ay)*dy)/(dx*dx+dy*dy)))
		return math.Hypot(px-(ax+t*dx), py-(ay+t*dy))
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			px, py := (float64(x)+.5)/u, (float64(y)+.5)/u
			// rounded square, r 22
			cx, cy := math.Max(22, math.Min(78, px)), math.Max(22, math.Min(78, py))
			if math.Hypot(px-cx, py-cy) > 22 {
				continue
			}
			c := bg
			if math.Min(seg(px, py, 30, 33, 50, 50), seg(px, py, 50, 50, 30, 67)) <= 4.5 ||
				seg(px, py, 59, 64, 69, 64) <= 4 {
				c = fg
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}
