package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	// maxAgentsBytes keeps AGENTS.md small: every session in this repo loads
	// it whole. Detail goes in docs/internals, not here.
	maxAgentsBytes = 21_000
	// maxDocLine keeps one fact a line, so parallel changes don't conflict.
	// It's a hard stop: aim for 300.
	maxDocLine = 660
	internals  = "docs/internals"
)

var (
	mdLink   = regexp.MustCompile(`\]\(([^)#\s]+)(?:#[^)]*)?\)`)
	codeSpan = regexp.MustCompile("`[^`]*`")
	atImport = regexp.MustCompile(`(^|\s)@[\w~./]`)
	goPath   = regexp.MustCompile(`\binternal/[\w/]+\.go\b`)
)

func readDoc(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	m, err := filepath.Glob(path)
	return err == nil && len(m) > 0
}

// checkDoc: its links and the source files it names exist, no line is too
// long, and nothing outside a code span imports a file with an at sign.
func checkDoc(t *testing.T, path, text string) {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if n := len([]rune(line)); n > maxDocLine {
			t.Errorf("%s:%d is %d characters, over %d: split it into one fact a line", path, i+1, n, maxDocLine)
		}
		if atImport.MatchString(codeSpan.ReplaceAllString(line, "")) {
			t.Errorf("%s:%d has an @ import outside backticks, which loads that file into every session", path, i+1)
		}
		for _, m := range mdLink.FindAllStringSubmatch(codeSpan.ReplaceAllString(line, ""), -1) {
			if !strings.Contains(m[1], "://") && !exists(filepath.Join(filepath.Dir(path), m[1])) {
				t.Errorf("%s:%d links to %s, which doesn't exist", path, i+1, m[1])
			}
		}
		for _, p := range goPath.FindAllString(line, -1) {
			if !exists(p) {
				t.Errorf("%s:%d names %s, which doesn't exist", path, i+1, p)
			}
		}
	}
}

// indexFiles gives the source files an index line names after "Files:", such
// as "Files: tui `held.go` `menu.go`; mcp `hold.go`".
func indexFiles(line string) []string {
	_, list, ok := strings.Cut(line, " Files: ")
	if !ok {
		return nil
	}
	var files []string
	for _, group := range strings.Split(list, ";") {
		words := strings.Fields(group)
		if len(words) == 0 {
			continue
		}
		for _, f := range words[1:] {
			files = append(files, filepath.Join("internal", words[0], strings.Trim(f, "`")))
		}
	}
	return files
}

func TestAgentsIndex(t *testing.T) {
	agents := readDoc(t, "AGENTS.md")
	if len(agents) > maxAgentsBytes {
		t.Errorf("AGENTS.md is %d bytes, over %d: move detail to its area's file in %s", len(agents), maxAgentsBytes, internals)
	}
	checkDoc(t, "AGENTS.md", agents)

	covered := map[string]bool{}
	for _, line := range strings.Split(agents, "\n") {
		for _, f := range indexFiles(line) {
			if !exists(f) {
				t.Errorf("AGENTS.md's index names %s, which doesn't exist", f)
			}
			covered[filepath.Dir(f)] = true
		}
	}
	dirs, err := filepath.Glob("internal/*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no packages found: %v", err)
	}
	for _, d := range dirs {
		if !covered[d] {
			t.Errorf("AGENTS.md's index names no file of %s", d)
		}
	}

	docs, err := filepath.Glob(internals + "/*.md")
	if err != nil || len(docs) == 0 {
		t.Fatalf("no docs in %s: %v", internals, err)
	}
	for _, d := range docs {
		text := readDoc(t, d)
		if !strings.HasPrefix(text, "---\ntitle: ") || !strings.Contains(text, "\nread_before: ") {
			t.Errorf("%s has no frontmatter with title and read_before", d)
		}
		if !strings.Contains(agents, "]("+filepath.ToSlash(d)+")") {
			t.Errorf("AGENTS.md's index doesn't link to %s", d)
		}
		checkDoc(t, d, text)
	}
}

func TestIndexFiles(t *testing.T) {
	got := strings.Join(indexFiles("- [x](y.md): read before z. Files: tui `a.go` `b_*.go`; mcp `c.go`"), " ")
	if want := "internal/tui/a.go internal/tui/b_*.go internal/mcp/c.go"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := indexFiles("- a line without any"); got != nil {
		t.Errorf("got %q from a line naming no files", got)
	}
}

// TestReadmeImages: a bracket in an image's alt text that has no pair ends it
// early, and GitHub prints the text instead of drawing the image.
func TestReadmeImages(t *testing.T) {
	image := regexp.MustCompile(`^!\[(.*)\]\(([^()\s]+)\)$`)
	found := 0
	for i, line := range strings.Split(readDoc(t, "README.md"), "\n") {
		if !strings.HasPrefix(line, "![") {
			continue
		}
		found++
		m := image.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("README.md:%d isn't an image GitHub can draw", i+1)
			continue
		}
		if strings.ContainsAny(m[1], "[]") {
			t.Errorf("README.md:%d has a square bracket in its alt text, so GitHub may not draw it", i+1)
		}
		if !strings.Contains(m[2], "://") && !exists(m[2]) {
			t.Errorf("README.md:%d shows %s, which doesn't exist", i+1, m[2])
		}
	}
	if found == 0 {
		t.Error("README.md shows no image: the demo is missing")
	}
}

func TestGuideShortcuts(t *testing.T) {
	help := readDoc(t, "internal/tui/cli.go")
	chord := regexp.MustCompile(`Ctrl\+T [A-Z]\b`)
	for _, path := range []string{"docs/usage.md", "docs/features.md", "docs/browser.md", "docs/remote.md"} {
		for _, key := range chord.FindAllString(readDoc(t, path), -1) {
			if !strings.Contains(help, key+" ") {
				t.Errorf("%s documents %s missing from --help", path, key)
			}
		}
	}
	// Keep the introduction useful to someone with only a Codex or agy history.
	intro := readDoc(t, "README.md")
	if strings.Contains(intro, "must be installed and used at least once") {
		t.Error("searching local history does not require installing Claude Code")
	}
}
