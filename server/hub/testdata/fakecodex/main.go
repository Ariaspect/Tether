// Command fakecodex imitates `codex app-server` for end-to-end tests and
// browser walk-throughs. It answers the catalog requests from the driver's
// probe fixture, opens threads, and answers each turn with a short message.
// A turn whose text is "run ls" first asks to approve the command, and one
// whose text is "ask" first asks a question. A turn whose text contains
// "agent" spawns a subagent, which completes; one containing "bg" leaves
// `npm run dev` running in a background terminal, which prints once more
// after the turn and stops on thread/backgroundTerminals/terminate.
// thread/compact/start and review/start run turns of their own, and
// skills/list offers one skill, lint-fix.
//
// With $FAKECODEX_LOG set it appends every message it receives to that file,
// one JSON object per line.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func main() {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "--version":
		fmt.Println("codex-cli 0.172.0")
	case len(os.Args) > 1 && os.Args[1] == "app-server":
		serve()
	case len(os.Args) > 1 && os.Args[1] == "exec":
		os.Exit(1)
	default:
		interactive()
	}
}

// probe is codex/testdata/probe.json: what a real app-server answered.
var probe map[string]json.RawMessage

func loadProbe() {
	_, file, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../node/driver/codex/testdata/probe.json"))
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		panic(err)
	}
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

var (
	outMu sync.Mutex
	out   = json.NewEncoder(os.Stdout)

	// mu guards pending, stopped and terminals, which turn goroutines share
	// with the read loop.
	mu        sync.Mutex
	pending   = map[string]request{}        // our requests to the client by id
	stopped   = map[string]bool{}           // interrupted turns
	terminals = map[string]map[string]any{} // background terminals by process id
	nextID    int

	// Owned by the read loop.
	thread  = map[string]any{}
	threads int
	turns   int
	// turnIDs are the thread's turns, oldest first, less those reverted.
	turnIDs []string
)

// request waits for the client's answer within a turn.
type request struct {
	turnID string
	answer chan json.RawMessage
}

func emit(v any) {
	outMu.Lock()
	defer outMu.Unlock()
	out.Encode(v)
}

func notify(method string, params any) { emit(map[string]any{"method": method, "params": params}) }

func respond(id json.RawMessage, result any) { emit(map[string]any{"id": id, "result": result}) }

// ask sends a request to the client and waits for its result, which is nil
// when the turn was interrupted meanwhile.
func ask(t turn, method string, params map[string]any) json.RawMessage {
	params["threadId"], params["turnId"] = t.threadID, t.id
	mu.Lock()
	id := nextID
	nextID++
	answer := make(chan json.RawMessage, 1)
	pending[strconv.Itoa(id)] = request{turnID: t.id, answer: answer}
	mu.Unlock()
	emit(map[string]any{"id": id, "method": method, "params": params})
	result := <-answer
	notify("serverRequest/resolved", map[string]any{"threadId": t.threadID, "requestId": id})
	return result
}

// answered hands the client's result to the request waiting for it.
func answered(m message) {
	mu.Lock()
	req := pending[string(m.ID)]
	delete(pending, string(m.ID))
	mu.Unlock()
	req.answer <- m.Result
}

// interrupt ends the turn now; its goroutine stops at its next step.
func interrupt(t turn) {
	mu.Lock()
	stopped[t.id] = true
	for id, req := range pending {
		if req.turnID == t.id {
			delete(pending, id)
			req.answer <- nil
		}
	}
	mu.Unlock()
	t.notify("turn/completed", map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "interrupted"}})
}

func (t turn) stopped() bool {
	mu.Lock()
	defer mu.Unlock()
	return stopped[t.id]
}

func serve() {
	loadProbe()
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		logLine(in.Bytes())
		var m message
		json.Unmarshal(in.Bytes(), &m)
		switch {
		case m.Method == "":
			answered(m)
		case m.ID != nil:
			handle(m)
		}
	}
}

