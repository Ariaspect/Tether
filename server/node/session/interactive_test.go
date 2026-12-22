package session

import (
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
	if _, _, _, _, err := m.InteractiveIn(ctx, data.Agent, "workspaces/other", data.Name); connect.CodeOf(err) != connect.CodeInvalidArgument {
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
	if _, _, _, _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name); connect.CodeOf(err) != connect.CodeFailedPrecondition {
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
		_, args, dir, _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name)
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
		if _, _, _, _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name); connect.CodeOf(err) != connect.CodeFailedPrecondition {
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
	_, argv, _, _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name)
	if err != nil || !slices.Equal(argv, []string{"custom", "resume", "native-id"}) {
		t.Fatalf("idle handoff: %q, %v", argv, err)
	}
	select {
	case <-conn.events:
	default:
		t.Fatal("Codex still holds the thread")
	}
	m.SetDriver(data.Agent, drv)
	if _, err := s.SendWithMode(ctx, "back in Tether", nil, nodev1.SendMode_SEND_MODE_QUEUE); err != nil || len(drv.conns) != 2 {
		t.Fatalf("expected a new connection: %v", err)
	}
}
