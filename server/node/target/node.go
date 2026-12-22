package target

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	pb "github.com/kheesu/tether/server/gen/tether/node/v1"
	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/pkg/sftp"
)

// Node uses the same file protocol as SSH over a private hub stream.
// Keep the SSH adapter private so this target cannot select an SSH shell.
type Node struct {
	id        string
	api       rpc.TargetServiceClient
	preview   rpc.PreviewServiceClient
	files     *SSH
	transport *http.Transport
}

var _ Target = (*Node)(nil)
var _ FS = nodeFS{}
var _ Root = sshRoot{}
var _ File = (*sftp.File)(nil)

func OpenNode(id, socket string) (*Node, error) {
	name, ok := strings.CutPrefix(id, "node:")
	if !ok || name == "" || strings.ContainsAny(name, "/\\?#%") || name == "." || name == ".." || socket == "" {
		return nil, fmt.Errorf("invalid node target %q", id)
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	tr := &http.Transport{Protocols: protocols, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
	}}
	client := connect.NewClient(connecthttp.NewTransport(&http.Client{Transport: tr}, "http://relay/"+name))
	n := &Node{id: id, api: rpc.NewTargetServiceClient(client), preview: rpc.NewPreviewServiceClient(client), transport: tr}
	n.files = &SSH{openFiles: n.openFiles}
	return n, nil
}

func (n *Node) ID() string                        { return n.id }
func (n *Node) FS() FS                            { return nodeFS{n.files.FS(), n} }
func (n *Node) OpenRoot(dir string) (Root, error) { return n.files.OpenRoot(dir) }
func (n *Node) Close() error {
	defer n.transport.CloseIdleConnections()
	return n.files.Close()
}

// packetPipe adapts Connect messages to the byte stream expected by SFTP.
type packetPipe struct {
	read  func() ([]byte, error)
	write func([]byte) error
	close func() error
	buf   []byte
}

