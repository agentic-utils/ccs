package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/decisions"
)

const decisionsUsage = `usage: ccs decisions [words and filters] [--full | --json | --markdown] [--limit 20 | --all]

What was decided in your sessions, by you or by an agent, newest first. Words
search everything a decision says, options nobody took included, in any order.
Filters: in:<folder> age:<7d kind:codex by:you by:agents session:<name>
is:goahead; a - in front leaves out what matches. One match is shown in full.

  --full       each in full: why it came up, the options, the reason
  --json       everything kept about each, for scripts
  --markdown   a section each, to paste into an ADR; session names are left out
  --limit N    at most N (default 20)
  --all        every match
`

// readRecord brings the record up to date first; stubbed in tests.
var readRecord = decisions.Read

// RunDecisions is `ccs decisions`. Its flags are read by hand, since a
// filter to leave out (-by:you) starts with a dash too.
func RunDecisions(args []string, stdout, stderr io.Writer) int {
	var words []string
	format, limit := "", 20
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--help" || a == "-h":
			fmt.Fprint(stdout, decisionsUsage)
			return 0
		case a == "--full" || a == "--json" || a == "--markdown":
			if format != "" && format != a {
				fmt.Fprintf(stderr, "ccs decisions: %s or %s, not both\n", format, a)
				return 2
			}
			format = a
		case a == "--all":
			limit = 0
		case a == "--limit" || strings.HasPrefix(a, "--limit="):
			v, ok := strings.CutPrefix(a, "--limit=")
			if !ok && i+1 < len(args) {
				i++
				v = args[i]
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				fmt.Fprintln(stderr, "ccs decisions: --limit takes a number, 1 or more")
				return 2
			}
			limit = n
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(stderr, "ccs decisions: unknown flag %s\n\n%s", a, decisionsUsage)
			return 2
		default:
			words = append(words, a)
		}
	}
	if decisions.Stamp() == "" {
		fmt.Fprintln(stderr, "reading your past sessions for the first time, about 10 seconds for 10 GB...")
	}
	if r, err := readRecord(nil); err != nil {
		fmt.Fprintln(stderr, "ccs decisions: the latest answers may be missing:", err)
	} else if r.Busy {
		fmt.Fprintln(stderr, "another ccs is still reading your sessions: the latest answers may be missing")
	}
	query := strings.Join(words, " ")
	found, total, hidden, err := searchDecisions(query, limit)
	if err != nil {
		fmt.Fprintln(stderr, "ccs decisions: some of the record can't be read:", err)
		if total == 0 {
			return 1
		}
	}
	switch format {
	case "--json":
		data, err := json.MarshalIndent(found, "", "  ")
		if err != nil {
			fmt.Fprintln(stderr, "ccs decisions:", err)
			return 1
		}
		fmt.Fprintln(stdout, string(data))
	case "--markdown":
		for i, d := range found {
			if i > 0 {
				fmt.Fprintln(stdout)
			}
			fmt.Fprint(stdout, d.Markdown())
		}
	default:
		for i, d := range found {
			if format == "--full" || total == 1 {
				if i > 0 {
					fmt.Fprintln(stdout)
				}
				fmt.Fprint(stdout, decisionText(d, "you"))
				continue
			}
			who := d.Who()
			if d.By == decisions.ByUser && d.Session != "" {
				who += ", in " + d.Session
			}
			if d.ChangedBy != "" {
				who += " · changed since"
			}
			fmt.Fprintf(stdout, "%s\n  %s · %s · id %s\n", d.Title, d.At.Local().Format("2 Jan 2006"), who, d.ID)
		}
		if total == 0 {
			fmt.Fprintln(stdout, "no decisions match")
		}
	}
	// What's left out goes to stderr, so a pipe gets only decisions.
	if total > len(found) {
		fmt.Fprintf(stderr, "\n%d of %d shown: --all for every one\n", len(found), total)
	}
	if hidden > 0 {
		fmt.Fprintln(stderr, goAheadsLeftOut(hidden))
	}
	return 0
}

func goAheadsLeftOut(n int) string {
	what := "go-aheads"
	if n == 1 {
		what = "go-ahead"
	}
	return fmt.Sprintf("%d %s (such as \"Merge now\") not listed: is:goahead shows them", n, what)
}

// searchDecisions is the first limit (0: all) decisions query finds, newest
// first, how many it finds in all, and how many go-aheads it left out.
func searchDecisions(query string, limit int) (found []decisions.Decision, total, goAheads int, err error) {
	ds, err := decisions.Load()
	es, goAheads := decisions.Search(decisions.Index(ds), decisions.ParseQuery(query), time.Now())
	total = len(es)
	if limit > 0 && len(es) > limit {
		es = es[:limit]
	}
	found = make([]decisions.Decision, len(es))
	for i, e := range es {
		found[i] = e.Decision
	}
	return found, total, goAheads, err
}

const (
	searchDefault = 5
	searchMost    = 20
)

var searchDecisionsTool = map[string]any{
	"name": "search_decisions",
	"description": "Search what was already decided on this machine, in any session: the user's answers to sessions' questions and the choices agents logged, each with why it came up, the options, what was chosen, why and by whom. " +
		"Worth a look before asking the user something they may have settled already, or when you need to know why something is the way it is. " +
		"An earlier answer was given for its own situation: if yours differs, ask as you otherwise would. One marked changed since no longer holds; read the one that replaced it.",
	"inputSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "words that must all start a word somewhere in the decision, options not taken included, in any order: use one or two telling words (\"postgres\"), not a sentence. Filters: in:<folder> age:<30d by:user by:agents kind:claude|codex|agy session:<name>; - in front leaves out what matches. A decision's id finds that one"},
			"limit": map[string]any{"type": "integer", "description": "at most this many, newest first; default 5, at most 20"},
		},
		"required": []string{"query"},
	},
}

func init() { mcpTools = append(mcpTools, searchDecisionsTool) }

func searchDecisionsCall(raw json.RawMessage) (string, error) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	if strings.TrimSpace(a.Query) == "" {
		return "", errors.New("query is required: a word or two the decision would have in it")
	}
	if a.Limit <= 0 {
		a.Limit = searchDefault
	}
	found, total, hidden, err := searchDecisions(a.Query, min(a.Limit, searchMost))
	if err != nil && total == 0 {
		return "", fmt.Errorf("the record of decisions can't be read: %v", err)
	}
	var b strings.Builder
	switch {
	case total == 0:
		b.WriteString("no decision matches: try fewer words, or the start of one. That nothing is recorded doesn't mean nothing was decided.")
	case total > len(found):
		fmt.Fprintf(&b, "%d of %d, newest first:\n\n", len(found), total)
	}
	for i, d := range found {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(decisionText(d, "the user"))
	}
	if hidden > 0 {
		b.WriteString("\n" + goAheadsLeftOut(hidden) + "\n")
	}
	if err != nil {
		fmt.Fprintf(&b, "\nsome of the record can't be read, so there may be more: %v\n", err)
	}
	return b.String(), nil
}
