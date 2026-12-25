---
title: Searching and filtering
read_before: changing the search rule, filters, ranking or HITS (transcript.go, filters.go, ui.go)
---

# Searching and filtering

## The one search rule

- `transcript.QueryMatches()` / `transcript.ContainsAll()` / `transcript.nameWords()` / `transcript.MatchRank()` - the one search rule, shared by the list filter, HITS, the preview's matches, code-block expansion and `ccs mcp`: every word of the query starts a word in the text (see 1), in any order within one part of the search text, i.e. the same message or the id/title/project (parts are joined by `transcript.SearchSep`, so the list never shows a session with 0 HITS), or every word appears in the session's name with dashes/underscores read as spaces
  - (1) `transcript.wordStartIndex`: "self" matches "self-revoke" and "selfish", not "itself"
    - no mid-word fragments
- `highlight` marks each word at word starts.
- Results rank by `transcript.MatchRank` (named after the query, `transcript.NameMatches` on the title, user-set or Claude's own, never the first message; then the words together as a phrase via `transcript.hasPhrase`, then the rest), newest first within each
- a running session's Claude Code name (`SessionStat.Name`, a `--name` or ccs launch name) also matches and ranks as a name hit (`matchItem`, shared by `updateFilter` and `applyLive`, which re-ranks a changed session; `sortList` upgrades a rank when that name arrives later), and `search_sessions` does the same from `liveSessions`, running sessions first
- typing more narrows from the previous results only when the new query extends the old one (`HasPrefix`)

## Search filters

- `transcript.ParseQuery()` / `transcript.Query` / `matchItem()` / `filterMatch()` - search filters (`internal/transcript/filters.go`): GitHub-style `is:` `pr:` `in:` `age:` `kind:` words, `-` negating, split from the free words
- a word that isn't a known key with a valid value stays free text, and a bare `is:` is neither.
- Only `Query.Words` reach `QueryMatches`, HITS (`hitCount`, `hasFreeWords`: no `⌕` column for filters alone), highlighting, the preview's matches and `^]` (`freeQuery`).
- `Filter.MatchConv` decides in:/age:/kind:/is:headless from the conversation (`GroupFolder` is `groupKey`)
- `filterMatch` (tui) the rest from list state: is: as `titleColour` (waiting includes a held prompt; idle includes done; done is idle and `unseen`), pr: as `prCounts` (failing is `PRFix`).
- `is:headless` skips `hideHeadless`.
- `updateFilter` narrows from the last results only when `Query.Narrows` (free text extends the old and every old filter is still there: `age:<1d` to `age:<10d` widens) and the last query wasn't empty or headless-hiding
- `refilterState` filters again on every changing message while a state, PR or age filter is in the query, keeping the selection.
- `PendingFilter` / `filterHint` put a key's values, dim, in the account's place on the search row while one is typed.
- `noMatchLines` (regex.go) fills the preview's place when a search leaves the list empty: that nothing matches, a `key:value` that isn't a filter with the values its key takes, or that words are matched side by side with the `.*` pattern to try
- MCP `search_sessions` takes the filters it can answer without the list (`mcpFilterKnown`: in, age, kind, is:live/closed/busy/idle/waiting/headless) and refuses the rest

## The HITS column

- `hitCount()` / `countHits()` - HITS column (`⌕N`, `hitGlyph`), shown only while a search is typed (`searching()`).
- Memoised per-query HITS count (messages containing every query word), keyed by SessionID, so `sidebarRow` doesn't rescan every visible row each frame

## Jumping between hits

- `hitLinesIn()` / `jumpHit()` - with a search typed, Ctrl+] / Ctrl+\ put the next / previous hit at the top of the preview (wrapping; skips hits that share the final screen).
- Hits are the lines `buildPreviewLines` marks `▶` (never body text, which is indented), so nothing extra is cached
- `renderPreview` adds `hit i/N` to the header's pinned-date line while searching
