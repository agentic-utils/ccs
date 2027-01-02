package decisions

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func at(day int) time.Time { return time.Date(2026, 3, day, 9, 0, 0, 0, time.UTC) }

func TestAddOnceNewestFirst(t *testing.T) {
	fresh(t)
	a, b := Decision{ID: "a", Title: "Red", At: at(1)}, Decision{ID: "b", Title: "Blue", At: at(40)} // April
	if n, err := Add(a, b, a, Decision{Title: "no id", At: at(1)}, Decision{ID: "c", Title: "no time"}); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := Add(a); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	ds := load(t)
	if len(ds) != 2 || ds[0].ID != "b" || ds[1].ID != "a" || len(monthFiles()) != 2 {
		t.Fatalf("%+v %v", ds, monthFiles())
	}
	if d, ok := Find(" A "); !ok || d.Title != "Red" {
		t.Fatal(d, ok)
	}
	if _, ok := Find(""); ok {
		t.Fatal("found nothing by no id")
	}
}

func TestAddReplacing(t *testing.T) {
	fresh(t)
	Add(Decision{ID: "a", Title: "Red", At: at(1)})
	stamp := Stamp()
	if _, err := Add(Decision{ID: "b", Title: "Blue", At: at(40), Replaces: "a"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := Find("a"); d.ChangedBy != "b" || d.Title != "Red" {
		t.Fatalf("%+v", d)
	}
	if Stamp() == stamp {
		t.Fatal("the stamp didn't change")
	}
}

// Several ccs processes save at once.
func TestAddAtOnce(t *testing.T) {
	fresh(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Add(Decision{ID: string(rune('a' + i)), Title: "x", At: at(1)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(load(t)); n != 8 {
		t.Fatalf("%d kept, want 8", n)
	}
}

// What a newer ccs wrote survives this one rewriting the month.
func TestUnknownFieldsKept(t *testing.T) {
	fresh(t)
	os.MkdirAll(Dir(), 0o700)
	p := monthPath(at(1))
	os.WriteFile(p, []byte(`{"decisions":[{"id":"a","title":"Red","by":"user","via":"tab","at":"2026-03-01T09:00:00Z","mood":{"sure":true}}]}`), 0o600)
	if _, err := Add(Decision{ID: "b", Title: "Blue", At: at(2), Replaces: "a"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if s := strings.Join(strings.Fields(string(data)), ""); !strings.Contains(s, `"mood":{"sure":true}`) || !strings.Contains(s, `"changed_by":"b"`) {
		t.Fatal(string(data))
	}
}

func TestStoredTextIsCleanedAndCut(t *testing.T) {
	fresh(t)
	key := "ghp_" + strings.Repeat("a1B2", 9)
	Add(Decision{
		ID: "a", At: at(1), Title: "Use \x1b[31mred\x1b[0m\nnow " + strings.Repeat("word ", 60),
		Context: "The key is " + key, Question: key, Other: key, Why: "one\n\ntwo " + key,
		Options: []Option{{Label: key, Description: "x " + key}}, Session: key, Link: "https://example.com/?token=" + key,
	})
	d := one(t)
	if strings.ContainsAny(d.Title, "\x1b\n") || !strings.HasPrefix(d.Title, "Use red now word") || utf8.RuneCountInString(d.Title) > TitleMax || !strings.HasSuffix(d.Title, "word…") {
		t.Errorf("title %q", d.Title)
	}
	if d.Why != "one\n\ntwo "+Removed || d.Link != "" {
		t.Errorf("why %q link %q", d.Why, d.Link)
	}
	data, _ := os.ReadFile(monthPath(d.At))
	if strings.Contains(string(data), key) {
		t.Error("the key reached the file")
	}
}

func TestRedact(t *testing.T) {
	r := strings.Repeat
	mixed := "aB3dE6gH9jK2" + "mN5pQ8sT1v"
	for _, s := range []string{ // each secret is in one piece only here, never in the source
		"xox" + "b-1234567890-abcdefghij", "sk-" + "ant-api03-" + mixed, "AK" + "IA" + r("Q7", 8), "gl" + "pat-" + r("x1", 10),
		"lin_" + "api_" + r("a1", 15), "AI" + "za" + r("Sy3", 12), "GOOG" + "1E" + r("AB3", 10), "ey" + "JhbGciOiJ9.eyJzdWIiOiIx.c2ln",
		"-----BEGIN RSA PRIVATE" + " KEY-----\nMIIabc\n-----END RSA PRIVATE" + " KEY-----", mixed, "Bearer " + r("a1", 10),
	} {
		got := Redact("It is " + s + " today")
		if strings.Contains(got, s) || !strings.Contains(got, Removed) || !strings.HasPrefix(got, "It is ") || !strings.HasSuffix(got, " today") {
			t.Errorf("%q -> %q", s, got)
		}
	}
	for in, want := range map[string]string{
		"password: hunter22x":                    "password: " + Removed,
		`"api_key": "a1b2c3d4"`:                  `"api_key": "` + Removed + `"`,
		"https://x.example/?access_token=q1w2e3": "https://x.example/?access_token=" + Removed,
		"postgres://bob:s3cret@db/shop":          "postgres://bob:" + Removed + "@db/shop",
	} {
		if got := Redact(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	for _, s := range []string{
		"", "commit 0de2eb3f1a2b4c5d6e7f8091a2b3c4d5e6f70819", "11111111-0000-4000-8000-000000000001",
		"the token: rotate it monthly", "Password: ask Sam", "secret = $DB_PASSWORD", "token: op://Shop/api/token",
		"/made-up/Shop-Front/internal/decisions/Read_test.go", "SHOP_CHECKOUT_RELEASE_MAX_2", "session_01AbCdEf2GhIjK3LmNoPq4",
		"https://docs.example.com/document/d/1aB2cD3eF4gH5iJ6kL7mN8oP9/edit", "postgres://db/shop", "projects/123456789012/secrets/SHOP_API_KEY",
	} {
		if got := Redact(s); got != s {
			t.Errorf("%q -> %q, want it left", s, got)
		}
	}
}

func TestLossDanglingCorrection(t *testing.T) {
	fresh(t)
	a, b := Decision{ID: "a", At: at(1)}, Decision{ID: "b", At: at(40), Replaces: "a"}
	// Make the second month's JSON write fail after the first was saved.
	b.extra = map[string]json.RawMessage{"bad": json.RawMessage("{")}
	if _, err := Add(a, b); err == nil {
		t.Fatal("expected failed correction")
	}
	if d, ok := Find("a"); !ok || d.ChangedBy != "" {
		t.Fatal("missing correction blocks retry", d)
	}
	b.extra = nil
	if _, err := Add(b); err != nil {
		t.Fatal(err)
	}
	if d, ok := Find("a"); !ok || d.ChangedBy != "b" {
		t.Fatal("retry", d)
	}
}
