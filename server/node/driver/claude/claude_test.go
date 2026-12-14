package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

// fakeProcess hands what a conn writes to the test.
type fakeProcess struct{ written chan []byte }

func newFake() *fakeProcess { return &fakeProcess{written: make(chan []byte, 64)} }

func (f *fakeProcess) WriteJSON(v any) error {
	line, err := json.Marshal(v)
	f.written <- line
	return err
}
func (f *fakeProcess) ReadLines(func([]byte) error) error { return nil }
func (f *fakeProcess) Wait() error                        { return nil }
func (f *fakeProcess) Close() error                       { return nil }

type written struct {
	Type      string         `json:"type"`
	UUID      string         `json:"uuid"`
	RequestID string         `json:"request_id"`
	Request   map[string]any `json:"request"`
	Message   userMessage    `json:"message"`
	Priority  string         `json:"priority"`
}

// next is the next line the conn wrote.
func (f *fakeProcess) next(t *testing.T) written {
	t.Helper()
	select {
	case line := <-f.written:
		var w written
		if err := json.Unmarshal(line, &w); err != nil {
			t.Fatal(err)
		}
		return w
	default:
		t.Fatal("the conn wrote nothing")
		return written{}
	}
}

// request is the next control request, which must be of subtype.
func (f *fakeProcess) request(t *testing.T, subtype string) written {
	t.Helper()
	w := <-f.written
	var req written
	json.Unmarshal(w, &req)
	if req.Type != "control_request" || req.Request["subtype"] != subtype {
		t.Fatalf("wrote %s, want a %s request", w, subtype)
	}
	return req
}

func (f *fakeProcess) quiet(t *testing.T) {
	t.Helper()
	select {
	case line := <-f.written:
		t.Fatalf("unexpected write %s", line)
	default:
	}
}

// replies are the CLI's answers in testdata/control_replies.jsonl by their
// label, the request_id they carry there.
func replies(t *testing.T) map[string]map[string]any {
	t.Helper()
	out := make(map[string]map[string]any)
	for _, line := range lines(t, "testdata/control_replies.jsonl") {
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatal(err)
		}
		out[m["response"].(map[string]any)["request_id"].(string)] = m
	}
	return out
}

// answer feeds the reply labeled label to c as the response to req.
func answer(t *testing.T, c *conn, req written, reply map[string]any) {
	t.Helper()
	reply["response"].(map[string]any)["request_id"] = req.RequestID
	line, _ := json.Marshal(reply)
	if err := c.handle(line); err != nil {
		t.Fatal(err)
	}
}

func lines(t *testing.T, path string) [][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		out = append(out, append([]byte(nil), scanner.Bytes()...))
	}
	return out
}

// feed hands the lines to c and returns what it emitted.
func feed(t *testing.T, c *conn, input ...[]byte) []driver.Event {
	t.Helper()
	for _, line := range input {
		if err := c.handle(line); err != nil {
			t.Fatal(err)
		}
	}
	return drain(c)
}

