package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/profiling"
	"github.com/agentic-utils/ccs/internal/selfupdate"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/stats"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// listItem holds display and search data for a conversation
type listItem struct {
	conv        transcript.Conversation
	searchLower string      // the conversation's search text (transcript.SearchTextOf), lower-cased once at parse
	rank        int         // matchRank for the current search, 0 without one
	runningNow  bool        // while searching: open in claude or codex, or a busy subagent, as of the last sortList
	depth       int         // nested under the session that started it (sortList)
	started     int64       // when it started (startedAt), Unix nanoseconds, as of the last sortList
	familyState int         // the section its family is listed in: restSec, or a pin or orchestrator place (nestFamilies)
	tree        bool        // its family is drawn as a tree with connectors: the orchestrator's, or one that launched others
	kids        int         // sessions launched under it (an orchestrator's tree), any depth
	guides      string      // in an orchestrator's tree: the │ and spaces its ancestors draw before its own connector
	lastKid     bool        // the last of its parent's children: └, not ├
	cooling     bool        // nested, not running, but active within closedCooldown: still shown, its grey line says "closed"
	closedKids  int         // its launched sessions that have closed (none of their tree running), behind a "N closed" line
	hideClosed  bool        // closed, behind its parent's "▸ N closed" line until ^X C opens that fold
	fold        *closedLine // the innermost open fold it's listed in (its "▾ N closed" heading), nil for none
	foldDepth   int         // how many open fold headings it's nested under in its tree: outside an orchestrator's tree, nestPrefix indents it that much more
	linesAfter  []closedLine
	lineBefore  *closedLine // the list's own "N closed" line (foldTop), drawn before this row: closed, before its section's header; open, after it
}

// closedLine is a parent's "N closed" line in an orchestrator's tree, drawn
// after the row it's attached to (the last of the parent's branch before its
// closed sessions), as the parent's last child (└): the guides its parent's
// children draw, how many have closed, and whether they're shown, nested
// under it as if it were their parent.
type closedLine struct {
	guides string
	n      int
	open   bool        // the closed sessions are shown, nested below the line
	id     string      // the parent's session id: the fold ^X C or a click opens or closes
	name   string      // the parent, as foldName names it
	footer bool        // the list's own open fold's "▴ hide N closed" line, after its last row shown (tree folds have none)
	shown  int         // an open fold's: how many of the n closed sessions are listed so far (foldPage at a time)
	top    bool        // the list's own fold (topFoldID): top-level sessions, no tree connector
	in     *closedLine // the open fold the line itself sits in (an outer one), nil for none; a footer's is its own fold
}

// selectedStyle highlights the cursor row (in reverse under NO_COLOR,
// setupTheme). The rest of the UI is rendered with raw ANSI escapes in
// View/sidebarRow/renderPreview, in palette colours.
var selectedStyle = lipgloss.NewStyle().
	Background(palIndigo).
	Foreground(palSelText).
	Bold(true)

// model is the bubbletea application state
type model struct {
	subagents map[string]transcript.Subagent // the subagent rows' meta, by row id, as of the last live tick (subagents.go)

	hist      selHistory      // the sessions selected, for Alt+←/→ (history.go)
	undos     []undoStep      // what ^Z can take back, oldest first (history.go)
	undoID    int             // the last id didUndoable gave
	undoMoved time.Time       // when a failure last changed what ^Z means
	restoring map[string]bool // bin directory to whether ^Z started the restore

	items           []listItem
	filtered        []listItem
	textInput       textinput.Model
	cursor          int
	listTop         int  // the list's first row in view as last drawn; listStart moves it only as far as the selection needs
	listFree        bool // the wheel scrolled the list: listStart keeps listTop even with the selection out of view, until a key moves the selection or the search
	pendingScroll   *searchScroll
	previewScroll   int // lines scrolled back from the newest message; 0 shows the latest at the bottom
	width           int
	parents         map[string]string    // spawned SessionID -> the session whose claude -p started it
	noParent        map[string]int       // spawned SessionID -> len(items) when no parent was found
	chordOff        bool                 // ^X or ^T was pressed where neither starts a chord: the next key is dropped (noChord)
	chordX          bool                 // ^X pressed: the next key picks an action on the selected session
	chordOn         actionTarget         // the session or PR when ^X was pressed
	chordT          bool                 // ^T pressed: the next key picks a view or tool
	byID            map[string]int       // m.items by session id (itemAt); rebuilt when an entry is stale
	byIDFor         itemsKey             // the m.items byID was built from, so an id it lacks is known not to be listed
	openClosed      map[string]bool      // ^X C: parents (by session id) whose closed sessions are shown (saved)
	foldShown       map[string]int       // open folds (by session id) listed past their first foldPage, by how many (revealFolds; not saved)
	headerCollapsed bool                 // ^X F or a click on the summary line: the details under it are hidden
	foldSteps       bool                 // each turn's steps folded into one line; ^T S shows them (steps.go)
	openSteps       openFolds            // folds opened by a click, per session id, by fold id (steps.go)
	selectedID      string               // the selected session, to see when it changes
	selectedAt      time.Time            // when it was selected: its preview waits previewDebounce
	marks           *sessionMarks        // when each session was last looked at (done)
	marksMod        time.Time            // the marks file's when reloadPins last read it
	blurred         bool                 // the terminal says ccs isn't focused: nothing is being seen
	crashNote       string               // a crash an earlier ccs had, named once in the header (crash.go)
	damaged         []state.Damaged      // ccs's records found damaged and kept aside, said while this ccs runs (hooks.go)
	hooksMissing    []string             // ccs's hooks missing from Claude Code's settings, when some are there (hooks.go)
	permHookOff     bool                 // the permission hook isn't installed: no question reaches ccs (hooks.go)
	agyHookOff      bool                 // agy's hooks.json doesn't run ccs's question hook: no agy question reaches ccs (hooks.go)
	agyHooksMissing []string             // ccs's agy hooks missing while some are installed: the header says so (hooks.go)
	codexHookOff    bool                 // Codex's hooks.json doesn't run ccs's question hook (hooks.go)
	permHookLimit   time.Duration        // the permission hook's timeout in Claude Code's settings, 0 unknown: Claude Code stops it then (hooks.go)
	menus           map[string]*heldMenu // each held question menu's progress, by prompt id (menu.go)
	menuShown       string               // the held prompt whose menu is on screen: menuFresh starts when it changes
	menuLeft        string               // the held prompt left with Esc or ← (syncSession tells it from one ccs took away)
	landed          string               // the session whose question Tab or auto-select went to (landOn), while that question lasts
	boxTakenAt      time.Time            // when a question took the place of the message box being typed in (boxGuard)
	histKey         bool                 // the last key was Alt+←/→ through the sessions selected (historyKey)
	viewing         string               // the done session selected and seen: marked seen when the selection leaves it
	keepShown       string               // the selection as the last sort began: a read closed session stays in view while selected (stillCooling)
	keepNext        string               // the selection before filterItems rebuilt the list, for the next sort's keepShown (updateFilter)
	keptFor         []string             // the closed sessions the last sort kept in view only because they were selected or being read: sort again once one isn't (keptLeft)
	rcOpen          bool                 // ^T V's Remote Control popup (remote.go)
	rcRunning       bool                 // ^T V is typing /remote-control somewhere
	autoFocus       bool                 // ^T A: bring up a session that starts waiting on you, where autoFocusTarget says; off, nothing does
	autoFocusTarget string               // ^T A's target: focusCCS, focusTab or focusBoth ("" is focusBoth, from before the choice)
	autoFocusOpen   bool                 // ^T A's target picker (focusPopup)
	notifyOpen      bool                 // ^T R's menu (notifyPopup), and its cursor
	notifyCursor    int
	autoFocusCursor int
	focusBusy       bool                 // an auto-focus attempt is in flight
	focusHeld       string               // the session auto-focus switched to; none other until it's answered
	focusHandled    map[string]time.Time // SessionID -> the wait (statusUpdatedAt) auto-focus has dealt with
	focusNoted      map[string]bool      // auto-focus steps logged, by session, step and wait
	notify          string               // ^T R: notifyOff, notifyTerminal or notifyMac (notify.go)
	notifyHandled   map[string]time.Time // SessionID -> the wait (statusUpdatedAt) notified of
	height          int
	listHeight      int // Calculated visible list height
	selected        *transcript.Conversation
	fork            bool // exec the selected conversation with --fork-session
	quitting        bool
	claudeFlags     []string
	shrinking       map[string]bool      // conversations ^X X is shrinking now (bin.go)
	renaming        bool                 // Are we typing a new name?
	resuming        bool                 // an Enter/Ctrl+F open is in flight
	openQuery       string               // the search typed when that open started: cleared once it opens (searchAfterOpen)
	opened          map[string]time.Time // sessions ccs opened in a tab, until their session file appears
	promptID        string               // the session a delete, prune or rename is asked about: never its row, which can move before the answer
	renameInput     textinput.Model
	launchStep      int // ^X N: 1 choosing the agent, 2 typing the new session's name, 3 its brief
	launchInput     textinput.Model
	formRevision    uint64 // launch or decision correction edited, retried or reopened
	formTyping      webTyping
	launchName      string        // the name typed at step 2
	launchAgents    []launchAgent // ^X N's agents: those on PATH when it opened
	launchAgentIdx  int           // the one chosen, in launchAgents
	launchAgent     string        // the agent ^X N last started (launch_agent), "" for Claude
	launchCwd       string        // where it starts: the selected session's folder
	errorMsg        string        // Show deletion/prune errors
	brief           briefClock
	webViews        map[string]webView
	noteMsg         string        // errorMsg set by note(): information, not an error, so not red
	preview         *previewCache // memoised preview lines for the selected conversation
	sentLabels      map[string]string
	peerNotes       *peerLabelCache               // memoised peerLabels for the selected conversation
	kidPRs          *childPRCache                 // memoised childPRs for the selected conversation
	hits            *hitCounter                   // memoised per-query hit counts, keyed by SessionID
	searchPending   bool                          // an edit is waiting for the scan to finish or the first matches to arrive
	lastFilterQuery string                        // query the current m.filtered was built from
	filteredBy      string                        // the query filterItems last ran, a half-typed regex's last valid one
	keptMatch       string                        // the selected session, listed though it stopped matching the search, until you move off it (dropKept)
	live            map[string]bool               // SessionIDs attached to a running claude process
	livePIDs        map[string]int                // live SessionID -> claude pid (for its session file and socket)
	hosts           map[string]string             // live sessions run by an app with no terminal (hostOf): ccs can't switch to them
	bg              map[string]sessions.BgSession // background sessions (claude --bg), opened with claude attach
	agentsAt        time.Time                     // when claude agents was last asked
	agentsSoon      bool                          // ask claude agents once AgentsSoon has passed (focus, a new live session)
	closeSelection  *closeSelection               // the process shown when asking to close or hand over
	confirmStop     string                        // ^X K asked whether to close this session: y after its turn, f at once
	orderingTabs    bool                          // ^T J is putting the terminal tabs in list order
	heldPrompt      map[string]mcp.HeldPrompt     // prompts held by ccs serve or this ccs, by session (held.go)
	hookCalls       map[string]mcp.HookCall       // waiting sessions' last permission hook call, from heldCmd (notHeldWhy)
	heldAt          time.Time
	heldBusy        bool
	holdTaken       time.Time               // when this ccs took the hold (heldClaimGrace)
	sorts           int                     // sortList runs, for tests
	waitSeen        map[string]time.Time    // when ccs saw each session's current wait begin (setStat): its held copy may still be on its way (heldPending)
	paneAt          time.Time               // when Update last finished: the bottom pane's clock (paneNow)
	heldAnswered    map[string]answeredWait // the wait each held prompt ccs answered was part of: hidden while the status still reports it
	beenOn          string                  // the session you were last on yourself: moved to, or a key pressed there (tabArrives)
	tabPassed       []tabPast               // the sessions Tab has gone past, oldest first (tabNext)
	tabPressed      time.Time               // Tab's last press
	heldGone        map[string]time.Time    // when each session's held prompt left the list (answered, sent back): its status may still say waiting
	searchQuestion  string                  // prompt explicitly focused over a non-empty query
	heldFocus       bool                    // the bottom pane's held prompt has the keys
	heldAutoAt      time.Time               // when an auto-select focused it (zero: by hand, or the guard has passed)
	heldNote        string                  // the pane's last held-prompt outcome
	heldNoteFor     string                  // the session heldNote is about: shown only while it's selected
	heldNoteAt      string                  // the prompt, question and row heldNote is about (menuPlace), "" for any
	heldNoteShown   bool                    // heldNote is in the main view's note line too
	heldErr         string                  // the pane's last held-prompt error
	selectHandled   map[string]string       // SessionID -> the wait (or held prompt) auto-select has dealt with
	autoSelectAt    time.Time               // the last auto-select: the next waits autoFocusIdle after it, as after a key
	userPick        string                  // the session you last selected yourself (a key or a click): auto-select and auto-focus leave it for userSelectHold
	userPickAt      time.Time               // when you selected it
	pickNoted       string                  // the wait auto-select last logged as held for userPick, so it's logged once
	chatAfter       string                  // answered from ccs: this session's message box takes the keys once its menu has gone
	chatAfterID     string                  // the held prompt that answer was for
	serveQROpen     bool                    // ^T V W's popup while the agent runs: its address and QR code
	serveQR         string                  // the QR code, drawn
	serveQRWidth    int                     // its width in cells
	serveQRURL      string                  // the address it encodes
	serveQRErr      string                  // why there's no address, if not
	serve           mcp.ServiceStatus       // ccs serve's launchd agent, as last read (serveCheckCmd)
	setup           *serveSetup             // ^T V W's setup popup (serve_setup.go), nil when closed
	servePreview    previewState            // the preview child started from it, as shown
	serveCheckedAt  time.Time
	serveChecking   bool
	askTodos        *todosAsk      // a close held by open todos: m moves them, l leaves them, esc keeps it running
	confirmHandover string         // ^X W asked whether to hand this session over to its parent and close it: y does
	confirmSwitch   *switchPrompt  // ^X A asked which agent to switch this session to: y does
	handoverTo      string         // with confirmHandover: the parent it goes to
	reorgPlan       *reorgProposal // ^T M's plan, shown in its popup until enter applies it or esc drops it
	reorgShownAt    time.Time      // when it came on screen: enter waits updateKeyGrace
	reorgReady      *reorgProposal // a plan that came back while the user was typing: it opens once they pause
	reorgScroll     int            // the popup's first line in view
	reorgBusy       string         // what ^T M is doing: "planning", "reorganising", or ""

	returnedInBox  map[string]bool
	returnedDrafts map[string][]string // refused while a newer draft was in the box

	// transcript.Message box for the selected live session (see chat*).
	chatFocus       bool // typing goes to the message box, not the search
	chatInput       textinput.Model
	messaged        []string // distinct recipients, newest first
	messageIndex    int
	messageAt       string         // selection while walking message history
	chatFor         string         // the session chatInput's draft belongs to
	restartDraftPID map[string]int // original process until the same session registers again

	chatDrafts   map[string]string // the other sessions' drafts, so a draft never follows the selection
	clipPending  *clipTarget       // Ctrl+V is still reading the clipboard
	clipSerial   uint64
	pasted       map[string]*sessionImages       // images behind the [Image #N] in each session's boxes
	chatTickOn   bool                            // the fast refresh for the selected live session is running
	chatStatus   map[string]sessions.SessionStat // every live session's last known status (set only by setStat; applyStats drops sessions that are gone)
	pending      map[string]string               // text sent but not yet seen in the transcript, by SessionID
	sendNote     map[string]string               // outcome of the last send, by SessionID
	codexPending map[string][]codexDelivery      // transcript position and time at the start of each Codex send
	sentAt       map[string]time.Time            // when a socket or typed send finished, by SessionID, until the session queues it
	typed        map[string]bool                 // the pending message was typed into its terminal, not sent over the socket
	typedAt      map[string]time.Time            // when a typed send finished, by SessionID, until it's delivered: a joined line must be no older (joinedTo)
	held         map[string]bool                 // a receipt said the session is holding the message for approval
	socketSends  map[string]*socketSend
	latestSocket map[string]string
	sending      bool
	sessionJobs  int                     // concurrent session commands whose results have not reached Update
	bangQueue    map[string][]queuedBang // "!cmd" lines waiting for their session's menu to clear (run.go, drainBangs)
	run          *shellRun               //the last ! command run from the message box (run.go)
	runGen       int                     // bumped per run, so a stale result or tick is dropped

	unverified     map[string]bool                 // live sessions whose pid couldn't be checked against their file
	lastScan       map[string]sessions.LiveSession // the last live tick's sessions, so the next can keep one whose file is briefly unreadable
	partial        *partialHistory                 // a startup without Claude history, until a full refresh lands
	reload         func() ([]listItem, error)      // re-scans conversations; nil disables auto-refresh
	gen            int                             // bumped by delete/prune/rename so an older in-flight refresh can't undo them
	refreshStarted time.Time                       // when the in-flight scan began; zero when none
	restPending    int                             // transcripts the first load left for the background scan (loadRestMsg); 0 once it lands
	restoreSel     string                          // restore's session, among those still to load
	restoreFrom    string                          // what restore selected meanwhile: restoreSel is taken only if nothing moved it
	reopenWait     []string                        // the reopen offer's sessions, matched once the rest has loaded
	lastRefresh    time.Time                       // when the list last matched disk (startup or a completed scan)
	lastKick       time.Time                       // last full scan started early because an unknown session went live
	kicked         map[string]bool                 // unknown live sessions an early scan was already started for
	refreshFailed  bool                            // the last scan errored; the list is from lastRefresh

	// Self-update. checkLatest nil disables the check (tests, dev builds);
	// upgrade installs tag and returns the binary to restart; nil means ccs
	// can't update this install itself (e.g. Nix), so only notify.
	checkLatest    func() (string, error)
	upgrade        *selfupdate.Upgrader
	progress       *updateProgress // step + start time, written by the upgrade goroutine
	updateTo       string          // newer release tag found, "" if none
	changelog      []string        // what changed from this version up to updateTo, for the popup
	fetchChangelog func(to string) ([]string, error)
	// Ctrl+L changelog: every release in the feed, scrollable.
	notesOpen         bool
	notes             []string // nil until fetched
	notesErr          string
	notesScroll       int
	fetchNotes        func() ([]string, error)
	notesFetching     bool      // a fetch is in flight (started at launch or by Ctrl+L)
	updateShownAt     time.Time // popup ignores keys for a moment so in-flight typing can't answer it
	updateOpen        bool
	autoUpdate        bool   // ^T I: install a new version once you're away (the default)
	remoteControl     bool   // ^T V: Claude sessions ccs starts or resumes get Remote Control, named (state.RemoteControl)
	webBoxReturn      uint64 // giveBack restored the selected draft, even if its text is unchanged
	webOn             bool   // the web UI (web.go) is served while ccs runs; ^T B's menu (webmenu.go) changes it
	webMenuOpen       bool   // ^T B's menu (webMenuPopup)
	webMenuCursor     int
	profileStop       func() // ^T Q: a CPU profile is being recorded to profilePath; this stops it
	profilePath       string
	frame             *frameCache  // the last frame drawn (frame.go); nil: draw every time
	viewGen           uint64       // moves on whenever a message may have changed what View draws
	listGen           int          // moves on whenever applyLive, applySubagents or applyRefresh change the rows
	sortMinute        int64        // the minute the list was last sorted in (Update)
	hdrMinute         int64        // and the header's counts worked out in
	hdr               headerCounts // the header's counts as of the last Update (noteHeader)
	autoFailTag       string       // the version an automatic install last failed for: the header says so, retried at autoRetryAt
	autoFailErr       string       // and why
	autoFails         int          // failures in a row for autoFailTag (autoRetryDelay)
	autoRetryAt       time.Time    // when autoFailTag is tried again; a newer release goes at once
	autoTickArmed     bool         // an autoUpdateTick is on its way (armAutoTick keeps it to one)
	autoInstalling    bool         // this install started on its own: the new ccs says so
	apart             bool         // the search's words are in different messages of what is listed (filterItems)
	lastKeyAt         time.Time    // the last key press, for "away"
	prevKeyName       string       // which key that was (heldDown)
	newest            newSession   // what ^X N started, to select once listed (selectNew)
	usedAt            time.Time    // the last key, mouse report or focus, and startup: idle (idle.go) counts from it
	liveGen, chatGen  int          // the live and fast tick chains running now (idle.go)
	updatedFrom       string       // started after updating itself from this version: the popup says so
	updatedOpen       bool
	updateErr         string // last install failure, shown in the popup with a retry
	updateCheckFailed bool
	updateCheckLogged string // the failed check's error last logged (noteUpdateCheck)
	updateHeld        bool   // popup waited behind another prompt; restart its key grace when it shows
	updateWaitWhy     string // the waitReason last logged as "update waits: <why>"
	restartReady      string // an installed ccs newer than this one, to restart into once you're away
	readyTag          string // its version, "v0.25.0"
	updating          bool
	dismissed         string // tag the user said "later" to
	offered           string // tag the offer popup last opened for, so a check opens it once
	restart           string // after an upgrade: binary to exec once the TUI exits

	// Claude account and allowance.
	readings         agentReadings
	geminiLogin      string
	acctReadOnly     bool
	allowance        []allowanceLimit
	allowanceErr     error
	allowanceAt      time.Time // last allowance fetch that returned, success or not
	allowanceLoading bool
	allowanceKey     string // the account and organisation behind the current figures
	allowanceEnabled bool   // fetch the allowance for the header (off in tests)
	account          string // Claude account email, from Claude Code's config
	allowanceStale   bool   // the account changed while a fetch was in flight: fetch again

	// Account switcher (Ctrl+X U), backed by the cswap CLI.
	acctOpen   bool
	helpOpen   bool // ? shortcut list
	helpScroll int  // its first line in view

	reopen        []transcript.Conversation // sessions open before a restart, offered for reopening
	reopenChecked bool                      // the last boot's record has been read, so it may be overwritten
	reopenHost    string                    // the terminal app or tmux server the offered sessions went with; "" after a restart

	orchOffer *orchestratorPlan // the set-up popup is open, with what it will change
	orchBusy  bool              // opening or setting it up: never twice at once
	orchAsked bool              // the open offer came from ^T O
	orchSince time.Time         // when the offer last came on screen: keys wait for its grace
	orchID    string            // the orchestrator session, listed first with every parentless session drawn under it (nestFamilies)
	// Orchestrator trees (tree.go): launch-parents.json as last read, each
	// listed session's resolved parent, and the folded trees' sessions,
	// kept out of m.filtered until the next updateFilter or sortList.
	launchRecs                   sessions.ParentsFile
	launchMod                    time.Time
	launchLoaded                 bool
	launchRes                    map[string]string
	launchKids                   map[string][]string // launchRes turned round: each parent's children
	launchListGen, launchEditGen int
	launchLive                   map[string]bool
	launchResN                   int
	launchGen                    int // moves on whenever launchKids is worked out again
	prsGen                       int // moves on whenever m.prs takes in an answer
	// Lists (lists.go): lists.json as last read, and the ^O popup's lists.
	lists       sessions.ListsFile
	listViews   map[sessions.ListOwner]ownerLists // cached for this list and running-name snapshot
	listsMod    time.Time
	listsLoaded bool
	listsStale  bool              // retry on the next tick, even with the old timestamp
	tasksGen    int               // moves when the stored tasks, tree or active blockers change
	listPop     *listPopup        // the ^O popup's lists; nil while it's closed or the session can't have any
	listsWhy    string            // why it can't, shown on its todos tab
	treeTodos   map[string]int    // open todos below each session, by name and by id (recountTree)
	treeNames   map[string]string // the running sessions' names by id (noteRunningNames)
	foldedAway  []string
	foldOf      map[string]string // each folded-away session's fold (its parent's id, or topFoldID), outermost first: selectSession opens it
	topFoldEnd  *closedLine       // the list's own closed "N closed" line when no row follows it: drawn after the last row
	// hideSidebar (^T L): the sidebar layout shows only the preview, full width (saved).
	hideSidebar bool
	// oldSidebarOffset is an older ccs's, until the terminal's width is known
	// (keepOldWidth).
	oldSidebarOffset int
	// sidebarOffset is the sidebar's width less the default's (resize.go;
	// saved), 0 at the default. resizing is ^T W's mode, which owns the
	// keyboard; dragSidebar a drag of the divider under way; dividerPressAt
	// the last press on the divider, for a double-click.
	sidebarOffset  int
	resizing       bool
	dragSidebar    bool
	dividerPressAt time.Time
	// The real session beside the list (^T P, realpane.go; realPane saved).
	realPane bool
	borrower paneBorrower // nil outside tmux
	// Auto-restart (^T K, outdated.go; restartOutdated saved).
	restartOutdated  bool
	outGuard         *mcp.OutdatedGuard
	outArmed         bool        // its tick, or a look, is on its way
	outStopped       string      // the session whose failed restart stopped them
	borrowWant       string      // the session last asked for ("" none)
	borrowShown      string      // the session whose pane is beside the list
	borrowColumn     bool        // the header and slot panes exist
	borrowBusy       bool        // a Show is running
	borrowCols       int         // the header pane's width
	borrowHeaderSent string      // what the header pane shows
	borrowTTY        string      // the header pane's tty
	bandCols         int         // the band pane's width
	bandSent         string      // what the band pane shows
	bandTTY          string      // the band pane's tty
	webScrolled      webScrolled // the web page's last scroll of the PR screen
	paneCols         int         // paneWidth's answer when set (the header pane's width)
	// Each session's PRs (prs.go): what GitHub said, by address.
	prs        map[string]github.PRInfo
	prNext     time.Time       // when the next round is due
	prQueue    [][]string      // the round's requests not sent yet
	prRound    int             // the round's requests in flight
	prSelBusy  bool            // the selected session's own request is in flight
	prSelAsked map[string]bool // asked for the selected session since the last round
	prTrigger  string          // why the next round starts early: "startup", "^R"; "" is the minute's schedule
	prLogged   time.Time       // when a round was last logged (logRound)
	prSelected string          // the session whose PRs were last refreshed for being selected

	revealed map[string]bool // headless sessions shown anyway: opened by selectSession
	prErr    string
	prLimit  time.Time                                        // GitHub rate-limited PR lookups until then (the last answer said so)
	fetchPRs func([]string) (map[string]github.PRInfo, error) // nil: never look PRs up
	// fetchPRsFresh is fetchPRs for the selected session's own request: the
	// watcher answers only for what it read moments ago, GitHub for the
	// rest (github.FetchPRsFresh). Nil: fetchPRs.
	fetchPRsFresh func([]string) (map[string]github.PRInfo, error)
	// Ctrl+O (hub.go): the popup of the session's PRs, lists, links in view
	// and artifacts, a tab each; links etc. are the link tab shown.
	linksOpen       bool
	linksTab        string              // the tab shown (tabPRs, tabListPrefix+name...)
	popLast         string              // the tab last shown, where ^O opens next
	linkTabs        map[string]*linkTab // each link tab's rows, filter and cursor while open
	links           []linkItem
	linksNavigating bool            // hide the caret while moving between rows
	linksInput      textinput.Model // filters the links (linksShown)
	linksCursor     int             // into linksShown
	linksTop        int             // the first of linksShown in view (linksView keeps the cursor in it)
	linksSub        int             // how far a highlighted list item taller than the popup's list is scrolled within itself
	decs            *decScreen      // ^T D (decscreen.go): the decisions screen
	decRec          *decRecord      // the decisions record as last read, nil until something shows it
	back            *sendBack       // ^X B on a decision: sending it back (decback.go)
	backNote        string          // how the last one sent back went, until the next key
	decWant         bool            // ^O was last on its decisions tab, whose rows are still being read
	// Corrections waiting for a Codex receipt or a save, by original decision id.
	backWaiting map[string]*backCorrection
	// Ctrl+G (board.go, prscreen.go): the PR screen, every open PR of yours
	// from ccs prs's list, with the selected one's page.
	tabs              *sessionTabs
	prScr             *prScreen
	usage             usageState              // ^T E (usage.go): where the Claude allowance goes
	needs             *needsScreen            // ^Y (needs.go): everything waiting on you, in the sidebar's place
	prOldest          bool                    // the screen lists the longest open PR first in each group (s), kept while ccs runs
	hitCur            int                     // the search hit ^] and ^\ are on (currentHit)
	slashRefused      map[string]slashRefused // "/cmd" lines refused, by session (run.go)
	chosenQuery       string
	chosenHits        map[string]int           // explicit jumps in this search, by session
	hitSought         string                   // the session and search seekHit last scrolled for
	prTab, prDescBack string                   // selected PR tab and the tab d returns to
	prPosting         string                   // the PR a review post is running on (prreview.go)
	tellDraft         github.ReviewPost        // draft to drop only after a successful send
	prTelling         string                   // the PR a message to its session is on its way about (prtell.go), "" for none
	prPages           map[string]*prPageState  // each PR's page as read this run (prscreen.go)
	prFiles           map[string]*prFilesState // each PR's files as read this run
	board             []github.PRRow
	boardAt           time.Time // when GitHub was last asked for it (PRsReport.Updated)
	boardWatching     bool      // a running ccs watch keeps it current
	boardStale        bool      // shared fetch returned a saved result past its freshness window
	watchFile         os.FileInfo
	asides            github.Asides
	boardBusy         bool // a fetch is running
	boardErr          string
	// PR actions on its PR rows (practions.go).
	popChord     bool                     // ^X pressed in the popup: the next key picks a PR action
	prUnsent     map[string][]reviewDraft // saved reviews in recovery order, by unsentKey
	prAsk        *prAsk                   // an action waiting for y/n
	prMarks      map[string]bool          // PRs marked to merge together (prbatch.go), while ^O or the PR screen is open
	prBatch      *prBatch                 // their merge popup, nil when closed
	prActing     map[string]prRun         // the actions running, by PR (at most prActMax)
	prDone       map[string]prOutcome     // each PR's last action's outcome, until a key is pressed while it shows
	prActNote    string                   // a note on the last key (why it did nothing), until the next key
	prActBad     bool                     // prActNote is a failure
	prMergeWaits map[string]*prMergesWait // merge keys waiting for their repo's merge settings, by PR
	prActedAt    map[string]time.Time     // when an action here last saw each PR's state
	prOwners     map[string]prOwnerInfo   // claims read for PR details while the popup is open

	away          awayState // while you were away (^T H, away.go)
	fromPage      bool
	prefs         *preferences
	prefsRound    uint64
	paletteRound  uint64          // a browser key belongs to one opening
	paletteOpen   bool            // the command palette (^T F, palette.go) owns the keyboard
	binPop        *binPopup       // the bin (^T Z, binpopup.go) owns the keyboard
	paletteInput  textinput.Model // filters its rows (paletteShown)
	paletteCursor int             // last explicit position in paletteShown
	palettePick   paletteChoice   // action and target there, preserved across live changes
	paletteTop    int             // the first of paletteShown in view
	paletteRecent []string        // keys of actions run from it, newest first, listed first (memory only)

	accts      []cswapAccount
	acctCursor int
	acctBusy   bool   // a cswap command is running
	acctMsg    string // outcome of the last list/switch/add, shown in the popup
	acctMissed string // action failed after the popup closed, keep until the next dismissal

	lastMouse       time.Time // when the last mouse report arrived, to spot split ones
	documentPending tea.Cmd
	linkPending     string     // a clicked link, opened by Update (handleMouse can't return a command)
	copyPending     string     // text a drag selected, copied by Update (handleMouse can't return a command)
	sel             previewSel // a drag selecting the preview's text (selection.go)

	// Resumes still starting in a tab, with no session file yet (the live
	// tick's sessions.ResumesStarting): Enter focuses their tab.
	starting map[string]sessions.ResumeStart
	// Launches still starting in a tab with no session registered, by
	// their row's id (launching.go): each has a row of its own.
	launching map[string]sessions.StartingTab
	// Cloud sessions from cloud-sessions.json (cloud.go), read by
	// reloadParents when the file changes; cloudDirty until applyCloud has
	// brought their rows up to it.
	cloud      sessions.CloudFile
	cloudMod   time.Time
	cloudDirty bool
}