func handle(m message) {
	var params map[string]any
	json.Unmarshal(m.Params, &params)
	switch m.Method {
	case "initialize":
		respond(m.ID, map[string]any{"userAgent": "fakecodex/0.172.0", "codexHome": os.TempDir(), "platformFamily": "unix", "platformOs": runtime.GOOS})
	case "model/list":
		respond(m.ID, modelPage(params))
	case "config/read":
		respond(m.ID, map[string]any{"config": probe["config/read"], "origins": map[string]any{}})
	case "account/read":
		if email := os.Getenv("FAKECODEX_EMAIL"); email != "" {
			respond(m.ID, map[string]any{
				"account":            map[string]any{"type": "chatgpt", "email": email, "planType": "pro"},
				"requiresOpenaiAuth": true,
			})
		} else {
			respond(m.ID, probe["account/read"])
		}
	case "account/rateLimits/read":
		respond(m.ID, rateLimits())
	case "collaborationMode/list":
		respond(m.ID, probe["collaborationMode/list"])
	case "thread/start", "thread/resume":
		respond(m.ID, openThread(params))
	case "thread/settings/update":
		for k, v := range params {
			if v != nil && k != "threadId" {
				thread[k] = v
			}
		}
		if params["serviceTier"] == nil {
			thread["serviceTier"] = nil
		}
		respond(m.ID, map[string]any{})
		notify("thread/settings/updated", map[string]any{"threadId": thread["id"], "threadSettings": thread})
	case "turn/start":
		t := newTurn()
		respond(m.ID, map[string]any{"turn": t.object("inProgress")})
		go t.run(inputText(params["input"].([]any)))
	case "thread/compact/start":
		respond(m.ID, map[string]any{})
		go newTurn().compact()
	case "review/start":
		t := newTurn()
		respond(m.ID, map[string]any{"turn": t.object("inProgress"), "reviewThreadId": t.threadID})
		go t.review(params["target"].(map[string]any))
	case "skills/list":
		respond(m.ID, map[string]any{"data": []any{map[string]any{"cwd": params["cwds"].([]any)[0], "errors": []any{}, "skills": []any{map[string]any{
			"name": "lint-fix", "description": "Fix the lint errors of the changed files", "path": "/home/u/.codex/skills/lint-fix/SKILL.md",
			"enabled": true, "scope": "user", "interface": map[string]any{"shortDescription": "修复 lint 错误"},
		}}}}})
	case "thread/backgroundTerminals/list":
		mu.Lock()
		data := []any{}
		for _, term := range terminals {
			data = append(data, term)
		}
		mu.Unlock()
		respond(m.ID, map[string]any{"data": data, "nextCursor": nil})
	case "thread/backgroundTerminals/terminate":
		mu.Lock()
		term, ok := terminals[params["processId"].(string)]
		delete(terminals, params["processId"].(string))
		mu.Unlock()
		respond(m.ID, map[string]any{"terminated": ok})
		if ok {
			notify("item/completed", map[string]any{"threadId": thread["id"], "turnId": term["turnId"], "item": map[string]any{
				"type": "commandExecution", "id": term["itemId"], "command": term["command"], "cwd": term["cwd"], "commandActions": []any{},
				"status": "failed", "exitCode": 143, "aggregatedOutput": devOutput,
			}})
		}
	case "turn/interrupt":
		respond(m.ID, map[string]any{})
		interrupt(turn{id: params["turnId"].(string), threadID: thread["id"]})
	case "thread/turns/list":
		respond(m.ID, turnsPage(params))
	case "thread/revert":
		turnIDs = turnIDs[:slices.Index(turnIDs, params["beforeTurnId"].(string))]
		respond(m.ID, map[string]any{"thread": thread})
		notify("thread/reverted", map[string]any{"threadId": thread["id"]})
	default:
		emit(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "fakecodex does not handle " + m.Method}})
	}
}

func rateLimits() map[string]any {
	main := map[string]any{
		"limitId":   "codex",
		"limitName": nil,
		"planType":  "pro",
		"primary":   map[string]any{"usedPercent": 12, "windowDurationMins": 300, "resetsAt": 1796392800},
		"secondary": map[string]any{"usedPercent": 24, "windowDurationMins": 10080, "resetsAt": 1796887683},
		"credits":   map[string]any{"hasCredits": false, "unlimited": false, "balance": "0"},
	}
	spark := map[string]any{
		"limitId":   "codex_bengalfox",
		"limitName": "GPT-5.3-Codex-Spark",
		"planType":  "pro",
		"primary":   map[string]any{"usedPercent": 5, "windowDurationMins": 300, "resetsAt": 1796392800},
	}
	return map[string]any{
		"rateLimits": main,
		"rateLimitsByLimitId": map[string]any{
			"codex":           main,
			"codex_bengalfox": spark,
		},
	}
}

