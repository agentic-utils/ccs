package decisions

import (
	"fmt"
	"strings"

	"github.com/agentic-utils/ccs/internal/transcript"
)

// Markdown is d as a section of a document others read, such as an ADR: what
// was decided, by a person or an agent, with no session name or folder in it.
func (d Decision) Markdown() string {
	var b strings.Builder
	para := func(name, text string) {
		if text != "" {
			fmt.Fprintf(&b, "**%s:** %s\n\n", name, text)
		}
	}
	who := "a person"
	if d.By == ByAgent {
		who = "an agent"
		agent := []string{}
		for _, s := range []string{d.Agent, transcript.ShortModel(transcript.Conversation{ActiveModel: d.Model})} {
			if s != "" {
				agent = append(agent, s)
			}
		}
		if len(agent) > 0 {
			who += " (" + strings.Join(agent, ", ") + ")"
		}
	}
	fmt.Fprintf(&b, "## %s\n\nDecided on %s by %s.\n\n", d.Title, d.At.Local().Format("2 January 2006"), who)
	if d.ChangedBy != "" {
		b.WriteString("Changed since.\n\n")
	}
	para("About", d.Subject)
	para("Context", d.Context)
	para("Question", d.Question)
	if len(d.Options) > 0 {
		b.WriteString("**Options:**\n\n")
		for _, o := range d.Options {
			label := "- " + o.Label
			if o.Chosen {
				label = "- **" + o.Label + "** (chosen)"
			}
			if o.Description != "" {
				label += ": " + strings.Join(strings.Fields(o.Description), " ")
			}
			b.WriteString(label + "\n")
		}
		b.WriteByte('\n')
	}
	para("Decision", strings.Join(d.Chosen(), "; "))
	para("Why", d.Why)
	para("Link", d.Link)
	return strings.TrimRight(b.String(), "\n") + "\n"
}
