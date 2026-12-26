package stats

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// setup points settings.json (and so the stats folder) at a temp dir, with
// stats on and an empty buffer.
func setup(t *testing.T) string {
	t.Helper()
	oldSettings, oldVersion, oldNow := state.SettingsPath, state.Version, now
	dir := t.TempDir()
	state.SettingsPath = filepath.Join(dir, "settings.json")
	state.Version = "1.2.3"
	t.Setenv("CCS_NO_STATS", "")
	mu.Lock()
	buf, started, pruned = map[string]*Count{}, true, false // no background flusher in tests: Flush is called by hand
	mu.Unlock()
	t.Cleanup(func() {
		Flush()
		state.SettingsPath, state.Version, now = oldSettings, oldVersion, oldNow
	})
	return filepath.Join(dir, "stats")
}

// readLines returns every bucket in dir's counts files, as written.
func readLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, name := range months(dir) {
		if !strings.HasSuffix(name, countsExt) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var ms []map[string]any
		if err := json.Unmarshal(b, &ms); err != nil {
			t.Fatalf("bad file %q: %v", b, err)
		}
		out = append(out, ms...)
	}
	return out
}

func TestRecordWritesOnlyTheSchema(t *testing.T) {
	dir := setup(t)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	now = func() time.Time { return at }
	Record("tui.pin", Key)
	Record("tui.pin", Key)
	Record("cli.prs", Mouse) // via is only kept in the TUI
	Flush()
	lines := readLines(t, dir)
	if len(lines) != 2 {
		t.Fatalf("got %d buckets, want 2: %v", len(lines), lines)
	}
	byF := map[any]map[string]any{}
	for _, l := range lines {
		byF[l["f"]] = l
	}
	pin, prs := byF["tui.pin"], byF["cli.prs"]
	var keys []string
	for k := range pin {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"c", "d", "f", "first", "last", "n", "v", "via"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys %v, want %v", keys, want)
	}
	if pin["c"] != "tui" || pin["v"] != "1.2.3" || pin["via"] != "key" || pin["n"] != 2.0 || pin["d"] != "2026-12-15" || pin["first"] != float64(at.Unix()) {
		t.Errorf("pin bucket %v", pin)
	}
	if _, ok := prs["via"]; ok || prs["c"] != "cli" {
		t.Errorf("cli bucket %v: want no via", prs)
	}
	// The struct itself can hold nothing else.
	var fields []string
	for i := 0; i < reflect.TypeOf(Count{}).NumField(); i++ {
		fields = append(fields, reflect.TypeOf(Count{}).Field(i).Tag.Get("json"))
	}
	if want := []string{"d", "f", "c", "via,omitempty", "n", "first", "last", "v"}; !reflect.DeepEqual(fields, want) {
		t.Errorf("Count fields %v, want %v: a new field needs the same review as the registry", fields, want)
	}
}

// Nothing sensitive can be written: an id or via that isn't registered is
// dropped, and a version that isn't one is replaced.
func TestNoSensitiveFieldCanBeWritten(t *testing.T) {
	dir := setup(t)
	secrets := []string{
		"/Users/someone/Code/secret-repo",
		"https://github.com/acme/secret/pull/42",
		"acme/secret#42",
		"fix-login-flow",
		"please rotate the prod key",
		"tui.pin /Users/someone",
		"mcp.read_session\n{\"f\":\"x\"}",
	}
	for _, s := range secrets {
		Record(Feature(s), Key)
		Record("tui.pin", Via(s))
		Record(Feature("mcp."+s), "")
		Record(Feature("watch."+s), "")
	}
	state.Version = "1.0.0 /Users/someone/secret"
	Record("tui.help", Key)
	Flush()
	lines := readLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("got %d buckets, want only the help one: %v", len(lines), lines)
	}
	if lines[0]["v"] != "unknown" {
		t.Errorf("version %v written, want unknown", lines[0]["v"])
	}
	raw := ""
	for _, name := range months(dir) {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		raw += string(b)
	}
	for _, s := range append(secrets, "someone", "secret", "acme") {
		if strings.Contains(raw, s) {
			t.Errorf("%q reached the file: %s", s, raw)
		}
	}
}

