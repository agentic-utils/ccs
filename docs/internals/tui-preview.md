---
title: The conversation preview
read_before: changing how a conversation is drawn, folded, scrolled, selected or linked
---

# The conversation preview

PR panes share `selection.go`. Use `cleanLine` before drawing lines with gutter and wrap marks.


## preview.go

- `preview.go` - the conversation preview: `buildPreviewLines`, `renderBody`, markdown/tables/links, harness/teammate notes, time gutter, pinned date, search-hit jumps, the links popup

## What the preview shows

- `buildPreviewLines()` - with no search, the whole conversation (the TUI and the web page build a big one in parts, newest first: `previewLines()`)
- with a search, the first/last two messages plus matches with one message of context, gaps marked.
- `previewScroll` counts lines back from the newest message, so the preview opens (and any reset lands) at the latest message
- a conversation too short for the pane has its empty rows on top (`previewLead`), so its last line is always the bottom row and a reply growing past the pane moves nothing
  - not a search's results; `pointAt` counts them, and the web page lays itself out
- `applyLive` shifts it by the lines added so a scrolled-back view stays still while new messages arrive

## Rendering a message

- `renderBody()` / `transcript.HarnessNote()` - preview readability: each message is wrapped with a hanging indent (`ansi.Wrap`, ANSI-aware; how wide: see 2), markdown rendered as Claude Code's terminal draws it (see 1), messages shown in full up to `transcript.MaxMessageRunes`.
  - (1) bold, italics (`*x*`/`_x_`, `emphasis`, never inside code spans or addresses), ~~strikethrough~~, inline code in light blue (`codeSpanColour`)
    - a top heading is bold, italic and underlined and the rest bold, bullets all `-` with an ordered item one level down lettered (`listMarker`)
    - blockquotes are drawn as a dim `▎` a level down every line, wrapped ones too, with italic text (`quoteBar`, `quoteDepth`)
    - `[text](url)` is drawn as blue underlined text plus a short grey address (see a), bare http(s) addresses in full with their scheme, all clickable OSC 8 terminal links (`hyperlink`, one per word so a wrapped link never stays open)
    - tables are drawn as aligned columns via `renderTable` (edge pipes optional, `tableStart`), widest columns wrapped to fit
    - (a) a `file://` link, `%20` and all, as its text alone, as Claude Code shows it
      - `anyLink` takes http(s) and file targets
  - (2) prose (replies, your own messages, lists, quotes, headings, notes, answered questions) wraps at `proseWidth` (100) characters, or at the pane's width when that is less (`prosePane`)
    - code blocks, drawings, tables, tool calls and command output keep the pane's full width, as do the grey row and the rules
    - with a search typed the raw text is wrapped by the same rule (`wrapSource`)
    - `dimNote` cuts a one-line note to the pane as before, then wraps it, so the narrower text hides no words
    - the ^G screen's description and comments and the ^T B page draw these same lines, so they wrap there too
- Fenced code blocks over `maxCodeLines` collapse to `▸ lang · N lines` unless the search matches inside or it is a drawing (`looksLikeDrawing`: mermaid, or a block with no language or `text` with at least a third of its lines drawn (`drawnLine`: box-drawing, block or arrow characters, ASCII +-- boxes and --> arrows, or nothing but ASCII drawing characters)
- a drawing's lines are cut with … at the pane's edge, never wrapped
- a block whose language chroma knows is coloured (see 1), shown whole as Claude Code shows it.
  - (1) `codecolour.go`: `codeSpans` lexes it once per language and text, memoised in `codeColourCache` under a mutex, capped at `codeColourMax`
    - `tokenColour` maps tokens to the terminal's 16 foreground colours, so dark and light themes both read, a diff's added lines green and removed red
    - `colourCodeLine` draws a line ending `\033[39m` and puts a span's colour back after a search highlight
    - a lexer that doesn't give back the exact text leaves the block plain cyan
    - chroma stays below v2.25, which needs Go 1.26 while CI builds with 1.25
- Not matched: Claude Code colours code blocks by language
- ccs draws them in one colour.
- Harness-injected user messages (`<task-notification>`, `<system-reminder>`, command output…) collapse to one dim `▸ tag · summary` line
- messages from ccs/other sessions stay expanded

## Prompts, replies, tool calls, questions

- `markFirst()` / `userRows()` / `renderTool()` - messages look as in Claude Code's terminal: `● ` before a reply, `❯ ` before what the user typed on a full-width grey row (`userBg`, set again after every code that ends a style inside it), a search match `▶` in place of either
- `renderBody`'s two-column indent is the hanging indent.
- Tool calls (`conv.tools`, `transcript.ToolUse`, kept beside the messages and placed by `at`, as `peers` are, so counts, WHEN, done, search and `ccs mcp` ignore them) draw between messages as `● Bash(command)`, a command's lines verbatim and everything else one line (`transcript.toolArg`, `transcript.toolArgKeys`: a Write's content never reaches the preview; a TodoWrite counted, `todosArg`)
- no results.
- An AskUserQuestion is the exception (`renderToolIn`, `ToolUse.Ask` its 1-based index in `Conversation.Asks`), drawn as Claude Code's terminal draws it: the call draws nothing (`transcript.AskCall`, skipped in `drawTools`), and its result adds an entry where it arrived (`ToolUse.Answer`, from `noteAskResult`), drawn by `renderAskAnswer` as a dim-bulleted `Answered Claude's questions:` then dim `⎿  · question → answer` lines (see 1), `Declined to answer Claude's questions:` with `· question (A / B)` for an error result, or the result's text when it has no answers (pruned)
  - (1) one `⎿`, the rest under it, each wrapped under its text by `wrapHanging`
    - several choices as Claude Code joins them, `, `
    - your own text as written
    - `(no option selected)` for none
    - ` · notes: …` after the answer