// mouseFragment spots the rest of a split mouse report that mouseLeak can't
// tell from typing on its own: "[" after an escape (read as alt+[), or bits of
// "[<64;10;5M" arriving right after a mouse event. Nobody types those that fast.
func (m model) mouseFragment(k tea.KeyMsg) bool {
	s := string(k.Runes)
	if k.Alt && s == "[" {
		return true
	}
	return time.Since(m.lastMouse) < 150*time.Millisecond && strings.Trim(s, "[<;0123456789Mm") == ""
}

// mouseLeak matches a mouse report that arrived split and was read as typed
// text (e.g. "[<65;40;12M" or "<64;10;5"), so it never reaches the search.
var mouseLeak = regexp.MustCompile(`^\x1b?\[?<\d+(;\d+){1,2}[Mm]?$|\[<\d+;\d+;\d+[Mm]`)

// errorRowsMax is the most rows an error or note over the list takes.
const errorRowsMax = 5

// errorLines is the error or note over the list, wrapped to width: a
// failure's end is often the command that puts it right. listLayout counts
// them.
func (m model) errorLines(width int) []string {
	var lines []string
	msg := m.errorMsg
	if msg != "" && msg == m.noteMsg && m.prScr == nil {
		m.width = width
		if _, b := m.briefLine(); b.source == listBrief {
			msg = ""
		}
	}
	width = max(width-3, 4)
	for _, w := range strings.Fields(msg) { // only at spaces: wrapPlain would break a command's --flag
		if n := len(lines); n > 0 && ansi.StringWidth(lines[n-1]+" "+w) <= width {
			lines[n-1] += " " + w
		} else {
			lines = append(lines, strings.Split(ansi.Hardwrap(w, width, false), "\n")...)
		}
	}
	if m.partial != nil && len(lines) == 0 {
		return []string{"  " + lipgloss.NewStyle().Foreground(palSoft).Render(ansi.Truncate("Claude history unavailable · ^R retry", width, "…"))}
	}
	style := lipgloss.NewStyle().Foreground(palBrightRed)
	if m.errorMsg == m.noteMsg {
		style = lipgloss.NewStyle().Foreground(palSoft)
	}
	if len(lines) > errorRowsMax {
		lines = lines[:errorRowsMax]
		lines[errorRowsMax-1] = ansi.Truncate(lines[errorRowsMax-1]+" …", width, "…")
	}
	for i, l := range lines {
		lines[i] = "  " + style.Render(l)
	}
	return lines
}

// listLayout returns the screen rows View puts the session list and the
// preview on: list rows start at listTop, listHeight of them, and the
// preview starts at previewTop. Must match View.
func (m model) listLayout() (listTop, listHeight, previewTop int) {
	if m.listOnly() { // the shared top row is in the band pane above
		return 0, max(m.height, 1), 0
	}
	if m.needs != nil { // the needs-you list, and a session's pane, on the PR screen's rows
		return sideHead, m.sideRows(), sideHead
	}
	listTop = 2 + len(m.errorLines(m.width))
	return listTop, max(m.height-listTop, 1), listTop
}

// sidebarWidth is the session list's width beside the preview, 0 while ^T L
// hides it. A search filters the list, so it shows while one is
// typed and hides again once the search is cleared, ^T L staying as it was.
func (m model) sidebarWidth() int {
	if m.listOnly() { // the session's own pane is beside ccs's: the list fills it, tmux's border its divider, its last column the scrollbar when it has one
		return max(m.width-1, 1)
	}
	if m.needs != nil {
		return m.prListWidth()
	}
	if m.hideSidebar && !m.searching() {
		return 0
	}
	return sidebarSized(m.width, m.sidebarOffset)
}

// paneEnd is the screen row after the preview and its bottom pane's last: the
// screen's end, or over the needs-you screen's hints.
func (m model) paneEnd() int {
	if m.needs != nil {
		return sideHead + m.sideRows()
	}
	return m.height
}

// sidebarCols is the default width of the list beside a pane (the session
// list's, ^G's and ^Y's) on a terminal width wide: a third of it, up to
// sidebarMax, where that leaves the pane room for replies at their full
// width (prosePane). Narrower, it gives way to the pane: narrowCols. A drag
// or ^T W moves it from there (sidebarSized).
func sidebarCols(width int) int {
	return max(min(width/3, sidebarMax, width-1-prosePane(width)), narrowCols(width))
}

// narrowCols is a quarter of the terminal, 30 to 48 columns, but never so
// wide that the pane has under previewMin columns while the list could still
// give some back. It was the session list's whole default until ^G and ^Y
// took the same width, so an older ccs's sidebar_offset is from it.
func narrowCols(width int) int {
	return max(min(width/4, 48, width-1-previewMin), sidebarMin)
}

// The list's default bounds (sidebarCols), and the pane's width it gives way to.
const (
	sidebarMin = 30
	sidebarMax = 60
	previewMin = 80
)

// paneWidth is the preview's width: beside the sidebar and its │, or the whole terminal.
func (m model) paneWidth() int {
	if m.paneCols > 0 { // drawing the header pane beside a borrowed session
		return m.paneCols
	}
	return paneBeside(m.width, m.sidebarWidth())
}

// handleMouse sends the wheel to whatever is under the pointer: the
// conversation preview scrolls, and so does the list's view (scrollList),
// leaving the selection where it is. A click on a list row selects it.
func (m model) handleMouse(msg tea.MouseMsg) model {
	if m.autoFocusOpen || m.notifyOpen || m.webMenuOpen || m.rcOpen || len(m.reopen) > 0 || m.reorgPlan != nil || m.offerShown() {
		return m // keyboard only while it's open
	}
	if m.prBatch != nil { // the wheel scrolls it, nothing else reacts
		if msg.Button == tea.MouseButtonWheelUp {
			m.scrollBatch(-3)
		} else if msg.Button == tea.MouseButtonWheelDown {
			m.scrollBatch(3)
		}
		return m
	}
	if m.tabs != nil && msg.Y == 0 && msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress && m.back == nil && (m.prScr == nil || m.prScr.review == nil && m.prAsk == nil) {
		if m.sessionScreen() && !m.helpOpen && msg.X >= m.width-6 && strings.HasSuffix(ansi.Strip(m.prScreenTitle()), "? help") && !m.chording() && !m.resizing {
			m.helpOpen, m.helpScroll = true, 0
			return m
		}
		if t := m.tabAt(msg.X); t != "" {
			m.switchTab(t)
			if m.sessionScreen() {
				m.prScr.settle = m.startPRTab()
			}
		}
		return m
	}
	if m.linksOpen && !m.sessionScreen() && m.back == nil {
		return m.linksMouse(msg)
	}
	if m.back != nil {
		return m
	}
	if m.decs != nil {
		return m.decMouse(msg)
	}
	if m.binPop != nil {
		return m.binMouse(msg)
	}
	if m.prScr != nil && !m.popupOpen() && !m.prompting() {
		if mm, done := m.dividerMouse(msg); done {
			return mm
		}
	}
	if m.prScr != nil && !m.popupOpen() && !m.sessionMouse(msg) {
		return m.prScreenMouse(msg)
	}
	if m.helpOpen { // the wheel scrolls the shortcuts, a click outside closes them
		if m.clickedOutside(msg, m.helpPopup()) {
			m.helpOpen = false
			return m
		}
		if msg.Button == tea.MouseButtonWheelUp {
			m.scrollHelp(-3)
		} else if msg.Button == tea.MouseButtonWheelDown {
			m.scrollHelp(3)
		}
		return m
	}
	if m.away.open && !m.updateOpen { // the wheel scrolls the summary, a click puts the cursor on a row
		if msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress {
			if m.clickedOutside(msg, m.awayPopup()) {
				m.away.open = false
				return m
			}
			m.clickAway(msg.X, msg.Y)
			return m
		}
		if msg.Button == tea.MouseButtonWheelUp {
			m.scrollAway(-3)
		} else if msg.Button == tea.MouseButtonWheelDown {
			m.scrollAway(3)
		}
		return m
	}
	if m.usage.open && !m.updateOpen {
		return m.usageMouse(msg)
	}
	if m.notesOpen { // the wheel scrolls the changelog, a click outside closes it
		if !m.updateOpen && m.clickedOutside(msg, m.notesPopup()) {
			m.notesOpen = false
			return m
		}
		if msg.Button == tea.MouseButtonWheelUp {
			m.scrollNotes(-3)
		} else if msg.Button == tea.MouseButtonWheelDown {
			m.scrollNotes(3)
		}
		return m
	}
	if m.popupOpen() || m.prompting() {
		m.sel = previewSel{}
		return m
	}
	if mm, done := m.dividerMouse(msg); done { // a drag or double-click on the divider
		return mm
	}
	if m.sel.stale(m) {
		m.sel = previewSel{}
	}
	if m.sel.pressed { // a press on the preview: a click, or a drag that selects
		switch msg.Action {
		case tea.MouseActionMotion:
			return m.selectDrag(msg)
		case tea.MouseActionRelease:
			return m.selectRelease()
		}
	}
	if msg.Action != tea.MouseActionPress {
		return m
	}
	m.sel = previewSel{} // any click or scroll clears a selection
	if msg.Button == tea.MouseButtonLeft && msg.Y == 0 && !m.listOnly() {
		m.clickTitle(msg.X)
		return m
	}
	listTop, listHeight, previewTop := m.listLayout()
	paneX := 0 // where the preview's columns start
	if sw := m.sidebarWidth(); sw > 0 {
		paneX = sw + 1
	}
	onPreview := msg.Y >= previewTop && msg.X >= paneX
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		up := msg.Button == tea.MouseButtonWheelUp
		switch {
		case m.overPreviewBox(msg.X, msg.Y): // a held question's preview box scrolls itself
			if h, _, ok := m.heldDrawn(); ok {
				m.scrollPreview(h, m.menuFor(h), map[bool]int{true: -3, false: 3}[up])
			}
		case m.overHeldPane(msg.X, msg.Y): // as does a question, or its review, taller than the pane
			if h, _, ok := m.heldDrawn(); ok {
				m.scrollHeld(h, map[bool]int{true: -3, false: 3}[up])
			}
		case onPreview && up:
			m.previewScroll = min(m.previewScroll+3, m.maxPreviewScroll()) // back towards older messages
		case onPreview:
			m.previewScroll = max(0, m.previewScroll-3) // forward towards the newest
		default:
			m.scrollList(map[bool]int{true: -listWheelRows, false: listWheelRows}[up])
		}
	case tea.MouseButtonLeft:
		// A prompt can be waiting behind the draft. Hit-test what is visible.
		if h, _, held := m.heldOnPane(); held && m.chatRows() > 0 && msg.Y >= m.paneEnd()-m.chatRows() && msg.X >= paneX { // the held prompt's pane
			m.focusHeldPane(h)
			return m
		}
		if m.chatRows() > 0 && !m.boxHidden() && msg.Y >= m.paneEnd()-3 && msg.X >= paneX { // the message box
			if !m.chatFocus {
				stats.Record("tui.box", stats.Mouse)
			}
			m.focusChat()
			return m
		}
		if onPreview && len(m.filtered) > 0 {
			// Acted on when the button comes up (selectRelease): a click opens
			// a link or toggles the details, a drag selects text instead.
			if !m.pressBar(msg.X, msg.Y) {
				m.sel = previewSel{pressed: true, session: m.selectedSession(), px: msg.X, py: msg.Y}
				m.capturePress()
			}
			return m
		}
		rows := m.listRows()
		v := m.listView(rows, listHeight)
		slot, r, ok := v.hit(msg.Y-listTop, listHeight)
		if !ok {
			return m
		}
		switch slot {
		case slotFold: // the pinned heading: a click on it closes its fold
			stats.Record("tui.tree_view", stats.Mouse)
			m.toggleFold(v.fold.id, v.fold.name)
			return m
		case slotSel, slotRule: // the pinned selection: scroll the list back to it
			m.listFree = false
			m.noteListTop()
			return m
		}
		if r < len(rows) && rows[r].item < 0 && rows[r].fold != "" { // a "N closed" line: the mouse's ^X C
			stats.Record("tui.tree_view", stats.Mouse)
			m.toggleFold(rows[r].fold, rows[r].foldName)
			return m
		}
		if r >= len(rows) || rows[r].item < 0 { // a group's header
			return m
		}
		if i := rows[r].item; i != m.cursor {
			m.cursor = i
			m.previewScroll = 0
			m.selectionMoved()
		} else {
			m.markUserPick() // a click on the selected row picks it again
			if m.boxHidden() {
				m.selectionMoved() // and, as on any other, its question gives the keys back to the list
			}
		}
	}
	return m
}

// stoppable reports whether ^X K can stop the session: a background one, or
// a live one in a terminal tab (an app's has no tab to close).
func (m model) stoppable(id string) bool {
	if !m.live[id] {
		return false
	}
	if _, bg := m.bg[id]; bg {
		return true
	}
	_, live := m.livePIDs[id]
	return live && m.hostedApp(id) == ""
}

// closeShortcut describes the same selected session in both help screens.
func (m model) closeShortcut() string {
	it := m.selectedItem()
	if it == nil {
		return ""
	}
	id := it.conv.SessionID
	if isCloudRow(it.conv) {
		return "take this cloud session off the list, at once (it carries on on claude.ai)"
	}
	if !m.stoppable(id) {
		return ""
	}
	if _, bg := m.bg[id]; bg {
		return "stop this background session · ^Z starts it again (asks mid-task)"
	}
	if noFinalTurn(it.conv) {
		return "close with no final turn (asks mid-task) · ^Z resumes it"
	}
	return "close it after a turn to hand over · ^Z resumes it (asks mid-task)"
}

// chording is whether a chord's first key (^X or ^T) waits for its second.
func (m model) chording() bool { return m.chordX || m.chordT }

// noChord: k starts a chord where there is none to finish, since a prompt or
// a popup has the keyboard. ^O's popup, the decisions screen and the QR popup
// have chords of their own.
func (m model) noChord(k string) bool {
	switch k {
	case "ctrl+x":
		if m.prBatch == nil && m.back == nil && (m.linksOpen || m.decs != nil) {
			return false
		}
	case "ctrl+t":
		if m.serveQROpen {
			return false
		}
	default:
		return false
	}
	if m.updatedOpen { // any key closes it
		return false
	}
	return m.prompting() || slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open })
}

// isChord: k is a whole chord ("^x d"), not a ^ typed as text.
func isChord(k string) bool { return strings.HasPrefix(k, "^x ") || strings.HasPrefix(k, "^t ") }

// promptConv is the session a rename is asked about, false
// when it has gone from the list since.
func (m *model) promptConv() (transcript.Conversation, bool) {
	if i, ok := m.itemAt(m.promptID); ok {
		return m.items[i].conv, true
	}
	return transcript.Conversation{}, false
}

func (m model) prompting() bool {
	return m.renaming || m.confirmStop != "" || m.confirmHandover != "" || m.askTodos != nil || m.confirmSwitch != nil || m.launchStep > 0
}

// restartable reports whether ^X R can restart the session: a live Claude
// Code, Codex or agy session in a terminal tab (not a background one or an
// app's). ^X W's handover, asks
// handoverable.
func (m model) restartable(id string) bool {
	if !m.live[id] {
		return false
	}
	if _, bg := m.bg[id]; bg {
		return false
	}
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	if i < 0 || m.filtered[i].conv.Kind == transcript.KindSubagent || isLaunchRow(m.filtered[i].conv) {
		return false
	}
	_, live := m.livePIDs[id]
	return live && m.hostedApp(id) == ""
}

// handoverable: ^X W can hand the session over, with parent compatibility checked by Close.
func (m model) handoverable(id string) bool {
	if !m.restartable(id) {
		return false
	}
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	k := m.filtered[i].conv.Kind
	return k != transcript.KindAgy
}

// restartName is the name ^X R restarts conv by: its session file's, else
// its whole title (sessionName cuts it to fit the screen).
func (m model) restartName(conv transcript.Conversation) string {
	if st, ok := m.chatStatus[conv.SessionID]; ok && st.Name != "" {
		return st.Name
	}
	if conv.Title != "" {
		return conv.Title
	}
	return m.sessionName(conv)
}

func initialModel(items []listItem, filterQuery string, claudeFlags []string) model {
	ti := newTextBox()

	ti.Prompt = "> "
	ti.Focus()
	// A blinking cursor redraws twice a second forever, which terminals show
	// as constant tab activity; a steady one lets an idle ccs draw nothing.
	ti.Cursor.SetMode(cursor.CursorStatic)
	ti.SetValue(filterQuery)
	ti.Width = 40

	chat := newTextBox()
	chat.Prompt = "› "
	chat.CharLimit = 4000
	chat.Cursor.SetMode(cursor.CursorStatic)
	chat.Focus() // only fed keys while chatFocus; drawn without a cursor otherwise

	links := newTextBox()
	links.Prompt = "> "
	links.Placeholder = "type to filter..."
	links.Cursor.SetMode(cursor.CursorStatic)
	links.Focus()
	palette := newTextBox()
	palette.Prompt = "> "
	palette.Placeholder = "type to filter actions..."
	palette.Cursor.SetMode(cursor.CursorStatic)
	palette.Focus()
	m := model{
		chatInput:  chat,
		linksInput: links,
		items:      items, readings: readingsOf(items),
		textInput:   ti,
		claudeFlags: claudeFlags,
		preview:     &previewCache{background: true},
		peerNotes:   &peerLabelCache{},
		kidPRs:      &childPRCache{},
		opened:      make(map[string]time.Time),
		kicked:      make(map[string]bool),
		hits:        &hitCounter{byID: make(map[string]int)},
		prs:         make(map[string]github.PRInfo),
		prSelAsked:  make(map[string]bool),
		prTrigger:   "startup",
		usedAt:      time.Now(), // just opened: in use
	}
	m.paletteInput = palette
	m.updateFilter()
	return m
}

func (m *model) firstSearchResult() {
	m.hitSought = "" // its scroll is put back below
	m.cursor, m.listTop, m.previewScroll = 0, 0, 0
	m.listFree, m.chatFocus = false, false
	m.restoreSel, m.restoreFrom = "", ""
	m.searchPending = m.searching() && (m.restPending > 0 || !m.refreshStarted.IsZero() || len(m.filtered) == 0)
}

func (m *model) updateFilter() {
	q := m.query()
	sel := m.selectedSession()
	m.keepNext = sel // filterItems rebuilds the list, and the cursor's index then names another session
	m.filterItems(q)
	m.sortList()
	if _, folded := m.foldOf[sel]; folded { // it went behind a closed line: select the row it went under
		if i := m.selectAfterSort(sel); i >= 0 {
			m.cursor = i
		}
	}
	if p := patternFor(sessionQuery(m.searchQuery()).Free()); p == nil || p.err == nil {
		m.lastFilterQuery = m.searchQuery()
	}
	// Keep cursor in bounds
	if m.cursor >= len(m.filtered) {
		m.cursor = max(0, len(m.filtered)-1)
	}
	m.previewScroll = 0
}

// A regex edit can widen the result set even when appending characters.
func (m *model) filterItems(q transcript.Query) {
	defer m.keepSelected(q, m.selectedItem())
	m.foldedAway, m.apart = nil, false
	if q.Empty() {
		// Make a copy to avoid sharing backing array with m.items
		m.filtered = make([]listItem, len(m.items))
		copy(m.filtered, m.items)
	} else {
		pass := func() {
			next := make([]listItem, 0, len(m.items))
			for _, item := range m.items {
				if m.matchItem(&item, q) {
					next = append(next, item)
				}
			}
			m.filtered = next
		}
		pass()
		if p := patternFor(q.Free()); len(m.filtered) == 0 && p != nil && p.s != nil && p.s.Apart() != nil {
			// No message has every word: list the conversations that have
			// them in different ones, which the search row says.
			m.apart = true
			pass()
			m.apart = len(m.filtered) > 0
		}
	}
	m.hideHeadless(q)
	m.hideReorgRuns()
}

// selectedItem is the selected row, nil with nothing listed.
func (m *model) selectedItem() *listItem {
	if m.selectedSession() == "" {
		return nil
	}
	it := m.filtered[m.cursor]
	return &it
}

// keepSelected keeps the session that was selected (was) listed when it has
// stopped matching a search you didn't change: its turn ended under is:busy,
// say. Without it the cursor would stay at its place, now another session's,
// and a key or a message meant for the first would go to that one. It is no
// longer listed once you move off it (dropKept).
func (m *model) keepSelected(q transcript.Query, was *listItem) {
	by := m.searchQuery()
	if p := patternFor(sessionQuery(by).Free()); p != nil && p.err != nil {
		by = m.lastFilterQuery // as query() does
	}
	same := by == m.filteredBy
	m.filteredBy, m.keptMatch = by, ""
	if !same || q.Empty() || was == nil || m.searchPending {
		return
	}
	id := was.conv.SessionID
	if slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id }) {
		return
	}
	if i, ok := m.itemAt(id); ok { // gone from the list itself: nothing to keep
		kept := m.items[i]
		kept.rank = was.rank
		m.filtered = append(m.filtered, kept)
		m.keptMatch = id
	}
}

// dropKept takes the session keepSelected kept out of the list once another
// is selected, unless it matches again.
func (m *model) dropKept() {
	id, sel := m.keptMatch, m.selectedSession()
	if id == "" || id == sel {
		return
	}
	m.keptMatch = ""
	i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id })
	if i < 0 {
		return
	}
	if it := m.filtered[i]; m.matchItem(&it, m.query()) {
		return
	}
	m.filtered = slices.Delete(m.filtered, i, i+1)
	if i < m.cursor {
		m.cursor--
	}
}

// refilterState filters the list again when the search has a filter on a
// session's state or PRs (stateFilters), which change while the query
// doesn't, keeping the selection on its session if it still matches.
func (m *model) refilterState() {
	q := m.query()
	if !stateFilters(q) {
		return
	}
	id := m.selectedSession()
	m.filterItems(q)
	for i, it := range m.filtered {
		if it.conv.SessionID == id {
			m.cursor = i
			break
		}
	}
	m.cursor = min(m.cursor, max(0, len(m.filtered)-1))
}

// Keep results, hits and preview on the same valid query during an edit.
func (m model) query() transcript.Query {
	q := sessionQuery(m.searchQuery())
	if p := patternFor(q.Free()); p != nil && p.err != nil {
		return sessionQuery(m.lastFilterQuery)
	}
	return q
}

// freeQuery is the search's free words, without its filters: what HITS,
// highlighting and the preview's matches look for.
func (m model) freeQuery() string {
	return m.markApart(m.query().Free())
}

// markApart is a query's free words, marked when the list holds conversations
// with them in different messages.
func (m model) markApart(free string) string {
	if m.apart && free != "" {
		return apartMark + free
	}
	return free
}

// hasFreeWords: the search has words to look for, not only filters, so
// there are hits to count and jump to.
func (m model) hasFreeWords() bool { return m.freeQuery() != "" }

// stateFilters: q has a filter whose answer changes while the query
// doesn't (a session's state, its pins, its PRs, its age).
func stateFilters(q transcript.Query) bool {
	for _, f := range q.Filters {
		if f.Key == transcript.FilterPR || f.Key == transcript.FilterAge || f.Key == transcript.FilterIs && f.Value != "headless" {
			return true
		}
	}
	return false
}

// Apply filters separately from the single free-text expression.
func (m *model) matchItem(it *listItem, q transcript.Query) bool {
	now := time.Now()
	for _, f := range q.Filters {
		if !m.filterMatch(it.conv, f, now) {
			return false
		}
	}
	if p := patternFor(m.markApart(q.Free())); p != nil {
		return p.matchItem(it, m.chatStatus[it.conv.SessionID].Name)
	}
	it.rank = 2
	return true
}

// filterMatch applies one search filter to c. Those that need only the
// conversation are transcript's (Filter.MatchConv); the rest read the
// list's state: is: as the title's colour shows it (titleColour), pr: as
// the PRS column counts (prCounts).
func (m *model) filterMatch(c transcript.Conversation, f transcript.Filter, now time.Time) bool {
	if ok, known := f.MatchConv(c, now); known {
		return ok
	}
	match := false
	live := m.live[c.SessionID]
	switch f.Key {
	case transcript.FilterIs:
		_, held := m.heldPrompt[c.SessionID]
		sig := m.waitSignal(c)
		waiting := live && (held || sig == waitPrompt)
		stuck := live && !waiting && m.isStuck(c)
		asked := live && !waiting && !stuck && sig == waitAsked
		busy := live && !waiting && !stuck && !asked && m.chatStatus[c.SessionID].Status == "busy"
		idle := live && !waiting && !stuck && !asked && !busy
		switch f.Value {
		case "live":
			match = live
		case "closed":
			match = !live
		case "waiting":
			match = waiting
		case "stuck":
			match = stuck
		case "asked":
			match = asked
		case "busy":
			match = busy
		case "idle":
			match = idle
		case "done":
			match = idle && m.unseen(c)
		case "unread":
			match = m.unseen(c)
		case "pinned":
			match = m.pinIndex(c.SessionID) >= 0
		}
	case transcript.FilterPR:
		n := m.prCounts(c)
		switch f.Value {
		case "any":
			match = len(prsOf(c)) > 0
		case "ready":
			match = n[github.PRReady] > 0
		case "failing":
			match = n[github.PRFix] > 0
		case "open":
			match = n[github.PRReady]+n[github.PRFix]+n[github.PRWaiting]+n[prDraft] > 0
		case "merged":
			match = n[github.PRMerged] > 0
		}
	}
	return match != f.Neg
}

// showHeadless (--all) lists headless runs (transcript.Conversation.headless) too.
var showHeadless bool

// hideHeadless drops headless runs from m.filtered unless --all, or the run
// is pinned or opened through selectSession. Nesting under a shown parent
// doesn't keep one: a script's claude -p loop would hang dozens under it.
// Running doesn't count either: a backtest runs dozens at once, and a run
// anyone talks to gets a second prompt and stops being headless.
func (m *model) hideHeadless(q transcript.Query) {
	if showHeadless || q.Has(transcript.FilterIs, "headless") { // is:headless asks for them
		return
	}
	shown := func(c transcript.Conversation) bool {
		return !c.Headless() || m.pinIndex(c.SessionID) >= 0 || m.revealed[c.SessionID]
	}
	kept := m.filtered[:0]
	for _, it := range m.filtered {
		if shown(it.conv) {
			kept = append(kept, it)
		}
	}
	m.filtered = kept
}

// hideReorgRuns keeps reorg planning runs out of a search
// (transcript.HideFromSearch) unless the search names one or it was selected
// by name. A run stays listed with no search.
func (m *model) hideReorgRuns() {
	if !m.searching() {
		return
	}
	q := m.query().Free()
	m.filtered = slices.DeleteFunc(m.filtered, func(it listItem) bool {
		return transcript.HideFromSearch(it.conv, q) && !m.revealed[it.conv.SessionID]
	})
}

// liveGroup is a session's state, most urgent first: waiting on a menu or
// prompt, idle with a question in its last message, idle (done ones too),
// busy, then closed (not running in claude or codex). The list doesn't sort
// by it (sortList); it only says what state a session is in.
func (m model) liveGroup(c transcript.Conversation) int {
	switch {
	case !m.live[c.SessionID]:
		return 4
	case m.waitSignal(c) == waitPrompt:
		return 0
	case m.waitSignal(c) == waitAsked: // idle, its last message asks something
		return 1
	case m.chatStatus[c.SessionID].Status == "busy":
		return 3
	}
	return 2
}

// sortList orders the list by when each session started, newest first, so
// rows move only when a new session appears: a session's state, unread
// messages and PRs never reorder it (the title's colour shows the state, and
// Tab finds what needs you). Pinned ones go to the top, or, with an
// orchestrator, ahead of their siblings. While searching the list is one flat
// order with no trees or sections: running sessions first, then those named
// after the query, then the words as a phrase, then the rest, newest started
// within each, so a match is never held up or down by its family or a pin.
// It keeps the cursor on the same session. Update runs it after every
// message but those that only move the selection (movesOnly) and those that
// changed nothing (driftSig), which sort once a minute.
func (m *model) sortList() {
	m.sortMinute = frameNow().Unix() / 60 // a still message sorts again only in another minute (Update)
	m.sorts++
	keep := m.keepNext
	m.keepNext = ""
	if len(m.filtered)+len(m.foldedAway) == 0 {
		return
	}
	id := "" // every session is behind the list's own fold: none is selected
	if len(m.filtered) > 0 {
		id = m.filtered[min(m.cursor, len(m.filtered)-1)].conv.SessionID
	}
	if keep == "" {
		keep = id
	}
	m.keepShown, m.keptFor = keep, m.keptFor[:0]
	m.restoreFolded()
	searching := m.searching()
	pattern := patternFor(m.freeQuery())
	for i := range m.filtered { // once each: the comparisons below run n log n times
		it := &m.filtered[i]
		it.started = startedAt(it.conv)
		it.runningNow = false
		if searching {
			it.runningNow = m.runningNow(it.conv)
			// Its Claude Code name (--name, a ccs launch name) counts as
			// its name too, when it differs from the title.
			switch name := m.chatStatus[it.conv.SessionID].Name; {
			case pattern == nil:
			case pattern.exact(name):
				it.rank = transcript.RankExact
			case it.rank > 0 && pattern.named(name):
				it.rank = 0
			}
		}
	}
	sortItems(m.filtered, func(a, b *listItem) bool {
		if ax, bx := a.rank == transcript.RankExact, b.rank == transcript.RankExact; searching && ax != bx {
			return ax // the session named exactly that
		}
		if searching && a.runningNow != b.runningNow { // one flat order: running, then name hits, then the rest
			return a.runningNow
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.started != b.started {
			return a.started > b.started
		}
		return a.conv.SessionID < b.conv.SessionID
	})
	m.nestFamilies()
	// Sections (the orchestrator's tree, or pinned then the rest), stable, so
	// each keeps the order above.
	sortItems(m.filtered, func(a, b *listItem) bool { return a.familyState < b.familyState })
	m.foldTop()
	if i := m.selectAfterSort(id); i >= 0 {
		m.cursor = i
	}
	m.cursor = max(0, min(m.cursor, len(m.filtered)-1))
}

// selectAfterSort is where the cursor goes after a sort that started on
// session id: its row, else, when a fold took it away (its cooldown passed
// while selected), the row of the fold's owner, the parent whose closed line
// it went behind, or that parent's own fold's owner, and so on up. -1 when
// none is listed: the cursor then stays at its place, on a neighbour.
func (m *model) selectAfterSort(id string) int {
	for range len(m.foldOf) + 1 { // each step goes up a fold; the bound guards a cycle
		if i := slices.IndexFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id }); i >= 0 {
			return i
		}
		owner, ok := m.foldOf[id]
		if !ok || owner == topFoldID {
			return -1
		}
		id = owner
	}
	return -1
}

