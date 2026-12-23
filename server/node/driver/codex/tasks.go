package codex

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Tasks are the subagents Codex starts, named by their thread ids, and
// the commands that outlive their turn in a background terminal, named by
// their process ids. Subagents report through collab calls, v2 activity
// items and their own turns. Background terminals are queried separately.

const (
	running   = nodev1.TaskState_TASK_STATE_RUNNING
	completed = nodev1.TaskState_TASK_STATE_COMPLETED
	failed    = nodev1.TaskState_TASK_STATE_FAILED
	stopped   = nodev1.TaskState_TASK_STATE_STOPPED
)

var agentStates = map[string]nodev1.TaskState{
	"pendingInit": running,
	"running":     running,
	"completed":   completed,
	"errored":     failed,
	"interrupted": stopped,
	"shutdown":    stopped,
	"notFound":    stopped,
}

var turnStates = map[string]nodev1.TaskState{
	"inProgress":  running,
	"completed":   completed,
	"failed":      failed,
	"interrupted": stopped,
}

// changeTasks runs f under c.mu and reports the tasks it returns once the
// lock is released.
func (c *conn) changeTasks(f func() []*nodev1.Task) {
	c.mu.Lock()
	var updates []driver.Event
	for _, t := range f() {
		updates = append(updates, driver.TaskUpdate{Task: proto.Clone(t).(*nodev1.Task)})
	}
	c.mu.Unlock()
	for _, u := range updates {
		c.emit(u)
	}
}

// setState tells whether it changed the task's state.
func setState(t *nodev1.Task, state nodev1.TaskState) bool {
	if t.State == state {
		return false
	}
	t.State, t.EndTime = state, nil
	if state != running {
		t.EndTime = timestamppb.Now()
	}
	return true
}

// advance moves the task to state, unless it ended already: an ended task
// only runs again, it never ends another way.
func advance(t *nodev1.Task, state nodev1.TaskState) bool {
	return (t.State == running || state == running) && setState(t, state)
}

// collab follows a collab tool call: spawnAgent starts a task per agent it
// spawned, and every call tells the states of the agents it addressed.
func (c *conn) collab(it *threadItem) {
	c.changeTasks(func() []*nodev1.Task {
		var changed []*nodev1.Task
		if it.Tool == "spawnAgent" {
			for _, id := range it.ReceiverThreadIDs {
				if _, ok := c.tasks[id]; !ok {
					first, _, _ := strings.Cut(strings.TrimSpace(it.Prompt), "\n")
					t := &nodev1.Task{
						Name: id, Kind: nodev1.TaskKind_TASK_KIND_AGENT, Title: first, State: running,
						ToolItem: it.ID, Background: true, CreateTime: timestamppb.Now(),
					}
					c.tasks[id] = t
					changed = append(changed, t)
				}
			}
		}
		for id, s := range it.AgentsStates {
			t, ok := c.tasks[id]
			if !ok {
				continue
			}
			summarized := s.Message != nil && *s.Message != t.Summary
			if summarized {
				t.Summary = *s.Message
			}
			if advance(t, agentStates[s.Status]) || summarized {
				changed = appendNew(changed, t)
			}
		}
		return changed
	})
	c.syncAgentTasksToTools(it.ReceiverThreadIDs)
}

func (c *conn) syncAgentTasksToTools(threadIDs []string) {
	for _, id := range threadIDs {
		c.syncAgentTaskToTool(id)
	}
}

func (c *conn) syncAgentTaskToTool(threadID string) {
	t := c.task(threadID)
	if t == nil || t.Kind != nodev1.TaskKind_TASK_KIND_AGENT || t.ToolItem == "" {
		return
	}
	pit, ok := c.items[t.ToolItem]
	if !ok {
		return
	}
	pcall := pit.GetTool()
	if pcall == nil || pcall.Kind != nodev1.ToolKind_TOOL_KIND_TASK {
		return
	}
	sub := pcall.GetSubagent()
	if sub == nil {
		sub = &nodev1.SubagentDetail{}
		pcall.Detail = &nodev1.ToolCall_Subagent{Subagent: sub}
	}
	changed := false
	if sub.SubagentId == "" {
		sub.SubagentId = threadID
		changed = true
	}
	if t.Tokens > sub.Tokens {
		sub.Tokens = t.Tokens
		changed = true
	}
	if t.ToolUses > sub.ToolUses {
		sub.ToolUses = t.ToolUses
		changed = true
	}
	if pcall.Name == "subAgentActivity" {
		status := agentToolStatus(t.State)
		if pcall.Status != status {
			pcall.Status = status
			changed = true
		}
		output := ""
		if t.State != running {
			output = t.Summary
		}
		if pcall.Output != output || sub.Progress != t.Summary {
			pcall.Output, sub.Progress = output, t.Summary
			changed = true
		}
	} else if t.Summary != "" {
		if sub.Progress != t.Summary {
			sub.Progress = t.Summary
			changed = true
		}
		if t.State != running && pcall.Output == "" {
			pcall.Output = t.Summary
			changed = true
		}
	}
	if changed {
		c.emitItem(pit)
	}
}

