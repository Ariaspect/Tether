package hub_test

import (
	"bytes"
	"context"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub"
)

// TestTerminalThroughHub runs a shell on the local node and drives it over
// the WebSocket the hub bridges to the node's AttachTerminal stream.
func TestTerminalThroughHub(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	api := th.client("/nodes/" + th.local)
	ws, err := nodev1connect.NewWorkspaceServiceClient(api).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	terminals := nodev1connect.NewTerminalServiceClient(api)
	created, err := terminals.CreateTerminal(th.ctx, &nodev1.CreateTerminalRequest{
		Workspace: ws.Workspace.Name, Size: &nodev1.TerminalSize{Cols: 80, Rows: 24},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Terminal.NativeMode != "" {
		t.Fatalf("plain shell has native mode %q", created.Terminal.NativeMode)
	}
	name := created.Terminal.Name
	wsURL := "ws" + strings.TrimPrefix(th.url, "http") + "/nodes/" + th.local + "/tether.node.v1.TerminalService/AttachTerminal"
	bearer := http.Header{"Authorization": {"Bearer " + th.token}}

	t.Run("signed out and cross-site sockets are refused", func(t *testing.T) {
		if _, res, err := websocket.Dial(th.ctx, wsURL, nil); err == nil || res.StatusCode != http.StatusUnauthorized {
			t.Errorf("without a token: %v", err)
		}
		header := bearer.Clone()
		header.Set("Origin", "https://evil.example")
		if _, res, err := websocket.Dial(th.ctx, wsURL, &websocket.DialOptions{HTTPHeader: header}); err == nil || res.StatusCode != http.StatusForbidden {
			t.Errorf("from another site: %v", err)
		}
	})

	t.Run("a terminal that is gone closes the socket for good", func(t *testing.T) {
		conn, _, err := websocket.Dial(th.ctx, wsURL, &websocket.DialOptions{HTTPHeader: bearer})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		tc := &terminalConn{t: t, ctx: th.ctx, conn: conn}
		tc.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Start{Start: &nodev1.AttachTerminalStart{Name: "terminals/gone"}}})
		if _, _, err := conn.Read(th.ctx); websocket.CloseStatus(err) != 4404 {
			t.Errorf("close status %d (%v), want 4404", websocket.CloseStatus(err), err)
		}
	})

	attach := func(size *nodev1.TerminalSize) (*terminalConn, []byte) {
		conn, _, err := websocket.Dial(th.ctx, wsURL, &websocket.DialOptions{HTTPHeader: bearer})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		tc := &terminalConn{t: t, ctx: th.ctx, conn: conn}
		tc.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Start{Start: &nodev1.AttachTerminalStart{Name: name, Size: size}}})
		first := tc.receive()
		if first.GetSnapshot() == nil && first.Kind == nil {
			t.Fatalf("first response %v", first)
		}
		return tc, first.GetSnapshot()
	}

	first, _ := attach(&nodev1.TerminalSize{Cols: 100, Rows: 30})
	first.input("echo tether-$((6*7))\n")
	first.outputUntil("tether-42")
	first.input("stty size\n")
	first.outputUntil("30 100")
	first.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Resize{Resize: &nodev1.TerminalSize{Cols: 120, Rows: 40}}})
	first.input("stty size\n")
	first.outputUntil("40 120")

	second, snapshot := attach(nil)
	if !bytes.Contains(snapshot, []byte("tether-42")) {
		t.Errorf("snapshot lacks earlier output:\n%q", snapshot)
	}

	second.input("exit 3\n")
	for _, tc := range []*terminalConn{first, second} {
		exited := tc.outputUntilExit()
		if exited.ExitCode != 3 {
			t.Errorf("exit code %d", exited.ExitCode)
		}
		if _, _, err := tc.conn.Read(th.ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Errorf("socket after exit: %v", err)
		}
	}
	waitFor(t, th.events, "exited terminal", func(ev *hubv1.Event) bool {
		term := ev.GetNodeEvent().GetEvent().GetTerminal().GetTerminal()
		return term.GetName() == name && term.GetState() == nodev1.TerminalState_TERMINAL_STATE_EXITED && term.GetExitCode() == 3
	})

	if _, err := terminals.KillTerminal(th.ctx, &nodev1.KillTerminalRequest{Name: name}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, th.events, "removed terminal", func(ev *hubv1.Event) bool {
		return ev.GetNodeEvent().GetEvent().GetTerminalRemoved().GetName() == name
	})
	list, err := terminals.ListTerminals(th.ctx, &nodev1.ListTerminalsRequest{})
	if err != nil || len(list.Terminals) != 0 {
		t.Errorf("terminals after kill: %v %v", list, err)
	}
}

type terminalConn struct {
	t      *testing.T
	ctx    context.Context
	conn   *websocket.Conn
	output []byte
}

