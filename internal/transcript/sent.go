package transcript

import (
	"encoding/json"
	"regexp"
	"slices"
)

type pendingSend struct{ call, to, text string }

func (c *Conversation) sentCall(call string, input json.RawMessage) {
	var a struct{ To, Text string }
	if call != "" && json.Unmarshal(input, &a) == nil && a.To != "" && a.Text != "" {
		c.pendingSends = append(slices.Clone(c.pendingSends), pendingSend{call, a.To, a.Text})
	}
}

// Match the tool result by call ID, never by text or send order.
var sentID = regexp.MustCompile(`(?:Sent |Queued |Put |Couldn't push |Codex queue unconfirmed for )(m-[a-f0-9]{10})\b`)

func (c *Conversation) sentResult(call string, output json.RawMessage, ts string) {
	for i, p := range c.pendingSends {
		if p.call != call {
			continue
		}
		c.pendingSends = slices.Delete(slices.Clone(c.pendingSends), i, i+1)
		id := sentID.FindStringSubmatch(ResultText(output))
		if id == nil {
			return
		}
		c.HasSends = true
		c.Messages = append(c.Messages, Message{Role: "sent", Text: p.text, To: p.to, Ts: ts})
		c.notePeer(PeerRef{Idx: len(c.Messages) - 1, Sent: true, Addr: p.to, Key: peerKey(p.text), MessageID: id[1]})
		return
	}
}
