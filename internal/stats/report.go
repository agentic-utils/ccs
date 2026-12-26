package stats

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Row is one feature's use in the files kept.
type Row struct {
	Feature Feature `json:"feature"`
	Context string  `json:"context"`
	What    string  `json:"what"`
	Last7   int     `json:"last_7d"`
	Last30  int     `json:"last_30d"`
	Total   int     `json:"total"`
	Keys    int     `json:"by_key,omitempty"`
	Mouse   int     `json:"by_mouse,omitempty"`
	First   string  `json:"first,omitempty"`
	Last    string  `json:"last,omitempty"`
}

// Report is what ccs stats prints.
type Report struct {
	Enabled bool   `json:"enabled"`
	Dir     string `json:"dir"`
	Since   string `json:"since,omitempty"` // the oldest event kept
	Used    []Row  `json:"used"`
	Never   []Row  `json:"never_used"`
	// Background is ccs's own machinery (the bg context): hooks, helpers,
	// ccs serve and ccs mcp starting, a status line's PR lookups.
	Background []Row `json:"background,omitempty"`
}

// Build reads every month file, counts files and the older line files alike,
// and counts each registered feature. A day's bucket is in the 7 and 30 day
// columns when its last use is.
func Build(at time.Time) Report {
	dir := Dir()
	r := Report{Enabled: Enabled(), Dir: dir}
	rows := make(map[Feature]*Row, len(Registry))
	firsts, lasts := map[Feature]int64{}, map[Feature]int64{}
	for _, i := range Registry {
		rows[i.ID] = &Row{Feature: i.ID, Context: i.ID.Context(), What: i.What}
	}
	var oldest int64
	add := func(c Count) {
		row := rows[c.F]
		if row == nil || c.N <= 0 {
			return // a feature since dropped, or a line that isn't ours
		}
		if oldest == 0 || c.First < oldest {
			oldest = c.First
		}
		age := at.Sub(time.Unix(c.Last, 0))
		row.Total += c.N
		if age <= 7*24*time.Hour {
			row.Last7 += c.N
		}
		if age <= 30*24*time.Hour {
			row.Last30 += c.N
		}
		switch c.Via {
		case Key:
			row.Keys += c.N
		case Mouse:
			row.Mouse += c.N
		}
		if firsts[c.F] == 0 || c.First < firsts[c.F] {
			firsts[c.F] = c.First
		}
		if c.Last > lasts[c.F] {
			lasts[c.F] = c.Last
		}
	}
	for _, name := range months(dir) {
		path := filepath.Join(dir, name)
		if strings.HasSuffix(name, countsExt) {
			counts, _ := readCounts(path)
			for _, c := range counts {
				add(c)
			}
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue
			}
			add(Count{F: e.F, Via: e.Via, N: 1, First: e.T, Last: e.T})
		}
		f.Close()
	}
	if oldest > 0 {
		r.Since = day(oldest)
	}
	order := make(map[Feature]int, len(Registry))
	for n, i := range Registry {
		order[i.ID] = n
		row := rows[i.ID]
		switch {
		case row.Total > 0:
			row.First, row.Last = day(firsts[i.ID]), day(lasts[i.ID])
			if row.Context == "bg" {
				r.Background = append(r.Background, *row)
			} else {
				r.Used = append(r.Used, *row)
			}
		case row.Context != "bg":
			r.Never = append(r.Never, *row)
		}
	}
	ctxOrder := map[string]int{"tui": 0, "cli": 1, "mcp": 2, "hook": 3, "watch": 4}
	byUse := func(rows []Row) func(a, b int) bool {
		return func(a, b int) bool {
			x, y := rows[a], rows[b]
			if x.Context != y.Context {
				return ctxOrder[x.Context] < ctxOrder[y.Context]
			}
			if x.Last30 != y.Last30 {
				return x.Last30 > y.Last30
			}
			if x.Total != y.Total {
				return x.Total > y.Total
			}
			return order[x.Feature] < order[y.Feature]
		}
	}
	sort.SliceStable(r.Used, byUse(r.Used))
	sort.SliceStable(r.Background, byUse(r.Background))
	return r
}

func day(t int64) string { return time.Unix(t, 0).Format("2006-01-02") }

// Run is ccs stats.
func Run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	all := fs.Bool("all", false, "list the features never used too")
	off := fs.Bool("off", false, "stop recording feature use")
	on := fs.Bool("on", false, "record feature use again")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `Usage: ccs stats [--all] [--json] [--off | --on]

How often each ccs feature was used on this machine, over 7 and 30 days,
with first and last use, and how many were never used (--all lists them).

ccs records only counts: a feature id, the day, how many times, the first and
last time, the ccs version, where it ran (tui, cli, mcp, watch, bg) and, in
the list, key or mouse: never session names, prompts, paths, repos, PRs or
message text. Background (bg) counts are ccs's own machinery, shown apart. Files: %s, one a month, %d months kept.
Nothing is ever sent anywhere. Off: ccs stats --off, or CCS_NO_STATS=1.

`, Dir(), Keep)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return state.ParseExit(err)
	}
	if *off && *on {
		fmt.Fprintln(stderr, "ccs stats: --off or --on, not both")
		return 2
	}
	if *off || *on {
		if err := SetEnabled(*on); err != nil {
			fmt.Fprintln(stderr, "ccs stats:", err)
			return 1
		}
		if *on {
			fmt.Fprintln(stdout, "Feature stats on")
		} else {
			fmt.Fprintln(stdout, "Feature stats off: nothing more is recorded (the files kept are left as they are)")
		}
		return 0
	}
	r := Build(time.Now())
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.Encode(r)
		return 0
	}
	state := "on"
	if !r.Enabled {
		state = "off (ccs stats --on)"
	}
	fmt.Fprintf(stdout, "Feature stats: %s · %s\n", state, r.Dir)
	if r.Since == "" {
		fmt.Fprintln(stdout, "Nothing recorded yet.")
		return 0
	}
	fmt.Fprintf(stdout, "Since %s\n\n", r.Since)
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "FEATURE\t7D\t30D\tALL\tKEY/MOUSE\tFIRST\tLAST\tWHAT")
	for _, row := range r.Used {
		km := ""
		if row.Context == "tui" && row.Keys+row.Mouse > 0 {
			km = fmt.Sprintf("%d/%d", row.Keys, row.Mouse)
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s\t%s\t%s\t%s\n", row.Feature, row.Last7, row.Last30, row.Total, km, row.First, row.Last, row.What)
	}
	w.Flush()
	if len(r.Background) > 0 {
		fmt.Fprintln(stdout, "\nBackground: ccs's own machinery, not a feature anyone chose:")
		w = tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "FEATURE\t7D\t30D\tALL\tFIRST\tLAST\tWHAT")
		for _, row := range r.Background {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s\t%s\t%s\n", row.Feature, row.Last7, row.Last30, row.Total, row.First, row.Last, row.What)
		}
		w.Flush()
	}
	if len(r.Never) > 0 {
		if !*all { // most of the registry, so it would push the rest off the screen
			fmt.Fprintf(stdout, "\n%d features never used since %s: ccs stats --all lists them\n", len(r.Never), r.Since)
			return 0
		}
		fmt.Fprintf(stdout, "\n%d features never used since %s:\n", len(r.Never), r.Since)
		w = tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		for _, row := range r.Never {
			fmt.Fprintf(w, "  %s\t%s\n", row.Feature, row.What)
		}
		w.Flush()
	}
	return 0
}
