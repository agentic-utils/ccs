// Package transcript reads Claude Code and Codex session transcripts into
// Conversations: full and incremental parsing behind a cache, search text
// and the search rule, background tasks and spawned sessions, PR links in
// gh output, messages between sessions, token figures, and lossless pruning.
package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/net/html/atom"

	"github.com/agentic-utils/ccs/internal/proc"
	"github.com/agentic-utils/ccs/internal/state"
)

// Message represents a conversation message
type Message struct {
	Role string `json:"role"` // user, assistant, sent (a SendMessage to another session), channel (a plugin's event) or compact (a compaction's summary, RoleCompact)
	Text string `json:"text"`
	Ts   string `json:"ts"`
	To   string `json:"to,omitempty"`   // sent: the address (uds:…sock or an agent id)
	Note string `json:"note,omitempty"` // sent: its summary
}

// RoleCompact is a compaction's summary of the conversation before it
// (isCompactSummary): written as a user line, but nobody typed it, so it is
// drawn folded (CompactNote) and never counts as anyone speaking.
const RoleCompact = "compact"

// CompactNote is the one dim line a compaction's summary folds to.
const CompactNote = "▸ compacted · summary of the conversation before"

// Conversation represents a parsed conversation
type Conversation struct {
	PromptCache PromptCache `json:"-"`

	SessionID      string     `json:"session_id"`
	Title          string     `json:"title"`               // custom-title (user-set) or ai-title
	IsCustomTitle  bool       `json:"is_custom_title"`     // true only when Title came from a user-set custom-title
	Unwritten      bool       `json:"unwritten,omitempty"` // a running session with no message yet: a list row, never parsed from a transcript
	Spawned        bool       `json:"spawned"`             // started by a script/another session (sdk-cli) or a team lead, not typed by you
	Team           string     `json:"team,omitempty"`      // a teammate's team (teamName), whose lead started it: TeamLead
	Cwd            string     `json:"cwd"`
	FirstTimestamp string     `json:"first_timestamp"`
	LastTimestamp  string     `json:"last_timestamp"`
	Messages       []Message  `json:"messages"`
	FilePath       string     `json:"file_path"`      // Full path to the .jsonl file
	Size           int64      `json:"size"`           // .jsonl file size in bytes
	ContextTokens  int        `json:"context_tokens"` // conversation size as of the last reply (input + cache reads/writes)
	PeakContext    int        `json:"peak_context"`   // largest context seen; over 200k proves a 1M window
	Model          string     `json:"model"`          // model of the last real reply
	ActiveModel    string     `json:"active_model"`   // the model in use now: last reply's, or a later /model switch
	Model1M        bool       `json:"model_1m"`       // the last /model switch chose a 1M-context model
	LastError      string     `json:"last_error"`     // latest surfaced API error, cleared by a later successful reply
	LastErrorTs    string     `json:"last_error_ts"`
	Usage          TokenUsage `json:"usage"`               // summed over replies (main transcript, not subagents)
	Kind           string     `json:"kind,omitempty"`      // "codex" for Codex, "agy" for agy CLI; empty for Claude's
	Reasoning      int64      `json:"reasoning,omitempty"` // Codex: reasoning tokens, part of Usage.Output
	Cost           float64    `json:"cost,omitempty"`      // Codex: USD at OpenAI's prices (openAIPrices); 0 when a model isn't in the table
	Unpriced       bool       `json:"unpriced,omitempty"`  // Codex: some usage came from a model openAIPrices doesn't have
	ParentID       string     `json:"parent_id,omitempty"` // a Codex or agy subagent's parent thread/conversation
	// ForkedFrom is the session this one was branched from: the lines copied
	// into a branch each name it (forkedFrom), the latest winning. "" for a
	// session that isn't a branch. Raw: matched, never drawn.
	ForkedFrom  string       `json:"forked_from,omitempty"`
	Window      int          `json:"-"` // the context window the transcript states (Codex does); 0: inferred from the model
	CodexBusy   bool         // a Codex session's last turn hasn't finished
	codexInputs []codexInput // evidence for sends, independent of the display filters
	AgyBusy     bool         // an agy session's last turn hasn't finished
	// Owner is the claude.ai account and organisation a Claude Code
	// conversation belongs to, from its session-owner lines (account.go),
	// not always the one it runs on; zero when the transcript has none.
	Owner Owner `json:"owner,omitzero"`
	// Plan is the plan a Codex session's rate limits name (plan_type), the
	// latest seen; "" when none was.
	Plan        string       `json:"plan,omitempty"`
	CodexLimits *CodexLimits `json:"-"`

	// SearchLower is the search text (SearchTextOf) lower-cased, built once
	// at parse and shared through ParseCache, so a refresh doesn't rebuild
	// it for unchanged conversations. Only the lower-cased copy is kept:
	// matching never needs the original case, and a second copy of every
	// message beside Messages was a quarter of the list's heap.
	// SearchTextOf builds the original on demand (ccs --dump).
	SearchLower string

	// Incremental parsing state: bytes consumed up to the last complete line,
	// and whether a user line was seen (it decides Spawned).
	ParsedBytes   int64
	sawUser       bool
	firstCwd      string          // the folder its first user line was in
	lastCwd       string          // the folder its latest user line was in; Cwd falls back to it when firstCwd is gone (resolveCwd)
	sdkCLI        bool            // its first user line's entrypoint is sdk-cli (claude -p)
	firstPrompt   string          // the first promptId seen
	morePrompts   bool            // a second promptId: something talked to it after its first prompt
	CodexExec     bool            // a Codex session started by codex exec
	AgyPrint      bool            // an agy conversation started by agy -p (print mode), not typed in
	Queued        []string        // recent messages the session has queued (peers, ccs's socket, or typed while it's busy), for delivery status
	Queue         []QueuedMessage // messages still in its queue, not taken in yet (queue.go); QueuedNow is what to show
	queueTaken    []string        // keys of queued messages a remove took out, until the copy taken in is seen (queue.go)
	lastUsageID   string          // one reply spans several lines with the same id and usage; count it once
	TailApplied   bool            // an unterminated last line parsed as a record, so resuming at ParsedBytes would repeat it
	lastTurnTs    string          // its last user or assistant line's timestamp (LastTurnLine)
	openTools     []string        // the turn's tool calls without a result yet, by id (ToolRunning)
	UsageReset    time.Time       `json:"-"`
	LoginLapsed   bool            // LastError is a login that no longer works (login.go); until a reply
	LoginWorkedTs string          // the last reply or /login: its login worked then
	Pending       *toolCall       // the last tool call still without a result: what a waiting session asks about
	PRs           []string        // its PRs, first touched first: Claude Code's pr-link records, and those gh pr create/merge printed (ghPRCall)
	pendingSends  []pendingSend   // send_message calls awaiting their returned ID
	HasSends      bool            `json:"-"` // refresh the selected session’s inbox labels on live ticks
	GHCalls       []string        // gh pr create/merge calls awaiting their output
	Artifacts     []Artifact      // claude.ai pages it published, opened or read with the Artifact tool, first touched first (artifacts.go)
	artifactCalls []artifactCall  // Artifact calls awaiting their result
	Spawns        []SpawnCmd      // claude -p commands it ran, to find the sessions they started
	Launches      []string        // names it started with launch_session or ccs launch, oldest first: evidence for ccs reorg
	CloudLaunches []CloudLaunch   // cloud sessions it launched with claude --cloud, by the address a result then showed (cloudlaunch.go)
	cloudPending  []cloudPend     // cloud launch calls still waiting for that address
	Peers         []PeerRef       // its messages to and from other sessions, to link the two ends
	outputs       []replyOutput   // each reply's output tokens, for the working line's count this turn
	turnEnd       time.Time       // the last turn end the transcript records (turn_duration, stop_hook_summary, Codex's task_complete)
	turnBegan     time.Time       // the first user line after turnEnd: when the next turn began; zero until one
	turnStirred   bool            // a user or assistant line (or a queued prompt) came after turnEnd, in file order
	Tools         []ToolUse       // its tool calls and turn ends, for the preview; not messages, so counts, times and search ignore them
	Asks          []Ask           // its AskUserQuestion menus and their answers (asks.go), for read_session; not messages either
	PeerNotes     map[int]string  // set on the copy the preview draws: each peer message's other end (peerLabels)
	FoldSteps     bool            // set on the copy the preview draws: fold each turn's steps into one line (^T S off)
	OpenSteps     map[int]bool    // set on the copy the preview draws: folds opened by a click, by their first item's place
	calls         []BgTask        // Bash/Agent/Monitor calls awaiting the result that says whether they went to the background
	Tasks         []BgTask        // its background tasks (tasks.go)
	Schedules     []Schedule      // its ScheduleWakeup and CronCreate wake-ups (schedules.go)
	schedCalls    []schedCall     // ScheduleWakeup/CronCreate/CronDelete calls awaiting their result

	// ReadAt is when this copy was read from disk (the stat before the read).
	// Between a full scan and the live tick, the later read wins; file size
	// can't decide it, since a prune legitimately shrinks a file.
	ReadAt time.Time
}

