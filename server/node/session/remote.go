package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/sockpath"
	"github.com/kheesu/tether/server/node/driver"
)

// Locator is what Workspaces also offers when workspaces may be on other
// machines.
type Locator interface {
	// Location is the workspace's target ("" for this node) and its
	// directory there.
	Location(name string) (target, dir string, err error)
	// At gives ctx the workspace's target, for package git, and returns the
	// workspace's directory there.
	At(ctx context.Context, name string) (context.Context, string, error)
}

// at is the workspace's directory and a ctx whose git commands and files are
// on its machine.
func (m *Manager) at(ctx context.Context, workspace string) (context.Context, string, error) {
	if loc, ok := m.workspaces.(Locator); ok {
		return loc.At(ctx, workspace)
	}
	dir, err := m.workspaces.Path(workspace)
	return ctx, dir, err
}

// remote is how a session of a workspace on another machine reaches it, nil
// for a workspace on this node.
func (m *Manager) remote(d *nodev1.Session) (*driver.Remote, error) {
	return m.remoteIn(d.Workspace, d.WorktreePath)
}

// remoteIn is how an agent reaches workspace on another machine, working in
// worktree when it is set; nil for a workspace on this node.
func (m *Manager) remoteIn(workspace, worktree string) (*driver.Remote, error) {
	loc, ok := m.workspaces.(Locator)
	if !ok {
		return nil, nil
	}
	target, dir, err := loc.Location(workspace)
	if err != nil || target == "" || target == "local" {
		return nil, err
	}
	if worktree != "" {
		dir = worktree
	}
	m.mu.Lock()
	cli, root := m.cliPath, m.nodeRoot
	m.mu.Unlock()
	if cli == "" || root == "" {
		return nil, connect.Errorf(connect.CodeFailedPrecondition, "this node cannot start the tools for %s", target)
	}
	args := []string{cli, "mcp-target", "--target", target, "--root", dir}
	if strings.HasPrefix(target, "node:") {
		args = append(args, "--relay-sock", sockpath.Relay(root))
	} else {
		args = append(args, "--control-dir", filepath.Join(root, "run", "ssh"))
	}
	return &driver.Remote{Target: target, Dir: dir, Tools: args}, nil
}

// scratchDir is the directory on this node that an agent of a remote
// workspace runs in. It stays the same for the session, as agents keep
// their conversations by directory.
func (m *Manager) scratchDir(session string) (string, error) {
	id, _ := ids.ID("sessions", session)
	return m.runDir(id)
}

// runDir makes the directory rel under the node's runs directory.
func (m *Manager) runDir(rel ...string) (string, error) {
	m.mu.Lock()
	root := m.nodeRoot
	m.mu.Unlock()
	if root == "" {
		root = os.TempDir()
	}
	dir := filepath.Join(append([]string{root, "runs"}, rel...)...)
	return dir, os.MkdirAll(dir, 0o700)
}

// InteractiveIn is Interactive for a terminal of workspace. For a workspace
// on another machine, the CLI runs on this node in dir, a scratch directory
// of the workspace that stays the same so the CLI finds its conversations
// again, with the workspace's remote tools, or told to work over ssh when it
// has none; dir is "" otherwise.
func (m *Manager) InteractiveIn(id, workspace string) (agent *nodev1.Agent, argv []string, dir string, err error) {
	agent, argv, err = m.Interactive(id)
	if err != nil {
		return nil, nil, "", err
	}
	r, err := m.remoteIn(workspace, "")
	if err != nil || r == nil {
		return agent, argv, "", err
	}
	wsID, _ := ids.ID("workspaces", workspace)
	if dir, err = m.runDir("workspaces", wsID); err != nil {
		return nil, nil, "", err
	}
	d, ok := m.driver(id).(driver.RemoteInteractive)
	if !ok || !agent.RemoteWorkspaces {
		// As its sessions do, it works over ssh as AGENTS.md tells it.
		return agent, argv, dir, writeSSHInstructions(dir, r)
	}
	return agent, d.InteractiveRemote(r), dir, nil
}
