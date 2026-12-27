package sessions

import "testing"

func TestReceiptBatch(t *testing.T) {
	for _, key := range []string{"a", "b"} {
		SentMsgs.Store(key, "to-"+key)
		t.Cleanup(func() { SentMsgs.Delete(key) })
	}
	got := parseReceipts([]byte(`{"type":"control","action":"peer_message_status","status":"dropped","orig_msg_id":"a","dropped_msg_ids":["a","b","b","unknown"],"drop_reason":"busy"}`))
	if len(got) != 2 || got[0].ID != "to-a" || got[1].ID != "to-b" || got[0].MsgID != "a" || got[1].MsgID != "b" || got[1].Reason != "busy" {
		t.Fatalf("dropped messages: %+v", got)
	}
	for _, s := range []string{"held", "delivered", "other"} {
		line := `{"type":"control","action":"peer_message_status","orig_msg_id":"a","dropped_msg_ids":["b"],"status":"` + s + `"}`
		n := 1
		if s == "other" {
			n = 0
		}
		if got := parseReceipts([]byte(line)); len(got) != n || n == 1 && got[0].MsgID != "a" {
			t.Fatalf("%s settled the wrong messages: %+v", s, got)
		}
	}
}