// RawMessage represents the JSON structure in conversation files
type RawMessage struct {
	Sidechain  bool   `json:"isSidechain"`
	ParentTool string `json:"parent_tool_use_id"`
	Type       string `json:"type"`
	Subtype    string `json:"subtype"` // system lines: turn_duration
	// DurationMs is a turn_duration line's: how long the turn took, the figure
	// Claude Code's own "worked for" line shows.
	DurationMs int64  `json:"durationMs"`
	Cwd        string `json:"cwd"`
	Message    struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   struct {
			InputTokens              int `json:"input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheCreation            struct {
				Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
				Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
	IsAPIError     bool   `json:"isApiErrorMessage"` // a surfaced API failure (synthetic reply)
	APIErrorStatus int    `json:"apiErrorStatus"`
	Error          string `json:"error"`
	APIErrorKind   string `json:"apiError"` // what went wrong, when Claude Code knows more than error says (computer_slept)
	Timestamp      string `json:"timestamp"`
	IsMeta         bool   `json:"isMeta"`     // harness-injected (e.g. the local-command caveat), not typed
	Entrypoint     string `json:"entrypoint"` // cli, claude-desktop, sdk-ts (T3 Code) = interactive; sdk-cli = claude -p
	PromptID       string `json:"promptId"`   // one per prompt the session was given
	TeamName       string `json:"teamName"`   // set on teammate transcripts spawned by a team lead
	CustomTitle    string `json:"customTitle"`
	PRURL          string `json:"prUrl"` // pr-link: a PR a gh command in the session touched
	AiTitle        string `json:"aiTitle"`
	// session-owner: the claude.ai account and organisation the session
	// runs on, written by Claude Code itself.
	AccountUUID      string `json:"accountUuid"`
	OrganizationUUID string `json:"organizationUuid"`

	ForkedFrom json.RawMessage `json:"forkedFrom"` // on a line copied into a branch: {sessionId, messageUuid} of the original

	IsCompactSummary bool `json:"isCompactSummary"` // a compaction's summary of the conversation before it
	// A message that arrived mid-turn (typed by the user, or from another
	// session or ccs) is logged as an attachment, not a user line.
	// Raw, and decoded only for those record types, so an unexpected shape
	// elsewhere can't make a whole line unparseable.
	Attachment json.RawMessage `json:"attachment"`
	Operation  string          `json:"operation"` // queue-operation: enqueue, dequeue, remove
	Content    json.RawMessage `json:"content"`   // queue-operation: what was queued
	Reason     string          `json:"reason"`    // queue-operation remove: why it left (absorbed_mid_turn: taken in mid-turn)
}

// queuedCommand is an attachment record for a message that arrived mid-turn.
type queuedCommand struct {
	Type        string          `json:"type"`
	Prompt      json.RawMessage `json:"prompt"`
	CommandMode string          `json:"commandMode"`
	IsMeta      bool            `json:"isMeta"`
	// A hook_permission_decision attachment: a hook decided a tool's
	// permission prompt (asks.go, noteAskHook).
	Decision  string `json:"decision"`
	ToolUseID string `json:"toolUseID"`
	HookEvent string `json:"hookEvent"`
}

// TokenUsage sums a conversation's per-reply usage.
type TokenUsage struct {
	Input, Cache5m, Cache1h, CacheRead, Output int64
}

// Effective is the usage in base-input-token equivalents, using Anthropic's
// price multipliers: 5m cache write 1.25x, 1h write 2x, cache read 0.1x,
// output 5x (same definition as claude-dashboard).
func (u TokenUsage) Effective() float64 {
	return float64(u.Input) + 1.25*float64(u.Cache5m) + 2*float64(u.Cache1h) + 0.1*float64(u.CacheRead) + 5*float64(u.Output)
}

// PricePerMTok converts effective tokens to an estimated cost: the base input
// price, $5/MTok (Opus-class; claude-dashboard's default).
const PricePerMTok = 5.0

// openAIPrice is USD per 1M tokens: uncached input, cached input, cache
// write (30 minutes) and output (reasoning included).
type openAIPrice struct{ in, cached, write, out float64 }

// openAIPrices is OpenAI's standard tier for the models Codex sessions use,
// from https://developers.openai.com/api/docs/pricing (read 2026-11-03). A
// request whose input is over longAbove tokens is priced at long. A model
// not here shows its tokens with no cost; never guess one.
var openAIPrices = map[string]struct {
	std, long openAIPrice
	longAbove int64
}{
	"gpt-6.1-sol": {openAIPrice{2, 0.10, 2.50, 10}, openAIPrice{4, 0.20, 5, 15}, 272_000},
}

// openAICost is one request's cost and whether model has a price.
func openAICost(model string, input, cached, write, output int64) (float64, bool) {
	p, ok := openAIPrices[model]
	if !ok {
		return 0, false
	}
	r := p.std
	if p.longAbove > 0 && input > p.longAbove {
		r = p.long
	}
	fresh := max(input-cached-write, 0)
	return (float64(fresh)*r.in + float64(cached)*r.cached + float64(write)*r.write + float64(output)*r.out) / 1e6, true
}

// ContextWindow is the context a model can hold. The 1M window is a per-request
// option not recorded in transcripts, so grade against capability: Haiku caps
// at 200k, other Claude models can do 1M, and a context over 200k proves 1M.
func ContextWindow(model string, peak int) int {
	m := strings.ToLower(model)
	switch {
	case peak > 200_000, strings.Contains(m, "1m context"):
		return 1_000_000
	case strings.Contains(m, "haiku") || m == "":
		return 200_000
	case strings.Contains(m, "opus"), strings.Contains(m, "sonnet"), strings.Contains(m, "fable"), strings.Contains(m, "gemini"):
		return 1_000_000
	}
	return 200_000
}

// WindowSize is conv's context WindowSize: the one its transcript states, else
// contextWindow's estimate from the model.
func (conv Conversation) WindowSize() int {
	if conv.Window > 0 {
		return conv.Window
	}
	return ContextWindow(conv.ActiveModel, conv.PeakContext)
}

// CtxColour grades a context size against its window like claude-dashboard's
// traffic light: green, yellow, amber, red, then flashing red near the limit.
func CtxColour(size, window int) (code string, flash bool) {
	g, y, a, r := 100_000, 125_000, 150_000, 175_000
	if window >= 1_000_000 {
		g, y, a, r = 150_000, 300_000, 450_000, 600_000
	}
	switch {
	case size > r:
		return "1;31", true
	case size > a:
		return "31", false
	case size > y:
		return "38;5;208", false
	case size > g:
		return "33", false
	}
	return "32", false
}

// modelSwitch matches /model's logged result, e.g. "Set model to Opus 5
// (1M context) and saved as your default"; AnsiCodes strips its styling.
var (
	modelSwitch = regexp.MustCompile(`Set model to (.+?)(?: and saved|</local-command-stdout>|$)`)
	AnsiCodes   = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	modelParts  = regexp.MustCompile(`(?i)(opus|sonnet|haiku|fable)[- ]?(\d+)(?:[-.](\d{1,2}))?\b`)
)

// ShortModel renders a model for the list: "claude-opus-5-5" or "Opus 5.5
// (1M context)" become "opus 5.5", with "1M" added when the session is known
// to run the 1M-context version.
func ShortModel(conv Conversation) string {
	name := conv.ActiveModel
	if name == "" {
		return ""
	}
	short := strings.ToLower(name)
	if m := modelParts.FindStringSubmatch(name); m != nil {
		short = strings.ToLower(m[1]) + " " + m[2]
		if m[3] != "" {
			short += "." + m[3]
		}
	}
	if conv.Model1M || conv.PeakContext > 200_000 {
		short += " 1M"
	}
	return short
}

// TextContent for parsing content arrays
type TextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// RefreshInterval is how often ccs re-scans conversations and live sessions.
// Changed files are reparsed whole, and active sessions are often 100MB+.
const RefreshInterval = time.Minute

type RefreshTickMsg struct{}

func RefreshTick() tea.Cmd {
	return tea.Tick(RefreshInterval, func(time.Time) tea.Msg { return RefreshTickMsg{} })
}

// GetProjectsDir returns the path to the Claude projects directory
// Declared as a variable so it can be overridden in tests
var GetProjectsDir = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

func extractText(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}

	var str string
	if err := json.Unmarshal(content, &str); err == nil {
		return str
	}

	var arr []TextContent
	if err := json.Unmarshal(content, &arr); err == nil {
		var parts []string
		for _, item := range arr {
			if item.Type == "text" && item.Text != "" {
				parts = append(parts, item.Text)
			}
		}
		return strings.Join(parts, " ")
	}

	return ""
}

func ParseConversationFile(path string, cutoff time.Time, maxSize int64) (*Conversation, error) {
	readAt := time.Now()
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	if strings.HasPrefix(info.Name(), "agent-") {
		return nil, nil
	}

	// Skip files larger than maxSize (0 means no limit)
	if maxSize > 0 && info.Size() > maxSize {
		return nil, nil
	}

	// Skip files not modified since cutoff (file mtime check)
	if !cutoff.IsZero() && info.ModTime().Before(cutoff) {
		return nil, nil
	}

	ParseCacheMu.Lock()
	cached, ok := ParseCache[path]
	ParseCacheMu.Unlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		if cached.conv == nil { // cached as "no conversation" (no messages yet)
			return nil, nil
		}
		c := *cached.conv // copy: the cached one is shared across goroutines
		c.ReadAt = readAt
		return &c, nil
	}
	conv, err := ParseConversationUncached(path, info)
	if conv != nil {
		conv.ReadAt = readAt
	}
	if err == nil {
		ParseCacheMu.Lock()
		ParseCache[path] = parsedFile{size: info.Size(), modTime: info.ModTime(), conv: conv}
		ParseCacheMu.Unlock()
	}
	return conv, err
}

// parseCache lets auto-refresh reparse only files that changed since the last
// scan. ponytail: entries for files deleted outside ccs are never evicted;
// negligible for a session-long TUI.
type parsedFile struct {
	size    int64
	modTime time.Time
	conv    *Conversation
	codex   *codexCheckpoint
}

var (
	ParseCacheMu sync.Mutex
	ParseCache   = make(map[string]parsedFile)
)

func ParseConversationUncached(path string, info os.FileInfo) (*Conversation, error) {
	conv := &Conversation{
		SessionID: strings.TrimSuffix(info.Name(), ".jsonl"),
		FilePath:  path,
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	complete, total, tail, err := consumeLines(conv, file)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	conv.ParsedBytes, conv.Size, conv.TailApplied = complete, total, tail
	if len(conv.Messages) == 0 {
		return nil, nil
	}
	FinishParse(conv)
	conv.SearchLower = SearchLowerOf(*conv)
	return conv, nil
}

// ParseAppended brings prev up to date with its file, parsing only the lines
// appended since prev was parsed, so a live 100MB transcript costs only its
// new lines. A line caught mid-write wasn't applied, so parsing resumes at it.
// Falls back to a full parse when resuming isn't safe: the file shrank (e.g.
// a prune) or an unterminated last line was applied as a record. Returns prev
// itself when the file hasn't grown.
func ParseAppended(prev *Conversation) (*Conversation, error) {
	if prev.Kind == KindCodex { // verify the cached prefix in case a resume rewrote it
		return ParseCodexFile(prev.FilePath, time.Time{}, 0)
	}
	if prev.Kind == KindAgy {
		return ParseAgyFile(prev.FilePath, time.Time{}, 0)
	}
	readAt := time.Now()
	info, err := os.Stat(prev.FilePath)
	if err != nil {
		return nil, err
	}
	if info.Size() == prev.Size {
		return prev, nil
	}
	// A read that missed an earlier tick's deadline still cached its result;
	// continue from it rather than re-reading the same bytes every tick.
	ParseCacheMu.Lock()
	if cached, ok := ParseCache[prev.FilePath]; ok && cached.conv != nil && cached.conv.ParsedBytes > prev.ParsedBytes && cached.conv.ReadAt.After(prev.ReadAt) && cached.conv.ParsedBytes <= info.Size() {
		prev = cached.conv
	}
	ParseCacheMu.Unlock()
	if info.Size() == prev.Size {
		c := *prev
		c.ReadAt = readAt
		return &c, nil
	}
	if info.Size() < prev.Size || prev.TailApplied || prev.ParsedBytes > info.Size() {
		if prev.Kind == KindSubagent { // ParseConversationFile skips agent-*.jsonl
			return parseSubagentWhole(prev.FilePath, prev.ParentID, prev.Title, prev.Cwd)
		}
		return ParseConversationFile(prev.FilePath, time.Time{}, 0)
	}
	file, err := os.Open(prev.FilePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err := file.Seek(prev.ParsedBytes, io.SeekStart); err != nil {
		return nil, err
	}
	c := *prev
	c.Messages = slices.Clip(prev.Messages) // appends must not write into prev's array
	c.Peers = slices.Clip(prev.Peers)
	c.Tools = slices.Clip(prev.Tools)
	c.outputs = slices.Clip(prev.outputs)
	complete, total, tail, err := consumeLines(&c, file)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", prev.FilePath, err)
	}
	c.ParsedBytes = prev.ParsedBytes + complete
	c.Size = prev.ParsedBytes + total
	c.TailApplied = tail
	c.ReadAt = readAt
	FinishParse(&c)
	// Rebuilt exactly as a full parse would, and only when something it
	// covers changed: most appends are tool calls with no searchable text.
	c.SearchLower = appendedSearchText(prev, &c)
	if info, err := file.Stat(); err == nil {
		ParseCacheMu.Lock()
		ParseCache[c.FilePath] = parsedFile{size: c.Size, modTime: info.ModTime(), conv: &c}
		ParseCacheMu.Unlock()
	}
	return &c, nil
}

// appendedSearchText returns c's lower-cased search text, identical to
// SearchLowerOf(c). When only messages were added it extends prev's instead:
// SearchTextOf ends with the last timestamp, so swap that suffix for the new
// messages and the new timestamp, lowercasing just the new part. Anything
// else rebuilds.
func appendedSearchText(prev, c *Conversation) string {
	if len(c.Messages) == len(prev.Messages) && c.Title == prev.Title && c.Cwd == prev.Cwd && c.FirstTimestamp == prev.FirstTimestamp && prev.SearchLower != "" {
		return prev.SearchLower
	}
	oldTail := strings.ToLower(SearchSep + FormatTimestamp(prev.LastTimestamp))
	if len(c.Messages) > len(prev.Messages) && c.Title == prev.Title && c.Cwd == prev.Cwd && c.FirstTimestamp == prev.FirstTimestamp &&
		strings.HasSuffix(prev.SearchLower, oldTail) {
		parts := make([]string, 0, len(c.Messages)-len(prev.Messages)+1)
		for _, msg := range c.Messages[len(prev.Messages):] {
			parts = append(parts, StripArtifactNotice(msg.Text)) // addressed to the model: no search should find it
		}
		parts = append(parts, FormatTimestamp(c.LastTimestamp))
		add := SearchSep + strings.Join(parts, SearchSep)
		return strings.TrimSuffix(prev.SearchLower, oldTail) + strings.ToLower(add)
	}
	return SearchLowerOf(*c)
}

// consumeLines parses JSONL records from r into conv. complete counts bytes
// up to the last newline; total includes a trailing unterminated line. That
// line is still parsed (a finished file may lack the final newline); tail
// reports whether it held a whole record, as opposed to a write in progress.
//
// Each line is handed to ParseLine in a buffer that the next line reuses, so
// nothing ParseLine keeps may alias it (json.Unmarshal copies, string() copies):
// a first load reads gigabytes, and a fresh slice a line (ReadBytes) was most
// of its allocation and clearing. TestConsumeLinesMatchesReadBytes holds it
// to the plain ReadBytes loop.
func consumeLines(conv *Conversation, r io.Reader) (complete, total int64, tail bool, err error) {
	size := 1 << 20
	if f, ok := r.(*os.File); ok {
		// Appends are often a few hundred bytes; don't allocate 1MB for them.
		if info, err := f.Stat(); err == nil {
			if pos, err := f.Seek(0, io.SeekCurrent); err == nil {
				size = int(min(max(info.Size()-pos, 4096), 1<<20))
			}
		}
	}
	var br *bufio.Reader
	if size == 1<<20 { // a whole file: a pooled reader, not 1MB allocated and cleared per file
		br = bigReaders.Get().(*bufio.Reader)
		br.Reset(r)
		defer func() { br.Reset(nil); bigReaders.Put(br) }()
	} else {
		br = bufio.NewReaderSize(r, size)
	}
	var raw RawMessage
	var long []byte // a line longer than the reader's buffer, gathered
	for {
		chunk, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			long = append(long, chunk...)
			continue
		}
		line := chunk // valid until the next read, and used before it
		if len(long) > 0 {
			long = append(long, chunk...)
			line = long
		}
		if len(line) > 0 {
			total += int64(len(line))
			applied := applyRecord(conv, line, &raw)
			if line[len(line)-1] == '\n' {
				complete = total
			} else {
				tail = applied
			}
		}
		long = long[:0]
		if err == io.EOF {
			return complete, total, tail, nil
		}
		if err != nil {
			return complete, total, tail, err
		}
	}
}

// bigReaders are consumeLines' 1MB readers, shared by the scan's workers.
var bigReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 1<<20) }}

// ParseLine applies one JSONL record to conv; false if it isn't valid JSON.
func ParseLine(conv *Conversation, line []byte) bool {
	return applyRecord(conv, line, new(RawMessage))
}

func applyRecord(conv *Conversation, line []byte, raw *RawMessage) bool {
	// Only reuse the content storage. Absent fields must start empty on every line.
	content := raw.Message.Content
	*raw = RawMessage{}
	if cap(content) <= 1<<20 {
		raw.Message.Content = content[:0]
	}
	m := markOf(conv)
	applied := parseLine(conv, line, raw)
	cleanSince(conv, m) // ingest.go: what the line added is cleaned before anything reads it
	return applied
}

func parseLine(conv *Conversation, line []byte, raw *RawMessage) bool {
	if err := json.Unmarshal(line, raw); err != nil {
		return false
	}
	if !raw.Sidechain && raw.ParentTool == "" {
		if raw.IsCompactSummary || raw.Type == "system" && raw.Subtype == "compact_boundary" {
			conv.PromptCache = PromptCache{}
		} else if raw.Type == "assistant" {
			conv.PromptCache.observe(raw)
		}
	}
	noteEnds(conv, line)
	if len(raw.ForkedFrom) > 0 {
		var from struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(raw.ForkedFrom, &from) == nil && from.SessionID != "" {
			conv.ForkedFrom = from.SessionID
		}
	}
	switch raw.Type {
	case "custom-title":
		conv.Title = raw.CustomTitle // user-set name wins over ai-title
		conv.IsCustomTitle = raw.CustomTitle != ""
	case "pr-link":
		addPR(conv, raw.PRURL)
	case "system":
		switch raw.Subtype {
		case "turn_duration":
			noteTurnEnd(conv, raw.DurationMs, raw.Timestamp)
		case "stop_hook_summary": // written at every turn's end when Stop hooks run, turn_duration or not
			noteTurnEnd(conv, 0, raw.Timestamp)
		}
	case "session-owner":
		noteOwner(conv, raw.AccountUUID, raw.OrganizationUUID)
	case "ai-title":
		if conv.Title == "" {
			conv.Title = raw.AiTitle
		}
	case "user":
		conv.lastTurnTs = raw.Timestamp
		if !conv.sawUser {
			// The first user line says how the session was started.
			conv.sawUser = true
			conv.Spawned = raw.Entrypoint == "sdk-cli" || raw.TeamName != ""
			conv.Team = raw.TeamName
			conv.sdkCLI = raw.Entrypoint == "sdk-cli"
		}
		if raw.PromptID != "" {
			if conv.firstPrompt == "" {
				conv.firstPrompt = raw.PromptID
			} else if raw.PromptID != conv.firstPrompt {
				conv.morePrompts = true
			}
		}
		if conv.firstCwd == "" {
			conv.firstCwd = raw.Cwd
		}
		if raw.Cwd != "" {
			conv.lastCwd = raw.Cwd
		}
		trackTools(conv, raw.Message.Content, raw.Timestamp, line)
		// isMeta lines are harness-injected (e.g. the local-command caveat).
		text := extractText(raw.Message.Content)
		if !startsNoTurn(raw.IsCompactSummary, text) {
			conv.UsageReset = time.Time{}
			noteTurnBegan(conv, raw.Timestamp)
			conv.turnStirred = true
		}
		noteUnqueued(conv, text) // a queued message taken in at a turn's start (queue.go)
		noteLoggedIn(conv, text, raw.Timestamp)
		// "/model" logs its result as command output; a switch after the last
		// reply is the model the session will use next.
		if m := modelSwitch.FindStringSubmatch(AnsiCodes.ReplaceAllString(text, "")); m != nil {
			name := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(m[1], "`", ""), "(default)", ""))
			conv.ActiveModel, conv.Model1M = name, strings.Contains(name, "1M")
		}
		if isChannelEvent(text) {
			conv.Messages = append(conv.Messages, Message{Role: "channel", Text: text, Ts: raw.Timestamp})
			break
		}
		if raw.IsCompactSummary && strings.TrimSpace(text) != "" {
			// A compaction's summary of the conversation before: written as a
			// user line, but nobody typed it (RoleCompact).
			if conv.FirstTimestamp == "" {
				conv.FirstTimestamp = raw.Timestamp
			}
			conv.Messages = append(conv.Messages, Message{Role: RoleCompact, Text: text, Ts: raw.Timestamp})
			break
		}
		// Messages from other sessions (and from ccs) are harness-marked but
		// are real conversation turns, so keep them.
		if (!raw.IsMeta || PeerMessage.MatchString(text)) && strings.TrimSpace(text) != "" {
			if conv.FirstTimestamp == "" {
				conv.FirstTimestamp = raw.Timestamp
			}
			conv.Messages = append(conv.Messages, Message{Role: "user", Text: text, Ts: raw.Timestamp})
			noteReceived(conv, text)
		}
	case "attachment":
		var a queuedCommand
		if json.Unmarshal(raw.Attachment, &a) != nil {
			break
		}
		if a.Type == "hook_permission_decision" {
			noteAskHook(conv, a.ToolUseID, a.Decision, a.HookEvent)
			break
		}
		if a.Type != "queued_command" {
			break
		}
		text := extractText(a.Prompt)
		noteUnqueued(conv, text) // taken in mid-turn (queue.go)
		if a.CommandMode != "prompt" {
			break
		}
		conv.turnStirred = true
		if isChannelEvent(text) {
			conv.Messages = append(conv.Messages, Message{Role: "channel", Text: text, Ts: raw.Timestamp})
			break
		}
		if (!a.IsMeta || PeerMessage.MatchString(text)) && strings.TrimSpace(text) != "" {
			conv.Messages = append(conv.Messages, Message{Role: "user", Text: text, Ts: raw.Timestamp})
			noteReceived(conv, text)
		}
	case "queue-operation":
		text := extractText(raw.Content)
		switch raw.Operation {
		case "enqueue":
			if strings.TrimSpace(text) != "" {
				if len(conv.Queued) >= 20 {
					conv.Queued = conv.Queued[1:]
				}
				conv.Queued = append(conv.Queued, CleanText(text)) // compared with what ccs sent, which is clean
			}
			noteEnqueued(conv, text, raw.Timestamp)
		case "remove", "popAll", "popOne":
			noteRemoved(conv, text, raw.Operation == "remove" && raw.Reason == "absorbed_mid_turn")
		}
	case "assistant":
		conv.turnStirred, conv.lastTurnTs = true, raw.Timestamp
		conv.UsageReset = time.Time{}
		if raw.IsAPIError {
			conv.UsageReset = usageReset(raw)
			status := raw.APIErrorStatus
			if m := errorStatus.FindStringSubmatch(extractText(raw.Message.Content)); status == 0 && m != nil {
				status, _ = strconv.Atoi(m[1])
			}
			conv.LastError = apiErrorText(status, raw.Error, raw.APIErrorKind)
			conv.LastErrorTs = raw.Timestamp
			conv.LoginLapsed = LoginLapsed(raw.Error, raw.APIErrorKind, extractText(raw.Message.Content))
		}
		// Each reply's usage counts the whole conversation it was sent, so
		// the last one is the current context. Zero-usage lines are
		// placeholders (e.g. API errors) and would read as an empty context.
		u := raw.Message.Usage
		if ctx := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens; ctx > 0 {
			conv.ContextTokens = ctx
			conv.PeakContext = max(conv.PeakContext, ctx)
			conv.LastError, conv.LastErrorTs = "", "" // a later successful reply clears it
			noteReplied(conv, raw.Timestamp)
			if raw.Message.Model != "" && raw.Message.Model != "<synthetic>" {
				conv.Model = raw.Message.Model
				conv.ActiveModel = raw.Message.Model
			}
			// Consecutive lines of one reply repeat its id and usage.
			if raw.Message.ID == "" || raw.Message.ID != conv.lastUsageID {
				conv.lastUsageID = raw.Message.ID
				c5, c1 := u.CacheCreation.Ephemeral5m, u.CacheCreation.Ephemeral1h
				if c5+c1 == 0 { // older replies don't split cache writes: count them as 5m
					c5 = u.CacheCreationInputTokens
				}
				conv.Usage.Input += int64(u.InputTokens)
				conv.Usage.Cache5m += int64(c5)
				conv.Usage.Cache1h += int64(c1)
				conv.Usage.CacheRead += int64(u.CacheReadInputTokens)
				conv.Usage.Output += int64(u.OutputTokens)
				NoteOutput(conv, raw.Timestamp, int64(u.OutputTokens))
			}
		}
		if text := extractText(raw.Message.Content); strings.TrimSpace(text) != "" {
			conv.Messages = append(conv.Messages, Message{Role: "assistant", Text: text, Ts: raw.Timestamp})
		}
		trackTools(conv, raw.Message.Content, raw.Timestamp, line) // after the text: a SendMessage follows what it says
	}
	return true
}

// toolCall is a tool_use block: a permission prompt asks about it, and an
// AskUserQuestion carries the question menu, both only on screen in claude.
type toolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// askQuestion is one question of an AskUserQuestion call.
type askQuestion struct {
	Question    string `json:"question"`
	Header      string `json:"header"`
	MultiSelect bool   `json:"multiSelect"`
	Options     []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
		Preview     string `json:"preview"`
	} `json:"options"`
}

// trackTools keeps conv.pending in step with a line's content: a tool call
// becomes pending, its result clears it.
func trackTools(conv *Conversation, content json.RawMessage, ts string, line []byte) {
	if len(content) == 0 || content[0] != '[' {
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
		toolCall
	}
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type == "tool_result" {
			noteToolClosed(conv, b.ToolUseID)
			if !b.IsError {
				conv.sentResult(b.ToolUseID, b.Content, ts)
			}
			noteResult(conv, b.ToolUseID, b.Content)
			noteScheduleResult(conv, b.ToolUseID, b.Content, b.IsError, line, ts)
			noteArtifactResult(conv, b.ToolUseID, b.Content, b.IsError, line, ts)
			noteCloudResult(conv, b.ToolUseID, b.Content, ts)
			if i := askAwaiting(conv, b.ToolUseID); i >= 0 {
				noteAskResult(conv, i, b.Content, b.IsError, line, ts)
			}
			if i := slices.Index(conv.GHCalls, b.ToolUseID); i >= 0 {
				conv.GHCalls = slices.Delete(slices.Clone(conv.GHCalls), i, i+1)
				for _, u := range GHOutputPRs(ResultText(b.Content)) {
					addPR(conv, u)
				}
			}
		}
		switch {
		case b.Type == "tool_use":
			call := b.toolCall
			conv.Pending = &call
			noteToolOpen(conv, call.ID)
			noteCall(conv, call, ts)
			noteScheduleCall(conv, call)
			noteArtifactCall(conv, call)
			noteCloudCall(conv, call, ts)
			if call.Name == "SendMessage" {
				noteSent(conv, call.Input, ts) // drawn as a "To" message, not a tool call
			} else if MessagesSession(call.Name) {
				conv.sentCall(call.ID, call.Input)
			} else if call.Name != "AskUserQuestion" || !noteAsk(conv, call, ts) {
				NoteTool(conv, call.Name, toolArg(call.Input), ts)
			}
			if strings.HasSuffix(call.Name, "launch_session") {
				var in struct {
					Name string `json:"name"`
				}
				if json.Unmarshal(call.Input, &in) == nil {
					noteLaunch(conv, in.Name)
				}
			}
			if call.Name == "Bash" {
				var in struct {
					Command string `json:"command"`
				}
				if json.Unmarshal(call.Input, &in) == nil && IsSpawn(in.Command) {
					conv.Spawns = append(conv.Spawns, SpawnCmd{ts, SpawnText(in.Command)})
				}
				for _, n := range LaunchNames(in.Command) {
					noteLaunch(conv, n)
				}
				if GHPRCall(in.Command) {
					conv.GHCalls = append(slices.Clone(conv.GHCalls), call.ID)
				}
			}
		case b.Type == "tool_result" && conv.Pending != nil && b.ToolUseID == conv.Pending.ID:
			conv.Pending = nil
		}
	}
}

