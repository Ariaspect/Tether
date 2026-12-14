package cloud

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

func TestCloudTurnWire(t *testing.T) {
	const thread, turn = "test-thread", "test-turn"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer example" || r.Header.Get("ChatGPT-Account-ID") != "account" {
			t.Error("Cloud request was missing account authentication")
		}
		frame, err := readFrame(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		request, err := decode(frame)
		if err != nil {
			t.Error(err)
			return
		}
		var reply []byte
		switch r.URL.Path {
		case service + "ListTurns":
			if request.text(1) != thread || request.number(4) != 2 {
				t.Error("incorrect turn query")
			}
			row := appendText(nil, 4, turn)
			row = appendNumber(row, 8, 1)
			reply = appendBytes(nil, 1, appendBytes(nil, 1, row))
		case service + "ListItems":
			if request.text(1) != thread || request.text(2) != turn || request.number(5) != 1 {
				t.Error("incorrect item query")
			}
			row := appendText(nil, 1, turn)
			message := appendText(nil, 2, "agent-1")
			message = appendText(message, 6, "a Cloud reply")
			row = appendBytes(row, 2, appendBytes(nil, 3, message))
			row = appendNumber(row, 4, 1)
			reply = appendBytes(nil, 1, appendBytes(nil, 1, row))
		case service + "AddUserMessage":
			input, _ := request.child(11)
			user, _ := input.child(1)
			text, _ := user.child(1)
			if request.text(23) != thread || request.number(30) != 3 || text.text(1) != "a Tether prompt" || request.text(4) == "" {
				t.Error("incorrect Cloud submission")
			}
			reply = appendBytes(nil, 1, appendText(nil, 4, turn))
			reply = appendNumber(reply, 2, 1)
			reply = appendText(reply, 3, request.text(4))
		default:
			t.Errorf("unexpected method %s", r.URL.Path)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.Write(append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(reply))), reply...))
		w.Header().Set("Grpc-Status", "0")
	}))
	defer server.Close()

	api := &client{endpoint: server.URL, http: server.Client(), account: "account", login: func() (credential, error) {
		return credential{Account: "account", AccessToken: "example"}, nil
	}}
	history, finished, err := api.history(t.Context(), thread, nil)
	if err != nil || len(finished) != 1 || len(history.Items) != 2 {
		t.Fatalf("history = %+v, finished = %v, err = %v", history, finished, err)
	}
	if history.Items[0].GetText().GetText() != "a Cloud reply" || history.Items[0].Turn != turn || history.Items[1].GetTurnEnd().GetOutcome() != nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED {
		t.Fatalf("incorrect item rendering: %v", history.Items)
	}
	c := &conn{client: api, id: thread, ctx: t.Context(), refresh: make(chan struct{}, 1)}
	if got, err := c.SendCloud(driver.Input{Text: "a Tether prompt"}); err != nil || got != turn {
		t.Fatalf("SendCloud returned %q, %v", got, err)
	}
}

func TestAccountChangePreventsCloudRequest(t *testing.T) {
	api := &client{account: "account", login: func() (credential, error) {
		return credential{Account: "other-account", AccessToken: "example"}, nil
	}}
	if _, err := api.call(t.Context(), "ListThreads", nil); err == nil {
		t.Fatal("accepted a switched ChatGPT account")
	}
}

// The caller supplies a disposable ChatGPT Cloud thread started with the Codex
// CLI. This test submits prompts to that account, so normal test runs skip it.
func TestLiveCloudRoundTrip(t *testing.T) {
	thread := os.Getenv("TETHER_TEST_CODEX_CLOUD_THREAD")
	bin := os.Getenv("TETHER_TEST_CODEX_BIN")
	if thread == "" || bin == "" {
		t.Skip("set TETHER_TEST_CODEX_CLOUD_THREAD and TETHER_TEST_CODEX_BIN for the live Cloud round trip")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	list, err := Conversations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var handle string
	for _, candidate := range list {
		if candidate.ID == thread {
			handle = candidate.Handle
		}
	}
	if handle == "" {
		t.Fatal("disposable thread did not appear in Codex Cloud discovery")
	}
	raw, err := Connect(handle)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	wait := func(marker string) {
		t.Helper()
		for {
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", marker)
			case event := <-raw.Events():
				switch event := event.(type) {
				case driver.CloudStatus:
					if event.Error != "" {
						t.Fatal(event.Error)
					}
				case driver.CloudHistory:
					for _, item := range event.Items {
						if text := item.GetText(); text != nil && !text.Streaming && strings.TrimSpace(text.Text) == marker {
							return
						}
					}
				}
			}
		}
	}
	wait("TETHER_CLOUD_SETUP")
	if _, err := raw.(driver.CloudConnection).SendCloud(driver.Input{Text: "Disposable integration test. Do not use tools. Reply with exactly TETHER_CLOUD_FROM_TETHER."}); err != nil {
		t.Fatal(err)
	}
	wait("TETHER_CLOUD_FROM_TETHER")
	cmd := exec.CommandContext(ctx, bin, "exec", "resume", "--cloud", "--json", "--skip-git-repo-check", thread,
		"Look at the preceding assistant reply. If it was TETHER_CLOUD_FROM_TETHER, reply with exactly TETHER_CLOUD_FROM_CODEX. Do not use tools.")
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "TETHER_CLOUD_FROM_CODEX") {
		t.Fatalf("official Codex client failed to continue the disposable thread: %v\n%s", err, out)
	}
	wait("TETHER_CLOUD_FROM_CODEX")
}