func appendNew(list []*nodev1.Task, t *nodev1.Task) []*nodev1.Task {
	if slices.Contains(list, t) {
		return list
	}
	return append(list, t)
}

// agentTurn follows a turn of a subagent's own thread: the subagent works
// while it runs.
func (c *conn) agentTurn(threadID, status string) {
	c.changeTasks(func() []*nodev1.Task {
		t, ok := c.tasks[threadID]
		if ok && advance(t, turnStates[status]) {
			return []*nodev1.Task{t}
		}
		return nil
	})
	c.syncAgentTaskToTool(threadID)
}

func (c *conn) noteAgentItem(threadID string, it *nodev1.Item, completed bool) {
	var progress string
	isToolStart := !completed && it.GetTool() != nil
	if call := it.GetTool(); call != nil && !completed {
		progress = strings.TrimSpace(call.Title)
		if progress == "" {
			progress = call.Name
		}
	}
	if completed && c.activities[threadID] != "" && it.GetText() != nil {
		progress = it.GetText().Text
	}
	if !isToolStart && progress == "" {
		return
	}
	c.changeTasks(func() []*nodev1.Task {
		t, ok := c.tasks[threadID]
		if !ok || t.Kind != nodev1.TaskKind_TASK_KIND_AGENT {
			return nil
		}
		changed := false
		if isToolStart {
			t.ToolUses++
			changed = true
		}
		if progress != "" && t.Summary != progress {
			t.Summary = progress
			changed = true
		}
		if !changed {
			return nil
		}
		return []*nodev1.Task{t}
	})
	c.syncAgentTaskToTool(threadID)
}

func (c *conn) noteAgentUsage(threadID string, tokens int64) {
	if tokens <= 0 {
		return
	}
	c.changeTasks(func() []*nodev1.Task {
		t, ok := c.tasks[threadID]
		if !ok || t.Kind != nodev1.TaskKind_TASK_KIND_AGENT || tokens <= t.Tokens {
			return nil
		}
		t.Tokens = tokens
		return []*nodev1.Task{t}
	})
	c.syncAgentTaskToTool(threadID)
}

// listTerminals asks, once a turn ended, which commands still run in
// background terminals: each is a task until a later list lacks it or its
// command item completes.
func (c *conn) listTerminals() {
	var live []backgroundTerminal
	for cursor := (*string)(nil); ; {
		var page backgroundTerminalsResponse
		// An app-server without background terminals runs no such tasks.
		if err := callInto(context.Background(), c.peer, "thread/backgroundTerminals/list", backgroundTerminalsParams{ThreadID: c.threadID, Cursor: cursor}, &page); err != nil {
			return
		}
		live = append(live, page.Data...)
		if cursor = page.NextCursor; cursor == nil {
			break
		}
	}
	c.changeTasks(func() []*nodev1.Task {
		var changed []*nodev1.Task
		listed := map[string]bool{}
		for _, term := range live {
			listed[term.ProcessID] = true
			if _, ok := c.tasks[term.ProcessID]; !ok {
				t := &nodev1.Task{
					Name: term.ProcessID, Kind: nodev1.TaskKind_TASK_KIND_SHELL, Title: term.Command, State: running,
					ToolItem: term.ItemID, Background: true, CreateTime: timestamppb.Now(), Stoppable: true,
				}
				c.tasks[term.ProcessID] = t
				changed = append(changed, t)
			}
		}
		for id, t := range c.tasks {
			if t.Kind == nodev1.TaskKind_TASK_KIND_SHELL && !listed[id] && advance(t, completed) {
				changed = append(changed, t)
			}
		}
		return changed
	})
}

// maxOutput is how much of a command's output is kept: its end.
const maxOutput = 64 << 10

// tail is the end of a command's output, at most maxOutput bytes of it.
type tail []byte