func drain(c *conn) []driver.Event {
	var out []driver.Event
	for {
		select {
		case ev := <-c.events:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func TestTurn(t *testing.T) {
	f := newFake()
	c := newConn(f, driver.Settings{})
	var events []driver.Event
	for _, line := range lines(t, "testdata/turn.jsonl") {
		if !c.turnActive {
			c.beginTurn()
		}
		events = append(events, feed(t, c, line)...)
	}
	var i int
	next := func() driver.Event {
		t.Helper()
		if i == len(events) {
			t.Fatal("ran out of events")
		}
		i++
		return events[i-1]
	}
	upsert := func() *nodev1.Item {
		t.Helper()
		ev, ok := next().(driver.Upsert)
		if !ok {
			t.Fatalf("event %d is %T, want Upsert", i-1, events[i-1])
		}
		return ev.Item
	}
	delta := func(item, text string) {
		t.Helper()
		ev, ok := next().(driver.Delta)
		if !ok || ev.Item != item || ev.Text != text {
			t.Fatalf("event %d is %#v, want Delta{%s %q}", i-1, events[i-1], item, text)
		}
	}
	selection := func(want driver.Selection) {
		t.Helper()
		if ev, ok := next().(driver.Selection); !ok || !reflect.DeepEqual(ev, want) {
			t.Fatalf("event %d is %#v, want %#v", i-1, events[i-1], want)
		}
	}

	if h, ok := next().(driver.Handle); !ok || h.Value != "sess-1" {
		t.Fatalf("first event %#v", events[0])
	}
	selection(driver.Selection{ResolvedModel: "claude-haiku", Mode: "default", Plan: new(false)})

	if it := upsert(); it.Id != "msg_1-0" || !it.GetReasoning().Streaming {
		t.Fatalf("reasoning placeholder %v", it)
	}
	delta("msg_1-0", "List the ")
	delta("msg_1-0", "files.")
	if it := upsert(); it.Id != "msg_1-0" || it.GetReasoning().Text != "List the files." || it.GetReasoning().Streaming {
		t.Fatalf("final reasoning %v", it)
	}

	if it := upsert(); it.Id != "msg_1-1" || !it.GetText().Streaming {
		t.Fatalf("text placeholder %v", it)
	}
	delta("msg_1-1", "Listing.")
	if it := upsert(); it.Id != "msg_1-1" || it.GetText().Text != "Listing." {
		t.Fatalf("final text %v", it)
	}

	tool := upsert().GetTool()
	if tool.Kind != nodev1.ToolKind_TOOL_KIND_SHELL || tool.Title != "List files" || tool.GetShell().GetCommand() != "ls" || tool.Status != nodev1.ToolStatus_TOOL_STATUS_RUNNING {
		t.Fatalf("tool %v", tool)
	}

	promptItem := upsert()
	prompt := promptItem.GetPrompt()
	if promptItem.Id != "perm-req_1" || prompt.ToolItem != "toolu_1" || prompt.State != nodev1.PromptState_PROMPT_STATE_PENDING {
		t.Fatalf("prompt %v", promptItem)
	}
	if ids := optionIDs(prompt); len(ids) != 3 || ids[1] != optionAllowAlways {
		t.Fatalf("options %v", ids)
	}
	if prompt.Options[0].Label != "仅允许本次" || !strings.Contains(prompt.Options[1].Label, "ls") {
		t.Fatalf("option labels %v", prompt.Options)
	}

	done := upsert().GetTool()
	if done.Status != nodev1.ToolStatus_TOOL_STATUS_COMPLETED || done.Output != "file.txt" {
		t.Fatalf("tool result %v", done)
	}
	settled := upsert()
	if settled.Id != "perm-req_1" || settled.GetPrompt().GetState() != nodev1.PromptState_PROMPT_STATE_ANSWERED || settled.GetPrompt().GetAnswerOption() != optionAllow {
		t.Fatalf("settled prompt %v", settled)
	}

	wantUsage := driver.Usage{InputTokens: 2103, OutputTokens: 40, CacheReadTokens: 2000, CacheWriteTokens: 100, CostUSD: 0.25}
	if ev, ok := next().(driver.TurnEnded); !ok || ev.Err != nil || ev.Usage != wantUsage {
		t.Fatalf("turn end %#v", events[i-1])
	}

	// The API error's text is not shown as the agent's: the result carries it.
	if ev, ok := next().(driver.TurnEnded); !ok || ev.Err == nil || ev.Err.Error() != "Not logged in · Please run /login" {
		t.Fatalf("failed turn end %#v", events[i-1])
	}
	selection(driver.Selection{Mode: "default", Plan: new(false)})
	if ev, ok := next().(driver.TurnEnded); !ok || ev.Err == nil || ev.Err.Error() != "API Error: 500 upstream failed\nRetries exhausted" || ev.Usage.CostUSD != 0 {
		t.Fatalf("errors[] turn end %#v", events[i-1])
	}
	if i != len(events) {
		t.Fatalf("%d unexpected trailing events: %#v", len(events)-i, events[i:])
	}

	// Each result asks how full the context is.
	for range 3 {
		f.request(t, "get_context_usage")
	}
	f.quiet(t)
}

func optionIDs(p *nodev1.Prompt) []string {
	var out []string
	for _, o := range p.Options {
		out = append(out, o.Id)
	}
	return out
}

func TestContextUsage(t *testing.T) {
	f := newFake()
	c := newConn(f, driver.Settings{})
	c.beginTurn()
	feed(t, c, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok"}`))
	req := f.request(t, "get_context_usage")
	if req.Request["detail"] != "summary" {
		t.Fatalf("request %v", req.Request)
	}
	answer(t, c, req, replies(t)["get_context_usage"])
	events := drain(c)
	if len(events) != 1 {
		t.Fatalf("events %#v", events)
	}
	got := events[0].(driver.Context)
	if got.UsedTokens != 13654 || got.WindowTokens != 800000 || got.CompactThreshold != 767000 {
		t.Fatalf("context %#v", got)
	}
	used, deferred := nodev1.ContextCategoryKind_CONTEXT_CATEGORY_KIND_USED, nodev1.ContextCategoryKind_CONTEXT_CATEGORY_KIND_DEFERRED
	want := []*nodev1.ContextCategory{
		{Id: "system_prompt", Name: "System prompt", Tokens: 1929, Kind: used},
		{Id: "system_tools", Name: "System tools", Tokens: 8860, Kind: used},
		// isLoaded false is not loaded; absent is.
		{Id: "mcp_tools", Name: "MCP tools", Tokens: 2410, Kind: used, Count: 2},
		{Id: "mcp_tools_deferred", Name: "MCP tools (deferred)", Tokens: 21325, Kind: deferred},
		{Id: "system_tools_deferred", Name: "System tools (deferred)", Tokens: 15579, Kind: deferred},
		{Id: "memory_files", Name: "Memory files", Tokens: 114, Kind: used, Count: 2, Files: []*nodev1.ContextFile{
			{Path: "/home/u/.claude/CLAUDE.md", Tokens: 40},
			{Path: "/work/CLAUDE.md", Tokens: 74},
		}},
		{Id: "skills", Name: "Skills", Tokens: 2865, Kind: used, Count: 4},
		{Id: "autocompact_buffer", Name: "Autocompact buffer", Tokens: 33000, Kind: nodev1.ContextCategoryKind_CONTEXT_CATEGORY_KIND_BUFFER},
		{Id: "free_space", Name: "Free space", Tokens: 753346, Kind: nodev1.ContextCategoryKind_CONTEXT_CATEGORY_KIND_FREE},
	}
	if !slices.EqualFunc(got.Categories, want, func(a, b *nodev1.ContextCategory) bool { return proto.Equal(a, b) }) {
		t.Fatalf("categories %v", got.Categories)
	}

	// Off, the CLI does not compact on its own.
	reply := replies(t)["get_context_usage"]
	reply["response"].(map[string]any)["response"].(map[string]any)["isAutoCompactEnabled"] = false
	c.beginTurn()
	feed(t, c, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok"}`))
	answer(t, c, f.request(t, "get_context_usage"), reply)
	if got := drain(c)[0].(driver.Context); got.CompactThreshold != 0 {
		t.Fatalf("threshold %d", got.CompactThreshold)
	}
}

// A compaction asks again how full the context is.
func TestCompactBoundary(t *testing.T) {
	f := newFake()
	c := newConn(f, driver.Settings{})
	events := feed(t, c, []byte(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":13654}}`))
	if len(events) != 1 || events[0].(driver.Upsert).Item.GetNotice().Text != "上下文已压缩" {
		t.Fatalf("events %#v", events)
	}
	f.request(t, "get_context_usage")
	f.quiet(t)
}

func TestCommands(t *testing.T) {
	c := newConn(newFake(), driver.Settings{})
	events := feed(t, c,
		[]byte(`{"type":"system","subtype":"commands_changed","commands":[{"name":"review","description":"Review a pull request","argumentHint":"<pr>","aliases":["pr"]}],"uuid":"u","session_id":"s"}`),
		[]byte(`{"type":"system","subtype":"local_command_output","content":"| Category | Tokens |\n|---|---|","uuid":"u","session_id":"s"}`),
	)
	if len(events) != 2 {
		t.Fatalf("events %#v", events)
	}
	want := []*nodev1.SlashCommand{{Name: "review", Description: "Review a pull request", ArgumentHint: "<pr>", Aliases: []string{"pr"}}}
	if got := events[0].(driver.Commands).List; !slices.EqualFunc(got, want, func(a, b *nodev1.SlashCommand) bool { return proto.Equal(a, b) }) {
		t.Fatalf("commands %v", got)
	}
	it := events[1].(driver.Upsert).Item
	if !strings.HasPrefix(it.Id, "local-") || it.GetText().Text != "| Category | Tokens |\n|---|---|" || it.GetText().Streaming {
		t.Fatalf("local command output %v", it)
	}
}

func TestSystemMessages(t *testing.T) {
	c := newConn(newFake(), driver.Settings{Mode: "auto"})
	events := feed(t, c,
		[]byte(`{"type":"system","subtype":"status","status":null,"permissionMode":"plan"}`),
		[]byte(`{"type":"system","subtype":"status","status":"compacting"}`),
		[]byte(`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":500,"error_status":529,"error":"overloaded"}`),
		[]byte(`{"type":"system","subtype":"informational","content":"Stop hook blocked continuation","level":"warning"}`),
		[]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"rm -rf /"}}]}}`),
		[]byte(`{"type":"system","subtype":"permission_denied","tool_name":"Bash","tool_use_id":"toolu_1","decision_reason":"destructive command","message":"Permission denied"}`),
		[]byte(`{"type":"system","subtype":"task_started","task_id":"t"}`),
	)
	if len(events) != 6 {
		t.Fatalf("events %#v", events)
	}
	if sel := events[0].(driver.Selection); sel.Mode != "" || !*sel.Plan {
		t.Fatalf("plan selection %#v", sel)
	}
	if c.settings.Mode != "auto" || !c.settings.Plan {
		t.Fatalf("settings %#v", c.settings)
	}
	if n := events[1].(driver.Upsert).Item.GetNotice(); n.Level != nodev1.NoticeLevel_NOTICE_LEVEL_WARNING || !strings.Contains(n.Text, "overloaded") || !strings.Contains(n.Text, "1/10") {
		t.Fatalf("retry notice %v", n)
	}
	if n := events[2].(driver.Upsert).Item.GetNotice(); n.Level != nodev1.NoticeLevel_NOTICE_LEVEL_WARNING || n.Text != "Stop hook blocked continuation" {
		t.Fatalf("informational notice %v", n)
	}
	if tool := events[4].(driver.Upsert).Item.GetTool(); tool.Status != nodev1.ToolStatus_TOOL_STATUS_FAILED || tool.Output != "destructive command" {
		t.Fatalf("denied tool %v", tool)
	}
}

func TestFastWarning(t *testing.T) {
	c := newConn(newFake(), driver.Settings{Options: map[string]string{optFast: "true"}})
	init := []byte(`{"type":"system","subtype":"init","session_id":"s","model":"claude-opus-5-5","permissionMode":"default","fast_mode_state":"off","fast_mode_disabled_reason":"network_error"}`)
	events := feed(t, c, init, init)
	var warnings []string
	for _, ev := range events {
		if up, ok := ev.(driver.Upsert); ok {
			warnings = append(warnings, up.Item.GetNotice().Text)
		}
	}
	if len(warnings) != 1 || warnings[0] != "Fast 未生效：network_error" {
		t.Fatalf("warnings %q", warnings)
	}
}

func TestInitialize(t *testing.T) {
	f := newFake()
	c := newConn(f, driver.Settings{
		Model: "default", Mode: "default",
		Options: map[string]string{optEffort: "high", optFast: "true", optUltracode: "true"},
	})
	if err := c.initialize(); err != nil {
		t.Fatal(err)
	}
	init := f.request(t, "initialize")
	if r := init.Request; r["promptSuggestions"] != false || r["agentProgressSummaries"] != true || r["perTaskStopAffordance"] != true {
		t.Fatalf("initialize %v", init.Request)
	}
	settingsReq := f.request(t, "get_settings")
	if err := c.Send(driver.Input{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	f.quiet(t) // held until the CLI is set up

	var reply map[string]any
	json.Unmarshal(lines(t, "testdata/initialize.jsonl")[0], &reply)
	answer(t, c, init, reply)
	settings, err := os.ReadFile("testdata/get_settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var s any
	json.Unmarshal(settings, &s)
	answer(t, c, settingsReq, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "response": s}})

	// The wrapper script launched it in bypassPermissions.
	if mode := f.request(t, "set_permission_mode").Request["mode"]; mode != "default" {
		t.Fatalf("mode %v", mode)
	}
	flags := f.request(t, "apply_flag_settings").Request["settings"]
	if want := map[string]any{"effortLevel": "high", "fastMode": true, "ultracode": true}; !reflect.DeepEqual(flags, want) {
		t.Fatalf("flags %v", flags)
	}
	// A resumed conversation shows how full it is before its first turn.
	f.request(t, "get_context_usage")
	if w := f.next(t); w.Type != "user" || w.Message.Content != "hello" {
		t.Fatalf("held message %#v", w)
	}

	events := drain(c)
	if len(events) != 3 {
		t.Fatalf("events %#v", events)
	}
	if cat := events[0].(driver.Catalog); len(cat.Models) != 10 || len(cat.Modes) != 5 {
		t.Fatalf("catalog %d models %d modes", len(cat.Models), len(cat.Modes))
	}
	commands := events[1].(driver.Commands).List
	if len(commands) != 3 || commands[0].ArgumentHint != "<optional custom summarization instructions>" || !slices.Equal(commands[1].Aliases, []string{"cost", "stats"}) {
		t.Fatalf("commands %v", commands)
	}
	if n := events[2].(driver.Upsert).Item.GetNotice(); n.Text != "Fast 未生效：sdk_opt_in_required" {
		t.Fatalf("fast notice %v", n)
	}
	if err := c.Send(driver.Input{Text: "again"}); err != nil {
		t.Fatal(err)
	}
	if w := f.next(t); w.Message.Content != "again" {
		t.Fatalf("message %#v", w)
	}
}

func TestApply(t *testing.T) {
	f := newFake()
	r := replies(t)
	prev := driver.Settings{Model: "default", Mode: "default", Options: map[string]string{optEffort: "xhigh", optFast: "false", optUltracode: "false"}}
	c := newConn(f, prev)

	next := driver.Settings{Model: "claude-opus-5-5[1m]", Mode: "default", Plan: true, Options: map[string]string{optEffort: "max", optFast: "true", optUltracode: "false"}}
	done := c.Apply(next)
	if model := f.request(t, "set_model"); model.Request["model"] != "claude-opus-5-5[1m]" {
		t.Fatalf("set_model %v", model.Request)
	} else {
		answer(t, c, model, r["set_model"])
	}
	// Another model may have another window.
	f.request(t, "get_context_usage")
	flags := f.request(t, "apply_flag_settings")
	if want := map[string]any{"effortLevel": "max", "fastMode": true, "ultracode": false}; !reflect.DeepEqual(flags.Request["settings"], want) {
		t.Fatalf("flags %v", flags.Request)
	}
	answer(t, c, flags, r["apply_flag_settings"])
	mode := f.request(t, "set_permission_mode")
	if mode.Request["mode"] != "plan" {
		t.Fatalf("mode %v", mode.Request)
	}
	answer(t, c, mode, r["set_permission_mode"])
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want := []driver.Event{
		driver.Selection{Model: "claude-opus-5-5[1m]", ResolvedModel: "claude-opus-5-5"},
		driver.Selection{Options: map[string]string{optEffort: "max", optFast: "true", optUltracode: "false"}},
		driver.Selection{Plan: new(true)},
	}
	if events := drain(c); !reflect.DeepEqual(events, want) {
		t.Fatalf("events %#v", events)
	}

	// The CLI refuses bypassPermissions; nothing changes.
	bypass := next
	bypass.Plan, bypass.Mode = false, "bypassPermissions"
	done = c.Apply(bypass)
	answer(t, c, f.request(t, "set_permission_mode"), r["set_permission_mode/bypass_not_launched"])
	if err := <-done; err == nil || !strings.Contains(err.Error(), "bypassPermissions") {
		t.Fatalf("bypass error %v", err)
	}
	if !reflect.DeepEqual(c.current(), next) {
		t.Fatalf("settings %#v", c.current())
	}

	// A refused model stops the rest.
	other := next
	other.Model, other.Plan = "no-such-model-xyz", false
	done = c.Apply(other)
	answer(t, c, f.request(t, "set_model"), r["set_model/check_rejected"])
	if err := <-done; err == nil || !strings.Contains(err.Error(), "model not changed") {
		t.Fatalf("set_model error %v", err)
	}
	f.quiet(t)

	// Thinking takes a new process.
	thinking := next
	thinking.Options = map[string]string{optThinking: "false"}
	if err := <-c.Apply(thinking); !errors.Is(err, driver.ErrRestart) {
		t.Fatalf("thinking %v", err)
	}
	f.quiet(t)
}

func TestApplyUnchangedFlags(t *testing.T) {
	f := newFake()
	s := driver.Settings{Model: "default", Mode: "default", Options: map[string]string{optEffort: "high"}}
	c := newConn(f, s)
	next := s
	next.Mode = "acceptEdits"
	done := c.Apply(next)
	answer(t, c, f.request(t, "set_permission_mode"), map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "response": map[string]any{"mode": "acceptEdits"}}})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.quiet(t)
	if events := drain(c); len(events) != 1 || events[0].(driver.Selection).Mode != "acceptEdits" {
		t.Fatalf("events %#v", events)
	}
}

// A model without the thinking option thinks as one with it on, so the
// switch between them needs no new process.
func TestApplyThinkingUnchanged(t *testing.T) {
	f := newFake()
	r := replies(t)
	c := newConn(f, driver.Settings{Model: "claude-opus-5[1m]", Mode: "default", Options: map[string]string{optThinking: "true"}})
	done := c.Apply(driver.Settings{Model: "claude-opus-5-5[1m]", Mode: "default", Options: map[string]string{}})
	answer(t, c, f.request(t, "set_model"), r["set_model"])
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.request(t, "get_context_usage")
	f.quiet(t)
}

func TestPlanPrompt(t *testing.T) {
	req := &controlRequest{
		Subtype: "can_use_tool", ToolName: "ExitPlanMode", ToolUseID: "toolu_p",
		Input:       json.RawMessage(`{"plan":"1. edit"}`),
		Suggestions: json.RawMessage(`[{"type":"setMode","mode":"acceptEdits","destination":"session"}]`),
	}
	prompt := permissionPrompt("r", req).GetPrompt()
	if prompt.Kind != nodev1.PromptKind_PROMPT_KIND_PLAN || prompt.Body != "1. edit" {
		t.Fatalf("prompt %v", prompt)
	}
	var labels []string
	for _, o := range prompt.Options {
		labels = append(labels, o.Id+":"+o.Label)
	}
	if want := []string{"allow:执行", "allow-always:执行并自动接受编辑", "deny:继续规划"}; !reflect.DeepEqual(labels, want) {
		t.Fatalf("options %v", labels)
	}
	req.Suggestions = nil
	if ids := optionIDs(permissionPrompt("r", req).GetPrompt()); !reflect.DeepEqual(ids, []string{optionAllow, optionDeny}) {
		t.Fatalf("options without suggestions %v", ids)
	}
}

func TestSendWithAttachments(t *testing.T) {
	dir := t.TempDir()
	imgPath := dir + "/shot.png"
	docPath := dir + "/report.pdf"
	os.WriteFile(imgPath, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o644)
	os.WriteFile(docPath, []byte("%PDF-1.7"), 0o644)

	f := newFake()
	c := newConn(f, driver.Settings{Model: "default", Mode: "default"})
	c.ready = true
	err := c.Send(driver.Input{
		Text: "看看这两个",
		Attachments: []driver.Attachment{
			{ID: "i1", Name: "shot.png", MimeType: "image/png", Size: 16, Path: imgPath},
			{ID: "i2", Name: "report.pdf", MimeType: "application/pdf", Size: 8, Path: docPath},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := f.next(t)
	blocks, ok := w.Message.Content.([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("content %#v", w.Message.Content)
	}
	img := blocks[0].(map[string]any)
	if img["type"] != "image" || img["source"].(map[string]any)["media_type"] != "image/png" {
		t.Errorf("image block %#v", img)
	}
	txt := blocks[1].(map[string]any)
	if txt["type"] != "text" || !strings.Contains(txt["text"].(string), "看看这两个") || !strings.Contains(txt["text"].(string), docPath) {
		t.Errorf("text block %#v", txt)
	}
}

func TestProtocolHardening(t *testing.T) {
	f := newFake()
	c := newConn(f, driver.Settings{Model: "default", Mode: "default"})
	c.resumed = true

	// 1. Subagent result (parent_tool_use_id != nil) must not end the root turn.
	events := feed(t, c,
		[]byte(`{"type":"result","subtype":"success","parent_tool_use_id":"toolu_sub","total_cost_usd":9.99}`),
		[]byte(`{"type":"result","subtype":"success","origin":{"kind":"task-notification"},"total_cost_usd":9.99}`),
	)
	if len(events) != 0 {
		t.Fatalf("subagent/task-notification result emitted %#v", events)
	}

	// 2. Resumed turn 1 seeds cumulative total_cost_usd instead of billing history.
	c.beginTurn()
	ev1 := feed(t, c, []byte(`{"type":"result","subtype":"success","total_cost_usd":4.50,"usage":{"input_tokens":100,"output_tokens":50}}`))
	c.beginTurn()
	ev2 := feed(t, c, []byte(`{"type":"result","subtype":"success","total_cost_usd":4.75,"usage":{"input_tokens":120,"output_tokens":60}}`))
	if got := ev1[0].(driver.TurnEnded).Usage.CostUSD; got != 0 {
		t.Fatalf("resumed turn 1 cost = %v, want 0", got)
	}
	if got := ev2[0].(driver.TurnEnded).Usage.CostUSD; got < 0.249 || got > 0.251 {
		t.Fatalf("resumed turn 2 cost = %v, want 0.25", got)
	}
	f.request(t, "get_context_usage")
	f.request(t, "get_context_usage")

	// 3. can_use_tool allow-always includes toolUseID and rewrites destination to session.
	events = feed(t, c, []byte(`{"type":"control_request","request_id":"req_p","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"toolu_9","input":{"command":"ls"},"permission_suggestions":[{"type":"addRules","destination":"userSettings","behavior":"allow"}]}}`))
	promptItem := events[0].(driver.Upsert).Item
	if err := c.Answer(promptItem, optionAllowAlways, ""); err != nil {
		t.Fatal(err)
	}
	raw := <-f.written
	if !strings.Contains(string(raw), `"toolUseID":"toolu_9"`) || !strings.Contains(string(raw), `"destination":"session"`) || strings.Contains(string(raw), `"userSettings"`) {
		t.Fatalf("allow-always reply: %s", raw)
	}

	// 4. Inbound request_user_dialog and unsupported elicitation respond cleanly (not error).
	feed(t, c,
		[]byte(`{"type":"control_request","request_id":"req_d","request":{"subtype":"request_user_dialog","dialog_kind":"resume_return"}}`),
		[]byte(`{"type":"control_request","request_id":"req_e","request":{"subtype":"elicitation","mode":"url","message":"Sign in"}}`),
	)
	if r1 := string(<-f.written); !strings.Contains(r1, `"subtype":"success"`) || !strings.Contains(r1, `"behavior":"cancelled"`) {
		t.Fatalf("dialog reply: %s", r1)
	}
	if r2 := string(<-f.written); !strings.Contains(r2, `"subtype":"success"`) || !strings.Contains(r2, `"action":"cancel"`) {
		t.Fatalf("elicitation reply: %s", r2)
	}

	// 5. NotebookRead / NotebookEdit read notebook_path.
	nb := toolItem("t1", "NotebookEdit", json.RawMessage(`{"notebook_path":"analysis.ipynb","new_source":"print(1)"}`))
	if nb.GetTool().Title != "analysis.ipynb" || nb.GetTool().GetFileChanges().GetChanges()[0].Path != "analysis.ipynb" {
		t.Fatalf("notebook tool: %v", nb)
	}

	// 6. Failed tool_result and system/permission_denied retire still-pending prompts as CANCELED.
	events = feed(t, c,
		[]byte(`{"type":"control_request","request_id":"req_err","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"toolu_err","input":{"command":"false"}}}`),
		[]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_err","is_error":true,"content":"failed"}]}}`),
	)
	if len(events) != 2 || events[1].(driver.Upsert).Item.GetPrompt().GetState() != nodev1.PromptState_PROMPT_STATE_CANCELED {
		t.Fatalf("failed tool_result settlement = %#v", events)
	}
	events = feed(t, c,
		[]byte(`{"type":"control_request","request_id":"req_den","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"toolu_den","input":{"command":"rm -rf /"}}}`),
		[]byte(`{"type":"system","subtype":"permission_denied","tool_use_id":"toolu_den","decision_reason":"blocked"}`),
	)
	if len(events) != 2 || events[1].(driver.Upsert).Item.GetPrompt().GetState() != nodev1.PromptState_PROMPT_STATE_CANCELED {
		t.Fatalf("permission_denied settlement = %#v", events)
	}
}

func TestSubagentTraceAndTaskSync(t *testing.T) {
	f := newFake()
	c := newConn(f, driver.Settings{Model: "default", Mode: "default"})

	events := feed(t, c,
		// Root Agent tool call starts a subagent.
		[]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m_root","content":[{"type":"tool_use","id":"toolu_sub1","name":"Agent","input":{"description":"Inspect store","subagent_type":"Explore","model":"haiku","prompt":"Find all store callers","run_in_background":true}}]}}`),
		// Task started for the subagent.
		[]byte(`{"type":"system","subtype":"task_started","task_id":"task_sub1","tool_use_id":"toolu_sub1","task_type":"local_agent","description":"Inspect store"}`),
		// Subagent streams thinking + text in parallel under parent_tool_use_id.
		[]byte(`{"type":"stream_event","parent_tool_use_id":"toolu_sub1","event":{"type":"message_start","message":{"id":"m_sub1"}}}`),
		[]byte(`{"type":"stream_event","parent_tool_use_id":"toolu_sub1","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}}`),
		[]byte(`{"type":"stream_event","parent_tool_use_id":"toolu_sub1","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Checking store.go first"}}}`),
		[]byte(`{"type":"stream_event","parent_tool_use_id":"toolu_sub1","event":{"type":"content_block_stop","index":0}}`),
		// Subagent invokes Read (captured) and TodoWrite (skipped).
		[]byte(`{"type":"assistant","parent_tool_use_id":"toolu_sub1","message":{"id":"m_sub1","content":[{"type":"tool_use","id":"toolu_child_read","name":"Read","input":{"file_path":"/w/store.go"}},{"type":"tool_use","id":"toolu_child_todo","name":"TodoWrite","input":{"todos":[{"content":"x","status":"in_progress"}]}}]}}`),
		// Subagent receives tool result.
		[]byte(`{"type":"user","parent_tool_use_id":"toolu_sub1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_child_read","content":"package store"}]}}`),
		// Progress & terminal task notification mirror onto parent SubagentDetail.
		[]byte(`{"type":"system","subtype":"task_progress","task_id":"task_sub1","tool_use_id":"toolu_sub1","summary":"Reading store callers","usage":{"total_tokens":1850,"tool_uses":2}}`),
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"task_sub1","tool_use_id":"toolu_sub1","status":"completed","summary":"Found 3 call sites","usage":{"total_tokens":3200,"tool_uses":3}}`),
	)

	var (
		parentItem   *nodev1.Item
		childThinkID string
		childDelta   string
		childRead    *nodev1.Item
		sawChildTodo bool
		lastTask     *nodev1.Task
	)
	for _, ev := range events {
		switch ev := ev.(type) {
		case driver.Upsert:
			it := ev.Item
			switch it.Id {
			case "toolu_sub1":
				parentItem = it
			case "toolu_child_read":
				childRead = it
			case "toolu_child_todo":
				sawChildTodo = true
			}
			if it.ParentToolId == "toolu_sub1" && it.GetReasoning() != nil {
				childThinkID = it.Id
			}
			if it.GetTodos() != nil {
				sawChildTodo = true
			}
		case driver.Delta:
			if ev.Item == childThinkID {
				childDelta += ev.Text
			}
		case driver.TaskUpdate:
			lastTask = ev.Task
		}
	}

	if sawChildTodo {
		t.Fatal("child TodoWrite should be ignored")
	}
	if childThinkID == "" || childDelta != "Checking store.go first" {
		t.Fatalf("child thinking stream id=%q delta=%q", childThinkID, childDelta)
	}
	if childRead == nil || childRead.ParentToolId != "toolu_sub1" || childRead.GetTool().Status != nodev1.ToolStatus_TOOL_STATUS_COMPLETED || childRead.GetTool().Output != "package store" {
		t.Fatalf("child read item = %v", childRead)
	}
	if parentItem == nil {
		t.Fatal("missing parent toolu_sub1 upsert")
	}
	call := parentItem.GetTool()
	sub := call.GetSubagent()
	if call.Kind != nodev1.ToolKind_TOOL_KIND_TASK || call.Title != "Inspect store" || call.Status != nodev1.ToolStatus_TOOL_STATUS_COMPLETED {
		t.Fatalf("parent tool = %v", call)
	}
	if sub == nil || sub.SubagentType != "Explore" || sub.Model != "haiku" || sub.Prompt != "Find all store callers" || !sub.Background || sub.Tokens != 3200 || sub.ToolUses != 3 || sub.Progress != "Found 3 call sites" {
		t.Fatalf("parent subagent detail = %v", sub)
	}
	if lastTask == nil || lastTask.State != nodev1.TaskState_TASK_STATE_COMPLETED || lastTask.Tokens != 3200 || lastTask.ToolUses != 3 {
		t.Fatalf("last task = %v", lastTask)
	}
}

func TestArgsReadOnly(t *testing.T) {
	roArgs := strings.Join(args(driver.Spec{
		ReadOnly: true,
		Settings: driver.Settings{Model: "default", Mode: "default"},
	}, "S"), " ")
	if !strings.Contains(roArgs, "--disallowedTools Edit,Write,NotebookEdit") {
		t.Fatalf("ReadOnly args missing --disallowedTools: %s", roArgs)
	}

	rwArgs := strings.Join(args(driver.Spec{
		ReadOnly: false,
		Settings: driver.Settings{Model: "default", Mode: "default"},
	}, "S"), " ")
	if strings.Contains(rwArgs, "--disallowedTools") {
		t.Fatalf("non-ReadOnly args unexpectedly contain --disallowedTools: %s", rwArgs)
	}
}

func newReadyConn() (*fakeProcess, *conn) {
	f := newFake()
	c := newConn(f, driver.Settings{Model: "default", Mode: "default"})
	c.release()
	return f, c
}

func turnEndsOf(events []driver.Event) []driver.TurnEnded {
	var out []driver.TurnEnded
	for _, ev := range events {
		if te, ok := ev.(driver.TurnEnded); ok {
			out = append(out, te)
		}
	}
	return out
}

func approxEq(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestBgAgentsTwoSequentialContinuations(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "analyze"}); err != nil {
		t.Fatal(err)
	}
	f.next(t) // user message

	// Spawn 2 background local_agent tasks and emit main result -> MUST NOT end turn.
	ev1 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"scan A","is_backgrounded":true}`),
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag2","task_type":"local_agent","description":"scan B","is_backgrounded":true}`),
		[]byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Starting two background agents."}]}}`),
		[]byte(`{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.10,"duration_api_ms":1000,"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":50,"cache_creation_input_tokens":10}}`),
	)
	if ends := turnEndsOf(ev1); len(ends) != 0 {
		t.Fatalf("main result with 2 running bg agents emitted TurnEnded: %+v", ends)
	}
	f.request(t, "get_context_usage")

	// Agent 1 finishes and triggers continuation #1 -> ag2 still running, MUST NOT end turn.
	ev2 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"completed","summary":"A done"}`),
		[]byte(`{"type":"assistant","message":{"id":"m2","content":[{"type":"text","text":"Got A, waiting for B."}]}}`),
		[]byte(`{"type":"result","subtype":"success","is_error":false,"origin":{"kind":"task-notification"},"total_cost_usd":0.25,"duration_api_ms":1500,"usage":{"input_tokens":200,"output_tokens":30,"cache_read_input_tokens":80,"cache_creation_input_tokens":20}}`),
	)
	if ends := turnEndsOf(ev2); len(ends) != 0 {
		t.Fatalf("continuation #1 with ag2 still running emitted TurnEnded: %+v", ends)
	}
	f.request(t, "get_context_usage")

	// Agent 2 finishes and triggers continuation #2 -> emits exactly one TurnEnded with cumulative usage!
	ev3 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag2","status":"completed","summary":"B done"}`),
		[]byte(`{"type":"assistant","message":{"id":"m3","content":[{"type":"text","text":"Final synthesis of A and B."}]}}`),
		[]byte(`{"type":"result","subtype":"success","is_error":false,"origin":{"kind":"task-notification"},"total_cost_usd":0.45,"duration_api_ms":2000,"usage":{"input_tokens":300,"output_tokens":50,"cache_read_input_tokens":70,"cache_creation_input_tokens":30}}`),
	)
	ends := turnEndsOf(ev3)
	if len(ends) != 1 {
		t.Fatalf("continuation #2 TurnEnded count = %d, want 1 (%+v)", len(ends), ends)
	}
	u := ends[0].Usage
	// inTok per result = input + cache_read + cache_creation = (100+50+10)+(200+80+20)+(300+70+30) = 160+300+400 = 860
	if ends[0].Err != nil || u.InputTokens != 860 || u.OutputTokens != 100 || u.CacheReadTokens != 200 || u.CacheWriteTokens != 60 || !approxEq(u.CostUSD, 0.45) || u.GenerationDuration != 4500*time.Millisecond {
		t.Fatalf("accumulated usage = %+v, err = %v", u, ends[0].Err)
	}
	f.request(t, "get_context_usage")
}

