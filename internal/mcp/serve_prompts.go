package mcp

// Prompts held for the page. `ccs hook permission` (hook.go) connects to
// hookSockPath for each permission prompt or AskUserQuestion menu, and the
// prompt waits here until the page (or ccs on the Mac) answers it, it's
// answered in its tab, the hook goes away (its session ended, or Claude
// Code's own limit on the hook passed), or a --hook-wait set on purpose runs
// out: then it's let go to its tab. There is no limit unless one is set.
// Claude Code shows the same menu in its tab all the while. Letting go sends
// no decision, so Claude Code shows the prompt as usual; nothing
// here ever denies or allows on its own. The answer goes back on the hook's
// own connection, so it settles that prompt and no other.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/agentic-utils/ccs/internal/transcript"
)

type heldPrompt struct {
	id    string
	nonce string // the hook's, echoed on each line back
	req   hookRequest
	at    time.Time
	reply chan hookReply // buffered: one answer
	// The session's statusUpdatedAt (epoch ms) when it was first seen
	// waiting on this prompt (-1 when its file had no time); 0 until then. Claude Code shows the menu in
	// its tab too, and a later status (or another wait) means it was
	// answered there (Holder.Reconcile).
	waitAt atomic.Int64
	// pid is the session's claude process as last seen in a scan (0 until
	// then): a session missing from a scan (its file unreadable, or caught
	// mid-rewrite) is unknown, and only this pid having exited ends it.
	pid      atomic.Int64
	start    atomic.Int64  // pid's start time (unix seconds) when read; 0 unknown
	drop     chan struct{} // closed (once it's taken from the book) to let it go with no decision
	dropOnce sync.Once
	why      string // why it was dropped, set before drop is closed
}

// letGoNow closes p.drop once, so every waiter on it wakes; the caller must
// have taken p from the book (so no answer can be on its way).
func (p *heldPrompt) letGoNow(why string) {
	p.dropOnce.Do(func() {
		p.why = why
		close(p.drop)
	})
}

type promptBook struct {
	sync.Mutex
	m map[string]*heldPrompt
}

func (b *promptBook) add(p *heldPrompt) {
	b.Lock()
	defer b.Unlock()
	if b.m == nil {
		b.m = map[string]*heldPrompt{}
	}
	b.m[p.id] = p
}

// take removes the prompt, so it's answered at most once.
func (b *promptBook) take(id string) *heldPrompt {
	b.Lock()
	defer b.Unlock()
	p := b.m[id]
	delete(b.m, id)
	return p
}

func (b *promptBook) get(id string) *heldPrompt {
	b.Lock()
	defer b.Unlock()
	return b.m[id]
}

// list is the prompts held, oldest first, for session (all when "").
func (b *promptBook) list(session string) []*heldPrompt {
	b.Lock()
	defer b.Unlock()
	var out []*heldPrompt
	for _, p := range b.m {
		if session == "" || p.req.SessionID == session {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// listenHooks makes this ccs serve the owner of the hold (both sockets),
// taking over from a TUI that holds them; another ccs serve refuses. It
// returns a stop function. listenControl is the same: the holder opens both.
func (s *server) listenHooks() (func(), error) { return s.ownHold() }

func (s *server) listenControl() (func(), error) { return s.ownHold() }

func (s *server) ownHold() (func(), error) {
	if s.hold.Owns() {
		return func() {}, nil
	}
	if err := s.hold.Listen(true); err != nil {
		if errors.Is(err, ErrHeldElsewhere) {
			return nil, fmt.Errorf("another ccs serve already answers prompts on %s (%v)", hookSockPath(), err)
		}
		return nil, err
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		s.reconcileLoop(stop)
	}()
	return sync.OnceFunc(func() {
		close(stop)
		// Hooks can retry with the next owner immediately. A scan already
		// in progress must finish before we reuse this server.
		s.hold.Handoff("ccs serve stopped")
		<-done
	}), nil
}

// reconcilePeriod is how often a holder checks its prompts' sessions.
var reconcilePeriod = 2 * time.Second

// reconcileLoop drops held prompts their session settled in its tab
// (Holder.Reconcile), while ccs serve holds prompts.
func (s *server) reconcileLoop(stop <-chan struct{}) {
	t := time.NewTicker(reconcilePeriod)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if s.hold.Owns() && len(s.hold.List()) > 0 {
				live := liveSessions()
				select {
				case <-stop:
					return
				default:
					s.hold.Reconcile(live)
				}
			}
		}
	}
}

func dirOf(path string) string {
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		return path[:i]
	}
	return "."
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// promptView is a held prompt as the page shows it.
type promptView struct {
	ID, Session, Name, Tool, Summary, Input, Age string
	Questions                                    []questionView // AskUserQuestion's; none for a permission prompt
	Options                                      []HeldOption   // a permission prompt's menu: Yes, don't ask again, No
}

type questionView struct {
	Key, Question, Header string
	Multi                 bool
	Options               []optionView
}

type optionView struct{ Label, Description, Preview string }

type askInput struct {
	Questions []struct {
		Question    string `json:"question"`
		Header      string `json:"header"`
		MultiSelect bool   `json:"multiSelect"`
		Options     []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
			Preview     string `json:"preview"`
		} `json:"options"`
	} `json:"questions"`
}

// Both permission pages use the original command. A summary loses shell whitespace.
func permissionText(req hookRequest) string {
	var in struct {
		Command string `json:"command"`
	}
	if req.ToolName != "Bash" || json.Unmarshal(req.ToolInput, &in) != nil || in.Command == "" {
		return transcript.CleanText(transcript.ToolSummary(req.ToolInput))
	}
	var b strings.Builder
	for _, r := range in.Command {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		}
	}
	return b.String()
}