// restoreFolded puts the sessions the last sort folded away (m.foldedAway)
// back into m.filtered, as they are now in m.items, to be nested and counted
// again. Each is found through m.byID (itemAt, rebuilt at most once here),
// never a scan of every item, and foldTrees and foldTop take them out in
// place, so m.filtered's array still has room for them: a sort appends
// without copying the list. A live tick that brings one back itself drops
// it from m.foldedAway (applyLive), so none is listed twice. The append
// order doesn't matter: sortList's first sort is total (session id last).
func (m *model) restoreFolded() {
	rebuilt := false
	for _, id := range m.foldedAway {
		i, ok := m.byID[id]
		if !ok || i >= len(m.items) || m.items[i].conv.SessionID != id {
			if rebuilt {
				continue // gone from the list
			}
			rebuilt = true
			if i, ok = m.itemAt(id); !ok {
				continue
			}
		}
		m.filtered = append(m.filtered, m.items[i])
	}
	m.foldedAway = nil
}

// sortItems stable-sorts items by less through an index, so a comparison
// never copies a listItem (each holds a whole transcript.Conversation).
func sortItems(items []listItem, less func(a, b *listItem) bool) {
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return less(&items[idx[i]], &items[idx[j]]) })
	permute(items, idx)
}

// permute reorders items so items[i] becomes the old items[idx[i]], in place,
// cycle by cycle, rather than through a second whole list; idx is used up.
func permute(items []listItem, idx []int) {
	for i := range idx {
		if idx[i] < 0 || idx[i] == i {
			continue
		}
		tmp := items[i]
		j := i
		for idx[j] != i {
			k := idx[j]
			items[j] = items[k]
			idx[j] = -1
			j = k
		}
		items[j] = tmp
		idx[j] = -1
	}
}

// step moves the cursor by one session (dir -1 up, 1 down); false at either end.
func (m *model) step(dir int) bool {
	if i := m.cursor + dir; i >= 0 && i < len(m.filtered) {
		m.cursor = i
		return true
	}
	return false
}

// nestFamilies puts each shown spawned session right under the shown session
// that started it (depth 1, its own children depth 2…). A family sits where
// its first member was in the sorted list: its newest-started session's place.
//
// With the orchestrator (m.orchID) listed, every other session with no parent
// of its own is drawn under it too, its own tree with it: one tree, with no
// section, list or closed fold below it, whatever is pinned. A pinned session
// stays under its parent there, first among its siblings (pinsFirst). That
// is only how the list is drawn. No parent is recorded, and nothing that acts
// on a session's parent or children (launchParents, launchKids: resuming a
// closed parent, handovers, children's PRs and todos, ccs watch's closing of
// finished sessions) sees it.
func (m *model) nestFamilies() {
	n := len(m.filtered)
	m.foldOf = map[string]string{}
	at := make(map[string]int, n)
	for i, it := range m.filtered {
		at[it.conv.SessionID] = i
	}
	parent := make([]int, n)
	kids := map[int][]int{}
	launched := m.launchParents()
	orch := make([]bool, n) // started others through ccs launch: an orchestrator
	flat := m.searching()   // a search lists every match on its own, in sortList's order
	top := -1               // the orchestrator's row, when it's listed: never anyone's child
	if i, ok := at[m.orchID]; ok && m.orchID != "" && !flat {
		top = i
	}
	for i, it := range m.filtered {
		parent[i] = -1
		if flat || i == top || top < 0 && m.pinIndex(it.conv.SessionID) >= 0 { // with no orchestrator, a pinned session heads its own family, in the pinned section
			continue
		}
		if p, ok := at[launched[it.conv.SessionID]]; ok && p != i {
			parent[i] = p
			kids[p] = append(kids[p], i)
			orch[p] = true
			continue
		}
		if _, bg := m.bg[it.conv.SessionID]; it.conv.Spawned || bg {
			if p, ok := at[m.shownAncestor(m.spawnParent(it.conv), at, launched)]; ok && p != i {
				parent[i] = p
				kids[p] = append(kids[p], i)
			}
			continue
		}
		if p := codexLauncher(m.filtered, i); p >= 0 {
			parent[i] = p
			kids[p] = append(kids[p], i)
			orch[p] = true
		}
	}
	if top >= 0 {
		drawUnder(top, parent, kids)
		m.pinsFirst(parent, kids, at)
	}
	// A nested session, launched or spawned, is closed when nothing in its
	// tree runs; it waits behind its parent's "N closed" line. A pinned one
	// never does, nor do the sessions above it. A search shows everything
	// where it is.
	closed := make([]bool, n)
	if !m.searching() {
		pinned := map[string]bool{}
		if m.marks != nil {
			for _, id := range m.marks.Pinned {
				pinned[id] = true
			}
		}
		alive := make([]int8, n) // 0 unknown, 1 alive, 2 not
		var isAlive func(i, d int) bool
		isAlive = func(i, d int) bool {
			if alive[i] == 0 {
				alive[i] = 2
				if c := m.filtered[i].conv; m.running(c) || pinned[c.SessionID] {
					alive[i] = 1
				}
				for _, k := range kids[i] {
					if d < n && isAlive(k, d+1) {
						alive[i] = 1
					}
				}
			}
			return alive[i] == 1
		}
		for i := range m.filtered {
			// Launched or spawned (a codex subagent under the session that
			// ran it, say): either kind waits behind the line when closed.
			if parent[i] >= 0 {
				closed[i] = !isAlive(i, 0)
			}
		}
	}
	for i := range m.filtered { // a nested session that just closed: shown a while, marked
		c := m.filtered[i].conv
		m.filtered[i].cooling = parent[i] >= 0 && !m.live[c.SessionID] && !codexSubagentBusy(c) && !m.subagentAliveRow(c) && m.stillCooling(c)
	}
	order := make([]int, 0, n) // the new list, as indexes into m.filtered
	seen := make([]bool, n)
	var walk func(i, depth int, guides string, last bool, in *closedLine, fd int)
	walk = func(i, depth int, guides string, last bool, in *closedLine, fd int) {
		if seen[i] {
			return
		}
		seen[i] = true
		it := &m.filtered[i]
		it.depth, it.guides, it.lastKid = depth, guides, last
		it.closedKids, it.hideClosed, it.linesAfter, it.fold, it.foldDepth = 0, false, nil, in, fd
		order = append(order, i)
		below := guides // the guides its children draw: │ under it while siblings follow it
		if depth > 0 {
			below += map[bool]string{true: "  ", false: "│ "}[last]
		}
		var todo []int
		for _, k := range kids[i] {
			if !seen[k] {
				todo = append(todo, k)
			}
		}
		var open, shut []int
		for _, k := range todo {
			if closed[k] {
				shut = append(shut, k)
			} else {
				open = append(open, k)
			}
		}
		// The live sessions come first. Then a "N closed" line ends the branch
		// (└), naming the parent's closed sessions and the key that shows or
		// hides them (^X C). Hidden, they wait behind it. Shown, they nest
		// under it as if it were their parent, so they never read as the
		// children of the live session above them; their depth stays their
		// parent's plus one, so Esc goes to the parent, never the line.
		showing := m.showingClosed(it.conv.SessionID)
		for j, k := range open {
			walk(k, depth+1, below, j == len(open)-1 && len(shut) == 0, in, fd)
		}
		it.closedKids = len(shut)
		if len(shut) == 0 {
			return
		}
		line := &closedLine{guides: below, n: len(shut), open: showing, id: it.conv.SessionID, name: foldName(it.conv), in: in}
		if showing {
			line.shown = m.foldShownCount(it.conv.SessionID, len(shut))
		}
		at := order[len(order)-1]
		m.filtered[at].linesAfter = append(m.filtered[at].linesAfter, *line)
		from := len(order)
		inner := below + "  " // under the line's ▸ or ▾, as a child's connector sits under its parent's glyph
		if !showing {
			for j, k := range shut {
				walk(k, depth+1, inner, j == len(shut)-1, line, fd+1)
			}
			for _, k := range order[from:] {
				m.filtered[k].hideClosed = true
				m.foldOf[m.filtered[k].conv.SessionID] = it.conv.SessionID // an outer fold's walk writes after
			}
			return
		}
		// Open: only the first line.shown are listed; the rest wait until the
		// last of those scrolls into view (revealFolds).
		cut := -1
		for j, k := range shut {
			walk(k, depth+1, inner, j == line.shown-1, line, fd+1)
			if j == line.shown-1 {
				cut = len(order)
			}
		}
		if cut >= 0 {
			for _, k := range order[cut:] {
				m.filtered[k].hideClosed = true
				m.foldOf[m.filtered[k].conv.SessionID] = it.conv.SessionID
			}
		}
	}
	for i := range m.filtered {
		r := i
		for d := 0; parent[r] >= 0 && d < n; d++ { // up to its top session (d guards a cycle)
			r = parent[r]
		}
		walk(r, 0, "", true, nil, 0)
		walk(i, 0, "", true, nil, 0) // only reached by a cycle
	}
	isOrch := make([]bool, len(order)) // orch, in the new order
	for at, i := range order {
		isOrch[at] = orch[i]
	}
	permute(m.filtered, order)
	out := m.filtered
	for start := 0; start < len(out); { // families are contiguous, each from its depth-0 session
		end := start + 1
		for end < len(out) && out[end].depth > 0 {
			end++
		}
		isTop := !flat && m.orchID != "" && out[start].conv.SessionID == m.orchID
		tree := isTop || slices.Contains(isOrch[start:end], true)
		if tree { // each session's tree below it: how many, and what needs a look
			for i := end - 1; i >= start; i-- {
				out[i].kids = 0
				for j := i + 1; j < end && out[j].depth > out[i].depth; j++ {
					out[i].kids++
				}
			}
		}
		state := restSec // no sections while searching: pins and the orchestrator don't move a match
		if !flat {
			if pin := m.familyPin(out[start:end]); pin >= 0 { // above every state, in pin order
				state = pin - len(m.marks.Pinned)
			}
		}
		if isTop {
			state = orchFamily // above the pins too
		}
		for i := start; i < end; i++ {
			out[i].familyState, out[i].tree = state, tree
		}
		start = end
	}
	m.foldTrees()
}

// drawUnder makes every session with no parent, and so its whole tree, a
// child of the one at top in nestFamilies' parent and kids, in the list's
// order among top's own children.
func drawUnder(top int, parent []int, kids map[int][]int) {
	root := func(i int) int {
		for d := 0; parent[i] >= 0 && d < len(parent); d++ { // d guards a cycle
			i = parent[i]
		}
		return i
	}
	for i := range parent {
		// A cycle has no parentless session: the one its walk stops at goes
		// under top, which ends it.
		if r := root(i); r != top {
			parent[r] = top
			kids[top] = append(kids[top], r)
		}
	}
	slices.Sort(kids[top]) // indexes into m.filtered, so the list's order
}

// pinsFirst puts each pinned session before its siblings that aren't, in pin
// order, in nestFamilies' kids.
func (m *model) pinsFirst(parent []int, kids map[int][]int, at map[string]int) {
	if m.marks == nil {
		return
	}
	for _, id := range slices.Backward(m.marks.Pinned) { // each to the front, the first pin last
		i, ok := at[id]
		if !ok || parent[i] < 0 {
			continue
		}
		k := kids[parent[i]]
		if j := slices.Index(k, i); j > 0 {
			copy(k[1:j+1], k[:j])
			k[0] = i
		}
	}
}

// foldTrees takes the sessions under each folded orchestrator out of
// m.filtered into m.foldedAway (sortList puts them back before the next
// sort), and counts them on its row. A search folds nothing, so every match
// shows.
func (m *model) foldTrees() {
	if m.searching() {
		return
	}
	kept := m.filtered[:0]
	shown := map[string]bool{} // the sessions kept so far: a line's owner always comes before it
	for i := range m.filtered {
		it := m.filtered[i]
		if it.hideClosed {
			m.foldedAway = append(m.foldedAway, it.conv.SessionID)
			// A shown ancestor's line attached to it (the closed line of a
			// fold after a hidden one) moves to the last row shown; a hidden
			// owner's goes with it.
			if k := len(kept) - 1; k >= 0 {
				for _, l := range it.linesAfter {
					if shown[l.id] {
						kept[k].linesAfter = append(kept[k].linesAfter, l)
					}
				}
			}
			continue
		}
		shown[it.conv.SessionID] = true
		kept = append(kept, it)
	}
	m.filtered = kept
}

// familyPin is the first pin place of a family's sessions, -1 if none is pinned.
func (m *model) familyPin(family []listItem) int {
	pin := -1
	for _, it := range family {
		if i := m.pinIndex(it.conv.SessionID); i >= 0 && (pin < 0 || i < pin) {
			pin = i
		}
	}
	return pin
}

// orchFamily is the orchestrator's familyState and orchestratorSec its
// section, one tree with no heading that holds every session; with no
// orchestrator listed, restSec is every session's but the pinned ones', the
// list itself, below them.
const (
	restSec         = 0
	orchFamily      = -1 << 30
	orchestratorSec = -2
)

// sectionOf is the section a familyState is listed in: pinned ones
// (negative, in pin order) share one, and the orchestrator has its own.
func sectionOf(state int) int {
	if state == orchFamily {
		return orchestratorSec
	}
	return max(state, -1)
}

// doneColour marks a session that finished since you last looked;
// waitColour one waiting on a menu or prompt, askedColour one whose last
// message asks something, stuckColour one that can't go on by itself.
const (
	doneColour  = "1;36"
	waitColour  = "38;5;201"
	askedColour = "38;5;213"
	stuckColour = "1;31"
)

// pinnedSection heads the pinned sessions, above the rest, when no
// orchestrator is listed.
var pinnedSection = struct{ name, colour string }{"pinned", "1;37"}

// spawnParent is the session whose claude -p started c, "" if none is known.
// Found once and kept; a miss is retried when the list grows.
func (m *model) spawnParent(c transcript.Conversation) string {
	if c.ParentID != "" { // a Codex subagent names its parent thread, a Claude one's row its session
		return c.ParentID
	}
	if c.Team != "" { // an agent-team teammate: its team's lead
		if p := teamLeadOf(c, m.items); p != "" {
			return p
		}
	}
	if p := sessions.ExecParentOf(c.SessionID); p != "" { // a one-shot run seen running under that session
		return p
	}
	if p := m.parents[c.SessionID]; p != "" {
		return p
	}
	if n, ok := m.noParent[c.SessionID]; ok && n == len(m.items) {
		return ""
	}
	if m.parents == nil {
		m.parents, m.noParent = map[string]string{}, map[string]int{}
	}
	p := findSpawnParent(c, m.items)
	if p == "" {
		m.noParent[c.SessionID] = len(m.items)
	} else {
		m.parents[c.SessionID] = p
	}
	return p
}

// closedCooldown is how long a nested session you haven't read stays in view
// after its last message once it isn't running, before it goes behind its
// parent's "▸ N closed" line: time to look back at what just finished. One
// you have read goes at once (stillCooling).
const closedCooldown = 30 * time.Minute

// justClosed: c's last message is within closedCooldown. Counted from the
// last message, which every transcript has, so it holds across a restart
// and for sessions that closed while ccs wasn't running.
func justClosed(c transcript.Conversation) bool {
	t, err := time.Parse(time.RFC3339, c.LastTimestamp)
	return err == nil && time.Since(t) < closedCooldown
}

// stillCooling: c stopped within closedCooldown (justClosed) and stays in
// view: you haven't read it yet (unseen), or it's selected or being read now.
// One you have read goes behind the closed line at once, but never from under
// the cursor: it goes once the selection leaves it, which is also when
// noteSeen marks it read. With no marks to tell, nothing counts as read.
func (m *model) stillCooling(c transcript.Conversation) bool {
	if !justClosed(c) {
		return false
	}
	if m.marks == nil || unseenIn(m.marks, c) {
		return true
	}
	if id := c.SessionID; id != "" && (id == m.keepShown || id == m.viewing) {
		if !slices.Contains(m.keptFor, id) {
			m.keptFor = append(m.keptFor, id)
		}
		return true
	}
	return false
}

// keptLeft: a session the last sort kept in view only for being selected or
// read (keptFor) is neither now, so a sort would put it behind its closed line.
func (m *model) keptLeft() bool {
	sel := m.selectedSession()
	return slices.ContainsFunc(m.keptFor, func(id string) bool { return id != sel && id != m.viewing })
}

// codexSubagentBusy: c is a Codex subagent written to within
// transcript.SubagentIdle. It has no process of its own (it runs inside its
// exec), so liveness can't say it's running.
func codexSubagentBusy(c transcript.Conversation) bool {
	if c.Kind != transcript.KindCodex || c.ParentID == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, c.LastTimestamp)
	// Past a day it isn't worth asking how much of it was asleep.
	return err == nil && time.Since(t) < 24*time.Hour && !state.AwakeFor(t, time.Now(), transcript.SubagentIdle)
}

// codexLauncher is, for a named Codex session with no recorded parent, the
// listed session whose transcript started it (`Launches`: open-tab.sh,
// ccs launch or claude --name naming it, or launch_session), the newest one
// that began before it; -1 if none. Codex has no SessionStart hook to
// record the parent when it starts, so this is how it gets one. Claude
// sessions get theirs from that hook, so a `ccs adopt --to none` stays put.
func codexLauncher(items []listItem, i int) int {
	c := items[i].conv
	if c.Kind != transcript.KindCodex || c.Title == "" {
		return -1
	}
	best := -1
	for j, it := range items {
		if j == i || !slices.Contains(it.conv.Launches, c.Title) || it.conv.FirstTimestamp > c.FirstTimestamp {
			continue
		}
		if best < 0 || it.conv.FirstTimestamp > items[best].conv.FirstTimestamp {
			best = j
		}
	}
	return best
}

// itemsKey says which m.items something was worked out from: equal keys mean
// the same rows. Everything that changes the rows makes a new slice or
// moves listGen or gen.
type itemsKey struct {
	first        *listItem
	n, list, gen int
}

func (m *model) itemsKey() itemsKey {
	k := itemsKey{n: len(m.items), list: m.listGen, gen: m.gen}
	if k.n > 0 {
		k.first = &m.items[0]
	}
	return k
}

// itemAt is id's index in m.items, through m.byID, rebuilt when an entry
// is stale, or missing and the list has changed since: a live session that
// isn't listed would otherwise rebuild it on every look.
func (m *model) itemAt(id string) (int, bool) {
	if i, ok := m.byID[id]; ok && i < len(m.items) && m.items[i].conv.SessionID == id {
		return i, true
	} else if key := m.itemsKey(); !ok && m.byID != nil && m.byIDFor == key {
		return 0, false
	} else {
		m.byIDFor = key
	}
	m.byID = make(map[string]int, len(m.items))
	for i := range m.items {
		m.byID[m.items[i].conv.SessionID] = i
	}
	i, ok := m.byID[id]
	return i, ok
}

// shownAncestor is id, or when id isn't shown (a headless codex exec whose
// subagents are listed, say), the nearest session above it that is: its
// launch parent or the session that spawned it, a few levels up at most.
// So a spawned session nests under what's on screen instead of going flat.
func (m *model) shownAncestor(id string, at map[string]int, launched map[string]string) string {
	if _, ok := at[id]; ok || id == "" {
		return id
	}
	for range 5 {
		i, ok := m.itemAt(id)
		if !ok {
			return ""
		}
		next := launched[id]
		if next == "" {
			next = m.spawnParent(m.items[i].conv)
		}
		if next == "" || next == id {
			return ""
		}
		if _, ok := at[next]; ok {
			return next
		}
		id = next
	}
	return ""
}

// teamLeadOf is the lead session of teammate c's team: the team's config
// names it (leadSessionId), else, the config gone, the listed session whose
// id starts as the team's name says ("session-f3356504"). Never c itself.
func teamLeadOf(c transcript.Conversation, items []listItem) string {
	if p := transcript.TeamLead(c.Team); p != "" && p != c.SessionID {
		return p
	}
	prefix := transcript.TeamSessionPrefix(c.Team)
	if prefix == "" {
		return ""
	}
	for _, it := range items {
		if id := it.conv.SessionID; id != c.SessionID && strings.HasPrefix(id, prefix) {
			return id
		}
	}
	return ""
}

// findSpawnParent finds the session that ran a claude -p holding c's first
// prompt within ten minutes before c began (two for a short prompt); Claude
// Code records no parent.
// ponytail: matched on the prompt's start, so two sessions sending the same
// prompt at the same moment can't be told apart.
func findSpawnParent(c transcript.Conversation, items []listItem) string {
	first := ""
	for _, msg := range c.Messages {
		if msg.Role == "user" {
			first = transcript.SpawnText(agyPrompt(c, msg.Text))
			break
		}
	}
	if first == "" {
		return ""
	}
	window := 10 * time.Minute
	if len(first) < 20 { // a short prompt ("reply ok") is common: only trust it close in time
		window = 2 * time.Minute
	}
	first = first[:min(len(first), 60)]
	start, err := time.Parse(time.RFC3339, c.FirstTimestamp)
	if err != nil {
		return ""
	}
	best, bestGap := "", window
	for _, it := range items {
		if it.conv.SessionID == c.SessionID {
			continue
		}
		for _, s := range it.conv.Spawns {
			t, err := time.Parse(time.RFC3339, s.Ts)
			if gap := start.Sub(t); err == nil && gap > -time.Minute && gap < bestGap && strings.Contains(s.Text, first) {
				best, bestGap = it.conv.SessionID, max(gap, -gap)
			}
		}
	}
	if best == "" && c.Kind == transcript.KindCodex && c.CodexExec {
		best = runStarter(start, c.SessionID, items, transcript.StartsCodex, codexStartWindow)
	}
	if best == "" && c.Kind == transcript.KindAgy && c.AgyPrint {
		best = runStarter(start, c.SessionID, items, transcript.StartsAgyPrint, agyStartWindow)
	}
	return best
}

// agyPrompt is text, c's first prompt, as the command that started it gave
// it: agy -p --mode plan puts "/plan " before the prompt it records.
func agyPrompt(c transcript.Conversation, text string) string {
	if c.Kind != transcript.KindAgy {
		return text
	}
	for _, mode := range []string{"/plan ", "/auto ", "/accept-edits "} {
		if rest, ok := strings.CutPrefix(text, mode); ok {
			return rest
		}
	}
	return text
}

// codexStartWindow is how long before a codex exec run began the command
// that started it may be: a few seconds in practice.
const codexStartWindow = time.Minute

// agyStartWindow is codexStartWindow for agy -p, which signs in and starts
// its language server before it records the prompt: 5 to 20 seconds measured.
const agyStartWindow = 2 * time.Minute

// runStarter finds the session that started a codex exec or agy -p run when
// its prompt isn't on the command line (codex-delegate's codex-run.sh -f
// prompt.md, agy -p "$(cat brief.md)"): the one whose Bash call, its own or
// a subagent's, started one (starts) closest before the run began, within
// window. Only sessions active then are read, so a run doesn't open every
// session's subagents.
// ponytail: two sessions starting a run in the same moment can't be told
// apart; the closer call wins.
func runStarter(start time.Time, self string, items []listItem, starts func(string) bool, window time.Duration) string {
	best, bestGap := "", window
	for _, it := range items {
		c := it.conv
		if c.SessionID == self || c.Kind == transcript.KindCodex {
			continue
		}
		first, err1 := time.Parse(time.RFC3339, c.FirstTimestamp)
		last, err2 := time.Parse(time.RFC3339, c.LastTimestamp)
		if err1 != nil || err2 != nil || first.After(start) || last.Before(start.Add(-window)) {
			continue
		}
		for _, s := range append(slices.Clone(c.Spawns), transcript.SubagentSpawns(c)...) {
			t, err := time.Parse(time.RFC3339, s.Ts)
			if gap := start.Sub(t); err == nil && starts(s.Text) && gap > -5*time.Second && gap < bestGap {
				best, bestGap = c.SessionID, max(gap, -gap)
			}
		}
	}
	return best
}

func (m model) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.reload != nil {
		if !m.away.startAt.IsZero() && !m.away.restart { // started by hand: that's you, back (startAway)
			cmds = append(cmds, m.awayClaimCmd())
		}
		cmds = append(cmds, m.savedBoardCmd(), transcript.RefreshTick(), liveTick(), waitReceipt, reopenCheckCmd, orchestratorProbe, checkReorgRun)
		if m.restPending > 0 {
			cmds = append(cmds, loadRestCmd(0))
		}
	}
	if m.checkLatest != nil {
		cmds = append(cmds, m.checkUpdateCmd(checkChain))
	}
	if m.outArmed { // set by Main, which can't start it
		cmds = append(cmds, outdatedTick())
	}
	if m.allowanceEnabled {
		cmds = append(cmds, m.allowanceCmd())
	}
	if m.updatedFrom != "" && m.fetchNotes != nil { // what changed since the version it updated from
		from := m.updatedFrom
		cmds = append(cmds, func() tea.Msg {
			lines, err := selfupdate.ReleaseChangelog(from, "v"+state.Version)
			if err != nil {
				state.LogUpdate("changelog %s..%s: %v", from, state.Version, err)
			}
			return updatedChangelogMsg{lines}
		})
	}
	if m.fetchNotes != nil { // in the background, so Ctrl+L opens instantly
		cmds = append(cmds, m.notesCmd())
	}
	return tea.Batch(cmds...)
}

// Update runs update, then keeps the message box in step with the selection:
// it holds the selected session's draft, focus only stays in it while the
// selected session is live, and the fast refresh runs only while a live
// session is selected.
func (m model) Update(msg tea.Msg) (nextModel tea.Model, nextCmd tea.Cmd) {
	if m.prScr != nil && m.prTab == partActions {
		if owner := m.actionOwner(); owner != nil {
			defer func() {
				next, ok := nextModel.(model)
				if !ok || next.actionOwner() == owner {
					return
				}
				if owner.cancel != nil {
					owner.cancel()
				}
				owner.busy = false
				owner.generation++
				owner.suspended = true
			}()
		}
	}
	if m.refreshFilteredBoard(msg) {
		return m, nil
	}
	switch w := msg.(type) {
	case webViewing:
		return m.noteViewing(w)
	case webSnapReq: // the web UI asking what to draw: it changes nothing
		w.reply <- m.webSnapshot(w)
		return m, nil
	case webKeyMsg: // a key pressed on the web UI is that key, pressed here
		if webGaveUp(w.ctx) {
			return m, nil
		}
		if suffix := m.reviewSuffix(w.size.pane, w.size.rows); suffix != "" && w.after != "draft" {
			var ok bool
			w.focus, ok = strings.CutSuffix(w.focus, suffix)
			if !ok || w.size.rows <= 0 || w.size.pane <= 0 || w.focus == "" {
				if w.done != nil {
					w.done <- false
				}
				return m, nil
			}
		}
		if w.mouse != nil {
			n, ok := m.webHeldMouse(w)
			if w.done != nil {
				w.done <- ok
			}
			return n, nil
		}
		if w.after == "top" {
			// A title click must never type into a draft or clear a query.
			ok := m.prScr == nil && !m.popupOpen() && !m.prompting() && !m.chording() && !m.resizing && w.focus == m.webListFocus()
			if ok {
				switch {
				case w.key.Type == tea.KeyEsc:
					m.chatFocus, m.heldFocus = false, false
				case w.key.String() == "?" && m.textInput.Value() == "":
					m.helpOpen, m.helpScroll = true, 0
				case w.key.Type == tea.KeyCtrlY && m.textInput.Value() == "":
					m.toggleNeeds()
				default:
					ok = false
				}
			}
			if w.done != nil {
				w.done <- ok
			}
			if ok {
				m.viewGen++
			}
			return m, nil
		}
		if w.after == "draft" {
			ok := w.key.Type == tea.KeyEsc && w.focus != "" && w.focus == m.webFocus() && m.questionWaiting() && m.takesImages()
			if w.done != nil {
				w.done <- ok
			}
			if ok {
				m.revealQuestion()
				m.showMenu(m.heldShown())
				m.viewGen++
			}
			return m, nil
		}
		if n, cmd, handled := m.updateWeb(w); handled {
			if w.done != nil {
				k := w.key.String()
				w.done <- w.focus == "" && (k == "esc" || k == "ctrl+g" || k == "ctrl+y")
			}
			return n, cmd
		}
		// A browser submits text only through /send with a checked base.
		// A plain Enter from the page can open an empty box's tab, but
		// must never run a draft left here by a delayed or refused save.
		if w.key.Type == tea.KeyEnter && m.chatFocus && m.takesImages() && !m.boxHidden() && strings.TrimSpace(m.chatInput.Value()) != "" {
			if w.done != nil {
				w.done <- false
			}
			return m, nil
		}
		beforeFocus := ""
		if m.prScr != nil {
			beforeFocus = m.webFocus()
		} else if m.hasWebForm() {
			beforeFocus = m.webListFocus()
		}
		opening := m.prScr != nil && m.prScr.review == nil && !m.prScr.filtering
		// A long prompt can fit on the terminal and need pages in the
		// browser. Use the width webSessionSnap drew while reading its key.
		after, cmd := m.asPage(w.size, func(m model) (tea.Model, tea.Cmd) {
			cols, height := m.paneCols, m.height
			if w.size.pane > 0 && (m.heldKeysActive() || m.runShown() || m.webReview() != nil) {
				m.paneCols = w.size.pane
				if w.size.rows > 0 {
					m.height = w.size.rows
				}
			}
			defer m.pageReview()()
			m.fromPage = true
			res, cmd := m.Update(w.key)
			after := res.(model)
			after.paneCols, after.height = cols, height
			return after, cmd
		})
		after.fromPage = false
		if after.quitting && after.restart == "" { // Enter with nothing listed, say: it would take the page with it
			if w.done != nil {
				w.done <- false
			}
			m.errorMsg = webQuitNote
			m.viewGen++
			return m, nil
		}
		if w.done != nil {
			w.done <- true
		}
		after.noteWebTyping(w, beforeFocus, opening)
		return after, cmd
	case webScrollMsg:
		if !w.inner {
			return m.webScreenUpdate(w)
		}
	case webClickMsg:
		return m.webScreenUpdate(w)
	}
	quiet := m.quietTick(msg)
	// A frequent message that may change nothing: if it didn't (driftSig),
	// the frame, the order and the header's counts stay as they were.
	check := quiet || stillCandidate(msg)
	var before uint64
	if check {
		before = m.driftSig()
	}
	switch v := msg.(type) {
	case tea.KeyMsg:
		m.dismissBrief(m.timedBrief())
	case briefExpired:
		if v != m.brief.generation || m.briefPaused() || m.brief.note.text == "" {
			return m, nil
		}
		if b := m.timedBrief(); b == m.brief.note {
			m.dismissBrief(b)
		}
	}
	wasIdle := m.idle()
	selBefore, queryBefore := m.selectedSession(), m.textInput.Value()
	res, cmd := m.update(msg)
	n := res.(model)
	if save := n.backSaveCmd(); save != nil {
		cmd = tea.Batch(cmd, save)
	}
	if _, isKey := msg.(tea.KeyMsg); isKey && n.listFree && (n.selectedSession() != selBefore || n.textInput.Value() != queryBefore) {
		n.listFree = false // a key moved the selection or the search: show the selection again
	}
	if n.textInput.Value() == queryBefore && n.searchPending && (n.selectedSession() != selBefore || n.listFree || n.chatFocus) {
		switch msg.(type) {
		case tea.KeyMsg, tea.MouseMsg:
			n.searchPending = false
		}
	}
	n.noteUserPick(msg, selBefore)
	if wake := n.wakeIfUsed(msg, wasIdle); wake != nil {
		cmd = tea.Batch(cmd, wake)
	}
	if use := n.noteAwayUse(msg); use != nil {
		cmd = tea.Batch(cmd, use)
	}
	n.openReadyReorg()
	if away := n.awayStep(); away != nil { // the while-you-were-away summary, once there's a moment for it
		cmd = tea.Batch(cmd, away)
	}
	n.dropSlashRefusals()
	if bang := n.drainBangs(); bang != nil { // a queued !cmd whose menu has cleared
		cmd = tea.Batch(cmd, bang)
	}
	still := check && n.driftSig() == before
	// The order also moves with the time (a closed session's
	// cooldown passes), so a still message sorts once a minute.
	minute := frameNow().Unix() / 60
	sorted := false
	if !movesOnly(msg) && (!still || minute != n.sortMinute) {
		if n.textInput.Value() == queryBefore { // a new query was just filtered in full
			n.refilterState() // a filter on state (is:busy) follows the sessions
		}
		n.sortList()
		sorted = true
	}
	// A delayed scan can supply a better match. Once it lands, ordinary
	// refreshes keep the selected session as usual.
	if n.searchPending && (m.restPending > 0 && n.restPending == 0 ||
		!m.refreshStarted.IsZero() && n.refreshStarted.IsZero() ||
		len(m.filtered) == 0 && len(n.filtered) > 0) {
		n.firstSearchResult()
	}
	n.selectNew()
	n.dropKept()
	if n.needs != nil && (!still || minute != n.needs.minute) {
		n.needs.minute = minute
		n.syncNeeds()
	}
	// The filter matches live status and title as well as the board rows.
	if n.prScr != nil && n.prsGen != m.prsGen && n.prScr.filter.Value() != "" {
		n.followBoard(false)
	}
	if settle := n.noteSelection(); settle != nil {
		cmd = tea.Batch(cmd, settle)
	}
	// Done sorts with idle, so reading one moves nothing, except a closed one
	// just read, which goes behind its closed line.
	if folds := n.noteSeen(); folds || n.keptLeft() {
		// The selection left a read closed session the last sort kept in
		// view only for it (or noteSeen has just marked it read): it goes
		// behind its closed line now, not at the next sort.
		n.sortList()
	}
	n.syncChatDraft()
	if done, ok := msg.(borrowDoneMsg); ok {
		n.applyBorrow(done)
	}
	_, live := msg.(liveMsg)
	if b := n.syncBorrow(live && n.realPane); b != nil { // the live tick asks again: a pane may have closed
		cmd = tea.Batch(cmd, b)
	}
	n.syncOutdated()
	if n.chatFocus && (!n.selectedLive() || n.boxHidden() || n.listOnly()) {
		n.chatFocus = false
		if n.needs == nil && n.boxHidden() && !n.listOnly() {
			n.boxTakenAt = heldNow()
		}
	}
	if n.listOnly() { // no menu drawn: the session's own pane has it
		n.heldFocus = false
	}
	if _, _, held := n.selectedHeld(); n.heldFocus && !held {
		n.heldFocus, n.heldAutoAt = false, time.Time{}
	}
	n.keepChatAfterAnswer()
	n.syncSession()
	n.autoSelect()
	n.syncLanded()
	n.checkPaste()
	if n.prScr != nil && n.prScr.settle != nil { // the mouse, or ccs itself, moved the selection
		cmd = tea.Batch(cmd, n.prScr.settle)
		n.prScr.settle = nil
	}
	if n.needs == nil { // its rows select sessions, but going through them isn't going through the list
		n.noteHistory(msg, n.textInput.Value() != queryBefore)
	}
	if n.needs == nil && (!still || n.cursor != m.cursor) {
		n.noteListTop()
		n.revealFolds()
	}
	// A search being typed has the keys (heldKeysActive), and clearing it
	// leaves them with the list. An Enter that cleared it to go into a
	// permission prompt goes in behind the guard (heldGuard).
	if n.textInput.Value() != "" {
		h, _, drawn := n.heldOnPane() // covered by a popup or not: closing it gives the keys back
		if !drawn || n.textInput.Value() != queryBefore || n.selectedSession() != selBefore || n.searchQuestion != h.ID {
			n.heldFocus = false
		}
	} else if queryBefore != "" {
		if n.heldFocus {
			n.heldAutoAt = heldNow()
		}
	}
	if !n.heldFocus || n.textInput.Value() == "" {
		n.searchQuestion = ""
	}
	// A different popup can take every key while the offer waits.
	// Count its grace from the first frame where it can be seen.
	if n.orchOffer != nil {
		if !n.offerShown() {
			n.orchSince = time.Time{}
		} else if n.orchSince.IsZero() {
			n.orchSince = time.Now()
		}
	}
	n.showMenu(n.heldShown())
	n.noteReview()
	n.notePreview()
	n.seekHit()
	if n.sel.stale(n) {
		n.sel = previewSel{}
	}
	n.paneAt = heldNow()                                  // the pane's clock for this frame (paneNow)
	changed := !still || sorted || n.driftSig() != before // Update's own steps since may have changed something
	if changed || !n.hdr.valid || n.hdrMinute != minute {
		n.noteHeader()
		n.hdrMinute = minute
	}
	if changed {
		n.viewGen++
	}
	if build := n.previewBuildCmd(); build != nil { // a big preview is drawn in the background
		cmd = tea.Batch(cmd, build)
	}
	if _, saved := msg.(savedBoardMsg); !saved {
		if pr := n.prCmd(); pr != nil {
			cmd = tea.Batch(cmd, pr)
		}
	}
	if changed {
		if timer := n.syncBrief(frameNow()); timer != nil {
			cmd = tea.Batch(cmd, timer)
		}
	}
	if hd := n.drawBorrowHeader(); hd != nil {
		cmd = tea.Batch(cmd, hd)
	}
	if tick := n.ensureChatTick(); tick != nil {
		return n, tea.Batch(cmd, tick)
	}
	return n, cmd
}

