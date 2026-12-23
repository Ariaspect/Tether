// Command fakeclaude imitates the claude CLI's stream-json protocol for the
// end-to-end test. It echoes each message; a message containing "run" also
// asks to run a Bash command and waits for the permission answer, "ask"
// asks questions, and one starting with "plan:" proposes a plan. "bg"
// leaves a dev server running as background task b1, which stop_task stops
// and get_task_output reads; "agent" runs subagent task a1 to completion;
// "edit" appends a line to notes.md in its directory. The messages /context
// and /compact answer as those local commands do. Its context usage is made
// up.
//
// With $FAKECLAUDE_LOG set it appends its arguments and then every control
// request it receives to that file, one JSON object per line.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	outMu sync.Mutex
	out   = json.NewEncoder(os.Stdout)
)

func emit(v any) {
	outMu.Lock()
	defer outMu.Unlock()
	out.Encode(v)
}

// state is what the session runs with, as the real CLI would report it.
var state struct {
	session, model, mode string
	fast, bypass         bool
}

var bridge = os.Getenv("FAKECLAUDE_BRIDGE")
var connected bool

func main() {
	if slices.Contains(os.Args, "--version") {
		fmt.Println("2.1.355 (Claude Code)")
		return
	}
	if flag("--output-format") == "json" {
		os.Exit(1)
	}
	if !slices.Contains(os.Args, "--output-format") {
		interactive()
		return
	}
	logLine(map[string]any{"argv": os.Args[1:]})
	state.session = firstNonEmpty(flag("--session-id"), flag("--resume"), "fake-session")
	state.model = firstNonEmpty(flag("--model"), "default")
	state.mode = firstNonEmpty(flag("--permission-mode"), "default")
	state.fast = flag("--fast-mode") == "on"
	if raw := flag("--settings"); raw != "" {
		var s struct {
			FastMode *bool `json:"fastMode"`
		}
		if json.Unmarshal([]byte(raw), &s) == nil && s.FastMode != nil {
			state.fast = *s.FastMode
		}
	}
	state.bypass = slices.Contains(os.Args, "--allow-dangerously-skip-permissions")

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	turn := 0
	for in.Scan() {
		var msg map[string]any
		json.Unmarshal(in.Bytes(), &msg)
		switch msg["type"] {
		case "control_request":
			control(msg)
		case "user":
			turn++
			text := contentText(msg["message"].(map[string]any)["content"])
			if text == "relay session" {
				if err := relayWrite(); err != nil {
					text = err.Error()
				}
			}
			if connected {
				msg["isReplay"] = true
				emit(msg)
			}
			reply(in, turn, text)
		}
	}
}

