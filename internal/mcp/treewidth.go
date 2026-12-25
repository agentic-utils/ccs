package mcp

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
)

// Tree width: how many running sessions each running parent has, sampled by
// ccs watch's session tick (WatchSessions) about every treeWidthEvery into
// state.TreeWidthLogPath, so the spread of a session tree over time can be
// measured against sessions.SuggestedSpan and sessions.MaxDepth afterwards (ccs tree-stats).
// launch-parents.json keeps only each session's current parent, so it can't
// answer that on its own.

// treeWidthEvery is how often a snapshot is written; treeWidthSlack lets a
// tick a little early count, so a 3-minute watch interval gives one about
// every 9 to 12 minutes rather than every 12.
const (
	treeWidthEvery = 10 * time.Minute
	treeWidthSlack = 90 * time.Second
)

// TreeWidthLine is one parent in one snapshot. Every count is of running
// sessions only.
type TreeWidthLine struct {
	At       string `json:"at"` // RFC3339, the same for every line of a snapshot
	Parent   string `json:"parent"`
	ParentID string `json:"parent_id,omitempty"`
	// Top is the top of its tree (itself when Depth is 0), Depth how many
	// parents up that is, running or not.
	Top   string `json:"top"`
	Depth int    `json:"depth"`
	// Children are its running direct children, Descendants its running
	// sessions at every depth, MaxDepthBelow how many levels below it the
	// deepest of those is (1 when its children have none running), a closed
	// session between them counting as a level, as in the scorecard's depth
	// (sessions.Subtree).
	Children      int `json:"children"`
	Descendants   int `json:"descendants"`
	MaxDepthBelow int `json:"max_depth_below"`
}

// treeWidthLines is the snapshot of rows (the running sessions, each with
// its parent's name as triageRows resolves it): one line per running
// session with a running child, by name. parentOf, every recorded parent
// by name (orgTree's), carries the depth past sessions that aren't running.
func treeWidthLines(rows []TriageRow, parentOf map[string]string, at time.Time) []TreeWidthLine {
	ids, up := map[string]string{}, map[string]string{}
	kids := map[string][]string{}
	for _, r := range rows {
		if r.Name == "" || r.oneShot {
			continue
		}
		if _, ok := ids[r.Name]; !ok {
			ids[r.Name] = r.Session
		}
		if r.Parent != "" && r.Parent != r.Name {
			up[r.Name] = r.Parent
		}
	}
	for child, parent := range up {
		if _, running := ids[parent]; running {
			kids[parent] = append(kids[parent], child)
		}
	}
	parent := func(name string) string { return cmp.Or(up[name], parentOf[name]) }
	under := map[string][]string{} // every recorded child, running or not
	for child := range parentOf {
		under[parent(child)] = append(under[parent(child)], child)
	}
	for child, p := range up {
		if _, recorded := parentOf[child]; !recorded {
			under[p] = append(under[p], child)
		}
	}
	var below func(name string, seen map[string]bool) (desc, depth int)
	below = func(name string, seen map[string]bool) (desc, depth int) {
		for _, k := range under[name] {
			if seen[k] {
				continue
			}
			seen[k] = true
			d, dd := below(k, seen)
			desc += d
			if _, running := ids[k]; running {
				desc++
				depth = max(depth, 1)
			}
			if dd > 0 {
				depth = max(depth, dd+1)
			}
		}
		return desc, depth
	}
	stamp := at.UTC().Format(time.RFC3339)
	var out []TreeWidthLine
	for name, ks := range kids {
		top, depth := name, 0
		seen := map[string]bool{name: true}
		for p := parent(name); p != "" && !seen[p]; p = parent(p) {
			seen[p] = true
			top, depth = p, depth+1
		}
		desc, levels := below(name, map[string]bool{name: true})
		out = append(out, TreeWidthLine{At: stamp, Parent: name, ParentID: ids[name], Top: top, Depth: depth,
			Children: len(ks), Descendants: desc, MaxDepthBelow: levels})
	}
	slices.SortFunc(out, func(a, b TreeWidthLine) int {
		return cmp.Or(cmp.Compare(a.Depth, b.Depth), cmp.Compare(a.Parent, b.Parent))
	})
	return out
}

// treeWidthDue: the last snapshot (the file's time) was treeWidthEvery ago,
// give or take treeWidthSlack. A tick with no tree to write leaves the file
// alone, so the next one with a tree writes at once.
func treeWidthDue(now time.Time) bool {
	info, err := os.Stat(state.TreeWidthLogPath)
	return err != nil || now.Sub(info.ModTime()) >= treeWidthEvery-treeWidthSlack
}

// writeTreeWidth appends a snapshot of rows when one is due.
func writeTreeWidth(rows []TriageRow, now time.Time) error {
	if !treeWidthDue(now) {
		return nil
	}
	names := map[string]string{}
	for _, r := range rows {
		if r.Session != "" && r.Name != "" {
			names[r.Session] = r.Name
		}
	}
	_, parentOf, _ := orgTree(names)
	lines := treeWidthLines(rows, parentOf, now)
	if len(lines) == 0 {
		return nil
	}
	var b bytes.Buffer
	for _, l := range lines {
		data, _ := json.Marshal(l)
		b.Write(data)
		b.WriteByte('\n')
	}
	return state.AppendLines(state.TreeWidthLogPath, b.Bytes(), state.TreeWidthCap)
}