func (p *packetPipe) Read(b []byte) (int, error) {
	for len(p.buf) == 0 {
		data, err := p.read()
		if err != nil {
			return 0, err
		}
		p.buf = data
	}
	k := copy(b, p.buf)
	p.buf = p.buf[k:]
	return k, nil
}
func (p *packetPipe) Write(b []byte) (int, error) {
	if err := p.write(b); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (p *packetPipe) Close() error {
	if p.close != nil {
		return p.close()
	}
	return nil
}

func (n *Node) openFiles() (*sftp.Client, error) {
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := n.api.Files(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	pipe := &packetPipe{
		read: func() ([]byte, error) {
			m, e := stream.Receive()
			if e != nil {
				return nil, e
			}
			return m.Data, nil
		},
		write: func(b []byte) error { return stream.Send(&pb.FilesRequest{Data: b}) },
		close: func() error { cancel(); return stream.Close() },
	}
	timer := time.AfterFunc(15*time.Second, cancel)
	defer timer.Stop()
	c, err := sftp.NewClientPipe(pipe, pipe)
	if err != nil {
		pipe.Close()
	}
	return c, err
}

type nodeProc struct {
	stream rpc.TargetServiceExecClientStream
	mu     sync.Mutex
	done   chan struct{}
	err    error
}

func (p *nodeProc) send(m *pb.ExecRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stream.Send(m)
}
func (p *nodeProc) Terminate() error { return p.send(&pb.ExecRequest{Terminate: true}) }
func (p *nodeProc) Kill() error      { return p.send(&pb.ExecRequest{Kill: true}) }
func (p *nodeProc) Wait() error      { <-p.done; return p.err }

type remoteExit int

func (e remoteExit) Error() string { return fmt.Sprintf("remote exit status %d", e) }

func (n *Node) Start(ctx context.Context, s ExecSpec) (Proc, error) {
	if s.Owner != "" && s.Stdin == nil {
		return n.startManaged(ctx, s)
	}
	// Keep the control stream writable until Kill reaches the node. Canceling
	// the transport alone can leave a duplex call waiting on an idle child.
	callCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopStart := context.AfterFunc(ctx, cancel)
	defer stopStart()
	stream, err := n.api.Exec(callCtx)
	if err != nil {
		cancel()
		return nil, err
	}
	if err = stream.Send(&pb.ExecRequest{Argv: s.Argv, Dir: s.Dir, Env: s.Env, Eof: s.Stdin == nil}); err != nil {
		cancel()
		return nil, err
	}
	first, err := stream.Receive()
	if err != nil || !first.Started {
		cancel()
		if err == nil {
			err = errors.New("missing target start acknowledgement")
		}
		return nil, err
	}
	p := &nodeProc{stream: stream, done: make(chan struct{})}
	stopStart()
	stopKill := context.AfterFunc(ctx, func() {
		timeout := time.AfterFunc(2*time.Second, cancel)
		defer timeout.Stop()
		defer cancel()
		_ = p.Kill()
	})
	if s.Stdin != nil {
		go func() {
			buf := make([]byte, 32768)
			for {
				k, e := s.Stdin.Read(buf)
				if k > 0 && p.send(&pb.ExecRequest{Stdin: buf[:k]}) != nil {
					return
				}
				if e != nil {
					if e == io.EOF {
						p.send(&pb.ExecRequest{Eof: true})
					} else {
						cancel()
					}
					return
				}
			}
		}()
	}
	go func() {
		defer close(p.done)
		defer stream.Close()
		defer stopKill()
		defer cancel()
		for {
			m, e := stream.Receive()
			if e != nil {
				p.err = fmt.Errorf("%w: %v", ErrOutcomeUnknown, e)
				return
			}
			if m.ExitCode != nil {
				if *m.ExitCode != 0 {
					p.err = remoteExit(*m.ExitCode)
				}
				return
			}
			w, b := s.Stdout, m.Stdout
			if len(m.Stderr) > 0 {
				w, b = s.Stderr, m.Stderr
			}
			if w != nil {
				if _, e = w.Write(b); e != nil {
					p.err = e
					return
				}
			}
		}
	}()
	return p, nil
}

func (n *Node) Relay() rpc.TargetServiceClient { return n.api }

// Forward bridges a single preview connection, preserving TCP half-closes.
func (n *Node) Forward(ctx context.Context, conn net.Conn, port uint32) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer conn.Close()
	stream, err := n.preview.Dial(ctx)
	if err != nil {
		return err
	}
	defer stream.Close()
	if err = stream.Send(&pb.DialRequest{Kind: &pb.DialRequest_Open{Open: &pb.DialOpen{Port: port}}}); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			k, e := conn.Read(buf)
			if k > 0 {
				if err := stream.Send(&pb.DialRequest{Kind: &pb.DialRequest_Data{Data: buf[:k]}}); err != nil {
					cancel()
					done <- err
					return
				}
			}
			if e != nil {
				if e == io.EOF {
					e = stream.CloseSend()
				} else {
					cancel()
				}
				done <- e
				return
			}
		}
	}()
	for {
		msg, e := stream.Receive()
		if e != nil {
			return e
		}
		if msg.GetCloseWrite() != nil {
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				cw.CloseWrite()
			}
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if _, err = conn.Write(msg.GetData()); err != nil {
			return err
		}
	}
}

// Check asks the hub about the current link without executing a command.
func (n *Node) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "HEAD", "http://relay/"+strings.TrimPrefix(n.id, "node:")+"/status", nil)
	if err != nil {
		return err
	}
	res, err := n.transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("%s is offline or incompatible", n.id)
	}
	return nil
}

type nodeFS struct {
	FS
	node *Node
}

func (n *Node) Resolve(ctx context.Context, dir string) (string, error) {
	res, err := n.api.Resolve(ctx, &pb.ResolveRequest{Path: dir})
	if err != nil {
		return "", err
	}
	return res.Path, nil
}
func (f nodeFS) Home(ctx context.Context) (string, error) { return f.node.Resolve(ctx, "~") }
func (f nodeFS) MkdirTemp(ctx context.Context, prefix string) (string, error) {
	res, err := f.node.api.MakeTemp(ctx, &pb.MakeTempRequest{Prefix: prefix})
	if err != nil {
		return "", err
	}
	return res.Path, nil
}

// DrivePath recognizes the normalized paths returned by Windows nodes.
func DrivePath(p string) bool {
	return len(p) >= 3 && (p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') && p[1:3] == ":/"
}
