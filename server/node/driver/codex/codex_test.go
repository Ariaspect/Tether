package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/rpc"
)

// fakeProcess stands in for app-server: it answers requests through respond
// and records what the driver wrote.
type fakeProcess struct {
	respond func(method string, params json.RawMessage) any // nil leaves the request unanswered

	lines  chan []byte
	exited chan struct{}
	close  sync.Once

	mu   sync.Mutex
	sent []sentMessage
}

type sentMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func newFakeProcess(respond func(method string, params json.RawMessage) any) *fakeProcess {
	return &fakeProcess{respond: respond, lines: make(chan []byte, 64), exited: make(chan struct{})}
}

func (f *fakeProcess) WriteJSON(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var m sentMessage
	json.Unmarshal(line, &m)
	f.mu.Lock()
	f.sent = append(f.sent, m)
	f.mu.Unlock()
	if m.Method == "" || m.ID == nil {
		return nil
	}
	switch result := f.respond(m.Method, m.Params).(type) {
	case nil:
	case *rpc.Error:
		reply, _ := json.Marshal(map[string]any{"id": m.ID, "error": result})
		f.lines <- reply
	default:
		reply, _ := json.Marshal(map[string]any{"id": m.ID, "result": result})
		f.lines <- reply
	}
	return nil
}

func (f *fakeProcess) ReadLines(fn func(line []byte) error) error {
	for {
		select {
		case line := <-f.lines:
			if err := fn(line); err != nil {
				return err
			}
		case <-f.exited:
			return nil
		}
	}
}

func (f *fakeProcess) Close() error {
	f.close.Do(func() { close(f.exited) })
	return nil
}

func (f *fakeProcess) Wait() error             { <-f.exited; return nil }
func (f *fakeProcess) Exited() <-chan struct{} { return f.exited }

// request is the last message the driver sent with method.
func (f *fakeProcess) request(t *testing.T, method string) sentMessage {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.sent) - 1; i >= 0; i-- {
		if f.sent[i].Method == method {
			return f.sent[i]
		}
	}
	t.Fatalf("no %s among %d messages sent", method, len(f.sent))
	return sentMessage{}
}

func silent(string, json.RawMessage) any { return nil }

