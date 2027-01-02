package github

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A claim counts only while the process that made it runs, so a restart
// (sessions.RestartSession), which resumes the same conversation in a new
// process, would lose the session's PRs and Slack threads. The restart keeps
// a copy of them before it stops the session (HoldClaims) and gives them to
// the new process once it runs (CarryClaims). The copy is a file, so a resume
// that waits at a question in its tab, or a restart that died halfway, still
// gets them: ccs watch's passes and ccs claim carry whatever is held.
func init() {
	sessions.HoldClaims = HoldClaims
	sessions.CarryClaims = CarryClaims
	sessions.DropHeldClaims = dropHeldClaims
}

const (
	// heldClaimsKeep is how long a stopped session's claims wait for its resume.
	heldClaimsKeep = 24 * time.Hour
	// heldClaimsGuard is how long after the stop ccs watch leaves a held PR
	// unclaimed rather than claim it for the session that opened it.
	heldClaimsGuard = 10 * time.Minute
)

// heldClaims is one restarting session's claims, by PR and by Slack thread.
type heldClaims struct {
	At      time.Time          `json:"at"`
	PID     int                `json:"pid"` // the process being stopped
	Claims  map[string]PRClaim `json:"claims,omitempty"`
	Threads map[string]PRClaim `json:"threads,omitempty"`
}

func heldClaimsPath() string {
	return filepath.Join(filepath.Dir(state.SettingsPath), "restart-claims.json")
}

// loadHeldClaims is what is held, by session id (a Codex thread's, an agy
// conversation's); every change is made under the claims lock.
func loadHeldClaims() map[string]heldClaims {
	held := map[string]heldClaims{}
	state.ReadRecord(heldClaimsPath(), &held)
	if held == nil {
		held = map[string]heldClaims{}
	}
	return held
}

func saveHeldClaims(held map[string]heldClaims) error {
	if len(held) == 0 {
		if err := os.Remove(heldClaimsPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return state.SaveRecord(heldClaimsPath(), held)
}

// ownedBy: x is session id's claim, made by its process pid (Codex's and
// agy's claims name no process).
func (x PRClaim) ownedBy(id string, pid int) bool {
	if x.Kind == transcript.KindCodex || x.Kind == transcript.KindAgy {
		return x.Session == id || x.Thread == id
	}
	return x.Session == id && x.PID == pid
}

// HoldClaims keeps a copy of the claims session id's process pid holds, for
// the process a restart is about to resume it in.
func HoldClaims(id string, pid int) error {
	if err := CarryClaims(); err != nil { // an earlier restart's, still held
		return err
	}
	var serr error
	err := WithClaims(func(c *ClaimsFile) bool {
		h := heldClaims{At: time.Now().UTC(), PID: pid, Claims: map[string]PRClaim{}, Threads: map[string]PRClaim{}}
		pick := func(from map[string][]PRClaim, to map[string]PRClaim) {
			for target, cs := range from {
				if i := slices.IndexFunc(cs, func(x PRClaim) bool { return x.ownedBy(id, pid) }); i >= 0 {
					to[target] = cs[i]
				}
			}
		}
		pick(c.Claims, h.Claims)
		pick(c.Threads, h.Threads)
		held := loadHeldClaims()
		if _, had := held[id]; !had && len(h.Claims)+len(h.Threads) == 0 {
			return false
		}
		delete(held, id)
		if len(h.Claims)+len(h.Threads) > 0 {
			held[id] = h
		}
		serr = saveHeldClaims(held)
		return false
	})
	if err != nil {
		return err
	}
	return serr
}

// dropHeldClaims forgets session id's: it wasn't stopped after all.
func dropHeldClaims(id string) {
	if len(loadHeldClaims()) == 0 {
		return
	}
	WithClaims(func(*ClaimsFile) bool {
		held := loadHeldClaims()
		if _, ok := held[id]; ok {
			delete(held, id)
			if err := saveHeldClaims(held); err != nil {
				state.LogActivity("restart: couldn't drop the claims kept for %s: %v", id, err)
			}
		}
		return false
	})
}

// CarryClaims gives each held session that runs again, in another process
// than the one stopped, its claims back. One another running session has
// claimed meanwhile stays that session's. What is held for a session that
// isn't running yet waits, heldClaimsKeep at most.
func CarryClaims() error {
	if len(loadHeldClaims()) == 0 {
		return nil
	}
	live := LiveByPID()
	byID := map[string]PRClaim{}
	for _, s := range live {
		byID[s.Session] = s
	}
	codex, agy := sessions.LiveCodexSessions(), sessions.LiveAgySessions()
	var log []string
	var held map[string]heldClaims
	var dropped bool
	err := withClaims(func(c *ClaimsFile) bool {
		held = loadHeldClaims()
		changed := false
		for id, h := range held {
			// back is the claim as the resumed session holds it, false while
			// it isn't running.
			back := func(x PRClaim) (PRClaim, bool) {
				switch x.Kind {
				case transcript.KindCodex:
					s, ok := codex[id]
					return x, ok && s.PID != h.PID
				case transcript.KindAgy:
					s, ok := agy[id]
					return x, ok && s.PID != h.PID
				}
				s, ok := byID[id]
				if !ok || s.PID == h.PID && s.ProcStart == x.ProcStart {
					return x, false
				}
				x.PID, x.ProcStart, x.Name = s.PID, s.ProcStart, s.Name
				return x, true
			}
			waits := false
			give := func(from map[string]PRClaim, to map[string][]PRClaim) {
				for target, x := range from {
					x, ok := back(x)
					if !ok {
						waits = true
						continue
					}
					cs := to[target]
					if i := oldestLive(cs, live); i >= 0 {
						if o := cs[i]; o.Session != x.Session {
							log = append(log, "restart "+x.Name+": "+target+" stays with "+ownerName(o, live)+", which claimed it meanwhile")
						}
						continue
					}
					to[target] = []PRClaim{x}
					changed = true
					log = append(log, "restart "+x.Name+": still owns "+target)
				}
			}
			if c.Threads == nil {
				c.Threads = map[string][]PRClaim{}
			}
			give(h.Claims, c.Claims)
			give(h.Threads, c.Threads)
			if !waits || time.Since(h.At) > heldClaimsKeep {
				delete(held, id)
				dropped = true
			}
		}
		return changed
	}, func() error {
		if dropped {
			return saveHeldClaims(held)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(log)
	for _, l := range log {
		state.LogActivity("%s", strings.TrimSpace(l))
	}
	return nil
}

// heldPRs is the PRs of sessions stopped by a restart within
// heldClaimsGuard: ccs watch claims none of them for the session that
// opened it meanwhile, since their owner is on its way back.
func heldPRs(now time.Time) map[string]bool {
	out := map[string]bool{}
	for _, h := range loadHeldClaims() {
		if now.Sub(h.At) < heldClaimsGuard {
			for pr := range h.Claims {
				out[pr] = true
			}
		}
	}
	return out
}
