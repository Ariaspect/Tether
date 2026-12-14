package claude

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/kheesu/tether/server/node/driver"
)

func TestRemoteControlSharesExternalMessages(t *testing.T) {
	process := newFake()
	c := newConn(process, driver.Settings{})
	c.release()
	if err := c.SetRemoteControl(true, "Disposable test"); err != nil {
		t.Fatal(err)
	}
	request := process.request(t, "remote_control")
	if request.Request["enabled"] != true || request.Request["keep_session_on_exit"] != false || request.Request["name"] != "Disposable test" {
		t.Fatalf("unexpected Remote Control arguments: %v", request.Request)
	}
	response := fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{"bridge_session_id":"session_1","bridge_epoch":5,"session_url":"https://claude.ai/code/session_1?token=private","connect_url":"https://example.invalid/private"}}}`, request.RequestID)
	events := feed(t, c, []byte(response))
	state := events[0].(driver.ClaudeRemoteControl).State
	if !state.Enabled || state.SessionUrl != "https://claude.ai/code/session_1" {
		t.Fatalf("unexpected published bridge state: %v", state)
	}
	if err := c.Send(driver.Input{Text: "from Tether"}); err != nil {
		t.Fatal(err)
	}
	local := process.next(t)
	user := func(id, text string) []byte {
		t.Helper()
		line, err := json.Marshal(map[string]any{"type": "user", "uuid": id, "isReplay": true, "message": userMessage{Role: "user", Content: text}})
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	if local.UUID == "" || len(feed(t, c, user(local.UUID, "from Tether"))) != 0 {
		t.Fatal("did not suppress Tether's own user echo")
	}
	fromRemote := feed(t, c, user("remote-id", "from Claude"))
	if len(fromRemote) != 1 || fromRemote[0] != (driver.ExternalUserMessage{ID: "remote-id", Text: "from Claude"}) {
		t.Fatalf("external prompt not delivered: %v", fromRemote)
	}
	if feed := feed(t, c, []byte(`{"type":"system","subtype":"bridge_state","state":"failed","bridge_epoch":4,"detail":"previous connection"}`)); len(feed) != 0 {
		t.Fatalf("stale bridge reported an update: %v", feed)
	}
	if err := c.SetRemoteControl(false, ""); err != nil {
		t.Fatal(err)
	}
	request = process.request(t, "remote_control")
	events = feed(t, c, []byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q}}`, request.RequestID)))
	if events[0].(driver.ClaudeRemoteControl).State.Enabled {
		t.Fatal("Remote Control was still enabled after disabling")
	}
}
