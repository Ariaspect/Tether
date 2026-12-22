package codex

import (
	"encoding/json"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

const activityStart = `{"type":"subAgentActivity","id":"spawn","kind":"started","agentThreadId":"a","agentPath":"/root/test_a","model":"gpt-6.3-astra","reasoningEffort":"low"}`

func activityLine(method, item string) string {
	return `{"method":"` + method + `","params":{"threadId":"th","turnId":"t1","item":` + item + `}}`
}

func TestSubAgentActivity(t *testing.T) {
	for _, tc := range []struct {
		status, answer string
		task           nodev1.TaskState
		tool           nodev1.ToolStatus
	}{
		{"completed", "A", completed, nodev1.ToolStatus_TOOL_STATUS_COMPLETED},
		{"failed", "model failed", failed, nodev1.ToolStatus_TOOL_STATUS_FAILED},
	} {
		t.Run(tc.status, func(t *testing.T) {
			c, p := openThread(t, func(method string, raw json.RawMessage) any {
				if method != "thread/turns/list" {
					return noTerminals(method, raw)
				}
				var q threadTurnsListParams
				if err := json.Unmarshal(raw, &q); err != nil || q.ThreadID != "a" || q.ItemsView != "full" || q.Limit != 1 || q.SortDirection != "desc" {
					t.Errorf("wrong child request: %s", raw)
				}
				return json.RawMessage(`{"data":[{"id":"child-turn","status":"` + tc.status + `","error":{"message":"model failed"},"items":[{"type":"reasoning","id":"r","summary":["Checking"]},{"type":"agentMessage","id":"answer","text":"A"}]}]}`)
			})
			done := `{"type":"subAgentActivity","id":"end","kind":"completed","agentThreadId":"a","agentPath":"/root/test_a","model":null}`
			push(p, activityLine("item/started", activityStart), activityLine("item/completed", activityStart),
				activityLine("item/started", done), activityLine("item/completed", done), turnDone)
			cards := map[string]*nodev1.ToolCall{}
			children := map[string]*nodev1.Item{}
			var task *nodev1.Task
			starts := 0
			for cards["spawn"].GetOutput() != tc.answer {
				switch ev := next(t, c).(type) {
				case driver.TaskUpdate:
					task = ev.Task
					if task.State == running {
						starts++
					}
				case driver.Upsert:
					if ev.Item.ParentToolId == "spawn" {
						children[ev.Item.Id] = ev.Item
					} else {
						cards[ev.Item.Id] = ev.Item.GetTool()
					}
				}
			}
			card := cards["spawn"]
			if starts != 1 || len(cards) != 1 || card.Kind != nodev1.ToolKind_TOOL_KIND_TASK || card.Title != "test_a" || card.GetSubagent().GetSubagentId() != "a" || card.GetSubagent().GetModel() != "gpt-6.3-astra" || card.Status != tc.tool {
				t.Fatalf("starts %d, cards %v", starts, cards)
			}
			if task.State != tc.task || task.Summary != tc.answer || task.ToolItem != "spawn" || task.EndTime == nil {
				t.Fatalf("task %v", task)
			}
			if len(children) != 2 || children["sub-a-r"].GetReasoning().GetText() != "Checking" || children["sub-a-answer"].GetText().GetText() != "A" {
				t.Fatalf("trace %v", children)
			}
		})
	}
}

func TestSubAgentActivityLiveAndInterrupted(t *testing.T) {
	c, p := openThread(t, noTerminals)
	push(p, activityLine("item/completed", activityStart),
		`{"method":"item/started","params":{"threadId":"a","item":{"type":"reasoning","id":"r1","summary":[]}}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"a","itemId":"r1","delta":"Checking"}}`,
		activityLine("item/completed", `{"type":"subAgentActivity","id":"stop","kind":"interrupted","agentThreadId":"a","agentPath":"/root/test_a"}`), turnDone)
	var got string
	var card *nodev1.ToolCall
	for {
		switch ev := next(t, c).(type) {
		case driver.Upsert:
			if ev.Item.Id == "spawn" {
				card = ev.Item.GetTool()
			}
		case driver.Delta:
			if ev.Item == "sub-a-r1" {
				got += ev.Text
			}
		case driver.TurnEnded:
			if got != "Checking" || card.GetStatus() != nodev1.ToolStatus_TOOL_STATUS_CANCELED || c.task("a").GetState() != stopped {
				t.Fatalf("delta %q, card %v, task %v", got, card, c.task("a"))
			}
			return
		}
	}
}