// turnsPage answers thread/turns/list: the turns from the latest back, at
// most two a page however many are asked for, so that callers page.
func turnsPage(params map[string]any) map[string]any {
	start := 0
	if cursor, ok := params["cursor"].(string); ok {
		start, _ = strconv.Atoi(cursor)
	}
	end := min(start+min(int(params["limit"].(float64)), 2), len(turnIDs))
	data := []any{}
	for i := start; i < end; i++ {
		data = append(data, map[string]any{"id": turnIDs[len(turnIDs)-1-i], "items": []any{}, "itemsView": params["itemsView"], "status": "completed"})
	}
	var next any
	if end < len(turnIDs) {
		next = strconv.Itoa(end)
	}
	return map[string]any{"data": data, "nextCursor": next}
}

// pageSize makes model/list page, as the real one may.
const pageSize = 5

func modelPage(params map[string]any) map[string]any {
	key := "model/list"
	if params["includeHidden"] == true {
		key = "model/list hidden"
	}
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	json.Unmarshal(probe[key], &list)
	start := 0
	if c, ok := params["cursor"].(string); ok {
		start, _ = strconv.Atoi(c)
	}
	end := min(start+pageSize, len(list.Data))
	var next any
	if end < len(list.Data) {
		next = strconv.Itoa(end)
	}
	return map[string]any{"data": list.Data[start:end], "nextCursor": next}
}

func openThread(params map[string]any) map[string]any {
	threads++
	id := fmt.Sprintf("fake-thread-%d", threads)
	if resume, ok := params["threadId"].(string); ok {
		id = resume
	}
	model := "gpt-6.2-sol"
	if m, ok := params["model"].(string); ok {
		model = m
	}
	thread = map[string]any{
		"id": id, "model": model, "modelProvider": "openai", "cwd": params["cwd"], "effort": "low", "serviceTier": params["serviceTier"],
		"approvalPolicy": params["approvalPolicy"], "approvalsReviewer": params["approvalsReviewer"],
		"sandboxPolicy":     map[string]any{"type": sandboxType(params["sandbox"])},
		"collaborationMode": map[string]any{"mode": "default", "settings": map[string]any{"model": model}},
	}
	return map[string]any{
		"thread": map[string]any{"id": id}, "model": model, "modelProvider": "openai", "cwd": params["cwd"],
		"reasoningEffort": "low", "serviceTier": params["serviceTier"],
		"approvalPolicy": params["approvalPolicy"], "approvalsReviewer": params["approvalsReviewer"], "sandbox": params["sandbox"],
	}
}

func sandboxType(sandbox any) string {
	switch sandbox {
	case "read-only":
		return "readOnly"
	case "danger-full-access":
		return "dangerFullAccess"
	}
	return "workspaceWrite"
}

// turn is one turn/start, run on its own goroutine.
type turn struct {
	id       string
	threadID any
	cwd      any
}

func newTurn() turn {
	turns++
	turnIDs = append(turnIDs, fmt.Sprintf("turn_%d", turns))
	return turn{id: turnIDs[len(turnIDs)-1], threadID: thread["id"], cwd: thread["cwd"]}
}

func (t turn) object(status string) map[string]any {
	return map[string]any{"id": t.id, "items": []any{}, "status": status}
}

// inputText is what the user typed; a skill input reads as "$name".
func inputText(input []any) string {
	var parts []string
	for _, in := range input {
		in := in.(map[string]any)
		if in["type"] == "skill" {
			parts = append(parts, "$"+in["name"].(string))
		} else {
			parts = append(parts, in["text"].(string))
		}
	}
	return strings.Join(parts, " ")
}

func (t turn) notify(method string, params map[string]any) {
	params["threadId"] = t.threadID
	notify(method, params)
}

func (t turn) item(method string, item map[string]any) {
	t.notify(method, map[string]any{"turnId": t.id, "item": item})
}

