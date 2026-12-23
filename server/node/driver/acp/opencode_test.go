package acp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

func TestOpenCodeNativePolicy(t *testing.T) {
	live := driver.NativePolicy{Mode: driver.NativeLive, ReleaseIdle: true}
	resume := driver.NativePolicy{Mode: driver.NativeResume}
	for _, tt := range []struct {
		id, version string
		want        driver.NativePolicy
	}{
		{"opencode", "opencode v2.5.1", live},
		{"opencode", "2.6.0", live},
		{"opencode", "2.5.0", resume},
		{"opencode", "opencode v3.0.0", resume},
		{"opencode", "unknown", resume},
		{"copilot", "2.5.1", resume},
		{"other", "2.5.1", driver.NativePolicy{Mode: driver.NativeStandalone}},
	} {
		d := &Driver{agent: Agent{ID: tt.id}}
		if got := driver.NativePolicyFor(d, tt.version); got != tt.want {
			t.Errorf("%s %q: got %+v, want %+v", tt.id, tt.version, got, tt.want)
		}
	}
}

func TestOpenCodeSharedSession(t *testing.T) {
	c := newOpenCodeConn(t.Context(), "ses_target", "private")
	var sent struct{ ID, Text string }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pw, ok := r.BasicAuth()
		if !ok || user != "opencode" || pw != "private" || r.Method != "POST" || r.URL.Path != "/api/session/ses_target/prompt" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	c.address = server.URL
	args, env, err := c.InteractiveClient(t.Context())
	if err != nil || !slices.Equal(args, []string{"--server", server.URL}) || !slices.Equal(env, []string{"OPENCODE_PASSWORD=private"}) {
		t.Fatal("wrong TUI connection arguments")
	}
	if err := c.Send(driver.Input{Text: "web"}); err != nil {
		t.Fatal(err)
	}
	if sent.Text != "web" || !strings.HasPrefix(sent.ID, "msg_") {
		t.Fatal("bad web message")
	}
	feed := strings.ReplaceAll(`data: {"type":"server.connected","data":{}}
data: {"type":"session.inbox.enqueued","data":{"sessionID":"ses_target","inboxID":"WEB_ID","item":{"type":"user","payload":{"text":"web"}}}}
data: {"type":"session.execution.started","data":{"sessionID":"ses_target"}}
data: {"type":"session.inbox.delivered","data":{"sessionID":"ses_target","inboxID":"WEB_ID"}}
data: {"type":"session.execution.succeeded","data":{"sessionID":"ses_target"}}
data: {"type":"session.inbox.enqueued","data":{"sessionID":"ses_target","inboxID":"msg_cli","item":{"type":"user","payload":{"text":"native"}}}}
data: {"type":"session.execution.started","data":{"sessionID":"ses_target"}}
data: {"type":"session.inbox.delivered","data":{"sessionID":"ses_target","inboxID":"msg_cli"}}
data: {"type":"session.inbox.delivered","data":{"sessionID":"ses_target","inboxID":"msg_cli"}}
data: {"type":"session.text.delta","data":{"sessionID":"other","delta":"unrelated"}}
data: {"type":"session.text.delta","data":{"sessionID":"ses_target","assistantMessageID":"r","delta":"hel"}}
data: {"type":"session.text.delta","data":{"sessionID":"ses_target","assistantMessageID":"r","delta":"lo"}}
data: {"type":"session.text.ended","data":{"sessionID":"ses_target","assistantMessageID":"r","text":"hello"}}
data: {"type":"session.step.ended","data":{"sessionID":"ses_target","tokens":{"input":5,"output":3}}}
data: {"type":"session.execution.succeeded","data":{"sessionID":"ses_target"}}
data: {"type":"session.execution.succeeded","data":{"sessionID":"ses_target"}}
`, "WEB_ID", sent.ID)
	if err := c.readEvents(strings.NewReader(feed)); err != nil {
		t.Fatal(err)
	}
	close(c.render.events)
	var input, delta, final string
	var starts, ends int
	var usage driver.Usage
	for ev := range c.Events() {
		switch ev := ev.(type) {
		case driver.ExternalUserMessage:
			input += ev.Text
		case driver.NativeTurnStarted:
			starts++
		case driver.Delta:
			delta += ev.Text
		case driver.Upsert:
			if txt := ev.Item.GetText(); txt != nil && !txt.Streaming {
				final += txt.Text
			}
		case driver.TurnEnded:
			ends++
			usage = ev.Usage
		}
	}
	if input != "native" || delta != "hello" || final != "hello" || starts != 2 || ends != 2 || usage.InputTokens != 5 || usage.OutputTokens != 3 {
		t.Fatalf("input %q, stream %q, final %q, starts %d ends %d usage %+v", input, delta, final, starts, ends, usage)
	}
}

func TestOpenCodePermissionReply(t *testing.T) {
	c := newOpenCodeConn(t.Context(), "ses_target", "private")
	err := c.readEvents(strings.NewReader(`data: {"type":"permission.asked","data":{"sessionID":"ses_target","id":"per_test","action":"bash","resources":["pwd"]}}
data: {"type":"permission.replied","data":{"sessionID":"ses_target","requestID":"per_test","reply":"reject"}}
`))
	if err != nil {
		t.Fatal(err)
	}
	close(c.render.events)
	first := (<-c.Events()).(driver.Upsert).Item
	last := (<-c.Events()).(driver.Upsert).Item
	if first.Id != last.Id || first.GetPrompt().State != nodev1.PromptState_PROMPT_STATE_PENDING || last.GetPrompt().AnswerOption != "reject" {
		t.Fatal("CLI permission reply did not settle the web prompt")
	}
}

// OpenCode's v2 event stream uses the same task bookkeeping as ACP, even
// though there is no ACP peer. The first tool event used to panic here.
func TestOpenCodeSubagentLifecycle(t *testing.T) {
	for _, tc := range []struct {
		tool, event, payload, result string
		state                        nodev1.TaskState
	}{
		{"subagent", "success", `"content":[{"type":"text","text":"A"}]`, "A", nodev1.TaskState_TASK_STATE_COMPLETED},
		{"task", "failed", `"error":{"message":"offline"}`, "offline", nodev1.TaskState_TASK_STATE_FAILED},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			c := newOpenCodeConn(t.Context(), "ses_test", "private")
			feed := fmt.Sprintf(`data: {"type":"session.tool.input.started","data":{"sessionID":"ses_test","id":"tool_1","name":%q}}
data: {"type":"session.tool.called","data":{"sessionID":"ses_test","id":"tool_1","input":{"description":"test","sessionId":"ses_child"}}}
data: {"type":"session.tool.%s","data":{"sessionID":"ses_test","id":"tool_1",%s}}
`, tc.tool, tc.event, tc.payload)
			if err := c.readEvents(strings.NewReader(feed)); err != nil {
				t.Fatal(err)
			}
			close(c.render.events)
			var updates []*nodev1.Task
			for ev := range c.Events() {
				if update, ok := ev.(driver.TaskUpdate); ok {
					updates = append(updates, update.Task)
				}
			}
			if len(updates) < 2 || updates[0].State != nodev1.TaskState_TASK_STATE_RUNNING {
				t.Fatalf("missing start: %v", updates)
			}
			final := updates[len(updates)-1]
			if final.Name != updates[0].Name || final.State != tc.state || final.Summary != tc.result || final.EndTime == nil {
				t.Fatalf("unexpected final task: %v", final)
			}
			if len(c.render.subagentTasks) != 1 || c.render.childSessionTool["ses_child"] != "tool_1" {
				t.Fatal("lost child session mapping or duplicated task")
			}
		})
	}
}
