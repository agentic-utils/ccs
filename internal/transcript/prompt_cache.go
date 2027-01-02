package transcript

import "time"

// PromptCache estimates the cached prefix, independently of cumulative billing.
// Longer-lived blocks precede shorter ones. A hit refreshes the prefix read.
// https://platform.claude.com/docs/en/build-with-claude/prompt-caching
type PromptCache struct {
	At          time.Time
	Hour, Short int
	reply       string
}

func (p *PromptCache) observe(r *RawMessage) {
	u := r.Message.Usage
	read, h, s := u.CacheReadInputTokens, u.CacheCreation.Ephemeral1h, u.CacheCreation.Ephemeral5m
	if read+h+s+u.CacheCreationInputTokens == 0 || r.Message.ID != "" && r.Message.ID == p.reply {
		return
	}
	// The first record of a reply approximates the request start. Repeated
	// content blocks are not new requests. An unsplit write has no known TTL.
	if h+s == 0 && u.CacheCreationInputTokens > 0 {
		*p = PromptCache{}
		return
	}
	at, err := time.Parse(time.RFC3339Nano, r.Timestamp)
	if err != nil {
		*p = PromptCache{}
		return
	}
	// On a partial hit retain only the recognised prefix. For an unseen
	// prefix use the first known write's lifetime, if available.
	long := min(read, p.Hour)
	if h > 0 || p.Hour > 0 && p.Short == 0 {
		long = read
	}
	if h+s == 0 && p.Hour+p.Short == 0 {
		return
	}
	*p = PromptCache{At: at, Hour: long + h, Short: read - long + s, reply: r.Message.ID}
}

// Expiry gives the first deadline and the volume already past its lifetime.
func (p PromptCache) Expiry(now time.Time) (until time.Time, cold int) {
	if p.At.IsZero() {
		return
	}
	until = p.At.Add(time.Hour)
	if !now.Before(until) {
		cold = p.Hour
	}
	if p.Short > 0 {
		until = p.At.Add(5 * time.Minute)
		if !now.Before(until) {
			cold += p.Short
		}
	}
	return
}