func contentText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	blocks, _ := v.([]any)
	var parts []string
	for _, b := range blocks {
		m, _ := b.(map[string]any)
		switch m["type"] {
		case "text":
			parts = append(parts, m["text"].(string))
		case "image":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

// flag is the value after name on the command line.
func flag(name string) string {
	if i := slices.Index(os.Args, name); i >= 0 && i+1 < len(os.Args) {
		return os.Args[i+1]
	}
	return ""
}

func logLine(v any) {
	path := os.Getenv("FAKECLAUDE_LOG")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	json.NewEncoder(f).Encode(v)
}

// control answers a control request the way the real CLI does.
func control(msg map[string]any) {
	logLine(msg)
	req := msg["request"].(map[string]any)
	respond := func(response map[string]any) {
		response["request_id"] = msg["request_id"]
		emit(map[string]any{"type": "control_response", "response": response})
	}
	success := func(payload any) { respond(map[string]any{"subtype": "success", "response": payload}) }
	switch req["subtype"] {
	case "remote_control":
		connected = bridge != "" && req["enabled"] == true
		if !connected {
			success(nil)
			return
		}
		success(map[string]any{"bridge_session_id": "session_Fixture123", "session_url": "https://claude.ai/code/session_Fixture123?token=private"})
		go func() {
			text := receive("native")
			emit(map[string]any{"type": "user", "uuid": "native-id", "isReplay": true, "message": map[string]any{"role": "user", "content": text}})
			result(0, streamEcho("native-reply", text))
		}()
	case "initialize":
		// Claude Code 2.1.321 asks its UI to render before it answers.
		emit(map[string]any{"type": "system", "subtype": "ui_invalidate", "event": "ui.render", "session_id": state.session})
		init := map[string]any{
			"commands": commands, "models": models, "current_permission_mode": state.mode, "fast_mode_state": onOff(state.fast),
			"account": map[string]any{"email": "dev@example.com", "subscriptionType": "max"},
		}
		if !state.fast {
			init["fast_mode_disabled_reason"] = "sdk_opt_in_required"
		}
		success(init)
	case "get_settings":
		success(map[string]any{
			"applied":   map[string]any{"model": "claude-opus-5-5", "effort": "high"},
			"effective": map[string]any{"effortLevel": "high"},
		})
	case "set_model":
		state.model = req["model"].(string)
		success(map[string]any{"model": resolve(state.model)})
	case "apply_flag_settings":
		if fast, ok := req["settings"].(map[string]any)["fastMode"].(bool); ok {
			state.fast = fast
		}
		success(nil)
	case "set_permission_mode":
		mode := req["mode"].(string)
		if mode == "bypassPermissions" && !state.bypass {
			respond(map[string]any{
				"subtype": "error", "error_code": "bypass_not_launched",
				"error": "Cannot set permission mode to bypassPermissions because the session was not launched with --dangerously-skip-permissions",
			})
			return
		}
		state.mode = mode
		success(map[string]any{"mode": mode})
		status()
	case "get_context_usage":
		success(contextUsage())
	case "get_usage":
		success(rateLimits())
	case "stop_task":
		id := req["task_id"].(string)
		taskMu.Lock()
		task, ok := tasks[id]
		if !ok {
			taskMu.Unlock()
			respond(map[string]any{"subtype": "error", "error": "No task found with ID: " + id})
			return
		}
		delete(tasks, id)
		if task.cancel != nil {
			close(task.cancel)
		}
		remaining := snapshotBgTasksLocked()
		taskMu.Unlock()
		success(map[string]any{})
		emit(map[string]any{"type": "system", "subtype": "task_notification", "task_id": id, "tool_use_id": task.toolUseID,
			"status": "stopped", "output_file": "", "summary": task.description + " was stopped", "session_id": state.session})
		emit(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": remaining, "session_id": state.session})
	case "get_task_output":
		output := "> dev\n\x1b[32mready\x1b[0m on http://localhost:5173\n"
		success(map[string]any{"output": output, "total_bytes": len(output), "truncated": false})
	case "interrupt":
		success(map[string]any{"still_queued": []any{}})
		emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []string{"interrupted"}})
	default:
		success(map[string]any{})
	}
}

func status() {
	emit(map[string]any{"type": "system", "subtype": "status", "status": nil, "permissionMode": state.mode, "session_id": state.session})
}

// tasks are the background tasks left running, by id.
var (
	taskMu sync.Mutex
	tasks  = map[string]bgTask{}
)

type bgTask struct {
	toolUseID   string
	taskType    string
	description string
	cancel      chan struct{}
}

func snapshotBgTasksLocked() []any {
	out := make([]any, 0, len(tasks))
	for id, t := range tasks {
		tt := t.taskType
		if tt == "" {
			tt = "local_bash"
		}
		out = append(out, map[string]any{"task_id": id, "task_type": tt, "description": t.description})
	}
	return out
}

var commands = []map[string]any{
	{"name": "compact", "description": "Clear conversation history but keep a summary in context", "argumentHint": "<optional custom summarization instructions>"},
	{"name": "context", "description": "Show current context usage", "argumentHint": ""},
	{"name": "review", "description": "Review a pull request", "argumentHint": ""},
	{"name": "init", "description": "Initialize a new CLAUDE.md file with codebase documentation", "argumentHint": ""},
	{"name": "deploy", "description": "Deploy to staging", "argumentHint": "<env>"},
}

// contextUsage answers get_context_usage with made-up numbers.
func contextUsage() map[string]any {
	cwd, _ := os.Getwd()
	category := func(id, name string, tokens int, kind string) map[string]any {
		return map[string]any{"id": id, "name": name, "tokens": tokens, "color": "promptBorder", "kind": kind, "isDeferred": kind == "deferred"}
	}
	return map[string]any{
		"categories": []any{
			category("system_prompt", "System prompt", 1929, "used"),
			category("system_tools", "System tools", 8860, "used"),
			category("mcp_tools", "MCP tools", 3120, "used"),
			category("mcp_tools_deferred", "MCP tools (deferred)", 21325, "deferred"),
			category("memory_files", "Memory files", 114, "used"),
			category("skills", "Skills", 2865, "used"),
			category("messages", "Messages", 9200, "used"),
			category("autocompact_buffer", "Autocompact buffer", 33000, "buffer"),
			category("free_space", "Free space", 740000, "free"),
		},
		"totalTokens": 26088, "maxTokens": 800000, "rawMaxTokens": 800000, "percentage": 3,
		"model": resolve(state.model),
		"memoryFiles": []any{
			map[string]any{"path": "/home/u/.claude/CLAUDE.md", "type": "User", "tokens": 40},
			map[string]any{"path": filepath.Join(cwd, "CLAUDE.md"), "type": "Project", "tokens": 74},
		},
		"mcpTools": []any{
			map[string]any{"name": "mcp__docs__search", "serverName": "docs", "tokens": 1200, "isLoaded": true},
			map[string]any{"name": "mcp__docs__fetch", "serverName": "docs", "tokens": 1020, "isLoaded": true},
			map[string]any{"name": "mcp__tracker__issues", "serverName": "tracker", "tokens": 900},
		},
		"skills":               map[string]any{"totalSkills": 6, "includedSkills": 4, "tokens": 2865, "skillFrontmatter": []any{}},
		"autoCompactThreshold": 767000, "isAutoCompactEnabled": true,
	}
}

func rateLimits() map[string]any {
	return map[string]any{
		"subscription_type":     "max",
		"rate_limits_available": true,
		"rate_limits": map[string]any{
			"five_hour": map[string]any{"utilization": 42, "resets_at": "2026-12-04T14:00:00Z"},
			"seven_day": map[string]any{"utilization": 18, "resets_at": "2026-12-10T00:00:00Z"},
		},
	}
}

var efforts = []string{"low", "medium", "high", "xhigh", "max"}

var models = []map[string]any{
	{
		"value": "default", "resolvedModel": "claude-opus-5-5", "displayName": "Default (recommended)",
		"description": "Use the default model (currently Opus 5.5)", "supportsEffort": true,
		"supportedEffortLevels": efforts, "supportsFastMode": true, "supportsAutoMode": true,
	},
	{
		"value": "claude-opus-5-5[1m]", "resolvedModel": "claude-opus-5-5", "displayName": "Opus 5.5",
		"description": "Opus 5.5 with 1M context", "supportsEffort": true,
		"supportedEffortLevels": efforts, "supportsFastMode": true, "supportsAutoMode": true,
	},
	{
		"value": "claude-haiku-4-5-20251001", "resolvedModel": "claude-haiku-4-5-20251001", "displayName": "Haiku 4.5",
		"description": "Fast and light", "supportsThinkingOff": true,
	},
}

// resolve is the concrete model an id stands for.
func resolve(model string) string {
	if model == "default" {
		return "claude-opus-5-5"
	}
	return strings.TrimSuffix(model, "[1m]")
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// The fixture exchanges one prompt each way. Publish complete files atomically.
func send(name, text string) {
	path := filepath.Join(bridge, name)
	if err := os.WriteFile(path+".tmp", []byte(text), 0600); err != nil {
		panic(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		panic(err)
	}
}

func receive(name string) string {
	for {
		data, err := os.ReadFile(filepath.Join(bridge, name))
		if err == nil {
			return string(data)
		}
		if !os.IsNotExist(err) {
			panic(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// interactive stands in for the CLI's own interface: it greets and echoes
// each line typed until exit.
func interactive() {
	if bridge != "" {
		emit(os.Args[1:])
	}
	fmt.Println("fake claude interactive")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if in.Text() == "/exit" {
			return
		}
		if flag("--cloud") != "" && bridge != "" {
			send("native", in.Text())
			fmt.Println(receive("web"))
			continue
		}
		fmt.Println("you said: " + strings.ToUpper(in.Text()))
	}
}

// run tells this process's ids apart from an earlier one's, as the real
// CLI's are unique across runs of a resumed session.
var run = time.Now().UnixNano()

func streamEcho(msgID, text string) string {
	stream := func(ev map[string]any) {
		emit(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "event": ev})
	}
	stream(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID}})
	stream(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	stream(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "echo: "}})
	stream(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	answer := "echo: " + text
	assistant(msgID, map[string]any{"type": "text", "text": answer})
	return answer
}

func reply(in *bufio.Scanner, turn int, text string) {
	msgID := fmt.Sprintf("msg_%d_%d", run, turn)
	emit(map[string]any{
		"type": "system", "subtype": "init", "session_id": state.session, "model": resolve(state.model),
		"permissionMode": state.mode, "fast_mode_state": onOff(state.fast),
	})
	switch text {
	case "/context":
		system("local_command_output", map[string]any{"content": "| 类别 | tokens |\n|---|---|\n| 消息 | 9,200 |"})
		result(turn, "")
		return
	case "/compact":
		system("compact_boundary", map[string]any{"compact_metadata": map[string]any{"trigger": "manual", "pre_tokens": 26088}})
		result(turn, "")
		return
	}
	answer := streamEcho(msgID, text)

	if cmdArgs, ok := strings.CutPrefix(text, "tether-cli:"); ok {
		cli := os.Getenv("TETHER_CLI")
		fields := strings.Fields(cmdArgs)
		out, err := exec.Command(cli, fields...).CombinedOutput()
		replyText := "cli-ok: " + strings.TrimSpace(string(out))
		if err != nil {
			replyText = "cli-err: " + err.Error() + " | " + strings.TrimSpace(string(out))
		}
		assistant(fmt.Sprintf("%s_cli", msgID), map[string]any{"type": "text", "text": replyText})
		result(turn, replyText)
		return
	}
	if strings.HasPrefix(text, "<handoff_context>") {
		result(turn, "echo: "+text)
		return
	}
	if plan, ok := strings.CutPrefix(text, "plan:"); ok {
		proposePlan(in, msgID, turn, strings.TrimSpace(plan))
	}
	if strings.Contains(text, "run") {
		toolID := fmt.Sprintf("toolu_%d_%d", run, turn)
		input := map[string]any{"command": "echo hi"}
		assistant(msgID, map[string]any{"type": "tool_use", "id": toolID, "name": "Bash", "input": input})
		reqID := fmt.Sprintf("req_%d_%d", run, turn)
		emit(map[string]any{"type": "control_request", "request_id": reqID, "request": map[string]any{
			"subtype": "can_use_tool", "tool_name": "Bash", "input": input, "tool_use_id": toolID,
		}})
		allowed := awaitResponse(in, reqID).Behavior == "allow"
		result := map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": "hi", "is_error": false}
		if !allowed {
			result["content"], result["is_error"] = "denied", true
		}
		emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": []any{result}}})
	}
	if strings.Contains(text, "ask") {
		toolID := fmt.Sprintf("toolu_ask_%d_%d", run, turn)
		input := map[string]any{"questions": []any{
			map[string]any{"question": "Which color?", "header": "Color", "multiSelect": false, "options": []any{
				map[string]any{"label": "Red", "description": "warm"},
				map[string]any{"label": "Blue", "description": "cool"},
			}},
			map[string]any{"question": "Which sizes?", "header": "Size", "multiSelect": true, "options": []any{
				map[string]any{"label": "S"}, map[string]any{"label": "M"}, map[string]any{"label": "L"},
			}},
		}}
		assistant(msgID, map[string]any{"type": "tool_use", "id": toolID, "name": "AskUserQuestion", "input": input})
		reqID := fmt.Sprintf("req_ask_%d_%d", run, turn)
		emit(map[string]any{"type": "control_request", "request_id": reqID, "request": map[string]any{
			"subtype": "can_use_tool", "tool_name": "AskUserQuestion", "input": input, "tool_use_id": toolID,
		}})
		// Sorted keys, as encoding/json writes maps.
		answers, _ := json.Marshal(awaitResponse(in, reqID).UpdatedInput.Answers)
		assistant(fmt.Sprintf("%s_answers", msgID), map[string]any{"type": "text", "text": "answers: " + string(answers)})
	}
	if strings.Contains(text, "limit-hit") {
		limitHit()
		return
	}
	if strings.Contains(text, "bg-agent") {
		bgAgents(msgID, turn, strings.Contains(text, "bg-agent-slow"))
		return
	}
	if strings.Contains(text, "bg") {
		background(msgID, turn)
	}
	if strings.Contains(text, "agent") {
		subagent(msgID, turn)
	}
	if strings.Contains(text, "edit") {
		edit(msgID, turn)
	}
	emit(map[string]any{
		"type": "rate_limit_event",
		"rate_limit_info": map[string]any{
			"status":        "allowed",
			"rateLimitType": "five_hour",
			"utilization":   0.45,
			"resetsAt":      1796392800,
		},
	})
	result(turn, answer)
	if connected {
		send("web", text+" => "+answer)
	}
}

func bgAgents(msgID string, turn int, slow bool) {
	tool1 := fmt.Sprintf("toolu_bga1_%d_%d", run, turn)
	tool2 := fmt.Sprintf("toolu_bga2_%d_%d", run, turn)
	id1 := fmt.Sprintf("ag1_%d_%d", run, turn)
	id2 := fmt.Sprintf("ag2_%d_%d", run, turn)
	c1 := make(chan struct{})
	c2 := make(chan struct{})

	assistant(msgID+"_spawn1", map[string]any{"type": "tool_use", "id": tool1, "name": "Task", "input": map[string]any{
		"description": "Scan backend", "prompt": "Inspect backend", "subagent_type": "Explore", "run_in_background": true,
	}})
	assistant(msgID+"_spawn2", map[string]any{"type": "tool_use", "id": tool2, "name": "Task", "input": map[string]any{
		"description": "Scan protocol", "prompt": "Inspect protocol", "subagent_type": "Explore", "run_in_background": true,
	}})
	toolResult(tool1, "Agent running in background with ID: "+id1)
	toolResult(tool2, "Agent running in background with ID: "+id2)

	taskMu.Lock()
	tasks[id1] = bgTask{toolUseID: tool1, taskType: "local_agent", description: "Scan backend", cancel: c1}
	tasks[id2] = bgTask{toolUseID: tool2, taskType: "local_agent", description: "Scan protocol", cancel: c2}
	snapshot := snapshotBgTasksLocked()
	taskMu.Unlock()

	system("background_tasks_changed", map[string]any{"tasks": snapshot})
	system("task_started", map[string]any{"task_id": id1, "task_type": "local_agent", "is_backgrounded": true, "tool_use_id": tool1, "description": "Scan backend", "subagent_type": "Explore"})
	system("task_started", map[string]any{"task_id": id2, "task_type": "local_agent", "is_backgrounded": true, "tool_use_id": tool2, "description": "Scan protocol", "subagent_type": "Explore"})

	// Emit transitional text and main result while both background agents are still running.
	assistant(msgID+"_transit", map[string]any{"type": "text", "text": "已启动两个后台子代理，正在分析中..."})
	result(turn, "已启动两个后台子代理，正在分析中...")

	d1, d2 := 150*time.Millisecond, 200*time.Millisecond
	if slow {
		d1, d2 = 4*time.Second, 5*time.Second
	}
	go func() {
		select {
		case <-time.After(d1):
		case <-c1:
			return
		}
		taskMu.Lock()
		if _, ok := tasks[id1]; !ok {
			taskMu.Unlock()
			return
		}
		delete(tasks, id1)
		rem := snapshotBgTasksLocked()
		taskMu.Unlock()

		system("task_notification", map[string]any{
			"task_id": id1, "tool_use_id": tool1, "status": "completed",
			"summary": "Backend scan done", "usage": map[string]any{"total_tokens": 1200, "tool_uses": 2, "duration_ms": 150},
		})
		system("background_tasks_changed", map[string]any{"tasks": rem})
		assistant(msgID+"_cont1", map[string]any{"type": "text", "text": "子代理 1 已完成分析，等待子代理 2。"})
		emit(map[string]any{
			"type": "result", "subtype": "success", "is_error": false, "result": "cont1", "session_id": state.session,
			"origin":         map[string]any{"kind": "task-notification"},
			"usage":          map[string]any{"input_tokens": 20, "cache_read_input_tokens": 100, "output_tokens": 10},
			"total_cost_usd": 0.01*float64(turn) + 0.02,
		})

		select {
		case <-time.After(d2):
		case <-c2:
			return
		}
		taskMu.Lock()
		if _, ok := tasks[id2]; !ok {
			taskMu.Unlock()
			return
		}
		delete(tasks, id2)
		rem = snapshotBgTasksLocked()
		taskMu.Unlock()

		system("task_notification", map[string]any{
			"task_id": id2, "tool_use_id": tool2, "status": "completed",
			"summary": "Protocol scan done", "usage": map[string]any{"total_tokens": 1800, "tool_uses": 3, "duration_ms": 200},
		})
		system("background_tasks_changed", map[string]any{"tasks": rem})
		finalText := "后台子代理全部分析完毕，完整结论：采用只读白名单与后台续写状态机。\n<!-- discussion-meta -->\nSTANCE: 支持完整方案\nCONFIDENCE: high\nSTATUS: PASS"
		assistant(msgID+"_cont2", map[string]any{"type": "text", "text": finalText})
		emit(map[string]any{
			"type": "result", "subtype": "success", "is_error": false, "result": finalText, "session_id": state.session,
			"origin":         map[string]any{"kind": "task-notification"},
			"usage":          map[string]any{"input_tokens": 30, "cache_read_input_tokens": 120, "output_tokens": 25},
			"total_cost_usd": 0.01*float64(turn) + 0.05,
		})
	}()
}

// limitHit fails the turn on the five-hour limit, as Claude Code does: a
// rejected rate_limit_event, then an error result.
func limitHit() {
	emit(map[string]any{
		"type": "rate_limit_event",
		"rate_limit_info": map[string]any{
			"status":        "rejected",
			"rateLimitType": "five_hour",
			"utilization":   1.0,
			"resetsAt":      1796392800,
		},
	})
	emit(map[string]any{
		"type": "result", "subtype": "success", "is_error": true, "result": "You've hit your limit · resets 2pm", "session_id": state.session,
		"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
	})
}

func result(turn int, text string) {
	emit(map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "result": text, "session_id": state.session,
		"usage":          map[string]any{"input_tokens": 10, "cache_read_input_tokens": 90, "output_tokens": 5},
		"total_cost_usd": 0.01 * float64(turn),
	})
}

func system(subtype string, fields map[string]any) {
	fields["type"], fields["subtype"], fields["session_id"] = "system", subtype, state.session
	emit(fields)
}

func toolResult(toolID, content string) {
	emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": content, "is_error": false},
	}}})
}