func TestOffSwitch(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		dir := setup(t)
		t.Setenv("CCS_NO_STATS", "1")
		Record("tui.pin", Key)
		Flush()
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("stats folder made with CCS_NO_STATS=1: %v", err)
		}
	})
	t.Run("settings", func(t *testing.T) {
		dir := setup(t)
		os.WriteFile(state.SettingsPath, []byte(`{"table":true}`), 0o600)
		var out, errOut bytes.Buffer
		if code := Run([]string{"--off"}, &out, &errOut); code != 0 {
			t.Fatalf("--off exit %d: %s", code, errOut.String())
		}
		b, _ := os.ReadFile(state.SettingsPath)
		if !strings.Contains(string(b), `"table":true`) || !strings.Contains(string(b), `"feature_stats":false`) {
			t.Errorf("settings after --off: %s", b)
		}
		if Enabled() {
			t.Fatal("still enabled after --off")
		}
		Record("tui.pin", Key)
		Flush()
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("stats folder made while off: %v", err)
		}
		Run([]string{"--on"}, &out, &errOut)
		if !Enabled() {
			t.Fatal("not enabled after --on")
		}
		Record("tui.pin", Key)
		Flush()
		if n := len(readLines(t, dir)); n != 1 {
			t.Errorf("got %d buckets after --on, want 1", n)
		}
	})
	t.Run("on by default", func(t *testing.T) {
		setup(t)
		if !Enabled() {
			t.Error("off with no settings file and no env")
		}
		t.Setenv("CCS_NO_STATS", "0")
		if !Enabled() {
			t.Error("CCS_NO_STATS=0 turned it off")
		}
	})
}

func TestRegistryIDs(t *testing.T) {
	id := regexp.MustCompile(`^(tui|cli|mcp|watch|hook|bg)\.[a-z0-9_]+$`)
	seen := map[Feature]bool{}
	for _, i := range Registry {
		if !id.MatchString(string(i.ID)) {
			t.Errorf("bad id %q", i.ID)
		}
		if seen[i.ID] {
			t.Errorf("%q registered twice", i.ID)
		}
		seen[i.ID] = true
		if i.What == "" {
			t.Errorf("%q has no description", i.ID)
		}
	}
}

// The package never touches the network.
func TestNoNetworkImports(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "net" || strings.HasPrefix(p, "net/") || p == "os/exec" {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

func TestRetention(t *testing.T) {
	dir := setup(t)
	os.MkdirAll(dir, 0o700)
	for i := 1; i <= Keep+2; i++ {
		m := time.Date(2020, time.Month(i), 1, 0, 0, 0, 0, time.Local).Format("2006-01")
		os.WriteFile(filepath.Join(dir, m+linesExt), nil, 0o600)
		if i%2 == 0 {
			os.WriteFile(filepath.Join(dir, m+countsExt), []byte("[]"), 0o600)
		}
	}
	Record("tui.pin", Key)
	Flush()
	names := months(dir)
	seen := map[string]bool{}
	for _, n := range names {
		seen[n[:7]] = true
	}
	if len(seen) != Keep || seen["2020-01"] || seen["2020-02"] || seen["2020-03"] {
		t.Errorf("kept %v, want the newest %d months, both kinds of file", names, Keep)
	}
}

// Past MaxFile a month takes no new buckets, but no use is dropped: it adds
// to its feature's latest bucket, and a feature with none still gets one.
func TestSizeCapNeverDropsAFeature(t *testing.T) {
	dir := setup(t)
	os.MkdirAll(dir, 0o700)
	day1 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	filler := []Count{{D: "2026-12-01", F: "mcp.list_prs", C: "mcp", N: 1, First: day1.Unix(), Last: day1.Unix(), V: "1.2.3"}}
	filler = append(filler, Count{D: "2026-12-01", F: "tui.pin", C: "tui", Via: Key, N: 5, First: day1.Unix(), Last: day1.Unix(), V: "1.2.3"})
	b, _ := json.Marshal(filler)
	b = append(b, bytes.Repeat([]byte(" "), MaxFile)...) // valid JSON, over the cap
	path := filepath.Join(dir, "2026-12"+countsExt)
	os.WriteFile(path, b, 0o600)

	day9 := day1.AddDate(0, 0, 8)
	now = func() time.Time { return day9 }
	Record("tui.pin", Key)
	Record("tui.help", Key)
	Flush()
	counts, _ := readCounts(path)
	pins, helps := 0, 0
	for _, c := range counts {
		switch c.F {
		case "tui.pin":
			pins++
			if c.N != 6 || c.D != "2026-12-01" || c.Last != day9.Unix() {
				t.Errorf("pin bucket %+v: want the new use added to the day-1 bucket", c)
			}
		case "tui.help":
			helps++
		}
	}
	if pins != 1 || helps != 1 {
		t.Errorf("%d pin and %d help buckets, want 1 each", pins, helps)
	}
}

// Many processes record at once: every use lands, none twice.
func TestConcurrentFlushesKeepEveryCount(t *testing.T) {
	dir := setup(t)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	const writers, each = 16, 40
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				// one "process": its own pending counts, its own lock file handle
				m := map[string]*Count{}
				for _, f := range []Feature{"cli.prs", "bg.hook_pre_tool"} {
					merge(m, Count{D: at.Format("2006-01-02"), F: f, C: f.Context(), N: 1, First: at.Unix() + int64(w), Last: at.Unix() + int64(i), V: "1.2.3"})
				}
				for !write(m, false) {
				}
			}
		}(w)
	}
	wg.Wait()
	counts, _ := readCounts(filepath.Join(dir, "2026-12"+countsExt))
	got := map[Feature]int{}
	for _, c := range counts {
		got[c.F] += c.N
	}
	if got["cli.prs"] != writers*each || got["bg.hook_pre_tool"] != writers*each || len(counts) != 2 {
		t.Errorf("got %v in %d buckets, want %d each in 2", got, len(counts), writers*each)
	}
}

