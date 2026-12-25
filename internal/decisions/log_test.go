package decisions

import (
	"strings"
	"testing"
)

func logged() Decision {
	return Decision{
		Title: "Kept retries in the job queue, not the caller", Context: "Two callers each had their own retry loop.",
		Options: []Option{{Label: "Job queue", Description: "One place."}, {Label: "Each caller"}}, Why: "One place to change.",
		Session: "stock-worker", SessionID: "s1", Agent: "claude", Model: "claude-opus-5-5", At: at(2),
	}
}

func TestLog(t *testing.T) {
	fresh(t)
	in := logged()
	in.By, in.Via, in.Question, in.Other = ByUser, ViaTab, "asked", "mine" // no claim to be the user's gets in
	d, added, err := Log(in, "job queue")
	if err != nil || !added {
		t.Fatal(added, err)
	}
	if d.By != ByAgent || d.Via != ViaLogged || d.Question != "" || d.Other != "" || !d.Options[0].Chosen || d.Options[1].Chosen {
		t.Fatalf("%+v", d)
	}
	if d.Who() != "stock-worker (claude, opus 5.5)" {
		t.Errorf("who %q", d.Who())
	}
	if again, added, err := Log(logged(), "Job queue"); added || err != nil || again.ID != d.ID {
		t.Fatalf("logged twice: %+v %v %v", again, added, err)
	}
	next := logged()
	next.Title, next.Replaces = "Moved retries back into each caller", strings.ToUpper(d.ID)
	n, _, err := Log(next, "Each caller")
	if err != nil {
		t.Fatal(err)
	}
	if old, _ := Find(d.ID); old.ChangedBy != n.ID || n.Replaces != d.ID {
		t.Fatalf("%+v\n%+v", old, n)
	}
}

func TestLogRefuses(t *testing.T) {
	fresh(t)
	Add(Decision{ID: "users", Title: "Red", By: ByUser, At: at(1)})
	for want, change := range map[string]func(d *Decision, chosen *string){
		"over 120":                func(d *Decision, _ *string) { d.Title = strings.Repeat("many words ", 20) },
		"names a topic":           func(d *Decision, _ *string) { d.Title = "Retry strategy" },
		"or a reference":          func(d *Decision, _ *string) { d.Title = "Merged shop#12 https://example.com/pull/12 SHOP-12" },
		"is a question":           func(d *Decision, _ *string) { d.Title = "Where should the retries go?" },
		"the commit a1b2c3d":      func(d *Decision, _ *string) { d.Title = "Fixed the retry loop in a1b2c3d" },
		"has an id":               func(d *Decision, _ *string) { d.Title = "Resumed session 11111111-0000-4000-8000-000000000001 again" },
		"context is required":     func(d *Decision, _ *string) { d.Context = " " },
		"why is required":         func(d *Decision, _ *string) { d.Why = "" },
		"why is 700":              func(d *Decision, _ *string) { d.Why = strings.Repeat("x", 700) },
		"at least one other":      func(d *Decision, _ *string) { d.Options = d.Options[:1] },
		"none of the options":     func(_ *Decision, c *string) { *c = "Somewhere else" },
		"chosen is required":      func(_ *Decision, c *string) { *c = "" },
		"option 2 has no label":   func(d *Decision, _ *string) { d.Options[1].Label = "" },
		"http or https":           func(d *Decision, _ *string) { d.Link = "file:///made-up" },
		"no such decision":        func(d *Decision, _ *string) { d.Replaces = "nope" },
		"only they can change it": func(d *Decision, _ *string) { d.Replaces = "users" },
	} {
		d, chosen := logged(), "Job queue"
		change(&d, &chosen)
		if _, _, err := Log(d, chosen); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if n := len(load(t)); n != 1 {
		t.Fatalf("%d kept, want only the first", n)
	}
	for _, ok := range []string{"Kept Postgres for the orders", "Defaced the old logo on purpose", "Put SHOP-12 behind a feature flag"} {
		if err := checkTitle(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}
