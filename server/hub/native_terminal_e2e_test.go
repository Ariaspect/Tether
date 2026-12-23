package hub_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub"
)

func TestAgyHistoryTerminal(t *testing.T) {
	bin := tools(t)
	agy := filepath.Join(bin, "agy"+exe)
	build(t, agy, "./testdata/fakeacp")
	t.Setenv("PATH", bin)
	const handle = "01234567-89ab-cdef-0123-456789abcdef"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("FAKEACP_SESSION_ID", handle)
	log := filepath.Join(home, "acp.log")
	t.Setenv("FAKEACP_LOG", log)
	th := startHub(t, bin, hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	view := runSession(t, th, &nodev1.CreateSessionRequest{Agent: "antigravity", Text: "web prompt"})
	assertTurnEnd(t, view)
	api := th.client("/nodes/" + th.local)
	terminals := nodev1connect.NewTerminalServiceClient(api)
	sessions := nodev1connect.NewSessionServiceClient(api)
	req := &nodev1.CreateTerminalRequest{Workspace: view.Session.Workspace, Agent: "antigravity", Session: view.Session.Name}

	// Agy writes the transcript independently of the ACP process.
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", handle, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	web := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"%s","content":"<USER_REQUEST>web prompt</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"收到：web prompt"}
`, view.Items[0].CreateTime.AsTime().Format(time.RFC3339Nano), view.Items[len(view.Items)-1].CreateTime.AsTime().Format(time.RFC3339Nano))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cli := fmt.Sprintf(`{"step_index":2,"type":"USER_INPUT","status":"DONE","created_at":"%s","content":"<USER_REQUEST>terminal prompt</USER_REQUEST>"}
{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"terminal reply"}
`, now, now)
	if err := os.WriteFile(path, []byte(web), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		created, err := terminals.CreateTerminal(th.ctx, req)
		if err != nil || created.Terminal.NativeMode != "history" {
			t.Fatalf("open: %v, %v", created, err)
		}
		name := created.Terminal.Name
		renamed, err := terminals.UpdateTerminal(th.ctx, &nodev1.UpdateTerminalRequest{Name: name, Title: "Agy CLI"})
		if err != nil || renamed.Terminal.NativeMode != "history" {
			t.Fatalf("rename: %v, %v", renamed, err)
		}
		list, err := terminals.ListTerminals(th.ctx, &nodev1.ListTerminalsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, term := range list.Terminals {
			if term.Name == name && term.NativeMode == "history" && term.Session == req.Session {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing linked terminal: %v", list)
		}
		tc := attachAgentTerminal(t, th, name)
		tc.outputUntil("fake agy interactive --resume " + handle)
		if i == 0 {
			if err := os.WriteFile(path, []byte(web+cli), 0600); err != nil {
				t.Fatal(err)
			}
			waitFor(t, th.events, "terminal turn", itemText("terminal reply"))
		}
		tc.input("/exit\r")
		if exit := tc.outputUntilExit(); exit.ExitCode != 0 {
			t.Fatalf("exit: %v", exit)
		}
	}

	if _, err := sessions.SendMessage(th.ctx, &nodev1.SendMessageRequest{Session: req.Session, Text: "back on web"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "web follow-up", turnEnded(req.Session))
	waitFor(t, th.events, "idle session", sessionIdle(req.Session))
	after, err := sessions.GetSessionView(th.ctx, &nodev1.GetSessionViewRequest{Name: req.Session})
	if err != nil {
		t.Fatal(err)
	}
	assertTurnEnd(t, after)
	var users, answers []string
	for _, it := range after.Items {
		if u := it.GetUser(); u != nil {
			users = append(users, u.Text)
		}
		if text := it.GetText(); text != nil {
			answers = append(answers, text.Text)
		}
	}
	if len(users) != 3 || users[0] != "web prompt" || users[1] != "terminal prompt" || users[2] != "back on web" || len(answers) != 3 || answers[1] != "terminal reply" {
		t.Fatalf("unexpected history: users %q, answers %q", users, answers)
	}
	var resume struct {
		SessionID string `json:"sessionId"`
	}
	if !requestParams(t, log, "session/resume", &resume) || resume.SessionID != handle {
		t.Fatalf("ACP did not resume %q: %+v", handle, resume)
	}

	// Force a PTY launch error after the node reserves a history link.
	// Unix lets us replace the fixture while its ACP process is running.
	if runtime.GOOS != "windows" {
		if err := os.Rename(agy, agy+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(agy, []byte("invalid executable"), 0700); err != nil {
			t.Fatal(err)
		}
		_, launchErr := terminals.CreateTerminal(th.ctx, req)
		if err := os.Rename(agy+".saved", agy); err != nil {
			t.Fatal(err)
		}
		if launchErr == nil || connect.CodeOf(launchErr) != connect.CodeUnknown {
			t.Fatalf("expected PTY exec failure, got %v", launchErr)
		}
	}

	// A stale reservation would keep reporting history even after the transcript disappeared.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fallback, err := terminals.CreateTerminal(th.ctx, req)
	if err != nil || fallback.Terminal.NativeMode != "resume" {
		t.Fatalf("missing transcript: %v, %v", fallback, err)
	}
	tc := attachAgentTerminal(t, th, fallback.Terminal.Name)
	tc.outputUntil("fake agy interactive --resume " + handle)
	tc.input("/exit\r")
	if exit := tc.outputUntilExit(); exit.ExitCode != 0 {
		t.Fatalf("exit: %v", exit)
	}
}

func TestClaudeLiveTerminal(t *testing.T) {
	bridge := t.TempDir()
	t.Setenv("FAKECLAUDE_BRIDGE", bridge)
	log := filepath.Join(bridge, "claude.log")
	t.Setenv("FAKECLAUDE_LOG", log)
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	view := runSession(t, th, &nodev1.CreateSessionRequest{Agent: "claude", Text: "initial"})
	api := th.client("/nodes/" + th.local)
	terminals := nodev1connect.NewTerminalServiceClient(api)
	sessions := nodev1connect.NewSessionServiceClient(api)
	req := &nodev1.CreateTerminalRequest{Workspace: view.Session.Workspace, Agent: "claude", Session: view.Session.Name}
	setRemote := func(enabled bool) {
		t.Helper()
		if _, err := sessions.SetClaudeRemoteControl(th.ctx, &nodev1.SetClaudeRemoteControlRequest{Session: req.Session, Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
	}
	argv, _ := fakeLog(t, log)
	i := slices.Index(argv, "--session-id")
	if i < 0 || i+1 >= len(argv) {
		t.Fatalf("missing session id: %q", argv)
	}

	setRemote(true)
	waitFor(t, th.events, "active bridge", func(ev *hubv1.Event) bool {
		s := ev.GetNodeEvent().GetEvent().GetSession().GetSession()
		rc := s.GetClaudeRemoteControl()
		return s.GetName() == req.Session && rc.GetEnabled() && !rc.GetPending() && rc.GetSessionUrl() == "https://claude.ai/code/session_Fixture123"
	})
	created, err := terminals.CreateTerminal(th.ctx, req)
	if err != nil || created.Terminal.NativeMode != "live" || created.Terminal.Session != req.Session {
		t.Fatalf("live terminal: %v, %v", created, err)
	}
	tc := attachAgentTerminal(t, th, created.Terminal.Name)
	tc.outputUntil(`["--cloud","https://claude.ai/code/session_Fixture123"]`)

	tc.input("from native\r")
	waitFor(t, th.events, "native reply", itemText("echo: from native"))
	waitFor(t, th.events, "native turn idle", sessionIdle(req.Session))
	if _, err := sessions.SendMessage(th.ctx, &nodev1.SendMessageRequest{Session: req.Session, Text: "from web"}); err != nil {
		t.Fatal(err)
	}
	tc.outputUntil("from web => echo: from web")
	waitFor(t, th.events, "web turn end", turnEnded(req.Session))
	waitFor(t, th.events, "web turn idle", sessionIdle(req.Session))
	after, err := sessions.GetSessionView(th.ctx, &nodev1.GetSessionViewRequest{Name: req.Session})
	if err != nil {
		t.Fatal(err)
	}
	assertTurnEnd(t, after)
	var history []string
	for _, it := range after.Items {
		if u := it.GetUser(); u != nil {
			history = append(history, u.Text)
		}
		if a := it.GetText(); a != nil {
			history = append(history, a.Text)
		}
	}
	if !slices.Equal(history, []string{"initial", "echo: initial", "from native", "echo: from native", "from web", "echo: from web"}) {
		t.Fatalf("history: %q", history)
	}

	setRemote(false)
	waitFor(t, th.events, "removed live terminal", func(ev *hubv1.Event) bool {
		return ev.GetNodeEvent().GetEvent().GetTerminalRemoved().GetName() == created.Terminal.Name
	})
	resumed, err := terminals.CreateTerminal(th.ctx, req)
	if err != nil || resumed.Terminal.NativeMode != "resume" {
		t.Fatalf("resume terminal: %v, %v", resumed, err)
	}
	tc = attachAgentTerminal(t, th, resumed.Terminal.Name)
	tc.outputUntil(fmt.Sprintf(`["--resume",%q]`, argv[i+1]))
	if _, err := sessions.SetClaudeRemoteControl(th.ctx, &nodev1.SetClaudeRemoteControlRequest{Session: req.Session, Enabled: true}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("enable during resume: %v", err)
	}
	tc.input("/exit\r")
	tc.outputUntilExit()
}

// TestClaudeHistoryTerminal reconciles a turn typed in a resumed Claude Code
// terminal from the transcript the CLI writes.
func TestClaudeHistoryTerminal(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	log := filepath.Join(config, "claude.log")
	t.Setenv("FAKECLAUDE_LOG", log)
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	view := runSession(t, th, &nodev1.CreateSessionRequest{Agent: "claude", Text: "web prompt"})
	assertTurnEnd(t, view)
	argv, _ := fakeLog(t, log)
	i := slices.Index(argv, "--session-id")
	if i < 0 || i+1 >= len(argv) {
		t.Fatalf("missing session id: %q", argv)
	}
	handle := argv[i+1]
	api := th.client("/nodes/" + th.local)
	terminals := nodev1connect.NewTerminalServiceClient(api)
	sessions := nodev1connect.NewSessionServiceClient(api)
	req := &nodev1.CreateTerminalRequest{Workspace: view.Session.Workspace, Agent: "claude", Session: view.Session.Name}

	path := filepath.Join(config, "projects", "-work", handle+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ts := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	web := fmt.Sprintf(`{"type":"user","promptSource":"sdk","promptId":"p1","uuid":"u1","timestamp":%q,"message":{"role":"user","content":"web prompt"}}
{"type":"assistant","uuid":"a1","timestamp":%q,"message":{"id":"m1","content":[{"type":"text","text":"echo: web prompt"}],"stop_reason":"end_turn"}}
`, ts(view.Items[0].CreateTime.AsTime()), ts(view.Items[len(view.Items)-1].CreateTime.AsTime()))
	now := ts(time.Now())
	cli := fmt.Sprintf(`{"type":"user","promptSource":"typed","promptId":"p2","uuid":"u2","timestamp":%q,"message":{"role":"user","content":"terminal prompt"}}
{"type":"assistant","uuid":"a2","timestamp":%q,"message":{"id":"m2","content":[{"type":"text","text":"terminal reply"}],"stop_reason":"end_turn"}}
`, now, now)
	if err := os.WriteFile(path, []byte(web), 0600); err != nil {
		t.Fatal(err)
	}
	created, err := terminals.CreateTerminal(th.ctx, req)
	if err != nil || created.Terminal.NativeMode != "history" {
		t.Fatalf("open: %v, %v", created, err)
	}
	tc := attachAgentTerminal(t, th, created.Terminal.Name)
	tc.outputUntil("fake claude interactive")
	if err := os.WriteFile(path, []byte(web+cli), 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "terminal turn", itemText("terminal reply"))
	tc.input("/exit\r")
	if exit := tc.outputUntilExit(); exit.ExitCode != 0 {
		t.Fatalf("exit: %v", exit)
	}

	if _, err := sessions.SendMessage(th.ctx, &nodev1.SendMessageRequest{Session: req.Session, Text: "back on web"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "web follow-up", turnEnded(req.Session))
	waitFor(t, th.events, "idle session", sessionIdle(req.Session))
	after, err := sessions.GetSessionView(th.ctx, &nodev1.GetSessionViewRequest{Name: req.Session})
	if err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, it := range after.Items {
		if u := it.GetUser(); u != nil {
			users = append(users, u.Text)
		}
	}
	if !slices.Equal(users, []string{"web prompt", "terminal prompt", "back on web"}) {
		t.Fatalf("users: %q", users)
	}
	// The web turn after the terminal must resume the conversation the CLI extended.
	argv, _ = fakeLog(t, log)
	if j := slices.Index(argv, "--resume"); j < 0 || j+1 >= len(argv) || argv[j+1] != handle {
		t.Fatalf("web turn did not resume %q: %q", handle, argv)
	}
}