// A month like December 2026's (about 90,000 uses, mostly a few
// background features) stays in kilobytes, and even every registered feature
// by every via on every day stays under the cap.
func TestHeavyMonthStaysSmall(t *testing.T) {
	dir := setup(t)
	mix := []Feature{"cli.tui", "bg.hook_pre_tool", "bg.prs_session", "watch.child_turn", "cli.sessions", "mcp.send_message", "tui.open", "tui.box", "mcp.read_session", "watch.session_done"}
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	for d := 0; d < 31; d++ {
		for i := 0; i < 3000; i++ {
			now = func() time.Time { return start.AddDate(0, 0, d).Add(time.Duration(i) * 8 * time.Second) }
			Record(mix[i%len(mix)], Key)
		}
		Flush()
	}
	path := filepath.Join(dir, "2026-12"+countsExt)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > 64<<10 {
		t.Errorf("93,000 uses took %d bytes, want under 64 KB", fi.Size())
	}
	if n := Build(start.AddDate(0, 0, 31)); n.Used[0].Total+n.Background[0].Total == 0 {
		t.Error("nothing counted")
	}

	os.Remove(path)
	for d := 0; d < 31; d++ {
		now = func() time.Time { return start.AddDate(0, 0, d).Add(time.Hour) }
		for _, i := range Registry {
			for _, v := range []Via{"", Key, Mouse, Auto} {
				Record(i.ID, v)
			}
		}
	}
	Flush() // once: a month already at the cap takes no new buckets, which would hide going over it
	if fi, _ := os.Stat(path); fi.Size() >= MaxFile {
		t.Errorf("every feature every day took %d bytes, over the %d cap", fi.Size(), MaxFile)
	}
}

// events is a fixed set of uses, none near a 7 or 30 day edge.
func events(at time.Time) []Event {
	var es []Event
	add := func(f Feature, via Via, daysAgo, n int) {
		for i := 0; i < n; i++ {
			es = append(es, Event{T: at.AddDate(0, 0, -daysAgo).Add(-time.Duration(i) * time.Minute).Unix(), F: f, C: f.Context(), V: "1.2.3", Via: via})
		}
	}
	add("tui.pin", Key, 1, 3)
	add("tui.pin", Mouse, 2, 1)
	add("tui.pin", Key, 20, 2)
	add("tui.pin", Key, 40, 1)
	add("cli.prs", "", 3, 7)
	add("mcp.list_prs", "", 12, 4)
	add("bg.hook_stop", "", 1, 9)
	return es
}

