package tui

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/stats"
	tea "github.com/charmbracelet/bubbletea"
)

func TestDocumentPage(t *testing.T) {
	m := listModel(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "plan.md")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("# Plan\n\n<script>alert(1)</script>\n\ninline <b>raw</b>\n\n![alt](https://img.invalid/a) [local](a.md) [bad](javascript:alert) [web](https://example.org/) <http://example.org/>\n\n```mermaid\nflowchart\n```")
	owner := sessions.ListActor{Name: "boss", ID: "o"}
	d, err := sessions.AddDocument(owner, path, "<title>")
	if err != nil {
		t.Fatal(err)
	}
	old := webOpen
	var link string
	webOpen = func(u string) { link = u }
	t.Cleanup(func() { webOpen = old; documents.stop() })
	m = openPop(m)
	m.switchTab(tabDocuments)
	if !strings.Contains(strip2(m.View()), "documents 1") {
		t.Fatal(strip2(m.View()))
	}
	m, _ = key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.HasSuffix(link, "/documents/"+d.ID) {
		t.Fatal("did not open document")
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(method, u, host string, status int) string {
		t.Helper()
		req, e := http.NewRequest(method, u, nil)
		if e != nil {
			t.Fatal(e)
		}
		if host != "" {
			req.Host = host
		}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, e := io.ReadAll(res.Body)
		if e != nil || res.StatusCode != status {
			t.Fatal(res.StatusCode, e)
		}
		if status == 200 && !strings.HasSuffix(u, "?stamp") {
			csp := res.Header.Get("Content-Security-Policy")
			if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'nonce-") || res.Header.Get("Referrer-Policy") != "no-referrer" {
				t.Fatal(csp)
			}
		}
		return string(b)
	}
	body := get("GET", link, "", 200)
	for _, want := range []string{"&lt;title&gt;", "<h1>Plan</h1>", "&lt;script&gt;", "&lt;b&gt;", "alt", "flowchart", "target=\"_blank\" rel=\"noopener noreferrer\"", "location.reload()"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in %s", want, body)
		}
	}
	if strings.Count(body, "<a ") != 2 {
		t.Fatal(body)
	}
	for _, bad := range []string{"<script>", "<img", "img.invalid", "javascript:", "a.md", "<b>"} {
		if strings.Contains(body, bad) {
			t.Fatal(bad, body)
		}
	}
	base := strings.TrimSuffix(link, "documents/"+d.ID)
	for _, suffix := range []string{"", "events", "key", "documents/unknown", "documents/" + d.ID + "/a.md", "documents/../plan.md"} {
		get("GET", base+suffix, "", 404)
	}
	get("GET", strings.Replace(link, "/p/", "/p/wrong", 1), "", 404)
	get("GET", link, "evil.invalid", 404)
	get("POST", link, "", 404)
	stamp := get("GET", link+"?stamp", "", 200)
	write("new content")
	if stamp == get("GET", link+"?stamp", "", 200) {
		t.Fatal("stale stamp")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	m.loadDocuments()
	if !strings.Contains(strip2(m.View()), "file gone") {
		t.Fatal(strip2(m.View()))
	}
	linkSaved := link
	link = ""
	m.openDocumentRow(0, stats.Mouse)
	if link != "" {
		t.Fatal("opened missing file")
	}
	get("GET", linkSaved+"?stamp", "", 404)
	write("back")
	m.loadDocuments()
	if m.linksShown()[0].disabled {
		t.Fatal("still disabled")
	}
	if err = sessions.DropDocument(owner, d.ID); err != nil {
		t.Fatal(err)
	}
	get("GET", linkSaved, "", 404)
	m.loadDocuments()
	if m.linksTab == tabDocuments {
		t.Fatal("empty tab")
	}
}

func TestDocumentSelection(t *testing.T) {
	m := openPop(listModel(t))
	m.launchRecs = sessions.ParentsFile{Parents: map[string]sessions.ParentRec{"child": {Child: "child", ChildID: "c", Parent: "boss", ParentID: "o"}}}
	own := sessions.Document{Owner: sessions.ListActor{Name: "boss", ID: "o"}, ID: "one", Title: "Plan"}
	child := sessions.Document{Owner: sessions.ListActor{Name: "child", ID: "c"}, ID: "two", Title: "Report"}
	m.refreshDocuments([]sessions.Document{child, own})
	m.switchTab(tabDocuments)
	if rows := m.linksShown(); len(rows) != 2 || rows[1].group != "child" {
		t.Fatal(rows)
	}
	before := m.webLinkFocus("documents")
	next := own
	next.ID = "three"
	m.refreshDocuments([]sessions.Document{next, child, own})
	if m.linksCursor != 1 || m.linksShown()[1].docID != "one" {
		t.Fatal("selection moved")
	}
	m.linksCursor = 0
	if before == m.webLinkFocus("documents") {
		t.Fatal("same web focus for different documents")
	}
	m.linksInput.SetValue("child")
	if rows := m.linksShown(); len(rows) != 1 || rows[0].docID != "two" {
		t.Fatal(rows)
	}
}
