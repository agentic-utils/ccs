// Package usage adds up what each Claude Code session used, from the token
// counts in its transcripts, and keeps the real allowance percentages ccs
// fetches, so the two can be shown together. Claude reports only the
// account's total, so a session's part is an estimate: its share of the use
// ccs can see on this machine, never a share of the allowance.
package usage

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/state"
)

// Dir holds the package's files, beside the settings. Stubbed in tests.
var Dir = func() string { return filepath.Join(filepath.Dir(state.SettingsPath), "usage") }

const (
	// Keep is how far back use is kept: this week and the one before it.
	Keep = 15 * 24 * time.Hour
	// bucket is the time a row covers: the 5-hour window can start at any
	// ten minutes. Rows older than fineFor are merged into hours, as the
	// weekly limit resets on the hour.
	bucket  = 10 * time.Minute
	coarse  = time.Hour
	fineFor = 6 * time.Hour
)

// price is dollars per million tokens of a model, input and output. The
// list prices of July to December 2026 (platform.claude.com's pricing page).
type price struct {
	match         string // in the model's id; the first that fits
	input, output float64
}

var prices = []price{
	{"fable-5-2", 8, 40}, {"mythos-5-2", 8, 40}, {"fable", 10, 50}, {"mythos", 10, 50},
	{"opus-4-1", 15, 75}, {"opus-4-2025", 15, 75}, {"opus-4-", 5, 25}, {"opus-5-5", 4, 20}, {"opus-5-6", 4, 20}, {"opus-5", 5, 25}, {"opus", 4, 20},
	{"sonnet-4", 3, 15}, {"sonnet", 2, 10},
	{"haiku-4", 1, 5}, {"haiku", 0.1, 0.5},
}

// haikuLong is what Haiku 5 costs over its short-prompt price, for a prompt
// over haikuShort tokens.
const (
	haikuShort = 100_000
	haikuLong  = 5
)

// readWeight is what re-reading a token of the conversation counts for next
// to sending it new. Claude's newest models list it at 0.05, but 0.1, the
// older models' price, follows the real 5-hour percentage closer (spread 8%
// against 13% over ten windows whose percentage was known).
const readWeight = 0.1

// tokens is one reply's counts.
type tokens struct {
	Input, Write5m, Write1h, Read, Output int64
}

func (t tokens) context() int64 { return t.Input + t.Write5m + t.Write1h + t.Read }

// cost is a reply's use by part, in list-price dollars but for readWeight.
// It is a unit for comparing sessions, not a bill.
func (t tokens) cost(model string) (input, write, read, output float64) {
	p := price{"", 4, 20} // a model ccs doesn't know: as the current Opus
	for _, x := range prices {
		if strings.Contains(model, x.match) {
			p = x
			break
		}
	}
	if p.match == "haiku" && t.context() > haikuShort {
		p.input, p.output = p.input*haikuLong, p.output*haikuLong
	}
	in := p.input / 1e6
	return in * float64(t.Input), in * (1.25*float64(t.Write5m) + 2*float64(t.Write1h)),
		in * readWeight * float64(t.Read), p.output / 1e6 * float64(t.Output)
}

// Row is what one session used in one stretch of time, on one model.
type Row struct {
	key
	Sums
}

type key struct {
	Session string `json:"s"`
	At      int64  `json:"t"` // the start of its stretch, unix seconds
	Model   string `json:"m,omitempty"`
	Account string `json:"a,omitempty"` // who paid, when ccs saw the session running at the time; else ""
	Sub     bool   `json:"b,omitempty"` // its subagents' use
	Notice  bool   `json:"n,omitempty"` // in turns a notice started, not the user
}

// Sums are figures that add up.
type Sums struct {
	Cost    float64 `json:"c"`
	Write   float64 `json:"w,omitempty"` // of Cost: sending new text, kept to be re-read
	Read    float64 `json:"r,omitempty"` // of Cost: re-reading the conversation
	Output  float64 `json:"o,omitempty"` // of Cost: writing replies
	Resent  float64 `json:"x,omitempty"` // of Write: the whole conversation again after an hour or more idle
	Resends int     `json:"k,omitempty"` // how many times
	Replies int     `json:"i"`
	Turns   int     `json:"u,omitempty"` // turns started
	Context int64   `json:"l,omitempty"` // the replies' contexts added up
}

// Add adds o to s.
func (s *Sums) Add(o Sums) {
	s.Cost += o.Cost
	s.Write += o.Write
	s.Read += o.Read
	s.Output += o.Output
	s.Resent += o.Resent
	s.Resends += o.Resends
	s.Replies += o.Replies
	s.Turns += o.Turns
	s.Context += o.Context
}

// Name is what a session is called and where it works.
type Name struct {
	Name   string `json:"name,omitempty"`
	Custom bool   `json:"custom,omitempty"` // the user, or a launch, gave it
	Cwd    string `json:"cwd,omitempty"`
}

// Record is usage.json: every row kept, and how far each transcript has been
// read, in one file so that one never gets ahead of the other.
type Record struct {
	Version int                 `json:"version"`
	Rows    []Row               `json:"rows"`
	Names   map[string]Name     `json:"names"`
	Files   map[string]fileRead `json:"files"`
	ReadAt  time.Time           `json:"read_at"`
}

func recordPath() string { return filepath.Join(Dir(), "usage.json") }

// Load is the record as last saved. A damaged one is as good as none: the
// next Read builds it again from the transcripts.
func Load() (Record, error) {
	var r Record
	if err := state.ReadRecord(recordPath(), &r); state.Unreadable(err) {
		return Record{}, err
	} else if err != nil || r.Version != version {
		return Record{}, nil
	}
	return r, nil
}

// Since is each session's use from from on.
func (r Record) Since(from time.Time) []Row {
	var out []Row
	for _, row := range r.Rows {
		if row.At >= from.Unix() {
			out = append(out, row)
		}
	}
	return out
}