// feed hands lines to a conn without its run loop and returns what it emitted.
func feed(t *testing.T, c *conn, lines ...string) []driver.Event {
	t.Helper()
	for _, line := range lines {
		if err := c.handle([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	var events []driver.Event
	for {
		select {
		case ev := <-c.events:
			events = append(events, ev)
		default:
			return events
		}
	}
}

func TestTurn(t *testing.T) {
	f, err := os.Open("testdata/turn.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c := newConn(newFakeProcess(silent), driver.Spec{Settings: driver.Settings{Mode: "default"}})
	scanner := bufio.NewScanner(f)
	var lines []string
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	events := feed(t, c, lines...)

	want := []string{"upsert r1", "delta r1 Checking files", "upsert r1", "upsert c1", "upsert approval-" + c.connID + "-0", "delta c1 file.txt\n", "upsert c1", "upsert approval-" + c.connID + "-0", "upsert m1", "delta m1 Done.", "upsert m1", "end", "end"}
	if len(events) != len(want) {
		t.Fatalf("got %d events %#v", len(events), events)
	}
	for i, ev := range events {
		if got := describe(ev); got != want[i] {
			t.Fatalf("event %d is %q, want %q", i, got, want[i])
		}
	}

	prompt := events[4].(driver.Upsert).Item.GetPrompt()
	if prompt.ToolItem != "c1" || prompt.State != nodev1.PromptState_PROMPT_STATE_PENDING || len(prompt.Options) != 3 {
		t.Fatalf("prompt %v", prompt)
	}
	shell := events[6].(driver.Upsert).Item.GetTool()
	if shell.Status != nodev1.ToolStatus_TOOL_STATUS_COMPLETED || shell.GetShell().GetExitCode() != 0 || shell.Output != "file.txt\n" {
		t.Fatalf("shell %v", shell)
	}
	settled := events[7].(driver.Upsert).Item.GetPrompt()
	if settled.State != nodev1.PromptState_PROMPT_STATE_ANSWERED || settled.AnswerOption != "accept" {
		t.Fatalf("settled prompt %v", settled)
	}
	if c.turnID != "turn_1" {
		t.Fatalf("turn id %q", c.turnID)
	}
	if err := events[11].(driver.TurnEnded).Err; err != nil {
		t.Fatalf("completed turn ended with %v", err)
	}
	if err := events[12].(driver.TurnEnded).Err; err == nil || err.Error() != "usage limit reached" {
		t.Fatalf("failed turn ended with %v", err)
	}
}

// TestTurnError shows an error Codex retries as a warning and one it gives up
// on only as the turn's failure.
func TestTurnError(t *testing.T) {
	c := newConn(newFakeProcess(silent), driver.Spec{})
	events := feed(t, c,
		`{"method":"error","params":{"threadId":"th","turnId":"t1","willRetry":true,"error":{"message":"stream disconnected"}}}`,
		`{"method":"error","params":{"threadId":"th","turnId":"t1","willRetry":false,"error":{"message":"quota exceeded"}}}`,
		`{"method":"turn/completed","params":{"threadId":"th","turn":{"id":"t1","items":[],"status":"failed"}}}`,
	)
	if len(events) != 2 {
		t.Fatalf("events %#v", events)
	}
	if n := events[0].(driver.Upsert).Item.GetNotice(); n.Level != nodev1.NoticeLevel_NOTICE_LEVEL_WARNING || n.Text != "stream disconnected（重试中）" {
		t.Errorf("notice %v", n)
	}
	if err := events[1].(driver.TurnEnded).Err; err == nil || err.Error() != "quota exceeded" {
		t.Errorf("turn ended with %v", err)
	}
}

func describe(ev driver.Event) string {
	switch ev := ev.(type) {
	case driver.Upsert:
		return "upsert " + ev.Item.Id
	case driver.Delta:
		return "delta " + ev.Item + " " + ev.Text
	case driver.TurnEnded:
		return "end"
	case driver.Selection:
		return "selection"
	case driver.Context:
		return "context"
	}
	return "?"
}

func TestNotifications(t *testing.T) {
	c := newConn(newFakeProcess(silent), driver.Spec{})
	events := feed(t, c,
		`{"method":"item/started","params":{"turnId":"t1","item":{"type":"plan","id":"p1","text":""}}}`,
		`{"method":"item/plan/delta","params":{"turnId":"t1","itemId":"p1","delta":"1. 读代码"}}`,
		`{"method":"item/started","params":{"turnId":"t1","item":{"type":"reasoning","id":"r1","summary":[],"content":[]}}}`,
		`{"method":"item/reasoning/summaryPartAdded","params":{"itemId":"r1","summaryIndex":0}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"itemId":"r1","summaryIndex":0,"delta":"a"}}`,
		`{"method":"item/reasoning/summaryPartAdded","params":{"itemId":"r1","summaryIndex":1}}`,
		`{"method":"item/reasoning/textDelta","params":{"itemId":"r1","contentIndex":0,"delta":"ignored-while-summary-active"}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"itemId":"r1","summaryIndex":1,"delta":"b"}}`,
		`{"method":"item/started","params":{"turnId":"t1","item":{"type":"reasoning","id":"r2","summary":[],"content":[]}}}`,
		`{"method":"item/reasoning/textDelta","params":{"itemId":"r2","contentIndex":0,"delta":"raw"}}`,
		`{"method":"item/started","params":{"turnId":"t1","item":{"type":"collabAgentToolCall","id":"a1","tool":"spawnAgent","prompt":"Review the diff\nthoroughly","status":"inProgress","agentsStates":{},"receiverThreadIds":[],"senderThreadId":"th"}}}`,
		`{"method":"thread/tokenUsage/updated","params":{"turnId":"t1","tokenUsage":{"last":{"totalTokens":0,"inputTokens":900,"cachedInputTokens":0,"outputTokens":100,"reasoningOutputTokens":0},"total":{"totalTokens":1000,"inputTokens":900,"cachedInputTokens":0,"outputTokens":100,"reasoningOutputTokens":0},"modelContextWindow":272000}}}`,
		`{"method":"thread/settings/updated","params":{"threadId":"th","threadSettings":{"model":"gpt-5.5","effort":"high","serviceTier":"priority","approvalPolicy":"on-request","approvalsReviewer":"auto_review","sandboxPolicy":{"type":"workspaceWrite"},"collaborationMode":{"mode":"plan","settings":{"model":"gpt-5.5"}},"cwd":"/w","modelProvider":"openai"}}}`,
		`{"method":"model/rerouted","params":{"threadId":"th","turnId":"t1","fromModel":"gpt-6.2-sol","toModel":"gpt-6-sol","reason":"highRiskCyberActivity"}}`,
		`{"method":"configWarning","params":{"summary":"bad key","details":"line 3"}}`,
		`{"method":"turn/completed","params":{"threadId":"th","turn":{"id":"t1","items":[],"status":"completed"}}}`,
	)
	want := []string{
		"upsert p1", "delta p1 1. 读代码", "upsert r1", "delta r1 a", "delta r1 \n\n", "delta r1 b", "upsert r2", "delta r2 raw", "upsert a1",
		"context", "selection", "selection", "upsert ?", "upsert ?", "end",
	}
	if len(events) != len(want) {
		t.Fatalf("got %d events %#v", len(events), events)
	}
	for i, ev := range events {
		got := describe(ev)
		if strings.HasPrefix(got, "upsert notice-") {
			got = "upsert ?"
		}
		if got != want[i] {
			t.Fatalf("event %d is %q, want %q", i, got, want[i])
		}
	}
	if text := events[0].(driver.Upsert).Item.GetText(); !text.Plan || !text.Streaming {
		t.Errorf("plan item %v", text)
	}
	if tool := events[8].(driver.Upsert).Item.GetTool(); tool.Kind != nodev1.ToolKind_TOOL_KIND_TASK || tool.Title != "Review the diff" {
		t.Errorf("collab tool %v", tool)
	}
	if ctx := events[9].(driver.Context); ctx.UsedTokens != 1000 || ctx.WindowTokens != 272000 {
		t.Errorf("context %+v", ctx)
	}
	sel := events[10].(driver.Selection)
	if sel.Model != "gpt-5.5" || sel.Mode != "auto" || !*sel.Plan || sel.Options[optEffort] != "high" || sel.Options[optServiceTier] != "priority" {
		t.Errorf("settings selection %+v", sel)
	}
	if sel := events[11].(driver.Selection); sel.ResolvedModel != "gpt-6-sol" || sel.Model != "" {
		t.Errorf("reroute selection %+v", sel)
	}
	for i, wantText := range map[int]string{12: "Codex 把模型从 gpt-6.2-sol 换成了 gpt-6-sol", 13: "bad key\n\nline 3"} {
		n := events[i].(driver.Upsert).Item.GetNotice()
		if n.Level != nodev1.NoticeLevel_NOTICE_LEVEL_WARNING || n.Text != wantText {
			t.Errorf("notice %d %v", i, n)
		}
	}
	if end := events[len(events)-1].(driver.TurnEnded); end.Usage.InputTokens != 900 || end.Usage.OutputTokens != 100 {
		t.Errorf("turn usage %+v", end.Usage)
	}
}

func TestDecisions(t *testing.T) {
	p := newFakeProcess(silent)
	c := newConn(p, driver.Spec{})
	events := feed(t, c, `{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"th","turnId":"t1","itemId":"c1","command":"curl x.dev","startedAtMs":1,"availableDecisions":["accept","acceptForSession",{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["curl"]}},{"applyNetworkPolicyAmendment":{"network_policy_amendment":{"host":"x.dev","action":"deny"}}},"decline","cancel"]}}`)
	item := events[0].(driver.Upsert).Item
	type option struct {
		id, label string
		kind      nodev1.PromptOptionKind
	}
	want := []option{
		{"accept", "仅允许本次", nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE},
		{"acceptForSession", "本会话内总是允许", nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS},
		{`{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["curl"]}}`, "总是允许同类命令（curl …）", nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS},
		{`{"applyNetworkPolicyAmendment":{"network_policy_amendment":{"host":"x.dev","action":"deny"}}}`, "总是拒绝访问 x.dev", nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
		{"decline", "拒绝", nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
		{"cancel", "拒绝并停止", nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
	}
	opts := item.GetPrompt().Options
	if len(opts) != len(want) {
		t.Fatalf("options %v", opts)
	}
	for i, o := range opts {
		if (option{o.Id, o.Label, o.Kind}) != want[i] {
			t.Errorf("option %d is %v, want %v", i, o, want[i])
		}
	}
	if err := c.Answer(item, opts[2].Id, ""); err != nil {
		t.Fatal(err)
	}
	reply := p.sent[len(p.sent)-1]
	if string(reply.ID) != "7" || string(reply.Result) != `{"decision":{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["curl"]}}}` {
		t.Fatalf("reply %s %s", reply.ID, reply.Result)
	}
}

func TestUserInput(t *testing.T) {
	for _, tc := range []struct {
		option string
		want   string
	}{
		{optionAnswer, `{"answers":{"q1":{"answers":["A"]},"q2":{"answers":["自由回答"]}}}`},
		{optionDecline, `{"answers":{}}`},
	} {
		p := newFakeProcess(silent)
		c := newConn(p, driver.Spec{})
		events := feed(t, c, `{"id":"r1","method":"item/tool/requestUserInput","params":{"threadId":"th","turnId":"t1","itemId":"i1","isBlocking":true,"questions":[{"id":"q1","header":"方案","question":"用哪个？","options":[{"label":"A","description":"简单"},{"label":"B","description":"快"}]},{"id":"q2","header":"名字","question":"叫什么？","options":null}]}}`)
		item := events[0].(driver.Upsert).Item
		prompt := item.GetPrompt()
		if prompt.Kind != nodev1.PromptKind_PROMPT_KIND_QUESTION || len(prompt.Questions) != 2 || prompt.Questions[0].Choices[1].Label != "B" || prompt.Questions[0].Header != "方案" {
			t.Fatalf("prompt %v", prompt)
		}
		prompt.Questions[0].Answer, prompt.Questions[1].Answer = []string{"A"}, []string{"自由回答"}
		if err := c.Answer(item, tc.option, ""); err != nil {
			t.Fatal(err)
		}
		reply := p.sent[len(p.sent)-1]
		if string(reply.ID) != `"r1"` || string(reply.Result) != tc.want {
			t.Errorf("%s: reply %s %s", tc.option, reply.ID, reply.Result)
		}
	}
}

// thread answers the handshake as app-server does.
func thread(method string, params json.RawMessage) any {
	switch method {
	case "initialize":
		return map[string]any{"userAgent": "test"}
	case "config/read":
		return map[string]any{"config": map[string]any{"model_reasoning_summary": "concise"}}
	case "thread/start":
		return map[string]any{"thread": map[string]any{"id": "th"}, "model": "gpt-6.2-sol", "reasoningEffort": "low", "serviceTier": nil}
	case "thread/settings/update", "turn/start":
		return map[string]any{}
	}
	return nil
}

func TestHandshake(t *testing.T) {
	p := newFakeProcess(thread)
	c := start(p, driver.Spec{Cwd: "/w", Settings: driver.Settings{Mode: "auto", Options: map[string]string{optServiceTier: standardTier}}})
	if h := (<-c.events).(driver.Handle); h.Value != "th" {
		t.Fatalf("handle %v", h)
	}
	sel := (<-c.events).(driver.Selection)
	if sel.Model != "gpt-6.2-sol" || sel.ResolvedModel != "gpt-6.2-sol" || sel.Options[optEffort] != "low" || len(sel.Options) != 1 {
		t.Fatalf("selection %+v", sel)
	}
	init := p.request(t, "initialize")
	if !strings.Contains(string(init.Params), `"capabilities":{"experimentalApi":true,"optOutNotificationMethods":["turn/diff/updated"]}`) {
		t.Errorf("initialize %s", init.Params)
	}
	if start := p.request(t, "thread/start"); string(start.Params) != `{"cwd":"/w","approvalPolicy":"on-request","approvalsReviewer":"auto_review","sandbox":"workspace-write"}` {
		t.Errorf("thread/start %s", start.Params)
	}

	next := driver.Settings{Model: "gpt-5.5", Mode: "full-access", Plan: true, Options: map[string]string{optEffort: "high", optServiceTier: "priority"}}
	if err := <-c.Apply(next); err != nil {
		t.Fatal(err)
	}
	want := `{"threadId":"th","model":"gpt-5.5","effort":"high","serviceTier":"priority","approvalPolicy":{"granular":{"mcp_elicitations":true,"request_permissions":false,"rules":false,"sandbox_approval":false,"skill_approval":false}},"approvalsReviewer":"user","sandboxPolicy":{"type":"dangerFullAccess"},"collaborationMode":{"mode":"plan","settings":{"model":"gpt-5.5","reasoning_effort":"high"}}}`
	if update := p.request(t, "thread/settings/update"); string(update.Params) != want {
		t.Errorf("thread/settings/update %s", update.Params)
	}

	c.Send(driver.Input{Text: "hi"})
	c.Close()
	for range c.events {
	}
	turn := p.request(t, "turn/start")
	if !strings.Contains(string(turn.Params), `"summary":"concise","serviceTier":"priority"`) || !strings.Contains(string(turn.Params), `"collaborationMode":{"mode":"plan"`) {
		t.Errorf("turn/start %s", turn.Params)
	}
}

// Settings Codex refuses do not ride on the turns after.
func TestApplyRefused(t *testing.T) {
	p := newFakeProcess(func(method string, params json.RawMessage) any {
		if method == "thread/settings/update" {
			return &rpc.Error{Code: -32602, Message: "unsupported effort"}
		}
		return thread(method, params)
	})
	spec := driver.Spec{Settings: driver.Settings{Mode: "default", Options: map[string]string{optEffort: "low"}}}
	c := start(p, spec)
	<-c.events // the handle
	<-c.events // the selection
	next := driver.Settings{Mode: "full-access", Options: map[string]string{optEffort: "ultra"}}
	if err := <-c.Apply(next); err == nil || !strings.Contains(err.Error(), "unsupported effort") {
		t.Fatalf("apply %v", err)
	}
	c.Send(driver.Input{Text: "hi"})
	c.Close()
	for range c.events {
	}
	if turn := p.request(t, "turn/start"); !strings.Contains(string(turn.Params), `"effort":"low"`) {
		t.Errorf("turn/start %s", turn.Params)
	}
}

func TestApplyBeforeHandshake(t *testing.T) {
	p := newFakeProcess(silent)
	c := start(p, driver.Spec{})
	if err := <-c.Apply(driver.Settings{Mode: "read-only"}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	for range c.events {
	}
	if c.settings.Mode != "read-only" || len(p.sent) != 1 {
		t.Fatalf("settings %+v, sent %v", c.settings, p.sent)
	}
}

func TestHandshakeTimeout(t *testing.T) {
	defer func(d time.Duration) { handshakeTimeout = d }(handshakeTimeout)
	handshakeTimeout = 50 * time.Millisecond
	c := start(newFakeProcess(silent), driver.Spec{})
	for range c.events {
	}
	if err := c.Err(); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "initialize") {
		t.Fatalf("err %v", err)
	}
}

func TestInterruptBeforeHandshake(t *testing.T) {
	p := newFakeProcess(silent)
	c := start(p, driver.Spec{})
	if err := c.Interrupt(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	default:
		t.Fatal("process still running")
	}
	for range c.events {
	}
	if c.Err() == nil {
		t.Fatal("no error after the handshake was cut off")
	}
}

func TestSendWithAttachmentsAndMcpElicitation(t *testing.T) {
	dir := t.TempDir()
	imgPath := dir + "/shot.png"
	docPath := dir + "/data.csv"
	os.WriteFile(imgPath, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o644)
	os.WriteFile(docPath, []byte("a,b\n1,2\n"), 0o644)

	p := newFakeProcess(thread)
	c := start(p, driver.Spec{Settings: driver.Settings{Model: "gpt-5", Mode: "default"}})
	<-c.events // handle
	<-c.events // selection

	c.Send(driver.Input{
		Text: "分析一下",
		Attachments: []driver.Attachment{
			{ID: "i1", Name: "shot.png", MimeType: "image/png", Size: 16, Path: imgPath},
			{ID: "i2", Name: "data.csv", MimeType: "text/csv", Size: 8, Path: docPath},
		},
	})
	// Wait until turn/start is recorded.
	turn := p.awaitRequest(t, 0, "turn/start")
	if !strings.Contains(string(turn.Params), `"type":"localImage"`) || !strings.Contains(string(turn.Params), docPath) {
		t.Errorf("turn/start %s", turn.Params)
	}

	// MCP form elicitation arrives as a question prompt and replies with action: accept.
	elicit := `{"id":99,"method":"mcpServer/elicitation/request","params":{"threadId":"th","turnId":"t1","mode":"form","message":"Pick env","requestedSchema":{"type":"object","properties":{"env":{"type":"string","title":"Env","enum":["dev","prod"]}},"required":["env"]}}}`
	if err := c.handle([]byte(elicit)); err != nil {
		t.Fatal(err)
	}
	var promptItem *nodev1.Item
	for ev := range c.events {
		if u, ok := ev.(driver.Upsert); ok && u.Item.GetPrompt() != nil {
			promptItem = u.Item
			break
		}
	}
	promptItem.GetPrompt().Questions[0].Answer = []string{"prod"}
	if err := c.Answer(promptItem, "allow", ""); err != nil {
		t.Fatal(err)
	}
	c.Close()
	for range c.events {
	}
	if !strings.Contains(string(p.sent[len(p.sent)-1].Result), `"action":"accept"`) {
		t.Errorf("elicitation reply %+v", p.sent[len(p.sent)-1])
	}
}

func TestCodexProtocolHardening(t *testing.T) {
	p := newFakeProcess(silent)
	c := newConn(p, driver.Spec{})
	defer func() {
		p.Close()
		c.emitters.Wait()
	}()
	lastReply := func(id string) string {
		t.Helper()
		p.mu.Lock()
		defer p.mu.Unlock()
		for i := len(p.sent) - 1; i >= 0; i-- {
			if string(p.sent[i].ID) == id && len(p.sent[i].Result) > 0 {
				return string(p.sent[i].Result)
			}
		}
		t.Fatalf("no reply for id %s", id)
		return ""
	}

	// 1. Multi-step turn sums cumulative totals delta instead of only last call.
	c.threadID = "th"
	close(c.ready)
	events := feed(t, c,
		`{"method":"turn/started","params":{"threadId":"th","turn":{"id":"t1","status":"inProgress"}}}`,
		`{"method":"thread/tokenUsage/updated","params":{"turnId":"t1","tokenUsage":{"last":{"totalTokens":500,"inputTokens":400,"cachedInputTokens":100,"cacheWriteInputTokens":50,"outputTokens":100},"total":{"totalTokens":500,"inputTokens":400,"cachedInputTokens":100,"cacheWriteInputTokens":50,"outputTokens":100},"modelContextWindow":200000}}}`,
		`{"method":"thread/tokenUsage/updated","params":{"turnId":"t1","tokenUsage":{"last":{"totalTokens":600,"inputTokens":500,"cachedInputTokens":300,"cacheWriteInputTokens":25,"outputTokens":100},"total":{"totalTokens":1100,"inputTokens":900,"cachedInputTokens":400,"cacheWriteInputTokens":75,"outputTokens":200},"modelContextWindow":200000}}}`,
		`{"method":"turn/completed","params":{"threadId":"th","turn":{"id":"t1","items":[],"status":"completed"}}}`,
	)
	end := events[len(events)-1].(driver.TurnEnded)
	if end.Usage.InputTokens != 900 || end.Usage.OutputTokens != 200 || end.Usage.CacheReadTokens != 400 || end.Usage.CacheWriteTokens != 75 {
		t.Fatalf("multi-step usage = %+v", end.Usage)
	}

	// 2. MCP tool-call elicitation (empty schema) renders approval card instead of auto-declining.
	events = feed(t, c, `{"id":51,"method":"mcpServer/elicitation/request","params":{"threadId":"th","mode":"form","serverName":"github","message":"Allow creating issue?","_meta":{"codex_approval_kind":"mcp_tool_call"}}}`)
	if len(events) != 1 || events[0].(driver.Upsert).Item.GetPrompt().GetKind() != nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL {
		t.Fatalf("mcp approval events = %#v", events)
	}
	if err := c.Answer(events[0].(driver.Upsert).Item, "acceptForSession", ""); err != nil {
		t.Fatal(err)
	}
	if got := lastReply("51"); !strings.Contains(got, `"action":"accept"`) || !strings.Contains(got, `"persist":"session"`) {
		t.Fatalf("mcp approval reply = %s", got)
	}

	// 3. Unsupported URL elicitation responds with action: cancel (not decline).
	feed(t, c, `{"id":52,"method":"mcpServer/elicitation/request","params":{"threadId":"th","mode":"url","message":"Sign in","url":"https://example.com"}}`)
	if got := lastReply("52"); !strings.Contains(got, `"action":"cancel"`) {
		t.Fatalf("url elicitation reply = %s", got)
	}

	// 4. item/permissions/requestApproval renders approval prompt and returns scope.
	events = feed(t, c, `{"id":53,"method":"item/permissions/requestApproval","params":{"itemId":"p1","reason":"Read SSH config","permissions":{"fs":["~/.ssh"]}}}`)
	if len(events) != 1 || events[0].(driver.Upsert).Item.GetPrompt().GetKind() != nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL {
		t.Fatalf("permissions approval = %#v", events)
	}
	if err := c.Answer(events[0].(driver.Upsert).Item, "acceptForSession", ""); err != nil {
		t.Fatal(err)
	}
	if got := lastReply("53"); !strings.Contains(got, `"scope":"session"`) {
		t.Fatalf("permissions reply = %s", got)
	}

	// 5. Subagent serverRequest/resolved clears pending approval even when threadId != main thread.
	events = feed(t, c,
		`{"id":54,"method":"item/commandExecution/requestApproval","params":{"threadId":"sub-th","itemId":"c9","command":"ls"}}`,
		`{"method":"serverRequest/resolved","params":{"threadId":"sub-th","requestId":54}}`,
	)
	if len(events) != 2 || events[1].(driver.Upsert).Item.GetPrompt().GetState() != nodev1.PromptState_PROMPT_STATE_CANCELED {
		t.Fatalf("subagent resolved = %#v", events)
	}

	// 5b. item/completed with failed status settles still-pending approval as CANCELED.
	events = feed(t, c,
		`{"id":55,"method":"item/commandExecution/requestApproval","params":{"itemId":"c10","command":"false"}}`,
		`{"method":"item/completed","params":{"item":{"id":"c10","type":"commandExecution","command":"false","status":"failed","exitCode":1}}}`,
	)
	if len(events) != 3 || events[2].(driver.Upsert).Item.GetPrompt().GetState() != nodev1.PromptState_PROMPT_STATE_CANCELED {
		t.Fatalf("failed item/completed settlement = %#v", events)
	}

	// 6. fileChange add converts raw content to unified diff; mcpToolCall null result stays empty.
	fc := renderItem(&threadItem{Type: "fileChange", ID: "f1", Status: "completed", Changes: []struct {
		Path string `json:"path"`
		Diff string `json:"diff"`
		Kind struct {
			Type     string `json:"type"`
			MovePath string `json:"move_path"`
		} `json:"kind"`
	}{{Path: "new.txt", Diff: "hello\n", Kind: struct {
		Type     string `json:"type"`
		MovePath string `json:"move_path"`
	}{Type: "add"}}}}, true)
	if !strings.Contains(fc.GetTool().GetFileChanges().GetChanges()[0].UnifiedDiff, "+hello") {
		t.Fatalf("fileChange add diff = %q", fc.GetTool().GetFileChanges().GetChanges()[0].UnifiedDiff)
	}
	mcpNull := renderItem(&threadItem{Type: "mcpToolCall", ID: "m1", Server: "s", Tool: "t", Status: "inProgress", Result: json.RawMessage("null")}, false)
	if mcpNull.GetTool().Output != "" {
		t.Fatalf("mcp null output = %q", mcpNull.GetTool().Output)
	}
}

func TestNodeMCPSession(t *testing.T) {

	p := newFakeProcess(thread)
	r := &driver.Remote{Target: "node:box", Dir: "/remote", Tools: []string{"tether-node", "mcp-target", "--target", "node:box"}}
	c := start(p, driver.Spec{Cwd: "/scratch", Remote: r})
	defer c.Close()
	<-c.events
	<-c.events
	var params threadStartParams
	if err := json.Unmarshal(p.request(t, "thread/start").Params, &params); err != nil {
		t.Fatal(err)
	}
	_, turn := c.turnRequest(driver.Input{Text: "/review"}, driver.Settings{})
	if got, ok := turn.(turnStartParams); !ok || got.Environments == nil || len(got.Environments) != 0 {
		t.Fatalf("unsafe remote turn %+v", turn)
	}
	if params.Environments == nil || len(params.Environments) != 0 || params.Sandbox != "read-only" || params.Config["mcp_servers"] == nil || !strings.Contains(params.DeveloperInstructions, "/remote") {
		t.Fatalf("config %+v", params)
	}
	if c.sandbox(map[string]any{"type": "dangerFullAccess"})["type"] != "readOnly" {
		t.Fatal("remote session widened local permissions")
	}
}
