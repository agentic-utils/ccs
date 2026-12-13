package tui

import (
	"hash/maphash"
	"slices"
	"strconv"
	"strings"

	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Folded steps: without a search, and unless ^T S shows them, the preview
// folds the steps of each turn (tool calls, the agent's messages between
// them, harness and channel notes) into one dim "▸ N steps" line, as Claude
// Code's terminal leaves a finished turn: the prompt, then the reply.
//
// The preview is a run of items in drawing order (each message, with the
// tool calls placed before it). Anchors split it into stretches: the user's
// own messages, messages between sessions (From, To, teammates), an answered
// question and a turn's end (✻). Within a stretch, notes before its first
// step stay (what started the turn), and of the rest only one item shows:
// the stretch's last message from the agent once an anchor has closed it,
// or its latest item while it's still the last (a running turn, so you see
// what it's doing). The rest fold into a line at the first one hidden,
// once there are minFold. Folding only hides: ^T S shows every step, and a
// click on a fold line opens or closes that one (OpenSteps).

// minFold is the fewest steps worth a fold line: one step is no shorter folded.
const minFold = 2

// foldScheme marks a fold line: its text is a link to foldScheme+id, which
// clickPreview reads back and ^O never lists.
const foldScheme = "ccs-fold:"

type stepKind int

const (
	stepAnchor stepKind = iota // the user's own, between sessions, a question's answer, a turn's end
	stepNote                   // a harness or channel note
	stepReply                  // the agent's own message
	stepTool                   // a tool call
	stepNone                   // drawn as nothing (a question not answered yet)
)

// msgStep is how message msg takes part in folding, by the same tests
// buildPreviewRange draws it by.
func msgStep(msg transcript.Message) stepKind {
	text := transcript.CleanText(msg.Text)
	if msg.Role == "user" {
		text = transcript.StripArtifactNotice(text)
	}
	switch {
	case msg.Role == "sent":
		return stepAnchor
	case msg.Role == "channel":
		if _, ok := transcript.ChannelParts(text); ok {
			return stepNote
		}
		return stepReply
	case msg.Role != "user":
		return stepReply
	case teammateBlocks(text) != nil:
		return stepAnchor
	}
	if _, _, ok := transcript.PeerParts(text); ok {
		return stepAnchor
	}
	if _, _, ok := transcript.HarnessNote(text); ok {
		return stepNote
	}
	return stepAnchor // typed by the user
}

// toolStep is how tool call t of conv takes part in folding.
func toolStep(conv transcript.Conversation, t transcript.ToolUse) stepKind {
	switch {
	case askCall(conv, t):
		return stepNone
	case t.Took > 0, t.Ask > 0 && t.Ask <= len(conv.Asks):
		return stepAnchor
	}
	return stepTool
}

// foldMark is a fold line, drawn before the item at its place.
type foldMark struct {
	n    int  // the steps it holds
	id   int  // its stretch's first item's place, OpenSteps' key
	open bool // opened by a click: "▾", its steps drawn under it
}

// foldPlan is what folding hides of the items a build draws, by place (an
// item's place is the messages plus tool calls drawn before it, so it never
// moves as a conversation grows), and openAt, the message whose loop step
// draws the first item of the last stretch, still open (no anchor after it
// yet): a build carries on from there next time (-1 for none).
type foldPlan struct {
	hide   map[int]bool
	marks  map[int]foldMark
	openAt int
}

type foldItem struct {
	place, at int // its place, and the message whose loop step draws it
	kind      stepKind
}

// planFolds works out conv's folds over messages [start, to), with the
// tool calls from nextTool on placed among them as drawTools places them
// (the rest too when to is the end). start is where a stretch begins: the
// first message, one after an anchor (cutBefore), or a resume point that
// planFolds itself chose (openAt).
func planFolds(conv transcript.Conversation, start, nextTool, to int) foldPlan {
	plan := foldPlan{hide: map[int]bool{}, marks: map[int]foldMark{}, openAt: -1}
	end := len(conv.Messages)
	var items []foldItem
	t := nextTool
	tools := func(upTo int) {
		for ; t < len(conv.Tools) && conv.Tools[t].At <= upTo; t++ {
			if k := toolStep(conv, conv.Tools[t]); k != stepNone {
				items = append(items, foldItem{upTo + t, upTo, k})
			}
		}
	}
	for i := start; i < to; i++ {
		tools(i)
		items = append(items, foldItem{i + t, i, msgStep(conv.Messages[i])})
	}
	if to == end {
		tools(end)
	}
	var run []foldItem
	runAt := make([]int, len(items)) // the loop step of the first item of each item's stretch (anchors: their own)
	for j, it := range items {
		runAt[j] = it.at
		if it.kind == stepAnchor {
			plan.fold(conv, run, true)
			run = run[:0]
			continue
		}
		if len(run) > 0 {
			runAt[j] = run[0].at
		}
		run = append(run, it)
	}
	if len(run) > 0 {
		if to == end {
			plan.openAt = resumeStep(items, runAt, run[0].at)
		}
		plan.fold(conv, run, to < end)
	}
	return plan
}

// resumeStep is the loop step a build carries on from to redraw the open
// stretch whose first item is drawn at step s: a step's tool calls come
// before its message, so step s may begin with the end of an earlier
// stretch (calls after the last reply, its turn end), and redrawing from
// there would start that stretch part way. Move back to the step its first
// item is drawn in until the step's first item starts a stretch or is an
// anchor.
func resumeStep(items []foldItem, runAt []int, s int) int {
	for {
		j := slices.IndexFunc(items, func(it foldItem) bool { return it.at == s })
		if j < 0 || runAt[j] >= s {
			return s
		}
		s = runAt[j]
	}
}

// fold plans one stretch: closed once an anchor follows it.
func (p *foldPlan) fold(conv transcript.Conversation, run []foldItem, closed bool) {
	if len(run) == 0 {
		return
	}
	id := run[0].place
	k := 0
	for k < len(run) && run[k].kind == stepNote {
		k++ // what started the turn: a task notification, a PR event
	}
	rest := run[k:]
	if len(rest)-1 < minFold {
		return
	}
	keep := len(rest) - 1
	if closed {
		for j := len(rest) - 1; j >= 0; j-- {
			if rest[j].kind == stepReply {
				keep = j
				break
			}
		}
	}
	first := 0
	if keep == 0 {
		first = 1
	}
	open := conv.OpenSteps[id]
	p.marks[rest[first].place] = foldMark{n: len(rest) - 1, id: id, open: open}
	if open {
		return
	}
	for j, it := range rest {
		if j != keep {
			p.hide[it.place] = true
		}
	}
}

// foldLine draws mark: a dim "▸ 12 steps" (▾ while opened), a link that
// clickPreview reads as its id.
func foldLine(mark foldMark) string {
	glyph := "▸"
	if mark.open {
		glyph = "▾"
	}
	word := "steps"
	if mark.n == 1 {
		word = "step"
	}
	return "\033[90m  " + hyperlink(foldScheme+strconv.Itoa(mark.id), glyph+" "+strconv.Itoa(mark.n)+" "+word) + "\033[0m"
}

// foldIn is the id of the fold line line is, if it is one.
func foldIn(line string) (int, bool) {
	_, rest, ok := strings.Cut(line, "\x1b]8;;"+foldScheme)
	if !ok {
		return 0, false
	}
	digits := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789"))]
	id, err := strconv.Atoi(digits)
	return id, err == nil
}

// foldSum stands for conv's fold state in its preview's key and resume
// point: 0 when nothing folds, else changing with every fold opened.
func foldSum(conv transcript.Conversation) uint64 {
	if !conv.FoldSteps {
		return 0
	}
	sum := uint64(1)
	for id, open := range conv.OpenSteps {
		if !open {
			continue
		}
		var h maphash.Hash
		h.SetSeed(previewSeed)
		h.WriteString(strconv.Itoa(id))
		sum += h.Sum64()
	}
	return sum
}

// anchorMsg: msg is an anchor, so a stretch starts after it.
func anchorMsg(msg transcript.Message) bool { return msgStep(msg) == stepAnchor }

// toggleSteps is ^T S: every step shown, or folded again.
func (m *model) toggleSteps() {
	m.foldSteps = !m.foldSteps
	m.previewScroll = 0 // every turn moves: back to the newest
	saveSettings(m.settings())
}

// toggleStepFold opens or closes the selected session's fold id (a click on its
// line), keeping that line where it was on the screen: what it holds is
// drawn under it, so the lines below it grow or shrink by as much.
func (m *model) toggleStepFold(id int) {
	if len(m.filtered) == 0 {
		return
	}
	below := func() int {
		lines := m.previewLines()
		for i := len(lines) - 1; i >= 0; i-- {
			if f, ok := foldIn(lines[i]); ok && f == id {
				return len(lines) - i
			}
		}
		return -1
	}
	was := below()
	sid := m.filtered[m.cursor].conv.SessionID
	if m.openSteps == nil {
		m.openSteps = openFolds{}
	}
	open := m.openSteps[sid]
	if open == nil {
		open = map[int]bool{}
		m.openSteps[sid] = open
	}
	if open[id] {
		delete(open, id)
	} else {
		open[id] = true
	}
	stats.Record("tui.open_steps", stats.Mouse)
	if now := below(); was >= 0 && now >= 0 {
		m.previewScroll = min(max(0, m.previewScroll+now-was), m.maxPreviewScroll())
	}
}

// openFolds is the folds opened by a click: per session id, by fold id.
type openFolds map[string]map[int]bool
