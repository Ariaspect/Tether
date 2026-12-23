package node

import (
	"cmp"
	"context"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/node/files"
	"github.com/kheesu/tether/server/node/session"
	"github.com/kheesu/tether/server/node/terminal"

	"github.com/kheesu/tether/server/internal/l10n"
)

// The Connect handlers of TerminalService. They only translate requests; the
// behavior lives in terminal.Manager.

type terminalService struct{ n *Node }

func (s terminalService) ListShells(ctx context.Context, _ *nodev1.ListShellsRequest) (*nodev1.ListShellsResponse, error) {
	return &nodev1.ListShellsResponse{Shells: s.n.terminals.ListShells()}, nil
}

func (s terminalService) ListTerminals(ctx context.Context, _ *nodev1.ListTerminalsRequest) (*nodev1.ListTerminalsResponse, error) {
	return &nodev1.ListTerminalsResponse{Terminals: s.n.terminals.List()}, nil
}

func (s terminalService) CreateTerminal(ctx context.Context, req *nodev1.CreateTerminalRequest) (*nodev1.CreateTerminalResponse, error) {
	tgt, dir, err := s.n.workspaces.Place(req.Workspace)
	if err != nil {
		return nil, err
	}
	spec := terminal.Spec{Workspace: req.Workspace, Session: req.Session, Dir: dir, Size: req.Size, Command: req.Command, Shell: req.Shell, Docked: req.Docked}
	if req.Script != "" {
		if spec.Script, err = s.n.workspaces.script(ctx, req.Workspace, req.Script); err != nil {
			return nil, err
		}
		if req.File != "" {
			rel, err := files.Resolve(dir, req.File)
			if err != nil {
				return nil, err
			}
			if rel == "" {
				return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("The file path can't be empty"))
			}
			spec.File = rel
		}
		if req.Line < 0 {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("The line number can't be negative: %d"), req.Line)
		}
		spec.Line = req.Line
	}
	var prepared session.PreparedTerminal
	if req.Agent != "" || req.Session != "" {
		if req.Shell != "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Agent terminals can't choose a shell"))
		}
		prepared, err = s.n.sessions.InteractiveIn(ctx, req.Agent, req.Workspace, req.Session)
		if err != nil {
			return nil, err
		}
		spec.Agent, spec.Argv, spec.PrivateEnv, spec.NativeMode = prepared.Agent, prepared.Argv, prepared.PrivateEnv, string(prepared.Mode)
		spec.Dir = cmp.Or(prepared.Dir, spec.Dir)
	} else if relay, ok := tgt.(interface {
		Relay() nodev1connect.TargetServiceClient
	}); ok {
		spec.Remote = &terminal.Remote{Title: tgt.ID(), Relay: relay.Relay()}
	} else if sh, ok := tgt.(remoteShell); ok {
		// A target on another machine opens its shell through a local command.
		spec.Remote = &terminal.Remote{
			Title: strings.TrimPrefix(tgt.ID(), "ssh:"),
			Argv:  func(id string) ([]string, error) { return sh.ShellCommand(dir, remoteShellSession(id)) },
		}
	}
	t, err := s.n.terminals.Create(spec)
	if err != nil {
		prepared.Release()
		return nil, err
	}
	if req.Session != "" {
		term, err := s.n.terminals.Get(t.Name)
		if err != nil {
			prepared.Release()
			return nil, err
		}
		prepared.ReleaseOnExit(term.Done())
		if prepared.BridgeDone != nil {
			go func() {
				select {
				case <-term.Done():
				case <-prepared.BridgeDone:
					_ = s.n.terminals.Kill(t.Name)
				}
			}()
		}
	}
	return &nodev1.CreateTerminalResponse{Terminal: t}, nil
}

func (s terminalService) UpdateTerminal(ctx context.Context, req *nodev1.UpdateTerminalRequest) (*nodev1.UpdateTerminalResponse, error) {
	t, err := s.n.terminals.Rename(req.Name, req.Title)
	if err != nil {
		return nil, err
	}
	return &nodev1.UpdateTerminalResponse{Terminal: t}, nil
}

// remoteShell is a target on another machine whose shells a local pty opens.
type remoteShell interface {
	ShellCommand(dir, session string) ([]string, error)
	EndShell(ctx context.Context, session string) error
}

// remoteShellSession names the tmux session on the target that the
// terminal with id runs its shell in.
func remoteShellSession(id string) string { return "tether-" + id }

func (s terminalService) KillTerminal(ctx context.Context, req *nodev1.KillTerminalRequest) (*nodev1.KillTerminalResponse, error) {
	t, err := s.n.terminals.Get(req.Name)
	if err != nil {
		return nil, err
	}
	workspace := t.Workspace()
	if err := s.n.terminals.Kill(req.Name); err != nil {
		return nil, err
	}
	// The shell of a terminal on another machine may live on in tmux there.
	if tgt, _, err := s.n.workspaces.Place(workspace); err == nil {
		if sh, ok := tgt.(remoteShell); ok {
			session := remoteShellSession(strings.TrimPrefix(req.Name, "terminals/"))
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := sh.EndShell(ctx, session); err != nil {
					slog.Warn("end remote shell", "target", tgt.ID(), "session", session, "err", err)
				}
			}()
		}
	}
	return &nodev1.KillTerminalResponse{}, nil
}

func (s terminalService) AttachTerminal(ctx context.Context, stream nodev1connect.TerminalServiceAttachTerminalServerStream) error {
	first, err := stream.Receive()
	if err != nil {
		return err
	}
	start := first.GetStart()
	if start == nil {
		return connect.NewError(connect.CodeInvalidArgument, "the first request must name the terminal")
	}
	t, err := s.n.terminals.Get(start.Name)
	if err != nil {
		return err
	}
	if start.Size != nil {
		t.Resize(start.Size)
	}
	snapshot, out, detach := t.Attach()
	defer detach()
	if err := stream.Send(&nodev1.AttachTerminalResponse{Kind: &nodev1.AttachTerminalResponse_Snapshot{Snapshot: snapshot}}); err != nil {
		return err
	}
	go func() {
		for {
			req, err := stream.Receive()
			if err != nil {
				return
			}
			switch kind := req.Kind.(type) {
			case *nodev1.AttachTerminalRequest_Input:
				t.Write(kind.Input)
			case *nodev1.AttachTerminalRequest_Resize:
				t.Resize(kind.Resize)
			}
		}
	}()
	for {
		select {
		case chunk, ok := <-out:
			if !ok {
				exited, code := t.Exited()
				if !exited {
					return connect.NewError(connect.CodeResourceExhausted, "the client fell behind the terminal's output")
				}
				return stream.Send(&nodev1.AttachTerminalResponse{Kind: &nodev1.AttachTerminalResponse_Exited{Exited: &nodev1.TerminalExited{ExitCode: code}}})
			}
			if err := stream.Send(&nodev1.AttachTerminalResponse{Kind: &nodev1.AttachTerminalResponse_Output{Output: chunk}}); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
