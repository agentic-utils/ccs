package transcript

import (
	"bufio"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

const binHelp = `ccs bin - conversations deleted with Ctrl+X D, and the originals of those
shrunk with Ctrl+X X

  ccs bin                    list them, the latest deletion first
  ccs bin restore <id>       bring one back (its id, the start of it, or its name)
  ccs bin empty [<id>]       delete one, or all of them, for good; asks first
                             (--yes doesn't ask)

Each is deleted for good 30 days after it went in ("bin_days" in ccs's
settings.json changes that); an original after 3 days, or sooner past 2GB of
them. An original goes back only while the conversation hasn't been used since.
`

// RunBin is `ccs bin`.
func RunBin(args []string, stdin io.Reader, stdout, stderr io.Writer, now time.Time, checkClosed func(string) error) int {
	yes := false
	var words []string
	for _, a := range args {
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprint(stdout, binHelp)
			return 0
		case a == "-y" || a == "--yes":
			yes = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "ccs bin: unknown flag %s (try ccs bin --help)\n", a)
			return 2
		default:
			words = append(words, a)
		}
	}
	entries, err := Bin()
	if err != nil {
		fmt.Fprintf(stderr, "ccs bin: %v\n", err)
		return 1
	}
	verb := ""
	if len(words) > 0 {
		verb = words[0]
	}
	switch {
	case verb == "" || verb == "list" && len(words) == 1:
		fmt.Fprint(stdout, binText(entries, now))
		return 0
	case verb == "restore" && len(words) == 2:
		e, err := findInBin(entries, words[1])
		if err == nil {
			err = e.Restore(checkClosed)
		}
		if err != nil {
			fmt.Fprintf(stderr, "ccs bin: not restored: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Restored %q\n", e.Topic)
		return 0
	case verb == "empty" && len(words) <= 2:
		if len(words) == 2 {
			e, err := findInBin(entries, words[1])
			if err != nil {
				fmt.Fprintf(stderr, "ccs bin: %v\n", err)
				return 1
			}
			entries = []BinEntry{e}
		}
		if len(entries) == 0 {
			fmt.Fprintln(stdout, "The bin is empty")
			return 0
		}
		if !yes {
			what := fmt.Sprintf("%d conversations", len(entries))
			if len(entries) == 1 {
				what = fmt.Sprintf("%q", entries[0].Topic)
			}
			fmt.Fprintf(stdout, "Delete %s for good? It can't be undone. [y/N] ", what)
			answer, _ := bufio.NewReader(stdin).ReadString('\n')
			if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
				fmt.Fprintln(stdout, "Nothing deleted")
				return 1
			}
		}
		code := 0
		for _, e := range entries {
			if err := e.Erase(); err != nil {
				fmt.Fprintf(stderr, "ccs bin: %q is still there: %v\n", e.Topic, err)
				code = 1
			}
		}
		if code == 0 {
			fmt.Fprintf(stdout, "Deleted %d for good\n", len(entries))
		}
		return code
	}
	fmt.Fprint(stderr, binHelp)
	return 2
}

// findInBin is the entry ref names: its id, the start of its id, or its
// name; of one session deleted more than once, the latest.
func findInBin(entries []BinEntry, ref string) (BinEntry, error) {
	var found []BinEntry
	for _, e := range entries {
		if e.SessionID == ref {
			return e, nil
		}
		if strings.HasPrefix(e.SessionID, ref) || strings.EqualFold(e.Topic, ref) {
			found = append(found, e)
		}
	}
	if len(found) == 0 {
		return BinEntry{}, fmt.Errorf("nothing in the bin is called %q (ccs bin lists it)", ref)
	}
	for _, e := range found[1:] {
		if e.SessionID != found[0].SessionID {
			return BinEntry{}, fmt.Errorf("%q matches more than one: use the id (%s, %s)", ref, found[0].SessionID, e.SessionID)
		}
	}
	return found[0], nil
}

func binText(entries []BinEntry, now time.Time) string {
	if len(entries) == 0 {
		return "The bin is empty\n"
	}
	var b strings.Builder
	for _, e := range entries {
		days := max(int(e.Expires().Sub(now).Hours()/24), 0)
		topic := strings.Join(strings.Fields(e.Topic), " ")
		did := "deleted"
		if e.Shrunk != nil {
			did = "original from before it was shrunk"
		}
		fmt.Fprintf(&b, "%s  %s %s, %d days left, %s, %s\n    %s\n",
			Truncate(e.SessionID, 8), did, e.Deleted.Local().Format("2 Jan 15:04"), days, FormatBytes(e.Size), filepath.Base(e.Cwd), Truncate(topic, 100))
	}
	b.WriteString("\nccs bin restore <id> brings one back\n")
	return b.String()
}