func (c *terminalConn) send(req *nodev1.AttachTerminalRequest) {
	c.t.Helper()
	data, err := proto.Marshal(req)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.conn.Write(c.ctx, websocket.MessageBinary, data); err != nil {
		c.t.Fatal(err)
	}
}

func (c *terminalConn) input(s string) {
	c.t.Helper()
	c.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Input{Input: []byte(s)}})
}

func (c *terminalConn) receive() *nodev1.AttachTerminalResponse {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	typ, data, err := c.conn.Read(ctx)
	if err != nil {
		c.t.Fatalf("read: %v\noutput so far:\n%s", err, c.output)
	}
	if typ != websocket.MessageBinary {
		c.t.Fatalf("message type %v", typ)
	}
	res := new(nodev1.AttachTerminalResponse)
	if err := proto.Unmarshal(data, res); err != nil {
		c.t.Fatal(err)
	}
	return res
}

// outputUntil reads output until it shows want, which the echoed command
// line does not.
func (c *terminalConn) outputUntil(want string) {
	c.t.Helper()
	for !bytes.Contains(c.output, []byte(want)) {
		c.output = append(c.output, c.receive().GetOutput()...)
	}
	c.output = nil
}

func (c *terminalConn) outputUntilExit() *nodev1.TerminalExited {
	c.t.Helper()
	for {
		res := c.receive()
		if exited := res.GetExited(); exited != nil {
			return exited
		}
		c.output = append(c.output, res.GetOutput()...)
	}
}

// TestAgentTerminal runs an agent's own CLI in a terminal: its native
// interface, driven over the same WebSocket as a shell.
func TestAgentTerminal(t *testing.T) {
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	api := th.client("/nodes/" + th.local)
	ws, err := nodev1connect.NewWorkspaceServiceClient(api).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	terminals := nodev1connect.NewTerminalServiceClient(api)
	if _, err := terminals.CreateTerminal(th.ctx, &nodev1.CreateTerminalRequest{Workspace: ws.Workspace.Name, Agent: "nobody"}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("unknown agent: %v", err)
	}
	created, err := terminals.CreateTerminal(th.ctx, &nodev1.CreateTerminalRequest{Workspace: ws.Workspace.Name, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Terminal.Agent != "claude" || created.Terminal.Title != "Claude Code" || created.Terminal.NativeMode != "standalone" {
		t.Errorf("terminal %v", created.Terminal)
	}

	tc := attachAgentTerminal(t, th, created.Terminal.Name)
	tc.outputUntil("fake claude interactive")
	tc.input("hello\r")
	tc.outputUntil("you said: HELLO")
	tc.input("/exit\r")
	if exited := tc.outputUntilExit(); exited.ExitCode != 0 {
		t.Errorf("exit code %d", exited.ExitCode)
	}
}

func TestResumeCodexTerminal(t *testing.T) {
	bin := tools(t)
	build(t, filepath.Join(bin, "codex"+exe), "./testdata/fakecodex")
	th := startHub(t, bin, hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	view := runSession(t, th, &nodev1.CreateSessionRequest{Agent: "codex", Text: "hello"})
	assertTurnEnd(t, view)
	api := th.client("/nodes/" + th.local)
	terminals := nodev1connect.NewTerminalServiceClient(api)
	req := &nodev1.CreateTerminalRequest{Workspace: view.Session.Workspace, Agent: "claude", Session: view.Session.Name}
	if _, err := terminals.CreateTerminal(th.ctx, req); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("mismatched agent: %v", err)
	}
	req.Agent = "codex"
	created, err := terminals.CreateTerminal(th.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if created.Terminal.Session != req.Session || created.Terminal.NativeMode != "resume" {
		t.Fatalf("unexpected source session or resume mode: %v", created.Terminal)
	}
	renamed, err := terminals.UpdateTerminal(th.ctx, &nodev1.UpdateTerminalRequest{Name: created.Terminal.Name, Title: "CLI"})
	if err != nil || renamed.Terminal.Session != req.Session || renamed.Terminal.NativeMode != "resume" {
		t.Fatalf("renamed terminal: %v, %v", renamed, err)
	}
	tc := attachAgentTerminal(t, th, created.Terminal.Name)
	tc.outputUntil("fake codex interactive resume fake-thread-1")
	tc.input("/exit\r")
	if exited := tc.outputUntilExit(); exited.ExitCode != 0 {
		t.Errorf("exit code %d", exited.ExitCode)
	}
}

func attachAgentTerminal(t *testing.T, th *testHub, name string) *terminalConn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(th.url, "http") + "/nodes/" + th.local + "/tether.node.v1.TerminalService/AttachTerminal"
	conn, _, err := websocket.Dial(th.ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + th.token}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	tc := &terminalConn{t: t, ctx: th.ctx, conn: conn}
	tc.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Start{Start: &nodev1.AttachTerminalStart{Name: name}}})
	tc.output = append(tc.output, tc.receive().GetSnapshot()...)
	return tc
}

