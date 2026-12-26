package transcript

import (
	"encoding/json"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Both views fold runs of tools and accompanying notes between replies.
// Keep leading notifications and the latest activity of a running turn.

// MinFold is the fewest steps worth a fold line: one step is no shorter folded.
const MinFold = 2

// StepKind is how an item takes part in folding.
type StepKind int

const (
	StepAnchor StepKind = iota // the user's own, between sessions, a question's answer, a turn's end
	StepNote                   // a harness or channel note
	StepReply                  // the agent's own message
	StepTool                   // a tool call
	StepNone                   // drawn as nothing (a question not answered yet)
)

var (
	teammateMsg  = regexp.MustCompile(`(?s)<teammate-message([^>]*)>\n(.*?)\n?</teammate-message>`)
	teammateAttr = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// TeammateBlock is one teammate agent's part of a message: who, a short
// note (its summary or status), and what it said (empty for a bare status).
type TeammateBlock struct{ From, Note, Body string }

// TeammateBlocks splits a message from teammate agents (optionally after
// "Another Claude session sent a message:") into one block per sender. A
// JSON report's result becomes the body; a status with nothing to read
// (idle, shutdown…) has an empty body and a short note instead.
func TeammateBlocks(text string) []TeammateBlock {
	if !strings.Contains(text, "<teammate-message") {
		return nil
	}
	var out []TeammateBlock
	for _, m := range teammateMsg.FindAllStringSubmatch(text, -1) {
		b := TeammateBlock{From: "a teammate", Body: strings.TrimSpace(m[2])}
		for _, a := range teammateAttr.FindAllStringSubmatch(m[1], -1) {
			switch a[1] {
			case "teammate_id": // decoding can make a control (&#27;): clean after it
				b.From = DecodeClean(html.UnescapeString(a[2]))
			case "summary":
				b.Note = DecodeClean(html.UnescapeString(a[2]))
			}
		}
		var status map[string]any
		if strings.HasPrefix(b.Body, "{") && json.Unmarshal([]byte(b.Body), &status) == nil {
			str := func(k string) string { v, _ := status[k].(string); return DecodeClean(v) } // JSON \u001b decodes to ESC
			kind := strings.ReplaceAll(str("type"), "_", " ")
			b.Body = str("result")
			if b.Body == "" {
				b.Body = str("message")
			}
			note := kind
			for _, k := range []string{"summary", "subject", "reason", "idleReason", "failureReason"} {
				if v := str(k); v != "" && v != b.Body {
					note += " · " + v
					break
				}
			}
			b.Note = note
		}
		out = append(out, b)
	}
	return out
}

// MsgStep is how message msg takes part in folding, by the same tests the
// preview draws it by.
func MsgStep(msg Message) StepKind {
	text := CleanText(msg.Text)
	if msg.Role == "user" {
		text = StripArtifactNotice(text)
	}
	switch {
	case msg.Role == "sent":
		return StepAnchor
	case msg.Role == RoleCompact:
		return StepNote
	case msg.Role == "channel":
		if _, ok := ChannelParts(text); ok {
			return StepNote
		}
		return StepReply
	case msg.Role != "user":
		return StepReply
	case TeammateBlocks(text) != nil:
		return StepAnchor
	}
	if _, _, ok := PeerParts(text); ok {
		return StepAnchor
	}
	if _, ok := ShellParts(text); ok {
		return StepAnchor // a ! command and its output: the user's own
	}
	if _, _, ok := HarnessNote(text); ok {
		return StepNote
	}
	return StepAnchor // typed by the user
}

// AskCall: t is an AskUserQuestion call, not its answer, which is drawn
// in its place.
func AskCall(conv Conversation, t ToolUse) bool {
	return t.Ask > 0 && t.Ask <= len(conv.Asks) && !t.Answer
}

// ToolStep is how tool call t of conv takes part in folding.
func ToolStep(conv Conversation, t ToolUse) StepKind {
	switch {
	case AskCall(conv, t):
		return StepNone
	case t.Took > 0, t.Ask > 0 && t.Ask <= len(conv.Asks):
		return StepAnchor
	}
	return StepTool
}

// AnchorMsg: msg is an anchor, so a stretch starts after it.
func AnchorMsg(msg Message) bool { return MsgStep(msg) == StepAnchor }

// FoldItem is one item a view draws: its place (the messages plus tool
// calls drawn before it, so it never moves as a conversation grows), At,
// the message whose loop step draws it, and Tool, its index in conv.Tools
// (-1 for message At itself).
type FoldItem struct {
	Place, At, Tool int
	Kind            StepKind
}

// FoldItems is conv's items over messages [start, to), with the tool calls
// from nextTool on placed among them (a call at At comes before message At;
// those after the last message too when to is the end). Calls drawn as
// nothing (StepNone) are left out.
func FoldItems(conv Conversation, start, nextTool, to int) []FoldItem {
	end := len(conv.Messages)
	var items []FoldItem
	t := nextTool
	tools := func(upTo int) {
		for ; t < len(conv.Tools) && conv.Tools[t].At <= upTo; t++ {
			if k := ToolStep(conv, conv.Tools[t]); k != StepNone {
				items = append(items, FoldItem{upTo + t, upTo, t, k})
			}
		}
	}
	for i := start; i < to; i++ {
		tools(i)
		items = append(items, FoldItem{i + t, i, -1, MsgStep(conv.Messages[i])})
	}
	if to == end {
		tools(end)
	}
	return items
}

// FoldMark is a fold line, drawn before the item at its place.
type FoldMark struct {
	Runtime time.Duration
	N       int  // the steps it holds
	ID      int  // its stretch's first item's place, OpenSteps' key
	Open    bool // opened: its steps drawn under it
}

// FoldPlan is what folding hides of the items a build draws, by place:
// Hide the items hidden, In the place of the mark each grouped item folds
// into, Marks the fold lines, and OpenAt, the message whose loop step draws
// the first item of the last stretch, still open (no anchor after it yet):
// a build carries on from there next time (-1 for none).
type FoldPlan struct {
	Hide   map[int]bool
	In     map[int]int
	Marks  map[int]FoldMark
	OpenAt int
}

// PlanFolds works out conv's folds over messages [start, to), with the
// tool calls from nextTool on placed among them (the rest too when to is
// the end). start is where a stretch begins: the first message, one after
// an anchor, or a resume point PlanFolds itself chose (OpenAt). A fold
// whose id is in conv.OpenSteps is open: marked, nothing hidden.
func PlanFolds(conv Conversation, start, nextTool, to int) FoldPlan {
	plan := FoldPlan{Hide: map[int]bool{}, In: map[int]int{}, Marks: map[int]FoldMark{}, OpenAt: -1}
	end := len(conv.Messages)
	items := FoldItems(conv, start, nextTool, to)
	var run []FoldItem
	runAt := make([]int, len(items)) // the loop step of the first item of each item's stretch (anchors: their own)
	for j, it := range items {
		runAt[j] = it.At
		if it.Kind == StepAnchor || it.Kind == StepReply {
			plan.fold(conv, run, true)
			run = run[:0]
			continue
		}
		if len(run) > 0 {
			runAt[j] = run[0].At
		}
		run = append(run, it)
	}
	if len(run) > 0 {
		if to == end {
			plan.OpenAt = resumeStep(items, runAt, run[0].At)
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
func resumeStep(items []FoldItem, runAt []int, s int) int {
	for {
		j := slices.IndexFunc(items, func(it FoldItem) bool { return it.At == s })
		if j < 0 || runAt[j] >= s {
			return s
		}
		s = runAt[j]
	}
}

// fold plans one stretch: closed once an anchor follows it.
func (p *FoldPlan) fold(conv Conversation, run []FoldItem, closed bool) {
	if len(run) == 0 {
		return
	}
	id := run[0].Place
	k := 0
	for k < len(run) && run[k].Kind == StepNote {
		k++ // what started the turn: a task notification, a PR event
	}
	rest := run[k:]
	if !closed && len(rest) > 0 {
		rest = rest[:len(rest)-1]
	}
	if len(rest) < MinFold {
		return
	}
	open := conv.OpenSteps[id]
	at := rest[0].Place
	p.Marks[at] = FoldMark{Runtime: groupedRuntime(conv, rest), N: len(rest), ID: id, Open: open}
	for _, it := range rest {
		if !open {
			p.Hide[it.Place] = true
		}
		p.In[it.Place] = at
	}
}

// AskAnswerText is an answered question as the preview and ccs serve's page
// draw it: a title, then a line per question (its answer and notes, or,
// declined, its options), and last how it was answered when a hook did.
// who is who asked: Claude, Codex or agy.
func AskAnswerText(a Ask, who string) (title string, lines []string) {
	title, lines = "Answered "+who+"'s questions:", []string{}
	switch {
	case a.Failed:
		title = "Declined to answer " + who + "'s questions:"
		for _, q := range a.Questions {
			labels := make([]string, len(q.Options))
			for i, o := range q.Options {
				labels[i] = o.Label
			}
			line := "· " + q.Question
			if len(labels) > 0 {
				line += " (" + strings.Join(labels, " / ") + ")"
			}
			lines = append(lines, line)
		}
	case len(a.Answers) == 0:
		if r := strings.Join(strings.Fields(a.Result), " "); r != "" {
			lines = append(lines, Truncate(r, 200))
		}
	default:
		for _, x := range a.Answers {
			ans := x.Answer
			if ans == "" {
				ans = "(no option selected)"
			}
			line := "· " + x.Question + " → " + ans
			if x.Notes != "" {
				line += " · notes: " + x.Notes
			}
			lines = append(lines, line)
		}
	}
	switch {
	case a.HookAllowed:
		lines = append(lines, "Allowed by PermissionRequest hook")
	case a.InCCS:
		lines = append(lines, "Answered in ccs, through its hook")
	}
	return title, lines
}

// Completed tools arrive in end-time order. Walk backwards and merge
// overlapping intervals, leaving any gaps between calls out of the total.
func groupedRuntime(conv Conversation, items []FoldItem) time.Duration {
	var total time.Duration
	var left, right, previous time.Time
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind != StepTool {
			return 0
		}
		tool := conv.Tools[it.Tool]
		if tool.Runtime <= 0 {
			return 0
		}
		end, err := time.Parse(time.RFC3339Nano, tool.Ts)
		if err != nil || end.IsZero() || (i < len(items)-1 && end.After(previous)) {
			return 0
		}
		previous = end
		start := end.Add(-tool.Runtime)
		if i == len(items)-1 || end.Before(left) {
			total += right.Sub(left)
			left, right = start, end
		} else if start.Before(left) {
			left = start
		}
	}
	return total + right.Sub(left)
}
