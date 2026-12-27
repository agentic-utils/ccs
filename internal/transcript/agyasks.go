package transcript

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// agy's ask_question, kept as an Ask as Claude Code's AskUserQuestion is, so
// the preview, read_session and the bottom pane show it the same way.
// Measured with agy 1.5.29: the call is a PLANNER_RESPONSE tool call whose
// questions argument is a JSON string of [{question, options (labels),
// is_multi_select}], and its result, a GENERIC record written once it's
// answered, says "A1: <answer>" per question (several choices and any
// write-in joined by ", "). A call ccs answered (ccs hook agy-question) ends
// as an ERROR record whose error is agy's "tool call denied by pre-tool
// hook: " and the hook's reason, AgyAnsweredInCCS and the same A-lines.

// AgyAnsweredInCCS starts the reason ccs's agy hook refuses an ask_question
// with once the user answered it in ccs: the model reads it, and the
// transcript reader knows the answers by it.
const AgyAnsweredInCCS = "The user answered these questions in ccs instead (their answers follow; carry on with them and don't ask again):"

// AgyQuestion is one question of agy's ask_question, as its arguments give
// it.
type AgyQuestion struct {
	Question    string   `json:"question"`
	Options     []string `json:"options"`
	MultiSelect bool     `json:"is_multi_select"`
}

// AgyQuestions reads ask_question's questions argument: an array in a
// hook's input, the same array as a JSON string in agy's transcript.
func AgyQuestions(raw json.RawMessage) []AgyQuestion {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	var qs []AgyQuestion
	if json.Unmarshal(raw, &qs) != nil {
		return nil
	}
	out := qs[:0]
	for _, q := range qs {
		if strings.TrimSpace(q.Question) != "" {
			out = append(out, q)
		}
	}
	return out
}

// noteAgyAsk records an ask_question call as an Ask, and its place among the
// tool calls; false when it has no questions to show, for the caller to note
// it as any other call.
func noteAgyAsk(conv *Conversation, questions, id, ts string) bool {
	qs := AgyQuestions(json.RawMessage(questions))
	if len(qs) == 0 {
		return false
	}
	a := Ask{ID: id, At: len(conv.Messages), Ts: ts}
	for _, q := range qs {
		aq := AskQuestion{Question: q.Question, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			aq.Options = append(aq.Options, AskOption{Label: o})
		}
		a.Questions = append(a.Questions, aq)
	}
	conv.Asks = append(conv.Asks, a)
	conv.Tools = append(conv.Tools, ToolUse{At: a.At, Name: "AskUserQuestion", Arg: oneLine(a.Questions[0].Question), Ts: ts, Ask: len(conv.Asks)})
	return true
}

// agyAnswerLine is one "A<n>: answer" line of an ask_question's result.
var agyAnswerLine = regexp.MustCompile(`(?m)^A(\d+): ?(.*)$`)

// agyNote is the note ccs's hook puts after an answer.
var agyNote = regexp.MustCompile(` \(note: (.*)\)$`)

// noteAgyAnswer records the result of the ask_question call conv.Asks[i]:
// its answers, from agy's own result or ccs's refusal, else, for a call that
// failed otherwise (cancelled, refused by another hook), the error.
func noteAgyAnswer(conv *Conversation, i int, rec AgyRecord) {
	conv.Asks = append([]Ask(nil), conv.Asks...) // copies of the conversation share the slice
	a := &conv.Asks[i]
	// An earlier ask, so cleanSince doesn't see it: cleaned here.
	a.Answered, a.AnswerTs, a.AnswerAt = true, CleanText(rec.CreatedAt), len(conv.Messages)
	conv.Tools = append(conv.Tools, ToolUse{At: a.AnswerAt, Name: "AskUserQuestion", Ts: a.AnswerTs, Ask: i + 1, Answer: true})
	text := rec.Content
	if rec.Status == "ERROR" {
		text = rec.Error
		if text == "" {
			text = rec.Content
		}
		at := strings.Index(text, AgyAnsweredInCCS)
		if at < 0 {
			a.Failed = true
			a.Result = CleanText(strings.TrimSpace(text))
			return
		}
		a.InCCS = true
		text = text[at+len(AgyAnsweredInCCS):]
	}
	noteAnswerLines(a, text)
}

// noteAnswerLines reads "A<n>: answer" lines into a's answers (with ccs's
// notes split off when ccs answered it), else keeps the text as its result.
func noteAnswerLines(a *Ask, text string) {
	for _, m := range agyAnswerLine.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[1])
		if n < 1 || n > len(a.Questions) {
			continue
		}
		ans, notes := strings.TrimSpace(m[2]), ""
		if a.InCCS {
			if nm := agyNote.FindStringSubmatchIndex(ans); nm != nil {
				ans, notes = ans[:nm[0]], ans[nm[2]:nm[3]]
			}
		}
		a.Answers = append(a.Answers, AskAnswer{Number: n, Question: a.Questions[n-1].Question, Answer: CleanText(ans), Notes: CleanText(notes)})
	}
	if len(a.Answers) == 0 {
		a.Result = CleanText(strings.TrimSpace(text))
	}
}

// pendingAskQuestions is the questions of an agy or Codex session's last
// question call when it hasn't been answered yet and the user hasn't
// written since (Codex's asynchronous questions can be left unanswered).
func (c Conversation) pendingAskQuestions() []askQuestion {
	if len(c.Asks) == 0 {
		return nil
	}
	a := c.Asks[len(c.Asks)-1]
	if a.Answered {
		return nil
	}
	for _, m := range c.Messages[min(a.At, len(c.Messages)):] {
		if m.Role == "user" && !(c.Kind == KindCodex && CodexNotice(m.Text)) {
			return nil
		}
	}
	out := make([]askQuestion, 0, len(a.Questions))
	for _, q := range a.Questions {
		aq := askQuestion{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			aq.Options = append(aq.Options, struct {
				Label       string `json:"label"`
				Description string `json:"description"`
				Preview     string `json:"preview"`
			}{o.Label, o.Description, o.Preview})
		}
		out = append(out, aq)
	}
	return out
}
