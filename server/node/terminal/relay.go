package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"

	pb "github.com/kheesu/tether/server/gen/tether/node/v1"
	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
)

// ServePTY owns the shell for one stream. The runner owns the terminal id,
// replay buffer and viewer attachments, so no duplicate workspace is needed.
func ServePTY(ctx context.Context, req *pb.ExecRequest, stream rpc.TargetServiceExecServerStream) error {
	sh, err := resolveShell(probeShells(), "")
	if err != nil {
		return err
	}
	cmd := exec.Command(sh.Argv[0], sh.Argv[1:]...)
	cmd.Dir = req.Dir
	cmd.Env = terminalEnv(append(os.Environ(), sh.Env...), runtime.GOOS)
	p, err := startPTY(cmd, winsize(req.Pty))
	if err != nil {
		return err
	}
	defer p.Close()
	stop := context.AfterFunc(ctx, p.Kill)
	defer stop()
	if err = stream.Send(&pb.ExecResponse{Started: true}); err != nil {
		p.Kill()
		p.Wait()
		return err
	}
	go func() {
		for {
			m, e := stream.Receive()
			if e != nil {
				return
			}
			if m.Kill {
				p.Kill()
				return
			}
			switch {
			case m.Terminate:
				p.HangUp()
			case m.Pty != nil:
				p.Resize(winsize(m.Pty))
			case len(m.Stdin) > 0:
				if _, e = p.Write(m.Stdin); e != nil {
					p.Kill()
					return
				}
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, e := p.Read(buf)
		if n > 0 {
			if err = stream.Send(&pb.ExecResponse{Stdout: buf[:n]}); err != nil {
				p.Kill()
				p.Wait()
				return err
			}
		}
		if e != nil {
			break
		}
	}
	code := int32(p.Wait())
	return stream.Send(&pb.ExecResponse{ExitCode: &code})
}

type relayPTY struct {
	stream rpc.TargetServiceExecClientStream
	cancel context.CancelFunc
	mu     sync.Mutex
	buf    []byte
	status int
}

func openRelayPTY(api rpc.TargetServiceClient, dir string, ws size) (ptyProcess, error) {
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := api.Exec(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	if err = stream.Send(&pb.ExecRequest{Dir: dir, Pty: relaySize(ws)}); err != nil {
		cancel()
		return nil, err
	}
	m, err := stream.Receive()
	if err != nil || !m.Started {
		cancel()
		if err == nil {
			err = errors.New("target terminal did not start")
		}
		return nil, err
	}
	return &relayPTY{stream: stream, cancel: cancel, status: -1}, nil
}
func relaySize(s size) *pb.TerminalSize {
	return &pb.TerminalSize{Rows: uint32(s.Rows), Cols: uint32(s.Cols)}
}
func (p *relayPTY) Read(b []byte) (int, error) {
	for len(p.buf) == 0 {
		m, err := p.stream.Receive()
		if err != nil {
			return 0, err
		}
		if m.ExitCode != nil {
			p.status = int(*m.ExitCode)
			return 0, io.EOF
		}
		p.buf = m.Stdout
	}
	n := copy(b, p.buf)
	p.buf = p.buf[n:]
	return n, nil
}
func (p *relayPTY) send(m *pb.ExecRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stream.Send(m)
}
func (p *relayPTY) Write(b []byte) (int, error) {
	if err := p.send(&pb.ExecRequest{Stdin: b}); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (p *relayPTY) Resize(s size) error { return p.send(&pb.ExecRequest{Pty: relaySize(s)}) }
func (p *relayPTY) HangUp() bool        { return p.send(&pb.ExecRequest{Terminate: true}) != nil }
func (p *relayPTY) Kill()               { p.cancel() }
func (p *relayPTY) Wait() int           { return p.status }
func (p *relayPTY) Close() error        { p.cancel(); return p.stream.Close() }
