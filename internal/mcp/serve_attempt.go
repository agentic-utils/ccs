package mcp

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// A phone can retry a confirmed POST after the action succeeded but
// before it received the result. Only a new confirmation page can issue
// a new attempt. Expiry, eviction and server restarts cannot rearm one.
const (
	phoneAttemptLife  = 30 * time.Minute
	phoneAttemptLimit = 256
)

type phoneAttempts struct {
	sync.Mutex
	entries map[string]*phoneAttempt
}
type phoneAttempt struct {
	match   [sha256.Size]byte
	until   time.Time
	running bool
	result  phoneResult
}
type phoneResult struct {
	status        int
	heading, text string
}

// Keep a fingerprint of the original form instead of the draft. Both
// stages use formAction, including its normalisation of line breaks.
func attemptMatch(email string, a action) [sha256.Size]byte {
	data, _ := json.Marshal(struct {
		Email  string
		Action action
	}{email, a})
	return sha256.Sum256(data)
}

func (b *phoneAttempts) issue(email string, a action, now time.Time) string {
	id := newToken()
	entry := &phoneAttempt{match: attemptMatch(email, a), until: now.Add(phoneAttemptLife)}
	b.Lock()
	defer b.Unlock()
	if b.entries == nil {
		b.entries = make(map[string]*phoneAttempt)
	}
	var oldest string
	for key, v := range b.entries {
		if v.running {
			continue
		}
		if !now.Before(v.until) {
			delete(b.entries, key)
			continue
		}
		if oldest == "" || v.until.Before(b.entries[oldest].until) {
			oldest = key
		}
	}
	if len(b.entries) >= phoneAttemptLimit {
		if oldest == "" {
			return ""
		} // unreachable with fewer request slots than entries
		delete(b.entries, oldest)
	}
	b.entries[id] = entry
	return id
}

func (b *phoneAttempts) run(id, email string, a action, now func() time.Time, perform func() phoneResult) phoneResult {
	match := attemptMatch(email, a)
	b.Lock()
	entry := b.entries[id]
	switch {
	case entry == nil || entry.match != match || !entry.running && !now().Before(entry.until):
		b.Unlock()
		return phoneResult{http.StatusConflict, "Confirmation out of date", "Check the session before starting again. A previous request may already have taken effect."}
	case entry.running:
		b.Unlock()
		return phoneResult{http.StatusAccepted, "Already processing", "Check the session for the result. This request is already in progress."}
	case entry.result.status != 0:
		result := entry.result
		b.Unlock()
		return result
	}
	entry.running = true
	b.Unlock()
	// Never hold the lock over a send or session operation. Save the
	// result before writing the first response, even on a queue timeout.
	result := phoneResult{http.StatusConflict, "Outcome unknown", "Check the session before trying again."}
	defer func() {
		b.Lock()
		entry.running = false
		entry.until = now().Add(phoneAttemptLife)
		entry.result = result
		b.Unlock()
	}()
	result = perform()
	return result
}