// readTreeWidth is every line at or after from, the rotated file first.
func readTreeWidth(from time.Time) ([]TreeWidthLine, error) {
	var out []TreeWidthLine
	for _, path := range []string{state.TreeWidthLogPath + ".1", state.TreeWidthLogPath} {
		f, err := os.Open(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var l TreeWidthLine
			if json.Unmarshal(sc.Bytes(), &l) != nil {
				continue
			}
			if at, err := time.Parse(time.RFC3339, l.At); err == nil && !at.Before(from) {
				out = append(out, l)
			}
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// TreeStat is a distribution of children per parent per snapshot.
type TreeStat struct {
	Parent    string  `json:"parent,omitempty"` // empty: every parent
	Samples   int     `json:"samples"`          // parent-snapshots
	Median    float64 `json:"median"`
	P90       float64 `json:"p90"`
	Max       int     `json:"max"`
	OverSpan  int     `json:"over_span"`  // samples with more than sessions.SuggestedSpan children, which is no failure
	MaxDepth  int     `json:"max_depth"`  // deepest running tree seen (depth + levels below)
	OverDepth int     `json:"over_depth"` // samples whose running tree is deeper than sessions.MaxDepth
}

// treeStats is the distribution over lines, every parent first, then each
// parent, most samples first. A parent renamed meanwhile is one, under the
// last name its session had.
func treeStats(lines []TreeWidthLine) []TreeStat {
	if len(lines) == 0 {
		return nil
	}
	last := map[string]string{} // lines are oldest first
	for _, l := range lines {
		if l.ParentID != "" {
			last[l.ParentID] = l.Parent
		}
	}
	by := map[string][]TreeWidthLine{}
	for _, l := range lines {
		name := cmp.Or(last[l.ParentID], l.Parent)
		by[name] = append(by[name], l)
	}
	out := []TreeStat{treeStat("", lines)}
	var per []TreeStat
	for p, ls := range by {
		per = append(per, treeStat(p, ls))
	}
	slices.SortFunc(per, func(a, b TreeStat) int {
		return cmp.Or(cmp.Compare(b.Samples, a.Samples), cmp.Compare(a.Parent, b.Parent))
	})
	return append(out, per...)
}

func treeStat(parent string, lines []TreeWidthLine) TreeStat {
	s := TreeStat{Parent: parent, Samples: len(lines)}
	kids := make([]float64, 0, len(lines))
	for _, l := range lines {
		kids = append(kids, float64(l.Children))
		s.Max = max(s.Max, l.Children)
		if l.Children > sessions.SuggestedSpan {
			s.OverSpan++
		}
		d := l.Depth + l.MaxDepthBelow
		s.MaxDepth = max(s.MaxDepth, d)
		if d > sessions.MaxDepth {
			s.OverDepth++
		}
	}
	sort.Float64s(kids)
	at := func(q float64) float64 { // nearest rank, as dist does
		return kids[max(int(math.Ceil(q*float64(len(kids))))-1, 0)]
	}
	s.Median, s.P90 = at(0.5), at(0.9)
	return s
}

// RunTreeStats is `ccs tree-stats`: children per parent over a period, from
// ccs watch's snapshots.
func RunTreeStats(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tree-stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	days := fs.Int("days", 30, "the period: this many days up to now")
	asJSON := fs.Bool("json", false, "print JSON: {\"stats\": [...]}, every parent first")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: ccs tree-stats [--days 30] [--json]\n\nRunning children per running parent, from the snapshots ccs watch writes about every %s\nto %s: the median, 90th percentile and most,\nand how often a parent had more than the suggested %d (fine when each is a separate job),\nand how often its tree went more than %d levels below its orchestrator (the limit).\n", treeWidthEvery, state.TreeWidthLogPath, sessions.SuggestedSpan, sessions.MaxDepth)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return state.ParseExit(err)
	}
	lines, err := readTreeWidth(time.Now().AddDate(0, 0, -*days))
	if err != nil {
		fmt.Fprintln(stderr, "ccs tree-stats:", err)
		return 1
	}
	stats := treeStats(lines)
	if *asJSON {
		if stats == nil {
			stats = []TreeStat{}
		}
		data, _ := json.MarshalIndent(map[string]any{"stats": stats}, "", "  ")
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	if len(stats) == 0 {
		fmt.Fprintf(stdout, "no snapshots in the last %d days (ccs watch writes them to %s)\n", *days, state.TreeWidthLogPath)
		return 0
	}
	fmt.Fprintf(stdout, "%-28s %7s %6s %5s %4s %9s %9s %10s\n", "PARENT", "SAMPLES", "MEDIAN", "P90", "MAX", "OVER "+fmt.Sprint(sessions.SuggestedSpan), "MAX DEPTH", "OVER DEPTH")
	for _, s := range stats {
		fmt.Fprintf(stdout, "%-28s %7d %6.1f %5.1f %4d %9d %9d %10d\n", cmp.Or(s.Parent, "(every parent)"), s.Samples, s.Median, s.P90, s.Max, s.OverSpan, s.MaxDepth, s.OverDepth)
	}
	return 0
}
