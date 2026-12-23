// Command fakeacp imitates `opencode acp`, an agent speaking the Agent Client
// Protocol, for tests and browser walk-throughs. It opens sessions with the
// config options of the driver's OpenCode fixture, sets them, and answers each
// prompt with a short streamed message. The model opencode/big-pickle has no
// effort option, as OpenCode shows one only for models with variants. Once a
// session is open it offers two commands, plan and summarize.
//
// With $FAKEACP_LOG set it appends every message it receives to that file,
// one JSON object per line. With FAKEACP_HANG=1 it never answers session/new.
// $FAKEACP_SESSIONS names a JSON file of the conversations it keeps, each a
// listSession with the session/update payloads session/load replays. Like
// Antigravity, session/list lists those of the directory and of its parents,
// two at a time; with FAKEACP_SIGNED_OUT=1 it wants a sign-in first. With
// $FAKEACP_SESSION_ID set it returns that handle for session/new. With
// $FAKEACP_ARGV set it writes its arguments there, one per line.
//
// A prompt mentioning remote-read or remote-edit calls the Read or Edit tool
// of the "target" MCP server, wrapped as Antigravity wraps MCP calls.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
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
		if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "agy" {
			fmt.Println("1.6.1")
		} else {
			fmt.Println("2.0.20")
		}
	case len(os.Args) > 1 && os.Args[1] == "acp":
		if path := os.Getenv("FAKEACP_ARGV"); path != "" {
			if err := os.WriteFile(path, []byte(strings.Join(os.Args[1:], "\n")), 0o644); err != nil {
				panic(err)
			}
		}
		serve()
	default:
		interactive()
	}
}

// fixture is acp/testdata/opencode_new.json: what a real opencode answered.
var fixture struct {
	Initialize json.RawMessage `json:"initialize"`
	New        struct {
		ConfigOptions []map[string]any `json:"configOptions"`
	} `json:"session/new"`
}

func loadFixture() {
	_, file, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../node/driver/acp/testdata/opencode_new.json"))
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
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

	// mu guards cancelled and pendingPerms, which prompt goroutines share with the read loop.
	mu           sync.Mutex
	cancelled    = map[string]bool{}        // sessions whose prompt was cancelled
	pendingPerms = map[string]chan string{} // request id -> selected optionId (or "cancelled")
	nextPermID   int

	// Owned by the read loop: what each config option is set to.
	values   = map[string]string{}
	sessions int
	turns    int
)

func emit(v any) {
	outMu.Lock()
	defer outMu.Unlock()
	out.Encode(v)
}

func respond(id json.RawMessage, result any) {
	emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func fail(id json.RawMessage, code int, msg string) {
	emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

func update(sessionID string, u map[string]any) {
	emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sessionID, "update": u}})
}

func serve() {
	loadFixture()
	for _, opt := range fixture.New.ConfigOptions {
		values[opt["id"].(string)] = opt["currentValue"].(string)
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		logLine(in.Bytes())
		var m message
		json.Unmarshal(in.Bytes(), &m)
		var params map[string]any
		json.Unmarshal(m.Params, &params)
		switch {
		case m.Method == "session/cancel":
			mu.Lock()
			cancelled[params["sessionId"].(string)] = true
			mu.Unlock()
		case m.Method != "" && m.ID != nil:
			handle(m, params)
		case m.Method == "" && m.ID != nil:
			handleResponse(m)
		}
	}
}

func handleResponse(m message) {
	var idStr string
	if json.Unmarshal(m.ID, &idStr) != nil {
		idStr = strings.TrimSpace(string(m.ID))
	}
	var res struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	json.Unmarshal(m.Result, &res)
	choice := res.Outcome.OptionID
	if choice == "" {
		choice = res.Outcome.Outcome
	}
	mu.Lock()
	ch := pendingPerms[idStr]
	delete(pendingPerms, idStr)
	mu.Unlock()
	if ch != nil {
		ch <- choice
	}
}

func requestPermission(sessionID string, toolCall map[string]any, options []map[string]any) string {
	mu.Lock()
	nextPermID++
	reqID := fmt.Sprintf("fakeacp-perm-%d", nextPermID)
	ch := make(chan string, 1)
	pendingPerms[reqID] = ch
	mu.Unlock()

	emit(map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": sessionID,
			"toolCall":  toolCall,
			"options":   options,
		},
	})
	return <-ch
}

