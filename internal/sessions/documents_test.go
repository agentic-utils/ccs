package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func documentFixture(t *testing.T) (string, ListActor) {
	t.Helper()
	dir := t.TempDir()
	old := ListsPath
	ListsPath = func() string { return filepath.Join(dir, "lists.json") }
	t.Cleanup(func() { ListsPath = old })
	return dir, ListActor{Name: "writer", ID: "one"}
}

func TestDocumentLinks(t *testing.T) {
	dir, a := documentFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	folder := filepath.Join(dir, "real")
	must(os.Mkdir(folder, 0700))
	file := filepath.Join(folder, "plan.md")
	other := filepath.Join(dir, "other.md")
	must(os.WriteFile(file, []byte("plan"), 0600))
	must(os.WriteFile(other, []byte("other"), 0600))
	alias := filepath.Join(dir, "alias")
	must(os.Symlink(folder, alias))
	link := filepath.Join(dir, "link.md")
	must(os.Symlink(filepath.Join(alias, "plan.md"), link))
	d, e := AddDocument(a, link, "Plan")
	must(e)
	want, e := filepath.EvalSymlinks(file)
	must(e)
	if d.Path != want {
		t.Fatal(d)
	}
	must(os.Remove(link))
	must(os.Symlink(other, link))
	_, b, e := ReadDocument(d.ID)
	must(e)
	if string(b) != "plan" {
		t.Fatal("followed redirected declaration")
	}
	must(os.Remove(file))
	must(os.Symlink(other, file))
	if _, _, e = ReadDocument(d.ID); e == nil {
		t.Fatal("followed replaced leaf")
	}
	must(os.Remove(file))
	must(os.Link(other, file))
	if _, _, e = ReadDocument(d.ID); e == nil {
		t.Fatal("accepted hard link")
	}
	must(os.Remove(file))
	must(os.Remove(folder))
	must(os.Mkdir(filepath.Join(dir, "replacement"), 0700))
	must(os.WriteFile(filepath.Join(dir, "replacement", "plan.md"), []byte("other"), 0600))
	must(os.Symlink(filepath.Join(dir, "replacement"), folder))
	if _, _, e = ReadDocument(d.ID); e == nil {
		t.Fatal("followed replaced parent")
	}
	must(os.Remove(link))
	must(os.Symlink(documentsPath(), link))
	if _, e = AddDocument(a, link, "Wrong extension"); e == nil {
		t.Fatal("accepted resolved non-Markdown")
	}
}

func TestDocumentLifetime(t *testing.T) {
	dir, a := documentFixture(t)
	path := filepath.Join(dir, "plan.markdown")
	write := func() {
		if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	d, e := AddDocument(a, path, "Plan")
	if e != nil {
		t.Fatal(e)
	}
	a.Name = "renamed"
	updated, e := AddDocument(a, path, "Updated")
	if e != nil || updated.ID != d.ID {
		t.Fatal(updated, e)
	}
	if DropDocument(ListActor{Name: "another", ID: "two"}, d.ID) == nil {
		t.Fatal("foreign drop")
	}
	start := time.Now()
	check := func(day int) []Document {
		ds, err := CheckDocuments(start.Add(time.Duration(day) * 24 * time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return ds
	}
	if ds := check(0); len(ds) != 1 || ds[0].Title != "Updated" {
		t.Fatal(ds)
	}
	if e = os.Remove(path); e != nil {
		t.Fatal(e)
	}
	if !check(1)[0].Unavailable || check(30)[0].Missing.IsZero() {
		t.Fatal("lost missing status")
	}
	write()
	if d := check(31)[0]; d.Unavailable || !d.Missing.IsZero() {
		t.Fatal(d)
	}
	if e = os.Remove(path); e != nil {
		t.Fatal(e)
	}
	check(32)
	if len(check(61)) != 1 || len(check(62)) != 0 {
		t.Fatal("wrong retention")
	}
}

func TestDocumentCapAndStaleChecks(t *testing.T) {
	dir, a := documentFixture(t)
	var first Document
	for i := 0; i <= 50; i++ {
		path := filepath.Join(dir, fmt.Sprintf("plan%d.md", i))
		if err := os.WriteFile(path, []byte("plan"), 0600); err != nil {
			t.Fatal(err)
		}
		d, err := AddDocument(a, path, "Plan")
		if i == 50 {
			if err == nil || !strings.Contains(err.Error(), "drop") {
				t.Fatal(err)
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = d
		}
	}
	ds, err := readDocuments()
	if err != nil {
		t.Fatal(err)
	}
	stale := map[Document]time.Time{ds[0]: time.Now(), ds[49]: time.Now()}
	if _, err = AddDocument(a, first.Path, "Replacement"); err != nil {
		t.Fatal(err)
	}
	if err = DropDocument(a, ds[0].ID); err != nil {
		t.Fatal(err)
	}
	if err = mergeDocumentChecks(stale); err != nil {
		t.Fatal(err)
	}
	ds, err = readDocuments()
	if err != nil || len(ds) != 49 || ds[0].Title != "Replacement" || !ds[0].Missing.IsZero() {
		t.Fatal("stale scan overwrote newer changes", err)
	}
}