// quietTick reports a fast-tick message that changes nothing: the tick
// itself, which only starts the read, and a read that found no new lines and
// the same status. Eight of them a second arrive while a live session is
// selected, so Update skips the sort and the header's counts for them.
func (m model) quietTick(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case chatTickMsg:
		return true
	case chatTickResult:
		if msg.conv != nil {
			return false
		}
		if msg.stat.Status == "" {
			return true // setStat ignores it
		}
		prev, ok := m.chatStatus[msg.id]
		return ok && sameStat(prev, msg.stat)
	}
	return false
}

// sameStat: a and b say the same about a session.
func sameStat(a, b sessions.SessionStat) bool {
	return a.Status == b.Status && a.WaitingFor == b.WaitingFor && a.Since.Equal(b.Since) &&
		a.Name == b.Name && a.Cwd == b.Cwd && a.Remote == b.Remote
}

// movesOnly reports a message that can only move the selection or scroll:
// the mouse and the arrow and page keys. Nothing it does changes the list's
// order (pinning and the like sort themselves), so Update skips the sort, which
// a wheel's burst of events would otherwise run dozens of times a second.
func movesOnly(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case tea.MouseMsg, previewSettledMsg, prSettledMsg:
		return true
	case tea.KeyMsg:
		switch msg.String() {
		case "up", "down", "pgup", "pgdown", "shift+up", "shift+down", "ctrl+p", "ctrl+n":
			return true
		}
	}
	return false
}

