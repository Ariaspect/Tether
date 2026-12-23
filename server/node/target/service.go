package target

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"connectrpc.com/connect/v2"
	pb "github.com/kheesu/tether/server/gen/tether/node/v1"
	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/node/terminal"
	"github.com/pkg/sftp"
)

// Service is accessible only over authenticated node links.
type Service struct {
	Processes *Processes
	rpc.UnimplementedTargetServiceHandler
}

func (Service) Files(ctx context.Context, stream rpc.TargetServiceFilesServerStream) error {
	pipe := &packetPipe{
		read: func() ([]byte, error) {
			m, e := stream.Receive()
			if e != nil {
				return nil, e
			}
			return m.Data, nil
		},
		write: func(b []byte) error { return stream.Send(&pb.FilesResponse{Data: b}) },
	}
	server, err := sftp.NewServer(pipe)
	if err != nil {
		return err
	}
	defer server.Close()
	if err = server.Serve(); err == io.EOF {
		return nil
	}
	return err
}

func (Service) Exec(ctx context.Context, stream rpc.TargetServiceExecServerStream) error {
	req, err := stream.Receive()
	if err != nil {
		return err
	}
	if req.Pty != nil {
		return terminal.ServePTY(ctx, req, stream)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	spec := ExecSpec{Argv: req.Argv, Env: req.Env, Dir: req.Dir}
	var stdin *os.File
	if !req.Eof {
		r, w, e := os.Pipe()
		if e != nil {
			return e
		}
		defer r.Close()
		defer w.Close()
		spec.Stdin, stdin = r, w
	}
	var mu sync.Mutex
	output := func(stderr bool) io.Writer {
		return &packetPipe{write: func(b []byte) error {
			mu.Lock()
			defer mu.Unlock()
			m := &pb.ExecResponse{Stdout: b}
			if stderr {
				m.Stdout = nil
				m.Stderr = b
			}
			err := stream.Send(m)
			if err != nil {
				cancel()
			}
			return err
		}}
	}
	spec.Stdout, spec.Stderr = output(false), output(true)
	mu.Lock()
	p, err := (Local{}).Start(ctx, spec)
	if err != nil {
		mu.Unlock()
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	}
	err = stream.Send(&pb.ExecResponse{Started: true})
	mu.Unlock()
	if err != nil {
		p.Kill()
		p.Wait()
		return err
	}
	if stdin != nil {
		spec.Stdin.(*os.File).Close()
	}
	go func() {
		for {
			m, e := stream.Receive()
			if e != nil {
				cancel()
				return
			}
			switch {
			case m.Kill:
				p.Kill()
			case m.Terminate:
				p.Terminate()
			case stdin != nil && m.Eof:
				stdin.Close()
			case stdin != nil && len(m.Stdin) > 0:
				if _, e = stdin.Write(m.Stdin); e != nil {
					return
				}
			}
		}
	}()
	code := int32(ExitCode(p.Wait()))
	return stream.Send(&pb.ExecResponse{ExitCode: &code})
}

// Resolve validates native absolute paths on the machine that owns them.
func (Service) Resolve(ctx context.Context, req *pb.ResolveRequest) (*pb.ResolveResponse, error) {
	dir := req.Path
	if dir == "" || dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = home + strings.TrimPrefix(dir, "~")
	}
	if !filepath.IsAbs(dir) {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not an absolute path", dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a directory", dir)
	}
	return &pb.ResolveResponse{Path: filepath.ToSlash(real)}, nil
}

func (Service) MakeTemp(ctx context.Context, req *pb.MakeTempRequest) (*pb.MakeTempResponse, error) {
	dir, err := (Local{}).FS().MkdirTemp(ctx, req.Prefix)
	if err != nil {
		return nil, err
	}
	return &pb.MakeTempResponse{Path: filepath.ToSlash(dir)}, nil
}

// Supported requires the shell and search tools used by Windows MCP calls.
func Supported() bool {
	if runtime.GOOS != "windows" {
		return true
	}
	_, ps := exec.LookPath("powershell.exe")
	_, rg := exec.LookPath("rg.exe")
	return ps == nil && rg == nil
}