func (t *tail) WriteString(s string) {
	*t = append(*t, s...)
	if cut := len(*t) - maxOutput; cut > 0 {
		// Cut at the start of a character, so the text stays UTF-8.
		for cut < len(*t) && !utf8.RuneStart((*t)[cut]) {
			cut++
		}
		*t = (*t)[cut:]
	}
}

// outputOf is a tail holding the output a command item reports.
func outputOf(it *threadItem) *tail {
	out := &tail{}
	if it.AggregatedOutput != nil {
		out.WriteString(*it.AggregatedOutput)
	}
	return out
}

// commandStarted keeps what a command prints while it runs, as it may
// become a background task.
func (c *conn) commandStarted(it *threadItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outputs[it.ID] = outputOf(it)
}

func (c *conn) commandOutput(itemID, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if out, ok := c.outputs[itemID]; ok {
		out.WriteString(text)
	}
}

// output is what the command item printed, as far as it is kept: a
// command may exit between the end of its turn and the list that finds it.
func (c *conn) output(itemID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if out, ok := c.outputs[itemID]; ok {
		return string(*out)
	}
	return ""
}

// commandCompleted ends the background task of the command, if it has one,
// and keeps its output; the output of any other command is dropped.
func (c *conn) commandCompleted(it *threadItem) {
	c.changeTasks(func() []*nodev1.Task {
		t := c.shellTask(it.ID)
		if t == nil {
			delete(c.outputs, it.ID)
			return nil
		}
		if it.AggregatedOutput != nil {
			c.outputs[it.ID] = outputOf(it)
		}
		if advance(t, commandState(it)) {
			return []*nodev1.Task{t}
		}
		return nil
	})
}

func commandState(it *threadItem) nodev1.TaskState {
	switch {
	case it.Status == "declined" || it.Status == "interrupted":
		return stopped
	case it.Status == "completed" && (it.ExitCode == nil || *it.ExitCode == 0):
		return completed
	}
	return failed
}

// shellTask is the background task of the command item; c.mu is held.
func (c *conn) shellTask(itemID string) *nodev1.Task {
	for _, t := range c.tasks {
		if t.Kind == nodev1.TaskKind_TASK_KIND_SHELL && t.ToolItem == itemID {
			return t
		}
	}
	return nil
}

var errOtherProcess = errors.New(l10n.T("This task belongs to an earlier Codex process"))

// task is a copy of the task with the id, or nil when this process did not
// run it.
func (c *conn) task(id string) *nodev1.Task {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.tasks[id]
	if !ok {
		return nil
	}
	return proto.Clone(t).(*nodev1.Task)
}

// StopTask terminates a background terminal. Codex stops no subagent alone.
func (c *conn) StopTask(id string) <-chan error {
	done := make(chan error, 1)
	switch t := c.task(id); {
	case t == nil:
		done <- errOtherProcess
	case t.Kind != nodev1.TaskKind_TASK_KIND_SHELL:
		done <- errors.New(l10n.T("Codex can't stop a subagent on its own"))
	default:
		c.goEmit(func() { done <- c.terminate(id) })
	}
	return done
}

func (c *conn) terminate(processID string) error {
	var res terminateResponse
	if err := callInto(context.Background(), c.peer, "thread/backgroundTerminals/terminate", terminateParams{ThreadID: c.threadID, ProcessID: processID}, &res); err != nil {
		return err
	}
	if !res.Terminated {
		return errors.New(l10n.T("Codex didn't stop this background terminal"))
	}
	// Stopped, even if its command was reported failing as it was killed.
	c.changeTasks(func() []*nodev1.Task {
		t := c.tasks[processID]
		if setState(t, stopped) {
			return []*nodev1.Task{t}
		}
		return nil
	})
	return nil
}

// TaskOutput is what a background command printed. Codex keeps no output
// of a subagent apart from its threads.
func (c *conn) TaskOutput(id string) <-chan driver.TaskOutput {
	done := make(chan driver.TaskOutput, 1)
	switch t := c.task(id); {
	case t == nil:
		done <- driver.TaskOutput{Err: errOtherProcess}
	case t.Kind != nodev1.TaskKind_TASK_KIND_SHELL:
		done <- driver.TaskOutput{Err: errors.New(l10n.T("Codex doesn't provide subagent output"))}
	default:
		done <- driver.TaskOutput{Text: c.output(t.ToolItem)}
	}
	return done
}