// background starts a dev server as background task b1 and leaves it running.
func background(msgID string, turn int) {
	toolID := fmt.Sprintf("toolu_bg_%d_%d", run, turn)
	description := "Run the dev server in the background"
	assistant(msgID, map[string]any{"type": "tool_use", "id": toolID, "name": "Bash", "input": map[string]any{
		"command": "npm run dev", "run_in_background": true, "description": description,
	}})
	toolResult(toolID, "Command running in background with ID: b1")
	taskMu.Lock()
	tasks["b1"] = bgTask{toolUseID: toolID, taskType: "local_bash", description: description}
	taskMu.Unlock()
	system("background_tasks_changed", map[string]any{"tasks": []any{
		map[string]any{"task_id": "b1", "task_type": "local_bash", "description": description},
	}})
	system("task_started", map[string]any{"task_id": "b1", "task_type": "local_bash", "is_backgrounded": true, "tool_use_id": toolID, "description": description})
	system("task_progress", map[string]any{"task_id": "b1", "tool_use_id": toolID, "description": description,
		"usage": map[string]any{"total_tokens": 0, "tool_uses": 0, "duration_ms": 1200}})
}

// subagent runs task a1 to completion inside a Task tool call.
func subagent(msgID string, turn int) {
	toolID := fmt.Sprintf("toolu_agent_%d_%d", run, turn)
	description := "Explore the session store"
	assistant(msgID, map[string]any{"type": "tool_use", "id": toolID, "name": "Task", "input": map[string]any{
		"description": description, "prompt": "Find where sessions are stored.", "subagent_type": "Explore",
	}})
	system("task_started", map[string]any{"task_id": "a1", "task_type": "local_agent", "is_backgrounded": false, "tool_use_id": toolID,
		"description": description, "subagent_type": "Explore"})
	for i, summary := range []string{"Reading store.go", "Searching for callers"} {
		system("task_progress", map[string]any{"task_id": "a1", "tool_use_id": toolID, "description": description, "summary": summary,
			"usage": map[string]any{"total_tokens": 4000 * (i + 1), "tool_uses": 3 * (i + 1), "duration_ms": 2000 * (i + 1)}})
	}
	found := "Found 3 call sites of Store.PutSession."
	system("task_notification", map[string]any{"task_id": "a1", "tool_use_id": toolID, "status": "completed", "output_file": "",
		"summary": found, "usage": map[string]any{"total_tokens": 9500, "tool_uses": 7, "duration_ms": 5100}})
	toolResult(toolID, found)
}

