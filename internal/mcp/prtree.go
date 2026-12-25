package mcp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// runPRs is list_prs' rows (ccs prs); tests stub it.
var runPRs = github.RunPRs

// prTreeCall is list_prs with tree: list_prs' rows (open, or merged with
// merged) kept to the PRs a session and every session below it in the
// launch records (children, theirs...) touched, as the list's preview and
// ^O count them (github.PRsOf). The session is session by name, else the
// caller; every session with its name counts as it (a /clear makes a new
// one). Each row gains touched_by, the tree's sessions that touched it.
func prTreeCall(session string, merged bool, load mcpSource) (string, error) {
	name, id := strings.TrimSpace(session), ""
	if name == "" {
		c, ok := sessions.CallingSession()
		switch {
		case !ok:
			return "", errors.New("couldn't tell which session is calling; pass session")
		case c.Name == "" && c.ID == "":
			return "", errors.New("this session has no name: pass session, or /rename it first")
		}
		name, id = c.Name, c.ID
	}
	convs, err := load()
	if err != nil {
		return "", fmt.Errorf("couldn't read sessions: %v", err)
	}
	touched := treePRs(convs, sessions.LoadParents(), name, id)
	if touched == nil {
		return "", fmt.Errorf("no session named %s", cmp.Or(name, id))
	}
	args := []string{"--json"}
	if merged {
		args = append(args, "--merged")
	}
	var out, errs strings.Builder
	if runPRs(args, &out, &errs) != 0 {
		return "", errors.New(cmp.Or(strings.TrimSpace(errs.String()), "list_prs failed"))
	}
	var rows []map[string]any
	var into any = &rows // --merged is a list; the open PRs are under prs
	if !merged {
		into = &struct {
			PRs *[]map[string]any `json:"prs"`
		}{&rows}
	}
	if err := json.Unmarshal([]byte(out.String()), into); err != nil {
		return "", fmt.Errorf("couldn't read ccs prs: %v", err)
	}
	kept := []map[string]any{}
	for _, r := range rows {
		u, _ := r["pr"].(string)
		if by := touchedBy(touched, u); len(by) > 0 {
			r["touched_by"] = by
			kept = append(kept, r)
		}
	}
	b, _ := json.MarshalIndent(kept, "", "  ")
	return string(b) + "\n", nil
}

// touchedBy is who touched the PR at u, or at another address of it: a
// renamed repo's PR is listed once, under one of the two.
func touchedBy(touched map[string][]string, u string) []string {
	by := slices.Clone(touched[u])
	for _, other := range slices.Sorted(maps.Keys(touched)) {
		if other == u || !github.SameNumber(other, u) || !github.SamePR(other, u, savedCreated()) {
			continue
		}
		for _, who := range touched[other] {
			if !slices.Contains(by, who) {
				by = append(by, who)
			}
		}
	}
	return by
}

// savedCreated is when each PR ccs watch's saved state holds was opened.
func savedCreated() func(string) string {
	st, _ := github.LoadPRWatchState()
	return func(u string) string {
		if p := st.PRs[u]; p != nil {
			return p.CreatedAt
		}
		return ""
	}
}

// runningIDs is the running sessions' ids, so a record's own session is
// followed through a rename, never whoever has its old name.
func runningIDs() map[string]bool {
	out := map[string]bool{}
	for id := range sessions.RunningNames() {
		out[id] = true
	}
	return out
}

// treePRs is each PR the sessions named name (or with id) and every session
// below them touched, with the names of those that did, root first, then
// breadth first. nil when no session is name or id.
func treePRs(convs []transcript.Conversation, recs sessions.ParentsFile, name, id string) map[string][]string {
	kids := map[string][]string{}
	for child, parent := range sessions.ResolveLiveParents(convs, recs, runningIDs()) {
		kids[parent] = append(kids[parent], child)
	}
	byID := make(map[string]transcript.Conversation, len(convs))
	var level []string
	seen := map[string]bool{}
	for _, c := range convs {
		byID[c.SessionID] = c
		if (name != "" && c.Title == name) || (id != "" && c.SessionID == id) {
			level = append(level, c.SessionID)
			seen[c.SessionID] = true
		}
	}
	if len(level) == 0 {
		return nil
	}
	out := map[string][]string{}
	for len(level) > 0 {
		var next []string
		for _, sid := range level {
			c := byID[sid]
			who := cmp.Or(c.Title, c.SessionID)
			for _, u := range github.PRsOf(c) {
				if !slices.Contains(out[u], who) {
					out[u] = append(out[u], who)
				}
			}
			k := slices.Clone(kids[sid])
			slices.Sort(k)
			for _, ch := range k {
				if !seen[ch] {
					seen[ch] = true
					next = append(next, ch)
				}
			}
		}
		level = next
	}
	return out
}