func TestBgAgentsMergedNotification(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "analyze"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)

	ev1 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag2","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.10,"usage":{"input_tokens":10,"output_tokens":5}}`),
	)
	if len(turnEndsOf(ev1)) != 0 {
		t.Fatalf("unexpected TurnEnded on main result")
	}
	f.request(t, "get_context_usage")

	// Agent 1 finishes, continuation starts, Agent 2 finishes during continuation #1,
	// then continuation #1 result arrives -> should end turn right away.
	ev2 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"completed"}`),
		[]byte(`{"type":"assistant","message":{"id":"m2","content":[{"type":"text","text":"merged final"}]}}`),
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag2","status":"completed"}`),
		[]byte(`{"type":"result","subtype":"success","origin":{"kind":"task-notification"},"total_cost_usd":0.30,"usage":{"input_tokens":20,"output_tokens":15}}`),
	)
	ends := turnEndsOf(ev2)
	if len(ends) != 1 || !approxEq(ends[0].Usage.CostUSD, 0.30) || ends[0].Usage.OutputTokens != 20 {
		t.Fatalf("merged continuation TurnEnded = %+v", ends)
	}
}

func TestBgAgentsSteerDuringWaitingBg(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "start"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)

	ev1 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.10,"usage":{"input_tokens":10,"output_tokens":5}}`),
	)
	if len(turnEndsOf(ev1)) != 0 {
		t.Fatalf("unexpected TurnEnded on main result")
	}
	f.request(t, "get_context_usage")

	// Steer while waitingBg: writes priority="now".
	if err := c.Steer(driver.Input{Text: "focus on auth"}); err != nil {
		t.Fatal(err)
	}
	w := f.next(t)
	if w.Type != "user" || w.Priority != "now" {
		t.Fatalf("steer wrote %+v, want user priority=now", w)
	}

	// Normal root result for the steered reply while ag1 is still running -> stays active, returns to waitingBg.
	ev2 := feed(t, c,
		[]byte(`{"type":"assistant","message":{"id":"m-steer","content":[{"type":"text","text":"noted"}]}}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.22,"usage":{"input_tokens":30,"output_tokens":10}}`),
	)
	if len(turnEndsOf(ev2)) != 0 {
		t.Fatalf("steer result while ag1 still running should not emit TurnEnded: %+v", ev2)
	}
	f.request(t, "get_context_usage")

	// Now ag1 completes and continuation result arrives -> ends turn with total cost 0.35.
	ev3 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"completed"}`),
		[]byte(`{"type":"result","subtype":"success","origin":{"kind":"task-notification"},"total_cost_usd":0.35,"usage":{"input_tokens":40,"output_tokens":20}}`),
	)
	ends := turnEndsOf(ev3)
	if len(ends) != 1 || !approxEq(ends[0].Usage.CostUSD, 0.35) || ends[0].Usage.OutputTokens != 35 {
		t.Fatalf("final TurnEnded after steer = %+v", ends)
	}
}