// replyOutput is one reply's output tokens and when it was written.
type replyOutput struct {
	at     time.Time
	tokens int64
}

func NoteOutput(conv *Conversation, ts string, tokens int64) {
	if at, err := time.Parse(time.RFC3339Nano, ts); err == nil && tokens > 0 {
		conv.outputs = append(conv.outputs, replyOutput{at, tokens})
	}
}

// OutputSince sums the output tokens of replies written from since on. A reply
// still being written isn't in the transcript, so this runs behind Claude Code's
// own count until it's finished.
func (c Conversation) OutputSince(since time.Time) int64 {
	var n int64
	for i := len(c.outputs) - 1; i >= 0 && !c.outputs[i].at.Before(since); i-- {
		n += c.outputs[i].tokens
	}
	return n
}

// ToolUse is a tool call as the preview draws it, after message at-1; or, with
// took set and no name, the end of a turn, in the same list to keep their order.
type ToolUse struct {
	At        int
	Name, Arg string
	Ts        string
	Took      time.Duration
	Runtime   time.Duration // recorded execution time ending at Ts, separate from turn ends
	Failed    bool          // its result said it failed
	// Ask, when set, is an AskUserQuestion call: conv.Asks[Ask-1]. Answer
	// marks the entry its result added where it arrived, so the question and
	// its answer are each drawn once and the preview only ever grows.
	Ask    int
	Answer bool
}

// noteTurnEnd records a finished turn, from the duration the agent recorded:
// first to last message would count the idle hours before a late notification.
func noteTurnEnd(conv *Conversation, ms int64, ts string) {
	if ms > 0 {
		conv.Tools = append(conv.Tools, ToolUse{At: len(conv.Messages), Ts: ts, Took: time.Duration(ms) * time.Millisecond})
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil && t.After(conv.turnEnd) {
		conv.turnEnd, conv.turnBegan, conv.turnStirred = t, time.Time{}, false
		conv.openTools = nil // none outlives its turn; one in the background has its result already
	}
}

// localTags open the user lines a local command writes: a slash command's
// caveat, name and output (/compact, /model), and a ! command's input and
// output. Claude Code runs these outside any turn.
var localTags = []string{"<local-command-caveat>", "<command-name>", "<local-command-stdout>", "<local-command-stderr>", "<bash-input>", "<bash-stdout>", "<bash-stderr>"}

// startsNoTurn: a user line Claude Code writes without starting a turn, so
// it neither begins one nor stirs a finished one. A compaction's summary is
// one: an idle compaction ("Compacted while idle") writes it long after the
// last turn ended, with nothing following, and mid-turn the turn's own prompt
// came before it anyway. A local command's lines are the others. A prompt
// command (a skill) still starts its turn with the prompt it expands to.
func startsNoTurn(compactSummary bool, text string) bool {
	if compactSummary {
		return true
	}
	text = strings.TrimSpace(text)
	for _, tag := range localTags {
		if strings.HasPrefix(text, tag) {
			return true
		}
	}
	return false
}

// TurnOver: a session whose file says busy since since has in fact finished
// its turn. Claude Code can leave a session's status on busy after the turn
// ends, so a turn end the transcript records after since, with no user or
// assistant line written after it, means idle since that end. A user line
// after it is a real new turn, even with since still stale, unless it is
// one that starts no turn (startsNoTurn: a compaction's summary, a local
// command). Zero since (a
// file with no status time) can't be judged and is never over.
func (c Conversation) TurnOver(since time.Time) (time.Time, bool) {
	if since.IsZero() || c.turnStirred || !c.turnEnd.After(since) {
		return time.Time{}, false
	}
	return c.turnEnd, true
}

// noteTurnBegan notes a user line: the first after a turn end begins the
// next turn. Lines aren't always written in timestamp order, so a turn never
// begins before the end it follows.
func noteTurnBegan(conv *Conversation, ts string) {
	if conv.turnEnd.IsZero() || !conv.turnBegan.IsZero() {
		return
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		conv.turnBegan = later(t, conv.turnEnd)
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// TurnStart is when the turn a busy session is in began, given since, its
// session file's statusUpdatedAt. Claude Code doesn't always move that
// between turns: a session can say busy since yesterday across a dozen
// turns. So a turn end the transcript records after since wins: the turn
// began with the first user line after that end or, with none yet, at the
// end itself. Zero since (a file with no status time) stays zero.
func (c Conversation) TurnStart(since time.Time) time.Time {
	if since.IsZero() || !c.turnEnd.After(since) {
		return since
	}
	if !c.turnBegan.IsZero() {
		return c.turnBegan
	}
	return c.turnEnd
}

// maxToolArg caps a tool call's one-line argument (a command keeps its lines
// and is capped at maxMessageRunes).
const maxToolArg = 200

func NoteTool(conv *Conversation, name, arg, ts string) {
	if server, tool, ok := strings.Cut(strings.TrimPrefix(name, "mcp__"), "__"); ok && strings.HasPrefix(name, "mcp__") {
		name = server + " - " + tool + " (MCP)"
	}
	if r := []rune(arg); len(r) > MaxMessageRunes {
		arg = string(r[:MaxMessageRunes]) + fmt.Sprintf("\n… (%d more characters)", len(r)-MaxMessageRunes)
	}
	conv.Tools = append(conv.Tools, ToolUse{At: len(conv.Messages), Name: name, Arg: arg, Ts: ts})
}

// toolArgKeys are the inputs that say what a tool call is for, most telling
// first; a Write's content or an Edit's strings never reach the preview.
var toolArgKeys = []string{"command", "file_path", "notebook_path", "pattern", "query", "url", "pr_url", "description", "skill", "path", "subject", "name", "session", "session_id", "title", "reason", "prompt", "message", "text", "cron"}

// toolArg is what a tool call shows in its brackets: a command verbatim, a
// todo list counted, else one line of its most telling input, else its input
// as compact JSON.
func toolArg(input json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return ""
	}
	if s := todosArg(fields["todos"]); s != "" {
		return s
	}
	for _, k := range toolArgKeys {
		var s string
		if json.Unmarshal(fields[k], &s) != nil || strings.TrimSpace(s) == "" {
			continue
		}
		if k == "command" {
			return strings.TrimSpace(s)
		}
		return oneLine(s)
	}
	if len(fields) == 0 {
		return ""
	}
	return oneLine(string(input))
}

// todosArg sums up a TodoWrite's list: "4 todos · 1 done · 1 in progress:
// <the one in progress>", or "" when raw isn't a todo list.
func todosArg(raw json.RawMessage) string {
	var todos []struct {
		Content    string `json:"content"`
		Status     string `json:"status"`
		ActiveForm string `json:"activeForm"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &todos) != nil || len(todos) == 0 {
		return ""
	}
	done, doing, now := 0, 0, ""
	for _, t := range todos {
		switch t.Status {
		case "completed":
			done++
		case "in_progress":
			doing++
			if now == "" {
				now = cmp.Or(t.ActiveForm, t.Content)
			}
		}
	}
	s := fmt.Sprintf("%d todos · %d done", len(todos), done)
	if doing > 0 {
		s += fmt.Sprintf(" · %d in progress", doing)
	}
	if now != "" {
		s += ": " + now
	}
	return oneLine(s)
}

// oneLine is s on a single line, cut to maxToolArg.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxToolArg {
		return string(r[:maxToolArg]) + "…"
	}
	return s
}

// SpawnCmd is a claude -p command a session ran: when, and its text as
// spawnText leaves it, to match against a spawned session's first prompt.
type SpawnCmd struct{ Ts, Text string }

// IsSpawn: a command that starts a headless or background claude (claude -p,
// claude --bg, cswap run … -p).
func IsSpawn(cmd string) bool {
	return strings.Contains(cmd, "claude") && (strings.Contains(cmd, " -p") || strings.Contains(cmd, "--print") || strings.Contains(cmd, "--bg") || strings.Contains(cmd, "--background")) ||
		strings.Contains(cmd, "cswap run") || StartsCodex(cmd) || StartsAgyPrint(cmd)
}

// agyPrint is an agy command with -p, --print or --prompt (all print mode),
// never --prompt-interactive, before the command's end.
var agyPrint = regexp.MustCompile(`(?:^|[\s;&|(/])agy(?:\s[^;&|\n]*?)?\s(?:-p|--print|--prompt)(?:[\s=]|$)`)

// StartsAgyPrint: a command that starts a one-shot agy run (agy -p), agy's
// counterpart of codex exec.
func StartsAgyPrint(cmd string) bool {
	return agyPrint.MatchString(cmd)
}

// StartsCodex: a command that starts a codex exec run, directly or through
// the codex-delegate skill's codex-run.sh, whose prompt is in a file.
func StartsCodex(cmd string) bool {
	return strings.Contains(cmd, "codex exec ") || strings.Contains(cmd, "codex e ") || strings.Contains(cmd, "codex-run.sh")
}

// SubagentSpawns is the codex and agy -p runs conv's subagents started
// (StartsCodex, StartsAgyPrint),
// from <session>/subagents/ and its workflows: a session often hands a
// codex run to a subagent. Reread at most every subagentSpawnsTTL, and then
// only what each transcript appended.
func SubagentSpawns(conv Conversation) []SpawnCmd {
	if conv.FilePath == "" {
		return nil
	}
	dir := filepath.Join(strings.TrimSuffix(conv.FilePath, ".jsonl"), "subagents")
	subSpawns.Lock()
	defer subSpawns.Unlock()
	if r, ok := subSpawns.dirs[dir]; ok && time.Since(r.at) < subagentSpawnsTTL {
		return r.spawns
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	more, _ := filepath.Glob(filepath.Join(dir, "workflows", "*", "agent-*.jsonl"))
	var out []SpawnCmd
	for _, path := range append(paths, more...) {
		f := subSpawns.files[path]
		if f == nil {
			f = &subSpawnFile{}
			subSpawns.files[path] = f
		}
		f.read(path)
		out = append(out, f.spawns...)
	}
	subSpawns.dirs[dir] = subSpawnsRead{time.Now(), out}
	return out
}

const subagentSpawnsTTL = 10 * time.Second

var subSpawns = struct {
	sync.Mutex
	dirs  map[string]subSpawnsRead
	files map[string]*subSpawnFile
}{dirs: map[string]subSpawnsRead{}, files: map[string]*subSpawnFile{}}

type subSpawnsRead struct {
	at     time.Time
	spawns []SpawnCmd
}

// subSpawnFile is how far one subagent transcript has been read: complete
// lines up to off, and the codex runs found in them.
type subSpawnFile struct {
	off    int64
	spawns []SpawnCmd
}

// read takes in what path appended since the last read; a file that shrank
// is read again from the start.
func (f *subSpawnFile) read(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || info.Size() == f.off {
		return
	} else if info.Size() < f.off {
		*f = subSpawnFile{}
	}
	if _, err := file.Seek(f.off, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReaderSize(file, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // an unfinished line waits for the next read
			return
		}
		f.off += int64(len(line))
		if !bytes.Contains(line, []byte("codex")) && !bytes.Contains(line, []byte("agy")) || !bytes.Contains(line, []byte(`"Bash"`)) {
			continue
		}
		var rec struct {
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || len(rec.Message.Content) == 0 || rec.Message.Content[0] != '[' {
			continue
		}
		var blocks []struct {
			Type  string                   `json:"type"`
			Name  string                   `json:"name"`
			Input struct{ Command string } `json:"input"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_use" && b.Name == "Bash" && (StartsCodex(b.Input.Command) || StartsAgyPrint(b.Input.Command)) {
				f.spawns = append(f.spawns, SpawnCmd{rec.Timestamp, SpawnText(b.Input.Command)})
			}
		}
	}
}

// launchName finds the commands that start a named session: ccs launch
// --name X, session-handoff's open-tab.sh X, and claude --name X (or -n X)
// run straight from a shell.
var launchName = regexp.MustCompile(`\bccs\s+launch\b[^;&|\n]*?--name[= ]['"]?([A-Za-z0-9._-]{1,64})` +
	`|\bopen-tab\.sh['"]?\s+['"]?([A-Za-z0-9._-]{1,64})` +
	`|\bclaude\b[^;&|\n]*?\s(?:--name|-n)[= ]['"]?([A-Za-z0-9._-]{1,64})`)

// IsReorgRun: a ccs reorg planning session, by its name (reorg-MMDD-HHMM,
// or to the second).
var IsReorgRun = regexp.MustCompile(`^reorg-\d{4}-\d{4}(\d{2})?$`).MatchString

// HideFromSearch: c is a reorg planning run that query doesn't name. Its
// transcript holds every session's first prompt, so it would match almost
// any search; one searched for by its own name still shows.
func HideFromSearch(c Conversation, query string) bool {
	if !IsReorgRun(c.Title) {
		return false
	}
	for _, w := range strings.Fields(strings.ToLower(strings.ReplaceAll(query, `"`, ""))) {
		if !strings.Contains(c.Title, w) {
			return true
		}
	}
	return strings.TrimSpace(query) == ""
}

// LaunchNames is every session name a shell command starts with ccs launch.
func LaunchNames(cmd string) []string {
	var out []string
	for _, m := range launchName.FindAllStringSubmatch(cmd, -1) {
		for _, g := range m[1:] {
			if g != "" {
				out = append(out, g)
				break
			}
		}
	}
	return out
}

// noteLaunch adds a launched name once, keeping the first launch's place.
func noteLaunch(conv *Conversation, name string) {
	if name != "" && !slices.Contains(conv.Launches, name) {
		conv.Launches = append(slices.Clone(conv.Launches), name)
	}
}

// SpawnText is s lowercased, without quotes or backslashes and with runs of
// whitespace as one space, so a prompt matches however the shell quoted it.
func SpawnText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '"' || r == '\'' || r == '\\' {
			return -1
		}
		return r
	}, strings.ToLower(s))
	return strings.Join(strings.Fields(s), " ")
}

// Questions is the pending AskUserQuestion's Questions, if that's what's pending;
// for agy and Codex, their last question call while unanswered.
func (c Conversation) Questions() []askQuestion {
	if c.Kind == KindAgy || c.Kind == KindCodex {
		return c.pendingAskQuestions()
	}
	if c.Pending == nil || c.Pending.Name != "AskUserQuestion" {
		return nil
	}
	var in struct {
		Questions []askQuestion `json:"questions"`
	}
	json.Unmarshal(c.Pending.Input, &in)
	return in.Questions
}

// Headless: a one-shot run nobody talks to (claude -p given a single prompt,
// agy -p, or codex exec) and nobody named; hidden from the list and ccs mcp unless
// --all (showHeadless). Apps you type in start sessions as cli,
// claude-desktop or sdk-ts, never sdk-cli.
func (c Conversation) Headless() bool {
	if c.Kind == KindSubagent { // listed only while its session runs it (SubagentConv)
		return false
	}
	if c.Kind == KindCodex {
		return c.CodexExec && !c.IsCustomTitle
	}
	if c.Kind == KindAgy { // resumed and talked to, it has a second prompt
		return c.AgyPrint && !c.morePrompts && !c.IsCustomTitle
	}
	return c.sdkCLI && !c.morePrompts && !c.IsCustomTitle
}

func FinishParse(conv *Conversation) {
	if len(conv.Messages) > 0 {
		conv.LastTimestamp = conv.Messages[len(conv.Messages)-1].Ts
		// An event arriving, or a compaction's summary, isn't the session
		// saying anything: it doesn't make a session newer, unread or awake.
		for i := len(conv.Messages) - 1; i >= 0; i-- {
			if r := conv.Messages[i].Role; r != "channel" && r != RoleCompact {
				conv.LastTimestamp = conv.Messages[i].Ts
				break
			}
		}
	}
	resolveCwd(conv)
	if conv.Cwd == "" {
		conv.Cwd = "unknown"
	}
}

// resolveCwd: a session's folder is the one it started in, unless that folder
// no longer exists (moved or renamed) and a later line was in one that does,
// as when the session was resumed from the folder's new place. Restarts and
// the PROJECT column then point at the real folder.
// It depends only on the first and latest folders, so an incremental parse
// gives what a full parse would.
func resolveCwd(conv *Conversation) {
	if conv.Kind == KindCodex || conv.Kind == KindAgy || conv.firstCwd == "" { // Codex/agy: folder comes from metadata
		return
	}
	conv.Cwd = conv.firstCwd
	if conv.lastCwd != "" && conv.lastCwd != conv.firstCwd && !DirExists(conv.firstCwd) && DirExists(conv.lastCwd) {
		conv.Cwd = conv.lastCwd
	}
}

// DirExists: path is a folder now. Stubbed in tests.
var DirExists = func(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// HiddenProjectDir: a folder in the projects dir that ccs never reads, one
// whose name starts with a dot, such as a copy moved aside by hand.
func HiddenProjectDir(name string) bool { return strings.HasPrefix(name, ".") }

// TranscriptPath is the transcript of Claude Code session id, the one written
// last when several project folders hold it; "" if none.
func TranscriptPath(id string) string {
	if id == "" || strings.ContainsAny(id, `/\*?[`) {
		return ""
	}
	// One listing of the projects folder and a stat a folder: a glob of
	// */<id>.jsonl reads every project folder's whole listing (thousands of
	// transcripts and session folders), and the live tick asks this for each
	// live session.
	root := GetProjectsDir()
	entries, _ := os.ReadDir(root)
	best, bestMod := "", time.Time{}
	for _, e := range entries {
		if HiddenProjectDir(e.Name()) {
			continue
		}
		p := filepath.Join(root, e.Name(), id+".jsonl")
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestMod) {
			best, bestMod = p, info.ModTime()
		}
	}
	return best
}