func (t turn) run(text string) {
	t.notify("turn/started", map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "inProgress"}})
	reply := "收到：" + text
	switch text {
	case "run ls":
		if !t.runCommand() {
			if !t.stopped() {
				t.notify("turn/completed", map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "interrupted"}})
			}
			return
		}
		reply = "目录里有 file.txt。"
	case "ask":
		result := ask(t, "item/tool/requestUserInput", map[string]any{
			"itemId": t.id + "-ask", "isBlocking": true,
			"questions": []any{map[string]any{
				"id": "color", "header": "颜色", "question": "选哪种颜色？",
				"options": []any{map[string]any{"label": "红", "description": "暖色"}, map[string]any{"label": "蓝", "description": "冷色"}},
			}},
		})
		reply = "你的回答：" + string(result)
	}
	if strings.Contains(text, "limit-hit") {
		t.limitHit()
		return
	}
	if strings.Contains(text, "agent") {
		t.spawnAgent()
	}
	if strings.Contains(text, "bg") {
		t.background()
		defer t.backgroundOutput()
	}
	item := t.id + "-msg"
	t.item("item/started", map[string]any{"type": "agentMessage", "id": item, "text": ""})
	for _, r := range reply {
		if t.stopped() {
			return
		}
		t.notify("item/agentMessage/delta", map[string]any{"turnId": t.id, "itemId": item, "delta": string(r)})
		time.Sleep(10 * time.Millisecond)
	}
	t.item("item/completed", map[string]any{"type": "agentMessage", "id": item, "text": reply})
	usage := map[string]any{"totalTokens": 1500, "inputTokens": 1200, "cachedInputTokens": 0, "outputTokens": 300, "reasoningOutputTokens": 0}
	t.notify("thread/tokenUsage/updated", map[string]any{"turnId": t.id, "tokenUsage": map[string]any{"last": usage, "total": usage, "modelContextWindow": 272000}})
	notify("account/rateLimits/updated", map[string]any{
		"rateLimits": map[string]any{
			"limitId":  "codex",
			"planType": "pro",
			"primary":  map[string]any{"usedPercent": 18, "windowDurationMins": 300, "resetsAt": 1796392800},
		},
	})
	t.notify("turn/completed", map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "completed"}})
}

// limitHit fails the turn on the account's usage limit, as Codex does once
// a window is used up.
func (t turn) limitHit() {
	notify("account/rateLimits/updated", map[string]any{
		"rateLimits": map[string]any{
			"limitId":   "codex",
			"planType":  "pro",
			"primary":   map[string]any{"usedPercent": 100, "windowDurationMins": 300, "resetsAt": 1796392800},
			"secondary": map[string]any{"usedPercent": 40, "windowDurationMins": 10080, "resetsAt": 1796887683},
		},
	})
	msg := "You've hit your usage limit. Try again later."
	t.notify("error", map[string]any{"turnId": t.id, "willRetry": false, "error": map[string]any{"message": msg, "codexErrorInfo": "usageLimitExceeded"}})
	t.notify("turn/completed", map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "failed",
		"error": map[string]any{"message": msg, "codexErrorInfo": "usageLimitExceeded"}}})
}

// compact runs the turn thread/compact/start starts.
func (t turn) compact() {
	t.notify("turn/started", map[string]any{"turn": t.object("inProgress")})
	item := map[string]any{"type": "contextCompaction", "id": t.id + "-compact"}
	t.item("item/started", item)
	t.item("item/completed", item)
	t.notify("turn/completed", map[string]any{"turn": t.object("completed")})
}

// review runs the turn review/start starts, inline.
func (t turn) review(target map[string]any) {
	hint := "未提交的改动"
	if target["type"] == "custom" {
		hint = target["instructions"].(string)
	}
	t.notify("turn/started", map[string]any{"turn": t.object("inProgress")})
	t.item("item/started", map[string]any{"type": "enteredReviewMode", "id": t.id + "-enter", "review": hint})
	t.item("item/completed", map[string]any{"type": "enteredReviewMode", "id": t.id + "-enter", "review": hint})
	exited := map[string]any{"type": "exitedReviewMode", "id": t.id + "-exit", "review": "没有发现问题。"}
	t.item("item/started", exited)
	t.item("item/completed", exited)
	t.notify("turn/completed", map[string]any{"turn": t.object("completed")})
}