func handle(m message, params map[string]any) {
	switch m.Method {
	case "initialize":
		respond(m.ID, fixture.Initialize)
	case "session/new":
		if os.Getenv("FAKEACP_HANG") == "1" {
			return
		}
		sessions++
		id := os.Getenv("FAKEACP_SESSION_ID")
		if id == "" {
			id = fmt.Sprintf("fake-session-%d", sessions)
		}
		respond(m.ID, map[string]any{"sessionId": id, "configOptions": configOptions()})
		update(id, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{
			map[string]any{"name": "plan", "description": "Plan before changing code", "input": map[string]any{"hint": "<what to plan>"}},
			map[string]any{"name": "summarize", "description": "Summarize the conversation"},
		}})
	case "session/list":
		listSessions(m.ID, params)
	case "session/resume":
		if id := os.Getenv("FAKEACP_SESSION_ID"); id == "" || params["sessionId"] != id {
			fail(m.ID, -32601, "fakeacp does not handle "+m.Method)
			return
		}
		respond(m.ID, map[string]any{"configOptions": configOptions()})
	case "session/load":
		for _, s := range kept() {
			if s.SessionID == params["sessionId"] {
				for _, u := range s.Updates {
					update(s.SessionID, u)
				}
			}
		}
		respond(m.ID, map[string]any{"configOptions": configOptions()})
	case "session/set_config_option":
		id, value := params["configId"].(string), fmt.Sprint(params["value"])
		if !slices.Contains(choices(id), value) {
			fail(m.ID, -32602, fmt.Sprintf("%s has no choice %q", id, value))
			return
		}
		values[id] = value
		if id == "model" {
			values["effort"] = "default"
		}
		respond(m.ID, map[string]any{"configOptions": configOptions()})
	case "session/set_mode":
		values["mode"] = params["modeId"].(string)
		respond(m.ID, map[string]any{})
		update(params["sessionId"].(string), map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": values["mode"]})
	case "session/prompt":
		turns++
		sessionID := params["sessionId"].(string)
		mu.Lock()
		delete(cancelled, sessionID)
		mu.Unlock()
		text := params["prompt"].([]any)[0].(map[string]any)["text"].(string)
		go prompt(m.ID, sessionID, text, turns)
	case "session/delete", "session/close":
		respond(m.ID, map[string]any{})
	default:
		fail(m.ID, -32601, "fakeacp does not handle "+m.Method)
	}
}

// keptSession is a conversation the fake keeps, from $FAKEACP_SESSIONS.
type keptSession struct {
	SessionID string           `json:"sessionId"`
	Cwd       string           `json:"cwd"`
	Title     string           `json:"title,omitempty"`
	UpdatedAt string           `json:"updatedAt,omitempty"`
	Updates   []map[string]any `json:"updates,omitempty"`
}

func kept() []keptSession {
	path := os.Getenv("FAKEACP_SESSIONS")
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	var out []keptSession
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out
}

// listSessions answers session/list two sessions at a time; the cursor is
// where the next page starts.
func listSessions(id json.RawMessage, params map[string]any) {
	if os.Getenv("FAKEACP_SIGNED_OUT") == "1" {
		fail(id, -32000, "Authentication required")
		return
	}
	cwd, _ := params["cwd"].(string)
	match := []keptSession{}
	for _, s := range kept() {
		if s.Cwd == cwd || strings.HasPrefix(cwd, s.Cwd+"/") {
			s.Updates = nil
			match = append(match, s)
		}
	}
	from := 0
	if cursor, ok := params["cursor"].(string); ok {
		from, _ = strconv.Atoi(cursor)
	}
	to := min(from+2, len(match))
	res := map[string]any{"sessions": match[from:to]}
	if to < len(match) {
		res["nextCursor"] = strconv.Itoa(to)
	}
	respond(id, res)
}

// configOptions is the fixture's option set as currently set. Only models
// with variants have an effort option.
func configOptions() []map[string]any {
	var opts []map[string]any
	for _, opt := range fixture.New.ConfigOptions {
		id := opt["id"].(string)
		if id == "effort" && values["model"] == "opencode/big-pickle" {
			continue
		}
		opt := maps.Clone(opt)
		opt["currentValue"] = values[id]
		opts = append(opts, opt)
	}
	return opts
}

// choices lists the values the config option id takes.
func choices(id string) []string {
	var values []string
	for _, opt := range configOptions() {
		if opt["id"] == id {
			for _, c := range opt["options"].([]any) {
				values = append(values, c.(map[string]any)["value"].(string))
			}
		}
	}
	return values
}