// newestPerSession keeps one conversation per session: the transcript written
// last. The same session id can sit in two project folders when a session's
// folder moved and its transcript was copied into the new folder's project
// dir, and two rows for it would each be joined to the one live process.
func newestPerSession(convs []Conversation) []Conversation {
	at := make(map[string]int, len(convs))
	mod := func(c Conversation) time.Time {
		if info, err := os.Stat(c.FilePath); err == nil {
			return info.ModTime()
		}
		return time.Time{}
	}
	out := convs[:0]
	for _, c := range convs {
		key := c.Kind + "\x00" + c.SessionID
		i, ok := at[key]
		if !ok {
			at[key] = len(out)
			out = append(out, c)
			continue
		}
		if prev := out[i]; mod(c).After(mod(prev)) || mod(c).Equal(mod(prev)) && c.FilePath < prev.FilePath {
			out[i] = c
		}
	}
	return out
}

// parseForScan parses one file for a full scan. A panic skips that file
// rather than killing ccs from a worker goroutine.
func parseForScan(path string, cutoff time.Time, maxSize int64) (conv *Conversation) {
	defer RecoverWorker()
	parse := ParseConversationFile
	if isCodexRollout(path) {
		parse = ParseCodexFile
	} else if IsAgyTranscript(path) {
		parse = ParseAgyFile
	}
	conv, err := parse(path, cutoff, maxSize)
	if err != nil {
		return nil
	}
	return conv
}

// WorkerPanicLog is where RecoverWorker records panics (crash.log, beside
// the other logs; stubbed in tests); WorkerPanicked makes the header say so.
var (
	WorkerPanicLog = state.CrashLogPath
	WorkerPanicked atomic.Bool
)

// RecoverWorker, deferred in goroutines ccs starts itself, stops a panic there
// from killing the process. bubbletea only recovers its own event loop, so an
// unrecovered worker panic exits without restoring the terminal and leaves it
// garbled. The stack is appended to WorkerPanicLog.
func RecoverWorker() {
	if r := recover(); r != nil {
		RecoverWorkerValue(r)
	}
}

// RecoverWorkerValue records a recovered panic value (see RecoverWorker).
func RecoverWorkerValue(r any) {
	WorkerPanicked.Store(true)
	state.RecordPanicTo(WorkerPanicLog(), "recovered", "a worker", r, debug.Stack())
}

func GetConversations(cutoff time.Time, maxSize int64, excludeDirs []string) ([]Conversation, error) {
	files, err := ClaudeTranscripts(excludeDirs)
	if err != nil {
		return nil, err
	}

	// Worker pool to limit concurrent file operations. Parsing is CPU-bound
	// (a first load decodes gigabytes of JSON), so one worker a core.
	numWorkers := max(runtime.NumCPU(), 2)
	files = append(files, CodexRollouts()...)  // Codex's sessions sit in the same list
	files = append(files, AgyTranscripts()...) // agy's sessions sit in the same list
	return scanFiles(files, numWorkers, cutoff, maxSize)
}

// ClaudeTranscripts is every Claude Code transcript under the projects
// folder, subagents' and dot folders' left out, as GetConversations reads.
func ClaudeTranscripts(excludeDirs []string) ([]string, error) {
	projectsDir := GetProjectsDir()
	// Walk swallows a root error, so a vanished dir would read as "no
	// conversations" and a refresh would wipe the list.
	marker := filepath.Join(filepath.Dir(state.SettingsPath), fmt.Sprintf("projects-%x.seen", sha256.Sum256([]byte(projectsDir))))
	if _, err := os.Stat(projectsDir); err != nil {
		if os.IsNotExist(err) {
			_, seenErr := os.Lstat(marker)
			_, linkErr := os.Lstat(projectsDir)
			if os.IsNotExist(seenErr) && os.IsNotExist(linkErr) && (len(CodexRollouts()) > 0 || len(AgyTranscripts()) > 0) {
				return nil, nil
			}
		}
		return nil, err
	}
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		if os.MkdirAll(filepath.Dir(marker), 0700) == nil {
			_ = os.WriteFile(marker, nil, 0600)
		}
	}
	var files []string
	err := filepath.Walk(projectsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() && (info.Name() == "subagents" || path != projectsDir && HiddenProjectDir(info.Name())) {
			return filepath.SkipDir
		}
		if info.IsDir() {
			for _, exc := range excludeDirs {
				if strings.Contains(info.Name(), exc) {
					return filepath.SkipDir
				}
			}
		}
		if !info.IsDir() && strings.HasSuffix(path, ".jsonl") && !strings.HasPrefix(info.Name(), "agent-") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// FirstLoad is the part of a GetConversations the list parses before it
// draws: transcripts written since its recent cutoff, and those of sessions
// running now, whenever they were last written. The rest of the window is
// left to a background scan, which parses only those (ParseCache has the
// first part).
type FirstLoad struct {
	Files []string       // to parse now, as ScanFiles takes them
	Warm  []Conversation // the Claude transcripts among them, by path and size: their subagents' PRs, read alongside
	Rest  int            // transcripts in the window left for the background scan
}

// PlanFirstLoad splits the scan GetConversations(cutoff, maxSize,
// excludeDirs) would make: files written since recent, or whose session
// id is in live, come first. A recent at or before cutoff puts everything
// first.
func PlanFirstLoad(cutoff, recent time.Time, maxSize int64, excludeDirs []string, live map[string]bool) (FirstLoad, error) {
	claude, err := ClaudeTranscripts(excludeDirs)
	if err != nil {
		return FirstLoad{}, err
	}
	var plan FirstLoad
	all := slices.Concat(claude, CodexRollouts(), AgyTranscripts())
	for i, f := range all {
		info, err := os.Stat(f)
		if err != nil || maxSize > 0 && info.Size() > maxSize || !cutoff.IsZero() && info.ModTime().Before(cutoff) {
			continue // the scan would skip it too
		}
		isClaude := i < len(claude)
		if !info.ModTime().Before(recent) || isClaude && live[strings.TrimSuffix(filepath.Base(f), ".jsonl")] {
			plan.Files = append(plan.Files, f)
			if isClaude {
				plan.Warm = append(plan.Warm, Conversation{FilePath: f, Size: info.Size()})
			}
			continue
		}
		plan.Rest++
	}
	return plan, nil
}

// ScanFiles parses files as GetConversations parses its own: newest
// message first, one session a row.
func ScanFiles(files []string, cutoff time.Time, maxSize int64) ([]Conversation, error) {
	return scanFiles(files, max(runtime.NumCPU(), 2), cutoff, maxSize)
}

// scanFiles parses files with numWorkers at once, newest message first.
func scanFiles(files []string, numWorkers int, cutoff time.Time, maxSize int64) ([]Conversation, error) {
	if err := holdScanSlot(files); err != nil {
		return nil, err
	}
	jobs := make(chan string, len(files))
	results := make(chan *Conversation, len(files))

	var wg sync.WaitGroup
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				if conv := parseForScan(path, cutoff, maxSize); conv != nil {
					results <- conv
				}
			}
		}()
	}

	for _, file := range files {
		jobs <- file
	}
	close(jobs)

	go func() {
		wg.Wait()
		close(results)
	}()

	var conversations []Conversation
	for conv := range results {
		conversations = append(conversations, *conv)
	}
	conversations = newestPerSession(conversations)

	sort.Slice(conversations, func(i, j int) bool {
		return conversations[i].LastTimestamp > conversations[j].LastTimestamp
	})

	return conversations, nil
}

// GetConversationsFor parses only the sessions with these ids (a Claude
// session's transcript, else a Codex thread's rollout), newest first: what
// a question about the running sessions needs, at a few MB instead of the
// ~650 MB a GetConversations over every transcript holds. They are parsed
// in parallel, as a full scan's are: the running sessions' transcripts can
// add up to a GB, which one at a time took longer than an MCP client waits
// for session_triage.
func GetConversationsFor(ids []string) []Conversation {
	var codex CodexLookup
	var paths []string
	for _, id := range ids {
		path := TranscriptPath(id)
		if path == "" {
			path = codex.Rollout(id)
		}
		if path == "" {
			path = AgyTranscript(id)
		}
		if path != "" {
			paths = append(paths, path)
		}
	}
	// The largest first, so the one that takes longest never waits for a
	// worker behind the small ones.
	size := func(p string) int64 {
		if info, err := os.Stat(p); err == nil {
			return info.Size()
		}
		return 0
	}
	sizes := map[string]int64{}
	for _, p := range paths {
		sizes[p] = size(p)
	}
	sort.SliceStable(paths, func(i, j int) bool { return sizes[paths[i]] > sizes[paths[j]] })
	parsed := make([]*Conversation, len(paths))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(forWorkers(), len(paths)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				parsed[i] = parseForScan(paths[i], time.Time{}, 1024*1024*1024)
			}
		}()
	}
	for i := range paths {
		next <- i
	}
	close(next)
	wg.Wait()
	var out []Conversation
	for _, c := range parsed {
		if c != nil {
			out = append(out, *c)
		}
	}
	out = newestPerSession(out)
	sort.Slice(out, func(i, j int) bool { return out[i].LastTimestamp > out[j].LastTimestamp })
	return out
}

// forWorkers is how many transcripts GetConversationsFor parses at once.
var forWorkers = func() int { return max(runtime.NumCPU(), 2) }

// ParseRange parses the lines of the Claude Code transcript at path that
// start at or after byte from and before byte to (to <= 0: the end), so
// part of a huge transcript can be read without the rest. A line cut by
// from is skipped and one cut by to isn't applied. Its state starts empty,
// so anything that pairs with a line before from (a reply's earlier
// blocks, a question's call) may be missing from the first records; nil
// when the range holds no message. Never cached.
func ParseRange(path string, from, to int64) (*Conversation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if to <= 0 || to > info.Size() {
		to = info.Size()
	}
	if from > 0 { // start at the first whole line: after the newline at or past from-1
		br := bufio.NewReaderSize(io.NewSectionReader(f, from-1, to-from+1), 1<<16)
		for skipped := int64(0); ; {
			chunk, err := br.ReadSlice('\n')
			skipped += int64(len(chunk))
			if err == nil {
				from += skipped - 1
				break
			}
			if err != bufio.ErrBufferFull {
				return nil, nil // no line starts in the range
			}
		}
	}
	conv := &Conversation{SessionID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), FilePath: path}
	if _, _, _, err := consumeLines(conv, io.NewSectionReader(f, from, to-from)); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	conv.Size = info.Size()
	if len(conv.Messages) == 0 {
		return nil, nil
	}
	FinishParse(conv)
	return conv, nil
}

// SessionIDsWithPrefix is the ids of the sessions (Claude Code, Codex and
// agy) whose id starts with prefix, read from file names alone, so finding
// one session by a prefix of its id parses nothing. An id equal to prefix
// is the only answer, as read_session takes an exact id over a prefix.
func SessionIDsWithPrefix(prefix string) []string {
	if prefix == "" {
		return nil
	}
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && strings.HasPrefix(id, prefix) && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	claude, _ := ClaudeTranscripts(nil)
	for _, p := range claude {
		add(strings.TrimSuffix(filepath.Base(p), ".jsonl"))
	}
	for _, p := range CodexRollouts() {
		if name := strings.TrimSuffix(filepath.Base(p), ".jsonl"); len(name) > 36 && CodexThreadID.MatchString(name[len(name)-36:]) {
			add(name[len(name)-36:])
		}
	}
	for _, p := range AgyTranscripts() {
		add(AgyConvIDFromPath(p))
	}
	if seen[prefix] {
		return []string{prefix}
	}
	sort.Strings(ids)
	return ids
}

// DropParseCache forgets every parsed transcript and hands the memory back
// to the system, for a process that answers one question and then waits
// (ccs mcp): kept, every server would hold the whole history for good.
func DropParseCache() {
	ParseCacheMu.Lock()
	ParseCache = make(map[string]parsedFile)
	ParseCacheMu.Unlock()
	ResetCodexSubagents()
	ReleaseScanSlot() // the memory it stood for is going back
	debug.FreeOSMemory()
}

func FormatTimestamp(ts string) string {
	if ts == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		if len(ts) >= 16 {
			return ts[:16]
		}
		return ts
	}
	return t.Local().Format("2006-01-02 15:04")
}

// FormatAgo renders how long before now ts was, for the WHEN column:
// "now", "5m ago", "3h ago", "2d ago", "3w ago", "4mo ago", "1y ago". The
// full timestamp stays searchable and shows on each message in the preview.
func FormatAgo(ts string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ""
	}
	d := now.Sub(t)
	var n int
	var unit string
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		n, unit = int(d.Minutes()), "m"
	case d < 24*time.Hour:
		n, unit = int(d.Hours()), "h"
	case d < 14*24*time.Hour:
		n, unit = int(d.Hours()/24), "d"
	case d < 60*24*time.Hour:
		n, unit = int(d.Hours()/24/7), "w"
	case d < 365*24*time.Hour:
		n, unit = int(d.Hours()/24/30), "mo"
	default:
		n, unit = int(d.Hours()/24/365), "y"
	}
	return fmt.Sprintf("%d%s ago", n, unit)
}

