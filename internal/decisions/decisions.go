// Package decisions keeps a record of what was decided: why it came up, the
// options, what was chosen and why, and who chose. The user's answers to
// sessions' questions are read from the transcripts (read.go); agents log
// the choices they made themselves. Nothing is dropped by age, and nothing
// leaves the machine.
package decisions

import (
	"cmp"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// Who decided.
const (
	ByUser  = "user"
	ByAgent = "agent"
)

// How ccs knows of a decision.
const (
	ViaTab       = "tab"       // answered where it was asked
	ViaCCS       = "ccs"       // answered in ccs
	ViaLogged    = "logged"    // an agent logged it
	ViaSentBack  = "sent back" // the user changed an earlier one from ccs
	ViaRecovered = "recovered" // read from an agent's prose, after the fact
)

// Decision is one choice someone made.
type Decision struct {
	ID string `json:"id"` // from what it was read from (NewID), so the same one is never kept twice
	// Title names the choice, in one line a person can skim.
	Title string `json:"title"`
	// Subject is what it was about, in a line, when the title says only what
	// was chosen. About works one out for those without.
	Subject  string   `json:"subject,omitempty"`
	Context  string   `json:"context,omitempty"`  // why it came up
	Question string   `json:"question,omitempty"` // the question's own words, for an answer
	Options  []Option `json:"options,omitempty"`
	Other    string   `json:"other,omitempty"` // the answer in the user's own words, when it's none of the options
	// Why is the reason whoever decided gave. For the user's, only what they
	// wrote: an option's description is the agent's case for it.
	Why string    `json:"why,omitempty"`
	By  string    `json:"by"`
	Via string    `json:"via"`
	At  time.Time `json:"at"`
	// The session that asked, or that decided.
	Session   string `json:"session,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Agent     string `json:"agent,omitempty"` // claude, codex or agy
	Model     string `json:"model,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Link      string `json:"link,omitempty"`       // its PR or ticket
	Replaces  string `json:"replaces,omitempty"`   // the decision this one changed
	ChangedBy string `json:"changed_by,omitempty"` // the one that changed it

	extra map[string]json.RawMessage // fields this build doesn't know, written back as they were
}

// Option is one of the choices there were.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Chosen      bool   `json:"chosen,omitempty"`
	Recommended bool   `json:"recommended,omitempty"` // whoever asked recommended it
}

// Chosen is what was chosen: the options' labels, then any own words.
func (d Decision) Chosen() []string {
	var out []string
	for _, o := range d.Options {
		if o.Chosen {
			out = append(out, o.Label)
		}
	}
	if d.Other != "" {
		out = append(out, d.Other)
	}
	return out
}

// Who is who decided, for a person: "you", or the agent by its session's
// name with its kind and model.
func (d Decision) Who() string {
	if d.By == ByUser {
		return "you"
	}
	agent := d.Agent
	if m := transcript.ShortModel(transcript.Conversation{ActiveModel: d.Model}); m != "" {
		agent = strings.TrimPrefix(agent+", "+m, ", ")
	}
	switch {
	case d.Session == "":
		return cmp.Or(agent, "an agent")
	case agent == "":
		return d.Session
	}
	return d.Session + " (" + agent + ")"
}

// Repo is the name of the folder it was decided in, a worktree's as its
// repo's.
func (d Decision) Repo() string {
	if d.Cwd == "" {
		return ""
	}
	return filepath.Base(transcript.GroupFolder(d.Cwd))
}

// NewID is the id of the decision that parts (where it was read from) name:
// the same parts always give the same id.
func NewID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:]))[:8]
}

// The longest each text may be, in characters.
const (
	TitleMax = 120
	textMax  = 3000 // context, question, own words, why
	labelMax = 300
	descMax  = 1500
	optsMax  = 20
)

// clean is d as it's kept: no escapes or control characters, no secrets, no
// text past its limit. Everything stored goes through it.
func (d Decision) clean() Decision {
	d.Title, d.Subject = line(d.Title, TitleMax), line(d.Subject, TitleMax)
	d.Context, d.Question = text(d.Context, textMax), text(d.Question, textMax)
	d.Other, d.Why = text(d.Other, textMax), text(d.Why, textMax)
	d.Session, d.Agent, d.Model = line(d.Session, 200), line(d.Agent, 40), line(d.Model, 100)
	d.Cwd = transcript.CleanText(d.Cwd)
	if l := transcript.CleanText(d.Link); Redact(l) != l {
		d.Link = ""
	}
	opts := make([]Option, 0, len(d.Options))
	for _, o := range d.Options[:min(len(d.Options), optsMax)] {
		o.Label, o.Description = line(o.Label, labelMax), text(o.Description, descMax)
		opts = append(opts, o)
	}
	d.Options = opts
	return d
}

func line(s string, limit int) string {
	return Cut(strings.Join(strings.Fields(Redact(transcript.CleanText(s))), " "), limit)
}

func text(s string, limit int) string {
	return Cut(strings.TrimSpace(Redact(strings.ReplaceAll(transcript.CleanText(s), "\t", "    "))), limit)
}

// Cut is s in at most limit characters, cut between words with ….
func Cut(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)[:limit-1]
	out := string(r)
	if i := strings.LastIndexAny(out, " \n"); i > len(out)*2/3 {
		out = out[:i]
	}
	return strings.TrimRight(out, " \n,;:.") + "…"
}

// Dir is the folder the record is kept in: a file a month (monthPath), so a
// new decision rewrites one month and a damaged file costs at most its own.
// Stubbed in tests.
var Dir = func() string { return filepath.Join(filepath.Dir(state.MarksPath), "decisions") }