func TestBgAgentsStopTaskLastVsNonLast(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "start"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)

	feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag2","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.10,"usage":{"input_tokens":10,"output_tokens":5}}`),
	)
	f.request(t, "get_context_usage")

	// Stop ag1 (non-last): task_notification(stopped) must NOT end the turn because ag2 is still running.
	stop1 := c.StopTask("ag1")
	req1 := f.request(t, "stop_task")
	if req1.Request["task_id"] != "ag1" {
		t.Fatalf("stop_task 1 = %+v", req1)
	}
	answer(t, c, req1, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success"}})
	if err := <-stop1; err != nil {
		t.Fatal(err)
	}
	ev1 := feed(t, c, []byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"stopped"}`))
	if len(turnEndsOf(ev1)) != 0 {
		t.Fatalf("stopping non-last bg agent emitted TurnEnded: %+v", ev1)
	}

	// Stop ag2 (last): task_notification(stopped) while waitingBg MUST immediately emit TurnEnded.
	stop2 := c.StopTask("ag2")
	req2 := f.request(t, "stop_task")
	if req2.Request["task_id"] != "ag2" {
		t.Fatalf("stop_task 2 = %+v", req2)
	}
	answer(t, c, req2, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success"}})
	if err := <-stop2; err != nil {
		t.Fatal(err)
	}
	ev2 := feed(t, c, []byte(`{"type":"system","subtype":"task_notification","task_id":"ag2","status":"stopped"}`))
	ends := turnEndsOf(ev2)
	if len(ends) != 1 || !approxEq(ends[0].Usage.CostUSD, 0.10) {
		t.Fatalf("stopping last bg agent TurnEnded = %+v", ends)
	}
}

