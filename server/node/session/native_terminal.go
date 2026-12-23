package session

import (
	"context"
	"sync"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

// PreparedTerminal reserves a local link until launch fails or the PTY exits.
// Dir defaults to the workspace root. PrivateEnv is only for the child process.
type PreparedTerminal struct {
	Agent            *nodev1.Agent
	Argv, PrivateEnv []string
	Dir              string
	Mode             driver.NativeMode
	BridgeDone       <-chan struct{}
	release          func(bool)
	stopped          <-chan struct{}
}

// Release rolls back a failed launch. On success, use ReleaseOnExit instead.
func (p PreparedTerminal) Release() {
	if p.release != nil {
		p.release(false)
	}
}

// ReleaseOnExit transfers ownership of the reservation to the launched PTY.
func (p PreparedTerminal) ReleaseOnExit(done <-chan struct{}) {
	if p.release == nil {
		return
	}
	go func() {
		select {
		case <-done:
			p.release(true)
		case <-p.stopped:
		}
	}()
}

// InteractiveIn reserves the selected session before the PTY is started.
// Call Release on failure or ReleaseOnExit once launch succeeds.
func (m *Manager) InteractiveIn(ctx context.Context, id, workspace, name string) (PreparedTerminal, error) {
	agent, argv, err := m.Interactive(id)
	if err != nil {
		return PreparedTerminal{}, err
	}
	d := m.driver(id)
	p := PreparedTerminal{Agent: agent, Argv: argv, Mode: driver.NativeStandalone}
	if name == "" {
		r, err := m.remoteIn(workspace, "")
		if err != nil || r == nil {
			return p, err
		}
		return p.remote(m, d, r, workspace, name, nil)
	}
	s, err := m.Get(name)
	if err != nil {
		return PreparedTerminal{}, err
	}
	// Once submitted, wait for the actor's result even if the request is
	// canceled. Otherwise a successful reservation could lose its owner.
	err = s.do(context.WithoutCancel(ctx), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.data.Workspace != workspace || s.data.Agent != id {
			return connect.NewError(connect.CodeInvalidArgument, l10n.T("The session doesn't match the terminal's workspace and agent"))
		}
		if s.data.CodexCloudThreadId != "" || s.handle == "" || (s.terminalClients > 0 && s.nativeHandle != s.handle) {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This session has no local CLI conversation to resume"))
		}
		var resume []string
		if cli, ok := d.(driver.InteractiveResumer); ok {
			resume = cli.InteractiveResumeArgs(s.handle)
		}
		policy := driver.NativePolicyFor(d, agent.Version)
		if len(resume) == 0 || policy.Mode == driver.NativeStandalone {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This agent can't resume sessions in a terminal"))
		}
		p.Dir = s.data.WorktreePath
		r, err := m.remoteIn(workspace, p.Dir)
		if err != nil {
			return err
		}
		if r != nil {
			r.Tools = append(r.Tools, "--owner", s.data.Name)
			if s.data.ReadOnly {
				r.Tools = append(r.Tools, "--read-only")
			}
			p.Mode = driver.NativeResume
			p, err = p.remote(m, d, r, workspace, name, resume)
			return err
		}
		if err := s.prepareBridge(&p); err != nil {
			return err
		}
		if p.BridgeDone != nil {
			policy = driver.NativePolicy{Mode: driver.NativeLive}
		} else {
			p.Argv = append(p.Argv, resume...)
		}
		return s.reserveTerminal(ctx, d, policy, &p)
	})
	if err != nil {
		return PreparedTerminal{}, err
	}
	if err := ctx.Err(); err != nil {
		p.Release()
		return PreparedTerminal{}, err
	}
	return p, nil
}

func (p PreparedTerminal) remote(m *Manager, d driver.Driver, r *driver.Remote, workspace, name string, resume []string) (PreparedTerminal, error) {
	remote, ok := d.(driver.RemoteInteractive)
	if !ok || !p.Agent.RemoteWorkspaces {
		return PreparedTerminal{}, driver.ErrRemoteUnsupported
	}
	var err error
	if name != "" {
		p.Dir, err = m.scratchDir(name)
	} else {
		wsID, _ := ids.ID("workspaces", workspace)
		p.Dir, err = m.runDir("workspaces", wsID)
	}
	if err != nil {
		return PreparedTerminal{}, err
	}
	p.Argv = append(remote.InteractiveRemote(r), resume...)
	return p, nil
}

func (s *Session) nativeBusy() bool {
	return s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING || s.taskRunning()
}

func (s *Session) reserveTerminal(ctx context.Context, d driver.Driver, policy driver.NativePolicy, p *PreparedTerminal) error {
	p.Mode = policy.Mode
	if s.terminalClients > 0 {
		// A disabled bridge may still have PTYs in the process of exiting.
		// Don't mix those with resume clients in either direction.
		if (p.Mode == driver.NativeLive) != (s.nativeMode == driver.NativeLive) {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The agent could not provide a live terminal connection"))
		}
		p.Mode = s.nativeMode
	}
	_, shared := s.conn.(driver.InteractiveServerConn)
	takeover := policy.ReleaseIdle && !(p.Mode == driver.NativeLive && shared)
	if takeover && s.nativeBusy() {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Wait for the agent to finish its turn and background tasks before opening this session in a terminal"))
	}
	if p.Mode == driver.NativeHistory && s.terminalClients == 0 {
		mode, err := s.prepareNativeHistory(ctx, d)
		if err != nil {
			return err
		}
		p.Mode = mode
	}
	if takeover && s.conn != nil {
		s.closeConn()
	}
	started := false
	if p.Mode == driver.NativeLive && p.BridgeDone == nil {
		if s.conn == nil {
			if err := s.startConnFor(ctx, true); err != nil {
				return err
			}
			s.restart = false
			started = true
		}
		var args []string
		var err error
		if server, ok := s.conn.(driver.InteractiveServerConn); ok {
			args, p.PrivateEnv, err = server.InteractiveClient(ctx)
		}
		if err != nil || len(args) == 0 {
			if started {
				s.closeConn()
			}
			if err != nil {
				return err
			}
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The agent could not provide a live terminal connection"))
		}
		if started {
			s.reservedServer = true
		}
		p.Argv = append(p.Argv, args...)
	}
	if s.terminalClients == 0 {
		s.nativeHandle = s.handle
		s.nativeMode = p.Mode
		s.nativeExclusive = p.Mode == driver.NativeResume && policy.ReleaseIdle
	}
	s.terminalClients++
	p.stopped = s.stopped
	var once sync.Once
	p.release = func(launched bool) {
		once.Do(func() {
			_ = s.look(context.Background(), func() error {
				s.detachTerminal(launched)
				return nil
			})
		})
	}
	return nil
}

func (s *Session) detachTerminal(launched bool) {
	if launched {
		s.lastLinkedHandle = s.nativeHandle
		s.reservedServer = false
	}
	s.terminalClients--
	if s.terminalClients != 0 {
		return
	}
	if s.nativeMode == driver.NativeHistory {
		s.finishNativeHistory()
	}
	s.nativeHandle = ""
	s.nativeMode = ""
	s.nativeExclusive = false
	// Only a failed launch can roll back a freshly created server. A web
	// turn or another client may have claimed it while the PTY was starting.
	if s.reservedServer && !s.nativeBusy() {
		s.closeConn()
	}
	s.reservedServer = false
	s.agentIdle.Reset(agentIdle)
}