func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Complete on the UI goroutine, even on failure or an interrupted
	// close. Any follow-up command claims its own place.
	switch msg.(type) {
	case launchDoneMsg, closeDoneMsg, graceDoneMsg, stopDoneMsg, cloudDismissedMsg, turnDoneMsg, heldDoneMsg, prTellMsg:
		m.sessionJobs = max(0, m.sessionJobs-1)
	}
	if n, cmd, ok := m.updateWeb(msg); ok {
		return n, cmd
	}
	switch msg := msg.(type) {
	case previewBuilt:
		m.applyPreviewBuilt(msg)
		return m, nil
	case tea.WindowSizeMsg:
		// The last column stays empty: a row reaching it wraps if the terminal
		// draws any character in it one cell wider than we measure (emoji
		// widths vary by terminal), which scrolls the screen and leaves stale rows.
		m.width = max(msg.Width-1, 1)
		m.height = msg.Height
		m.keepOldWidth()
		if m.reorgPlan != nil {
			m.scrollReorg(0)
		}
		// Calculate visible list height
		m.listHeight = m.height * 30 / 100
		if m.listHeight < 3 {
			m.listHeight = 3
		}
		// The inputs scroll their text during Update, so their width must be set here, not only on View's copy.
		m.chatInput.Width = chatInputWidth(m.paneWidth())
		// Clear so a shrink doesn't leave wider stale rows behind.
		return m, tea.ClearScreen

	case transcript.RefreshTickMsg:
		if !m.refreshStarted.IsZero() { // an early scan is running; keep the schedule
			return m, transcript.RefreshTick()
		}
		return m, m.startRefresh(false)

	case attachDoneMsg:
		m.resuming = false
		switch {
		case msg.err != nil:
			m.errorMsg = sessions.TabError(msg.err)
		case !msg.opened:
			m.errorMsg = "A background session opens in a new tmux window or iTerm tab: run claude attach " + msg.id
		}
		m.searchAfterOpen(msg.err == nil && msg.opened)
		return m, nil

	case launchDoneMsg:
		if msg.err != nil {
			m.errorMsg = "Couldn't start " + msg.name + ": " + msg.err.Error()
		} else if msg.l.Starting {
			m.note(fmt.Sprintf("%s is still starting on %s: its tab may be asking something", msg.name, msg.l.TTY))
		} else {
			m.note("Started " + msg.name)
		}
		if msg.err == nil && msg.l.Warning != "" { // the tree is too deep or wide: said, never refused
			_, over, _ := strings.Cut(msg.l.Warning, ": ")
			over, _, _ = strings.Cut(over, ". ") // one row: what is over, not what to do about it
			m.note(m.noteMsg + "; " + over)
		}
		return m, nil

	case setupDoneMsg:
		return m, m.applySetupDone(msg)
	case previewMsg:
		m.applyPreview(msg)
		return m, nil
	case serveStatusMsg, serveDoneMsg:
		return m, m.applyServe(msg)

	case graceDoneMsg:
		return m, m.applyClosed(msg)

	case closeDoneMsg:
		if msg.err != nil {
			m.errorMsg = msg.err.Error()
		} else {
			m.note(plainResult(msg.text))
		}
		return m, nil

	case stopDoneMsg:
		if msg.err != nil {
			m.failUndoable(msg.undo)
			m.errorMsg = "Couldn't stop " + msg.name + ": " + msg.err.Error()
			return m, nil
		}
		m.agentsSoon = true // its state, without waiting a minute
		return m, m.closed(msg.undo, "stopped "+msg.name, "stopped "+msg.name, msg.conv)

	case resumeDoneMsg:
		m.resuming = false
		switch {
		case msg.err != nil:
			m.errorMsg = sessions.TabError(msg.err)
		case msg.opened && !msg.fork:
			// Live before claude writes its session file. Copied, not mutated:
			// an in-flight live tick may be reading the old map.
			live := maps.Clone(m.live)
			if live == nil {
				live = make(map[string]bool)
			}
			live[msg.conv.SessionID] = true
			m.live = live
			m.opened[msg.conv.SessionID] = time.Now()
			m.applyParentResume(msg)
		case !msg.opened && m.updating:
			m.errorMsg = "Update in progress - resume again once it finishes"
		case !msg.opened && msg.fromPage:
			// Opened from the page, it would open in place of ccs (not in tmux or
			// iTerm), which serves the page.
			m.errorMsg = "ccs can only open it in place of itself here (not in tmux or iTerm): press Enter in ccs's own terminal"
		case !msg.opened:
			conv := msg.conv
			m.selected, m.fork, m.quitting = &conv, msg.fork, true
			return m, tea.Quit
		}
		m.searchAfterOpen(msg.err == nil && msg.opened)
		return m, nil

	case reorgInterruptedMsg:
		m.note(msg.text)
		return m, nil

	case reorgPlannedMsg:
		m.reorgBusy = ""
		if msg.err != nil {
			m.errorMsg = "reorg: " + msg.err.Error()
		} else if msg.p.moves() == 0 {
			m.note(fmt.Sprintf("reorg: nothing to move (%d suggestions left out)", len(msg.p.dropped)))
		} else {
			m.reorgReady = &msg.p // opens once typing pauses (openReadyReorg)
			m.note("reorg: plan ready; it opens when you stop typing")
		}
		return m, nil

	case reorgDoneMsg:
		m.reorgBusy = ""
		m.launchLoaded = false // the new parents
		m.sortList()
		if msg.err != nil {
			m.errorMsg = "reorg: " + msg.err.Error()
		} else {
			m.note("reorg: " + msg.res.String())
		}
		return m, nil

	case orchestratorOfferMsg:
		if !msg.opened && (m.orchBusy || m.orchOffer != nil || loadOrchestrator().Offered) {
			return m, nil // answered, or ^T O got there, while the check ran
		}
		m.orchBusy = false
		m.orchOffer, m.orchAsked, m.orchSince = &msg.plan, msg.opened, time.Now()
		return m, nil

	case awayClaimedMsg:
		m.applyAwayClaimed(msg)
		return m, nil

	case tabsOrderedMsg:
		m.orderingTabs = false
		switch {
		case msg.err != nil:
			m.errorMsg = "^T J: " + msg.err.Error()
		case msg.moved == 0:
			m.note("Tabs are already in list order")
		default:
			m.note(fmt.Sprintf("Put %d tabs in list order", msg.moved))
		}
		return m, nil
	case orchestratorDoneMsg:
		m.orchBusy = false
		m.syncOrchestrator()
		if msg.err != nil {
			m.errorMsg = msg.err.Error()
			if msg.text != "" { // what the set-up did before it failed
				m.errorMsg = msg.text + "; " + m.errorMsg
			}
			return m, nil
		}
		m.note(msg.text)
		if slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == msg.id }) {
			m.selectSession(msg.id)
		}
		return m, nil

	case reopenMsg:
		m.reopenChecked = true
		if len(msg.ids) > 0 {
			m.reopenHost = msg.host
		}
		if m.restPending > 0 { // a session open before the restart may be among those still to load
			m.reopenWait = msg.ids
			return m, nil
		}
		m.offerReopen(msg.ids)
		return m, nil

	case reopenDoneMsg:
		m.resuming = false
		live := maps.Clone(m.live)
		if live == nil {
			live = make(map[string]bool)
		}
		for _, id := range msg.opened {
			live[id] = true
			m.opened[id] = time.Now()
		}
		m.live = live
		switch {
		case msg.err != nil:
			m.errorMsg = fmt.Sprintf("Reopened %d. %s", len(msg.opened), sessions.TabError(msg.err))
		case msg.noTabs:
			m.errorMsg = fmt.Sprintf("Reopened %d: opening the rest needs iTerm or tmux", len(msg.opened))
		default:
			m.errorMsg = fmt.Sprintf("Reopened %d sessions", len(msg.opened))
		}
		return m, nil

	case t3DoneMsg:
		m.resuming = false
		if msg.err != nil {
			state.LogActivity("couldn't open in T3 Code: %v", msg.err)
			m.note("In T3 Code: open it there, or message it from its box here")
		}
		m.searchAfterOpen(msg.err == nil)
		return m, nil

	case cloudOpenMsg:
		m.applyCloudOpen(msg)
		return m, nil
	case cloudDismissedMsg:
		m.applyCloudDismissed(msg)
		return m, nil
	case launchFocusMsg:
		m.applyLaunchFocus(msg)
		m.searchAfterOpen(msg.found)
		return m, nil

	case focusDoneMsg:
		m.resuming = false
		if msg.starting {
			state.LogActivity("resume %s: still starting in its tab (pid %d), focused it instead of opening another", msg.name, msg.pid)
			m.note(startingNote(msg.name, msg.found, msg.asks))
		} else if msg.gone {
			m.errorMsg = "Couldn't find " + msg.name + "'s terminal right now: it may have exited"
		} else if !msg.found {
			m.errorMsg = "The session is running, but ccs couldn't find its terminal"
			if msg.kind != transcript.KindAgy {
				m.errorMsg += " · ^F forks it"
			}
		}
		m.searchAfterOpen(!msg.gone && msg.found)
		if h, ok := m.heldPrompt[msg.handbackSession]; ok && msg.handbackPrompt != "" && h.ID == msg.handbackPrompt {
			return m, m.answerHeldCmd(h, m.sessionName(transcript.Conversation{SessionID: msg.handbackSession}), "mac", nil, nil, nil)
		}
		return m, nil

	case liveTickMsg:
		if msg.gen != m.liveGen {
			return m, nil // a chain a wake replaced
		}
		ask := agentsDue(time.Since(m.agentsAt), m.agentsSoon)
		if ask {
			m.agentsAt, m.agentsSoon = time.Now(), false
		}
		return m, tea.Batch(m.savedBoardCmd(), m.asideCmd(), m.documentTick(ask), m.liveCmd(ask), m.serveCheckCmd(), m.heldCmd())

	case heldMsg:
		m.applyHeld(msg)
		return m, m.heldRetry()

	case heldRetryMsg:
		return m, m.heldCmd()

	case heldDoneMsg:
		m.applyHeldDone(msg)
		switch { // the pane goes once it's settled: say how it went where it stays
		case m.heldErr != "":
			m.errorMsg = m.heldErr
		case m.heldNote != "":
			// Only where it belongs: the session the answer was for, while
			// it's selected; moving the selection clears it (selectionMoved).
			// The needs-you screen says it in its heading (needsOutcome).
			if m.needs == nil && len(m.filtered) > 0 && m.filtered[m.cursor].conv.SessionID == msg.session {
				m.note(m.heldNote)
				m.heldNoteShown = true
			}
		}
		return m, m.heldCmd()

	case shrunkMsg:
		return m, m.applyShrunk(msg)

	case restoredMsg:
		return m, m.applyRestored(msg)

	case documentsMsg:
		m.refreshDocuments(msg)
		return m, nil
	case liveMsg:
		if !maps.Equal(m.sentLabels, msg.sentLabels) {
			m.sentLabels = msg.sentLabels
			if m.peerNotes != nil {
				m.peerNotes.bySession = nil
			}
		}
		m.expireUndos(time.Now())
		if m.newUnknownLive(msg.live) {
			m.agentsSoon = true // perhaps a claude --bg: say so without waiting a minute
		}
		m.live = msg.live
		m.pruneReopen()
		if len(msg.crashed.IDs) > 0 { // went with their terminal while ccs ran elsewhere
			state.LogActivity("reopen: %d session(s) went with %s", len(msg.crashed.IDs), msg.crashed.Host)
			if len(m.reopen) == 0 {
				m.reopenHost = msg.crashed.Host
			}
			m.offerReopen(msg.crashed.IDs)
		}
		if msg.pids != nil {
			m.livePIDs, m.unverified, m.lastScan, m.hosts = msg.pids, msg.unverified, msg.scan, msg.hosts
			// A held prompt answered in its own tab (Claude Code shows it
			// there too) is dropped from ccs at once.
			if h := ownHold(); h != nil {
				h.Reconcile(msg.scan)
			}
			if msg.bg != nil {
				m.bg = msg.bg
			}
		}
		m.starting = msg.starting
		m.syncOrchestrator()
		m.refreshTaskLists()
		m.reloadPins()
		// Keep sessions ccs just opened live until claude's own file shows
		// up, or until the resume shows as still starting in its tab
		// (m.starting), which then says so: a session waiting there on a
		// question isn't live, and its row says starting, not running.
		for id, t := range m.opened {
			_, starting := m.starting[id]
			if msg.live[id] || starting || time.Since(t) >= sessions.OpenedGrace {
				delete(m.opened, id)
				continue
			}
			if !m.live[id] {
				m.live = maps.Clone(m.live)
				if m.live == nil {
					m.live = make(map[string]bool)
				}
				m.live[id] = true
			}
		}
		if msg.subsKnown && msg.gen == m.gen && !m.prompting() {
			msg.updated = append(msg.updated, m.applySubagents(msg.subRows, msg.subStats)...)
		}
		if msg.launchKnown && msg.gen == m.gen && !m.prompting() {
			m.applyLaunching(msg.launching)
		}
		if msg.newKnown && msg.gen == m.gen && !m.prompting() {
			m.applyNewRows(msg.newRows)
		}
		if m.cloudDirty && !m.prompting() {
			m.applyCloud()
		}
		if len(msg.updated) > 0 && msg.gen == m.gen && !m.prompting() {
			m.applyLive(msg.updated)
		}
		m.applyStats(msg.stats)
		// The fast tick checks only the selected session; a message sent to
		// one it isn't following (or while it's stopped) arrives through here.
		for id := range m.pending {
			m.checkLiveDelivery(id, msg.gen, msg.updated)
			m.retireCodexSends(id, msg.pids)
		}
		cmds := []tea.Cmd{m.autoFocusCmd(), m.notifyCmd(), m.heldCmd(), listNoticeCmd, m.decisionsTick()}
		if msg.tickGen == m.liveGen { // else a wake has started the chain afresh
			cmds = append(cmds, m.nextLiveTick())
		}
		// A session that went live but isn't listed (a brand-new conversation):
		// scan now rather than at the next minute, at most every 15s.
		if len(msg.unknown) > 0 && m.refreshStarted.IsZero() && time.Since(m.lastKick) > 15*time.Second {
			// Only for sessions an early scan hasn't already looked for: one
			// the scan can't list (no messages yet, over the size limit) would
			// otherwise trigger a scan every 15s forever.
			fresh := false
			for _, id := range msg.unknown {
				if !m.kicked[id] {
					m.kicked[id], fresh = true, true
				}
			}
			if fresh {
				m.lastKick = time.Now()
				cmds = append(cmds, m.startRefresh(true))
			}
		}
		return m, tea.Batch(cmds...)

	case prDoneMsg:
		m.applyPRs(msg)
		return m, m.prScreenFollow()

	case asideMsg:
		if maps.Equal(m.asides, msg.before) {
			m.asides = msg.after
		}
		return m, nil
	case savedBoardMsg:
		m.applySavedBoard(msg)
		return m, nil

	case boardMsg:
		sel := m.applyBoard(msg)
		return m, tea.Batch(sel, m.prScreenFollow())

	case prSettledMsg:
		return m, m.applyPRSettled(msg)

	case actionResult:
		return m, m.applyActions(msg)
	case actionTick:
		if m.actionsVisible() && m.prScr.actions == msg.owner && msg.owner.generation == msg.generation {
			return m, m.actionsFetch()
		}
		return m, nil
	case prPageMsg:
		return m, m.applyPRPage(msg)

	case binReadMsg:
		m.applyBinRead(msg)
		return m, nil

	case prTellDirMsg:
		m.applyTellDir(msg)
		return m, nil

	case prTellMsg:
		m.applyTell(msg)
		return m, nil

	case prReviewDoneMsg:
		return m, m.applyPRReview(msg)

	case prFilesMsg:
		return m, m.applyPRFiles(msg)

	case prActDoneMsg:
		return m, m.applyPRAct(msg)

	case prMergesMsg:
		return m.applyPRMerges(msg)

	case prPlanMsg:
		m.applyPRPlan(msg)
		return m, nil

	case prBatchMsg:
		return m, m.applyPRBatch(msg)

	case backDoneMsg:
		return m.applyBack(msg)
	case backSavedMsg:
		delete(m.backWaiting, msg.id)
		m.noteCorrection(msg.name, msg.err)
		if msg.read.rec != nil {
			m.applyDecisions(msg.read)
		}
		return m, nil

	case decisionsMsg:
		m.applyDecisions(msg)
		return m, nil

	case prOwnersMsg:
		m.applyPROwners(msg)
		return m, nil

	case tea.FocusMsg: // terminals that report focus; without it ccs counts as focused
		m.blurred = false
		m.agentsSoon = true // background sessions' states, fresh for whoever's looking
		return m, checkHooksCmd

	case hooksMsg:
		m.hooksMissing = msg.missing
		m.damaged = append(m.damaged, msg.damaged...)
		m.permHookOff = msg.permOff
		m.agyHookOff = msg.agyOff
		m.agyHooksMissing = msg.agyMissing
		m.codexHookOff = msg.codexOff
		m.permHookLimit = msg.permLimit
		return m, nil

	case tea.BlurMsg:
		m.blurred = true
		return m, nil

	case autoFocusMsg:
		m.applyAutoFocus(msg)
		return m, nil

	case refreshMsg:
		m.refreshStarted = time.Time{}
		// No projects folder yet on a first run is an empty list, not a failure.
		m.refreshFailed = msg.err != nil && !(errors.Is(msg.err, fs.ErrNotExist) && len(m.items) == 0)
		m.live = msg.live // liveness is independent of the list, never stale-dropped
		// Delete/prune/rename prompts hold an index into m.filtered, so don't
		// reshuffle it under them; and a scan that started before a delete,
		// prune or rename would undo it. The next tick catches up.
		var retry tea.Cmd
		if msg.gen == m.gen && !m.prompting() && msg.err == nil {
			if !msg.partial {
				m.partial = nil
			}
			m.applyRefresh(refreshMsg{items: keepNewer(m.items, msg.items), live: msg.live})
			m.lastRefresh = time.Now()
			m.restLoaded()
		} else if m.restPending > 0 {
			retry = loadRestCmd(restRetry) // the rest is still to come: not a minute from now
		}
		// The allowance (shown in session details) refreshes with the list.
		cmds := []tea.Cmd{retry}
		if m.allowanceEnabled {
			cmds = append(cmds, m.allowanceCmd())
		}
		if msg.early {
			return m, tea.Batch(cmds...) // the one-minute chain is still ticking on its own
		}
		// Claude Code's settings are read once a minute, with the scheduled scan.
		return m, tea.Batch(append(cmds, checkHooksCmd, readRecordsCmd, transcript.RefreshTick())...)

	case loadRestMsg:
		if m.restPending == 0 || !m.refreshStarted.IsZero() { // loaded, or a scan running will bring them
			return m, nil
		}
		return m, m.startRefresh(true)

	case acctListMsg:
		m.acctBusy = false
		if msg.err != nil {
			m.accts = nil
			m.acctReadOnly = true
			m.acctMsg = "✗ Could not list Claude accounts · reopen to retry · " + msg.err.Error()
			return m, nil
		}
		m.accts = msg.accts
		if m.acctCursor >= len(m.accts) || m.acctCursor < 0 {
			m.acctCursor = 0
		}
		return m, nil

	case acctActionMsg:
		m.acctBusy = false
		if msg.err != nil {
			m.acctMsg = "✗ " + msg.what + " · " + transcript.CleanText(msg.err.Error())
			if !m.acctOpen {
				m.errorMsg, m.acctMissed = m.acctMsg, m.acctMsg
			}
			return m, nil
		}
		m.acctMsg = "✓ " + msg.done
		if !m.acctOpen {
			m.note(msg.done)
		}
		// The live login changed: re-read the account and allowance now.
		m.clearAllowance()
		cmds := []tea.Cmd{m.acctListCmd()}
		if m.allowanceLoading {
			m.allowanceStale = true
		} else {
			m.allowanceAt = time.Time{}
			cmds = append(cmds, m.allowanceCmd())
		}
		return m, tea.Batch(cmds...)

	case usageMsg:
		if m.usage.stale {
			m.usage.loading, m.usage.stale = false, false
			if m.usage.open {
				return m, m.usageCmd()
			}
			return m, nil
		}
		m.applyUsage(msg)
		return m, nil

	case allowanceMsg:
		m.geminiLogin = msg.gemini
		m.allowanceLoading = false
		m.allowanceAt = time.Now()
		if m.allowanceStale { // fetched for the previous account: go again
			m.allowanceStale = false
			m.allowanceAt = time.Time{}
			return m, m.allowanceCmd()
		}
		changed := m.allowanceKey != msg.key || m.account != msg.account
		if changed {
			m.clearAllowance()
		}
		m.account, m.allowanceKey = msg.account, msg.key
		m.allowanceErr = msg.err
		if msg.err == nil {
			m.allowance = msg.limits
		}
		if m.usage.open && (changed || msg.err == nil) {
			return m, m.usageCmd()
		}
		return m, nil

	case updateCheckTickMsg:
		return m, m.checkUpdateCmd(checkChain)

	case latestMsg:
		m.noteUpdateCheck(msg.err)
		var next tea.Cmd // only the chain schedules the next check, so ^R and ^T N never start another
		if msg.kind == checkChain {
			wait := updateCheckInterval
			if msg.err != nil {
				wait = updateCheckBackoff
			}
			next = tea.Tick(wait, func(time.Time) tea.Msg { return updateCheckTickMsg{} })
		}
		if m.updating {
			if msg.kind == checkNow {
				m.note("ccs is updating already")
			}
			return m, next
		}
		m.noteInstalled(msg)
		newer := msg.err == nil && selfupdate.NewerVersion(msg.tag, state.Version) && !selfupdate.NewerVersion(m.readyTag, msg.tag)
		if msg.kind == checkNow { // ^T N: whatever is newest, now
			switch {
			case newer && m.upgrade != nil:
				m.updateTo, m.autoInstalling, m.updateOpen = msg.tag, false, false
				stats.Record("tui.update_install", stats.Key)
				return m, tea.Batch(next, m.startInstall())
			case m.readyNow() && m.prBatch != nil:
				return m, next // ^T N again once the merge popup is closed
			case m.readyNow():
				m.updateOpen = false
				return m.restartIntoReady()
			case msg.err != nil:
				m.errorMsg = "Couldn't check for a newer ccs: " + msg.err.Error()
				return m, next
			case !newer:
				m.note(fmt.Sprintf("ccs v%s is the newest", state.Version))
				return m, next
			}
			m.updateTo, m.updateOpen, m.updateShownAt = msg.tag, true, time.Now() // no upgrader: say how
			return m, next
		}
		if newer && !selfupdate.NewerVersion(m.updateTo, msg.tag) {
			m.updateTo = msg.tag
		}
		if m.automaticUpdates() && m.upgrade != nil {
			// No offer: prepared now, installed (or restarted into) once you're away.
			if newer {
				m.upgrade.Prepare(msg.tag)
			}
			var tick tea.Cmd
			if m.updateTo != "" {
				tick = m.armAutoTick()
			}
			return m, tea.Batch(tick, next)
		}
		var fetch tea.Cmd
		if m.updateTo != "" && m.updateTo != m.dismissed && !m.updateOpen && m.updateTo != m.offered {
			m.offered = m.updateTo
			m.updateOpen = true
			m.updateShownAt = time.Now()
			m.changelog = nil
			if f := m.fetchChangelog; f != nil && newer {
				tag := msg.tag
				fetch = func() tea.Msg {
					lines, err := f(tag)
					if err != nil {
						state.LogUpdate("changelog %s: %v", tag, err)
					}
					return changelogMsg{tag, lines}
				}
			}
		}
		if newer && m.upgrade != nil {
			m.upgrade.Prepare(msg.tag) // download now so Enter only has to install
		}
		return m, tea.Batch(fetch, next)

	case notesMsg:
		m.notesFetching = false
		if msg.err != nil {
			m.notesErr = msg.err.Error()
			state.LogUpdate("changelog: %v", msg.err)
		} else {
			m.notes = msg.lines
		}
		return m, nil

	case changelogMsg:
		if msg.tag == m.updateTo {
			m.changelog = msg.lines
		}
		return m, nil

	case outdatedTickMsg:
		return m, m.outdatedCmd()

	case outdatedMsg:
		return m, m.applyOutdated(msg.res)

	case autoUpdateTickMsg:
		m.autoTickArmed = false
		if m.updating || !m.automaticUpdates() || m.upgrade == nil || (m.updateTo == "" && m.restartReady == "") {
			return m, nil // nothing to install on its own now; armAutoTick starts it again
		}
		ready := m.readyNow()
		if !ready && m.updateTo == m.autoFailTag && time.Now().Before(m.autoRetryAt) {
			return m, m.armAutoTick() // failed: tried again at autoRetryAt
		}
		if why := m.waitReason(); why != "" {
			if why != m.updateWaitWhy {
				state.LogActivity("update waits: %s", why)
				m.updateWaitWhy = why
			}
			return m, m.armAutoTick()
		}
		m.updateWaitWhy = ""
		if ready {
			state.LogUpdate("auto-update: restarting into %s while you're away", m.readyTag)
			stats.Record("tui.update_auto", stats.Auto)
			m.autoInstalling = true // the new ccs says it updated itself
			return m.restartIntoReady()
		}
		state.LogUpdate("auto-update: installing %s while you're away", m.updateTo)
		stats.Record("tui.update_auto", stats.Auto)
		m.autoInstalling = true
		return m, m.startInstall()

	case updatedChangelogMsg:
		m.changelog = msg.lines
		return m, nil

	case updatingTickMsg:
		if m.updating {
			return m, updatingTick() // redraw so the step and seconds stay live
		}
		return m, nil

	case upgradeDoneMsg:
		m.updating = false
		if m.progress != nil {
			state.LogUpdate("install %s: %v in %s", m.updateTo, state.ErrOrOK(msg.err), time.Since(m.progress.started).Round(time.Millisecond))
		}
		if m.autoInstalling && (!m.automaticUpdates() || errors.Is(msg.err, selfupdate.ErrInstallCancelled)) {
			// An install already committed can still finish after an opt-out.
			// Keep it ready for a manual restart. Never take the manual quit path.
			m.autoInstalling = false
			if msg.err == nil {
				m.restartReady, m.readyTag = msg.path, m.updateTo
			}
			return m, nil
		}
		if msg.err != nil && m.autoInstalling {
			// No popup: the header says it failed and when it tries again,
			// and a newer release goes at once.
			m.autoInstalling = false
			if m.autoFailTag != m.updateTo {
				m.autoFails = 0
			}
			m.autoFails++
			m.autoFailTag, m.autoFailErr = m.updateTo, msg.err.Error()
			wait := autoRetryDelay(m.autoFails)
			m.autoRetryAt = time.Now().Add(wait)
			state.LogUpdate("auto-update: %s failed (%d in a row), trying again in %s: %v", m.updateTo, m.autoFails, wait, msg.err)
			return m, m.armAutoTick()
		}
		if msg.err != nil {
			// Keep the offer open with the reason, so the failure can't vanish
			// on the next keypress and Enter retries.
			m.updateErr = msg.err.Error()
			m.updateOpen = true
			m.updateShownAt = time.Now()
			return m, nil
		}
		// An install can take long enough for you to come back and start
		// work. Apply the same restart policy as the tick that started it.
		if m.autoInstalling {
			m.restartReady, m.readyTag = msg.path, m.updateTo
			if why := m.waitReason(); why != "" {
				state.LogActivity("update ready: waiting for %s", why)
				m.updateWaitWhy = why
				return m, m.armAutoTick()
			}
			return m.restartIntoReady()
		}
		if m.updateBlocker() != "" { // Manual installs must also wait for unfinished work.
			return m, tea.Tick(time.Second, func(time.Time) tea.Msg { return msg })
		}
		m.restart = msg.path
		m.quitting = true
		logHandBack()
		return m, tea.Quit

	case tea.MouseMsg:
		m.lastMouse = time.Now()
		m = m.handleMouse(msg)
		if cmd := m.documentPending; cmd != nil {
			m.documentPending = nil
			return m, cmd
		}
		if u := m.linkPending; u != "" {
			m.linkPending = ""
			return m, openLinkCmd(u)
		}
		if t := m.copyPending; t != "" {
			m.copyPending = ""
			return m, copyCmd(t)
		}
		return m, nil

	case copiedMsg:
		m.applyCopied(msg)
		return m, nil

	case sessionLinkMsg:
		m.goToNamed(msg.name)
		return m, nil

	case linkErrMsg:
		m.errorMsg = "Couldn't open the link: " + msg.err.Error()
		return m, nil

	case chatTickMsg:
		if msg.gen != m.chatGen {
			return m, nil // a chain a wake replaced
		}
		return m, m.chatTickCmd()

	case chatTickResult:
		if msg.tickGen == m.chatGen {
			m.chatTickOn = false // rescheduled by Update while its session stays live
		}
		var updated []transcript.Conversation
		if msg.conv != nil && msg.gen == m.gen {
			updated = []transcript.Conversation{*msg.conv}
			if !m.prompting() {
				m.applyLive(updated)
			}
		}
		m.setStat(msg.id, msg.stat) // after the transcript, which can say a busy turn ended
		m.checkLiveDelivery(msg.id, msg.gen, updated)
		return m, m.heldCmd() // quickly while a wait's held copy is due (heldPending)

	case sessions.ReceiptMsg:
		m.applyReceipt(msg)
		return m, waitReceipt

	case preferenceEditMsg:
		if m.prefs == nil || !m.prefs.typing || m.prefs != msg.target {
			return m, nil
		}
		p := *m.prefs
		p.filter, _ = editKey(p.filter, msg.result)
		p.cursor = 0
		m.prefs = &p
		return m, nil

	case clipTextMsg:
		if mn := msg.target.menu; mn != nil {
			if m.clipPending == nil || *m.clipPending != msg.target || !m.pasteCurrent(msg.target) {
				return m, nil
			}
			m.finishPaste(msg.target)
			if m.heldNote == pasteWaiting {
				m.setHeldNote("")
			}
			var cmd tea.Cmd
			mn.box, cmd = editKey(mn.box, msg.text)
			if mn.editing == boxOther {
				mn.drafts[mn.step] = mn.box.Value()
			}
			if mn.box.Err != nil {
				if h, _, ok := m.selectedHeld(); ok {
					m.setMenuNote(h, "Could not read the clipboard")
				}
			}
			return m, cmd
		}
		m.finishPaste(msg.target)
		if !m.takesImages() || msg.target != m.pasteTarget() {
			m.errorMsg = pasteMoved
			return m, nil
		}
		return m.update(msg.text)

	case clipImageMsg:
		if msg.err != nil || msg.path != "" { // otherwise the text read follows
			m.finishPaste(msg.target)
		}
		switch {
		case !m.takesImages() || msg.target != m.pasteTarget():
			if msg.path != "" {
				os.Remove(msg.path)
			}
			m.errorMsg = pasteMoved
		case msg.err != nil:
			m.errorMsg = "Couldn't read the clipboard: " + msg.err.Error()
		case msg.path != "":
			m.attachImage(msg.path)
		default:
			return m, clipTextCmd(msg.target)
		}
		return m, nil

	case runDoneMsg, runTickMsg:
		return m, m.applyRun(msg)

	case rcDoneMsg:
		m.applyRC(msg)
		return m, nil

	case turnDoneMsg:
		m.applyTurnDone(msg)
		return m, nil

	case bangFallbackMsg:
		return m, m.applyBangFallback(msg)

	case bangRequeueMsg:
		m.applyBangRequeue(msg)
		return m, nil

	case renameTypedMsg:
		m.sending = false
		m.note(ansi.Strip(msg.note))
		return m, nil

	case sendDoneMsg:
		if msg.fromBox && msg.err == nil {
			m.messaged = append([]string{msg.id}, slices.DeleteFunc(m.messaged, func(id string) bool { return id == msg.id })...)
			m.messageIndex, m.messageAt = 0, ""
		}
		m.sending = false
		if !errors.Is(msg.err, sessions.ErrUnsent) {
			m.dropSentImages(msg.id, msg.images)
		}
		if m.sendNote == nil {
			m.sendNote = make(map[string]string)
		}
		m.sendNote[msg.id] = msg.note
		if len(m.codexPending[msg.id]) > 0 {
			m.finishCodexSend(msg)
		} else if msg.err != nil && !errors.Is(msg.err, sessions.ErrQueueUnconfirmed) {
			delete(m.pending, msg.id)
			if errors.Is(msg.err, sessions.ErrUnsent) && !msg.keepDraft {
				m.sendNote[msg.id] += " · " + m.giveBack(msg.id, msg.text)
			}
		} else if typedNote(msg.note) {
			m.trackTyped(msg.id, time.Now())
		} else if strings.Contains(msg.note, "socket") {
			if m.sentAt == nil {
				m.sentAt = make(map[string]time.Time)
			}
			m.sentAt[msg.id] = time.Now()
			delete(m.typed, msg.id)
		}
		m.finishSocketSend(msg)
		m.checkDelivered(msg.id)
		if msg.about != "" {
			m.tellSent(msg)
		}
		return m, nil

	case tea.KeyMsg:
		if m.hasWebForm() {
			m.formRevision++
			if !m.fromPage {
				m.formTyping = webTyping{}
			}
		}
		if m.chordOff {
			// A dropped prefix still owns the next key. In particular
			// the second half of ^X ^C must never become a bare quit.
			m.chordOff = false
			return m, nil
		}
		if m.prefs != nil {
			return m.preferenceKey(msg)
		}
		prevKey, heldDown := m.lastKeyAt, m.heldDown(msg.String())
		m.lastKeyAt, m.prevKeyName = time.Now(), msg.String()
		if heldDown && m.answers(msg.String()) { // a question takes a key pressed for it
			return m, nil
		}
		m.sel = previewSel{}    // any key clears a selection
		if m.heldNoteAt != "" { // what the last key on a held menu got wrong
			m.setHeldNote("")
		}
		if m.resizing { // ^T W owns the keyboard until Enter or Esc
			mm, done := m.resizeKey(msg)
			if done {
				return mm, nil
			}
			m = mm
		}
		wasHist := m.histKey // historyKey sets it again
		m.histKey = false
		if h, ok := m.heldEnterable(); ok && msg.String() == "right" {
			stats.Record("tui.held_pane", stats.Key)
			m.focusHeldPane(h)
			return m, nil
		}
		if m.heldKeysActive() {
			if cmd, done := m.heldPaneKey(msg, prevKey); done {
				return m, cmd
			}
		}
		if msg.Type == tea.KeyRunes && (mouseLeak.MatchString(string(msg.Runes)) || m.mouseFragment(msg)) {
			return m, nil // a fragmented mouse report, not typing
		}
		if m.needsGuard(msg, prevKey) {
			m.chordOff = !m.chording() && (msg.Type == tea.KeyCtrlX || msg.Type == tea.KeyCtrlT)
			m.chordX, m.chordT = false, false
			return m, nil
		}
		if m.takesImages() {
			if m.clipPending != nil && (msg.Type == tea.KeyEnter || msg.Type == tea.KeyCtrlV) {
				m.errorMsg = pasteWaiting
				return m, nil
			}
			if msg.Type == tea.KeyRunes && (msg.Paste || len(msg.Runes) > 1) && m.pasteImages(string(msg.Runes)) {
				return m, nil
			}
			if msg.Type == tea.KeyCtrlV {
				stats.Record("tui.paste_image", stats.Key)
				m.clipSerial++
				target := m.pasteTarget()
				m.clipPending = &target
				return m, m.clipImageCmd()
			}
		}
		// ccs's own actions are chords, Claude Code's pattern, so every other
		// Ctrl letter edits text as in its prompt: ^X then a key acts on the
		// selected session, ^T then a letter is a view or tool. The second key
		// may be held with Ctrl (^X ^S is ^X S, as in Claude Code), except
		// ^X ^C: Ctrl held on the C interrupts a busy session's turn, as
		// Claude Code's own Ctrl+C does, while ^X C is the closed fold. k is
		// the key, or "^x <key>" / "^t <key>" for a chord.
		k := msg.String()
		chord := m.chording()
		switch {
		case m.popChord && k == "ctrl+c":
			m.popChord = false
			return m, nil
		case m.chordX && m.chordOn != m.actionTarget():
			m.chordX = false
			m.note("Selection changed · press ^X again")
			return m, nil
		case m.chordX && k == "ctrl+c":
			m.chordX = false
			if slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open }) {
				return m, nil // a popup opened mid-chord: its Ctrl+C would quit ccs
			}
			k = "^x ^c"
		case m.chordX:
			m.chordX = false
			k = "^x " + strings.TrimPrefix(k, "ctrl+")
		case m.chordT:
			m.chordT = false
			k = "^t " + strings.TrimPrefix(k, "ctrl+")
		case k == "ctrl+t" && m.back == nil && (m.paletteOpen || m.away.open || m.usage.open || m.decs != nil || m.binPop != nil): // ^T F again closes the palette, ^T D the decisions, ^T E the usage, ^T H the away summary, which ^T Y leaves too
			m.chordT = true
			return m, nil
		case (k == "ctrl+x" || k == "ctrl+t") && !m.prompting() && !slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open }):
			m.chordX, m.chordT = k == "ctrl+x", k == "ctrl+t"
			if m.chordX {
				m.chordOn = m.actionTarget()
			}
			return m, nil
		case k == "ctrl+y": // the needs-you screen in one press: ^T Y, which still works, by its own key
			k = needsChord
		case m.noChord(k): // the key after it is still the chord's: never typed, never an answer
			m.chordOff = true
			return m, nil
		}
		if m.prBatch != nil { // over ^O or the PR screen: owns the keyboard until closed
			return m.batchKey(k)
		}
		if m.back != nil { // over ^O or the decisions screen: owns the keyboard until closed
			return m.backKey(k, msg)
		}
		m.backNote = "" // shown until the next key
		if m.errorMsg == m.noteMsg && (isChord(k) || k == "ctrl+g" || k == "ctrl+o") {
			m.errorMsg, m.noteMsg = "", "" // a note is about the key before: another view or action is past it
		}
		if m.paletteOpen { // owns the keyboard until closed
			return m.paletteKeyMsg(k, msg)
		}
		if m.decs != nil { // owns the keyboard until closed
			return m.decKey(k, msg)
		}
		if m.binPop != nil { // owns the keyboard until closed
			return m.binKey(k, msg)
		}
		if m.away.open { // owns the keyboard too; not done: it closed and the key does its own job
			if cmd, done := m.awayKey(k); done {
				return m, cmd
			}
		}
		if m.usage.open {
			return m.usageKey(k)
		}
		if m.prScr != nil && m.helpOpen { // the ? popup over the PR screen
			switch k {
			case "?", "esc":
				m.helpOpen = false
			case "up", "ctrl+p", "ctrl+k":
				m.scrollHelp(-1)
			case "down", "ctrl+n", "ctrl+j":
				m.scrollHelp(1)
			case "pgup":
				m.scrollHelp(-m.helpRows())
			case "pgdown", " ":
				m.scrollHelp(m.helpRows())
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			}
			return m, nil
		}
		if m.prScr != nil && !m.popupOpen() && !m.prompting() && !m.needsPasses(k) { // the PR screen, and the needs-you one, own the keyboard (prscreen.go)
			return m.prScreenKey(k, msg)
		}
		if k == needsChord && !m.prompting() && !m.acctOpen && (m.helpOpen || !m.popupOpen()) {
			m.helpOpen = false
			return m, m.toggleNeeds()
		}
		if k == "^t e" && !m.prompting() && !m.acctOpen && !m.popupOpen() {
			stats.Record("tui.usage", stats.Key)
			return m, m.openUsage()
		}
		if k == "^t h" && !m.prompting() && !m.acctOpen && !m.popupOpen() {
			m.openAway()
			return m, nil
		}
		if k == "^t d" && !m.prompting() && !m.acctOpen && !m.popupOpen() {
			return m, m.openDecisions()
		}
		if k == "^t z" && !m.prompting() && !m.acctOpen && !m.popupOpen() {
			return m, m.openBin()
		}
		if k == "^t f" && !m.prompting() && !m.acctOpen && !m.popupOpen() {
			m.openPalette()
			return m, nil
		}
		if m.linksOpen { // owns the keyboard until closed
			return m.popKey(k, msg)
		}
		if m.notifyOpen { // as ^T A's
			return m.notifyPickKey(k)
		}
		if m.autoFocusOpen { // owns the keyboard until closed
			return m.focusPickKey(k)
		}
		if m.webMenuOpen { // owns the keyboard until closed
			return m.webMenuKey(k)
		}
		if m.rcOpen { // owns the keyboard until closed
			return m.rcKey(k)
		}
		if m.setup != nil && len(m.reopen) == 0 { // recovery is drawn above setup
			return m.serveSetupKey(msg)
		}
		if m.serveQROpen { // owns the keyboard until closed
			return m.serveQRKey(k)
		}
		if m.reorgPlan != nil { // owns the keyboard until answered
			switch msg.String() {
			case "enter":
				if time.Since(m.reorgShownAt) < updateKeyGrace {
					return m, nil // a key already on its way when the plan appeared
				}
				if !m.reorgAtEnd() {
					m.scrollReorg(m.reorgRoom())
					return m, nil
				}
				stats.Record("tui.reorg_apply", stats.Key)
				p := *m.reorgPlan
				m.reorgPlan, m.reorgBusy = nil, "reorganising"
				return m, reorgApplyCmd(p)
			case "up", "ctrl+p":
				m.scrollReorg(-1)
			case "down", "ctrl+n":
				m.scrollReorg(1)
			case "pgup":
				m.scrollReorg(-m.reorgRoom())
			case "pgdown":
				m.scrollReorg(m.reorgRoom())
			case "esc":
				m.reorgPlan = nil
				m.note("reorg cancelled: nothing moved")
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			}
			return m, nil
		}
		if len(m.reopen) > 0 { // owns the keyboard until answered
			switch msg.String() {
			case "enter":
				if m.resuming {
					m.errorMsg = "Still opening the last one..."
					return m, nil
				}
				stats.Record("tui.reopen", stats.Key)
				convs := m.reopen
				m.reopen = nil
				return m, m.reopenCmd(convs)
			case "esc":
				m.reopen = nil
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			}
			return m, nil
		}
		if m.orchOffer != nil && !m.offerShown() {
			m.orchSince = time.Time{} // it comes on screen when this is done, with a fresh grace
		} else if m.orchOffer != nil { // owns the keyboard until answered
			if m.orchSince.IsZero() {
				m.orchSince = time.Now()
			}
			if msg.String() != "ctrl+c" && time.Since(m.orchSince) < updateKeyGrace {
				return m, nil
			}
			switch msg.String() {
			case "enter":
				stats.Record("tui.orchestrator_setup", stats.Key)
				p := *m.orchOffer
				m.orchOffer, m.orchBusy = nil, true
				markOrchestratorAnswered()
				m.note("Setting up the orchestrator: " + trustNote)
				return m, orchestratorSetupCmd(p)
			case "esc":
				m.orchOffer = nil
				markOrchestratorAnswered()
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			}
			return m, nil
		}
		if m.notesOpen { // owns the keyboard until closed
			switch msg.String() {
			case "ctrl+l", "esc":
				m.notesOpen = false
			case "enter":
				if m.notesErr != "" && !m.notesFetching && m.fetchNotes != nil { // retry
					m.notesErr = ""
					return m, m.notesCmd()
				}
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			case "up", "ctrl+p", "ctrl+k":
				m.scrollNotes(-1)
			case "down", "ctrl+n", "ctrl+j":
				m.scrollNotes(1)
			case "pgup":
				m.scrollNotes(-m.notesRows())
			case "pgdown", " ":
				m.scrollNotes(m.notesRows())
			}
			return m, nil
		}
		if !m.prompting() && !m.acctOpen {
			if id, ok := map[string]string{"^t c": "", "^t b": "web", "^t l": "hide_sidebar", "^t p": "real_pane", "^t s": "show_steps", "^t v": "remote_control", "^t w": "list_offset", "^t a": "auto_focus", "^t r": "notify", "^t i": "auto_update", "^t k": "restart_outdated"}[k]; ok {
				m.openPreferences(id)
				return m, nil
			}
		}
		if k == "^x y" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.copy_reply", stats.Key)
			return m, m.copyReply()
		}
		if k == "^x f" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.details", stats.Key)
			m.helpOpen = false
			m.toggleHeader()
			return m, nil
		}
		// ^X S, Claude Code's own send-now, and ^X ^C (Ctrl held for both),
		// its Ctrl+C that interrupts the turn (turn.go). No Esc ever
		// interrupts: Esc only leaves the box, and ^X Esc only cancels the
		// chord (an unknown chord, below), so backing out of a ^X pressed by
		// mistake never stops a busy session. Ctrl+B is the message box's,
		// below. On a session ccs can't interrupt, turnKey's grey note says
		// why; it never quits ccs.
		if (k == "^x s" || k == "^x ^c") && !m.prompting() && !m.acctOpen {
			act := map[string]turnAct{"^x s": turnSendNow, "^x ^c": turnInterrupt}[k]
			stats.Record(act.stat, stats.Key)
			return m, m.turnKey(act)
		}
		// ^X O: its tab, from anywhere. Enter belongs to a held question's
		// menu, and the message box's Enter sends, so this is the one key that
		// always goes there (a chord, since ^X already passes the menu by and
		// nothing typed can answer it on the way). An exited session is
		// resumed in a tab, as Enter on its row does (resumeCmd checks).
		if k == "^x o" && len(m.filtered) > 0 && !m.prompting() && !m.acctOpen {
			stats.Record("tui.open_tab", stats.Key)
			m.helpOpen = false
			conv := m.filtered[m.cursor].conv
			open := m.openFromList(m.resumeCmd(conv, false))
			// agy shows a question only once ccs lets it go, so going to its
			// tab sends a held one back there to be answered.
			if h, ok := m.heldPrompt[conv.SessionID]; ok && (h.Agent == transcript.KindAgy || h.Agent == transcript.KindCodex) {
				if open == nil {
					return m, nil
				}
				return m, func() tea.Msg {
					result := open()
					if focus, ok := result.(focusDoneMsg); ok && focus.found && !focus.gone && !focus.starting {
						focus.handbackSession, focus.handbackPrompt = conv.SessionID, h.ID
						return focus
					}
					return result
				}
			}
			return m, open
		}
		if k == "^x b" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.message_back", stats.Key)
			m.helpOpen = false
			m.resetMessageWalk()
			m.messageAt = m.selectedSession()
			for m.messageIndex < len(m.messaged) {
				id := m.messaged[m.messageIndex]
				m.messageIndex++
				if id != m.selectedSession() && slices.ContainsFunc(m.filtered, func(it listItem) bool { return it.conv.SessionID == id }) {
					m.messageAt = id
					m.landOn(id)
					return m, nil
				}
			}
			m.note("no earlier messaged session in this list")
			return m, nil
		}
		if k == "^x k" && len(m.filtered) > 0 && !m.prompting() && !m.acctOpen {
			stats.Record("tui.kill", stats.Key)
			m.helpOpen = false
			return m, m.closeKey(m.filtered[m.cursor].conv)
		}
		if k == "^x w" && len(m.filtered) > 0 && !m.prompting() && !m.acctOpen {
			stats.Record("tui.handover", stats.Key)
			m.helpOpen = false
			return m, m.handoverKey(m.filtered[m.cursor].conv)
		}
		if k == switchKey && len(m.filtered) > 0 && !m.prompting() && !m.acctOpen {
			return m.switchKeyPressed()
		}
		if k == "^x r" && len(m.filtered) > 0 && !m.prompting() && !m.acctOpen {
			stats.Record("tui.restart", stats.Key)
			m.helpOpen = false
			conv := m.filtered[m.cursor].conv
			switch id := conv.SessionID; {
			case !m.restartable(id):
				m.errorMsg = "^X R restarts a live Claude Code, Codex or agy session in a terminal tab; this one isn't"
			case !state.SessionName.MatchString(m.restartName(conv)):
				// A restart resumes it under its name through ccs launch.
				m.note(fmt.Sprintf("^X R restarts a session by its name, and %q isn't one ccs can launch under: resume it by hand with Enter after closing it", transcript.Truncate(m.restartName(conv), 40)))
			default:
				// At once, no y/n: the user's choice. Mid-turn it is forced,
				// stopping the turn where it is (the restart's own refusal
				// would otherwise send them back to press it again).
				st := m.chatStatus[id].Status
				force := st == "busy" || st == "waiting"
				name := m.restartName(conv)
				if force {
					m.note("Restarting " + name + ", stopping its turn where it is...")
				} else {
					m.note("Restarting " + name + "...")
				}
				if m.restartDraftPID == nil {
					m.restartDraftPID = make(map[string]int)
				}
				m.restartDraftPID[id] = m.livePIDs[id]
				return m, m.sessionCmd(restartCmd(name, id, force))
			}
			return m, nil
		}
		if k == "^t o" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.orchestrator", stats.Key)
			m.helpOpen = false
			switch {
			case m.orchBusy || m.resuming:
				m.errorMsg = "Still opening the orchestrator..."
			case !sessions.CanOpenTabs():
				m.errorMsg = "^T O opens a tab in iTerm or tmux, and this is neither: run ccs orchestrator instead"
			default:
				m.orchBusy, m.errorMsg = true, ""
				return m, orchestratorKeyCmd
			}
			return m, nil
		}
		if k == "^t j" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.order_tabs", stats.Key)
			m.helpOpen = false
			switch {
			case m.orderingTabs:
				m.errorMsg = "Still ordering tabs..."
			case !sessions.CanOpenTabs():
				m.errorMsg = "^T J orders tabs in iTerm or tmux, and this is neither"
			default:
				m.orderingTabs, m.errorMsg = true, ""
				return m, orderTabsCmd(m.tabPIDs(), m.borrower)
			}
			return m, nil
		}
		if k == "^x n" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.new_session", stats.Key)
			m.helpOpen = false
			if !sessions.CanOpenTabs() {
				m.errorMsg = "^X N opens the new session in an iTerm tab or tmux window, and this is neither"
				return m, nil
			}
			m.launchCwd, _ = os.Getwd()
			if len(m.filtered) > 0 {
				if cwd := m.filtered[m.cursor].conv.Cwd; cwd != "" && cwd != "unknown" {
					m.launchCwd = cwd
				}
			}
			m.launchAgents = availableAgents()
			if len(m.launchAgents) == 0 {
				m.errorMsg = "^X N starts claude, codex or agy, and none is on PATH"
				return m, nil
			}
			m.launchAgentIdx = agentIndex(m.launchAgents, m.launchAgent)
			m.formRevision++
			m.formTyping = webTyping{}
			m.launchStep, m.errorMsg = 1, ""
			if len(m.launchAgents) == 1 { // nothing to choose
				m.launchStep = 2
			}
			m.launchInput = sessions.LaunchPrompt("New session name: ", "")
			return m, nil
		}
		if k == "^t q" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.profile", stats.Key)
			m.helpOpen = false
			if m.profileStop != nil {
				m.profileStop()
				m.profileStop = nil
				m.note("CPU profile saved: " + m.profilePath + " (go tool pprof -top it)")
				return m, nil
			}
			path := filepath.Join(filepath.Dir(state.UpdateLogPath), "cpu-"+time.Now().Format("20060102-150405")+".pprof")
			stop, err := startProfile(path)
			if err != nil {
				m.errorMsg = "Couldn't record a profile: " + err.Error()
				return m, nil
			}
			m.profileStop, m.profilePath = stop, path
			m.note("Recording a CPU profile: do what's slow, then ^T Q again")
			return m, nil
		}
		if k == "^t n" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.update_now", stats.Key)
			m.helpOpen = false
			switch {
			case m.updating:
				m.note("ccs is updating already")
			case m.checkLatest == nil:
				m.note("This ccs is a dev build: it doesn't update itself")
			default:
				m.note("Looking for a newer ccs…")
				return m, m.checkUpdateCmd(checkNow)
			}
			return m, nil
		}
		if k == "^x p" && m.prScr == nil && !m.prompting() && !m.acctOpen {
			stats.Record("tui.pin", stats.Key)
			m.helpOpen = false
			if m.refuseSubagent() {
				return m, nil
			}
			m.togglePin()
			return m, nil
		}
		if k == "ctrl+z" && !m.prompting() && !m.acctOpen {
			m.helpOpen = false
			return m, m.undoKey()
		}
		if k == "^t m" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.reorg", stats.Key)
			m.helpOpen = false
			if m.reorgBusy != "" {
				m.note("a reorg is already " + m.reorgBusy)
				return m, nil
			}
			m.reorgBusy = "planning"
			m.note("Asking Sonnet" + reorgOn(reorgAccount()) + " to group recent sessions by topic; the plan shows before anything moves")
			return m, m.reorgPlanCmd()
		}
		if k == "^x c" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.tree_view", stats.Key)
			m.helpOpen = false
			m.toggleClosed()
			return m, nil
		}
		if (k == "alt+up" || k == "alt+down") && !m.prompting() && !m.acctOpen && !m.chatFocus {
			stats.Record("tui.pin_move", stats.Key)
			m.movePin(map[string]int{"alt+up": -1, "alt+down": 1}[k])
			return m, nil
		}
		if msg.String() == "ctrl+o" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.links", stats.Key)
			m.helpOpen = false
			if len(m.filtered) == 0 {
				return m, nil
			}
			m.openPopup()
			return m, tea.Batch(m.documentsCmd(), m.decisionsCmd(), m.startPRTab())
		}
		if msg.String() == "ctrl+g" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.all_prs", stats.Key)
			m.helpOpen = false
			return m, m.openPRScreen()
		}
		if msg.String() == "ctrl+l" && !m.prompting() && !m.acctOpen {
			stats.Record("tui.changelog", stats.Key)
			m.helpOpen, m.notesOpen, m.notesScroll = false, true, 0
			if m.notes == nil && !m.notesFetching && m.fetchNotes != nil {
				m.notesErr = ""
				return m, m.notesCmd()
			}
			return m, nil
		}
		if m.helpOpen { // owns the keyboard until closed
			switch msg.String() {
			case "?", "esc":
				m.helpOpen = false
			case "up", "ctrl+p", "ctrl+k":
				m.scrollHelp(-1)
			case "down", "ctrl+n", "ctrl+j":
				m.scrollHelp(1)
			case "pgup":
				m.scrollHelp(-m.helpRows())
			case "pgdown", " ":
				m.scrollHelp(m.helpRows())
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			}
			return m, nil
		}
		if m.acctOpen {
			return m.acctKey(msg)
		}
		// ? opens help when it can't be meant as text: the box being typed
		// into (the message box when focused, else the search) is empty, as
		// on Claude Code's prompt. After text it's a ?.
		box := m.searchQuery() // spaces alone are no search, so ? is still help
		if m.chatFocus {
			box = m.chatInput.Value()
		}
		if msg.String() == "?" && box == "" && !m.prompting() {
			stats.Record("tui.help", stats.Key)
			m.helpOpen, m.helpScroll = true, 0
			return m, nil
		}
		// Alt+←/→ go back and forward through the sessions selected, on an
		// empty box as ? is; after text they move by word.
		if (k == "alt+left" || k == "alt+right") && (box == "" || wasHist) && !m.prompting() && m.historyKey(k) {
			return m, nil
		}
		if k == "^t u" && !m.prompting() {
			stats.Record("tui.account", stats.Key)
			return m.openAccounts()
		}
		// The popup waits behind rename/delete/prune prompts, so it never takes
		// their keys; once they close, it gets a fresh grace period.
		if m.updatedOpen { // "ccs updated itself": any key closes it; Enter and Esc do only that
			m.updatedOpen = false
			if k := msg.String(); k == "enter" || k == "esc" || m.tabQuestion() || m.heldKeysActive() { // over a question, no key goes on to the search
				return m, nil
			}
		}
		if m.updateOpen && m.prompting() {
			m.updateHeld = true
		} else if m.updateOpen {
			if m.updateHeld {
				m.updateHeld = false
				m.updateShownAt = time.Now()
			}
			if time.Since(m.updateShownAt) < updateKeyGrace {
				return m, nil
			}
			switch msg.String() {
			case "enter":
				if m.upgrade == nil {
					m.updateOpen = false
					return m, nil
				}
				m.updateOpen, m.autoInstalling = false, false
				if m.readyNow() { // installed already: just restart into it
					return m.restartIntoReady()
				}
				stats.Record("tui.update_install", stats.Key)
				return m, m.startInstall()
			case "esc":
				m.updateOpen = false
				m.dismissed = m.updateTo
				m.updateTo = ""
			case "ctrl+c":
				m.quitting = true
				return m, tea.Quit
			}
			return m, nil
		}
		if m.launchStep > 0 {
			switch msg.String() {
			case "tab":
				m.cycleAgent(1)
				return m, nil
			case "shift+tab":
				m.cycleAgent(-1)
				return m, nil
			case "right", "left":
				if m.launchStep == 1 { // the text boxes keep their arrows
					m.cycleAgent(map[string]int{"right": 1, "left": -1}[msg.String()])
					return m, nil
				}
			case "enter":
				v := strings.TrimSpace(m.launchInput.Value())
				if m.launchStep == 1 {
					m.launchStep = 2
					return m, nil
				}
				if m.launchStep == 2 {
					if !state.SessionName.MatchString(v) {
						m.errorMsg = "A session name is letters, digits, '.', '_' and '-'"
						return m, nil
					}
					m.launchName, m.launchStep = v, 3
					m.launchInput = sessions.LaunchPrompt("Brief: ", "")
					m.errorMsg = ""
					return m, nil
				}
				if v == "" {
					m.errorMsg = "Type its first prompt"
					return m, nil
				}
				a := m.launchAgentNow()
				m.launchStep, m.errorMsg = 0, ""
				if a.id != m.launchAgent {
					m.launchAgent = a.id
					saveSettings(m.settings())
				}
				m.note("Starting " + m.launchName + " (" + a.label + ")…")
				m.newest = newSession{name: m.launchName, at: m.lastKeyAt}
				return m, m.sessionCmd(launchCmd(launchOptsFor(a, m.launchName, v, m.launchCwd)))
			case "esc", "ctrl+c":
				m.launchStep = 0
				return m, nil
			}
			if m.launchStep == 1 {
				return m, nil // the agent row takes no text
			}
			var cmd tea.Cmd
			m.launchInput, cmd = editKey(m.launchInput, msg)
			return m, cmd
		}
		if m.renaming {
			switch msg.String() {
			case "enter":
				if m.isLive(m.promptID) {
					return m, m.renameLive(strings.TrimSpace(m.renameInput.Value()))
				}
				m.renameConversation(strings.TrimSpace(m.renameInput.Value()))
				return m, nil
			case "esc", "ctrl+c":
				m.renaming = false
				return m, nil
			}
			var cmd tea.Cmd
			m.renameInput, cmd = editKey(m.renameInput, msg)
			return m, cmd
		}

		if m.confirmStop != "" || m.confirmHandover != "" {
			return m, m.closeAnswer(msg.String())
		}
		if m.askTodos != nil { // a close held by open todos: the user says what to do with them
			return m, m.todosAnswer(msg.String(), prevKey)
		}

		// Handle switch confirmation mode
		if m.confirmSwitch != nil {
			return m.switchConfirmKey(msg.String())
		}

		// Clear error message on any keypress in normal mode
		if m.errorMsg != "" {
			m.errorMsg = ""
		}

		if k := msg.String(); k == "tab" || k == "shift+tab" {
			// Tab is only ever for the sessions that need you, then those
			// with a PR ready to merge, then any other open PR (tabNext);
			// Shift+Tab goes back. With none it says so and does nothing else.
			var id string
			var tier int
			var again, ok bool
			toWaiting, toPR := stats.Feature("tui.next_waiting"), stats.Feature("tui.next_pr")
			if k == "tab" && m.tabArrives() {
				stats.Record(toWaiting, stats.Key)
				m.landOn(m.selectedSession()) // its question or message box has the keys, as for any stop
				m.note("this one needs you: Tab again for the next")
				return m, nil
			}
			if k == "tab" {
				id, tier, again, ok = m.tabNext()
			} else {
				toWaiting, toPR = "tui.prev_waiting", "tui.prev_pr"
				id, tier, ok = m.tabPrev()
			}
			if ok {
				if tier >= attentionReady {
					stats.Record(toPR, stats.Key)
				} else {
					stats.Record(toWaiting, stats.Key)
				}
				same := id == m.selectedSession()
				m.landOn(id)
				switch {
				case same && tier < attentionReady:
					m.note("nothing else needs you")
				case again:
					m.note("that was the last one: Tab is back at the first")
				}
				return m, nil
			}
			m.note("nothing needs you")
			return m, nil
		}

		// A finished ! command's box: ^S offers to send its result to the
		// session it ran for, and the choice owns the keys until answered.
		// Only with the message box empty, so a message being written is
		// never touched.
		if m.run != nil && m.run.asking {
			if !m.runShown() || m.run.running {
				m.run.asking = false
			} else {
				return m, m.runKey(k)
			}
		}
		if k == "ctrl+s" && m.runSendable() {
			stats.Record("tui.run_send_ask", stats.Key)
			m.run.choice++
			m.run.asking = true
			return m, nil
		}

		if m.tabQuestionKey(k, msg) || m.boxGuard(k, prevKey) {
			return m, nil
		}

		if m.chatFocus && !chord {
			if m.questionWaiting() {
				switch k {
				case "esc":
					m.revealQuestion()
					return m, nil
				case "enter":
					m.errorMsg = "Answer the question first · esc to show it"
					return m, nil
				}
			}
			switch msg.String() {
			case "esc":
				if m.stopRun() { // a ! command's box: stop it, or close it
					return m, nil
				}
				// Never an interrupt, busy or not (that's ^X ^C): a stray
				// Esc meant to leave the box mustn't stop a running turn.
				m.chatFocus = false // out of the box, the session still selected; the next Esc walks up
				m.recoverReturned()
				return m, nil
			case "ctrl+b":
				// Claude Code's Ctrl+B while a Bash call runs; otherwise back a
				// character, as ever.
				if conv, busy := m.busySelected(); busy && m.turnRefusal(conv, turnBackground) == "" {
					stats.Record(turnBackground.stat, stats.Key)
					return m, m.turnCmd(conv, turnBackground)
				}
				var cmd tea.Cmd
				m.chatInput, cmd = editKey(m.chatInput, msg)
				return m, cmd
			case "ctrl+c":
				if m.run != nil && m.run.running && m.stopRun() {
					return m, nil // stops the command, not ccs
				}
			case "pgup", "pgdown":
				if m.runShown() {
					m.scrollRun(map[string]int{"pgup": -10, "pgdown": 10}[msg.String()])
					return m, nil
				}
			case "enter":
				if strings.TrimSpace(m.chatInput.Value()) == "" && len(m.filtered) > 0 {
					// Enter on an empty box opens the session itself.
					stats.Record("tui.open", stats.Key)
					m.chatFocus = false
					return m, m.openFromList(m.focusCmd(m.filtered[m.cursor].conv))
				}
				if m.selectedLive() {
					// Drafting during a suspected approval must never type into
					// its tab, including through the ! and / command paths.
					if conv := m.filtered[m.cursor].conv; m.waitSignal(conv) == waitPrompt && m.possibleApproval(conv) {
						m.errorMsg = "Not sent: check the prompt in its tab first"
						return m, nil
					}
					if cmd, done := m.commandLine(); done { // ! and / lines: only ever from a key pressed here
						return m, cmd
					}
				}
				stats.Record("tui.send", stats.Key)
				return m, m.sendCmd()
			case "up", "ctrl+p", "down", "ctrl+n", "shift+up", "shift+down", "ctrl+f", "ctrl+r", "ctrl+]", "ctrl+\\":
				// fall through to the list's handling below
			default:
				var cmd tea.Cmd
				m.chatInput, cmd = editBoxKey(m.chatInput, msg, &m)
				return m, cmd
			}
		}

		switch k {
		case "esc":
			// Esc on a nested session selects the session it's nested
			// under, one level a press, the search left as it is. At a
			// top-level session it clears the search, staying on the
			// session it found, or without one goes back to the top of
			// the list; Ctrl+C quits.
			if p := m.parentRow(m.cursor); p >= 0 {
				stats.Record("tui.esc_parent", stats.Key)
				m.cursor, m.previewScroll = p, 0
				m.selectionMoved()
				// Typing stays out of a live parent's message box, so
				// the next Esc walks on up rather than leaving the box.
				m.chatFocus = false
				return m, nil
			}
			if m.textInput.Value() != "" && len(m.filtered) > 0 {
				m.clearSearchKeepingSelection()
				m.chatFocus, m.searchPending = false, false
				return m, nil
			}
			if m.textInput.Value() != "" {
				m.textInput.SetValue("")
				m.updateFilter()
				m.firstSearchResult()
			}
			if m.cursor != 0 {
				m.cursor, m.previewScroll = 0, 0
				m.selectionMoved()
			}
			m.chatFocus = false // typing goes to the search, even when the top session is live
			return m, nil

		case "ctrl+c":
			if m.updating {
				m.errorMsg = "Update in progress - quitting now could leave it half-installed"
				return m, nil
			}
			m.quitting = true
			return m, tea.Quit

		case "enter":
			if len(m.filtered) == 0 {
				if m.orchBusy { // quitting would kill the set-up halfway
					return m, nil
				}
				if len(m.items) > 0 || m.textInput.Value() != "" { // a search that matches nothing: never a way out
					m.note("nothing to open: no session matches")
					return m, nil
				}
				m.quitting = true
				return m, tea.Quit
			}
			if m.orchBusy && m.filtered[m.cursor].conv.SessionID == m.orchID { // it's already being opened
				m.errorMsg = "Still opening the orchestrator..."
				return m, nil
			}
			if m.paneShown() { // its real pane is beside the list: the keys go there
				stats.Record("tui.real_pane_focus", stats.Key)
				return m, m.focusBorrowedCmd()
			}
			// Two steps on a session with a message box: this Enter puts typing
			// in the box, and Enter on the empty box goes to its tab. One waiting
			// on a menu or prompt has no box, so Enter goes straight there.
			// The search found it, and the keys now go to the session: the
			// search is cleared so the whole list is back, the session still
			// selected. An open clears it once the tab has opened instead
			// (searchAfterOpen), so a failed open keeps it.
			// Nor does one that may be waiting for approval: its message
			// couldn't be sent, and its tab is what to look at.
			if m.selectedLive() && !m.boxHidden() && !m.mayBeWaiting() {
				stats.Record("tui.box", stats.Key)
				m.clearSearchKeepingSelection()
				m.chatFocus = true
				return m, nil
			}
			if h, _, held := m.selectedHeld(); held { // answer it here (it's in its tab too)
				stats.Record("tui.held_pane", stats.Key)
				if len(h.Questions) == 0 {
					m.clearSearchKeepingSelection()
				}
				m.focusHeldPane(h)
				return m, nil
			}
			// A live session's tab is focused, not resumed again (resumeCmd checks).
			stats.Record("tui.open", stats.Key)
			return m, m.openFromList(m.resumeCmd(m.filtered[m.cursor].conv, false))

		case "ctrl+f":
			// Fork: resume into a new session id, leaving the original as is.
			if len(m.filtered) == 0 {
				return m, nil
			}
			if len(m.filtered) > 0 && m.filtered[m.cursor].conv.Kind == transcript.KindAgy {
				m.note("An agy session: agy doesn't support forking conversations")
				return m, nil
			}
			stats.Record("tui.fork", stats.Key)
			return m, m.openFromList(m.resumeCmd(m.filtered[m.cursor].conv, true))

		case "^x d":
			if m.refuseSubagent() || m.refuseNewRow() {
				return m, nil
			}
			if len(m.filtered) > 0 && m.filtered[m.cursor].conv.Kind == transcript.KindCodex {
				m.note("A Codex session: ccs leaves Codex's files alone (codex delete removes one)")
				return m, nil
			}
			if len(m.filtered) > 0 && m.filtered[m.cursor].conv.Kind == transcript.KindAgy {
				m.note("An agy session: ccs leaves agy's files alone")
				return m, nil
			}
			if len(m.filtered) > 0 {
				stats.Record("tui.delete", stats.Key)
				m.deleteConversation(m.filtered[m.cursor].conv)
			}
			return m, nil

		case "ctrl+r":
			stats.Record("tui.refresh", stats.Key)
			return m, m.refreshNow()

		case "^x e":
			if m.refuseSubagent() || m.refuseNewRow() {
				return m, nil
			}
			if len(m.filtered) > 0 {
				conv := m.filtered[m.cursor].conv
				if conv.Kind == transcript.KindCodex {
					m.note("A Codex session: rename it in Codex")
					return m, nil
				}
				if conv.Kind == transcript.KindAgy {
					m.note("An agy session: rename it in agy")
					return m, nil
				}
				// A running claude re-appends its own title and would undo ours:
				// it renames itself, by the /rename ccs types into its tab.
				title := conv.Title
				if m.isLive(conv.SessionID) {
					if why := m.renameRefusal(conv, "/rename"); why != "" {
						m.note(why)
						return m, nil
					}
					title = cmpOr(m.rcName(conv), title)
				}
				stats.Record("tui.rename", stats.Key)
				m.renaming = true
				m.promptID = conv.SessionID
				m.renameInput = newTextBox()
				m.renameInput.Prompt = "Rename: "
				m.renameInput.Width = 50
				m.renameInput.SetValue(title)
				m.renameInput.Focus()
				m.renameInput.Cursor.SetMode(cursor.CursorStatic)
				return m, nil
			}
			return m, nil

		case "^x x":
			if m.refuseSubagent() || m.refuseNewRow() {
				return m, nil
			}
			if len(m.filtered) > 0 && m.filtered[m.cursor].conv.Kind == transcript.KindCodex {
				m.note("A Codex session: ccs only prunes Claude's transcripts")
				return m, nil
			}
			if len(m.filtered) > 0 && m.filtered[m.cursor].conv.Kind == transcript.KindAgy {
				m.note("An agy session: ccs only prunes Claude's transcripts")
				return m, nil
			}
			if len(m.filtered) > 0 {
				stats.Record("tui.prune", stats.Key)
				return m, m.shrinkCmd(m.filtered[m.cursor].conv)
			}
			return m, nil

		case "up", "ctrl+p", "down", "ctrl+n":
			if m.step(map[bool]int{true: -1, false: 1}[k == "up" || k == "ctrl+p"]) {
				m.previewScroll = 0
				m.selectionMoved()
			}
			return m, nil

		case "ctrl+]", "ctrl+\\": // next / previous search hit
			stats.Record("tui.hit_jump", stats.Key)
			m.jumpHit(msg.String() == "ctrl+]")
			return m, nil

		case "pgup":
			m.previewScroll = min(m.previewScroll+10, m.maxPreviewScroll()) // back
			return m, nil

		case "pgdown":
			m.previewScroll = max(0, m.previewScroll-10) // forward
			return m, nil

		case "shift+down": // the Jump to bottom bar's key
			stats.Record("tui.jump_bottom", stats.Key)
			m.previewScroll = 0
			return m, nil

		case "shift+up": // the oldest message
			stats.Record("tui.jump_top", stats.Key)
			m.previewScroll = math.MaxInt / 4 // previewNeed: build back to the first message
			m.previewScroll = m.maxPreviewScroll()
			return m, nil

		}
		if chord { // a ^X chord no action took never edits a text box
			return m, nil
		}
	}

	// Anything else (e.g. a Ctrl+V paste's result) is for the input that has
	// the keyboard: never a box hidden under a popup or form.
	var cmd tea.Cmd
	if _, isKey := msg.(tea.KeyMsg); !isKey {
		if in := m.keyboardBox(); in != nil {
			before := in.Value()
			*in, cmd = editKey(*in, msg)
			if in.Value() != before { // a paste, never a blink tick
				if in == &m.paletteInput {
					m.selectPalette(m.paletteShown(), 0)
				} else if in == &m.linksInput {
					m.linksNavigating, m.popChord = false, false
					m.linksCursor, m.linksTop, m.linksSub = 0, 0, 0
				} else if m.decs != nil && in == &m.decs.input {
					m.decs.chord, m.decs.note = false, ""
					m.findDecisions()
				} else if m.binPop != nil && in == &m.binPop.input {
					m.binPop.cursor, m.binPop.top = 0, 0
				} else if m.prScr != nil && in == &m.prScr.filter {
					cmd = tea.Batch(cmd, m.screenFilterChanged())
				}
			}
			return m, cmd
		}
		if m.keyboardOwned() {
			return m, nil // a popup with no text box has the keyboard
		}
		switch {
		case m.renaming:
			m.renameInput, cmd = editKey(m.renameInput, msg)
			return m, cmd
		case m.launchStep > 1:
			m.launchInput, cmd = editKey(m.launchInput, msg)
			return m, cmd
		case m.chatFocus:
			m.chatInput, cmd = editKey(m.chatInput, msg)
			return m, cmd
		}
		if m.tabQuestion() || m.prompting() || m.heldKeysActive() {
			return m, nil // a question with no box open: a paste isn't an answer, nor a search
		}
	}
	if m.needs != nil {
		return m, nil // no search to type into
	}
	prevValue := m.textInput.Value()
	m.textInput, cmd = editKey(m.textInput, msg)
	if m.textInput.Value() != prevValue {
		if prevValue == "" {
			stats.Record("tui.search", stats.Key) // a search begun, never its words
		}
		// An incomplete pattern keeps the last valid results. Keep their
		// selection and reading position too, until the query is valid.
		if p := patternFor(sessionQuery(m.searchQuery()).Free()); p == nil || p.err == nil {
			m.updateFilter()
			m.firstSearchResult()
		}
	}
	return m, cmd
}

