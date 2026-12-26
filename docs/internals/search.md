---
title: Searching and filtering
read_before: changing the search rule, filters, ranking or HITS (transcript.go, filters.go, ui.go)
---

# Searching and filtering

## The one search rule

- `transcript.Search` (`search.go`, from `ParseSearch` on the free words `SplitQuery` leaves) is the one search rule, shared by the list filter, HITS, highlighting, the preview's matches, code-block expansion and `ccs mcp` (`search_sessions`, `read_session`'s query):
  - words: each starts a word in the text (see 1), all in any order within one part of the search text, i.e. the same message or the id/title/project (parts are joined by `transcript.SearchSep`), or all in the session's name, its dashes also read as spaces
    - (1) `startsWord`: "self" matches "self-revoke" and "selfish", not "itself"; scripts without spaces between words match anywhere
  - "in quotes": exactly as written, but for the spaces between its words
  - a pattern (one Go regexp, the text verbatim) only when what is outside quotes has one of `patternSigns`; ordinary text (main.go, foo(), C++, `a || b`, ^X) must never have one, so add a case to `TestParseSearchPatternOrWords` with each new sign
- When no conversation has a message with every word, `Search.Apart` lists those with them in different messages, so a search by two things remembered still finds it
  - its `Match` takes a message with any of the words, so HITS is never 0
  - the list marks the query with `apartMark` (`m.apart`, `freeQuery`), so hits and previews kept by query stay right, and the search row says so (`filterHint`)
- `transcript.QueryMatches` is the plain-word half, for the command palette, the PR screen and the links list.
- `highlight` marks each word at word starts.
- A session whose whole name is the search (`Search.ExactName`, dashes as spaces, its title or running name) ranks `RankExact`: above every other, running or not, in the list and `search_sessions`.
- The rest rank by `Search.MatchSession` (named after the query, `Search.MatchName` on the title, user-set or Claude's own, never the first message; then the words together as a phrase via `transcript.hasPhrase`, then the rest), newest first within each
- a running session's Claude Code name (`SessionStat.Name`, a `--name` or ccs launch name) also matches and ranks as a name hit (`matchItem`, shared by `updateFilter` and `applyLive`, which re-ranks a changed session; `sortList` upgrades a rank when that name arrives later), and `search_sessions` does the same from `liveSessions`, running sessions first

## Search filters

- `transcript.SplitQuery()` / `transcript.ParseQuery()` / `transcript.Query` / `matchItem()` / `filterMatch()` - search filters (`internal/transcript/filters.go`): GitHub-style `is:` `pr:` `in:` `age:` `kind:` words, `-` negating, split from the free words
- a word that isn't a known key with a valid value stays free text, and a bare `is:` is neither.
- Only `Query.Words` reach `Search`, HITS (`hitCount`, `hasFreeWords`: no `⌕` column for filters alone), highlighting, the preview's matches and `^]` (`freeQuery`).
- `Filter.MatchConv` decides in:/age:/kind:/is:headless from the conversation (`GroupFolder` is `groupKey`)
- `filterMatch` (tui) the rest from list state: is: as `titleColour` (waiting includes a held prompt; stuck is `isStuck`, the red !, and is none of asked, busy, idle or done; idle includes done; done is idle and `unseen`), pr: as `prCounts` (failing is `PRFix`).
- `is:headless` skips `hideHeadless`.
- `updateFilter` narrows from the last results only when `Query.Narrows` (free text extends the old and every old filter is still there: `age:<1d` to `age:<10d` widens) and the last query wasn't empty or headless-hiding
- `refilterState` filters again on every changing message while a state, PR or age filter is in the query, keeping the selection.
- The selected session stays listed when it stops matching a search you didn't change (`keepSelected`, `keptMatch`; `applyLive` does the same), until you move off it (`dropKept`): the cursor would otherwise land on its neighbour, which the next key or message would go to.
- `PendingFilter` / `filterHint` put a key's values, dim, in the account's place on the search row while one is typed.
- `noMatchLines` (regex.go) fills the preview's place when a search leaves the list empty: that nothing matches, a `key:value` that isn't a filter with the values its key takes, or how the words, quotes or pattern were read
- MCP `search_sessions` takes the filters it can answer without the list (`mcpFilterKnown`: in, age, kind, is:live/closed/busy/idle/waiting/stuck/headless; stuck through `stuckLive`, the others the raw status) and refuses the rest

## The HITS column

- `hitCount()` / `countHits()` - HITS column (`⌕N`, `hitGlyph`), shown only while a search is typed (`searching()`).
- Memoised per-query HITS count (messages containing every query word), keyed by SessionID, so `sidebarRow` doesn't rescan every visible row each frame

## Jumping between hits

- `hitLinesIn()` / `jumpHit()` - with a search typed, Ctrl+] / Ctrl+\ step to the next / previous hit, wrapping, every one in turn; one not on screen is scrolled to the top.
- `currentHit` is the one they step from: `m.hitCur` (last stepped to, or the newest `seekHit` found) while it's in view, else the first in view, so scrolling away and stepping goes on from what you see
- Hits are the lines `buildPreviewLines` marks `▶` (never body text, which is indented), so nothing extra is cached
- `seekHit` (Update's tail) returns to an explicitly chosen hit (otherwise the newest) once per search and session (`hitSought`), when none of it is scrolled yet
- `renderPreview` draws the current hit's ▶ reversed, and adds `hit i/N` to the header's pinned-date line while searching, or `N hits, none in view`
- `previewQuery` is what the preview is searched for: "" for a session with no hits (found by its name or folder), which is drawn whole
