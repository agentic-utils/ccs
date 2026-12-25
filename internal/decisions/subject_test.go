package decisions

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAbout(t *testing.T) {
	for _, c := range []struct{ name, title, context, question, want string }{
		{"asks in full", "Retries: 3", "", "The import runs hourly. How many times should a failed stock import retry before it alerts anyone?",
			"How many times should a failed stock import retry before it alerts anyone?"},
		{"it needs what came before", "Hold them", "", "The new shelf labels for the garden shop arrived a week early. Hold them?",
			"The new shelf labels for the garden shop arrived a week early. Hold them?"},
		{"the header names it", "Label printer: old driver", "", "Which driver now?", "Label printer: which driver now?"},
		{"a paragraph for a sentence", "Tables: two", "", "How should the reporting service get the returns data for the dashboard? It reads five tables today, and three of them are order files. The rest hold tickets.",
			"How should the reporting service get the returns data for the dashboard?"},
		{"a quoted message isn't the question", "Send it", "", "The reply to Priya is ready: \"" + strings.Repeat("Is the count still done by hand? ", 5) + "\" Send it?",
			"The reply to Priya is ready: … Send it?"},
		{"no question", "Kept the cache", "", "", "Kept the cache"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Decision{Title: c.title, Context: c.context, Question: c.question, By: ByUser, Options: []Option{{Label: "old driver", Chosen: true}}}
			if got := d.About(112); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
	d := Decision{Title: "Kept for 30 days", Subject: "Checkout: how long carts are kept", By: ByAgent}
	if d.About(112) != d.Subject || d.Answer() != d.Title {
		t.Errorf("its own subject, then its title: %q, %q", d.About(112), d.Answer())
	}
}

// Never past the limit, never empty, and never cut inside a word.
func TestAboutFits(t *testing.T) {
	q := "The nightly stock count (shop#212) reads five tables, three of them order files, and the other two hold tickets with names in them. Should I narrow it before Monday, when the shops open again and everybody starts to use the new dashboard at once?"
	for limit := 30; limit < 260; limit++ {
		got := Decision{Title: "Count: narrow it", Question: q, By: ByUser}.About(limit)
		if n := utf8.RuneCountInString(got); got == "" || n > limit {
			t.Fatalf("%d: %d characters: %q", limit, n, got)
		}
		for _, w := range strings.Fields(got) {
			if w = strings.Trim(w, "….,?()"); w != "" && !strings.Contains(strings.ToLower(q), strings.ToLower(w)) && w != "Count:" {
				t.Fatalf("%d: %q isn't a word of it: %q", limit, w, got)
			}
		}
	}
}

func TestParagraphs(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("The count reads one more table every night. ", 9))
	got := Decision{Question: "**First** part.\n\n" + long + " Should it stop?"}.Paragraphs()
	if got[0] != "First part." || got[len(got)-1] != "Should it stop?" || got[len(got)-2] != "" {
		t.Errorf("%q", got)
	}
}

// Questions asked together stay together, in the order they were asked.
func TestAskedOrderKept(t *testing.T) {
	was, dir := Dir, t.TempDir()
	Dir = func() string { return dir }
	t.Cleanup(func() { Dir = was })
	at := time.Now().UTC().Truncate(time.Second)
	var ds []Decision
	for _, id := range []string{"z", "a", "m"} {
		ds = append(ds, Decision{ID: id, Title: "Choice " + id, By: ByUser, At: at, SessionID: "s"})
	}
	ds = append(ds, Decision{ID: "b", Title: "Choice b", By: ByUser, At: at, SessionID: "other"})
	if _, err := Add(ds...); err != nil {
		t.Fatal(err)
	}
	all, err := Load()
	var ids string
	for _, d := range all {
		ids += d.ID
	}
	if err != nil || ids != "bzam" {
		t.Errorf("%s, %v", ids, err)
	}
}