// View draws the current screen, then any popup on top. Popups are overlaid
// here, not by each screen, so every screen (and any added later) shows them.
func (m model) View() string {
	return m.cachedView(m.drawView)
}

// drawView draws the frame View hands out.
func (m model) drawView() string {
	screen := m.viewScreen()
	bandAbove := m.listOnly() // the band pane draws the whole hint (borrowBandLines)
	if (m.resizing || m.chording() && m.chordOver()) && !bandAbove {
		rows := m.chordHint(m.width)
		if m.resizing {
			rows = m.resizeHint(m.width)
		} // the rows the shared top row had no room for
		lines := strings.Split(screen, "\n")
		for i := 1; i < len(rows) && i < len(lines); i++ {
			lines[i] = rows[i]
		}
		screen = strings.Join(lines, "\n")
	}
	if m.tabs != nil && !m.sessionScreen() {
		screen = m.linksPopup()
		m.linksOpen = false // already drawn full screen, leave other overlays above it
	}
	for _, p := range m.overPopups() {
		if p.open {
			screen = overlayCentre(screen, p.draw(m), m.width, m.height)
		}
	}
	return paint(clampFrame(screen, m.width, m.height)) // the light theme or NO_COLOR (theme.go)
}

// clampFrame keeps the frame inside the terminal, whatever drew it: a row
// that wraps or one too many scrolls the screen, which takes the title row
// off the top and leaves stale rows behind. A tab left in a row (text laid
// out without expandTabs) becomes one space: StringWidth counts a tab as no
// cell while the terminal skips to the next tab stop, so it would tear the
// row however wide it was counted.
func clampFrame(s string, w, h int) string {
	if w <= 0 || h <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	lines = lines[:min(len(lines), h)]
	for i, l := range lines {
		if strings.Contains(l, "\t") {
			l = strings.ReplaceAll(l, "\t", " ")
			lines[i] = l
		}
		if ansi.StringWidth(l) > w {
			lines[i] = ansi.Truncate(l, w, "") + "\033[0m"
		}
	}
	return strings.Join(lines, "\n")
}

type popup struct {
	mouse popupTargets
	open  bool
	draw  func(model) string // a method expression, so listing popups copies no model
}

// overPopups is every popup, bottom first: View draws them in this order,
// and popupOpen checks them.
// popupOpen: a popup is open; it takes the keys and the wheel.
func (m model) popupOpen() bool {
	return slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open })
}

// keyboardBox is the text box inside whatever popup, form or menu has the
// keyboard, for messages that aren't keys (a Ctrl+V paste's result): the
// setup form's focused field, the links filter, or the held menu's Other or
// note box. Nil when none of those has it.
func (m *model) keyboardBox() *textinput.Model {
	switch {
	case m.prBatch != nil: // over the popup or screen whose box that would be
		return nil
	case m.back != nil:
		if m.back.sending {
			return nil
		}
		return &m.back.box
	case m.setup != nil:
		if m.setup.step == setupForm && m.setup.focus >= 0 && m.setup.focus < len(m.setup.fields) {
			return &m.setup.fields[m.setup.focus]
		}
		return nil
	case m.linksOpen && isListTab(m.linksTab) && m.listPop == nil:
		return nil // only why it has no lists
	case m.linksOpen && !m.sessionScreen():
		return &m.linksInput
	case m.prScr != nil && m.prScr.review != nil && !m.popupOpen():
		if m.prScr.review.asking {
			return nil // y or n is awaited
		}
		return &m.prScr.review.box // a pasted review lands in its box
	case m.prScr != nil && m.prScr.filtering && !m.popupOpen():
		return &m.prScr.filter
	case m.paletteOpen:
		return &m.paletteInput
	case m.decs != nil:
		return &m.decs.input
	case m.binPop != nil:
		return &m.binPop.input
	}
	if h, _, ok := m.selectedHeld(); ok && m.heldKeysActive() {
		if mn := m.menus[h.ID]; mn != nil && mn.editing != boxNone {
			return &mn.box
		}
	}
	return nil
}

// keyboardOwned: a popup or form with no text box of its own has the
// keyboard, so nothing typed or pasted may reach a box beneath it.
func (m model) keyboardOwned() bool {
	return m.prScr != nil && !m.prompting() && !(m.needsSession() && m.prScr.pane) || slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open })
}

// popupOver: a popup is drawn over the screen, so the keys are its own.
func (m model) popupOver() bool {
	return slices.ContainsFunc(m.overPopups(), func(p popup) bool { return p.open })
}

func (m model) overPopups() []popup {
	return m.popupStack(m.offerShown())
}

// The orchestrator offer waits until the rest of the stack is clear.
// Use the same popup list for that check and for drawing it.
func (m model) popupStack(offer bool) []popup {
	return []popup{
		{nil, m.updateOpen && !m.prompting(), model.updatePopup}, // first three (reportPopups): waitReason skips them
		{nil, m.updatedOpen, model.updatedPopup},
		{model.webAwayTargets, m.away.open, model.awayPopup}, // a restart brings it back (uiState.Away)
		{model.webUsageTargets, m.usage.open, model.usagePopup},
		{nil, m.acctOpen, model.acctPopup},
		{model.webHelpTargets, m.helpOpen, model.helpPopup},
		{model.webNotesTargets, m.notesOpen, model.notesPopup},
		{model.webLinksTargets, m.linksOpen && !m.sessionScreen(), model.linksPopup},
		{nil, m.autoFocusOpen, model.focusPopup},
		{nil, m.notifyOpen, model.notifyPopup},
		{nil, m.webMenuOpen, model.webMenuPopup},
		{nil, m.rcOpen, model.rcPopup},
		{nil, m.serveQROpen, model.serveQRPopup},
		{nil, m.setup != nil, model.serveSetupPopup},
		{nil, len(m.reopen) > 0, model.reopenPopup},
		{nil, m.reorgPlan != nil, model.reorgPopup},
		{nil, offer, model.orchestratorPopup},
		{nil, m.prefs != nil, model.preferencesPopup}, {nil, m.paletteOpen, model.palettePopup},
		{model.webDecisionsTargets, m.decs != nil, model.decPopup},
		{model.webBinTargets, m.binPop != nil, model.binPopupView},
		{model.webBatchTargets, m.prBatch != nil, model.batchPopup},
		{nil, m.back != nil, model.backPopup},
	}
}

// keyRule is how ccs decides between a single key and a ^X chord, at the
// top of the ? popup and --help: a single key does something now and leaves
// nothing behind; a chord changes something that stays. docs/internals/keys.md says why.
var keyRule = []string{
	"Use ^X then a key for actions on the selection and ^T then a letter for",
	"views and tools. ^Y opens what needs you and ^G opens your PRs.",
	"Some actions run immediately. ^X M can merge a PR or turn on auto-merge",
	"without asking. Merging marked PRs always asks first.",
	"^Z takes back the last action when an undo is available.",
}

// Compact key labels, shared by every hint so they stay consistent.
const (
	keyEnter   = "enter" // words, not ⏎ ⇥: those draw wider than a cell in some fonts
	keyTab     = "tab"
	keyBackTab = "⇧tab"
	keyEsc     = "esc"
)

// shortcuts is the keys that do something right now on the list, for the
// ? popup: whether a conversation is selected and live, and whether the
// message box has focus. An entry with no key is a group's heading; a
// heading with nothing under it is left out.
func (m model) shortcuts() [][2]string {
	m.helpOpen = false // Describe the focus underneath help.

	var out [][2]string
	add := func(on bool, k, what string) {
		if on {
			out = append(out, [2]string{k, what})
		}
	}
	group := func(title string) {
		if n := len(out); n > 0 && out[n-1][0] == "" {
			out = out[:n-1]
		}
		out = append(out, [2]string{"", title})
	}
	if m.needsSession() && !m.prScr.filtering {
		return m.needsShortcuts()
	}
	if m.prScr != nil {
		return m.prScreenShortcuts()
	}

	sel := len(m.filtered) > 0
	// Match resumeCmd and the rename and delete handlers. A row may
	// represent a launch, an unwritten session or a child transcript.
	var fork, manage bool
	if sel {
		c := m.filtered[m.cursor].conv
		local := !isCloudRow(c) && !isLaunchRow(c) && !isNewRow(c) && c.Kind != transcript.KindSubagent
		fork = local && c.Kind != transcript.KindAgy
		manage = local && c.Kind != transcript.KindAgy && c.Kind != transcript.KindCodex
	}
	live := sel && m.selectedLive()
	pinned := sel && m.pinIndex(m.filtered[m.cursor].conv.SessionID) >= 0

	group("moving around")
	add(len(m.filtered) > 1, "↑↓ ^P/N", "move through the list")
	add(sel, "pgup/dn", "scroll the conversation (the mouse wheel too)")
	add(sel, "shift+↑↓", "oldest / newest message (or click Jump to bottom)")
	add(sel, "^] ^\\", "with a search typed: the next / previous hit in the conversation")
	add(!m.chatFocus && !m.heldKeysActive(), "type", "search: words in any order, \"a phrase\", or a pattern (api.*|web)")
	add(!m.chatFocus && !m.heldKeysActive(), "is: pr: in:", "narrow the search with filters: is:busy pr:ready age:<1d, -is:x not")
	switch nested := sel && m.parentRow(m.cursor) >= 0; {
	case !m.chatFocus && nested:
		add(true, keyEsc, "select the session this one is nested under (again: its parent, then the search)")
	case !m.chatFocus && m.textInput.Value() != "":
		add(true, keyEsc, "clear the search, staying on its session; with none typed, back to the top")
	}

	group(helpSession)
	switch {
	case m.chatFocus:
		add(true, keyEnter, "send the message; on an empty box, go to its tab")
		add(true, keyEsc, "leave the message box, keeping the session selected, busy or not (a command's output: stop it, or close it)")
		if conv, busy := m.busySelected(); busy && m.turnRefusal(conv, turnBackground) == "" {
			add(true, "ctrl+b", "move the command it's running to the background: Ctrl+B in its tab, as Claude Code's own")
		}
		add(true, "^V", "paste a screenshot from the clipboard into the message")
		add(true, "!cmd", "type !cmd into the session's tab, so its CLI runs it in its own shell mode, busy or idle, never refused (on a menu it waits until that clears); when it can't be typed at all, it runs here in ccs instead, its output above the box (PgUp/PgDn scroll)")
		add(m.runSendable(), "^S", "send the finished command's result to the session it ran for: o with its output, e the exit code only")
		add(true, "/cmd", "type a slash command into the session's tab, so Claude Code runs it (only while it's idle)")
		add(true, "!! //", "send a line starting ! or / as an ordinary message")
	case m.heldKeysActive() && m.heldPermissionShown():
		add(true, "↑↓ j k", "a permission prompt: move over its rows, as in its tab")
		add(true, keyEnter+" 1-9", "send the highlighted row, or that row, at once: yes, yes and don't ask again, or no")
		add(true, "A D", "yes or no at once")
		add(true, "pgup/dn", "read a long command or choice in full, then esc to return to the choices")
		add(true, "no", "its box says what Claude should do instead; enter sends it (empty: just no), esc closes it")
		add(true, keyEsc+" ←", "back to the list ("+keyEnter+" or → returns to the menu)")
		add(true, "^P ^N", "move the list from here; a key the menu doesn't use does nothing (to search: esc, then type)")
	case m.heldKeysActive():
		add(true, "↑↓ j k", "a question: move over its options and Other… (on Other… only ↑↓ move)")
		add(true, "1-9", "a question: highlight that option (a pick-any one: tick it)")
		add(true, keyEnter, "a question: pick the highlighted option and send it, or what you typed on the Other… row")
		add(true, "type", "on the Other… row: your own answer, in place (n, digits and space are letters there; a pick-any question counts it as ticked)")
		add(true, "space", "a pick-any question: tick or untick; enter confirms")
		add(true, "n", "a note on this question's answer, sent with it (empty removes it); a single-select question's note also chooses the highlighted option")
		add(true, "←", "back a question, keeping your answers, and from the first back to the list (several end on a review: enter submits)")
		add(!m.heldPreviewScrolls(), "pgup/dn", "read a long question or highlighted option (the mouse wheel over it too), then esc to return to the choices")
		add(m.heldPreviewScrolls(), "pgup/dn", "a preview taller than its box: scroll it (the mouse wheel over it too); it starts at the top for each option")
		add(true, keyEsc, "back to the list, keeping your answers ("+keyEnter+" or → returns to the menu)")
		add(true, "^P ^N", "move the list from here; a key the menu doesn't use does nothing (to search: esc, then type)")
	case live && m.boxHidden() && m.textInput.Value() != "" && len(m.heldPrompt[m.filtered[m.cursor].conv.SessionID].Questions) > 0:
		add(true, keyEnter, "answer the question here, keeping the search (esc returns to it)")
	case live && m.boxHidden() && m.heldPrompt[m.filtered[m.cursor].conv.SessionID].ID != "":
		add(true, keyEnter+" →", "answer the prompt ccs holds for it, here: its question's menu, or its permission menu (yes, yes and don't ask again, no); it's in its tab too, and the first answer wins. Enter from a search clears the search first")
	case live && m.boxHidden():
		add(true, keyEnter, "go to its tab to answer it")
	case live:
		add(true, keyEnter, "type in its message box (a search typed is cleared, the session kept selected); enter again on the empty box goes to its tab")
		add(true, "^V", "paste a screenshot from the clipboard into a message to it")
	default:
		add(sel, keyEnter, "resume it with its agent, in a new tab in tmux or iTerm")
	}
	add(fork, "^F", "fork it: a new session with the same history, in a new tab")
	add(sel, "^O", "its PRs, its lists to read, links and artifacts")
	add(sel, "^O "+keyEnter, "focus the selected PR conversation, description, diff or actions")
	add(sel, "^O ^X M", "on a PR row there: merge, auto-merge, or asks in red to merge as admin")
	add(sel, "^O space", "on a ready PR there: mark it to merge with others (or ^X space)")
	add(sel, "^O ^X A", "in its PRs tab: mark every ready PR; ^X M merges the marked ones")
	add(sel, "^O ^X D", "on a PR row there: turn it to a draft, or back to ready")
	add(sel, "^O ^X C", "on a PR row there: close it, or reopen a closed one; ^Z takes it back")
	add(sel, "^O ^X O", "on a PR row there: open it in the browser")
	add(sel, "^O ^X S", "on a PR row there: go to the session that owns it")

	group(helpSessionX)
	if id, name, ok := m.foldOwner(m.cursor); sel && ok {
		add(!m.showingClosed(id), "^X C", "show the closed sessions"+foldWhere(name))
		add(m.showingClosed(id), "^X C", "hide the closed sessions"+foldWhere(name))
	}
	add(sel && m.marks != nil && !pinned, "^X P", m.pinHelp())
	add(pinned, "^X P", "unpin it")
	add(!m.chatFocus && pinned && (m.pinBeside(-1) >= 0 || m.pinBeside(1) >= 0), "Alt+↑↓", "move it among the pinned sessions"+m.pinsWhere())
	add(sel, "^X O", "go to its tab, even while its question has the keys")
	add(manage && !live, "^X E", "edit its name, as /rename does")
	add(manage && live && m.renameTyped(m.filtered[m.cursor].conv), "^X E", "edit its name: ccs types /rename into its tab (only while it's idle)")
	add(sel && m.headerCollapsed, "^X F", "show its details and agent usage (or click the line)")
	add(sel && !m.headerCollapsed, "^X F", "hide its details, leaving the summary line (or click the line)")
	add(len(m.filtered) > 0, "^X Y", "copy its last reply; drag over the conversation to copy any text")
	add(manage, "^X X", "shrink its file, keeping the dialogue, not /rewind; ^Z undoes it")
	if sel {
		id := m.filtered[m.cursor].conv.SessionID
		if what := m.closeShortcut(); what != "" {
			add(true, "^X K", what)
		}
		// The turn keys, each only while it works now (turnRefusal).
		conv := m.filtered[m.cursor].conv
		add(m.turnRefusal(conv, turnInterrupt) == "", "^X ^C", "interrupt its turn now, Ctrl held for both keys: Esc in its tab, as Claude Code's own Ctrl+C (no y/n; your draft stays). Esc never interrupts, ^X Esc included, so a quick Esc Esc only leaves the box and walks up; ^X C without Ctrl is the closed fold")
		add(m.turnRefusal(conv, turnSendNow) == "", "^X S", "send its queued message now: Claude Code's ^X ^S (or ctrl+enter), pressed in its tab")
		add(m.restartable(id), "^X R", "restart it (Claude Code, Codex or agy) at once: stop it, mid-turn too, then resume this conversation in a new tab with the same flags")
		add(m.handoverable(id), "^X W", "hand it all to its parent, then close it; ^Z resumes it (asks mid-task)")
		add(m.switchRefusal(conv) == "", switchHint, "carry it on in another agent (Claude, Codex or Gemini): closes it, then starts that agent with the same name and folder, briefed with a handover; the new one gets the brief, not its memory, and takes its place, children and PRs; asks first")
	}
	add(true, "^X B", "go back through sessions you messaged")
	add(manage, "^X D", "delete it: into the bin for 30 days (ccs bin), ^Z brings it back")
	add(sessions.CanOpenTabs(), "^X N", "start a new session in an iTerm tab or tmux window, in this one's folder: pick Claude, Codex or Gemini (agy) with ←/→ or tab, then its name and brief")

	group("^T then a letter: view and tools")
	add(true, "^T E", "agent allowances and Claude session estimates")
	add(true, "^T Z", "the bin: bring back a deleted conversation, or an original")
	add(sessions.CanOpenTabs(), "^T O", "open the orchestrator, setting one up if there is none")
	add(sessions.CanOpenTabs(), "^T J", "put the tabs of live sessions in list order (iTerm needs its Python API on)")
	add(m.reorgBusy == "", "^T M", "move sessions into topics: Sonnet plans, you accept or drop it")
	add(m.checkLatest != nil, "^T N", "the newest ccs now: look for a newer release and install it, or restart into one installed already")
	add(true, "^T D", "decisions: what you and agents chose in any session, and why")
	add(true, "^T H", "what needs you, got stuck and got done while you were away")
	add(true, "^T C", "settings: find and change preferences")
	add(true, paletteKey, "commands: find any action by typing, and run it")
	add(m.profileStop == nil, "^T Q", "record a CPU profile, for when ccs feels slow")
	add(m.profileStop != nil, "^T Q", "stop recording and save the CPU profile")
	add(true, "^T U", "agent accounts and Claude switching")

	group("ccs")
	add(true, "^R", "refresh sessions, PRs and allowance now; check for an update")
	add(true, "^Y", "all that needs you in one list, to answer, reply to or merge")
	add(true, "^G", "open PRs, human approvals, conversation, description, diff and actions")
	add(true, keyTab, "needs you (question, asked, stuck, unread), then ready PRs, open PRs")
	add(true, keyBackTab, "the same, backwards")
	add(len(m.hist.entries) > 1, historyKeys, "back / forward through the sessions you selected (on an empty box)")
	if i := m.undoNext(); i >= 0 {
		add(true, "^Z", "undo: "+m.undos[i].what+" (within 10 minutes; again for the change before)")
	}
	add(true, "^L", "what changed in each ccs release")
	add(true, "?", "this help, from an empty search or message box (after text it's a ?)")
	add(true, "^C", "quit")
	return out
}