// TestLargePaste pastes 40 KiB into a terminal: a browser sends a paste as
// one WebSocket message, however long.
func TestLargePaste(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	api := th.client("/nodes/" + th.local)
	ws, err := nodev1connect.NewWorkspaceServiceClient(api).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := nodev1connect.NewTerminalServiceClient(api).CreateTerminal(th.ctx, &nodev1.CreateTerminalRequest{
		Workspace: ws.Workspace.Name, Size: &nodev1.TerminalSize{Cols: 80, Rows: 24},
	})
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(th.url, "http") + "/nodes/" + th.local + "/tether.node.v1.TerminalService/AttachTerminal"
	conn, _, err := websocket.Dial(th.ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + th.token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(-1)
	send := func(req *nodev1.AttachTerminalRequest) {
		data, _ := proto.Marshal(req)
		if err := conn.Write(th.ctx, websocket.MessageBinary, data); err != nil {
			t.Fatal(err)
		}
	}
	send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Start{Start: &nodev1.AttachTerminalStart{Name: created.Terminal.Name}}})

	// What xterm.js sends for one paste: a single onData call, so a single message.
	// A comment line the shell ignores, then a marker to wait for.
	paste := "# " + strings.Repeat("x", 40<<10) + "\necho pasted-$((6*7))\n"
	send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Input{Input: []byte(paste)}})

	ctx, cancel := context.WithTimeout(th.ctx, 15*time.Second)
	defer cancel()
	var out []byte
	for !strings.Contains(string(out), "pasted-42") {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("socket ended before the paste ran: %v (close status %d)", err, websocket.CloseStatus(err))
		}
		res := new(nodev1.AttachTerminalResponse)
		proto.Unmarshal(data, res)
		out = append(out, res.GetOutput()...)
	}
}

// TestTmuxUTF8WithoutLocale verifies that a tmux-backed terminal preserves
// non-ASCII UTF-8 glyphs (rather than replacing them with '_') even when the
// node daemon inherits no LANG/LC_* locale variables.
func TestTmuxUTF8WithoutLocale(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")

	th := startHub(t, tools(t), hub.Config{})
	waitFor(t, th.events, "local node online", nodeOnline("nodes/"+th.local))
	api := th.client("/nodes/" + th.local)
	ws, err := nodev1connect.NewWorkspaceServiceClient(api).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := nodev1connect.NewTerminalServiceClient(api).CreateTerminal(th.ctx, &nodev1.CreateTerminalRequest{
		Workspace: ws.Workspace.Name, Size: &nodev1.TerminalSize{Cols: 80, Rows: 24},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Terminal.Persistent {
		t.Fatalf("expected tmux-backed persistent terminal")
	}

	wsURL := "ws" + strings.TrimPrefix(th.url, "http") + "/nodes/" + th.local + "/tether.node.v1.TerminalService/AttachTerminal"
	conn, _, err := websocket.Dial(th.ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + th.token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	tc := &terminalConn{t: t, ctx: th.ctx, conn: conn}
	tc.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Start{Start: &nodev1.AttachTerminalStart{
		Name: created.Terminal.Name,
		Size: &nodev1.TerminalSize{Cols: 130, Rows: 40},
	}}})
	tc.receive() // snapshot

	// Print UTF-8 bytes via printf octal escapes so shell input handling doesn't mask issues.
	// "UTF8-OK:❯⏵↯█"
	tc.input("printf 'UTF8-OK:\\342\\235\\257\\342\\217\\265\\342\\206\\257\\342\\226\\210\\n'\n")
	tc.outputUntil("UTF8-OK:❯⏵↯█")
	tc.input("stty size\n")
	tc.outputUntil("40 130")
	tc.input("tmux display-message -p 'TMUX-DIM:#{window_width}x#{window_height}:#{pane_width}x#{pane_height}'\n")
	tc.outputUntil("TMUX-DIM:130x40:130x40")
	tc.send(&nodev1.AttachTerminalRequest{Kind: &nodev1.AttachTerminalRequest_Resize{Resize: &nodev1.TerminalSize{Cols: 150, Rows: 45}}})
	tc.input("tmux display-message -p 'TMUX-DIM2:#{window_width}x#{window_height}:#{pane_width}x#{pane_height}'\n")
	tc.outputUntil("TMUX-DIM2:150x45:150x45")
	if _, err := nodev1connect.NewTerminalServiceClient(api).KillTerminal(th.ctx, &nodev1.KillTerminalRequest{Name: created.Terminal.Name}); err != nil {
		t.Fatal(err)
	}
}
