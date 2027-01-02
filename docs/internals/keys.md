---
title: Keys, chords and help
read_before: changing any key, chord, hint, --help or ? popup entry
---

# Keys, chords and help

## Which key does what, and the rule

- Keys follow Claude Code's prompt: in a text box (the search, the message box) every Ctrl letter edits text as it does there (^A/^E start/end, ^K/^U kill to end/start, ^W kill word, Alt+B/F words), but for putting back what was cut, which is Alt+Y (`editKey`) since ^Y opens the needs-you screen; ^Y never pastes, whatever was cut.
- ccs's own actions are chords, Claude Code's own pattern for app actions, under two prefixes (`chordX`, `chordT`, `chording()`; `k = "^x <key>"` or `"^t <letter>"`; the second key may be held with Ctrl, so ^X ^S is ^X S and ^T ^A is ^T A, except ^X ^C, which interrupts (^X C is the closed fold); an unknown chord does nothing, never edits text, and ^T never edits a box).
- Auto-select waits while a chord is active. ^X remembers the selected session and process or PR and revision. If that target changes, the second key cancels the chord.
- The session list uses the following ^X shortcuts.
  - ^X C closed (the closed sessions under the selected session's fold)
  - ^X D delete (into the bin)
  - ^X E edit its name
  - ^X F full details
  - ^X K kill (see 1)
  - ^X N new session (in its folder)
  - ^X O open its tab (see 2)
  - ^X P pin on the main list. In ^Y and ^G, put only the highlighted PR aside or bring it back. Never pin from a session row in ^Y. ^Z undoes either change.
  - ^X R restart
  - ^X S send now and ^X ^C interrupt (the turn keys, in [message-box.md](message-box.md))
  - ^X W wrap up and hand over to the parent
  - ^X Y copy the last reply
  - ^X X prune
  - (1) stop a background session, or close a session in a terminal tab after its turn to hand over
    - asks first only in the middle of something (`midTask`): y, or f at once
  - (2) from anywhere, a held question's menu included, which has Enter
    - a chord, since ccs can't tell Ctrl+Enter from Enter
- ^X A another agent (`ccs switch`, `switchLetter` in switch.go: carry the session on in Claude, Codex or Gemini).
- ^T then a letter is a view, a setting or a tool:
  - ^T C settings (preferences.go). New settings always get a row here, never a chord. A/B/I/K/L/P/R/S/V/W under ^T still select their rows but stay out of hints, help and the palette. Space previews choices, Enter applies one and Esc cancels.
  - ^T D decisions (`decscreen.go`); on one there or in ^O's tab, ^X B sends it back (`decback.go`) and ^X O opens its link
  - ^T E where your Claude allowance goes, the "expensive" sessions (`usage.go`)
  - ^T F find an action (the command palette, `palette.go`). A live refresh keeps the chosen command and target in view. If either changes, Enter waits until you move the cursor or edit the search.
  - ^T H what happened while you were away (`away.go`): ↑↓ choose, Enter goes to the row
  - ^T J tabs in list order
  - ^T M move into topics (ccs reorg)
  - ^T N the newest ccs now (look and install at once; U and I were taken)
  - ^T O open the orchestrator
  - ^T Q a CPU profile
  - ^T U user account
  - ^T Y, the needs-you screen's key before ^Y, still works and is shown nowhere
  - ^T Z the bin (`binpopup.go`: `openBin`, `binKey`; Enter is `bringBack`, as ^Z)
  - Remote Control in settings opens a popup with t this session now, a every running one, v the setting for sessions ccs starts, w ccs serve, the web page: start or stop its launchd agent
- Where Claude Code has a chord for the same thing, ccs uses its letter, so a hand that knows Claude Code does the same here: ^X S (Claude Code's ^X ^S, chat:sendNow), ^X K (^X ^K kills its agents; here it stops the session).
- ^X Enter, Claude Code's queue-submit, is no ccs chord: the message box's Enter already queues a message for a busy session.
- Single keys that edit nothing stay single:
  - ^R refresh
  - ^L changelog log
  - ^O open (the session’s tabs: PRs, lists to read, links, artifacts)
  - ^Y needs you, one list of everything waiting on you (`needs.go`; `needsChord`: key handling sees it as ^T Y, so no box or menu takes it as text), from wherever ^G opens and over ^G and ^O; again closes it (see 1)
  - ^G the PR screen, every open PR of yours (see 1)
  - ^F fork
  - ? help on an empty search or message box
  - Tab next session that needs you (see 2)
  - PgUp/PgDn scroll
  - Shift+↑/↓ the oldest / newest message
  - Alt+←/→ back / forward through the sessions selected (only on an empty box, as ?; with text they move by word, unless the key before was one of them too, `histKey`, so a half-written message on the way is passed)
  - ^Z undo the last change made without asking (history.go) (no End or Home: Mac keyboards lack them, and in a box they move the cursor)
  - Alt+↑/↓ move a pinned session
  - (1) board.go, prscreen.go; needs.go
    - single keys by the maintainer's choice, not ^T chords: they are the two views reached for most across sessions, so each takes one press.
    - ^G edits nothing in ccs's boxes, which have no external editor, the action Claude Code's prompt binds it to
    - the action it held went to a chord in d751010, and these two are the only exceptions to "every action added since has been a chord"
  - (2) `tabNext`, by urgency over `attention`'s tiers: a question ccs holds or a menu or prompt in its tab (`needsYou`), then an idle session whose last message asks something (`waitAsked`), then a stuck one (`isStuck`), then a done one not read (see a), then a session with a PR ready to merge (`attentionReady`: `prCounts`' `PRReady`, the PRS column's ✓), then one with any other open PR (see b), live or exited
    - (a) the cyan ✓: live, `liveGroup` 2, `unseen`, not `viewing`
      - an exited session has no circle so isn't a stop
      - looking at it and moving on marks it read as usual
    - (b) `attentionOpenPR`: fix, waiting or draft
      - not looked up, not found, merged and closed don't count
    - The header shows the counts for ^Y. Tab still visits sessions before PRs.
    - each press goes past the selected one (`tabPassed`, kept `tabRoundMax`) to the highest tier that has any not gone past, so one left unanswered never hides the rest; past them all it starts again and says so
    - a selected session you haven't been on yourself (`beenOn`, set by `noteUserPick`: moved to, or a key other than Tab pressed there; not the one selected as ccs opens, nor `autoSelect`'s) isn't gone past: when it needs you as much as any other, Tab stops there first (`tabArrives`), saying so, and the next press goes on
    - re-checked every press, and one whose `stopSig` changed counts as not gone past, so a new held question is always next
    - other open PRs are stops only while no higher tier has any, gone past or not
    - within a tier, the next after the selection in list order, wrapping
    - Shift+Tab (`tabPrev`) goes back to the one Tab last went past, else the highest tier's before the selection, wrapping; the held pane passes it on as it does Tab
    - clears a search hiding it
    - with none it says "nothing needs you" and does nothing else
- The rule, stated at the top of the ? popup and --help (`keyRule`): single keys act now and leave nothing behind
- a chord changes something that stays (a mark, a setting, a file, whether a session runs), ^X for the selected session and ^T for views and tools.
- A question takes one key for its answer, never one held down (`heldDown`, `answers`); one that comes up by itself also waits for a pause in the typing (`answerPause`).
- Ask only when the result can't be taken back and matters: approving a PR asks after Enter (a comment or a change request posts at once), ^X K and ^X W ask only in the middle of something, ^X A always, as it also picks the agent. Deleting, pruning, closing an idle session, closing or drafting a PR and pins happen at once, and ^Z takes them back.
- ^X R restarts at once without asking, by the user's choice, since it resumes the same conversation.
- The exception is ^X ^C, Ctrl+B and ^X S on a busy session: they mirror Claude Code's own keys for a running turn, which don't ask, so they act at once (every guard in `turnRefusal` and `turnKeyNow` still applies).
- A new action is a chord: ^X when it acts on the selected session, ^T when it is a view, a setting or a tool, with a letter that starts its word
- when the letter is taken, pick the action's next clear word.
- Moving a key bumps `keyLayout` and rewrites `keysMovedNote`, so existing installs are told once where it went.
- Update the header hints, `shortcuts()`, `--help`, docs/usage.md and the tests together

## Why some actions are single keys

- Why some actions are single keys and others chords: the text boxes edit like Claude Code's prompt, so ^A ^B ^E ^H ^K ^U ^W edit text, and ^M ^I ^[ are Enter, Tab and Esc.
- That leaves only a few Ctrl letters that edit nothing (^C ^L ^O ^R ^S ^V), so most actions have to be chords.
- ^T is a prefix rather than a key of its own: Claude Code binds it to its todo list, not to editing, and one prefix makes room for every view and setting
- ^X alone ran out of letters.
- The current single keys are what was left over: when the boxes moved to Claude Code's editing keys (d751010), the actions on keys that clashed (^A ^E ^G ^T ^U ^W) became chords and the rest kept their key, and every action added since has been a chord, but two: ^G, the PR screen (board.go, prscreen.go), and ^Y, the needs-you screen (needs.go), are single keys because the maintainer asked for them at one press, as the views reached for most across sessions.
- ^G edits nothing in ccs's boxes (Claude Code's prompt uses it for an external editor, which ccs has none of), so it costs no editing key.
- ^Y does cost one: Claude Code's prompt pastes back what was cut on it. That moved to Alt+Y (key layout 5), rather than have ^Y mean one thing or the other by what was cut.
- That history left ^D (delete) a single key while ^X P (pin) was a chord, so delete moved to ^X D, which frees ^D to delete forward in the boxes again.
- ^F (fork) still takes over the text box's forward-a-character.
- Don't add a single key just because a Ctrl letter looks free
- check it against the editing keys above and the text box's own keymap first