- `⎿  Allowed by PermissionRequest hook` last when the transcript's `hook_permission_decision` attachment (allow, PermissionRequest, the call's toolUseID; `noteAskHook`, `Ask.HookAllowed`) says ccs's hook answered it.
- Nothing drawn changes when an answer arrives, so `cachedPreview` carries on from it.
- A search hides them.
- `transcript.trackTools` notes Claude's, except SendMessage (a `To` message)
- `transcript.noteCodexTool` notes Codex's `item_completed` items (`Shell`, MCP, `Edit`, `WebSearch`).
- Messages carry no time.
- `renderPreview` puts the date and time of the top visible line at the right of the header's first line (`humanWhen`: `Wed 28 Oct 21:51`; `stampAt`, from the `previewStamp`s `buildPreview` returns), and a new day after the first gets a dim row naming it.
- A finished turn ends with a dim `✻ 6m 53s · 21:51` (`turnEnd`; the agent's glyph), from the duration the agent recorded (`transcript.noteTurnEnd`: Claude Code's `turn_duration` lines, Codex's `task_complete`; never first to last message, which would count idle hours before a late notification), kept in `conv.tools` to stay in order
- a session without those records has no such lines
- harness notes stack without blank lines
- `shell.go` - a ! command run in the session's tab (`transcript.ShellParts`): `! cmd` on the user's grey row (`shellCommand`), then its output, errors red, as it was printed under a dim `⎿` (`shellOutput`)
  - Claude Code records the two as two messages, drawn joined, so `cutBefore` never starts a part at the output (`transcript.ShellOutput`)
  - Output longer than `shellShown` (3) lines and one more ends `N more lines ›`, a fold like a turn's steps: its id is the message's place, a click opens it (`toggleStepFold`), and ^T S or a search shows it all

## Folded steps: steps.go

- `steps.go` - folded steps in the preview: without a search, and unless ^T S (see 1) shows them, `transcript.PlanFolds` splits the items a build draws (messages, and tool calls placed by `At`) at anchors (see 2) and in each stretch keeps the leading notes and one item (the last reply once an anchor closes it, else its latest item: a running turn), folding the rest into a `foldLine` (`▸ N steps`, at least `MinFold`) at the first one hidden.
  - (1) `foldSteps`, saved inverted as `settings.ShowSteps`
    - `initialModel` leaves steps shown and `Main` applies the setting, so tests see every step unless they fold them
  - (2) `MsgStep`, `ToolStep`: the user's own messages, `From`/`To`/teammate messages, answered questions, turn ends
- A fold's id is its stretch's first item's place (messages plus tool calls before it, so it never moves)
- a click anywhere on the line (`foldIn`, from its `ccs-fold:` link, which ^O skips) opens or closes it (`toggleStepFold`, `m.openSteps` per session, not saved, keeping the line where it was on screen).
- The state reaches the build as `Conversation.FoldSteps`/`OpenSteps` (set in `previewInput` only; the web UI and `read_session` don't fold), in `previewKey` and `previewResume.fold` as `foldSum`.
- The last stretch while still open is drawn again on each resume: `buildPreviewRange` hands back a resume point at its start (`OpenAt`), and with steps folded `cutBefore` starts a lazy part just after an anchor, so no stretch spans two parts

## The header

- `headerSummary()` / `toggleHeader()` / `previewHeader()` - the preview header's first line is always the summary (`headerSummary`): a disclosure glyph at its start (`foldedGlyph` ▸ while the details are hidden, `openGlyph` ▾ while shown), topic, folder, agent if Codex, an API error, model, context %, fuller current usage limit, PR counts, running tasks and subagents, size and messages, then a grey hint saying what ^X F or a click does (`foldedHint` "^X F details", `openHint` "^X F hide details") and the top message's time at the right edge.
- It reads the same in both states, in the same columns: the facts are cut to leave room for the longer hint, and only where the facts fit beside it
- on a narrow pane the hint gives way first (in both states alike), then usage, then the size, then the model, so the name (at most 40 columns) is whole for as long as it can be; then the name and facts are cut, and under 40 columns the time goes too
- the glyph always stays.
- ^X F or a click anywhere on that line (not on a link) toggles `headerCollapsed`
- with them hidden the open PRs still follow it (`prLines` with `collapsedPRLines`: at most `collapsedPRMax`, 3, one per `collapsedPRRows` (8) rows under the header so a short screen shows one, then `+N more open · ^O all`; no merged/closed count or lookup error, which the summary's counts cover)
- showing the details adds rows under it, indented by `detailIndent` (Project, Session, Model, Tokens, Error, Artifacts, Tasks, Subagents, then PRs last with `github.MaxPRLines` and the merged/closed count; a Name or Size row only when the summary cut the one or left out the other, `headerSummaryCut`), and a click on a detail row does nothing.
- Hidden by default (`settings.HeaderOpen` remembers otherwise)
- `initialModel` leaves them shown and `main` applies the setting, so tests see the details unless they hide them

## The pinned prompt and Jump to bottom

- `previewWindow()` / `stickyRow()` / `withJumpBar()` - scrolled back, the preview does what Claude Code's terminal does.
- The sticky prompt: the last user message whose `❯` row is above the top (see 1) is pinned as one row on the user's grey, cut with … (`stickyRow`), in a row the window gives up (`previewWindow` takes one line off the top, so the bottom stays where `previewScroll` puts it; `pointAt` maps the rows under it)
  - (1) `stickyAt`, over `promptStarts`, the rows starting `userBg` + `❯ `, worked out once per build in `previewCache.prompts`
    - none while a question is on the top two rows, which the pin would push off
- never while a search is typed, since `jumpHit` can put a hit at the top.
- Jump to bottom: while lines remain below the window, `withJumpBar` draws `Jump to bottom (shift+↓ or click) ↓` dim reverse over the right of the bottom row (shorter, then nothing, on a narrow pane; `jumpBarText`)
- a click on it (`onJumpBar`, in `clickPreview`) or Shift+↓ goes to the newest message, Shift+↑ to the oldest (`tui.jump_bottom`, `tui.jump_top`).
- Both are drawn from the cached lines only, so idle frames stay identical

## Building the preview, in parts and off the UI goroutine

- `previewLines()` - Memoised `buildPreviewLines` for the selected conversation (rebuilt only when selection, query, message count or width changes), avoids per-frame rescans of huge conversations.
- Without a search, a conversation that only grew (more messages or tools after the last drawn, the last message and tool unchanged, no new tool among old messages, earlier peer labels unchanged: `previewResume.canResume`) is drawn on from where the last build left off (`buildPreviewFrom`, `previewCache.resume`, saved before the queue), not again from the start: 0.4ms instead of 360ms for 6,000 messages
- `TestPreviewResumesAsItWouldBuild` checks it matches a full build.
- It waits `previewDebounce` (150ms) after the selection changes (`noteSelection`, `selectedAt`; a `previewSettledMsg` redraws), so scrolling through the list draws only each preview's header and builds nothing for sessions passed on the way (a big one takes 100-200ms)
- the selected session's own PR lookup waits too.
- The first selection isn't delayed
- tests set it to 0.
- Without a search, a big conversation (`lazyPreview`: 2×`lazyChunk` messages or more) is built in parts, newest first: selecting it builds only a part of `lazyChunk` (100) messages at its end, from a `cutBefore` that is never a note (`buildPreviewRange`, `previewResume.from`), and `cachedPreviewNeed` puts earlier parts above it (see 1) only while the lines built are fewer than `previewNeed` (the scroll plus two screens), so Page Up, the wheel and Shift+↑ (which asks for all of it) build back as they go and the view never moves
  - (1) `prependPreview`, `joinParts`: the part's "earlier messages" line goes, a new day at the join gets its row, line numbers move down
- `previewResume.above` guesses the lines not built, for the scrollbar and the web page's `bodyFrom`.
- `TestLazyPreviewMatchesWholeBuild` checks the parts joined are a whole build line for line.
- Selecting a session never waits for its preview: with a search, one of `backgroundPreviewMin` (1000) messages and tools or more that can't resume is built off the UI goroutine (`previewBuildCmd`, from Update's tail, one at a time per session, query and width, `previewCache.building`; `previewBuilt`, `applyPreviewBuilt`), the header with a dim `drawing N messages…` (`previewPending`) meanwhile
- a cache made bare (`background` false) builds in place.
- A scan that finds the selected transcript changed calls `previewCache.drop(id)`, which forgets its build, any recent one of it and the build running (`previewCache.gen` moves on, so a `previewBuilt` from before is ignored).
- The last `recentPreviews` (3) other sessions' resume points stay in `previewCache.recent` (`resumeFor`, `setResume`, `remember`; a resume point is used once), and peer labels are kept per session (`peerLabelCache.bySession`, `peerLabelSessions`), so selecting the orchestrator again after a worker draws at once.
- `BenchmarkSelectOrchestrator` / `...Cold` time what the keys wait for (`ui-ms/op`) and the key to the newest message drawn (`body-ms/op`)

## Selecting text: selection.go

- `selection.go` - selecting the preview's text by dragging, since ccs holds the mouse and the terminal's own selection needs ⌥: `previewSel` (`m.sel`) keeps the press, and the first move of a cell or more with the button held (`tea.WithMouseCellMotion` reports motion only then, so no all-motion wakeups) starts a selection at the press (see 1), its ends as `selPoint`s (see 2).
  - (1) `selectDrag`
    - in the message rows, `msgArea`/`pointAt`, or the details over them (`m.sel.header`, `headerPoint`, `headerText`: whole rows as shown), never both in one drag, nor the summary line, list, held pane, message box or a popup
  - (2) a `previewLines` index and a column, so they hold while it scrolls
    - a move past the top or bottom scrolls a line
- `renderPreview` draws it in reverse video (`selCols`, `highlightLine`)
- the next click, key or scroll clears it.
- Letting go copies `selectionText`: the lines as shown without ANSI codes, each line's first two columns (● ❯ ▶ or the indent) left out, so code keeps its own indentation, user rows' padding trimmed, and a line wrapped to fit joined back onto the one above.
- That needs the soft-wrap marks: `bodyLines`, `wrapSource`, `toolLines` and `wrapUnder` start each continuation line with `softSpace` (the wrap dropped a space) or `softJoin` (a word cut in two), worked out by `softBreaks`
- they stay in `cachedPreview`'s lines, `renderPreview` strips them from what it draws (`splitMark`), and `renderBody`, `renderTool`, `buildPreview`/`buildPreviewLines` return lines without them (`unmarkAll`).
- `copyCmd` → `writeClipboard`: `pbcopy` (`proc.RunInput`, `clipboardTimeout`), plus OSC 52 (`osc52`, wrapped for tmux) when `$SSH_TTY` is set or there's no pbcopy
- `copiedMsg` notes `copied N chars`.
- ^T C (`copyReply`) copies the selected session's last reply, the keyboard's way.
- Tests stub `pbcopy` and `osc52` in `TestMain`, so no test touches the clipboard

## Links

- `linkAt()` / `openURL` / `carryStyles()` - ccs holds the mouse, so the terminal never sees a click on a link: a left click in the preview (one that doesn't drag) finds the OSC 8 link under the pointer in the rendered line and opens it (see 1).
  - (1) `open`/`xdg-open` for http(s)
    - a `file://` link is only revealed, never opened, since a transcript's link could name an app or script: `fileLinkPath` takes a local absolute path, %20 decoded, and `revealFile` runs `open -R` on macOS, else the freedesktop FileManager1 ShowItems call over `dbus-send` (`showItemsArgs`), else `xdg-open` on its folder
    - ^O does the same and lists a file link with its decoded path
    - `ccs://session/<name>`, bare or as a link's target, selects that session in the list (`sessionLinkMsg`, `goToNamed`), never through the system's link app
    - tests stub `revealFile` in `TestMain`
- Wrapped lines are self-contained (`carryStyles` closes open styles/links at each line end and reopens them on the next), so an underline never bleeds across the screen