// edit really appends a line to notes.md, so the workspace has a change.
func edit(msgID string, turn int) {
	path, _ := filepath.Abs("notes.md")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	fmt.Fprintf(f, "- note %d\n", turn)
	f.Close()
	content, _ := os.ReadFile(path)
	toolID := fmt.Sprintf("toolu_edit_%d_%d", run, turn)
	assistant(msgID, map[string]any{"type": "tool_use", "id": toolID, "name": "Write", "input": map[string]any{"file_path": path, "content": string(content)}})
	toolResult(toolID, "The file "+path+" has been updated successfully.")
}

// proposePlan calls ExitPlanMode. Accepting the plan leaves plan mode, for
// acceptEdits when the answer took the suggestion.
func proposePlan(in *bufio.Scanner, msgID string, turn int, plan string) {
	toolID := fmt.Sprintf("toolu_plan_%d_%d", run, turn)
	input := map[string]any{"plan": plan}
	assistant(msgID, map[string]any{"type": "tool_use", "id": toolID, "name": "ExitPlanMode", "input": input})
	reqID := fmt.Sprintf("req_plan_%d_%d", run, turn)
	emit(map[string]any{"type": "control_request", "request_id": reqID, "request": map[string]any{
		"subtype": "can_use_tool", "tool_name": "ExitPlanMode", "input": input, "tool_use_id": toolID,
		"permission_suggestions": []any{map[string]any{"type": "setMode", "mode": "acceptEdits", "destination": "session"}},
	}})
	resp := awaitResponse(in, reqID)
	result := map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": "User has approved your plan.", "is_error": false}
	if resp.Behavior == "allow" {
		state.mode = "default"
		for _, p := range resp.UpdatedPermissions {
			if p.Type == "setMode" {
				state.mode = p.Mode
			}
		}
		status()
	} else {
		result["content"], result["is_error"] = resp.Message, true
	}
	emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": []any{result}}})
}

