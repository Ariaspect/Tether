package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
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

// InteractiveIn prepares a fresh CLI or resumes the named session. An empty
// dir means the workspace root. Reuse the session's own checkout or remote
// scratch directory because some CLIs find conversations by directory.
func (m *Manager) InteractiveIn(ctx context.Context, id, workspace, name string) (agent *nodev1.Agent, argv []string, dir string, env []string, err error) {
	agent, argv, err = m.Interactive(id)
	if err != nil {
		return nil, nil, "", nil, err
	}
	d := m.driver(id)
	var worktree string
	var r *driver.Remote
	var resume, clientEnv []string
	if name != "" {
		s, err := m.Get(name)
		if err != nil {
			return nil, nil, "", nil, err
		}
		if err := s.do(ctx, func() error {
			if s.data.Workspace != workspace || s.data.Agent != id {
				return connect.NewError(connect.CodeInvalidArgument, l10n.T("The session doesn't match the terminal's workspace and agent"))
			}
			if s.data.CodexCloudThreadId != "" || s.handle == "" {
				return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This session has no local CLI conversation to resume"))
			}
			if cli, ok := d.(driver.InteractiveResumer); ok {
				resume = cli.InteractiveResumeArgs(s.handle)
			}
			if len(resume) == 0 {
				return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This agent can't resume sessions in a terminal"))
			}
			worktree = s.data.WorktreePath
			remote, err := m.remoteIn(workspace, worktree)
			if err != nil {
				return err
			}
			if remote != nil {
				remote.Tools = append(remote.Tools, "--owner", s.data.Name)
				if s.data.ReadOnly {
					remote.Tools = append(remote.Tools, "--read-only")
				}
				r = remote
				return nil
			}
			if supportsInteractiveServer(d, agent) {
				// OpenCode ACP runs a private server that cannot accept a TUI.
				// Switch only an idle session and keep one server for all clients.
				if _, shared := s.conn.(driver.InteractiveServerConn); !shared && s.conn != nil && id == "opencode" {
					if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING || s.taskRunning() {
						return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Wait for OpenCode to finish its turn and background tasks before opening this session in a terminal"))
					}
					s.closeConn()
				}
				if s.conn == nil {
					if err := s.startConnFor(ctx, true); err != nil {
						return err
					}
					s.restart = false
				}
				if live, ok := s.conn.(driver.InteractiveServerConn); ok {
					args, private, err := live.InteractiveClient(ctx)
					if err != nil {
						return err
					}
					if len(args) > 0 {
						resume = append(resume, args...)
						clientEnv = private
						return nil
					}
				}
			}
			// Legacy stdio Codex owns the thread exclusively until it exits.
			if id == "codex" {
				if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING || s.taskRunning() {
					return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Wait for Codex to finish its turn and background tasks before opening this session in a terminal"))
				}
				if s.conn != nil {
					s.closeConn()
				}
			}
			return nil
		}); err != nil {
			return nil, nil, "", nil, err
		}
	} else {
		r, err = m.remoteIn(workspace, "")
	}
	if err != nil || r == nil {
		return agent, append(argv, resume...), worktree, clientEnv, err
	}
	remote, ok := d.(driver.RemoteInteractive)
	if !ok || !agent.RemoteWorkspaces {
		return nil, nil, "", nil, driver.ErrRemoteUnsupported
	}
	if name != "" {
		dir, err = m.scratchDir(name)
	} else {
		wsID, _ := ids.ID("workspaces", workspace)
		dir, err = m.runDir("workspaces", wsID)
	}
	if err != nil {
		return nil, nil, "", nil, err
	}
	return agent, append(remote.InteractiveRemote(r), resume...), dir, nil, nil
}

func supportsInteractiveServer(d driver.Driver, agent *nodev1.Agent) bool {
	server, ok := d.(driver.InteractiveServerDriver)
	return ok && server.SupportsInteractiveServer(agent.Version)
}

// Keep the server alive while one or more native terminals use it.
func (s *Session) TrackTerminal(done <-chan struct{}) {
	ctx := context.Background()
	if s.look(ctx, func() error { s.terminalClients++; return nil }) != nil {
		return
	}
	go func() {
		select {
		case <-s.stopped:
			return
		case <-done:
			_ = s.look(ctx, func() error {
				s.terminalClients--
				s.agentIdle.Reset(agentIdle)
				return nil
			})
		}
	}()
}
