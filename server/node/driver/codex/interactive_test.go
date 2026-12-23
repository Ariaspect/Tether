package codex

import (
	"encoding/json"
	"testing"

	"github.com/kheesu/tether/server/node/driver"
)

func TestTerminalMessages(t *testing.T) {
	c := newConn(newFakeProcess(nil), driver.Spec{})
	c.endpoint = "unix:///private/app.sock"
	c.threadID = "th"
	close(c.ready)
	if addr, _, err := c.InteractiveClient(t.Context()); err != nil || len(addr) != 2 || addr[0] != "--remote" || addr[1] != c.endpoint {
		t.Fatalf("endpoint %q: %v", addr, err)
	}
	for _, row := range []struct{ method, data string }{
		{"turn/started", `{"threadId":"th","turn":{"id":"turn"}}`},
		{"item/started", `{"threadId":"th","item":{"type":"userMessage","id":"web","clientId":null,"content":[{"type":"text","text":"echo"}]}}`},
		{"item/started", `{"threadId":"th","item":{"type":"userMessage","id":"cli","clientId":"tui","content":[{"type":"text","text":"from CLI"}]}}`},
		{"item/completed", `{"threadId":"th","item":{"type":"userMessage","id":"cli","clientId":"tui","content":[{"type":"text","text":"from CLI"}]}}`},
		{"item/started", `{"threadId":"th","item":{"type":"agentMessage","id":"reply","text":""}}`},
		{"item/agentMessage/delta", `{"threadId":"th","itemId":"reply","delta":"answer"}`},
	} {
		if err := c.Notification(row.method, json.RawMessage(row.data)); err != nil {
			t.Fatal(err)
		}
	}
	if ev := next(t, c); ev != (driver.NativeTurnStarted{ID: "turn"}) {
		t.Fatalf("start: %v", ev)
	}
	if ev := next(t, c); ev != (driver.ExternalUserMessage{ID: "cli", Text: "from CLI"}) {
		t.Fatalf("input: %v", ev)
	}
	if ev, ok := next(t, c).(driver.Upsert); !ok || ev.Item.Id != "reply" {
		t.Fatalf("expected the reply, got %v", ev)
	}
	if ev := next(t, c); ev != (driver.Delta{Item: "reply", Text: "answer"}) {
		t.Fatalf("stream: %v", ev)
	}
}