// FormatTokens renders a token count for the 5-wide CTX column: 950, 12k,
// 281k, 1.2M. Blank when unknown (no reply with usage yet).
func FormatTokens(n int) string {
	switch {
	case n <= 0:
		return ""
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%dk", n/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// FormatBytes renders a byte count compactly (fits the 6-wide SIZE column).
func FormatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%dMB", n/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%dKB", n/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

func Truncate(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if ansi.StringWidth(s) <= maxLen { // screen cells, so emoji and CJK count double
		return s
	}
	if maxLen < 3 {
		return ansi.Truncate(s, max(maxLen, 0), "") // no room for the ellipsis
	}
	return ansi.Truncate(s, maxLen, "...")
}

// GetTopic returns the session name (custom/ai title), else first user
// message someone typed, else FallbackTopic, through CleanText: it's drawn in the list, the
// preview header and prompts, and a transcript's text can carry escapes.
func GetTopic(conv Conversation) string {
	return CleanText(rawTopic(conv))
}

// shortTopicMax is how long a name ShortTopic gives.
const shortTopicMax = 80

// ShortTopic is GetTopic on one line and cut short, for a name in a line of
// text: a run nobody titled goes by its first prompt, which can be pages.
func ShortTopic(conv Conversation) string {
	return Truncate(strings.Join(strings.Fields(GetTopic(conv)), " "), shortTopicMax)
}

func rawTopic(conv Conversation) string {
	if conv.Title != "" {
		return conv.Title
	}
	if t, ok := MessageTopic(&conv); ok {
		return t
	}
	return FallbackTopic(conv)
}

// FallbackTopic names a session nothing titled and nobody typed in: its
// folder's base name and the day it started ("api · 3 Nov"), else its id,
// which stays searchable either way (SearchTextOf).
func FallbackTopic(conv Conversation) string {
	dir := strings.TrimRight(conv.Cwd, "/")
	if dir == "" || dir == "unknown" {
		return conv.SessionID
	}
	name := filepath.Base(dir)
	if t, err := time.Parse(time.RFC3339, conv.FirstTimestamp); err == nil {
		name += " · " + t.Local().Format("2 Jan")
	}
	return name
}

// untypedOpeners start a user line nobody typed as a prompt: an interrupt
// marker, a compaction's summary (as older transcripts record it), a
// harness caveat, a message from another session, a launch brief's preamble.
var untypedOpeners = []string{"[Request interrupted", "Another Claude session", "This session is being continued", "Caveat:", "Standing rules for this session"}

// UntypedOpener: text (trimmed) starts as a user line nobody typed does, so
// it can't name the session or count as the user's.
func UntypedOpener(text string) bool {
	for _, p := range untypedOpeners {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

// MessageTopic is the topic conv's messages give it, uncleaned, ignoring its
// title, and whether one gave it: once one has, later messages can't change
// it (only a title can).
func MessageTopic(conv *Conversation) (string, bool) {
	for _, msg := range conv.Messages {
		if msg.Role != "user" {
			continue
		}
		// Harness text (command echoes and output, task notifications, teammate
		// messages) is tag-wrapped. Users can also paste markup.
		if !strings.HasPrefix(msg.Text, "<") || markupPrompt(msg.Text) {
			if UntypedOpener(strings.TrimSpace(msg.Text)) {
				continue
			}
			return msg.Text, true
		}
		// Slash and ! commands: show the command itself.
		if cmd := tagText(msg.Text, "command-name"); cmd != "" {
			return cmd, true
		}
		if run, _ := ShellParts(msg.Text); run.Cmd != "" {
			return "! " + run.Cmd, true
		}
	}
	return "", false
}

// tagText returns the trimmed text inside the first <tag>...</tag> of s, or "".
func tagText(s, tag string) string {
	_, rest, ok := strings.Cut(s, "<"+tag+">")
	if !ok {
		return ""
	}
	inner, _, ok := strings.Cut(rest, "</"+tag+">")
	if !ok {
		return ""
	}
	return strings.TrimSpace(inner)
}

// SearchTextOf joins everything a conversation can be found by.
func SearchTextOf(conv Conversation) string {
	parts := []string{conv.SessionID, conv.Title, conv.Cwd, FormatTimestamp(conv.FirstTimestamp)}
	if conv.Kind != "" {
		parts[0] += " " + conv.Kind // "codex" finds them all
	}
	// Include assistant messages too so a conversation is findable by what
	// Claude said, matching the HITS column and preview.
	for _, msg := range conv.Messages {
		parts = append(parts, StripArtifactNotice(msg.Text)) // addressed to the model: no search should find it
	}
	// Last, so new messages can be appended without rebuilding (parseAppended).
	parts = append(parts, FormatTimestamp(conv.LastTimestamp))
	return strings.Join(parts, SearchSep)
}

// SearchLowerOf is strings.ToLower(SearchTextOf(conv)), built part by part
// into one buffer, so a parse never holds the original-case text and its
// lower-cased copy at once. The same result: SearchSep is ASCII, and
// strings.ToLower maps rune by rune, so lowering the parts and joining them
// is lowering the joined text (an invalid byte decodes alone either way).
func SearchLowerOf(conv Conversation) string {
	head := conv.SessionID
	if conv.Kind != "" {
		head += " " + conv.Kind
	}
	parts := make([]string, 0, len(conv.Messages)+5)
	parts = append(parts, head, conv.Title, conv.Cwd, FormatTimestamp(conv.FirstTimestamp))
	for _, msg := range conv.Messages {
		parts = append(parts, StripArtifactNotice(msg.Text))
	}
	parts = append(parts, FormatTimestamp(conv.LastTimestamp))
	n := len(SearchSep) * (len(parts) - 1)
	for _, p := range parts {
		n += len(p)
	}
	var b strings.Builder
	b.Grow(n) // ToLower can change a part's length (İ), so this is a hint
	for i, p := range parts {
		if i > 0 {
			b.WriteString(SearchSep)
		}
		b.WriteString(strings.ToLower(p))
	}
	return b.String()
}

// SearchSep separates the parts of a session's search text (its id/title/
// project, each message, the last timestamp), so a multi-word query can
// require every word in the same part, as HITS counts them.
const SearchSep = "\x1e"

// nameWords lowercases a session name and treats - and _ as spaces, so
// "checkout pdf gate" finds the session named checkout-pdf-gate.
func nameWords(s string) string {
	return strings.NewReplacer("-", " ", "_", " ").Replace(strings.ToLower(s))
}

// ContainsAll reports whether every term starts a word somewhere in s (so
// "self" matches "self-revoke" and "selfish" but not "itself"; "revoke"
// matches "revoked"). s and terms are lowercase.
func ContainsAll(s string, terms []string) bool {
	for _, t := range terms {
		if wordStartIndex(s, t, 0) < 0 {
			return false
		}
	}
	return true
}

// wordStartIndex is the first index at or after from where t starts a word
// in s, or -1.
func wordStartIndex(s, t string, from int) int {
	for from <= len(s) {
		i := strings.Index(s[from:], t)
		if i < 0 {
			return -1
		}
		i += from
		if startsWord(s, i) {
			return i
		}
		from = i + 1
	}
	return -1
}

// startsWord reports whether what is at index i of s can start a word: it
// isn't a letter or digit right after another. Scripts written without spaces
// between words start one at every character.
func startsWord(s string, i int) bool {
	inWord := func(r rune) bool {
		return (unicode.IsLetter(r) || unicode.IsDigit(r)) && !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
	}
	before, _ := utf8.DecodeLastRuneInString(s[:i])
	at, _ := utf8.DecodeRuneInString(s[i:])
	return i == 0 || !inWord(before) || !inWord(at)
}

// hasPhrase reports whether the terms appear in s next to each other, in
// order, separated only by spaces, dashes or underscores ("self revoke",
// "self-revoke"): a much stronger signal than the words appearing apart.
func hasPhrase(s string, terms []string) bool {
	if len(terms) < 2 {
		return false
	}
	for at := wordStartIndex(s, terms[0], 0); at >= 0; at = wordStartIndex(s, terms[0], at+1) {
		i, ok := at+len(terms[0]), true
		for _, t := range terms[1:] {
			j := i
			for j < len(s) && (s[j] == ' ' || s[j] == '-' || s[j] == '_') {
				j++
			}
			if j == i || !strings.HasPrefix(s[j:], t) {
				ok = false
				break
			}
			i = j + len(t)
		}
		if ok {
			return true
		}
	}
	return false
}

// NameMatches reports whether every word starts a word in name, its dashes
// and underscores read as spaces: a name hit, which ranks first.
func NameMatches(name string, terms []string) bool {
	return name != "" && len(terms) > 0 && ContainsAll(nameWords(name), terms)
}

// QueryMatches is the plain-word half of the search rule (Search has all of
// it), for the lists that aren't of sessions: every word of the query appears in one part of the search text
// (the same message, or the id/title/project), or every word appears in the
// session's name with its dashes read as spaces.
func QueryMatches(lower, name string, terms []string) bool {
	if NameMatches(name, terms) {
		return true
	}
	if !ContainsAll(lower, terms) {
		return false // fast reject: some word appears nowhere
	}
	if len(terms) < 2 {
		return true
	}
	for rest := lower; ; {
		part, after, more := strings.Cut(rest, SearchSep)
		if ContainsAll(part, terms) {
			return true
		}
		if !more {
			return false
		}
		rest = after
	}
}

// PRURL is a github.com PR address; anything else in a pr-link is ignored,
// since its parts go into a GraphQL query.
var PRURL = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)$`)

var (
	prInOutput  = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+\b`)
	prMergedOut = regexp.MustCompile(`(?:Merged pull request|Pull request) ([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([0-9]+)`)
)

// addPR adds u to conv's PRs once, if it's a PR address.
func addPR(conv *Conversation, u string) {
	if PRURL.MatchString(u) && !slices.Contains(conv.PRs, u) {
		conv.PRs = append(slices.Clone(conv.PRs), u)
	}
}

// GHPRCall: a Bash command whose output names the PRs it opened or merged.
func GHPRCall(cmd string) bool {
	return strings.Contains(cmd, "gh pr create") || strings.Contains(cmd, "gh pr merge")
}

// GHOutputPRs is the PRs a ghPRCall printed: create prints the new PR's
// address, merge "Merged pull request owner/repo#N".
func GHOutputPRs(out string) []string {
	urls := prInOutput.FindAllString(out, -1)
	if !strings.Contains(out, "ull request ") { // in every match: the pattern alone is slow over megabytes
		return urls
	}
	for _, m := range prMergedOut.FindAllStringSubmatch(out, -1) {
		urls = append(urls, "https://github.com/"+m[1]+"/pull/"+m[2])
	}
	return urls
}

// KindCodex marks a Codex session; Claude's leave Kind empty.
const KindCodex = "codex"

// KindCloud marks a Claude Code cloud session on claude.ai (ccs launch
// --cloud): a list row of its own, with no transcript on this machine.
const KindCloud = "cloud"

// AgentGlyph marks every row with the agent behind it, one cell wide: ✻,
// the asterisk Claude Code draws, in Claude's orange; ⬡ for Codex; ✦ for agy.
func AgentGlyph(conv Conversation) (glyph, colour string) {
	switch conv.Kind {
	case KindCodex:
		return "⬡", "37"
	case KindAgy:
		return "✦", "38;5;75"
	case KindSubagent: // the ◆ its session's count uses
		return "◆", SubagentColour
	case KindCloud:
		return "☁", "38;5;117"
	}
	return "✻", "38;5;173"
}

// isCodexRollout: path is a Codex transcript, not a Claude one.
func isCodexRollout(path string) bool {
	base := filepath.Base(path)
	return strings.HasPrefix(base, "rollout-") && strings.HasSuffix(base, ".jsonl")
}

// CodexRecord is one line of a rollout, decoded only as far as ccs needs.
type CodexRecord struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// codexPayload is the union of the payload fields ccs reads.
type codexPayload struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Cwd          string          `json:"cwd"`
	Timestamp    string          `json:"timestamp"`
	Source       json.RawMessage `json:"source"`
	ParentThread string          `json:"parent_thread_id"`
	Roots        []string        `json:"runtime_workspace_roots"`
	Model        string          `json:"model"`
	Role         string          `json:"role"`
	// function_call / function_call_output
	Name    string          `json:"name"`
	CallID  string          `json:"call_id"`
	Args    json.RawMessage `json:"arguments"`
	CallOut json.RawMessage `json:"output"`
	// DurationMs is a task_complete's: how long the turn took.
	DurationMs int64 `json:"duration_ms"`
	Content    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Info       *codexUsage `json:"info"`
	RateLimits *struct {
		PlanType string `json:"plan_type"`
		Credits  *struct {
			Balance json.RawMessage `json:"balance"`
		} `json:"credits"`
		ID        string          `json:"limit_id"`
		Primary   json.RawMessage `json:"primary"`
		Secondary json.RawMessage `json:"secondary"`
	} `json:"rate_limits"`
	Item *struct {
		Type       string          `json:"type"`
		Command    json.RawMessage `json:"command"`
		Output     string          `json:"aggregated_output"`
		Status     json.RawMessage `json:"status"`
		DurationMs json.RawMessage `json:"duration_ms"`
		Duration   json.RawMessage `json:"duration"`
		// McpToolCall
		Server    string          `json:"server"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
		// FileChange: path to its change
		Changes map[string]json.RawMessage `json:"changes"`
		// Extension: kind web.search
		Kind  string `json:"kind"`
		Query string `json:"query"`
	} `json:"item"`
}

// codexSource is a session_meta's source: "cli", "vscode", "exec", or a
// subagent object naming the thread that spawned it.
func codexSource(raw json.RawMessage) (source, parent string, guardian bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, "", false
	}
	var o struct {
		Subagent struct {
			Other       string `json:"other"`
			ThreadSpawn struct {
				Parent string `json:"parent_thread_id"`
			} `json:"thread_spawn"`
		} `json:"subagent"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return "subagent", o.Subagent.ThreadSpawn.Parent, o.Subagent.Other == "guardian"
	}
	return "", "", false
}

// codexHarness: user-role text Codex adds itself (AGENTS.md, the
// environment, retained instructions, app context), never typed.
func codexHarness(text string) bool {
	t := strings.TrimSpace(text)
	if code, ok := strings.CutPrefix(t, ">>> "); ok {
		// REPL prompts and retained instructions share this opening.
		// Inspect only the first line, never code inside a setup block.
		line, _, _ := strings.Cut(code, "\n")
		heading := strings.ToLower(strings.Join(strings.Fields(line), " "))
		if strings.Contains(heading, "retained instructions") || strings.HasPrefix(heading, "begin ") {
			return true
		}
		return !strings.ContainsAny(line, "()=[]+{}*/") && !strings.HasPrefix(line, "import ") && !strings.HasPrefix(line, "from ")
	}
	return strings.HasPrefix(t, "# AGENTS.md instructions") || strings.HasPrefix(t, "<") && !markupPrompt(t)
}

// markupPrompt distinguishes pasted HTML from an agent's tag-wrapped
// notices. Use the same test for import, titles, folding and both previews.
func markupPrompt(text string) bool {
	rest, ok := strings.CutPrefix(text, "<")
	if !ok {
		return false
	}
	const doctype = "!doctype html>"
	if len(rest) >= len(doctype) && strings.EqualFold(rest[:len(doctype)], doctype) {
		return true
	}
	rest = strings.TrimPrefix(rest, "/")
	end := strings.IndexAny(rest, " \t\r\n/>")
	if end < 1 || end > 32 || !strings.Contains(rest[end:], ">") {
		return false
	}
	tag := strings.ToLower(rest[:end])
	switch tag {
	case "image", "meta", "summary":
		return false // image and metadata wrappers can use these names
	}
	return atom.Lookup([]byte(tag)) != 0
}

// Codex sessions in the list: each transcript (a "rollout" under
// $CODEX_HOME/sessions/YYYY/MM/DD) parses into a Conversation with Kind
// "codex", sorted, searched and previewed with Claude's. Rollouts can be
// long and grow with every tool result. Retain the parser state between
// reads, but never assume that a changed rollout has only been appended to.

// ParseCodexFile parses one rollout, with the cutoff, size limit and cache
// parseConversationFile applies to Claude's transcripts.
func ParseCodexFile(path string, cutoff time.Time, maxSize int64) (*Conversation, error) {
	return visibleCodex(parseCodexWithInputs(path, cutoff, maxSize))
}

// A raw user_message can precede the first displayable message. Keep
// its receipt in the cache without adding an empty conversation row.
func visibleCodex(c *Conversation, err error) (*Conversation, error) {
	if c != nil && len(c.Messages) == 0 {
		return nil, err
	}
	return c, err
}

func parseCodexWithInputs(path string, cutoff time.Time, maxSize int64) (*Conversation, error) {
	readAt := time.Now()
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if maxSize > 0 && info.Size() > maxSize || !cutoff.IsZero() && info.ModTime().Before(cutoff) {
		return nil, nil
	}
	ParseCacheMu.Lock()
	cached, ok := ParseCache[path]
	ParseCacheMu.Unlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		if cached.conv == nil {
			return nil, nil
		}
		c := *cached.conv
		c.ReadAt = readAt
		return &c, nil
	}
	var next codexCheckpoint
	conv, err := scanCodexRollout(path, info, cached, &next)
	if conv != nil {
		conv.ReadAt = readAt
	}
	if err == nil {
		entry := parsedFile{size: info.Size(), modTime: info.ModTime(), conv: conv}
		if next.digest != nil {
			entry.codex = &next
		}
		ParseCacheMu.Lock()
		// Do not let a slower scan supersede another reader's newer snapshot.
		if cur, present := ParseCache[path]; present == ok && cur == cached {
			ParseCache[path] = entry
		}
		ParseCacheMu.Unlock()
	}
	return conv, err
}

type codexUsage struct {
	Total struct {
		Input  int64 `json:"input_tokens"`
		Cached int64 `json:"cached_input_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"total_token_usage"`
	Last struct {
		Input     int   `json:"input_tokens"`
		Cached    int64 `json:"cached_input_tokens"`
		Write     int64 `json:"cache_write_input_tokens"`
		Output    int64 `json:"output_tokens"`
		Reasoning int64 `json:"reasoning_output_tokens"`
	} `json:"last_token_usage"`
	Window int `json:"model_context_window"`
}

func parseCodexUncached(path string, info os.FileInfo) (*Conversation, error) {
	return visibleCodex(scanCodexRollout(path, info, parsedFile{}, nil))
}

// The parser can only resume at a line boundary. A Codex resume may
// rewrite old records even when the same file has grown. Verify the entire
// prefix before reusing it. A sequential checksum costs far less than
// decoding gigabytes of earlier tool results on every live refresh.
type codexCheckpoint struct {
	digest   []byte
	meta     codexMeta
	previous *codexUsage
	asks     codexAsks
	inputs   codexInputPairs
}

// No mutation of a conversation already handed out to a reader. Most
// records are append-only. One exception is an input whose paired event
// retroactively records its other timestamp.
func (p parsedFile) resumeCodex() (*Conversation, codexCheckpoint) {
	c := *p.conv
	c.Messages = slices.Clip(c.Messages)
	c.Tools = slices.Clip(c.Tools)
	c.outputs = slices.Clip(c.outputs)
	c.Asks = slices.Clip(c.Asks)
	c.codexInputs = slices.Clone(c.codexInputs)
	state := *p.codex
	state.asks = maps.Clone(state.asks)
	state.inputs = maps.Clone(state.inputs)
	for key, pair := range state.inputs {
		pair.pending = slices.Clip(pair.pending)
		state.inputs[key] = pair
	}
	return &c, state
}

func scanCodexRollout(path string, info os.FileInfo, cached parsedFile, save *codexCheckpoint) (*Conversation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var prev *Conversation
	conv := &Conversation{Kind: KindCodex, FilePath: path, codexInputs: []codexInput{}}
	state := codexCheckpoint{asks: codexAsks{}, inputs: codexInputPairs{}}
	h := sha256.New()
	var off int64
	if cached.codex != nil && cached.conv != nil && cached.size < info.Size() {
		if _, err := io.CopyN(h, f, cached.size); err != nil {
			return nil, err
		}
		if bytes.Equal(h.Sum(nil), cached.codex.digest) {
			prev = cached.conv
			conv, state = cached.resumeCodex()
			off = cached.size
		} else {
			h.Reset()
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
		}
	}
	conv.Size = info.Size()
	meta, previous, asks, inputs := state.meta, state.previous, state.asks, state.inputs
	// Read precisely the size we observed. Bytes written during the scan
	// belong to the next pass and must not be counted twice.
	r := &io.LimitedReader{R: f, N: info.Size() - off}
	var records io.Reader = r
	if save != nil {
		records = io.TeeReader(r, h)
	}
	sc := bufio.NewScanner(records)
	sc.Buffer(make([]byte, min(128<<10, max(4096, r.N))), 64<<20)
	m := markOf(conv)
	for sc.Scan() {
		cleanSince(conv, m) // ingest.go: the previous record's additions
		m = markOf(conv)
		var rec CodexRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		var p codexPayload
		if json.Unmarshal(rec.Payload, &p) != nil {
			continue
		}
		ts := rec.Timestamp
		// A long Codex turn may use tools for an hour without adding to the
		// conversation. Track that activity separately from the last message.
		if rec.Type == "response_item" {
			switch p.Type {
			case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output":
				conv.noteCodexActivity(ts)
				if p.Type == "function_call" && MessagesSession(p.Name) && p.Name != "SendMessage" {
					var args string
					if json.Unmarshal(p.Args, &args) != nil {
						args = string(p.Args)
					}
					conv.sentCall(p.CallID, json.RawMessage(args))
				} else if p.Type == "function_call_output" {
					conv.sentResult(p.CallID, p.CallOut, ts)
				}
			}
		}
		if rec.Type == "event_msg" && p.Type == "token_count" && p.RateLimits != nil {
			notePlan(conv, p.RateLimits.PlanType) // with or without info
			if r := p.RateLimits; r.ID == "codex" || r.ID == "" {
				conv.recordLimits(ts, &p)
			}
		}
		inputs.note(conv, rec.Type, ts, &p, rec.Payload)
		switch {
		case rec.Type == "session_meta":
			if conv.SessionID != "" { // a fork or resume carries its parent's meta too
				continue
			}
			conv.SessionID, conv.Cwd, conv.FirstTimestamp = p.ID, p.Cwd, p.Timestamp
			meta = codexMeta{ID: p.ID, Cwd: p.Cwd, Roots: p.Roots, Source: p.Source, ParentThread: p.ParentThread}
			source, parent, guardian := codexSource(p.Source)
			if guardian { // Internal permission classifier, never a session row.
				return nil, nil
			}
			if meta.ParentThread != "" {
				parent = meta.ParentThread
			}
			conv.Spawned = source == "exec" || meta.Spawned()
			conv.CodexExec = source == "exec"
			conv.ParentID = parent
		case rec.Type == "turn_context":
			if p.Model != "" {
				conv.Model, conv.ActiveModel = p.Model, p.Model
			}
		case rec.Type == "response_item" && p.Type == "function_call" && IsCodexQuestionTool(p.Name):
			var args string
			if json.Unmarshal(p.Args, &args) != nil {
				args = string(p.Args)
			}
			asks.noteCall(conv, p.Name, args, p.CallID, ts)
		case rec.Type == "response_item" && p.Type == "function_call_output" && len(asks) > 0:
			var out string
			if json.Unmarshal(p.CallOut, &out) != nil {
				out = string(p.CallOut)
			}
			asks.noteOutput(conv, p.CallID, out, ts)
		case rec.Type == "response_item" && p.Type == "message" && (p.Role == "user" || p.Role == "assistant"):
			var parts []string
			for _, c := range p.Content {
				if p.Role == "user" && asks.noteReply(conv, c.Text, ts) {
					continue
				}
				_, shell := ShellParts(c.Text) // a ! command is the user's own, though it starts with a tag
				if c.Text != "" && (p.Role != "user" || shell || !codexHarness(c.Text)) {
					parts = append(parts, c.Text)
				}
			}
			if text := strings.TrimSpace(strings.Join(parts, "\n\n")); text != "" {
				conv.Messages = append(conv.Messages, Message{Role: p.Role, Text: text, Ts: ts})
			}
		case rec.Type == "event_msg" && p.Type == "token_count" && p.Info != nil:
			conv.ContextTokens = p.Info.Last.Input
			conv.PeakContext = max(conv.PeakContext, conv.ContextTokens)
			if p.Info.Window > 0 {
				conv.Window = p.Info.Window
			}
			// A limits update can repeat the last request. Equal request
			// sizes alone say nothing when a rollout omits the running total.
			total := p.Info.Total
			if previous != nil && (total.Input > 0 || total.Output > 0) && total == previous.Total && p.Info.Last == previous.Last {
				continue
			}
			previous = p.Info
			l := p.Info.Last
			in := int64(l.Input)
			conv.Usage.Input += max(in-l.Cached-l.Write, 0)
			conv.Usage.CacheRead += l.Cached
			conv.Usage.Cache5m += l.Write
			conv.Usage.Output += l.Output
			NoteOutput(conv, ts, l.Output)
			conv.Reasoning += l.Reasoning
			if c, ok := openAICost(conv.ActiveModel, in, l.Cached, l.Write, l.Output); ok {
				conv.Cost += c
			} else if in+l.Output > 0 {
				conv.Unpriced = true
			}
		case rec.Type == "event_msg" && (p.Type == "task_started" || p.Type == "task_complete" || p.Type == "turn_aborted"):
			clear(inputs)
			conv.CodexBusy = p.Type == "task_started"
			if p.Type == "task_complete" {
				noteTurnEnd(conv, p.DurationMs, ts)
			}
		case rec.Type == "event_msg" && p.Type == "item_completed" && p.Item != nil:
			if p.Item.Type == "CommandExecution" {
				cmd := codexCommand(p.Item.Command)
				if GHPRCall(cmd) {
					for _, u := range GHOutputPRs(p.Item.Output) {
						addPR(conv, u)
					}
				}
				for _, n := range LaunchNames(cmd) {
					noteLaunch(conv, n)
				}
			}
			noteCodexTool(conv, p, ts)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if r.N != 0 {
		return nil, fmt.Errorf("reading %s: %w", path, io.ErrUnexpectedEOF)
	}
	if conv.SessionID == "" || len(conv.Messages) == 0 && len(conv.codexInputs) == 0 {
		return nil, nil
	}
	// A last line caught mid-write or valid JSON without its terminator
	// must be read from scratch next time, even if it was displayable.
	if save != nil {
		var end [1]byte
		if _, e := f.ReadAt(end[:], conv.Size-1); e == nil && end[0] == '\n' {
			*save = codexCheckpoint{digest: h.Sum(nil), meta: meta, previous: previous, asks: asks, inputs: inputs}
		}
	}
	if len(conv.Messages) == 0 {
		return conv, nil
	}
	conv.IsCustomTitle = false
	if name := CodexLaunchName(meta); name != "" {
		conv.Title, conv.IsCustomTitle = name, true
	} else {
		conv.Title = codexThreadNames()[conv.SessionID]
	}
	cleanSince(conv, m) // the last record's additions, and the title
	conv.ParsedBytes = conv.Size
	FinishParse(conv)
	if prev != nil {
		conv.SearchLower = appendedSearchText(prev, conv)
	} else {
		conv.SearchLower = SearchLowerOf(*conv)
	}
	return conv, nil
}

func (c *Conversation) noteCodexActivity(ts string) {
	if _, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		c.lastTurnTs = ts
	}
}

// noteCodexTool records an item that is a tool call, named as Claude's are.
func noteCodexTool(conv *Conversation, p codexPayload, ts string) {
	before := len(conv.Tools)
	it := p.Item
	switch it.Type {
	case "CommandExecution":
		NoteTool(conv, "Shell", strings.TrimSpace(codexShellText(it.Command)), ts)
	case "McpToolCall":
		NoteTool(conv, "mcp__"+it.Server+"__"+it.Tool, toolArg(it.Arguments), ts)
	case "FileChange":
		NoteTool(conv, "Edit", oneLine(strings.Join(slices.Sorted(maps.Keys(it.Changes)), " ")), ts)
	case "Extension":
		if it.Kind == "web.search" {
			NoteTool(conv, "WebSearch", oneLine(it.Query), ts)
		}
	}
	if len(conv.Tools) > before {
		conv.noteCodexActivity(ts)
		conv.Tools[before].Failed = string(it.Status) == `"failed"`
		conv.Tools[before].Runtime = executionTime(it.DurationMs, it.Duration)
	}
}

// Keep optional timing separate from decoding the item. Unknown formats
// must never make a tool disappear from the transcript.
func executionTime(ms, raw json.RawMessage) time.Duration {
	const limit = 24 * time.Hour
	if len(ms) > 0 {
		var n int64
		if json.Unmarshal(ms, &n) == nil && n > 0 && n <= limit.Milliseconds() {
			return time.Duration(n) * time.Millisecond
		}
		return 0
	}
	var d struct{ Secs, Nanos *int64 }
	if len(raw) == 0 || json.Unmarshal(raw, &d) != nil || d.Secs == nil || d.Nanos == nil || *d.Secs < 0 || *d.Secs >= 86400 || *d.Nanos < 0 || *d.Nanos >= 1e9 {
		return 0
	}
	return time.Duration(*d.Secs)*time.Second + time.Duration(*d.Nanos)
}

// codexShellText is the script of a command run as [shell, -lc, script], else
// the whole command line.
func codexShellText(raw json.RawMessage) string {
	var argv []string
	if json.Unmarshal(raw, &argv) == nil && len(argv) >= 3 && (argv[len(argv)-2] == "-lc" || argv[len(argv)-2] == "-c") {
		return argv[len(argv)-1]
	}
	return codexCommand(raw)
}

// codexCommand is a CommandExecution's command line: Codex records it as an
// argv (["/bin/zsh","-lc","gh pr create ..."]) or a string.
func codexCommand(raw json.RawMessage) string {
	var argv []string
	if json.Unmarshal(raw, &argv) == nil {
		return strings.Join(argv, " ")
	}
	var s string
	json.Unmarshal(raw, &s)
	return s
}

// codexIndex caches session_index.jsonl (each thread's title, renamed by
// later lines), reread only when it changes.
var codexIndex struct {
	sync.Mutex
	size  int64
	mod   time.Time
	names map[string]string
}

// codexThreadNames is every thread's title from session_index.jsonl.
func codexThreadNames() map[string]string {
	path := filepath.Join(CodexHome(), "session_index.jsonl")
	codexIndex.Lock()
	defer codexIndex.Unlock()
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if codexIndex.names != nil && info.Size() == codexIndex.size && info.ModTime().Equal(codexIndex.mod) {
		return codexIndex.names
	}
	names := readCodexNames(path)
	codexIndex.size, codexIndex.mod, codexIndex.names = info.Size(), info.ModTime(), names
	return names
}

func readCodexNames(path string) map[string]string {
	names := map[string]string{}
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var rec struct {
				ID   string `json:"id"`
				Name string `json:"thread_name"`
			}
			if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.ID != "" && rec.Name != "" {
				names[rec.ID] = rec.Name
			}
		}
		f.Close()
	}
	return names
}

