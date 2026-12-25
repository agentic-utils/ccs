package mcp

// A session page's header facts, as the TUI preview's header gives them
// (model, context, PRs, the latest artifact, running tasks and subagents),
// the messages it has queued mid-turn, and the other end of each message it
// sent ("✓ arrived" once the recipient's transcript holds it). Nothing here
// asks GitHub: PR status comes from ccs watch's saved state alone
// (github.SavedPRs). Every string is cleaned here (transcript.CleanText)
// and escaped by html/template where it's drawn.

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// headerView is a session page's facts under its title.
type headerView struct {
	Model    string // short, as the list shows it
	Context  string // "42% of 200k"
	CtxLevel string // ok, warn, bad: the TUI's traffic light, coarsened
	// PRs: the session's PRs (github.PRsOf). With the watcher's state
	// (PRsKnown), Counts is how many in each group and Open the open
	// ones; without it, only their names.
	PRsKnown bool
	Counts   []prCount
	Open     []github.PRRow
	Ended    int // merged or closed
	Names    []string
	Artifact *artifactView
	Tasks    []string // running background commands and monitors
	Agents   []string // running subagents
}

// Empty: nothing to show.
func (h headerView) Empty() bool {
	return h.Model == "" && h.Context == "" && len(h.Counts) == 0 && len(h.Names) == 0 && h.Artifact == nil && len(h.Tasks) == 0 && len(h.Agents) == 0
}

// prCount is one group's count, with the PRS column's glyph.
type prCount struct {
	Group, Glyph string
	N            int
}

// prGroups is the order and glyph of each group, as the TUI's PRS column
// counts them: ready, needs you, waiting, draft, merged.
var prGroups = []struct{ group, glyph string }{
	{"ready", "✓"}, {"needs_you", "✗"}, {"waiting", "◷"}, {"draft", "○"}, {"merged", "+"},
}

// artifactView is the latest claude.ai page the session published or opened.
type artifactView struct {
	URL, Title string
	Opened     bool // opened or read, not published by it
	More       int  // other artifacts
}

// savedPRs is github.SavedPRs, stubbed in tests.
var savedPRs = github.SavedPRs

// sessionHeader is conv's header facts; live is its running session, ok
// false when it isn't running (no tasks or subagents then).
func sessionHeader(conv transcript.Conversation, l sessions.LiveSession, live bool, now time.Time) headerView {
	var h headerView
	h.Model = transcript.CleanText(transcript.ShortModel(conv))
	if conv.ContextTokens > 0 {
		window := conv.WindowSize()
		h.Context = fmt.Sprintf("%d%% of %s", conv.ContextTokens*100/window, transcript.FormatTokens(window))
		switch code, _ := transcript.CtxColour(conv.ContextTokens, window); code {
		case "32":
			h.CtxLevel = "ok"
		case "33", "38;5;208":
			h.CtxLevel = "warn"
		default:
			h.CtxLevel = "bad"
		}
	}
	if urls := github.PRsOf(conv); len(urls) > 0 {
		if rows, ok := savedPRs(urls); ok {
			h.PRsKnown = true
			n := map[string]int{}
			for _, r := range rows {
				n[r.Group]++
				switch r.Group {
				case "merged", "closed":
					h.Ended++
				case "unknown":
				default:
					r.Title, r.Status = transcript.CleanText(r.Title), transcript.CleanText(r.Status)
					h.Open = append(h.Open, r)
				}
			}
			for _, g := range prGroups {
				if n[g.group] > 0 {
					h.Counts = append(h.Counts, prCount{g.group, g.glyph, n[g.group]})
				}
			}
			if n["unknown"] > 0 {
				h.Counts = append(h.Counts, prCount{"unknown", "?", n["unknown"]})
			}
		} else {
			for _, u := range urls {
				h.Names = append(h.Names, github.PRName(u))
			}
		}
	}
	as := transcript.ArtifactsOf(conv)
	if a, ok := transcript.LatestArtifact(as); ok && transcript.ArtifactURL.MatchString(a.URL) {
		title := strings.TrimSpace(transcript.CleanText(a.Title))
		if title == "" {
			title = strings.TrimPrefix(a.URL, "https://")
		}
		h.Artifact = &artifactView{URL: a.URL, Title: title, Opened: !a.Published, More: len(as) - 1}
	}
	if !live {
		return h
	}
	since, _ := time.Parse(time.ANSIC, strings.Join(strings.Fields(l.Start), " "))
	for _, t := range transcript.RunningTasks(conv, since, now) {
		h.Tasks = append(h.Tasks, taskText(t, now))
	}
	for _, s := range transcript.SubagentsOf(conv) {
		if transcript.SubagentRunning(s, since, now) {
			h.Agents = append(h.Agents, agentText(s.Name, s.Started, now))
		}
	}
	for _, s := range transcript.CodexSubagentsOf(conv) {
		if transcript.CodexSubagentRunning(s, conv.CodexBusy, now) {
			var started time.Time
			if t, err := time.Parse(time.RFC3339Nano, s.Conv.FirstTimestamp); err == nil {
				started = t
			}
			h.Agents = append(h.Agents, agentText(s.Name, started, now))
		}
	}
	return h
}

