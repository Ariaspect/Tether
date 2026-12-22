package codex

import (
	"encoding/json"
	"testing"
)

func TestLocalThreadWatcherRoutesTranscriptEvents(t *testing.T) {
	var changes int
	n := localThreadNotifications{handle: "watched", changed: func() { changes++ }}
	for _, row := range []struct{ method, params string }{
		{"item/completed", `{"threadId":"other","item":{"type":"userMessage"}}`},
		{"item/agentMessage/delta", `{"threadId":"watched","delta":"partial"}`},
		{"item/completed", `{"threadId":"watched","item":{"type":"commandExecution"}}`},
		{"item/completed", `{"threadId":"watched","item":{"type":"userMessage"}}`},
		{"item/completed", `{"threadId":"watched","item":{"type":"agentMessage"}}`},
		{"turn/completed", `{"threadId":"watched","turn":{"id":"finished"}}`},
	} {
		if err := n.Notification(row.method, json.RawMessage(row.params)); err != nil {
			t.Fatal(err)
		}
	}
	if changes != 3 {
		t.Fatalf("received %d transcript signals, want 3", changes)
	}
}
