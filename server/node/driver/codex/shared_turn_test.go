package codex

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kheesu/tether/server/node/driver"
)

func TestSharedTurnReplaysOnlyItsOwnEarlyEvents(t *testing.T) {
	var p *fakeProcess
	p = newFakeProcess(func(method string, _ json.RawMessage) any {
		switch method {
		case "thread/resume":
			return map[string]any{"thread": map[string]any{"id": "shared"}, "model": "gpt-6.2-sol"}
		case "thread/read":
			return map[string]any{"thread": map[string]any{"status": map[string]any{"type": "idle"}}}
		case "turn/start":
			for _, line := range []string{
				`{"method":"turn/started","params":{"threadId":"shared","turn":{"id":"desktop"}}}`,
				`{"id":"desktop-approval","method":"item/commandExecution/requestApproval","params":{"threadId":"shared","turnId":"desktop","itemId":"other-cmd","command":"pwd"}}`,
				`{"method":"turn/completed","params":{"threadId":"shared","turn":{"id":"desktop","status":"completed"}}}`,
				`{"method":"turn/started","params":{"threadId":"shared","turn":{"id":"tether"}}}`,
				`{"id":"tether-approval","method":"item/commandExecution/requestApproval","params":{"threadId":"shared","turnId":"tether","itemId":"own-cmd","command":"pwd"}}`,
				`{"method":"item/completed","params":{"threadId":"shared","turnId":"tether","item":{"id":"reply","type":"agentMessage","text":"Tether reply"}}}`,
				`{"method":"turn/completed","params":{"threadId":"shared","turn":{"id":"tether","status":"completed"}}}`,
			} {
				p.lines <- []byte(line)
			}
			return map[string]any{"turn": map[string]any{"id": "tether"}}
		default:
			return thread(method, nil)
		}
	})
	c := newConn(p, driver.Spec{Resume: "shared", Cwd: "/w", TrackNativeTurns: true})
	c.shared = new(sharedTurnEvents)
	c.start()
	t.Cleanup(func() {
		_ = c.Close()
		for range c.Events() {
		}
	})
	select {
	case <-c.ready:
		if c.readyErr != nil {
			t.Fatal(c.readyErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared handshake did not complete")
	}
	if err := c.Send(driver.Input{Text: "hi"}); err != nil {
		t.Fatal(err)
	}

	starts, approvals, replies := 0, 0, 0
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-c.Events():
			switch ev := ev.(type) {
			case driver.NativeTurnStarted:
				if ev.ID != "tether" {
					t.Fatalf("claimed a different client's turn: %s", ev.ID)
				}
				starts++
			case driver.Upsert:
				if prompt := ev.Item.GetPrompt(); prompt != nil {
					if prompt.ToolItem != "own-cmd" {
						t.Fatalf("claimed a different client's approval: %s", prompt.ToolItem)
					}
					if err := c.Answer(ev.Item, "accept", ""); err != nil {
						t.Fatal(err)
					}
					approvals++
				}
				if ev.Item.GetText().GetText() == "Tether reply" {
					replies++
				}
			case driver.TurnEnded:
				if starts != 1 || approvals != 1 || replies != 1 || ev.Err != nil {
					t.Fatalf("shared turn events: starts=%d approvals=%d replies=%d err=%v", starts, approvals, replies, ev.Err)
				}
				return
			}
		case <-deadline:
			t.Fatal("shared turn did not finish")
		}
	}
}