## Focused panes

- A focused pane is like a popup: it owns the keyboard and takes single keys of its own.
- In a PR diff, `v` toggles the current file’s local review mark and `V` toggles the remaining files filter, in the terminal and browser.
- ^G, ^Y on a PR and ^O’s PRs tab share `prScreenKey`. / filters, o opens GitHub, f cycles through conversation, description, diff and actions, Enter or → enters the pane and ← returns. Tab and Shift+Tab change tabs in ^O and flip views on PRs elsewhere. ^O narrows ^G to the selected session and ^Y to the PR owner.
- The needs-you screen (^Y) is the same screen: on a PR's row every key is the PR screen's; on a session's, ↑↓ j k ^P ^N / g G move, b ^D ^U read its conversation, and Enter or → gives its question or message box the keys.
- keys that read the right pane without moving the list (b, ^D, ^U, n, p, ], [, t, d, Tab) work whether the list or the pane has the keys (Space pages only in the pane: on the list it marks, as in ^O), as do m and M, which mark PRs to merge together, and a, x and c, which review the PR as the user on GitHub from a box Enter sends.
- ↑/↓, ^P/^N, the wheel, a link or a click on its row only show a held prompt (`enter answer`), and the list keeps the keyboard, as on ^Y. Its menu takes keys once you go in: Enter, → or a click on it, or Tab, Shift+Tab and auto-select landing there (`landOn`).
- Inside, its keys are (`heldKeysActive`; never behind help, a popup or a chord): ↑/↓, j/k, digits (highlight only), Space, ←, Enter, n (a note, choosing a single-select's highlighted option), Esc (with ❯ on Other… every key but ↑/↓, Enter and Esc types in its field) (see 1) and T as Claude Code's own menu does (see 2)
  - (1) back to the list from any step, until Enter or →
    - ← goes back a question, and from the first back to the list
    - Tab is never the menu's: it goes to the next session that needs you
  - (2) a permission prompt: ↑/↓, j/k, Enter or a digit sends its row at once, A yes and D no at once, Esc
    - no y/n
- Whatever has the keyboard keeps it, and Esc is the way back to the search: typing never moves the keyboard there by itself (stray.go).
  - On a held prompt a key it doesn't use does nothing, a paste included; text gets the dim `searchHint`. `elsewhere` lists the keys that keep their own job there: ^P/^N, Tab, the chords, ^O and the like. A new global key goes in it.
  - A question only its tab can answer drops the same keys when Tab or auto-select landed on it (`landed`, `tabQuestion`): Enter goes to its tab, ↑/↓ move the list, the first Esc leaves it, the next walks up. Reached any other way, typing there searches.
  - A question that takes the place of the message box being typed in drops what was still being typed (`boxGuard`), so it neither searches nor answers.
  - A popup or screen over a question only covers it: `heldFocus` is kept, so closing it gives the keys back, a question focused from a search included.
  - With a search typed and the keyboard in a message box or a question, the search row says `esc: back to this search` (`filterHint`).
- A search has the keys until it's cleared, and the list then keeps them. An Enter that clears it to go into a permission prompt goes in behind `heldGuard`
- none of them is a global key

## Every key shows its hint

- Every prefix and every popup shows its keys and what they do as soon as it opens, all of them, wrapped to the terminal's width rather than cut: a pending ^X or ^T draws `chordHint` (`chordXPairs`, `chordTPairs`) over the shared top row, and over the top of the list when it needs more rows
- a popup ends with its `hints(...)` row.
- `TestEveryChordHasAHint` checks every prefix at 80, 120 and 200 columns, that every chord ? help offers is in its prefix's row, and that every popup in `overPopups` draws its keys, so a new prefix, chord or popup can't ship without its hint
- Where a prompt or popup has the keyboard and no chord starts, ^X or ^T still takes the key after it (`noChord`, `chordOff`): the letter is dropped, never typed and never an answer.
- A box tells a whole chord from a typed ^ with `isChord`.
- A one-line prompt over the title rows is drawn by `boxRow`: what follows the box gives way to its text, longest first, then the text scrolls with its cursor in view.
- Any box drawn narrower than it was typed in goes through `fitBox`; setting `Width` on a copy cuts nothing.
- While such a prompt is open (`prompting`) the title row names no keys, since none but the prompt's works.

## The title row and chord hints

- `titlePrefix` starts the main list, ^O, ^Y and ^G with `ccs · version · ` at column zero. If counts, tabs or warnings need the space, omit the version first, then the name. `topLine` shows the version, count of listed sessions and notices. Settings give way to help, and help to warnings. The first typed character replaces the title with search. Prompts use the same row.
- Keep settings out of the header except the way back from real pane and hidden list, and the running phone service. A hidden list (`^T C list off`) shows too, as the way back.
- What waits on you is counted after `^Y`: the sessions, or, with none, the PRs it lists (`needsPRs`).
- A short note replaces the refresh text, then help and the version if needed. A query keeps its filter hint and count. The note must fit in full.
- An error or longer note over the list is wrapped to at most `errorRowsMax` rows (`errorLines`, which `listLayout` counts), since a failure's end is often the command that puts it right.
- While ^X or ^T waits for its second key (`chording()`), `chordHint` replaces the shared top row (and the top of the list, when it needs more rows) with the prefix and every key of `chordXPairs` or `chordTPairs` and what it does, no on/off toggles (beside a borrowed pane, ^T P, the whole hint goes in the band at its width, `borrowBandLines`)
- add a new chord there as well as to `shortcuts()`

## The ? popup

- `shortcuts()` / `hints()` / `helpPopup()` - the ? popup is in groups (moving around, this session, ^X on this session, ^X view and tools, ccs; an entry with no key is a heading, dropped when nothing under it applies), each line saying what happens
- `--help` and docs/usage.md use the same wording.
- Key hints everywhere use the compact labels (`keyEnter` enter, `keyTab` tab, `keyEsc` esc, `^F` for Ctrl+F; keys bold) via `hints()`.
- The only right-hand key hint in the title is `? help`.
- ? opens a popup of the keys that work right now, from `shortcuts()` (screen, selection, live or not, message box focus, a search typed, cswap installed; add new keys there with their condition).
- `runningKeys` are the keys that need a running session: ? lists those that don't work now too, dimmed under their group, never the palette or the web page (`shortcuts()` stays what works now). A new key that needs a running session goes there as well.
- From `helpTwoFrom` columns, when it wouldn't fit in one, ? takes two columns (`helpLines`), its groups whole and in order (`helpGroups`).
- It opens with the key to the list's symbols (`legendLines`), then `keyRule`, then the groups.
- The popup owns the keyboard (?/Esc close, Ctrl+C quits) and is overlaid last.
- It is never taller or wider than the screen: `helpLines` is every row, each entry wrapped under its key column to `helpWidth`, and `helpPopup` shows `helpRows` of them from `helpScroll` (↑↓ ^P/N ^J/K, PgUp/PgDn, space, the wheel; reset when it opens), with a scrollbar and `N–M of T, more below` in its footer when they don't all fit

## The command palette (^T F)

- `palette.go` - the command palette (^T F, `paletteKey`): a popup in `overPopups` that owns the keyboard (`paletteKeyMsg`, `paletteInput` an `editKey` box).
- Register each shortcut in `actions.go` with the exact Bubble Tea key names in order. Use `actionChoices` for help labels that group independent actions. `TestEveryHelpEntryHasAnAction` checks the help declarations.
- Its rows are `shortcuts()` (the ? help list, so one list and the same conditions) whose key `paletteSeq` can turn into key presses (^X/^T chords, ^R, ^L, ^O, ^F, ^S, ^Z, Ctrl+B, Tab, ⇧Tab, and `historyKeys`' Alt+←→ as a back row and a forward row; movement, typing and menu keys are left out)
- `paletteNames` gives every action a short name (its row's first column, `paletteNameCols`) and the other words people would type for it (usage: quota, tokens). A new action needs an entry: `TestPaletteNamesEveryAction`
- `paletteShown` filters by `transcript.QueryMatches` over all of it and the key, name matches first, then those words, then the description
- `paletteRecent` (memory only, `paletteRecentMax`) puts recently run ones first. On a PR, the palette shows the PR name and uses PR action names, aliases and history for chords that do something else on a session.
- Enter (`runPaletteRow`) closes it and replays the keys through `Update`, so an action runs exactly as its key does, y/n included
- the palette has no action code of its own.
- A row must never act on something the user hasn't seen: one for a PR of the session's (`palettePRs`, ^O ^X M/D/C/O/S) stops at ^O's PRs tab with a row chosen and a note naming the chord to press, since replaying it all acted on whichever PR came first. ^O ^X A (marking) still runs, always in the PRs tab.
  - Those rows are left out for a session with no PRs, the needs-you screen's name their PR, and the title names the selected session (`paletteOn`), since the popup covers a small screen.
- ^T F while it's open starts a ^T chord that closes it

The terminal and browser share ^X B. Only a successful sendDoneMsg marked fromBox puts its recipient first and resets the history cursor. Decisions handle the chord locally before the session list.
Moving to a different session outside the history walk resets it, including after reaching the end.