// taskText is a running task as one line: its kind, what it runs, and for
// how long.
func taskText(t transcript.BgTask, now time.Time) string {
	text := cut(strings.Join(strings.Fields(transcript.CleanText(t.Desc)), " "), 120)
	if t.Kind != "" {
		text = transcript.CleanText(t.Kind) + ": " + text
	}
	if at, err := time.Parse(time.RFC3339, t.Started); err == nil {
		text += " · " + shortAgo(max(now.Sub(at), 0))
	}
	return text
}

func agentText(name string, started, now time.Time) string {
	text := cut(strings.Join(strings.Fields(transcript.CleanText(name)), " "), 120)
	if text == "" {
		text = "subagent"
	}
	if !started.IsZero() {
		text += " · " + shortAgo(max(now.Sub(started), 0))
	}
	return text
}

// queuedViews is the messages conv has queued and not taken in yet, drawn
// after the latest message as the TUI preview draws them: only while it
// runs a turn (busy, or waiting on a prompt in one), since an idle session
// takes a message in as it arrives.
func queuedViews(conv transcript.Conversation, status string) []msgView {
	if status != "busy" && status != "waiting" {
		return nil
	}
	var out []msgView
	for _, q := range conv.QueuedNow() {
		text := transcript.CleanText(q.Text)
		v := msgView{Kind: "you", Who: "You", Queued: true}
		if from, body, ok := transcript.PeerParts(text); ok {
			text = body
			if from != remoteSender && from != transcript.CcsSender {
				v.Kind, v.Who = "peer", "From "+from
			}
		}
		text = transcript.StripImageNote(transcript.StripArtifactNotice(text))
		v.Segments = segments(text)
		v.Lines = strings.Count(text, "\n") + 1
		if len(v.Segments) == 0 {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, q.Ts); err == nil {
			v.Time = t.Local().Format("15:04")
		}
		out = append(out, v)
	}
	return out
}

// peerLabel is what a sent message's bubble says of its other end.
type peerLabel struct {
	To      string
	Arrived bool
}

// sentLabels is, by message index, the other end of each message conv
// sent: the session whose transcript holds the same text (arrived), else
// the live session on the socket it was sent to; names are each session's
// as the page lists it (names), else its topic.
func sentLabels(conv transcript.Conversation, convs []transcript.Conversation, live map[string]sessions.LiveSession, names map[string]string) map[int]peerLabel {
	var sent []transcript.PeerRef
	for _, p := range conv.Peers {
		if p.Sent {
			sent = append(sent, p)
		}
	}
	if len(sent) == 0 {
		return nil
	}
	recipients := map[string]string{} // peer key -> the session holding it
	topics := map[string]string{}
	for _, c := range convs {
		topics[c.SessionID] = transcript.ShortTopic(c)
		for _, p := range c.Peers {
			if !p.Sent {
				recipients[p.Key] = c.SessionID
			}
		}
	}
	nameOf := func(id string) string {
		if n := names[id]; n != "" {
			return transcript.CleanText(n)
		}
		return topics[id]
	}
	out := map[int]peerLabel{}
	for _, p := range sent {
		if id := recipients[p.Key]; id != "" && id != conv.SessionID {
			if n := nameOf(id); n != "" {
				out[p.Idx] = peerLabel{To: n, Arrived: true}
				continue
			}
		}
		if id := sessionOnSocket(p.Addr, live); id != "" {
			if n := nameOf(id); n != "" {
				out[p.Idx] = peerLabel{To: n}
			}
		}
	}
	return out
}

// sessionOnSocket is the live session listening on a uds:/…/<pid>.sock
// address.
func sessionOnSocket(addr string, live map[string]sessions.LiveSession) string {
	if !strings.HasPrefix(addr, "uds:") {
		return ""
	}
	pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(strings.TrimPrefix(addr, "uds:")), ".sock"))
	if err != nil || pid <= 0 {
		return ""
	}
	for id, l := range live {
		if l.PID == pid {
			return id
		}
	}
	return ""
}

// labelSent puts labels on the sent bubbles among views, fold steps too.
func labelSent(views []msgView, labels map[int]peerLabel) {
	for i := range views {
		labelSent(views[i].Steps, labels)
		v := &views[i]
		if v.Kind != "sent" || v.Idx < 0 {
			continue
		}
		l, ok := labels[v.Idx]
		if !ok {
			continue
		}
		v.Who, v.Arrived = "To "+l.To+v.note, l.Arrived
	}
}
