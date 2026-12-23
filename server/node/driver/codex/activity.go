package codex

import (
	"cmp"
	"context"
	"path"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

func agentToolStatus(state nodev1.TaskState) nodev1.ToolStatus {
	switch state {
	case completed:
		return nodev1.ToolStatus_TOOL_STATUS_COMPLETED
	case stopped:
		return nodev1.ToolStatus_TOOL_STATUS_CANCELED
	case failed:
		return nodev1.ToolStatus_TOOL_STATUS_FAILED
	default:
		return nodev1.ToolStatus_TOOL_STATUS_RUNNING
	}
}

// Codex v2 reports one short-lived item per activity. The item's completion
// is not the agent's completion. Keep one card keyed by the child thread.
func (c *conn) subAgentActivity(it *threadItem) {
	id := it.AgentThreadID
	if id == "" || id == c.threadID || it.ID == "" || c.activities[id] == it.ID {
		return
	}
	state := running
	switch it.ActivityKind {
	case "started", "interacted":
	case "interrupted":
		state = stopped
	case "completed":
		state = completed
	default:
		return
	}
	t := c.task(id)
	if t != nil && t.Kind != nodev1.TaskKind_TASK_KIND_AGENT {
		return
	}
	c.activities[id] = it.ID
	title := path.Base(cmp.Or(strings.TrimSpace(it.AgentPath), id))
	if t == nil {
		sub := &nodev1.SubagentDetail{SubagentId: id, SubagentType: "Codex", Model: it.Model, Background: true}
		call := &nodev1.ToolCall{
			Name: it.Type, Title: title, Kind: nodev1.ToolKind_TOOL_KIND_TASK,
			Status: agentToolStatus(state), Detail: &nodev1.ToolCall_Subagent{Subagent: sub},
		}
		item := &nodev1.Item{Id: it.ID, Body: &nodev1.Item_Tool{Tool: call}}
		c.items[it.ID] = item
		c.emitItem(item)
	}
	c.changeTasks(func() []*nodev1.Task {
		task := c.tasks[id]
		if task == nil {
			task = &nodev1.Task{
				Name: id, Kind: nodev1.TaskKind_TASK_KIND_AGENT, Title: title,
				ToolItem: it.ID, Background: true, CreateTime: timestamppb.Now(),
			}
			c.tasks[id] = task
			setState(task, state)
		} else if !advance(task, state) {
			return nil
		} else if state == running {
			task.Summary = ""
		}
		return []*nodev1.Task{task}
	})
	c.syncAgentTaskToTool(id)
	// Some app servers send only the parent's activity, without subscribing
	// us to the child. Read just the latest turn, never resume or steer it.
	if state == completed {
		activityID := it.ID
		c.goEmit(func() { c.readAgentResult(id, activityID) })
	}
}

func (c *conn) readAgentResult(id, activityID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var page struct {
		Data []struct {
			turn
			Items []threadItem `json:"items"`
		} `json:"data"`
	}
	params := threadTurnsListParams{ThreadID: id, Limit: 1, SortDirection: "desc", ItemsView: "full"}
	if err := callInto(ctx, c.peer, "thread/turns/list", params, &page); err != nil || len(page.Data) == 0 {
		return
	}
	last := page.Data[0]
	state := turnStates[last.Status]
	if state == running || state == nodev1.TaskState_TASK_STATE_UNSPECIFIED {
		return
	}

	c.dispatchMu.Lock()
	defer c.dispatchMu.Unlock()
	if c.activities[id] != activityID {
		return
	}
	task := c.task(id)
	if task == nil || task.State == stopped {
		return
	}
	var answer string
	var tools int32
	for i := range last.Items {
		raw := &last.Items[i]
		if raw.ID == "" {
			continue
		}
		if raw.Type == "agentMessage" && raw.Text != "" {
			answer = raw.Text
		}
		if raw.Type == "reasoning" && len(raw.Summary) == 0 {
			continue
		}
		child := renderItem(raw, true)
		if child == nil {
			continue
		}
		child.Id = "sub-" + id + "-" + raw.ID
		child.ParentToolId = task.ToolItem
		if child.GetTool() != nil {
			tools++
		}
		if proto.Equal(child, c.items[child.Id]) {
			continue
		}
		c.items[child.Id] = child
		c.emitItem(child)
	}
	if state == failed && last.Error != nil {
		answer = last.Error.Message
	}
	c.changeTasks(func() []*nodev1.Task {
		t := c.tasks[id]
		if t.State != failed {
			setState(t, state)
		}
		if answer != "" {
			t.Summary = answer
		}
		t.ToolUses = max(t.ToolUses, tools)
		if proto.Equal(task, t) {
			return nil
		}
		return []*nodev1.Task{t}
	})
	c.syncAgentTaskToTool(id)
}
