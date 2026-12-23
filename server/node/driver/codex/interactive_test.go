package codex

import (
	"encoding/json"
	"runtime"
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

func TestCodexNativePolicy(t *testing.T) {
	resume := driver.NativePolicy{Mode: driver.NativeResume, ReleaseIdle: true}
	supported := driver.NativePolicy{Mode: driver.NativeLive, StartServer: true}
	if runtime.GOOS == "windows" {
		supported = resume
	}
	for version, want := range map[string]driver.NativePolicy{
		"codex-cli 0.177.4": supported,
		"0.178.0":           supported,
		"0.177.3":           resume,
		"unknown":           resume,
	} {
		if got := driver.NativePolicyFor(&Driver{}, version); got != want {
			t.Errorf("%q: got %+v, want %+v", version, got, want)
		}
	}
}

func TestLinkedCodexRejectsDifferentThread(t *testing.T) {
	p := newFakeProcess(func(method string, params json.RawMessage) any {
		if method == "thread/resume" {
			return map[string]any{"thread": map[string]string{"id": "other"}}
		}
		return thread(method, params)
	})
	c := start(p, driver.Spec{Resume: "selected", StrictResume: true})
	defer c.Close()
	<-c.ready
	if c.readyErr == nil {
		t.Fatal("accepted a different thread")
	}
	for ev := range c.Events() {
		if _, ok := ev.(driver.Handle); ok {
			t.Fatal("published an unrelated thread ID")
		}
	}
	if c.Err() == nil {
		t.Fatal("accepted a different thread")
	}
}