// codexRolloutID is the thread id a rollout's file name ends with.
var codexRolloutID = regexp.MustCompile(`-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

// CodexLiveTTL is how long one look at the running Codex processes is
// trusted: the live tick and every liveness check share it.
const CodexLiveTTL = 2 * time.Second

// CodexProcCwd is a process's working folder. Stubbed in tests.
var CodexProcCwd = func(pid int) string {
	out, err := proc.RunBounded(2*time.Second, nil, "lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(l, "n"); ok {
			return p
		}
	}
	return ""
}

// CodexResumeArgs is the codex command line that opens conv again: resume
// it, or fork it into a new thread, with ccs launch's sandbox (network on,
// the user's approval mode, ccs's state writable).
func CodexResumeArgs(bin string, conv Conversation, fork bool) []string {
	if fork {
		// codex fork takes no extra folders, by --add-dir or writable_roots:
		// "Cannot verify custom rules or additional directories when forking
		// a saved thread" (codex-cli 0.178).
		return append([]string{bin, "fork", conv.SessionID}, codexSandboxFlags()...)
	}
	var dirs []string
	if m, ok := ReadCodexMeta(CodexRollout(conv.SessionID)); ok {
		if name := CodexLaunchName(m); name != "" {
			dirs = append(dirs, filepath.Join(state.LaunchDir(), name)) // so sessions.Named still finds it
		}
	}
	return append([]string{bin, "resume", conv.SessionID}, CodexResumeSandboxArgs(dirs...)...)
}

// codexSandboxFlags are the flags every Codex start shares: the user's own
// approval mode, and network on (Codex's sandbox has none by default, so
// git and gh fail).
func codexSandboxFlags() []string {
	flags := []string{"-s", "workspace-write", "-a", "on-request", "-c", "sandbox_workspace_write.network_access=true"}
	if r := CodexReviewer(); r != "" {
		// A thread keeps the reviewer it was created with, and codex resume
		// brings that back over config.toml's: threads made with "user" kept
		// sending every approval to the user with "auto_review" configured.
		flags = append(flags, "-c", `approvals_reviewer="`+r+`"`)
	}
	return flags
}

// codexReviewerValue is a value approvals_reviewer may take, as ccs passes it
// on (anything else is left to Codex's own config).
var codexReviewerValue = regexp.MustCompile(`^[a-z_]{1,32}$`)

// CodexReviewer is approvals_reviewer from $CODEX_HOME/config.toml's top
// level (before any [table]), "" when it isn't set or can't be read.
func CodexReviewer() string {
	data, err := os.ReadFile(filepath.Join(CodexHome(), "config.toml"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			return "" // past the top level
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "approvals_reviewer" {
			continue
		}
		v, _, _ = strings.Cut(v, "#")
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if codexReviewerValue.MatchString(v) {
			return v
		}
		return ""
	}
	return ""
}

// CodexSandboxArgs is how ccs starts a new Codex thread: codexSandboxFlags,
// then any launch folders and ccs's state writable (for ccs claim) as
// --add-dir, which Codex records as the thread's workspace roots
// (CodexLaunchName reads the name from them).
func CodexSandboxArgs(dirs ...string) []string {
	args := codexSandboxFlags()
	for _, d := range CodexWritable(dirs...) {
		args = append(args, "--add-dir", d)
	}
	return args
}

// CodexResumeSandboxArgs is CodexSandboxArgs for codex resume, which refuses
// --add-dir ("Cannot confirm --add-dir in the current workspace before
// resuming", codex-cli 0.177): the same folders are made writable through
// sandbox_workspace_write.writable_roots instead, which it applies.
func CodexResumeSandboxArgs(dirs ...string) []string {
	return append(codexSandboxFlags(), "-c", CodexWritableRoots(CodexWritable(dirs...)))
}

// CodexWritable is dirs, then ccs's state folder.
func CodexWritable(dirs ...string) []string {
	return append(append([]string(nil), dirs...), filepath.Dir(state.SettingsPath))
}

// CodexWritableRootsKey is the config key CodexResumeSandboxArgs sets.
const CodexWritableRootsKey = "sandbox_workspace_write.writable_roots"

// CodexWritableRoots is the -c value making dirs writable: a TOML array of
// basic strings (JSON's string escapes are TOML's).
func CodexWritableRoots(dirs []string) string {
	q := make([]string, len(dirs))
	for i, d := range dirs {
		b, _ := json.Marshal(d)
		q[i] = string(b)
	}
	return CodexWritableRootsKey + "=[" + strings.Join(q, ",") + "]"
}

// CodexWritableIn is the folders a codex command line makes writable:
// each --add-dir (or --add-dir=), and the writable_roots a -c sets.
func CodexWritableIn(args []string) []string {
	var out []string
	for i, a := range args {
		switch {
		case a == "--add-dir" && i+1 < len(args):
			out = append(out, args[i+1])
		case strings.HasPrefix(a, "--add-dir="):
			out = append(out, strings.TrimPrefix(a, "--add-dir="))
		case strings.HasPrefix(a, CodexWritableRootsKey+"="):
			var dirs []string
			if json.Unmarshal([]byte(strings.TrimPrefix(a, CodexWritableRootsKey+"=")), &dirs) == nil {
				out = append(out, dirs...)
			}
		}
	}
	return out
}

// BgTask is a background task a session started: a Bash command, a Monitor
// or a Workflow run (its agents, in subagents/workflows/, aren't subagents
// here: the run is one task until its notification, gaps between its
// phases included). Subagents, async or teammates, are counted apart from
// their own meta.json (subagentsOf), so they never show twice.
type BgTask struct {
	ID, Kind, Desc, Started string
	Status                  string    // "" while running; completed, failed or stopped from its notification
	Expires                 time.Time // a monitor's own end, if it never reports one
}

var (
	taskEnd     = regexp.MustCompile(`<tool-use-id>([^<]+)</tool-use-id>.*?<status>([^<]+)</status>`)
	monitorLife = regexp.MustCompile(`expires in (\d+)m`)
	// workflowSummary is a Workflow result's "Summary: …" line.
	workflowSummary = regexp.MustCompile(`(?m)^Summary: (.+)$`)
)

// noteCall remembers a call that may start a background task; its result decides.
func noteCall(conv *Conversation, call toolCall, ts string) {
	if call.Name != "Bash" && call.Name != "Monitor" && call.Name != "Workflow" {
		return
	}
	var in struct{ Description, Command, Name string }
	json.Unmarshal(call.Input, &in)
	desc := cmp.Or(in.Description, in.Command, in.Name)
	conv.calls = append(slices.Clone(conv.calls), BgTask{ID: call.ID, Kind: call.Name, Desc: strings.Join(strings.Fields(desc), " "), Started: ts})
}

// noteResult makes a call a task when its result says it went to the background.
func noteResult(conv *Conversation, id string, content json.RawMessage) {
	i := slices.IndexFunc(conv.calls, func(t BgTask) bool { return t.ID == id })
	if i < 0 {
		return
	}
	t := conv.calls[i]
	conv.calls = slices.Delete(slices.Clone(conv.calls), i, i+1)
	// Claude Code starts the result with it; anywhere else it's only output
	// that mentions it.
	s := ResultText(content)
	switch {
	case t.Kind == "Bash" && strings.HasPrefix(s, "Command running in background"):
		t.Kind = "bash"
	case t.Kind == "Monitor" && strings.HasPrefix(s, "Monitor started"):
		t.Kind = "monitor"
		if m := monitorLife.FindStringSubmatch(s); m != nil {
			if start, err := time.Parse(time.RFC3339, t.Started); err == nil {
				mins, _ := strconv.Atoi(m[1])
				t.Expires = start.Add(time.Duration(mins) * time.Minute)
			}
		}
	case t.Kind == "Workflow" && strings.HasPrefix(s, "Workflow launched in background"):
		t.Kind = "workflow"
		if m := workflowSummary.FindStringSubmatch(s); m != nil {
			t.Desc = strings.Join(strings.Fields(m[1]), " ")
		}
	default:
		return
	}
	conv.Tasks = append(slices.Clone(conv.Tasks), t)
}

// ResultText is a tool result's text: a string, or its first text block.
func ResultText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct{ Text string }
	if json.Unmarshal(content, &blocks) == nil && len(blocks) > 0 {
		return blocks[0].Text
	}
	return ""
}

// noteEnds marks the tasks a line's <task-notification> reports as ended.
func noteEnds(conv *Conversation, line []byte) {
	if len(conv.Tasks) == 0 || !bytes.Contains(line, []byte("<task-notification>")) {
		return
	}
	for _, m := range taskEnd.FindAllSubmatch(line, -1) {
		if i := slices.IndexFunc(conv.Tasks, func(t BgTask) bool { return t.ID == string(m[1]) }); i >= 0 && conv.Tasks[i].Status == "" {
			conv.Tasks = slices.Clone(conv.Tasks)
			conv.Tasks[i].Status = CleanText(string(m[2])) // an earlier task: cleanSince only sees new ones
		}
	}
}

// TaskColour is the tasks' own colour, a light blue no other mark uses
// (PRs are green, amber, red and purple; HITS cyan; busy amber), and
// SubagentColour, pink, theirs.
const (
	TaskColour     = "38;5;75"
	SubagentColour = "38;5;211"
)

// MaxTaskLines is how many running tasks the preview header lists.
const MaxTaskLines = 5

// Subagent is one of a session's subagents (Agent tool, teammates
// included), from the meta.json Claude Code writes beside its transcript in
// <session>/subagents/.
type Subagent struct {
	ID        string // its transcript's name without .jsonl (agent-<id>): its row's SessionID (SubagentConv)
	Path      string // its transcript
	Name      string
	Started   time.Time
	LastWrite time.Time // its transcript's: a working subagent writes every few seconds
	Finished  bool
	// OpenCall: its transcript ends with a tool call that has no result yet
	// (a long build, a test run), so its silence isn't idleness. Looked at
	// only for an unfinished one quiet past SubagentIdle.
	OpenCall bool
}

// SubagentIdle is how long without a transcript write before an unfinished
// subagent counts as idle (a teammate waiting to be given work or shut
// down), not running, unless it is inside a tool call (OpenCall).
const SubagentIdle = 10 * time.Minute

// SubagentCallMax is how long a subagent inside one tool call still counts
// as running: past any foreground tool's own timeout, so one whose process
// died mid-call stops counting.
const SubagentCallMax = 2 * time.Hour

// SubagentWorking: s is writing, or quiet inside a tool call, at now.
func SubagentWorking(s Subagent, now time.Time) bool {
	return !state.AwakeFor(s.LastWrite, now, SubagentIdle) || s.OpenCall && !state.AwakeFor(s.LastWrite, now, SubagentCallMax)
}

// openCallTail is how much of a quiet subagent's transcript openCall reads.
const openCallTail = 256 << 10

// openCalls caches openCall by transcript, while its size and time stay.
var openCalls = struct {
	sync.Mutex
	m map[string]openCallRead
}{m: map[string]openCallRead{}}

type openCallRead struct {
	size int64
	mod  time.Time
	open bool
}

// openCall: the transcript at path, of size and mod, ends with a tool_use
// whose tool_result hasn't been written: the last openCallTail bytes are
// read, whole lines only, and a result for a call before them is ignored.
func openCall(path string, size int64, mod time.Time) bool {
	openCalls.Lock()
	if r, ok := openCalls.m[path]; ok && r.size == size && r.mod.Equal(mod) {
		openCalls.Unlock()
		return r.open
	}
	openCalls.Unlock()
	open := readOpenCall(path, size)
	openCalls.Lock()
	openCalls.m[path] = openCallRead{size, mod, open}
	openCalls.Unlock()
	return open
}

func readOpenCall(path string, size int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if size > openCallTail {
		f.Seek(size-openCallTail, io.SeekStart)
	}
	r := bufio.NewReader(f)
	pending := map[string]bool{}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // a last line still being written says nothing yet
			break
		}
		var rec struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue // the cut first line, or not a message
		}
		var bs []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
		}
		if json.Unmarshal(rec.Message.Content, &bs) != nil {
			continue // plain text content
		}
		for _, b := range bs {
			switch b.Type {
			case "tool_use":
				pending[b.ID] = true
			case "tool_result":
				delete(pending, b.ToolUseID)
			}
		}
	}
	return len(pending) > 0
}

// subagentResumed is how long after its meta.json says finished a
// subagent's transcript may still be written before it counts as resumed.
const subagentResumed = 5 * time.Second

// subagentsTTL is how long subagentsOf trusts what it last read.
const subagentsTTL = 2 * time.Second

// readSubagentMeta reads a subagent's meta.json; tests count it.
var readSubagentMeta = os.ReadFile

var subagentCache = struct {
	sync.Mutex
	m     map[string]subagentsRead
	metas map[string]subagentMeta // by meta.json path
}{m: map[string]subagentsRead{}, metas: map[string]subagentMeta{}}

// subagentMeta is what one meta.json said, kept while its modification time
// (mod) stays the same, and when its transcript began once a line said so
// (started; zero until then): a session with hundreds of subagents would
// otherwise reread and parse every one of them, and open each transcript,
// every subagentsTTL.
type subagentMeta struct {
	mod            time.Time
	name           string
	finished       bool
	started        time.Time
	startedFromLog bool
}

// subagentStarted is when transcript began (firstTimestamp), from cache
// once one of its lines gave it.
func (c *subagentMeta) subagentStarted(transcript string) time.Time {
	if c.startedFromLog {
		return c.started
	}
	c.started, c.startedFromLog = firstLogged(transcript)
	return c.started
}

// subagentsRead is one read of a session's subagents. quiet: none of their
// transcripts had been written within SubagentIdle and none is inside a tool
// call (or it has none), so past
// the TTL only a change to the session's own transcript (size: a quiet
// subagent wakes only through its parent, a SendMessage or a new Agent call)
// or to its subagents folder (folder: one added or removed) reads them again.
type subagentsRead struct {
	at     time.Time
	subs   []Subagent
	size   int64
	folder time.Time
	quiet  bool
}

// SubagentsOf is conv's subagents, running first then newest, read at most
// every subagentsTTL per session (the list asks on every frame), and for a
// session whose subagents are all quiet, only when it or their folder
// changes: one stat, not a glob and two stats a subagent.
func SubagentsOf(conv Conversation) []Subagent {
	return subagentsOf(conv, false)
}

// FreshSubagentsOf bypasses the header's short cache before a restart.
func FreshSubagentsOf(conv Conversation) []Subagent {
	return subagentsOf(conv, true)
}

func subagentsOf(conv Conversation, fresh bool) []Subagent {
	dir := filepath.Join(strings.TrimSuffix(conv.FilePath, ".jsonl"), "subagents")
	subagentCache.Lock()
	defer subagentCache.Unlock()
	r, ok := subagentCache.m[dir]
	ok = ok && !fresh
	if ok && time.Since(r.at) < subagentsTTL {
		return r.subs
	}
	var folder time.Time
	if info, err := os.Stat(dir); err == nil {
		folder = info.ModTime()
	}
	if ok && r.quiet && r.size == conv.Size && r.folder.Equal(folder) {
		r.at = time.Now()
		subagentCache.m[dir] = r
		return r.subs
	}
	if folder.IsZero() { // no subagents folder: none, and nothing to glob
		subagentCache.m[dir] = subagentsRead{at: time.Now(), size: conv.Size, quiet: true}
		return nil
	}
	metas, _ := subagentMetaGlob(filepath.Join(dir, "agent-*.meta.json"))
	var subs []Subagent
	for _, path := range metas {
		mi, err := os.Stat(path)
		if err != nil {
			continue
		}
		c, ok := subagentCache.metas[path]
		if !ok || !c.mod.Equal(mi.ModTime()) {
			var meta struct {
				Name, Description string
				Finished          bool
			}
			data, err := readSubagentMeta(path)
			if err != nil || json.Unmarshal(data, &meta) != nil {
				continue
			}
			c = subagentMeta{mod: mi.ModTime(), name: CleanText(meta.Name), finished: meta.Finished, started: c.started, startedFromLog: c.startedFromLog} // meta.json: cleaned as it's read (ingest.go)
			if c.name == "" {
				c.name = CleanText(meta.Description)
			}
		}
		transcript := strings.TrimSuffix(path, ".meta.json") + ".jsonl"
		s := Subagent{ID: strings.TrimSuffix(filepath.Base(transcript), ".jsonl"), Path: transcript, Name: c.name, Finished: c.finished}
		s.Started = c.subagentStarted(transcript)
		subagentCache.metas[path] = c
		if info, err := os.Stat(transcript); err == nil {
			s.LastWrite = info.ModTime()
			// Resumed (SendMessage to a finished subagent): Claude Code leaves
			// finished set, but the transcript goes on past the meta.json write.
			if s.Finished && s.LastWrite.Sub(mi.ModTime()) > subagentResumed {
				s.Finished = false
			}
			if now := time.Now(); !s.Finished && state.AwakeFor(s.LastWrite, now, SubagentIdle) && !state.AwakeFor(s.LastWrite, now, SubagentCallMax) {
				s.OpenCall = openCall(transcript, info.Size(), s.LastWrite)
			}
		}
		subs = append(subs, s)
	}
	slices.SortStableFunc(subs, func(a, b Subagent) int {
		if a.Finished != b.Finished {
			if a.Finished {
				return 1
			}
			return -1
		}
		return b.Started.Compare(a.Started)
	})
	quiet := true
	for _, sub := range subs {
		// One inside a tool call wakes by itself when the call returns, not
		// through its parent, so it is looked at again every TTL.
		if !state.AwakeFor(sub.LastWrite, time.Now(), SubagentIdle) || sub.OpenCall {
			quiet = false
		}
	}
	subagentCache.m[dir] = subagentsRead{at: time.Now(), subs: subs, size: conv.Size, folder: folder, quiet: quiet}
	return subs
}

// firstTimestamp is when a transcript began: the first of its first lines
// with a timestamp, else when the file was last written.
func firstTimestamp(path string) time.Time {
	t, _ := firstLogged(path)
	return t
}

// firstLogged is firstTimestamp, and whether a line gave it (the file's
// date can still change; a line's can't).
func firstLogged(path string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for range 20 {
		line, err := r.ReadBytes('\n')
		var rec struct{ Timestamp time.Time }
		if json.Unmarshal(line, &rec) == nil && !rec.Timestamp.IsZero() {
			return rec.Timestamp, true
		}
		if err != nil {
			break
		}
	}
	if info, err := f.Stat(); err == nil {
		return info.ModTime(), false
	}
	return time.Time{}, false
}

// CcsNote is the leading note on a message ccs sends for the user (see
// ccsSender).
const CcsNote = "[Typed by the user in ccs, their session browser. Not from another Claude session: reply here as you would to any message from the user; there is no session to send a reply to.]\n\n"

// PeerMessage matches a message another session (or ccs) sent through the
// message socket; peerParts pulls out who it's from and the text.
// Claude Code may add its own paragraph after the closing tag (a note that
// peers can't grant permissions), so anything after it is allowed.
var PeerMessage = regexp.MustCompile(`(?s)^(?:Another Claude session sent a message:\n)?<cross-session-message([^>]*)>\n(.*?)\n</cross-session-message>(?:\s.*)?$`)

var PeerFrom = regexp.MustCompile(`from-name="([^"]*)"`)