// spawnAgent spawns a subagent, whose thread runs one turn, then waits for
// it.
func (t turn) spawnAgent() {
	agent := "fake-agent-1"
	spawn := map[string]any{
		"type": "collabAgentToolCall", "id": t.id + "-spawn", "tool": "spawnAgent", "status": "inProgress",
		"prompt": "Explore the session store\nand list its callers", "senderThreadId": t.threadID,
		"receiverThreadIds": []any{agent}, "agentsStates": map[string]any{agent: map[string]any{"status": "pendingInit"}},
	}
	t.item("item/started", spawn)
	spawn["status"], spawn["agentsStates"] = "completed", map[string]any{agent: map[string]any{"status": "running"}}
	t.item("item/completed", spawn)
	sub := turn{id: t.id + "-agent", threadID: agent}
	sub.notify("turn/started", map[string]any{"turn": sub.object("inProgress")})
	sub.notify("turn/completed", map[string]any{"turn": sub.object("completed")})
	wait := map[string]any{
		"type": "collabAgentToolCall", "id": t.id + "-wait", "tool": "wait", "status": "completed", "senderThreadId": t.threadID,
		"receiverThreadIds": []any{agent}, "agentsStates": map[string]any{agent: map[string]any{"status": "completed", "message": "Found 3 call sites"}},
	}
	t.item("item/completed", wait)
}

const devOutput = "> dev\n\x1b[32mready\x1b[0m on http://localhost:5173\n"

// background starts npm run dev, which outlives the turn.
func (t turn) background() {
	item := t.id + "-bg"
	cmd := map[string]any{"type": "commandExecution", "id": item, "command": "npm run dev", "cwd": t.cwd, "commandActions": []any{}, "status": "inProgress", "processId": "p1"}
	t.item("item/started", cmd)
	t.notify("item/commandExecution/outputDelta", map[string]any{"turnId": t.id, "itemId": item, "delta": "> dev\n"})
	mu.Lock()
	terminals["p1"] = map[string]any{"processId": "p1", "itemId": item, "command": "npm run dev", "cwd": t.cwd, "turnId": t.id}
	mu.Unlock()
}

// backgroundOutput prints once more after the turn ended.
func (t turn) backgroundOutput() {
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	_, alive := terminals["p1"]
	mu.Unlock()
	if !alive {
		return
	}
	t.notify("item/commandExecution/outputDelta", map[string]any{"turnId": t.id, "itemId": t.id + "-bg", "delta": devOutput[len("> dev\n"):]})
}

// runCommand asks to run ls and tells whether the turn goes on.
func (t turn) runCommand() bool {
	item := t.id + "-ls"
	cmd := map[string]any{"type": "commandExecution", "id": item, "command": "ls", "cwd": t.cwd, "commandActions": []any{}, "status": "inProgress"}
	t.item("item/started", cmd)
	result := ask(t, "item/commandExecution/requestApproval", map[string]any{
		"itemId": item, "command": "ls", "cwd": t.cwd, "reason": "列出目录内容", "startedAtMs": time.Now().UnixMilli(),
		"availableDecisions": []any{
			"accept", "acceptForSession",
			map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": []string{"ls"}}},
			"decline", "cancel",
		},
	})
	var answer struct {
		Decision json.RawMessage `json:"decision"`
	}
	json.Unmarshal(result, &answer)
	switch string(answer.Decision) {
	case `"cancel"`, "":
		cmd["status"] = "declined"
		t.item("item/completed", cmd)
		return false
	case `"decline"`:
		cmd["status"] = "declined"
	default:
		t.notify("item/commandExecution/outputDelta", map[string]any{"turnId": t.id, "itemId": item, "delta": "file.txt\n"})
		cmd["status"], cmd["aggregatedOutput"], cmd["exitCode"] = "completed", "file.txt\n", 0
	}
	t.item("item/completed", cmd)
	return true
}

func logLine(line []byte) {
	path := os.Getenv("FAKECODEX_LOG")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	f.Write(append(append([]byte{}, line...), '\n'))
}

// interactive stands in for the CLI's own interface: it greets and echoes
// each line typed until exit.
func interactive() {
	fmt.Println("fake codex interactive", strings.Join(os.Args[1:], " "))
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if in.Text() == "/exit" {
			return
		}
		fmt.Println("you said: " + in.Text())
	}
}