func TestBgAgentsInterruptWhileWaitingBg(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "start"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)

	// Two bg agents + one bg shell.
	feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag2","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"system","subtype":"task_started","task_id":"sh1","task_type":"local_bash","is_backgrounded":true}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.15,"usage":{"input_tokens":50,"output_tokens":10}}`),
	)
	f.request(t, "get_context_usage")

	// Interrupt while waitingBg: must stop_task ag1 and ag2 (NOT sh1) and send interrupt.
	if err := c.Interrupt(); err != nil {
		t.Fatal(err)
	}
	stopped := map[string]bool{}
	var intReq written
	for range 3 {
		w := f.next(t)
		if w.Type != "control_request" {
			t.Fatalf("unexpected write %+v", w)
		}
		switch w.Request["subtype"] {
		case "stop_task":
			stopped[w.Request["task_id"].(string)] = true
		case "interrupt":
			intReq = w
		default:
			t.Fatalf("unexpected control_request %+v", w)
		}
	}
	if !stopped["ag1"] || !stopped["ag2"] || stopped["sh1"] {
		t.Fatalf("stop_task targets = %v, want ag1 and ag2 only (not sh1)", stopped)
	}
	if intReq.RequestID == "" {
		t.Fatal("missing interrupt control_request")
	}

	// Interrupt response arrives on run goroutine -> emits exactly one TurnEnded!
	answer(t, c, intReq, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success"}})
	ev := drain(c)
	ends := turnEndsOf(ev)
	if len(ends) != 1 || !approxEq(ends[0].Usage.CostUSD, 0.15) {
		t.Fatalf("interrupt response TurnEnded = %+v", ends)
	}

	// Trailing notifications and trailing result MUST be idempotently ignored.
	trailing := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"stopped"}`),
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"ag2","status":"stopped"}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.15}`),
	)
	if len(turnEndsOf(trailing)) != 0 {
		t.Fatalf("trailing events after interrupt emitted extra TurnEnded: %+v", trailing)
	}
}

func TestBgShellDoesNotHoldTurnAndIdleNotificationUpdatesCost(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "run server"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)

	// Background shell does NOT hold the turn.
	ev1 := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"sh1","task_type":"local_bash","is_backgrounded":true}`),
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.20,"usage":{"input_tokens":50,"output_tokens":10}}`),
	)
	ends1 := turnEndsOf(ev1)
	if len(ends1) != 1 || !approxEq(ends1[0].Usage.CostUSD, 0.20) {
		t.Fatalf("bg shell turn ended = %+v, want 1 TurnEnded with cost 0.20", ends1)
	}
	f.request(t, "get_context_usage")

	// Shell exits while session is idle -> task-notification result does NOT emit TurnEnded,
	// and advances c.cost to 0.35.
	evIdle := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_notification","task_id":"sh1","status":"completed"}`),
		[]byte(`{"type":"result","subtype":"success","origin":{"kind":"task-notification"},"total_cost_usd":0.35}`),
	)
	if len(turnEndsOf(evIdle)) != 0 {
		t.Fatalf("idle task-notification emitted TurnEnded: %+v", evIdle)
	}

	// Next turn bills only delta from 0.35 -> 0.50 = 0.15.
	if err := c.Send(driver.Input{Text: "next"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)
	ev2 := feed(t, c,
		[]byte(`{"type":"result","subtype":"success","total_cost_usd":0.50,"usage":{"input_tokens":20,"output_tokens":5}}`),
	)
	ends2 := turnEndsOf(ev2)
	if len(ends2) != 1 || !approxEq(ends2[0].Usage.CostUSD, 0.15) {
		t.Fatalf("next turn cost = %+v, want 0.15", ends2)
	}
}

func TestBgAgentsErrorMainResultEndsImmediately(t *testing.T) {
	f, c := newReadyConn()
	if err := c.Send(driver.Input{Text: "boom"}); err != nil {
		t.Fatal(err)
	}
	f.next(t)

	ev := feed(t, c,
		[]byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","is_backgrounded":true}`),
		[]byte(`{"type":"result","subtype":"error","is_error":true,"errors":["rate limit"],"total_cost_usd":0.05}`),
	)
	ends := turnEndsOf(ev)
	if len(ends) != 1 || ends[0].Err == nil || !strings.Contains(ends[0].Err.Error(), "rate limit") {
		t.Fatalf("error main result TurnEnded = %+v, want 1 error TurnEnded", ends)
	}
	// Should have sent stop_task for ag1 and get_context_usage.
	req := f.request(t, "stop_task")
	if req.Request["task_id"] != "ag1" {
		t.Fatalf("expected stop_task for ag1, got %+v", req)
	}
}