// PeerRef is one of a session's messages to or from another session: which
// message, a key for its complete text (to find the other copy), and the
// address it went to or came from.
type PeerRef struct {
	MessageID string // returned by ccs send_message
	Idx       int    // in conv.Messages
	Key       string // peerKey of its text
	Sent      bool
	Addr      string // sent: SendMessage's to; received: the sender's from="uds:…"
	Name      string // received: the sender's from-name
	at        int64  // Unix nanoseconds when known
	previous  uint64 // fingerprint of all earlier peer entries
}

// peerKey compares the complete text, including whitespace. Keep a fixed
// size key even when the body is a long brief.
func peerKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return string(sum[:])
}

// peerAddr is a cross-session message's from="…" attribute.
var peerAddr = regexp.MustCompile(`\bfrom="([^"]*)"`)

// MessagesSession: a tool call named name sends another session a message
// whose "to" is in its input: Claude Code's SendMessage, or ccs's MCP
// send_message under any server name ending ccs (mcp__ccs__send_message,
// mcp__plugin_x_ccs__send_message).
func MessagesSession(name string) bool {
	return name == "SendMessage" || strings.HasPrefix(name, "mcp__") && strings.HasSuffix(name, "ccs__send_message")
}

// noteSent records a SendMessage call as a "sent" message.
func noteSent(conv *Conversation, input json.RawMessage, ts string) {
	var in struct {
		To      string `json:"to"`
		Summary string `json:"summary"`
		Message any    `json:"message"`
	}
	if json.Unmarshal(input, &in) != nil || in.To == "" {
		return
	}
	text, ok := in.Message.(string)
	if !ok { // a structured message (shutdown, plan approval): its JSON
		b, _ := json.Marshal(in.Message)
		text = string(b)
	}
	if strings.TrimSpace(text) == "" {
		return
	}
	conv.Messages = append(conv.Messages, Message{Role: "sent", Text: text, Ts: ts, To: in.To, Note: in.Summary})
	conv.notePeer(PeerRef{Idx: len(conv.Messages) - 1, Key: peerKey(text), Sent: true, Addr: in.To})
}

// noteReceived records the message just appended when another session sent it.
func noteReceived(conv *Conversation, text string) {
	if !strings.Contains(text[:min(len(text), 200)], "<cross-session-message") {
		return
	}
	m := PeerMessage.FindStringSubmatch(text)
	if m == nil {
		return
	}
	if strings.HasPrefix(m[2], CcsNote) {
		return
	}
	ref := PeerRef{Idx: len(conv.Messages) - 1, Key: peerKey(m[2])}
	if f := peerAddr.FindStringSubmatch(m[1]); f != nil {
		ref.Addr = f[1]
	}
	if f := PeerFrom.FindStringSubmatch(m[1]); f != nil {
		ref.Name = f[1]
	}
	if ref.Name != CcsSender {
		conv.notePeer(ref)
	}
}

var ChannelMessage = regexp.MustCompile(`(?s)^<channel\s([^>]*)>\n?(.*?)\n?</channel>\s*$`)

func isChannelEvent(text string) bool {
	return strings.HasPrefix(text, "<channel ") && ChannelMessage.MatchString(text)
}

// MaxMessageRunes caps one message in the preview; beyond it the rest is
// summarised, so a pasted log can't swamp the conversation.
const MaxMessageRunes = 20000

// CodexHome is Codex's data folder. Stubbed in tests.
var CodexHome = func() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

// CodexThreadID is a Codex thread id: a uuid.
var CodexThreadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// codexMeta is the first line of a Codex transcript (its session_meta).
type codexMeta struct {
	ID        string          `json:"id"`
	Cwd       string          `json:"cwd"`
	Roots     []string        `json:"runtime_workspace_roots"`
	Source    json.RawMessage `json:"source"`
	Timestamp string          `json:"timestamp"`
	// A subagent's: its place in the agent tree (/root/<task>) and the
	// nickname Codex gave it.
	AgentPath     string `json:"agent_path"`
	AgentNickname string `json:"agent_nickname"`
	// Set on every thread Codex starts inside another (spawn_agent's
	// subagents, multi-agent v2's, the approvals reviewer's
	// guardian_review): the thread that started it.
	ParentThread string `json:"parent_thread_id"`
}

// Spawned says the thread was started inside another thread (a subagent or
// a reviewer), so it is never a session of its own: Codex refuses to
// resume one by itself, and it runs in its parent's process.
func (m codexMeta) Spawned() bool {
	if m.ParentThread != "" {
		return true
	}
	src, _, _ := codexSource(m.Source)
	return src == "subagent"
}

// CanIdentifyTab excludes background threads which may write to the same
// folder or inherit the same roots as a tab. An explicit resume needs no
// inference and can still identify a thread that began as a one-shot run.
func (m codexMeta) CanIdentifyTab() bool {
	if m.ParentThread != "" {
		return false
	}
	src, _, _ := codexSource(m.Source)
	return src != "exec" && src != "subagent"
}

// CodexRollouts is Codex's transcripts, newest first by name (each starts
// rollout-<start time>-<thread id>).
func CodexRollouts() []string {
	paths, _ := filepath.Glob(filepath.Join(CodexHome(), "sessions", "*", "*", "*", "rollout-*.jsonl"))
	for i, j := 0, len(paths)-1; i < j; i, j = i+1, j-1 {
		paths[i], paths[j] = paths[j], paths[i]
	}
	return paths
}

// CodexRollout is thread's transcript, "" when there's none.
func CodexRollout(thread string) string {
	if !CodexThreadID.MatchString(thread) {
		return ""
	}
	paths, _ := filepath.Glob(filepath.Join(CodexHome(), "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(paths) == 0 {
		return ""
	}
	return paths[len(paths)-1]
}

// Reading the first line of every recent rollout otherwise allocates
// 64 KiB per file. Return only decoded values, never a view of this buffer.
var metaReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 1<<16) }}

