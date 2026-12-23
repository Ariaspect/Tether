package session

import (
	"context"
	"errors"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/acp"
	"github.com/kheesu/tether/server/node/driver/claude"
	"github.com/kheesu/tether/server/node/driver/codex"
)

func TestInteractiveSession(t *testing.T) {
	m := newManager(t, &fakeDriver{catalog: testCatalog()})
	s, data := create(t, m, &nodev1.CreateSessionRequest{})
	ctx := t.Context()
	if _, err := m.InteractiveIn(ctx, data.Agent, "workspaces/other", data.Name); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("wrong workspace: %v", err)
	}

	worktree := t.TempDir()
	if err := s.do(ctx, func() error {
		s.data.WorktreePath = worktree
		s.forkFrom = "parent"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A pending fork must never open its parent or silently start a new CLI.
	m.SetDriver(data.Agent, codex.New("custom"))
	if _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("missing native handle: %v", err)
	}
	if err := s.do(ctx, func() error {
		s.handle = "native-id"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cli  driver.Driver
		flag string
	}{
		{codex.New("custom"), "resume"},
		{claude.New("custom"), "--resume"},
		{acp.New(acp.Agent{ID: "opencode"}, "", "custom"), "--session"},
		{acp.New(acp.Agent{ID: "copilot"}, "", "custom"), "--resume"},
		{acp.New(acp.Agent{ID: "antigravity"}, "", "custom"), "--resume"},
	} {
		m.SetDriver(data.Agent, tc.cli)
		p, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name)
		args, dir := p.Argv, p.Dir
		p.Release()
		if err != nil || dir != worktree || !slices.Equal(args, []string{"custom", tc.flag, "native-id"}) {
			t.Errorf("%T: got %q in %q: %v", tc.cli, args, dir, err)
		}
	}
}

func TestCodexTerminalReleasesOnlyIdleWriter(t *testing.T) {
	ctx := t.Context()
	drv := &steerFakeDriver{id: "codex"}
	m, _ := openWave2Mgr(t, drv)
	data, err := m.Create(ctx, &nodev1.CreateSessionRequest{Workspace: "workspaces/w", Agent: "codex", Text: "start"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Get(data.Name)
	if err != nil {
		t.Fatal(err)
	}
	conn := drv.conns[0]
	m.SetDriver(data.Agent, codex.New("custom"))
	if err := s.do(ctx, func() error {
		s.apply(driver.Handle{Value: "native-id"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkBusy := func() {
		t.Helper()
		if _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("busy handoff: %v", err)
		}
		select {
		case <-conn.events:
			t.Fatal("closed a busy Codex connection")
		default:
		}
	}
	checkBusy()
	conn.events <- driver.TurnEnded{}
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	if err := s.do(ctx, func() error {
		s.tasks = map[string]*nodev1.Task{"bg": {State: nodev1.TaskState_TASK_STATE_RUNNING}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkBusy()
	if err := s.do(ctx, func() error { delete(s.tasks, "bg"); return nil }); err != nil {
		t.Fatal(err)
	}
	p, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name)
	argv := p.Argv
	if err != nil || p.Mode != driver.NativeResume || !slices.Equal(argv, []string{"custom", "resume", "native-id"}) {
		t.Fatalf("idle handoff: %q, %v", argv, err)
	}
	select {
	case <-conn.events:
	default:
		t.Fatal("Codex still holds the thread")
	}
	m.SetDriver(data.Agent, drv)
	if _, err := s.SendWithMode(ctx, "still linked", nil, nodev1.SendMode_SEND_MODE_QUEUE); connect.CodeOf(err) != connect.CodeFailedPrecondition || len(drv.conns) != 1 {
		t.Fatalf("exclusive handoff: %v", err)
	}
	p.Release()
	p.Release()
	if _, err := s.SendWithMode(ctx, "back in Tether", nil, nodev1.SendMode_SEND_MODE_QUEUE); err != nil || len(drv.conns) != 2 {
		t.Fatalf("expected a new connection: %v", err)
	}
}

type terminalRemoteWorkspace struct{ dirs }

func (w terminalRemoteWorkspace) Location(string) (string, string, error) {
	return "node:remote", string(w.dirs), nil
}

func (w terminalRemoteWorkspace) At(ctx context.Context, _ string) (context.Context, string, error) {
	return ctx, string(w.dirs), nil
}

type shareableTestDriver struct{ *steerFakeDriver }

func (shareableTestDriver) NativePolicy(string) driver.NativePolicy {
	return driver.NativePolicy{Mode: driver.NativeLive, ReleaseIdle: true}
}
func (shareableTestDriver) InteractiveResumeArgs(handle string) []string {
	return []string{"resume", handle}
}

// Resuming a session must not expose an unrestricted CLI on the hub, even
// when the local executable supports sharing its server with a TUI.
func TestInteractiveSessionRemoteRestriction(t *testing.T) {
	ctx := t.Context()
	st := openStore(t)
	ws := terminalRemoteWorkspace{dirs(t.TempDir())}
	data := &nodev1.Session{Name: "sessions/test", Workspace: "workspaces/w", Agent: "codex", State: nodev1.SessionState_SESSION_STATE_IDLE}
	if err := st.PutSession("test", data, "native-id"); err != nil {
		t.Fatal(err)
	}
	d := shareableTestDriver{&steerFakeDriver{id: "codex"}}
	m, err := NewManager(ctx, st, func(*nodev1.Event) {}, ws, fakeAttachments{}, map[string]driver.Driver{
		"codex": d,
	}, []string{"codex"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.SetNodeRoot(t.TempDir())
	m.SetCLIEnv("tether-node", "orch.sock")
	if _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name); !errors.Is(err, driver.ErrRemoteUnsupported) {
		t.Fatalf("remote resume: %v", err)
	}
	if len(d.conns) != 0 {
		t.Fatal("started a local server for a remote session")
	}
}