// headerLine drops settings before help, and help before cutting a notice.
func headerLine(width int, title string, toggles []string) string {
	right := func(h string) string {
		if len(toggles) == 0 {
			return h
		}
		return strings.Join(toggles, "  ") + "   " + h
	}
	fits := func(t, h string) bool { return ansi.StringWidth(t)+1+ansi.StringWidth(h) <= width }
	hint := hints("?", "help")
	for len(toggles) > 0 && !fits(title, right(hint)) { // before the title is cut, the last first
		toggles = toggles[:len(toggles)-1]
	}
	help := right(hint)
	if !fits(title, help) {
		return ansi.Truncate(title, width, "…") + "\033[0m"
	}
	pad := max(width-ansi.StringWidth(title)-ansi.StringWidth(help), 1)

	return title + strings.Repeat(" ", pad) + "\033[90m" + help + "\033[0m"
}

// toggleHint is a mode's key, name and state for the header: grey, with
// only "on" in green, so the modes that are on stand out.
// chordXPairs and chordTPairs are the hints while ^X or ^T waits for its
// second key: each key and what it does, never a mode's on/off (that shows
// when no chord is pending). Every "^x <key>" and "^t <letter>" Update
// handles is in its list, in order, but ^T Y, which is ^Y now;
// TestEveryChordHasAHint checks it.
var (
	chordXPairs = []string{switchLetter, "another agent", "B", "back", "C", "closed", "D", "delete", "E", "edit name", "F", "details", "K", "close", "N", "new", "O", "its tab", "P", "pin", "R", "restart", "S", "send now", "W", "hand over", "X", "prune", "Y", "copy reply", "^C", "interrupt"}
	chordTPairs = []string{"C", "settings", "D", "decisions", "E", "agent usage", "F", "commands", "H", "while away", "J", "tab order", "M", "topics", "N", "newest ccs", "O", "orchestrator", "Q", "profile", "U", "account", "Z", "bin"}
)

// chordHint is the hint for a pending chord: its prefix, then what each
// second key does, wrapped to width, never dropping a key. The first
// row replaces the title, so the layout keeps its
// height; View draws any more over the top of the list until the chord ends.
func (m model) chordHint(width int) []string {
	prefix, what, pairs := "^X", "session", chordXPairs
	if m.needsSession() && m.prScr.filtering && m.chordX {
		return wrapIndent("^X ", "\033[90m", strings.TrimSpace(ansi.Strip(m.markHints())), width)
	}
	if m.needsSession() {
		i := slices.Index(pairs, "P")
		pairs = append(slices.Clone(pairs[:i]), pairs[i+2:]...)
	}
	if m.chordT {
		prefix, what, pairs = "^T", "view, tools", chordTPairs
		if m.prScr != nil && m.needs == nil { // the PR screen has no other
			pairs = []string{"C", "settings"}
		}
	}
	rows := []string{"  \033[1;36m" + prefix + "\033[0m \033[90m" + what + ":"}
	for i := 0; i+1 < len(pairs); i += 2 {
		h := hints(pairs[i], pairs[i+1])
		if last := rows[len(rows)-1]; ansi.StringWidth(last)+2+ansi.StringWidth(h) > width && ansi.StringWidth(last) > 2 {
			rows = append(rows, "\033[90m ")
		}
		rows[len(rows)-1] += " " + h + " "
	}
	for i := range rows {
		if ansi.StringWidth(rows[i]) > width { // one pair wider than the terminal
			rows[i] = ansi.Truncate(rows[i], max(width-1, 1), "…")
		}
		rows[i] += "\033[0m"
	}
	return rows
}

func toggleHint(key, label string, on bool) string {
	state := "off"
	if on {
		state = "\033[32mon\033[90m"
	}
	return "\033[1m" + key + "\033[22m " + label + " " + state
}

// hints renders key/label pairs as "enter resume  ^F fork", keys in bold so
// "enter update" reads as key then action.
func hints(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, "\033[1m"+pairs[i]+"\033[22m "+pairs[i+1])
	}
	return strings.Join(parts, "  ")
}

// helpPopup lists the shortcuts that apply now; ? or Esc closes it.
// hitGlyph marks the count of messages matching the search (HITS).
const hitGlyph = "⌕"

// pinGlyph marks a pinned session on its title line.
const pinGlyph = "⚑"

// renameTypedMsg is how typing /rename into a running session went.
type renameTypedMsg struct{ note string }

// renameTyped: conv is one ccs can type /rename into, once it's idle.
func (m model) renameTyped(conv transcript.Conversation) bool {
	_, bg := m.bg[conv.SessionID]
	return conv.Kind != transcript.KindCodex && conv.Kind != transcript.KindAgy && conv.Kind != transcript.KindSubagent &&
		!bg && m.hostedApp(conv.SessionID) == ""
}

// renameRefusal says why ccs can't type text, a /rename, into conv now, or "".
func (m model) renameRefusal(conv transcript.Conversation, text string) string {
	if why := m.slashRefusal(conv, text); why != "" {
		return why
	}
	if st := m.chatStatus[conv.SessionID].Status; st != "idle" {
		return "/rename needs " + m.sessionName(conv) + " idle; it's " + cmpOr(st, "not reporting a status")
	}
	return ""
}

// renameLive renames the running session being renamed: ccs types /rename
// into its tab, as the message box types any slash command. When it can't be
// typed now the prompt stays open, name and all, and the note says why.
func (m *model) renameLive(name string) tea.Cmd {
	conv, ok := m.promptConv()
	if !ok || name == "" || name == cmpOr(m.rcName(conv), conv.Title) {
		m.renaming = false
		return nil
	}
	text := "/rename " + name
	if why := m.renameRefusal(conv, text); why != "" {
		m.note(why)
		return nil
	}
	m.renaming, m.sending = false, true
	id, label := conv.SessionID, m.sessionName(conv)
	pid, unverified := m.livePIDs[id], m.unverified[id]
	m.note("Typing " + text + " into " + label + "'s tab…")
	return func() tea.Msg {
		if note, err := typeSlashNow(pid, id, label, text, unverified, nil); err != nil {
			return renameTypedMsg{note}
		}
		return renameTypedMsg{"✓ typed " + text + " into " + label + "'s tab: its new name shows here once it has run"}
	}
}

// legendLines is the ? help's key to every count's glyph, two lines so the
// popup stays short: the title row's hits, then the PR counts (prCell), in
// the order a row shows them. Every count the list draws
// has a glyph, so none is a bare number.
func legendLines() string {
	item := func(glyph, colour, what string) string {
		return "\033[" + colour + "m" + glyph + "\033[0m " + what
	}
	pr := func(group int, what string) string {
		glyph, colour := prMark(group)
		return item(glyph, colour, what)
	}
	return "\033[90mstate:\033[0m   " + strings.Join([]string{
		item(waitGlyph, waitColour, "waiting on you"),
		item(askedGlyph, askedColour, "asked something"),
		item(stuckGlyph, stuckColour, "stuck"),
		item(busyGlyph, busyColour, "working"),
		item(doneGlyph, doneColour, "done, unread"),
		item(idleGlyph, idleColour, "idle"),
		item(closedGlyph, closedColour, "not running"),
	}, "  ") + "\n\033[90mcounts:\033[0m  " + strings.Join([]string{
		item(hitGlyph, "36", "search hits"),
		item(todoGlyph, todoColour, "open todos keeping it running"),
		item(pinGlyph, pinnedSection.colour, "pinned"),
	}, "  ") + "\n\033[90mPRs:\033[0m     " + strings.Join([]string{
		pr(github.PRReady, "ready"),
		pr(github.PRFix, "needs you"),
		pr(github.PRWaiting, "waiting"),
		pr(prDraft, "draft"),
		pr(github.PRMerged, "merged (in the details)"),
	}, "  ")
}

// helpWidth is the ? popup's text width: the screen less its border,
// padding and a column clear either side, so no entry is ever cut at the side.
func (m model) helpWidth() int {
	if one := min(max(m.width-8, 30), 112); m.width < helpTwoFrom || len(m.helpColumn(one)) <= m.helpRows() {
		return one
	}
	return min(m.width-8, 190)
}

// helpTwoFrom is the screen width from which ? takes two columns, when it
// wouldn't fit in one.
const helpTwoFrom = 158

// helpRows is how many of helpLines the popup shows at once: the screen
// less the title row overlayCentre keeps clear, the border, the popup's
// title and its footer, so the box always fits and its footer shows.
func (m model) helpRows() int { return max(m.height-7, 3) }

// helpLines is everything the ? popup lists, no line wider than width: in
// two columns once width is more than one takes (helpWidth).
func (m model) helpLines(width int) []string {
	if width <= helpTwoFrom-9 {
		return m.helpColumn(width)
	}
	const gap = " \033[90m│\033[0m "
	col := (width - ansi.StringWidth(gap)) / 2
	out, groups, foot := m.helpTop(width), m.helpGroups(col), m.helpFoot(width)
	// The groups stay whole and in order, the rule over the right-hand ones:
	// the split that comes out shortest.
	joined := func(gs [][]string) []string {
		var out []string
		for i, g := range gs {
			if i > 0 {
				out = append(out, "")
			}
			out = append(out, g...)
		}
		return out
	}
	var left, right []string
	for i := 1; i <= len(groups); i++ {
		l, r := joined(groups[:i]), joined(append([][]string{helpRule(col)}, groups[i:]...))
		if left == nil || max(len(l), len(r)) < max(len(left), len(right)) {
			left, right = l, r
		}
	}
	for i := range max(len(left), len(right)) {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		out = append(out, padRight(l, col)+gap+r)
	}
	return append(out, foot...)
}

// helpColumn is helpLines in one column.
func (m model) helpColumn(width int) []string {
	out := append(m.helpTop(width), helpRule(width)...)
	for _, g := range m.helpGroups(width) {
		out = append(append(out, ""), g...)
	}
	return append(out, m.helpFoot(width)...)
}

// helpTop is what goes over the keys: anything damaged, and what the list's
// symbols mean.
func (m model) helpTop(width int) []string {
	var out []string
	for _, d := range m.damaged { // first: the header sends them here for it
		out = append(out, wrapIndent("", "\033[33m", d.Text(), width)...)
		out = append(out, "")
	}
	for _, l := range strings.Split(legendLines(), "\n") { // before the keys: the list is unreadable without it
		out = append(out, wrapIndent("", "", l, width)...)
	}
	return append(out, "")
}

// helpRule is keyRule wrapped to width: a paragraph to read, so not dim.
func helpRule(width int) []string {
	var out []string
	for _, l := range keyRule {
		out = append(out, wrapIndent("", "", l, width)...)
	}
	return out
}

// runningKeys are the keys that need a running session, by their group in
// shortcuts, with a few words each: ? lists those that don't work now too,
// dimmed, so they never look as if they had gone.
var runningKeys = map[string][][2]string{
	helpSession: {
		{"!cmd", "in its message box: run a shell command in the session"},
		{"/cmd", "in its message box: type a slash command into it, while it's idle"},
		{"!! //", "in its message box: send a line starting ! or / as a message"},
	},
	helpSessionX: {
		{"^X K", "close it (only Claude gets a final turn)"},
		{"^X R", "restart it in a new tab, the same conversation"},
		{"^X B", "back through sessions you messaged"},
		{"^X W", "hand it all to its parent, then close it"},
		{switchHint, "carry it on in another agent"},
		{"^X ^C", "while it's working: interrupt it"},
		{"^X S", "while it's writing: send its queued message now"},
	},
}

const (
	helpSession  = "this session"
	helpSessionX = "^X then a key: this session"
)

// helpGroups is each group of shortcuts, its heading first, no wider than
// width.
func (m model) helpGroups(width int) [][]string {
	var out [][]string
	has := map[string]bool{}
	keys := m.shortcuts()
	for _, s := range keys {
		has[s[0]] = true
	}
	add := func(k, what, on, style string) {
		g := &out[len(out)-1]
		prefix := on + fmt.Sprintf("%-8s", k) + "\033[0m "
		if ansi.StringWidth(prefix) > 9 { // a key wider than its column gets a line of its own
			*g = append(*g, on+k+"\033[0m")
			prefix = strings.Repeat(" ", 9)
		}
		*g = append(*g, wrapIndent(prefix, style, what, width)...)
	}
	for i, s := range keys {
		if s[0] == "" || len(out) == 0 { // a group's heading
			out = append(out, []string{"\033[90m" + s[1] + "\033[0m"})
		}
		if s[0] != "" {
			add(s[0], s[1], "\033[33m", "")
		}
		if i+1 < len(keys) && keys[i+1][0] != "" || m.prScr != nil {
			continue
		}
		title := ansi.Strip(out[len(out)-1][0]) // the group ends here
		first := true
		for _, r := range runningKeys[title] {
			if has[r[0]] {
				continue
			}
			if first {
				out[len(out)-1] = append(out[len(out)-1], "\033[90mon a running session:\033[0m")
				first = false
			}
			add(r[0], r[1], "\033[90m", "\033[90m")
		}
	}
	return out
}

// helpFoot is what goes under the keys: hooks that are out of date.
func (m model) helpFoot(width int) []string {
	var out []string
	if len(m.hooksMissing) > 0 {
		note := fmt.Sprintf("hooks out of date: %s missing from Claude Code's settings; run \033[1mccs hook install\033[22m (ccs hook status lists them)", missingText(m.hooksMissing))
		out = append(out, "")
		out = append(out, wrapIndent("", "\033[33m", note, width)...)
	}
	if len(m.agyHooksMissing) > 0 {
		note := fmt.Sprintf("agy hooks out of date: %s missing from agy's hooks.json; run \033[1mccs hook install --agy\033[22m (ccs hook status lists them)", missingText(m.agyHooksMissing))
		out = append(out, "")
		out = append(out, wrapIndent("", "\033[33m", note, width)...)
	}
	return out
}

// scrollHelp moves the ? popup by rows, within its lines.
func (m *model) scrollHelp(by int) {
	m.helpScroll = min(max(m.helpScroll+by, 0), max(len(m.helpLines(m.helpWidth()))-m.helpRows(), 0))
}

// helpPopup lists the shortcuts that apply now, helpRows of them at a
// time with a scrollbar on the right border when they don't fit; ? or Esc closes it.
func (m model) helpPopup() string {
	width, rows := m.helpWidth(), m.helpRows()
	lines := m.helpLines(width)
	from := min(m.helpScroll, max(len(lines)-rows, 0))
	end := min(from+rows, len(lines))
	bar := len(lines) > rows
	var b strings.Builder
	b.WriteString("\033[1mshortcuts\033[0m\n")
	for _, l := range lines[from:end] {
		if bar { // a steady width while scrolling
			l = padRight(l, width)
		}
		b.WriteString(l + "\n")
	}
	keys := hints("?/"+keyEsc, "close")
	if bar {
		more := ""
		if end < len(lines) {
			more = ", more below"
		}
		pos := fmt.Sprintf("  %d–%d of %d", from+1, end, len(lines))
		keys = hints("↑↓ pgup/dn", "scroll", "?/"+keyEsc, "close") + pos + more
		if ansi.StringWidth(keys) > width { // a narrow screen: the keys that say it scrolls, and whether there's more
			keys = hints("↑↓", "scroll", "?/"+keyEsc, "close") + more
		}
		keys = ansi.Truncate(keys, width, "…")
	}
	b.WriteString("\033[90m" + keys + "\033[0m")
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(palAccent).
		Padding(0, 1, 0, 3).
		Render(b.String())
	return borderBar(box, 2, len(lines), from, rows) // under the border and the title
}

// overlayOrigin is where overlayCentre puts the top left corner of a box
// boxW wide and boxH tall: the mouse hit-tests popups against it. Never over
// the title row, whose notes (the waiting count, an update) stay readable
// while a popup is open; a box taller than the rest is cut at the bottom.
func overlayOrigin(boxH, boxW, width, height int) (top, left int) {
	return max((height-boxH)/2, min(1, height-1)), max((width-boxW)/2, 0)
}

// overlayCentre draws box over the middle of screen, keeping what's visible
// either side of it. Widths are measured without ANSI codes.
func overlayCentre(screen, box string, width, height int) string {
	if width <= 0 || height <= 0 {
		// Before the first WindowSizeMsg there is no screen to draw over.
		return screen
	}
	lines := strings.Split(screen, "\n")
	for len(lines) < height {
		lines = append(lines, "")
	}
	boxLines := strings.Split(box, "\n")
	boxW := 0
	for _, l := range boxLines {
		boxW = max(boxW, ansi.StringWidth(l))
	}
	top, left := overlayOrigin(len(boxLines), boxW, width, height)
	for i, bl := range boxLines {
		row := top + i
		if row >= len(lines) {
			break
		}
		base := lines[row]
		if w := ansi.StringWidth(base); w < left+boxW {
			base += strings.Repeat(" ", left+boxW-w)
		}
		pad := strings.Repeat(" ", boxW-ansi.StringWidth(bl))
		lines[row] = ansi.Truncate(base, left, "") + "\033[0m" + bl + pad + ansi.TruncateLeft(base, left+boxW, "")
	}
	return strings.Join(lines, "\n")
}

// The title, search and prompts share a row above any errors and the rule.
func (m model) topRows(width int) []string {
	m.width = width
	return append([]string{m.topLine()}, m.errorLines(width)...)
}

// titlePrefix uses only the space left after counts, tabs and warnings.
func titlePrefix(room int) string {
	const name = "\033[1mccs\033[0m\033[90m · "
	full := name + state.Version + " · \033[0m"
	if ansi.StringWidth(full) <= room {
		return full
	}
	if ansi.StringWidth(name) <= room {
		return name + "\033[0m"
	}
	return ""
}

func (m model) topLine() string {
	if line, _ := m.briefLine(); line != "" {
		return line
	}
	width := m.width
	switch {
	case m.resizing:
		return m.resizeHint(width)[0]
	case m.chording():
		return m.chordHint(width)[0]
	case m.launchStep > 0:
		return m.launchLine()
	case m.renaming:
		return boxRow(m.renameInput, width, hints(keyEnter, "save", keyEsc, "cancel"))
	}
	if q := m.closeQuestion(); q != "" {
		return q
	}
	if m.askTodos != nil {
		return m.todosQuestion()
	}
	if m.confirmSwitch != nil {
		return m.switchLine()
	}
	if m.textInput.Value() != "" {
		prefix, hint, count := m.searchRowParts()
		return prefix + hint + "\033[90m" + count + "\033[0m"
	}
	title, toggles := m.mainHeading()
	title = titlePrefix(width-ansi.StringWidth(title)) + title
	return headerLine(width, title+"\033[90m"+m.refreshNote()+"\033[0m", toggles)
}

func (m model) mainHeading() (string, []string) {
	note := ""
	if transcript.WorkerPanicked.Load() {
		note += " · internal error, logged to " + transcript.WorkerPanicLog()
	}
	if n := m.damagedNote(); n != "" {
		note += " · " + n
	}
	if m.hdr.login != "" { // the user's one notice for a login that lapsed, however many sessions it stopped
		note += " · " + m.hdr.login
	}
	if m.crashNote != "" {
		note += " · " + m.crashNote
	}
	if m.updateCheckFailed && m.updateTo == "" {
		note += " · update check failed"
	}
	status := ""
	if m.refreshStalled() {
		status = fmt.Sprintf(" · refresh stalled %dm", int(time.Since(m.refreshStarted).Minutes()))
	}
	if m.updating {
		status = fmt.Sprintf(" · updating to %s: %s...", m.updateTo, m.progress)
	} else if m.autoUpdate && m.autoFailTag != "" && m.autoFailTag == m.updateTo && m.upgrade != nil {
		status = fmt.Sprintf(" · update to %s failed, trying again in %s (^T N now; %s)", m.autoFailTag, humanWait(time.Until(m.autoRetryAt)), filepath.Base(state.UpdateLogPath))
	} else if m.autoUpdate && m.upgrade != nil && (m.updateTo != "" || m.restartReady != "") {
		if why := m.waitReason(); why != "" && why != reasonActive {
			status = " · update waiting: " + why
		}
	}
	// Each state with its key in front, in bold, as the hints read.
	key := func(k string) string { return "\033[1m" + k + "\033[22m " }
	var onYou []string // what ^Y lists: the sessions, else the PRs
	if n := m.headerWaiting(); n > 0 {
		onYou = append(onYou, fmt.Sprintf("%d waiting", n))
	}
	if n := m.headerAsked(); n > 0 {
		onYou = append(onYou, fmt.Sprintf("%d asked", n))
	}
	if n := m.headerStuck(); n > 0 {
		onYou = append(onYou, fmt.Sprintf("%d stuck", n))
	}
	if n := m.headerPRs(); n > 0 && len(onYou) == 0 {
		onYou = append(onYou, plural(n, "PR"))
	}
	if len(onYou) > 0 && m.needs == nil { // they sort first in the list, held ones selected for you
		status += " · " + key("^Y") + strings.Join(onYou, ", ")
	}
	if u := m.undoHint(); u != "" { // in the title: it outlasts the hints and toggles on a narrow terminal
		status += " · " + key("^Z") + u
	}
	if m.reorgBusy != "" {
		status += " · reorg " + m.reorgBusy + "…"
	}
	if m.profileStop != nil { // a reminder: it records until stopped
		status += " · " + key("^T Q") + "\033[31mrecording profile\033[33m"
	} else if r, ok := profiling.Current(); ok && r.By != profiling.ManualBy { // ccs profile, for an agent: it stops by itself
		status += " · \033[31mrecording " + r.Kind + " profile until " + r.Until.Format("15:04:05") + "\033[33m"
	}
	// Active settings sit beside help. The last goes first on narrow screens.
	var toggles []string
	if n := m.hooksNote(); n != "" {
		note += " · " + n
	}
	if m.outStopped != "" && m.restartOutdated {
		toggles = append(toggles, m.outdatedToggle())
	}
	if m.serve.Running { // reachable from elsewhere
		toggles = append(toggles, toggleHint("^T C", "web", true))
	}
	if m.hideSidebar { // the way back; a shown list speaks for itself
		toggles = append(toggles, toggleHint("^T C", "list", !m.hideSidebar))
	}
	if m.realPane { // on: say so, and how to go back to ccs's own view
		toggles = append(toggles, toggleHint("^T C", "real pane", true))
	}
	title := fmt.Sprintf("\033[90msessions %d\033[0m", len(m.filtered))
	title += "\033[33m" + status + "\033[0m\033[90m" + note + "\033[0m"
	return title, toggles
}

// viewScreen draws the current screen: the session list, or the PR
// screen (^G, prscreen.go) or needs-you screen (^Y, needs.go) while it's open.
func (m model) viewScreen() string {
	if m.width == 0 || m.height == 0 {
		return "Loading..."
	}
	if m.prScr != nil {
		return m.prScreenView()
	}

	var b strings.Builder

	listOnly := m.listOnly() // the band pane above has these rows
	if !listOnly {
		top := m.topRows(m.width)
		b.WriteString(strings.Join(top, "\n") + "\n")
		if sw := m.sidebarWidth(); sw > 0 { // a rule over the list and preview, joining the divider
			b.WriteString("\033[90m" + strings.Repeat("─", sw) + "┬" + strings.Repeat("─", max(m.width-sw-1, 0)) + "\033[0m")
		} else { // ^T L hid the list: the rule over the preview alone
			b.WriteString("\033[90m" + strings.Repeat("─", m.width) + "\033[0m")
		}
		b.WriteString("\n")
	}

	b.WriteString(m.sidebarView())
	return b.String()
}

// colMarks is the cells a row's marks take before its title: the agent's
// glyph (✻ ⬡), a space or pin, the state's symbol (» ? ! ● ✓ ○ ·), a space.
const colMarks = 4

// searching: a search is typed, so HITS has something to count.
// searchQuery is the search as typed with the spaces around it trimmed: the
// one place the list, HITS, the preview and its hit jumps read the search
// from, so a query of only spaces is no search at all and "  foo " is "foo".
func (m model) searchQuery() string { return strings.TrimSpace(m.textInput.Value()) }

func (m model) searching() bool { return m.searchQuery() != "" }

// nestPrefix marks a session started by the one above it: "└ ", indented
// two more per level below the first.
func nestPrefix(depth int) string {
	if depth == 0 {
		return ""
	}
	return strings.Repeat("  ", depth-1) + "└ "
}

// listTopic is the session's title cut to w.
func listTopic(conv transcript.Conversation, w int) string {
	return transcript.Truncate(transcript.GetTopic(conv), w)
}

// greyText is s in the grey the tree's lines are drawn in, "" for "".
func greyText(s string) string {
	if s == "" {
		return ""
	}
	return "\033[90m" + s + "\033[0m"
}

// errMark goes immediately before the agent, after any tree lines: a
// red ! when the session's last action errored, else a space; plain and
// coloured. It sits apart from the state's symbol, which goes by the title
// and, for a session that is stuck, is that red ! itself.
func (m model) errMark(conv transcript.Conversation) (string, string) {
	if conv.LastError == "" || m.isStuck(conv) || m.usagePaused(&conv, frameNow()) {
		return " ", " "
	}
	return "!", "\033[1;31m!\033[0m"
}

// stateCell returns the state on the selection and on an ordinary row.
// Use a lighter orange on the selection and keep the row's background.
func (m model) stateCell(item listItem) (string, string) {
	glyph, colour := m.stateMark(item)
	selected := glyph
	if glyph == busyGlyph && !theme.noColor {
		selected = "\033[" + sgrOf(palSelBusy.Dark, false) + "m" + glyph + "\033[" + sgrOf(palSelText.Dark, false) + "m"
	}
	return selected, "\033[" + colour + "m" + glyph + "\033[0m"
}

