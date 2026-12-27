package mcp

import (
	"errors"
	"slices"
	"strings"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/state"
	"github.com/agentic-utils/ccs/internal/transcript"
)

// A PR event can be retired immediately after the queue accepts it.
// Keep the inbox copy as evidence for ordinary closes and the last
// automatic close check, even if the event subscription has since gone.
func queuePRNotice(id, name, sender, text string) error {
	if id == "" {
		return errors.New("missing Codex notice recipient")
	}
	m := storedMsg{ID: newMsgID(), From: msgParty{ID: strings.ReplaceAll(sender, " ", "-"), Name: sender, Kind: "ccs"},
		To: msgParty{ID: id, Name: name, Kind: transcript.KindCodex}, Text: text}
	if err := beginNotice(m); err != nil {
		return err
	}
	err := sessions.CodexQueue(id, text)
	uncertain := uncertainQueue(transcript.KindCodex, err)
	var saveErr error
	if err != nil && !uncertain {
		// The caller still owns definite failures and their retries.
		saveErr = withMessages(func(s *msgStore) bool {
			i := slices.IndexFunc(s.Messages, func(entry storedMsg) bool { return entry.ID == m.ID && entry.Pushing })
			if i < 0 {
				return false
			}
			s.Messages = slices.Delete(s.Messages, i, i+1)
			return true
		})
	} else {
		how := "codex queue"
		if uncertain {
			how = ""
		}
		saveErr = recordPush(m.ID, how, uncertain, text)
	}
	if saveErr != nil {
		// Leave the recoverable in-flight entry. An accepted queue command
		// must not be retried just because the result could not be saved.
		state.LogActivity("PR notice %s: could not record dispatch result: %v", m.ID, saveErr)
	}
	return err
}
