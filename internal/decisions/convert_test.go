package decisions

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestTitles(t *testing.T) {
	const green = "shop#12 (weekly stock report) is approved and green. Merge it?"
	for _, c := range []struct{ header, question, answer, want string }{
		{"Database", "Which one do we use?", "Postgres", "Database: Postgres"},
		{"Database:", "Which one do we use?", "A: Postgres", "Database: Postgres"},
		// Nothing alone: the question says what.
		{"Merge", green, "Merge now", "Merge now: shop#12 (weekly stock report) is approved and green"},
		{"Merge #12", green, "Yes", "Yes: shop#12 (weekly stock report) is approved and green"},
		{"Report", "Shall I send the weekly report to Sam?", "Yes", "Send the weekly report to Sam: yes"},
		{"Report", "Should we keep the weekly report?", "No, drop it", "Keep the weekly report: no, drop it"},
		{"Retries", "How many retries should a job get?", "3", "How many retries should a job get: 3"},
		{"Scope", "Which shops does the report cover?", "Both", "Which shops does the report cover: both"},
		{"Link", "The stock sheet has a public link. Keep it?", "Turn it off", "Turn it off: The stock sheet has a public link"},
		{"Next", "The import is slow on Mondays. What should I do?", "Hold", "Hold: The import is slow on Mondays"},
		// Enough alone.
		{"Next", "What now?", "Move the import to Sunday night", "Move the import to Sunday night"},
		{"", "What now?", "gRPC between the two shops only", "gRPC between the two shops only"},
		// Their own words keep the subject.
		{"Import", "When should it run?", "sunday night. Nobody is in then", "Import: sunday night"},
	} {
		d := Decision{Other: c.answer}
		if !strings.HasPrefix(c.answer, "sunday") {
			d = Decision{Options: []Option{{Label: c.answer, Chosen: true}, {Label: "Other one"}}}
		}
		if got := title(c.header, c.question, d); got != c.want {
			t.Errorf("%s / %s / %s:\n got %q\nwant %q", c.header, c.question, c.answer, got, c.want)
		}
	}
	long := title("Merge", strings.Repeat("The weekly stock report ", 20)+"is ready. Merge it?", Decision{Options: []Option{{Label: "Merge it", Chosen: true}}})
	if n := utf8.RuneCountInString(long); n > TitleMax || !strings.HasPrefix(long, "Merge it: The weekly") {
		t.Errorf("%d %q", n, long)
	}
	if got := title("Report", "Keep it?", Decision{Why: "Only until June. Then we look again."}); got != "Report: Only until June" {
		t.Errorf("a note alone: %q", got)
	}
}

func TestLead(t *testing.T) {
	for said, want := range map[string]string{
		"First thing. Second thing here. The import is **slow** on Mondays.": "Second thing here. The import is slow on Mondays.",
		"Long story.\n\nThe import is slow on Mondays.":                      "The import is slow on Mondays.",
		"Here are the choices, as I see them:":                               "",
		"I checked:\n- one\n- two":                                           "",
		"Some prose here first.\n\n| a | b |":                                "",
		"## The import and its problems":                                     "",
		"One question.":                                                      "",
		"":                                                                   "",
	} {
		if got := lead(said); got != want {
			t.Errorf("%q -> %q, want %q", said, got, want)
		}
	}
}

func TestAskedBack(t *testing.T) {
	for s, want := range map[string]bool{
		"why is it slow?": true, "Hmm, what does that cost?": true, "are you sure?": true,
		"can we just use Redis?": false, "Redis, why not?": false, "what Sam said": false, "do it on Sunday": false,
	} {
		if askedBack.MatchString(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func TestChooseLabelInsideAnother(t *testing.T) {
	q := transcript.AskQuestion{MultiSelect: true, Options: []transcript.AskOption{{Label: "Stock"}, {Label: "Stock, monthly"}, {Label: "Sales"}}}
	opts, other := choose(q, "Stock, monthly, Sales")
	if opts[0].Chosen || !opts[1].Chosen || !opts[2].Chosen || other != "" {
		t.Fatalf("%+v %q", opts, other)
	}
}