// permissionResponse is the host's answer to can_use_tool.
type permissionResponse struct {
	Behavior     string `json:"behavior"`
	Message      string `json:"message"`
	UpdatedInput struct {
		Answers map[string]string `json:"answers"`
	} `json:"updatedInput"`
	UpdatedPermissions []struct {
		Type string `json:"type"`
		Mode string `json:"mode"`
	} `json:"updatedPermissions"`
}

// awaitResponse reads until the answer to reqID, answering the control
// requests that come in between.
func awaitResponse(in *bufio.Scanner, reqID string) permissionResponse {
	for in.Scan() {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				RequestID string             `json:"request_id"`
				Response  permissionResponse `json:"response"`
			} `json:"response"`
		}
		json.Unmarshal(in.Bytes(), &msg)
		switch {
		case msg.Type == "control_request":
			var req map[string]any
			json.Unmarshal(in.Bytes(), &req)
			control(req)
		case msg.Type == "control_response" && msg.Response.RequestID == reqID:
			return msg.Response.Response
		}
	}
	os.Exit(1)
	return permissionResponse{}
}

func assistant(msgID string, block map[string]any) {
	emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{block}}})
}

// relayWrite exercises the actual MCP subprocess configuration the driver sent.
func relayWrite() error {
	var config struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal([]byte(flag("--mcp-config")), &config); err != nil {
		return err
	}
	tool := config.MCPServers["target"]
	cmd := exec.Command(tool.Command, tool.Args...)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Write","arguments":{"file_path":"from-hub.txt","content":"through MCP"}}}` + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), `"isError":true`) {
		return fmt.Errorf("MCP write: %s (%v)", out, err)
	}
	return nil
}