// prompt streams the reply on its own goroutine and ends the turn.
func prompt(id json.RawMessage, sessionID, text string, turn int) {
	stdOpts := []map[string]any{
		{"optionId": "allow_always", "name": "Always Allow", "kind": "allow_always"},
		{"optionId": "allow_once", "name": "Allow Once", "kind": "allow_once"},
		{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
	}
	var suffix strings.Builder
	if strings.Contains(text, "shell-ro") {
		opt := requestPermission(sessionID, map[string]any{
			"toolCallId": fmt.Sprintf("tc-ro-%d", turn),
			"name":       "run_command",
			"kind":       "execute",
			"title":      "find . -maxdepth 2 | sort",
			"rawInput":   map[string]any{"CommandLine": "find . -maxdepth 2 | sort"},
		}, stdOpts)
		fmt.Fprintf(&suffix, " [shell-ro:%s]", opt)
	}
	if strings.Contains(text, "shell-rw") {
		opt := requestPermission(sessionID, map[string]any{
			"toolCallId": fmt.Sprintf("tc-rw-%d", turn),
			"name":       "run_command",
			"kind":       "execute",
			"title":      "rm -rf /tmp/x",
			"rawInput":   map[string]any{"CommandLine": "rm -rf /tmp/x"},
		}, stdOpts)
		fmt.Fprintf(&suffix, " [shell-rw:%s]", opt)
	}
	if strings.Contains(text, "edit-file") {
		opt := requestPermission(sessionID, map[string]any{
			"toolCallId": fmt.Sprintf("tc-edit-%d", turn),
			"name":       "edit_file",
			"kind":       "edit",
			"title":      "edit README.md",
			"rawInput":   map[string]any{"path": "README.md"},
		}, stdOpts)
		fmt.Fprintf(&suffix, " [edit-file:%s]", opt)
	}
	mcp := func(tool string, args map[string]any) map[string]any {
		return map[string]any{"ServerName": "target", "ToolName": tool, "Arguments": args}
	}
	if strings.Contains(text, "remote-read") {
		opt := requestPermission(sessionID, map[string]any{
			"toolCallId": fmt.Sprintf("tc-remote-read-%d", turn),
			"name":       "call_mcp_tool",
			"kind":       "execute",
			"title":      "MCP Tool Read",
			"rawInput":   mcp("Read", map[string]any{"file_path": "/srv/p/README.md"}),
		}, stdOpts)
		fmt.Fprintf(&suffix, " [remote-read:%s]", opt)
	}
	if strings.Contains(text, "remote-edit") {
		opt := requestPermission(sessionID, map[string]any{
			"toolCallId": fmt.Sprintf("tc-remote-edit-%d", turn),
			"name":       "call_mcp_tool",
			"kind":       "execute",
			"title":      "MCP Tool Edit",
			"rawInput":   mcp("Edit", map[string]any{"file_path": "/srv/p/a.go", "old_string": "one", "new_string": "two"}),
		}, stdOpts)
		fmt.Fprintf(&suffix, " [remote-edit:%s]", opt)
	}
	if strings.Contains(text, "ask-user") {
		opt := requestPermission(sessionID, map[string]any{
			"toolCallId": fmt.Sprintf("interaction_%d", turn),
			"title":      "请选择分析范围",
		}, []map[string]any{
			{"optionId": "opt_backend", "name": "仅后端", "kind": "allow_once"},
			{"optionId": "opt_all", "name": "全栈", "kind": "allow_once"},
		})
		fmt.Fprintf(&suffix, " [ask-user:%s]", opt)
	}

	reply := "收到：" + text
	if suffix.Len() > 0 {
		reply = "收到：" + strings.TrimSpace(suffix.String()) + "\n" + text
	}
	for _, r := range reply {
		mu.Lock()
		stop := cancelled[sessionID]
		mu.Unlock()
		if stop {
			respond(id, map[string]any{"stopReason": "cancelled"})
			return
		}
		update(sessionID, map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": fmt.Sprintf("msg-%d", turn), "content": map[string]any{"type": "text", "text": string(r)}})
		if suffix.Len() == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	update(sessionID, map[string]any{"sessionUpdate": "usage_update", "used": 1500 * turn, "size": 200000, "cost": map[string]any{"amount": 0.01 * float64(turn), "currency": "USD"}})
	respond(id, map[string]any{"stopReason": "end_turn"})
}

func logLine(line []byte) {
	path := os.Getenv("FAKEACP_LOG")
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
	fmt.Println("fake", strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe"), "interactive", strings.Join(os.Args[1:], " "))
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if in.Text() == "/exit" {
			return
		}
		fmt.Println("you said: " + in.Text())
	}
}
