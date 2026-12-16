package transcript

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Cloud sessions a session launched itself: a Bash call that runs claude
// --cloud (directly, under script, or through a script whose name says
// cloud-launch), then a claude.ai/code session address in one of that
// session's tool results soon after: the launch's own output, or a later
// grep or cat of the log it wrote. sessions.RecordTranscriptClouds puts
// them in cloud-sessions.json beside ccs launch --cloud's own records, so
// they show as cloud rows under this session. An address with no launch
// before it (a pasted link, a PR body read with gh) is never one.

// CloudLaunch is a cloud session a session launched, by its address.
type CloudLaunch struct {
	ID   string // session_…, as its address names it
	At   string // when the launching Bash call ran
	Name string // the --name or brief file's name the command gave, "" if none
}

// cloudPend is a cloud launch call still waiting for the address it printed.
type cloudPend struct {
	CallID string
	At     time.Time
	Ts     string
	Name   string
	Used   bool // it has been given an address by a later result
}

// CloudLaunchWindow is how long after a cloud launch call an address in a
// tool result still counts as that launch's: claude --cloud takes up to a
// few minutes, and the log is usually read in a later call.
const CloudLaunchWindow = 15 * time.Minute

var (
	// cloudLaunchCmd: a shell command that starts a cloud session.
	cloudLaunchCmd = regexp.MustCompile(`(?:^|[\s/;&|(` + "`" + `'"])claude\s(?:[^\n;&|]*\s)?--cloud(?:[\s=]|$)|cloud-launch`)
	// cloudAddr is a cloud session's address.
	cloudAddr = regexp.MustCompile(`https://claude\.ai/code/(session_[A-Za-z0-9]{8,64})`)
	// cloudNameFlag is --name or -n and its value in a launch command.
	cloudNameFlag = regexp.MustCompile(`(?:^|\s)(?:--name[=\s]|-n\s)\s*['"]?([A-Za-z0-9._-]{1,64})`)
	// cloudBriefArg is an argument naming a brief file.
	cloudBriefArg = regexp.MustCompile(`([^\s'"/]+)\.(?:md|txt)(?:['"]|\s|$)`)
	nameChars     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// IsCloudLaunchCmd: cmd, a Bash command, starts a cloud session.
func IsCloudLaunchCmd(cmd string) bool { return cloudLaunchCmd.MatchString(cmd) }

// CloudLaunchName is the name a cloud launch command gives its session: its
// --name, else its brief file's name without the extension, else "".
func CloudLaunchName(cmd string) string {
	if m := cloudNameFlag.FindStringSubmatch(cmd); m != nil {
		return m[1]
	}
	for _, m := range cloudBriefArg.FindAllStringSubmatch(cmd, -1) {
		if n := m[1]; nameChars.MatchString(n) && !strings.EqualFold(filepath.Base(n), "cloud-launch") {
			return n
		}
	}
	return ""
}

// CloudIDs is every distinct cloud session id addressed in text, in order.
func CloudIDs(text string) []string {
	var out []string
	for _, m := range cloudAddr.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// noteCloudCall remembers a Bash call that launches a cloud session.
func noteCloudCall(conv *Conversation, call toolCall, ts string) {
	if call.Name != "Bash" {
		return
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(call.Input, &in) != nil || !IsCloudLaunchCmd(in.Command) {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return
	}
	conv.cloudPending = append(slices.Clone(conv.cloudPending), cloudPend{CallID: call.ID, At: at, Ts: ts, Name: CloudLaunchName(in.Command)})
}

// noteCloudResult takes the cloud addresses a tool result shows for the
// launches waiting on one: every address in the launch call's own result,
// else one address per launch, the oldest launch first, within
// CloudLaunchWindow. Launches past the window are forgotten.
func noteCloudResult(conv *Conversation, id string, content json.RawMessage, ts string) {
	if len(conv.cloudPending) == 0 {
		return
	}
	now, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return
	}
	pend := slices.DeleteFunc(slices.Clone(conv.cloudPending), func(p cloudPend) bool { return now.Sub(p.At) > CloudLaunchWindow })
	defer func() { conv.cloudPending = pend }()
	if !strings.Contains(string(content), "claude.ai/code/session_") {
		return
	}
	known := func(x string) bool {
		return slices.ContainsFunc(conv.CloudLaunches, func(c CloudLaunch) bool { return c.ID == x })
	}
	var ids []string
	for _, x := range CloudIDs(resultAllText(content)) {
		if !known(x) {
			ids = append(ids, x)
		}
	}
	if len(ids) == 0 {
		return
	}
	add := func(p *cloudPend, x string) {
		conv.CloudLaunches = append(slices.Clone(conv.CloudLaunches), CloudLaunch{ID: x, At: p.Ts, Name: p.Name})
		p.Used = true
	}
	if i := slices.IndexFunc(pend, func(p cloudPend) bool { return p.CallID == id }); i >= 0 {
		for _, x := range ids {
			add(&pend[i], x)
		}
		return
	}
	for i := range pend {
		if len(ids) == 0 {
			break
		}
		if !pend[i].Used && !now.Before(pend[i].At) {
			add(&pend[i], ids[0])
			ids = ids[1:]
		}
	}
	pend = slices.DeleteFunc(pend, func(p cloudPend) bool { return p.Used && p.CallID != id })
}

// resultAllText is every text block of a tool result, not only the first.
func resultAllText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct{ Text string }
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, x := range blocks {
		b.WriteString(x.Text)
		b.WriteByte('\n')
	}
	return b.String()
}
