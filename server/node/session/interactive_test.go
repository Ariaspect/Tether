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
	if _, _, _, err := m.InteractiveIn(ctx, data.Agent, "workspaces/other", data.Name); connect.CodeOf(err) != connect.CodeInvalidArgument {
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
	if _, _, _, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name); connect.CodeOf(err) != connect.CodeFailedPrecondition {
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
		_, args, dir, err := m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name)
		if err != nil || dir != worktree || !slices.Equal(args, []string{"custom", tc.flag, "native-id"}) {
			t.Errorf("%T: got %q in %q: %v", tc.cli, args, dir, err)
		}
	}
}