// listMarks keeps the title in the same column even when a root row
// needs its margin for an error and the gap for a flag.
func (m model) listMarks(item listItem, pinInGap bool) (string, string) {
	state, colouredState := m.stateCell(item)
	glyph, colour := transcript.AgentGlyph(item.conv)
	gap, colouredGap := " ", " "
	if pinInGap {
		gap, colouredGap = pinGlyph, "\033["+pinnedSection.colour+"m"+pinGlyph+"\033[0m"
	}
	return glyph + gap + state + " ", "\033[" + colour + "m" + glyph + "\033[0m" + colouredGap + colouredState + " "
}

// sessionPane is the selected session's pane, at most h rows: its preview
// over its message box or question.
func (m model) sessionPane(h int) []string {
	if len(m.filtered) == 0 {
		return m.noMatchLines(m.paneWidth(), h)
	}
	rows := min(m.chatRows(), h) // never taller than the pane: a short terminal panicked here
	above := h - rows
	pane := strings.Split(m.renderPreview(m.filtered[m.cursor], above), "\n")
	if rows > 0 { // pin the message box to the bottom whatever the preview's length
		for len(pane) < above {
			pane = append(pane, "")
		}
		pane = append(pane[:above], fitPane(strings.Split(m.chatView(), "\n"), rows)...)
	}
	return pane
}

// sidebarView is the session list as a sidebar with the preview (and message
// box) beside it, filling the rows under the search. listLayout must match.
func (m model) sidebarView() string {
	_, h, _ := m.listLayout()
	sw, pw := m.sidebarWidth(), m.paneWidth()
	rows := m.listRows()
	v := m.listView(rows, h)
	var pane []string
	if !m.listOnly() { // listOnly: the session's own pane is the preview
		pane = m.sessionPane(h)
	}
	if sw == 0 { // ^T L hid the list: the preview alone
		for len(pane) < h { // the full height, as with the list
			pane = append(pane, "")
		}
		pane = pane[:h]
		for r := range pane {
			pane[r] = ansi.Truncate(pane[r], pw, "…")
		}
		return strings.Join(pane, "\n")
	}
	top, size, _ := scrollThumb(len(rows), v.start, v.body)

	blank := strings.Repeat(" ", sw)
	drawn, both := -1, [2]string{} // the session last drawn and its two rows, which follow each other
	lines := drawSides(h, top, size, m.listOnly(), func(r int) (string, string, int) {
		left := blank
		slot, i, br := v.at(r)
		switch {
		case slot == slotFold:
			left = padRight(ansi.Truncate(m.stickyText(*v.fold), sw, "…"), sw)
		case slot == slotRule:
			left = " " + selRule(sw-2) + " "
		case slot == slotSel: // the selection, pinned while its row is out of view
			left = m.sidebarRow(m.pinnedItem(), true, sw)[i]
		case i < len(rows) && rows[i].item < 0:
			left = padRight(ansi.Truncate(rows[i].header, sw, "…")+"\033[0m", sw)
		case i < len(rows):
			if n := rows[i].item; n != drawn {
				drawn, both = n, m.sidebarRow(m.filtered[n], n == m.cursor, sw)
			}
			left = both[rows[i].part]
		}
		right := ""
		if r < len(pane) {
			right = ansi.Truncate(pane[r], pw, "…")
		}
		return left, right, br
	})
	return strings.Join(lines, "\n")
}

// rowsPerItem is how many screen rows a session takes in the list: its
// title, then its grey line.
func (m model) rowsPerItem() int { return 2 }

// listRow is one screen row of the list: row part of session item, or, when
// item is -1, a section's header, a blank row or a "N closed" line.
type listRow struct {
	item, part int
	header     string
	fold       string // a "N closed" line: its parent's session id, which a click opens or closes
	foldName   string
	line       closedLine  // a "N closed" line's own: whether it heads or ends an open fold (stickyFold, revealFolds)
	in         *closedLine // the innermost open fold the row is listed in (stickyFold, revealFolds), nil for none
}

// listRows lays the list out in screen rows: a blank row between sections and
// a header over the pinned one. The orchestrator's tree has none, since its
// own row says what it is, nor has the rest, the list itself. sortList keeps
// a section's sessions together.
func (m model) listRows() []listRow {
	pinned := 0
	for i := range m.filtered {
		if s := sectionOf(m.filtered[i].familyState); s != orchestratorSec && s < restSec && m.filtered[i].depth == 0 { // the pins, not the sessions under them
			pinned++
		}
	}
	rows := make([]listRow, 0, len(m.filtered)*m.rowsPerItem()+6)
	topLine := func(l closedLine) listRow {
		return listRow{item: -1, header: m.closedLineText(l), fold: l.id, foldName: l.name, line: l, in: l.in}
	}
	for i := range m.filtered {
		it := &m.filtered[i]
		if l := it.lineBefore; l != nil && !l.open { // closed: it ends the rest, before this row's section
			if i > 0 && sectionOf(m.filtered[i-1].familyState) != restSec {
				rows = append(rows, listRow{item: -1}) // no rest row above it: parted as a section would be
			}
			rows = append(rows, topLine(*l))
		}
		if s := sectionOf(it.familyState); i == 0 || s != sectionOf(m.filtered[i-1].familyState) {
			if i > 0 { // a blank row parts it from the section above
				rows = append(rows, listRow{item: -1})
			}
			if s != orchestratorSec && s < restSec {
				rows = append(rows, listRow{item: -1, header: fmt.Sprintf("  \033[%sm%s\033[0m \033[90m%d\033[0m", pinnedSection.colour, pinnedSection.name, pinned)})
			}
		}
		if l := it.lineBefore; l != nil && l.open { // open: it heads the closed rows, inside their section
			rows = append(rows, topLine(*l))
		}
		for p := range m.rowsPerItem() {
			rows = append(rows, listRow{item: i, part: p, in: it.fold})
		}
		for _, l := range it.linesAfter {
			rows = append(rows, topLine(l))
		}
	}
	if l := m.topFoldEnd; l != nil {
		if n := len(m.filtered); n > 0 && sectionOf(m.filtered[n-1].familyState) != restSec {
			rows = append(rows, listRow{item: -1})
		}
		rows = append(rows, topLine(*l))
	}
	return rows
}

// listStart is the first of h rows in view: where the list was (listTop),
// moved only as far as it takes to show the whole selection, so selecting a
// row already on screen (a click, an arrow) never scrolls the list.
func (m model) listStart(rows []listRow, h int) int {
	if m.listFree { // scrolled by the wheel: the view stays where it was put
		start := max(0, min(m.listTop, m.listEnd(rows, h)))
		for start < len(rows) && rows[start].part > 0 {
			start++
		}
		return start
	}
	first, last := sessionSpan(rows, m.cursor)
	start := min(m.listTop, max(0, len(rows)-h)) // no empty rows below a list that shrank
	heading := start
	if first >= 0 && first < start {
		heading = first
		for heading > 0 && rows[heading-1].item < 0 && last-heading+1 < h {
			heading--
		}
	}
	start = revealRows(start, heading, last, h)
	if first >= 0 && !slices.ContainsFunc(rows[last+1:], func(r listRow) bool { return r.item >= 0 }) {
		start = max(start, min(first, len(rows)-h)) // the last session: the lines after it (a fold's footer) too
	}
	for start < len(rows) && rows[start].part > 0 { // never open on half a session
		start++
	}
	return start
}

// listEnd is the furthest start the wheel can scroll the list's view to: its
// last row on the bottom row. While the selection is above the view, listView
// pins it on top with a rule, and those rows come out of the body, so the end
// is that much further on; stopping at len(rows)-h there would leave the
// list's last rows unreachable and the scrollbar's thumb short of the bottom.
func (m model) listEnd(rows []listRow, h int) int {
	end := max(0, len(rows)-h)
	k := m.rowsPerItem() + 1 // the pinned selection's rows and its rule, as listView takes them
	if h-1 <= k {            // too short for listView to pin it, even under a fold's heading
		return end
	}
	if first := slices.IndexFunc(rows, func(r listRow) bool { return r.item >= 0 && r.item == m.cursor }); first >= 0 && first < end {
		return end + k // the selection is above the view there: pinned on top
	}
	return end
}

// listWheelRows is how far one wheel notch scrolls the list, as the preview's 3.
const listWheelRows = 3

// scrollList moves the list's view by n screen rows (negative up), clamped
// to its ends, without touching the selection: the selected row may scroll
// out of view until a key moves the selection (listFree). A view never opens
// on half a session: down rounds on to the next session, up back to the one
// the row belongs to.
func (m *model) scrollList(n int) {
	_, h, _ := m.listLayout()
	rows := m.listRows()
	start := max(0, min(m.listStart(rows, h)+n, m.listEnd(rows, h)))
	for n > 0 && start < len(rows) && rows[start].part > 0 {
		start++
	}
	for n < 0 && start > 0 && start < len(rows) && rows[start].part > 0 {
		start--
	}
	m.listTop, m.listFree = start, true
}

// noteListTop keeps where the list is in view, for listStart next time.
func (m *model) noteListTop() {
	_, h, _ := m.listLayout()
	m.listTop = m.listStart(m.listRows(), h) // listView pins a heading from here
}

// groupKey is the folder a session belongs to (reorg's folders, the in:
// filter): its working directory, with a worktree under .claude/worktrees
// counted as its repo.
func groupKey(cwd string) string { return transcript.GroupFolder(cwd) }

// sidebarRow is one session in the sidebar, w wide, on two rows: its marks
// and title (and HITS while searching), then a grey line of when it was
// last active, its context and project, with its open todos and open PRs'
// counts on the right (merged ones are in the preview and ^O).
// Short of room the grey line drops its context first, then the counts
// (once the project is down to projectMin), and only then cuts the project
// further; the age always stays (greyRow).
func (m model) sidebarRow(item listItem, selected bool, w int) [2]string {
	conv := item.conv
	// The title row's right: HITS while searching; the PR counts have the
	// grey row below.
	hits, colouredHits := "", ""
	if m.hasFreeWords() {
		hits = hitGlyph + fmt.Sprint(m.hitCount(item))
		colouredHits = "\033[36m" + hits + "\033[0m"
	}
	// One cell of margin before the row, a red ! on a root with an error
	// (errMark), so the glyphs sit under the search's >. Then the tree's
	// connector (rowConn: │ ├ └ in an orchestrator's tree, └ for a spawned
	// session), the agent's glyph, the state's symbol and the title, so the
	// state reads with its name and never crosses the tree's lines. The grey
	// row carries the │ down.
	errMark, colouredErr := m.errMark(conv)
	blank := " "
	lead, colouredLead := errMark, colouredErr
	conn, greyConn := rowConn(item)
	pinned := m.pinIndex(conv.SessionID) >= 0
	marks, colouredMarks := m.listMarks(item, pinned && conn == "" && errMark != blank)
	mw := ansi.StringWidth(marks)
	tw := w - len(blank) - ansi.StringWidth(conn) - mw - ansi.StringWidth(hits) - 1
	title := listTopic(conv, tw)
	topic := padRight(title, tw)
	colouredTopic := padRight(paintTitle(title, m.titleColour(item)), tw)
	if conn != "" {
		// Use the connector’s trailing space so the tree and titles stay put.
		lead, colouredLead = blank, blank
		stem := strings.TrimSuffix(conn, " ")
		marks, colouredMarks = stem+errMark+marks, greyText(stem)+colouredErr+colouredMarks
	}
	if pinned && lead == blank {
		lead, colouredLead = pinGlyph, "\033["+pinnedSection.colour+"m"+pinGlyph+"\033[0m"
	}
	todos, prs := m.statusCells(conv, !selected) // the todos keeping it running, and its open PRs
	stats := strings.TrimSuffix(transcript.FormatAgo(conv.LastTimestamp, time.Now()), " ago")
	if item.cooling { // it goes behind the closed line once closedCooldown has passed, or once read
		stats = "closed " + stats
	}
	if isNewRow(conv) {
		stats = "no message yet"
	}
	if conv.Kind != "" {
		stats = conv.Kind + " · " + stats
	}
	ctx := ""
	if conv.ContextTokens > 0 {
		ctx = " · " + transcript.FormatTokens(conv.ContextTokens) + " ctx"
	}
	mid := ""
	if b, ok := m.bg[conv.SessionID]; ok && m.live[conv.SessionID] {
		mid += " · bg"
		if b.State != "" {
			mid += " " + b.State
		}
	} else if h := m.hostedApp(conv.SessionID); h != "" && m.live[conv.SessionID] {
		mid += " · in " + h
	}
	if _, ok := m.starting[conv.SessionID]; ok {
		mid += " · " + startingText
	}
	if isLaunchRow(conv) {
		mid += " · " + m.launchText(conv)
	}
	if isCloudRow(conv) {
		mid += " · cloud"
	}
	if m.usagePaused(&conv, frameNow()) {
		mid += " · " + shortPause(conv.UsageReset, frameNow())
	} else if s := m.stuckShort(conv); s != "" {
		mid += " · " + s
	}
	if n := len(m.copies(conv.SessionID)); n > 0 {
		mid += " · " + copiesShort(n)
	}
	project := ""
	if !m.namesFolder(conv) {
		project = " · " + projectName(conv.Cwd) // last: it's the one cut short
	}
	// The grey row starts under the title: after the margin, the tree's
	// lines and the marks' width.
	under := " "
	if item.tree && item.kids > 0 { // a │ under its glyph joins it to its children's connectors
		under = "│"
	}
	gap := strings.Repeat(" ", mw-1)
	indent, colouredIndent := blank+greyConn+under+gap, blank+greyText(greyConn+under)+gap
	stats, prs = greyRow(stats, ctx, mid, project, todos, prs, w-ansi.StringWidth(indent)-1)
	sw := w - ansi.StringWidth(indent) - ansi.StringWidth(prs) - 1
	stats = padRight(transcript.Truncate(stats, sw), sw)
	if selected { // the highlight marks it, no >
		return [2]string{
			selectedLine(lead+marks+topic+" "+hits, w),
			selectedLine(indent+stats+" "+prs, w),
		}
	}
	return [2]string{
		colouredLead + colouredMarks + colouredTopic + " " + colouredHits,
		colouredIndent + "\033[90m" + stats + "\033[0m " + prs,
	}
}

// greyRow fits a sidebar row's grey line into room columns (less the space
// before the counts): age (with what goes before it), then its context, what
// it runs in or is stuck on, and its project, with the counts cell on the
// right: open todos, then PRs. Short of room it drops the context first;
// then what follows the age is cut (by the caller's Truncate), but the
// counts go before it's cut below projectMin (so a long folder name or error
// can't push them off, nor leave a bare "..."), the todos before the PRs. The age always stays.
func greyRow(age, ctx, mid, project, todos, prs string, room int) (stats, cell string) {
	w := ansi.StringWidth
	cell = todos + prs
	if todos != "" && prs != "" {
		cell = todos + " " + prs
	}
	if w(age+ctx+mid+project)+w(cell) <= room {
		return age + ctx + mid + project, cell
	}
	stats = age + mid + project
	for _, c := range []string{cell, prs} {
		if w(age)+min(w(mid+project), w(" · ")+projectMin)+w(c) <= room {
			return stats, c
		}
	}
	return stats, ""
}

// projectMin is how much of the project's name the grey row keeps before it
// drops the counts for room (greyRow).
const projectMin = 12

// namesFolder: c is the orchestrator and its title already names its folder
// (orchestrator, in the folder ccs made for it), so its grey row needn't.
func (m model) namesFolder(c transcript.Conversation) bool {
	return m.orchID != "" && c.SessionID == m.orchID && projectName(c.Cwd) == transcript.GetTopic(c)
}

// projectName is the last part of a session's working directory.
func projectName(cwd string) string {
	if i := strings.LastIndex(cwd, "/"); i >= 0 {
		return cwd[i+1:]
	}
	return cwd
}

// renameConversation sets a custom title the same way /rename does: by
// appending a custom-title line to the transcript.
func (m *model) renameConversation(name string) {
	m.renaming = false
	conv, ok := m.promptConv()
	if name == "" || !ok {
		return
	}
	line, _ := json.Marshal(map[string]string{"type": "custom-title", "customTitle": name, "sessionId": conv.SessionID})
	if err := appendLine(conv.FilePath, line); err != nil {
		m.errorMsg = fmt.Sprintf("Rename failed: %v", err)
		return
	}
	m.gen++
	// The file grew, so the next live tick or scan reparses it; drop the
	// cached copy rather than let anything build on it.
	transcript.ParseCacheMu.Lock()
	delete(transcript.ParseCache, conv.FilePath)
	transcript.ParseCacheMu.Unlock()
	c := conv
	c.Title, c.IsCustomTitle = name, true
	c.SearchLower = "" // rebuilt by buildItems, exactly as a full parse would
	renamed := buildItems([]transcript.Conversation{c})[0]
	for _, items := range [][]listItem{m.items, m.filtered} {
		for i := range items {
			if items[i].conv.SessionID == conv.SessionID {
				items[i] = renamed
			}
		}
	}
	m.errorMsg = ""
}

// appendLine appends one JSONL line, first adding a newline if the file lacks
// a trailing one so the new line can't fuse with the last record.
func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

type settings struct {
	// table and grouped, from a ccs with the table (^T T) or folder groups
	// (^T G), aren't fields: an old file loads with them ignored and the next
	// save drops them.
	AutoFocus bool `json:"auto_focus,omitempty"`
	// AutoFocusTarget (^T A) is where auto-focus brings a waiting session
	// up: ccs, tab or both; kept while it's off, so the picker starts there.
	AutoFocusTarget string `json:"auto_focus_target,omitempty"`
	// Notify (^T R) notifies you when a session waits on you while you're
	// away: "terminal" (OSC 9 and a bell) or "mac" (macOS's too). Off unless chosen.
	Notify string `json:"notify,omitempty"`
	// NoAwaySummary (s in ^T H's popup): what happened while you were away
	// doesn't open by itself.
	NoAwaySummary bool `json:"no_away_summary,omitempty"`
	// HideSidebar (^T L): the sidebar layout shows the preview alone.
	HideSidebar bool `json:"hide_sidebar,omitempty"`
	// SidebarOffset (^T W, or a drag of the divider): the width of the list,
	// on every screen that has one, less the default's, so the default
	// follows the terminal's width; absent at the default.
	SidebarOffset int `json:"list_offset,omitempty"`
	// OldSidebarOffset is an older ccs's, from the default it had
	// (narrowCols): keepOldWidth turns it into SidebarOffset.
	OldSidebarOffset int `json:"sidebar_offset,omitempty"`
	// RealPane (^T P): in tmux, the selected session's real pane beside the
	// list instead of ccs's preview. Off unless chosen.
	RealPane bool `json:"real_pane,omitempty"`
	// RestartOutdated (^T K): idle sessions on an older Claude Code are
	// restarted onto the installed one. Off unless chosen.
	RestartOutdated bool `json:"restart_outdated,omitempty"`
	// OpenClosed (^X C): the parents, by session id, whose closed sessions
	// are shown; every other fold is closed. An older ccs's tree_view, one
	// view for every tree, isn't read.
	OpenClosed []string `json:"open_closed,omitempty"`
	// HeaderOpen (^X F): the preview's full details, one line unless chosen.
	HeaderOpen bool `json:"header_open,omitempty"`
	// ShowSteps (^T S): every turn's steps in the preview, none folded.
	ShowSteps bool `json:"show_steps,omitempty"`
	// AutoUpdate (^T I) installs new versions once you're away instead of
	// offering them. Off unless chosen; always written once known.
	AutoUpdate *bool `json:"auto_update,omitempty"`
	// ManualUpdate is the old setting, read only to carry a choice forward.
	ManualUpdate bool `json:"manual_update,omitempty"`
	// LaunchAgent (^X N) is the agent it last started: claude, codex or agy.
	LaunchAgent string `json:"launch_agent,omitempty"`
	// Web (^T B): serve the web UI, this ccs in a browser on this Mac, while
	// ccs runs. Off unless chosen.
	Web bool `json:"web,omitempty"`
	// KeyLayout is the newest key layout this user has been told about
	// (keyLayout): an older one gets keysMovedNote once.
	KeyLayout int  `json:"key_layout,omitempty"`
	found     bool // the file existed
}

// keyLayout numbers the chord layout. Moving keys again bumps it and
// rewrites keysMovedNote, so everyone who had the old keys hears once.
// 2: views and tools moved from ^X to ^T, snooze to ^X Z, send now to ^X S,
// switching agent (^X Z for a day) to ^X A.
// 3: interrupting a busy session moved from Esc in its message box to ^X Esc.
// 4: interrupting moved again, from ^X Esc to ^X ^C (Ctrl held for both).
// 5: needs you moved from ^T Y to ^Y, and putting back cut text from ^Y to Alt+Y.
const keyLayout = state.KeyLayout

// keysMoved says, for each layout after the first (keysMoved[n-2] for
// layout n), where the keys it moved went.
var keysMoved = []string{
	"views and tools are ^T now (^T L list, ^T V remote, ^T A auto-focus…); ^X A another agent, ^X S send now",
	"Esc only leaves the message box, never interrupting a busy session",
	"^X ^C (Ctrl held for both) interrupts a busy session; ^X Esc only cancels the chord, and ^X C is the closed fold",
	"^Y lists what needs you (was ^T Y); in a text box, Alt+Y puts back what you cut (was ^Y)",
	"^O shows session PRs, / filters, o opens the browser and f cycles through conversation, description, diff and actions",
	"^T C opens settings; ^X Y copies the last reply",
	"^T C now includes list, steps, pane, browser and phone settings. Space shows choices",
	"in ^O, ←→ switch tabs outside PRs",
	"on ^O PRs, Tab and Shift+Tab switch tabs, → enters the pane, ← returns and f switches conversation, description, diff and actions",
}

// keysMovedNote is the grey note an install told about layout `from` sees
// once, at its first start with keyLayout: where the keys it knew went
// since then.
func keysMovedNote(from int) string {
	return "Keys moved: " + strings.Join(keysMoved[max(from-1, 0):], "; ") + ". ? lists them"
}

// noteMovedKeys shows keysMovedNote once to an install from before
// keyLayout, and records that it has (a new install starts on it).
func (m *model) noteMovedKeys(s settings) {
	if s.found && s.KeyLayout < keyLayout {
		m.note(keysMovedNote(s.KeyLayout))
		saveSettings(m.settings())
	}
}

// autoUpdateOn is the remembered ^T I choice. An install from before updates
// were opt-in keeps what it had (on unless manual_update), so upgrading
// changes nobody's behaviour; a new install starts off.
func (s settings) autoUpdateOn() bool {
	if s.AutoUpdate != nil {
		return *s.AutoUpdate
	}
	return s.found && !s.ManualUpdate
}

func (m model) settings() settings {
	auto := m.autoUpdate
	return settings{AutoFocus: m.autoFocus, AutoFocusTarget: m.autoFocusTarget, Notify: m.notify, NoAwaySummary: m.away.off, HideSidebar: m.hideSidebar, SidebarOffset: m.sidebarOffset, OldSidebarOffset: m.oldSidebarOffset, RealPane: m.realPane, RestartOutdated: m.restartOutdated, OpenClosed: m.openFolds(), HeaderOpen: !m.headerCollapsed, ShowSteps: !m.foldSteps, AutoUpdate: &auto, LaunchAgent: m.launchAgent, KeyLayout: keyLayout, Web: m.webOn}
}

// loadSettings counts only a successfully decoded object as a prior install.
func loadSettings() settings {
	// Missing, blank and null leave s nil. A type error can leave it
	// partially populated, even with auto_update set to true.
	var s *struct {
		settings
		Choice json.RawMessage `json:"auto_update"`
	}
	if err := state.ReadRecord(state.SettingsPath, &s); err != nil || s == nil {
		return settings{}
	}
	// Only a missing field can mean an older installation. Explicit
	// null decodes into false and must never enable automatic updates.
	if s.Choice != nil {
		s.AutoUpdate = new(bool)
		if err := json.Unmarshal(s.Choice, s.AutoUpdate); err != nil {
			return settings{}
		}
	}
	s.found = true
	return s.settings
}

// foreignSettings are the keys of settings.json something other than the
// list writes (feature_stats, from ccs stats --off; remote_control, from
// state.SetRemoteControl; agy_trusted_roots, watch_streams and bin_days, which
// are managed separately). Keep these and unknown keys on every save.
var foreignSettings = []string{"feature_stats", state.RemoteControlKey, state.AgyTrustedRootsKey, state.WatchStreamsKey, state.BinDaysKey}

// mergeSettings is s as JSON, with the file's foreign keys kept.
func mergeSettings(s settings) []byte {
	own, _ := json.Marshal(s)
	old := map[string]json.RawMessage{}
	if b, err := os.ReadFile(state.SettingsPath); err != nil || json.Unmarshal(b, &old) != nil {
		return own
	}
	out := map[string]json.RawMessage{}
	json.Unmarshal(own, &out)
	// Discard only retired keys and fields owned by this version.
	typ := reflect.TypeOf(s)
	for i := 0; i < typ.NumField(); i++ {
		key, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if key != "" {
			delete(old, key)
		}
	}
	for _, key := range []string{"table", "grouped", "tree_view", "hide_orchestrator", "hide_coordinator"} {
		delete(old, key)
	}
	for key, v := range old {
		out[key] = v
	}
	data, _ := json.Marshal(out)
	return data
}

// saveSettings writes them atomically. A failure only means the next start
// opens in the default view, so it's only logged.
func saveSettings(s settings) {
	err := state.WithSettingsLock(func() error {
		// Only setAutoUpdate may change this choice. A second window can
		// have turned it off since this window opened.
		auto := loadSettings().autoUpdateOn()
		s.AutoUpdate = &auto
		return state.ReplaceRecord(state.SettingsPath, mergeSettings(s), &map[string]json.RawMessage{})
	})
	if err != nil {
		state.LogActivity("saving preferences: %v", err)
	}
}

// refreshNow (^R) does now what the minute's ticks do: rescans the sessions,
// re-asks GitHub about PRs and the allowance, and checks for a ccs update.
// A scan already running isn't started twice; the one-minute chain carries on.
func (m *model) refreshNow() tea.Cmd {
	var cmds []tea.Cmd
	if m.refreshStarted.IsZero() {
		cmds = append(cmds, m.startRefresh(true))
	}
	m.prNext, m.prTrigger = time.Time{}, "^R" // the next Update starts a PR round
	if m.allowanceEnabled {
		m.allowanceAt = time.Time{}
		cmds = append(cmds, m.allowanceCmd())
	}
	if m.checkLatest != nil {
		cmds = append(cmds, m.checkUpdateCmd(checkOnce))
	}
	return tea.Batch(cmds...)
}

// killed is what ^K, ^U or ^W last deleted in any text box, for Alt+Y to
// put back. Claude Code's prompt has that on ^Y, which is needsChord's here.
var killed struct {
	text   string
	images []pastedImage
}

// fitBox is in drawn w cells wide: text longer than that scrolls so the
// cursor stays in view. Setting Width on a copy isn't enough, since a text
// box works out which part to show only as its text or cursor changes.
func fitBox(in textinput.Model, w int) textinput.Model {
	v, pos := in.Value(), in.Position()
	in.Width = max(w, 1)
	in.SetValue("")
	in.SetValue(v)
	in.SetCursor(pos)
	return in
}

// boxRow is a one-line prompt's row: its box, then what fits beside it, the
// first of tails (longest first) that leaves the text whole, else the last.
// Text too long even then scrolls, its cursor always in view.
func boxRow(in textinput.Model, width int, tails ...string) string {
	need := ansi.StringWidth(in.Value()) + 1
	room, tail := 0, ""
	for _, tail = range tails {
		if room = width - 2 - ansi.StringWidth(in.Prompt) - 1 - 2 - ansi.StringWidth(tail); room >= need {
			break
		}
	}
	if room < min(need, boxRowMin) { // a very narrow terminal: the text alone
		tail, room = "", width-2-ansi.StringWidth(in.Prompt)-1
	}
	row := "  " + fitBox(in, min(room, max(need, boxRowPad))).View()
	if tail == "" {
		return row
	}
	return row + "  \033[90m" + tail + "\033[0m"
}

// boxRowPad is a prompt's box while its text is short, so what follows
// doesn't move with each letter; boxRowMin the least text it shows beside
// anything.
const (
	boxRowPad = 60
	boxRowMin = 12
)

// editKey passes a message to a text box, adding Alt+Y, which puts
// back what was last cut.
func editKey(in textinput.Model, msg tea.Msg) (textinput.Model, tea.Cmd) {
	return editBoxKey(in, msg, nil)
}

// chat is set only for the message box, where an image marker becomes
// a file on send. Other inputs treat the text literally.
func editBoxKey(in textinput.Model, msg tea.Msg, chat *model) (textinput.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return in.Update(msg)
	}
	before, pos := []rune(in.Value()), in.Position()
	cut := func(lo, hi int) {
		killed.text = string(before[lo:hi])
		killed.images = nil
		if chat != nil {
			start := len(string(before[:lo]))
			killed.images = chat.cutImages(string(before), start, start+len(killed.text))
		}
	}
	switch k.String() {
	case "alt+y":
		if killed.text != "" {
			// SetValue truncates the suffix even when the cut text fits
			// on its own. Keep the original and the cut buffer intact.
			n := len([]rune(killed.text))
			if in.CharLimit > 0 && len(before)+n > in.CharLimit {
				if chat != nil {
					chat.errorMsg = "The cut text won't fit. Shorten the message and press Alt+Y again."
				}
				return in, nil
			}
			left := string(before[:pos])
			value := left + killed.text + string(before[pos:])
			if chat != nil && !slices.Equal(killed.images, chat.cutImages(value, len(left), len(left)+len(killed.text))) {
				chat.errorMsg = "This would change the attached image. Paste the image again here."
				return in, nil
			}
			in.SetValue(value)
			in.SetCursor(pos + n)
		}
		return in, nil
	case "ctrl+k":
		if pos < len(before) {
			cut(pos, len(before))
		}
	case "ctrl+u":
		if pos > 0 {
			cut(0, pos)
		}
	}
	in, cmd := in.Update(msg)
	if s := k.String(); s == "ctrl+w" || s == "alt+backspace" {
		if p := in.Position(); p < pos {
			cut(p, pos)
		}
	}
	return in, cmd
}

// note shows msg in the error row, plainly: something to know, not a failure.
func (m *model) note(msg string) {
	m.brief = briefClock{generation: m.brief.generation + 1}
	m.errorMsg, m.noteMsg = msg, msg
}

func (m *model) changeAutoUpdate() tea.Cmd { return m.setAutoUpdate(!m.autoUpdate) }

func (m *model) setAutoUpdate(on bool) tea.Cmd {
	stats.Record("tui.auto_update", stats.Key)
	err := state.SetPreference("auto_update", on)
	if err == nil && on && !loadSettings().autoUpdateOn() {
		err = errors.New("Automatic updates stayed off. Check settings.json for invalid values.")
	}
	if err != nil {
		if m.prefs != nil {
			m.preferenceError(err)
		} else {
			m.errorMsg = err.Error()
		}
		return nil
	}
	m.helpOpen, m.autoUpdate = false, on
	if !m.autoUpdate {
		m.note("Automatic updates off: new versions are offered instead (change this in ^T C settings)")
		return nil
	}
	m.note("Automatic updates on: a new version installs once you're away")
	if m.updateOpen && m.updateErr == "" { // the offer on screen becomes an automatic install
		m.updateOpen = false
	}
	if m.updateTo != "" || m.restartReady != "" {
		return m.armAutoTick()
	}
	return nil
}

func (m *model) toggleList() {
	m.helpOpen, m.hideSidebar = false, !m.hideSidebar
	saveSettings(m.settings())
	m.chatInput.Width = chatInputWidth(m.paneWidth())
}
