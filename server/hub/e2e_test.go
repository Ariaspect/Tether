package hub_test

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub"
	"github.com/kheesu/tether/server/hub/nodes"
	"github.com/kheesu/tether/server/node"
)

// testHub runs a hub whose local node uses a throwaway state directory and a
// fake claude CLI, served over HTTP/1.1 like a browser sees it.
type testHub struct {
	url     string
	dataDir string
	// cfg is what the hub runs with; restart runs it again.
	cfg hub.Config
	// token signs in the device startHub paired.
	token  string
	admin  hubv1connect.DeviceServiceClient
	events <-chan *hubv1.Event
	ctx    context.Context
	// stop closes the hub before the test ends, as if it crashed: the node
	// daemon is a process of its own and keeps running.
	stop func()
	// local is the id of the node on the hub's machine.
	local string
}

// client calls the hub API under path as the paired device.
func (th *testHub) client(path string) *connect.Client { return client(th.url+path, th.token) }

// exe ends the name of a program's file: ".exe" on Windows.
var exe = map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]

// tools builds the node program and the fake claude CLI into a directory
// that it puts first on PATH, and returns the directory.
func tools(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	build(t, filepath.Join(bin, "tether-node"+exe), "../cmd/tether-node")
	build(t, filepath.Join(bin, "claude"+exe), "./testdata/fakeclaude")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func startHub(t *testing.T, bin string, cfg hub.Config) *testHub {
	t.Helper()
	local := node.Layout{Root: t.TempDir()}
	t.Cleanup(func() { stopDaemon(t, local) })
	cfg.DataDir = t.TempDir()
	cfg.Local = nodes.LocalDialer{Bin: filepath.Join(bin, "tether-node"+exe), Root: local.Root}
	th := runHub(t, cfg)
	_, signIn := pairDevice(t, th, "test runner")
	th.token = signIn.Token
	th.events = watch(t, th.ctx, hubv1connect.NewEventServiceClient(th.client("")), &hubv1.WatchRequest{})
	res, err := hubv1connect.NewNodeServiceClient(th.client("")).ListNodes(th.ctx, &hubv1.ListNodesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range res.Nodes {
		if n.EntryHost {
			th.local = strings.TrimPrefix(n.Name, "nodes/")
		}
	}
	return th
}

// runHub serves a hub on cfg until the test ends or the hub is stopped.
func runHub(t *testing.T, cfg hub.Config) *testHub {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	h, err := hub.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h.Handler())
	if cfg.Origin != "" {
		// An entry serves at the origin the roster lists, after a restart
		// too.
		ln, err := net.Listen("tcp", strings.TrimPrefix(cfg.Origin, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		srv.Listener.Close()
		srv.Listener = ln
	}
	srv.Start()
	adminLn, err := h.ListenAdmin()
	if err != nil {
		t.Fatal(err)
	}
	adminSrv := &http.Server{Handler: h.AdminHandler()}
	go adminSrv.Serve(adminLn)
	// cancel ends the event streams before the servers close, and the hub
	// closes last.
	stop := sync.OnceFunc(func() {
		cancel()
		adminSrv.Close()
		srv.Close()
		h.Close()
	})
	t.Cleanup(stop)
	return &testHub{
		url:     srv.URL,
		dataDir: cfg.DataDir,
		cfg:     cfg,
		admin:   adminClient(hub.AdminSocket(cfg.DataDir)),
		ctx:     ctx,
		stop:    stop,
	}
}

// restart stops the hub and serves another on its data and local node, as
// when the hub's machine restarts it. The device stays signed in and watches
// the new hub from scratch.
func (th *testHub) restart(t *testing.T) *testHub {
	t.Helper()
	th.stop()
	again := runHub(t, th.cfg)
	again.token, again.local = th.token, th.local
	again.events = watch(t, again.ctx, hubv1connect.NewEventServiceClient(again.client("")), &hubv1.WatchRequest{})
	return again
}

// TestSessionThroughHub drives a session the way the web client does: JSON
// over HTTP/1.1 to the hub, proxied to a real node daemon running a fake
// claude CLI.
func TestSessionThroughHub(t *testing.T) {
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))

	sessions := nodev1connect.NewSessionServiceClient(th.client("/nodes/" + th.local))
	name := createSession(t, th, th.local, "please run it")

	var promptID string
	waitFor(t, th.events, "pending prompt", func(ev *hubv1.Event) bool {
		for _, it := range ev.GetNodeEvent().GetEvent().GetItems().GetUpsert() {
			if it.GetPrompt().GetState() == nodev1.PromptState_PROMPT_STATE_PENDING {
				promptID = it.Id
				return true
			}
		}
		return false
	})
	if _, err := sessions.AnswerPrompt(th.ctx, &nodev1.AnswerPromptRequest{Session: name, Item: promptID, Option: "allow"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "idle session", sessionIdle(name))

	view, err := sessions.GetSessionView(th.ctx, &nodev1.GetSessionViewRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	var user, text, tool, prompt *nodev1.Item
	for _, it := range view.Items {
		switch {
		case it.GetUser() != nil:
			user = it
		case it.GetText() != nil:
			text = it
		case it.GetTool() != nil:
			tool = it
		case it.GetPrompt() != nil:
			prompt = it
		}
	}
	if user.GetUser().Text != "please run it" {
		t.Errorf("user item %v", user)
	}
	if text.GetText().Text != "echo: please run it" || text.GetText().Streaming {
		t.Errorf("text item %v", text)
	}
	if tool.GetTool().Status != nodev1.ToolStatus_TOOL_STATUS_COMPLETED || tool.GetTool().Output != "hi" {
		t.Errorf("tool item %v", tool)
	}
	if prompt.GetPrompt().State != nodev1.PromptState_PROMPT_STATE_ANSWERED || prompt.GetPrompt().AnswerOption != "allow" {
		t.Errorf("prompt item %v", prompt)
	}
	if view.Session.Title != "please run it" || view.Session.Attention {
		t.Errorf("session %v", view.Session)
	}

	// A second turn reuses the running agent process.
	if _, err := sessions.SendMessage(th.ctx, &nodev1.SendMessageRequest{Session: name, Text: "again"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "second turn text", itemText("echo: again"))
}

// createSession opens a workspace on the node and starts a session in it.
func createSession(t *testing.T, th *testHub, nodeID, text string) string {
	t.Helper()
	api := th.client("/nodes/" + nodeID)
	ws, err := nodev1connect.NewWorkspaceServiceClient(api).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := nodev1connect.NewSessionServiceClient(api).CreateSession(th.ctx, &nodev1.CreateSessionRequest{
		Workspace: ws.Workspace.Name, Agent: "claude", Text: text,
	})
	if err != nil {
		t.Fatal(err)
	}
	return created.Session.Name
}

func nodeOnline(name string) func(*hubv1.Event) bool {
	return func(ev *hubv1.Event) bool {
		n := ev.GetNode().GetNode()
		return n.GetName() == name && n.GetState() == hubv1.NodeState_NODE_STATE_ONLINE
	}
}

// nodeHello matches the hello the node's events start with: from then on the
// watch has every event of the node.
func nodeHello(name string) func(*hubv1.Event) bool {
	return func(ev *hubv1.Event) bool {
		return ev.GetNodeEvent().GetNode() == name && ev.GetNodeEvent().GetEvent().GetHello() != nil
	}
}

func sessionIdle(name string) func(*hubv1.Event) bool {
	return func(ev *hubv1.Event) bool {
		s := ev.GetNodeEvent().GetEvent().GetSession().GetSession()
		return s.GetName() == name && s.GetState() == nodev1.SessionState_SESSION_STATE_IDLE
	}
}

// turnEnded matches the TurnEnd item closing a turn of the session. The
// session's creation is IDLE too, so a test waiting for a turn waits for this,
// then for sessionIdle.
func turnEnded(name string) func(*hubv1.Event) bool {
	return func(ev *hubv1.Event) bool {
		items := ev.GetNodeEvent().GetEvent().GetItems()
		return items.GetSession() == name && slices.ContainsFunc(items.GetUpsert(), func(it *nodev1.Item) bool { return it.GetTurnEnd() != nil })
	}
}

func itemText(text string) func(*hubv1.Event) bool {
	return func(ev *hubv1.Event) bool {
		for _, it := range ev.GetNodeEvent().GetEvent().GetItems().GetUpsert() {
			if it.GetText().GetText() == text {
				return true
			}
		}
		return false
	}
}

// client speaks JSON, as the web client does, signed in with token unless
// it is empty.
func client(baseURL, token string) *connect.Client {
	return connect.NewClient(connecthttp.NewTransport(&http.Client{Transport: bearer(token)}, baseURL,
		connecthttp.WithCodecs(connectproto.NewJSONCodec(), connectproto.NewBinaryCodec())))
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

func watch(t *testing.T, ctx context.Context, c hubv1connect.EventServiceClient, req *hubv1.WatchRequest) <-chan *hubv1.Event {
	stream, err := c.Watch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan *hubv1.Event, 4096)
	go func() {
		defer close(events)
		for {
			msg, err := stream.Receive()
			if err != nil {
				return
			}
			events <- msg.Event
		}
	}()
	return events
}

func waitFor(t *testing.T, events <-chan *hubv1.Event, what string, match func(*hubv1.Event) bool) *hubv1.Event {
	t.Helper()
	for ev := range events {
		if match(ev) {
			return ev
		}
	}
	t.Fatalf("event stream ended before %s", what)
	return nil
}

func build(t *testing.T, out, pkg string, flags ...string) {
	t.Helper()
	cmd := exec.Command("go", append(append([]string{"build"}, flags...), "-o", out, pkg)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("build %s: %v", pkg, err)
	}
}

// TestQuestionThroughHub answers Claude's AskUserQuestion: two questions,
// one with several choices, carried to the CLI as the tool's answers.
func TestQuestionThroughHub(t *testing.T) {
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	sessions := nodev1connect.NewSessionServiceClient(th.client("/nodes/" + th.local))
	name := createSession(t, th, th.local, "ask me")

	var prompt *nodev1.Item
	waitFor(t, th.events, "pending question", func(ev *hubv1.Event) bool {
		for _, it := range ev.GetNodeEvent().GetEvent().GetItems().GetUpsert() {
			if p := it.GetPrompt(); p.GetKind() == nodev1.PromptKind_PROMPT_KIND_QUESTION && p.GetState() == nodev1.PromptState_PROMPT_STATE_PENDING {
				prompt = it
				return true
			}
		}
		return false
	})
	questions := prompt.GetPrompt().Questions
	if len(questions) != 2 || questions[0].Header != "Color" || len(questions[0].Choices) != 2 || !questions[1].MultiSelect {
		t.Fatalf("questions %v", questions)
	}
	_, err := sessions.AnswerPrompt(th.ctx, &nodev1.AnswerPromptRequest{Session: name, Item: prompt.Id, Option: "allow", Answers: []*nodev1.QuestionAnswer{{Answer: []string{"Blue"}}}})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("one answer for two questions: %v", err)
	}
	_, err = sessions.AnswerPrompt(th.ctx, &nodev1.AnswerPromptRequest{Session: name, Item: prompt.Id, Option: "allow", Answers: []*nodev1.QuestionAnswer{
		{Answer: []string{"Blue"}}, {Answer: []string{"S", "L"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "answers reach the CLI", itemText(`answers: {"Which color?":"Blue","Which sizes?":"S, L"}`))
	view, err := sessions.GetSessionView(th.ctx, &nodev1.GetSessionViewRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range view.Items {
		if it.Id == prompt.Id {
			p := it.GetPrompt()
			if p.State != nodev1.PromptState_PROMPT_STATE_ANSWERED || len(p.Questions[1].Answer) != 2 {
				t.Errorf("answered prompt %v", p)
			}
		}
	}
}

// claudeAgent returns the local node's claude once its catalog is probed:
// the fake CLI offers three models.
func claudeAgent(t *testing.T, th *testHub) *nodev1.Agent {
	t.Helper()
	find := func(list []*nodev1.Agent) *nodev1.Agent {
		for _, a := range list {
			if a.Id == "claude" && len(a.Models) == 3 {
				return a
			}
		}
		return nil
	}
	res, err := nodev1connect.NewAgentServiceClient(th.client("/nodes/"+th.local)).ListAgents(th.ctx, &nodev1.ListAgentsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if a := find(res.Agents); a != nil {
		return a
	}
	ev := waitFor(t, th.events, "claude's catalog", func(ev *hubv1.Event) bool {
		return find(ev.GetNodeEvent().GetEvent().GetAgents().GetAgents()) != nil
	})
	return find(ev.GetNodeEvent().GetEvent().GetAgents().GetAgents())
}

// TestAgentCatalogThroughHub lists the models the fake claude CLI reports
// in its initialize response.
func TestAgentCatalogThroughHub(t *testing.T) {
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	a := claudeAgent(t, th)
	var models []string
	for _, m := range a.Models {
		models = append(models, m.Id)
	}
	if want := []string{"default", "claude-opus-5-5[1m]", "claude-haiku-4-5-20251001"}; !slices.Equal(models, want) {
		t.Errorf("models %v, want %v", models, want)
	}
	if a.CatalogTime == nil {
		t.Error("no catalog time")
	}
}

// TestSessionSettingsThroughHub starts a session with a model, options and
// plan, then changes an option while the agent runs, and checks what reached
// the CLI.
func TestSessionSettingsThroughHub(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "fakeclaude.jsonl")
	t.Setenv("FAKECLAUDE_LOG", logPath)
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	claudeAgent(t, th)

	api := th.client("/nodes/" + th.local)
	ws, err := nodev1connect.NewWorkspaceServiceClient(api).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sessions := nodev1connect.NewSessionServiceClient(api)
	created, err := sessions.CreateSession(th.ctx, &nodev1.CreateSessionRequest{
		Workspace: ws.Workspace.Name,
		Agent:     "claude",
		Model:     "claude-opus-5-5[1m]",
		Options:   map[string]string{"effort": "high", "fast": "true"},
		Plan:      true,
		Text:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	name := created.Session.Name
	waitFor(t, th.events, "turn end", turnEnded(name))
	waitFor(t, th.events, "idle session", sessionIdle(name))

	argv, _ := fakeLog(t, logPath)
	for flag, value := range map[string]string{
		"--model":           "claude-opus-5-5[1m]",
		"--effort":          "high",
		"--settings":        `{"fastMode":true}`,
		"--permission-mode": "plan",
	} {
		if i := slices.Index(argv, flag); i < 0 || i+1 == len(argv) || argv[i+1] != value {
			t.Errorf("argv %v lacks %s %s", argv, flag, value)
		}
	}

	if _, err := sessions.UpdateSession(th.ctx, &nodev1.UpdateSessionRequest{Name: name, Options: map[string]string{"effort": "max"}}); err != nil {
		t.Fatal(err)
	}
	_, requests := fakeLog(t, logPath)
	want := map[string]any{"effortLevel": "max", "fastMode": true, "ultracode": false}
	if !slices.ContainsFunc(requests, func(r map[string]any) bool {
		settings, _ := r["settings"].(map[string]any)
		return r["subtype"] == "apply_flag_settings" && maps.Equal(settings, want)
	}) {
		t.Errorf("no apply_flag_settings %v in %v", want, requests)
	}
}

func TestProxyBlocksHubOnlyNodeRPCs(t *testing.T) {
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))

	for _, procedure := range []string{
		nodev1connect.SystemServiceShutdownProcedure,
		nodev1connect.TargetServiceExecProcedure, nodev1connect.TargetServiceFilesProcedure, "/tether.node.v1.TargetService/Future",
		nodev1connect.SystemServiceOpenControlBridgeProcedure,
		nodev1connect.SystemServiceSyncRosterProcedure,
	} {
		req, err := http.NewRequestWithContext(th.ctx, http.MethodPost, th.url+"/nodes/"+th.local+procedure, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+th.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: status = %d, want 403", procedure, resp.StatusCode)
		}
	}

	// Node must remain online and answer regular RPCs.
	if _, err := nodev1connect.NewSystemServiceClient(th.client("/nodes/"+th.local)).GetInfo(th.ctx, &nodev1.GetInfoRequest{}); err != nil {
		t.Fatalf("node GetInfo after blocked Shutdown: %v", err)
	}
}

func TestHubNoLocalNode(t *testing.T) {
	th := runHub(t, hub.Config{DataDir: t.TempDir(), NoLocalNode: true})
	_, signIn := pairDevice(t, th, "test runner")
	th.token = signIn.Token
	res, err := hubv1connect.NewNodeServiceClient(th.client("")).ListNodes(th.ctx, &hubv1.ListNodesRequest{})
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(res.Nodes) != 0 {
		t.Fatalf("ListNodes with NoLocalNode = %v, want empty", res.Nodes)
	}
}

// fakeLog reads what the fake claude CLI logged: the argv of the session's
// process, which runs with --permission-mode unlike the catalog probe, and
// the requests of every control_request it got.
func fakeLog(t *testing.T, path string) (argv []string, requests []map[string]any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		var entry struct {
			Argv    []string       `json:"argv"`
			Type    string         `json:"type"`
			Request map[string]any `json:"request"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		switch {
		case slices.Contains(entry.Argv, "--permission-mode") && !slices.Contains(entry.Argv, "--no-session-persistence"):
			argv = entry.Argv
		case entry.Type == "control_request":
			requests = append(requests, entry.Request)
		}
	}
	return argv, requests
}