func (s *server) promptViews(session string, names map[string]string) []promptView {
	var out []promptView
	for _, p := range s.prompts.list(session) {
		at := p.at // the session's own wait, when that's older: one taken over from another ccs isn't new
		if w := time.UnixMilli(p.waitAt.Load()); w.UnixMilli() > 0 && w.Before(at) {
			at = w
		}
		v := promptView{ID: p.id, Session: p.req.SessionID, Name: names[p.req.SessionID], Tool: p.req.ToolName,
			Age: shortAgo(max(s.now().Sub(at), 0))}
		if v.Name == "" {
			v.Name = shortID(p.req.SessionID)
		}
		if p.req.ToolName == "AskUserQuestion" {
			var in askInput
			json.Unmarshal(p.req.ToolInput, &in)
			for i, q := range in.Questions {
				qv := questionView{Key: "q" + strconv.Itoa(i), Question: transcript.CleanText(q.Question), Header: transcript.CleanText(q.Header), Multi: q.MultiSelect}
				for _, o := range q.Options {
					qv.Options = append(qv.Options, optionView{transcript.CleanText(o.Label), transcript.CleanText(o.Description), transcript.CleanText(o.Preview)})
				}
				v.Questions = append(v.Questions, qv)
			}
		} else {
			v.Summary = permissionText(p.req)
			v.Options = permOptions(p.req)
			var pretty any
			if json.Unmarshal(p.req.ToolInput, &pretty) == nil {
				b, _ := json.MarshalIndent(pretty, "", "  ")
				v.Input = transcript.CleanText(string(b))
			}
		}
		out = append(out, v)
	}
	return out
}

// promptDecision turns the page's choice into the reply: allow (for an
// AskUserQuestion, with the chosen labels, each one of its options), deny,
// or let it go to the Mac (no decision). The hook checks the answers again
// against its own input and builds what it gives Claude Code itself.
// noteSaid is a note as the confirm and done pages show it.
func noteSaid(note string) string {
	if note == "" {
		return ""
	}
	return " (note: " + note + ")"
}

func promptDecision(p *heldPrompt, choice string, answers map[string][]string, other map[string]bool, notes map[string]string, who string) (hookReply, string, error) {
	switch choice {
	case "mac": // back to its tab: Claude Code shows its menu there anyway, so this only stops offering it here
		if p.req.Agent == transcript.KindAgy || p.req.Agent == transcript.KindCodex {
			return hookReply{}, "Sent it back to its tab, where " + p.req.Agent + " now shows it.", nil
		}
		return hookReply{}, "Stopped offering it here; it's in its tab.", nil
	case choiceDeny:
		// A permission prompt's No: its note (q0's) tells Claude what to do instead.
		note := ""
		if p.req.ToolName != "AskUserQuestion" {
			note = OtherText(notes["q0"])
		}
		return hookReply{Behavior: "deny", Message: denyMessage(who, note)}, fmt.Sprintf("Deny %s.%s", p.req.ToolName, noteSaid(note)), nil
	case choiceAllow:
		if p.req.ToolName == "AskUserQuestion" {
			return hookReply{}, "", errors.New("a question is answered by choosing its options")
		}
		return hookReply{Behavior: "allow"}, fmt.Sprintf("Allow %s: %s", p.req.ToolName, permissionText(p.req)), nil
	case "answer":
		if p.req.ToolName != "AskUserQuestion" {
			return hookReply{}, "", errors.New("only a question is answered with options")
		}
		var in askInput
		if json.Unmarshal(p.req.ToolInput, &in) != nil || len(in.Questions) == 0 {
			return hookReply{}, "", errors.New("couldn't read the question")
		}
		out, kept := map[string]string{}, map[string]string{}
		var said, others []string
		for i, q := range in.Questions {
			got := answers["q"+strconv.Itoa(i)]
			note := OtherText(notes["q"+strconv.Itoa(i)])
			if note != "" {
				kept[q.Question] = note
			}
			if other["q"+strconv.Itoa(i)] { // free text ("Other…") as its answer
				if len(got) != 1 || OtherText(got[0]) == "" {
					return hookReply{}, "", fmt.Errorf("type an answer for %q", q.Question)
				}
				text := OtherText(got[0])
				out[q.Question], others = text, append(others, q.Question)
				said = append(said, fmt.Sprintf("%s → %s%s", q.Question, text, noteSaid(note)))
				continue
			}
			var labels []string
			for _, o := range q.Options {
				labels = append(labels, o.Label)
			}
			if len(got) == 0 || (!q.MultiSelect && len(got) > 1) {
				return hookReply{}, "", fmt.Errorf("pick an answer for %q", q.Question)
			}
			for _, g := range got {
				if !slices.Contains(labels, g) {
					return hookReply{}, "", fmt.Errorf("%q isn't one of the options for %q", g, q.Question)
				}
			}
			out[q.Question] = strings.Join(got, ", ")
			said = append(said, fmt.Sprintf("%s → %s%s", q.Question, strings.Join(got, ", "), noteSaid(note)))
		}
		if len(kept) == 0 {
			kept = nil
		}
		return hookReply{Behavior: "allow", Answers: out, Other: others, Notes: kept}, "Answer:\n" + strings.Join(said, "\n"), nil
	}
	if n := alwaysIndex(choice); n > 0 {
		if _, label, ok := suggestionFor(p.req, n); ok {
			return hookReply{Behavior: "allow", Permission: n}, fmt.Sprintf("%s: %s", label, permissionText(p.req)), nil
		}
		return hookReply{}, "", errors.New("that \"don't ask again\" choice isn't one this prompt offers")
	}
	return hookReply{}, "", fmt.Errorf("unknown choice %q", choice)
}