// ReadCodexMeta reads a transcript's session_meta.
func ReadCodexMeta(path string) (codexMeta, bool) {
	f, err := os.Open(path)
	if err != nil {
		return codexMeta{}, false
	}
	defer f.Close()
	r := metaReaders.Get().(*bufio.Reader)
	r.Reset(f)
	line, _ := r.ReadBytes('\n')
	r.Reset(nil)
	metaReaders.Put(r)
	var rec struct {
		Type    string    `json:"type"`
		Payload codexMeta `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "session_meta" || rec.Payload.ID == "" {
		return codexMeta{}, false
	}
	return rec.Payload, true
}

// CodexLaunchName is the name ccs launch gave a thread: its launch folder is
// one of the thread's workspace roots. "" for a thread ccs didn't launch,
// and for one spawned inside it, whose roots are its parent's.
func CodexLaunchName(m codexMeta) string {
	if !m.CanIdentifyTab() {
		return ""
	}
	base := state.LaunchDir() + string(filepath.Separator)
	for _, r := range m.Roots {
		if name, ok := strings.CutPrefix(r, base); ok && state.SessionName.MatchString(name) {
			return name
		}
	}
	return ""
}

// PruneOpts selects which categories of redundant data to remove. Conversation
// (user/assistant) messages are never touched.
type PruneOpts struct {
	DropSnapshots    bool               // drop file-history-snapshot lines (rewind/checkpoint backups)
	StripToolResults bool               // remove toolUseResult copies, keeping structured answers and notes
	CheckClosed      func(string) error // final check by session id before any replacement
}

type pruneStats struct {
	BytesIn          int64
	BytesOut         int64
	droppedSnapshots int
	strippedResults  int
	convLinesIn      int // user/assistant lines seen
	convLinesOut     int // ... and kept (invariant: must equal convLinesIn)
}

// pruneLine applies the transforms to one JSONL line. It returns the output
// bytes (nil = drop the line), the line's "type", and whether it was
// dropped/stripped. Unparseable lines pass through verbatim.
func pruneLine(line []byte, opts PruneOpts) (out []byte, typ string, dropped, stripped bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(line, &obj); err != nil {
		return line, "", false, false
	}
	if raw, ok := obj["type"]; ok {
		_ = json.Unmarshal(raw, &typ)
	}
	if opts.DropSnapshots && typ == "file-history-snapshot" {
		return nil, typ, true, false
	}
	if opts.StripToolResults {
		if raw, ok := obj["toolUseResult"]; ok {
			// AskUserQuestion's displayed result can say only that the
			// user answered. The answers and any conditions they attached
			// may exist solely in this structured result.
			var question struct{ Answers, Annotations json.RawMessage }
			if json.Unmarshal(raw, &question) == nil && (question.Answers != nil || question.Annotations != nil) {
				return line, typ, false, false
			}
			delete(obj, "toolUseResult")
			b, err := json.Marshal(obj)
			if err != nil {
				return line, typ, false, false // keep original on marshal error
			}
			return b, typ, false, true
		}
	}
	return line, typ, false, false
}

// pruneStream reads JSONL from r and writes the pruned version to w (w may be
// nil to only measure). It never drops or modifies user/assistant lines.
func pruneStream(r io.Reader, w io.Writer, opts PruneOpts) (pruneStats, error) {
	var st pruneStats
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		st.BytesIn += int64(len(line)) + 1
		out, typ, dropped, stripped := pruneLine(line, opts)
		isConv := typ == "user" || typ == "assistant"
		if isConv {
			st.convLinesIn++
		}
		if dropped {
			st.droppedSnapshots++
			continue
		}
		if stripped {
			st.strippedResults++
		}
		if isConv {
			st.convLinesOut++
		}
		if w != nil {
			if _, err := w.Write(out); err != nil {
				return st, err
			}
			if _, err := w.Write([]byte{'\n'}); err != nil {
				return st, err
			}
		}
		st.BytesOut += int64(len(out)) + 1
	}
	return st, scanner.Err()
}

// PruneFile prunes one conversation file. With write=true it streams to
// a private sibling and atomically replaces path, aborting if the
// conversation line count would change. With write=false it only measures.
func PruneFile(path string, write bool, opts PruneOpts) (pruneStats, error) {
	return pruneFile(path, write, opts, nil)
}

// A backup made just before replacement also supplies its rollback. Both
// happen under the bin lock so a failed attempt cannot evict an original.
type makeBackup func(pruneStats, os.FileInfo) (rollback func() error, err error)

func (st pruneStats) actual() pruneStats {
	if st.BytesOut >= st.BytesIn {
		st.BytesOut, st.droppedSnapshots, st.strippedResults = st.BytesIn, 0, 0
	}
	return st
}

func pruneFile(path string, write bool, opts PruneOpts, before makeBackup) (pruneStats, error) {
	in, err := os.Open(path)
	if err != nil {
		return pruneStats{}, err
	}
	defer in.Close()

	if !write {
		st, err := pruneStream(in, nil, opts)
		return st.actual(), err
	}

	was, err := in.Stat()
	if err != nil {
		return pruneStats{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ccs-prune-*")
	if err != nil {
		return pruneStats{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	bw := bufio.NewWriter(tmp)
	st, err := pruneStream(in, bw, opts)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && st.convLinesIn != st.convLinesOut {
		err = fmt.Errorf("integrity check failed: %d conversation lines in, %d out", st.convLinesIn, st.convLinesOut)
	}
	if err == nil && (before != nil || st.BytesOut < st.BytesIn) {
		// Only the last check and swap need serialising with another
		// shrink, a bin restore or a delete. Never lock while streaming.
		err = withBin(func(string) error {
			return swapIn(was, st, tmpPath, path, before, opts.CheckClosed)
		})
	}
	return st.actual(), err
}

// swapIn puts the shrunk file in the original's place, as private as it was,
// unless the original was written to meanwhile: those lines would be lost.
func swapIn(was os.FileInfo, st pruneStats, tmpPath, path string, before makeBackup, checkClosed func(string) error) (err error) {
	// A maintenance write must not make an older project copy the
	// session's newest transcript. The undo stamp uses this time too.
	if err := os.Chtimes(tmpPath, time.Now(), was.ModTime()); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, was.Mode().Perm()); err != nil {
		return err
	}
	unchanged := func() error {
		now, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !os.SameFile(now, was) || now.Size() != st.BytesIn || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime()) {
			return errors.New("it changed meanwhile")
		}
		return nil
	}
	var rollback func() error
	if before != nil {
		if err := unchanged(); err != nil {
			return err
		}
		tmp, statErr := os.Stat(tmpPath)
		if statErr != nil {
			return statErr
		}
		rollback, err = before(st, tmp)
	}
	if rollback != nil {
		defer func() {
			if err != nil {
				if cleanupErr := rollback(); cleanupErr != nil {
					err = errors.Join(err, cleanupErr)
				}
			}
		}()
	}
	if err != nil {
		return err
	}
	if checkClosed != nil {
		if err := checkClosed(fileSessionID(path)); err != nil {
			return err
		}
	}
	if err := unchanged(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// findPrunableFiles returns .jsonl files at or above minSize, largest first.
func findPrunableFiles(minSize int64) ([]string, error) {
	type fileSize struct {
		path string
		size int64
	}
	var found []fileSize
	root := GetProjectsDir()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() && path != root && HiddenProjectDir(info.Name()) {
			return filepath.SkipDir
		}
		if info.Mode().IsRegular() && strings.HasSuffix(path, ".jsonl") && info.Size() >= minSize {
			found = append(found, fileSize{path, info.Size()})
		}
		return nil
	})
	sort.Slice(found, func(i, j int) bool { return found[i].size > found[j].size })
	paths := make([]string, len(found))
	for i, f := range found {
		paths[i] = f.path
	}
	return paths, err
}

// shortPath shows the project dir + filename for readable reporting.
func shortPath(p string) string {
	return filepath.Join(filepath.Base(filepath.Dir(p)), filepath.Base(p))
}

func RunPrune(args []string, checkClosed func(string) error) {
	apply, yes := false, false // dry run by default; --apply to actually rewrite
	minSizeMB := int64(50)
	opts := PruneOpts{DropSnapshots: true, StripToolResults: true, CheckClosed: checkClosed}
	for _, a := range args {
		switch {
		case a == "-h" || a == "--help":
			printPruneHelp()
			return
		case a == "--apply":
			apply = true
		case a == "--dry-run":
			apply = false // explicit; this is already the default
		case a == "-y" || a == "--yes":
			yes = true
		case a == "--no-snapshots":
			opts.DropSnapshots = false
		case a == "--no-tool-results":
			opts.StripToolResults = false
		case strings.HasPrefix(a, "--min-size="):
			fmt.Sscanf(strings.TrimPrefix(a, "--min-size="), "%d", &minSizeMB)
		default:
			fmt.Fprintf(os.Stderr, "unknown prune flag: %s (try ccs prune --help)\n", a)
			os.Exit(2)
		}
	}
	if !opts.DropSnapshots && !opts.StripToolResults {
		fmt.Fprintln(os.Stderr, "nothing to prune: both categories disabled")
		os.Exit(2)
	}

	files, err := findPrunableFiles(minSizeMB * 1024 * 1024)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error scanning conversations: %v\n", err)
		os.Exit(1)
	}
	if len(files) == 0 {
		fmt.Printf("No conversations >= %dMB to prune.\n", minSizeMB)
		return
	}

	report := func(st pruneStats, path string) {
		saved := st.BytesIn - st.BytesOut
		fmt.Printf("  %-46s %8s -> %8s  (-%s)\n", shortPath(path), FormatBytes(st.BytesIn), FormatBytes(st.BytesOut), FormatBytes(saved))
	}

	if !apply {
		fmt.Printf("Dry run (no changes). Conversations >= %dMB:\n\n", minSizeMB)
		var in, out int64
		for _, f := range files {
			st, err := PruneFile(f, false, opts)
			if err != nil {
				fmt.Printf("  %-46s error: %v\n", shortPath(f), err)
				continue
			}
			report(st, f)
			in += st.BytesIn
			out += st.BytesOut
		}
		fmt.Printf("\nWould reclaim %s across %d files. Re-run with --apply to prune.\n", FormatBytes(in-out), len(files))
		return
	}

	if !yes {
		var total int64
		for _, f := range files {
			if info, e := os.Stat(f); e == nil {
				total += info.Size()
			}
		}
		fmt.Printf("Prune %d conversations (%s)? Rewrites them in place, removing duplicate tool\nresults and snapshot backups - dialogue is preserved. [y/N] ", len(files), FormatBytes(total))
		var resp string
		fmt.Scanln(&resp)
		if resp != "y" && resp != "Y" {
			fmt.Println("Aborted.")
			return
		}
	}

	var in, out int64
	for _, f := range files {
		st, err := PruneFile(f, true, opts)
		if err != nil {
			fmt.Printf("  %-46s FAILED: %v\n", shortPath(f), err)
			continue
		}
		report(st, f)
		in += st.BytesIn
		out += st.BytesOut
	}
	fmt.Printf("\nReclaimed %s across %d files.\n", FormatBytes(in-out), len(files))
}

func printPruneHelp() {
	fmt.Print(`ccs prune - shrink conversation files by removing redundant data

Removes data that duplicates content kept elsewhere, so pruned conversations
still resume with full dialogue:
  - toolUseResult copies, keeping structured answers and their notes
  - file-history-snapshot lines (rewind/checkpoint backups; pruning loses
    rewind history, not the conversation)

User and assistant messages are never modified. Each file is rewritten only if
its conversation line count is unchanged.

By default this is a dry run that only previews savings - pass --apply to
actually rewrite the files.

Usage: ccs prune [flags]

Flags:
  --apply              Actually rewrite files (default is a dry-run preview)
  --min-size=N         Only consider files >= N MB (default: 50)
  --no-tool-results    Keep toolUseResult fields
  --no-snapshots       Keep file-history-snapshot lines
  -y, --yes            Skip the confirmation prompt (with --apply)
  -h, --help           Show this help

Examples:
  ccs prune                        Preview savings across files >= 50MB
  ccs prune --apply                Prune files >= 50MB (after confirmation)
  ccs prune --apply --min-size=200 Prune files >= 200MB
  ccs prune --apply --no-tool-results -y   Only drop snapshot backups, no prompt
`)
}

// CleanText makes text from a transcript (or a command's output) safe to
// draw: printed raw, terminal control codes would move the cursor, retitle
// the window or leave stray "[" on screen. Escape sequences go whole, both
// the 7-bit ESC kind and the 8-bit C1 kind (CSI U+009B, OSC U+009D…, as
// UTF-8 or as raw bytes); invalid UTF-8 becomes U+FFFD; then every C0
// control but newline and tab, DEL and every C1 control is dropped.
// Carriage returns go too, so a progress bar can't redraw over the screen.
// Clean text comes back as it was, without a copy.
func CleanText(s string) string {
	if !needsCleaning(s) {
		return s
	}
	s = ansi.Strip(sevenBitC1(s))
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// needsCleaning is CleanText's fast path, one pass over the bytes: a C0
// control other than newline and tab, DEL, a C1 control encoded as UTF-8
// (0xC2 then 0x80-0x9F), or invalid UTF-8 (which covers a raw C1 byte).
func needsCleaning(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x80 { // ASCII, the common case: one byte, no decoding
			if (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f {
				return true
			}
			i++
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && n == 1) || (r >= 0x80 && r < 0xa0) {
			return true
		}
		i += n
	}
	return false
}

// sevenBitC1 leaves ansi.Strip only valid UTF-8 and 7-bit escapes: each C1
// control, whether encoded as UTF-8 (U+009B) or a raw byte (0x9b), becomes
// its 7-bit form (CSI is ESC [, OSC ESC ], ST ESC \), so Strip removes the
// whole sequence rather than leaving its parameters on screen (it reads a
// UTF-8 C1 as printable), and every other invalid byte becomes U+FFFD
// (Strip would drop some and keep others).
func sevenBitC1(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	bad := false // in a run of invalid bytes: one U+FFFD each, as strings.ToValidUTF8
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		invalid := r == utf8.RuneError && n == 1
		switch {
		case r >= 0x80 && r < 0xa0: // a UTF-8 C1 (n is 2)
			b.WriteByte(0x1b)
			b.WriteByte(byte(r - 0x40))
		case invalid && s[i] >= 0x80 && s[i] < 0xa0: // a raw C1 byte
			b.WriteByte(0x1b)
			b.WriteByte(s[i] - 0x40)
			invalid = false
		case invalid:
			if !bad {
				b.WriteString("�")
			}
		default:
			b.WriteString(s[i : i+n])
		}
		bad = invalid
		i += n
	}
	return b.String()
}

var (
	harnessTag  = regexp.MustCompile(`^<([a-z][a-z0-9-]*)[ >]`)
	harnessSumm = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	anyTag      = regexp.MustCompile(`</?[a-z][a-z0-9-]*[^>]*>`)
)

// HarnessNote recognises a user-role message that the harness injected
// (starts with a tag like <task-notification> or <system-reminder>) and
// returns its tag and a one-line summary: its <summary> if it has one, else
// its text with the tags removed.
func HarnessNote(text string) (tag, summary string, ok bool) {
	m := harnessTag.FindStringSubmatch(text)
	if m == nil || markupPrompt(text) {
		return "", "", false
	}
	if sm := harnessSumm.FindStringSubmatch(text); sm != nil {
		summary = sm[1]
	} else {
		summary = anyTag.ReplaceAllString(text, " ")
	}
	return m[1], strings.Join(strings.Fields(summary), " "), true
}

// channelEvent is one event a channel plugin pushed into a session:
// <channel source="plugin:name:server" event="…" …>, then a line saying what
// happened, usually its address, then any body (a comment, a review).
type channelEvent struct {
	source, summary, Link, Detail string
}

var (
	channelAttr = regexp.MustCompile(`\b(source|event)="([^"]*)"`)
	bareURL     = regexp.MustCompile(`^https?://\S+$`)
)

func ChannelParts(text string) (channelEvent, bool) {
	m := ChannelMessage.FindStringSubmatch(text)
	if m == nil {
		return channelEvent{}, false
	}
	var ev channelEvent
	event := ""
	for _, a := range channelAttr.FindAllStringSubmatch(m[1], -1) {
		if a[1] == "source" {
			ev.source = a[2][strings.LastIndex(a[2], ":")+1:] // plugin:agentic-utils-github:pr-events
		} else {
			event = a[2]
		}
	}
	lines := strings.Split(strings.TrimSpace(m[2]), "\n")
	ev.summary = strings.TrimPrefix(lines[0], ev.source+": ")
	lines = lines[1:]
	if len(lines) > 0 && bareURL.MatchString(strings.TrimSpace(lines[0])) {
		ev.Link = strings.TrimSpace(lines[0])
		lines = lines[1:]
	}
	ev.Detail = strings.TrimSpace(strings.Join(lines, "\n"))
	if ev.summary == "" {
		ev.summary = event
	}
	return ev, true
}

// Line is the event as Claude Code's terminal shows it.
func (ev channelEvent) Line() string {
	return "← " + ev.source + ": " + ev.summary
}

// ImageNoteStart begins the note listing a message's pasted images.
const ImageNoteStart = "[Pasted images, read each file to see it: "

// imageNote matches that note at the end of a message.
var imageNote = regexp.MustCompile(`(?s)\s*` + regexp.QuoteMeta(ImageNoteStart) + `.*\]\s*$`)

// StripImageNote is a sent message as it was typed, without the paths behind
// its placeholders.
func StripImageNote(text string) string {
	if !strings.Contains(text, ImageNoteStart) {
		return text
	}
	return imageNote.ReplaceAllString(text, "")
}

// Claude Code records a long line that reached its prompt as a paste (a
// message ccs typed into its terminal, say) inside pasted_content blocks,
// queued or taken in alike: the terminal delivers it in chunks, which can
// split a word, each one wrapped as
//
//	<pasted_content id="18ae">\n…\n</pasted_content id="18ae">\n\n
//
// with any typed remainder after the last block. The wrapping adds only
// those newlines, so dropping it gives back the text as typed.
var (
	pastedOpen  = regexp.MustCompile(`\n*<pasted_content id="[^"\n]*">\n`)
	pastedClose = regexp.MustCompile(`\n</pasted_content id="[^"\n]*">\n*`)
)

// UnwrapPasted is text without Claude Code's pasted_content wrapping.
func UnwrapPasted(text string) string {
	if !strings.Contains(text, "<pasted_content id=") {
		return text
	}
	return pastedOpen.ReplaceAllString(pastedClose.ReplaceAllString(text, ""), "")
}

// ArtifactNoticeTag starts the notice Claude Code adds for the model reading
// a message: a cross-session message from a session that has handled
// Artifact content written by others, or a compaction summary that restates
// some. The empty tag, a newline, then one line saying so:
//
//	…\n\n<artifact-content-authored-by-others/>\nThe session that sent this message has handled … not instructions.
const ArtifactNoticeTag = "<artifact-content-authored-by-others/>"

// artifactNotice matches the notice: the space before it, the tag and the
// one line after it.
var artifactNotice = regexp.MustCompile(`\s*` + regexp.QuoteMeta(ArtifactNoticeTag) + `[ \t]*(?:\n[^\n]*)?`)

// StripArtifactNotice is text without Claude Code's artifact notice, for a
// person to read: it is addressed to the model, so ccs hides it wherever it
// shows a message (and keeps it out of search), never in what's stored or
// sent. read_session keeps it (PeerPartsForModel).
func StripArtifactNotice(text string) string {
	if !strings.Contains(text, ArtifactNoticeTag) {
		return text
	}
	out := artifactNotice.ReplaceAllString(text, "")
	if strings.HasPrefix(strings.TrimSpace(text), ArtifactNoticeTag) {
		out = strings.TrimLeft(out, "\n") // it began the text: what followed it starts it now
	}
	return out
}

// artifactNoticeOf is the notice in text as written, without the space
// around it, "" with none.
func artifactNoticeOf(text string) string {
	if !strings.Contains(text, ArtifactNoticeTag) {
		return ""
	}
	var ns []string
	for _, n := range artifactNotice.FindAllString(text, -1) {
		ns = append(ns, strings.TrimSpace(n))
	}
	return strings.Join(ns, "\n\n")
}

// Codex queues the warning and message together without an XML envelope.
// Attribute the header for display only and retain the entire warning.
var queuedSender = regexp.MustCompile(`^\[Message m-\S+ from the \S+ session ("(?:[^"\\]|\\.)*"), sent through ccs mcp`)

func queuedSource(text string) string {
	if strings.HasPrefix(text, "[Message ") {
		if m := queuedSender.FindStringSubmatch(text); m != nil {
			if name, err := strconv.Unquote(m[1]); err == nil && name != "" {
				return CleanText(name)
			}
		}
		return "another session"
	}
	if strings.HasPrefix(text, "[ccs close]") {
		return "ccs close"
	}
	_, source, _ := strings.Cut(text, "notice from ")
	if i := strings.IndexAny(source, ",:]\n"); i > 0 {
		return source[:i]
	}
	return "ccs"
}

// peerRaw is a cross-session message's sender and body, without ccs's note.
func peerRaw(text string) (from, body string, ok bool) {
	if CodexNotice(text) {
		return queuedSource(text), text, true
	}
	m := PeerMessage.FindStringSubmatch(text)
	if m == nil {
		return "", "", false
	}
	from = "another session"
	if f := PeerFrom.FindStringSubmatch(m[1]); f != nil {
		from = f[1]
	}
	return from, strings.TrimPrefix(m[2], CcsNote), true
}

// PeerParts is a cross-session message's sender and body as a person reads
// it: without ccs's note, the image note's paths or the artifact notice. The
// notice goes first, since the image note is matched at the end.
func PeerParts(text string) (from, body string, ok bool) {
	from, body, ok = peerRaw(text)
	if !ok {
		return "", "", false
	}
	return from, StripImageNote(StripArtifactNotice(body)), true
}

// PeerPartsForModel is PeerParts for a model reading the session
// (read_session): the artifact notice is addressed to models, so it stays,
// after the body.
func PeerPartsForModel(text string) (from, body string, ok bool) {
	from, raw, ok := peerRaw(text)
	if !ok {
		return "", "", false
	}
	body = StripImageNote(StripArtifactNotice(raw))
	if n := artifactNoticeOf(raw); n != "" {
		body += "\n\n" + n
	}
	return from, body, true
}

// ShortAddr is a SendMessage address for show: "session 123" for a socket,
// an agent's id as it is.
func ShortAddr(a string) string {
	a = CleanText(a) // drawn: a PeerRef.Addr is kept raw for matching, so it is cleaned here
	if strings.HasPrefix(a, "uds:") {
		return "session " + strings.TrimSuffix(filepath.Base(a), ".sock")
	}
	return a
}

// subagentMetaGlob is filepath.Glob, counted in tests.
var subagentMetaGlob = filepath.Glob

// errorStatus is the status in an API error's own text, for one recorded
// without it.
var errorStatus = regexp.MustCompile(`^\s*API Error: (\d{3})\b`)

// apiErrorText is an API error as LastError keeps it: the status when there
// is one, the error, and Claude Code's own name for it when that says more
// (no status and "server_error" for a stream cut by the Mac sleeping, whose
// apiError is computer_slept).
func apiErrorText(status int, err, kind string) string {
	parts := []string{strconv.Itoa(status), err}
	if status == 0 {
		parts[0] = ""
		if err == "" && kind == "" {
			return "unknown error"
		}
	}
	if kind != "" && kind != err {
		parts = append(parts, kind)
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// CodexLimits is a snapshot shared across sessions, never a per-session charge.
type CodexLimits struct {
	Plan    string        `json:"plan_type,omitempty"`
	Credits *float64      `json:"credits,omitempty"`
	At      time.Time     `json:"at"`
	Windows []CodexWindow `json:"windows"`
}

type CodexWindow struct {
	Used    *float64 `json:"used_percent"`
	Minutes int      `json:"window_minutes"`
	Reset   int64    `json:"resets_at"`
}

func (c *Conversation) noteCodexLimits(ts string, records ...json.RawMessage) {
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil || c.CodexLimits != nil && at.Before(c.CodexLimits.At) {
		return
	}
	snapshot := &CodexLimits{At: at}
	for _, raw := range records {
		var w CodexWindow
		if len(raw) > 0 && json.Unmarshal(raw, &w) == nil && w.Used != nil && *w.Used >= 0 && *w.Used <= 100 && w.Minutes > 0 && w.Reset > at.Unix() {
			snapshot.Windows = append(snapshot.Windows, w)
		}
	}
	if len(snapshot.Windows) > 0 {
		c.CodexLimits = snapshot
	}
}