// Old line files still count, and the report is the same whichever way the
// same uses were stored.
func TestOldLinesGiveTheSameReport(t *testing.T) {
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	es := events(at)

	dir := setup(t)
	os.MkdirAll(dir, 0o700)
	files := map[string]*bytes.Buffer{}
	for _, e := range es {
		m := time.Unix(e.T, 0).Format("2006-01")
		if files[m] == nil {
			files[m] = &bytes.Buffer{}
		}
		line, _ := json.Marshal(e)
		files[m].Write(append(line, '\n'))
	}
	for m, b := range files {
		b.WriteString("not json\n{\"t\":1,\"f\":\"tui.gone\"}\n")
		os.WriteFile(filepath.Join(dir, m+linesExt), b.Bytes(), 0o600)
	}
	old := Build(at)

	dir = setup(t)
	for _, e := range es {
		ts := e.T
		now = func() time.Time { return time.Unix(ts, 0) }
		Record(e.F, e.Via)
	}
	Flush()
	counted := Build(at)
	old.Dir, counted.Dir = "", ""
	if !reflect.DeepEqual(old, counted) {
		t.Errorf("line files gave\n%+v\ncounts gave\n%+v", old, counted)
	}

	// Both kinds in one month (December's line file, then counts) add up.
	line, _ := json.Marshal(Event{T: at.AddDate(0, 0, -1).Unix(), F: "tui.pin", C: "tui", V: "1.2.3", Via: Key})
	os.WriteFile(filepath.Join(dir, "2026-12"+linesExt), append(line, '\n'), 0o600)
	both := Build(at)
	if both.Used[0].Feature != "tui.pin" || both.Used[0].Total != counted.Used[0].Total+1 {
		t.Errorf("pin with a line file beside the counts: %+v", both.Used[0])
	}
}

func TestReport(t *testing.T) {
	setup(t)
	at := time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local)
	for _, e := range events(at) {
		ts := e.T
		now = func() time.Time { return time.Unix(ts, 0) }
		Record(e.F, e.Via)
		Flush()
	}
	r := Build(at)
	if len(r.Used) != 3 || len(r.Background) != 1 {
		t.Fatalf("used %+v, background %+v", r.Used, r.Background)
	}
	pin := r.Used[0]
	if pin.Feature != "tui.pin" || pin.Last7 != 4 || pin.Last30 != 6 || pin.Total != 7 || pin.Keys != 6 || pin.Mouse != 1 {
		t.Errorf("pin row %+v", pin)
	}
	if pin.First != at.AddDate(0, 0, -40).Format("2006-01-02") || pin.Last != at.AddDate(0, 0, -1).Format("2006-01-02") {
		t.Errorf("pin first/last %s %s", pin.First, pin.Last)
	}
	if bg := r.Background[0]; bg.Feature != "bg.hook_stop" || bg.Total != 9 {
		t.Errorf("background %+v", bg)
	}
	nonBG := 0
	for _, i := range Registry {
		if i.ID.Context() != "bg" {
			nonBG++
		}
	}
	if len(r.Never) != nonBG-3 {
		t.Errorf("never used %d, want %d (background features never listed)", len(r.Never), nonBG-3)
	}
	var out bytes.Buffer
	never := fmt.Sprintf("%d features never used since", len(r.Never))
	if Run(nil, &out, &out) != 0 || !strings.Contains(out.String(), "tui.pin") || !strings.Contains(out.String(), never) || !strings.Contains(out.String(), "ccs stats --all lists them") || !strings.Contains(out.String(), "Background:") {
		t.Errorf("report:\n%s", out.String())
	}
	if strings.Contains(out.String(), r.Never[0].What) {
		t.Errorf("the ones never used are only counted:\n%s", out.String())
	}
	out.Reset()
	if Run([]string{"--all"}, &out, &out) != 0 || !strings.Contains(out.String(), never) || !strings.Contains(out.String(), r.Never[0].What) || !strings.Contains(out.String(), r.Never[len(r.Never)-1].What) {
		t.Errorf("--all lists them:\n%s", out.String())
	}
}
