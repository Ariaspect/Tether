package claude

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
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
	done := requireBridge(t, c, "2.1.353 (Claude Code)", state.SessionUrl)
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
	if stale := feed(t, c, []byte(`{"type":"user","uuid":"old","bridge_epoch":4,"isReplay":true,"message":{"role":"user","content":"stale"}}`)); len(stale) != 0 {
		t.Fatal("accepted a prompt from a previous bridge")
	}
	if repeated := feed(t, c, user("remote-id", "from Claude")); len(repeated) != 0 {
		t.Fatalf("duplicate remote replay delivered: %v", repeated)
	}
	if feed := feed(t, c, []byte(`{"type":"system","subtype":"bridge_state","state":"failed","bridge_epoch":4,"detail":"previous connection"}`)); len(feed) != 0 {
		t.Fatalf("stale bridge reported an update: %v", feed)
	}
	if requireBridge(t, c, "2.1.353", state.SessionUrl) != done {
		t.Fatal("stale failure replaced the active bridge")
	}
	if err := c.SetRemoteControl(false, ""); err != nil {
		t.Fatal(err)
	}
	request = process.request(t, "remote_control")
	events = feed(t, c, []byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q}}`, request.RequestID)))
	if events[0].(driver.ClaudeRemoteControl).State.Enabled {
		t.Fatal("Remote Control was still enabled after disabling")
	}
	requireRevoked(t, c, done)
}

func requireBridge(t *testing.T, c *conn, version, url string) <-chan struct{} {
	t.Helper()
	args, done, err := c.InteractiveBridge(version)
	if err != nil || done == nil || !slices.Equal(args, []string{"--cloud", url}) {
		t.Fatalf("InteractiveBridge(%q) = %v, %v, %v", version, args, done, err)
	}
	select {
	case <-done:
		t.Fatal("active bridge already revoked")
	default:
	}
	return done
}

func requireNoBridge(t *testing.T, c *conn, version string) {
	t.Helper()
	if args, done, err := c.InteractiveBridge(version); err == nil || args != nil || done != nil {
		t.Fatalf("expected rejection for %q, got %v, %v, %v", version, args, done, err)
	}
}

func requireRevoked(t *testing.T, c *conn, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	default:
		t.Fatal("bridge was not revoked")
	}
	requireNoBridge(t, c, "2.1.353")
}

func TestInteractiveBridgeReconnect(t *testing.T) {
	c := newConn(newFake(), driver.Settings{})
	c.release()
	const url = "https://claude.ai/code/cse_a-B_9"
	c.updateBridge(&nodev1.ClaudeRemoteControl{Enabled: true, SessionUrl: url})
	done := requireBridge(t, c, "2.2.0", url)
	feed(t, c, []byte(`{"type":"system","subtype":"bridge_state","state":"failed","failure_kind":"recoverable","detail":"offline"}`))
	requireNoBridge(t, c, "2.2.0")
	connected := []byte(`{"type":"system","subtype":"bridge_state","state":"connected"}`)
	feed(t, c, connected)
	if requireBridge(t, c, "2.2.0", url) != done {
		t.Fatal("recoverable disconnect replaced the bridge")
	}
	feed(t, c, []byte(`{"type":"system","subtype":"bridge_state","state":"failed","detail":"expired"}`))
	requireRevoked(t, c, done)
	feed(t, c, connected)
	requireNoBridge(t, c, "2.2.0")
}

func TestInteractiveBridgeGates(t *testing.T) {
	c := newConn(newFake(), driver.Settings{})
	requireNoBridge(t, c, "2.1.353")
	const url = "https://claude.ai/code/session_1"
	c.updateBridge(&nodev1.ClaudeRemoteControl{Enabled: true, SessionUrl: url})
	requireBridge(t, c, "2.1.337 (Claude Code)", url)
	for _, v := range []string{"", "2.1.336", "2.1.353-rc.1", "2.1.353 extra", "3.0.0"} {
		requireNoBridge(t, c, v)
	}
	for _, raw := range []string{
		"", "start a new task", "http://claude.ai/code/session_1",
		"https://claude.ai.example/code/session_1", "https://user@claude.ai/code/session_1",
		"https://claude.ai/code/other", "https://claude.ai/code/cse_",
		url + "/extra", url + "?token=secret", url + "#fragment", url + "%20task",
	} {
		t.Run(raw, func(t *testing.T) {
			c.updateBridge(&nodev1.ClaudeRemoteControl{Enabled: true, SessionUrl: raw})
			requireNoBridge(t, c, "2.1.353")
		})
	}
}

func TestInteractiveBridgeProcessExit(t *testing.T) {
	c := newConn(newFake(), driver.Settings{})
	const url = "https://claude.ai/code/session_beforeExit"
	c.updateBridge(&nodev1.ClaudeRemoteControl{Enabled: true, SessionUrl: url})
	done := requireBridge(t, c, "2.1.355", url)
	c.run() // The fake process reports EOF immediately.
	requireRevoked(t, c, done)
}