// month is one month's file.
type month struct {
	Decisions []Decision `json:"decisions"`
}

func monthPath(at time.Time) string {
	return filepath.Join(Dir(), at.UTC().Format("2006-01")+".json")
}

// monthFiles is the months there are.
func monthFiles() []string {
	files, _ := filepath.Glob(filepath.Join(globEscape(Dir()), "[0-9][0-9][0-9][0-9]-[0-9][0-9].json"))
	return files
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// loaded is each month as last read, reused while its file is unchanged.
var loaded = struct {
	sync.Mutex
	months map[string]loadedMonth
}{months: map[string]loadedMonth{}}

type loadedMonth struct {
	size int64
	mod  time.Time
	list []Decision
}

// readMonth is the decisions in the file at path. Not to be changed: other
// callers hold the same slice.
func readMonth(path string) ([]Decision, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	loaded.Lock()
	was, ok := loaded.months[path]
	loaded.Unlock()
	if ok && was.size == info.Size() && was.mod.Equal(info.ModTime()) {
		return was.list, nil
	}
	var m month
	if err := state.ReadRecord(path, &m); err != nil {
		return m.Decisions, err
	}
	loaded.Lock()
	loaded.months[path] = loadedMonth{info.Size(), info.ModTime(), m.Decisions}
	loaded.Unlock()
	return m.Decisions, nil
}

// Load is every decision, newest first, those asked together in the order
// they were asked, and the first month that couldn't be read, if any: the
// rest are still there.
func Load() ([]Decision, error) {
	var out []Decision
	var first error
	for _, p := range monthFiles() {
		list, err := readMonth(p)
		out = append(out, list...)
		first = cmp.Or(first, err)
	}
	// A failed cross-month save can leave only the earlier month updated.
	// Never infer absence from a partial read.
	if first == nil {
		ids := make(map[string]bool, len(out))
		for _, d := range out {
			ids[d.ID] = true
		}
		for i, d := range out {
			if d.ChangedBy != "" && !ids[d.ChangedBy] {
				out[i].ChangedBy = ""
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Decision) int {
		return cmp.Or(b.At.Compare(a.At), strings.Compare(a.SessionID, b.SessionID)) // else as the file has them
	})
	return out, first
}

// Stamp changes whenever the record does, for a caller that keeps what
// Load gave it.
func Stamp() string {
	var b strings.Builder
	for _, p := range monthFiles() {
		if info, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%s %d %d\n", filepath.Base(p), info.Size(), info.ModTime().UnixNano())
		}
	}
	return b.String()
}

// lock holds the record for one writer across every ccs process.
func lock() (func(), error) {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(Dir(), "write.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil // closing drops the lock
}

// Add keeps the decisions that aren't kept yet, by id, and says how many
// those were. One that replaces another marks that one changed.
func Add(ds ...Decision) (int, error) {
	if len(ds) == 0 {
		return 0, nil
	}
	unlock, err := lock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	months, where := map[string][]Decision{}, map[string]string{} // by path; each id's path
	var damaged []string
	for _, p := range monthFiles() {
		list, err := readMonth(p)
		if state.Unreadable(err) {
			return 0, err // what it holds isn't known, so neither is what's new
		}
		if err != nil {
			damaged = append(damaged, p)
		}
		months[p] = list
		for _, d := range list {
			where[d.ID] = p
		}
	}
	dirty, added := map[string]bool{}, 0
	own := func(p string) { // the slice readMonth gave is shared: change a copy
		if !dirty[p] {
			months[p], dirty[p] = slices.Clone(months[p]), true
		}
	}
	for _, d := range ds {
		if _, ok := where[d.ID]; ok || d.ID == "" || d.At.IsZero() {
			continue
		}
		p := monthPath(d.At)
		own(p)
		months[p] = append(months[p], d.clean())
		where[d.ID] = p
		added++
		if q, ok := where[d.Replaces]; ok && d.Replaces != "" {
			own(q)
			for i := range months[q] {
				if months[q][i].ID == d.Replaces {
					months[q][i].ChangedBy = d.ID
				}
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(dirty)) {
		if err := state.SaveRecord(p, month{months[p]}); err != nil {
			return 0, err
		}
	}
	for _, p := range damaged {
		if dirty[p] { // kept aside and started again: the transcripts still have its answers
			forgetRead()
			break
		}
	}
	return added, nil
}

// Find is the decision with id.
func Find(id string) (Decision, bool) {
	all, _ := Load()
	id = strings.ToLower(strings.TrimSpace(id))
	for _, d := range all {
		if d.ID == id && id != "" {
			return d, true
		}
	}
	return Decision{}, false
}

// decisionJSON is Decision without its JSON methods.
type decisionJSON Decision

var ownFields = func() map[string]bool {
	m := map[string]bool{}
	t := reflect.TypeFor[decisionJSON]()
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" {
			m[name] = true
		}
	}
	return m
}()

// UnmarshalJSON reads a decision, keeping the fields this build doesn't
// know: sessions keep running the ccs they started with, so an older one
// rewrites a month a newer one wrote.
func (d *Decision) UnmarshalJSON(data []byte) error {
	var a decisionJSON
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for k := range all {
		if ownFields[k] {
			delete(all, k)
		}
	}
	*d = Decision(a)
	if len(all) > 0 {
		d.extra = all
	}
	return nil
}

// MarshalJSON writes a decision with the fields it was read with that this
// build doesn't know.
func (d Decision) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(decisionJSON(d))
	if err != nil || len(d.extra) == 0 {
		return data, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	for k, v := range d.extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return json.Marshal(all)
}
