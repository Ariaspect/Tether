package target

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	pb "github.com/kheesu/tether/server/gen/tether/node/v1"
	"google.golang.org/protobuf/proto"
)

// Processes belongs to a single node. Only the authenticated private relay
// can reach these RPCs. An attach renews the lease, so losing a stream
// does not kill a build, and abandoned jobs eventually release resources.
type Processes struct {
	mu     sync.Mutex
	jobs   map[string]*job
	closed bool
	Lease  time.Duration
}

const replaySize = 1 << 20
const retention = 2 * time.Minute

type entryContextKey struct{}

func WithEntry(ctx context.Context, entry string) context.Context {
	return context.WithValue(ctx, entryContextKey{}, entry)
}
func entryOf(ctx context.Context) string { v, _ := ctx.Value(entryContextKey{}).(string); return v }

func (m *Processes) Revoke(entry string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, j := range m.jobs {
		if j.entry != entry {
			continue
		}
		delete(m.jobs, id)
		j.mu.Lock()
		if j.code == nil {
			j.proc.Kill()
		}
		j.mu.Unlock()
	}
}

type job struct {
	entry   string
	request *pb.StartProcessRequest
	proc    Proc
	mu      sync.Mutex
	changed chan struct{}
	output  []byte
	offset  uint64
	code    *int32
	expires time.Time
}

func (j *job) notify() { close(j.changed); j.changed = make(chan struct{}) }
func (j *job) Write(b []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := len(b)
	if n > replaySize {
		j.offset += uint64(n - replaySize)
		b = b[n-replaySize:]
	}
	if drop := len(j.output) + len(b) - replaySize; drop > 0 {
		j.output = j.output[drop:]
		j.offset += uint64(drop)
	}
	j.output = append(j.output, b...)
	j.notify()
	return n, nil
}

func (m *Processes) lease() time.Duration {
	if m.Lease > 0 {
		return m.Lease
	}
	return 2 * time.Minute
}
func (m *Processes) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, j := range m.jobs {
		j.mu.Lock()
		if j.code == nil {
			j.proc.Kill()
		}
		j.mu.Unlock()
	}
	clear(m.jobs)
}
func (m *Processes) reap(j *job) {
	for {
		j.mu.Lock()
		left := time.Until(j.expires)
		j.mu.Unlock()
		if left > 0 {
			time.Sleep(left)
		}
		m.mu.Lock()
		if m.jobs[j.request.Ref.Id] != j {
			m.mu.Unlock()
			return
		}
		j.mu.Lock()
		expired := time.Now().After(j.expires)
		if expired {
			delete(m.jobs, j.request.Ref.Id)
			if j.code == nil {
				j.proc.Kill()
			}
		}
		j.mu.Unlock()
		m.mu.Unlock()
		if expired {
			return
		}
	}
}

func (s Service) StartProcess(ctx context.Context, r *pb.StartProcessRequest) (*pb.StartProcessResponse, error) {
	m := s.Processes
	if m == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "no process manager")
	}
	if r.Ref.GetId() == "" || r.Ref.Owner == "" || r.Ref.Dir == "" || len(r.Argv) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "missing process parameters")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.closed {
		return nil, connect.NewError(connect.CodeUnavailable, "node closing")
	}
	if j := m.jobs[r.Ref.Id]; j != nil {
		if j.entry != entryOf(ctx) || !proto.Equal(j.request, r) {
			return nil, connect.NewError(connect.CodeAlreadyExists, "process id in use")
		}
		return &pb.StartProcessResponse{}, nil
	}
	if m.jobs == nil {
		m.jobs = make(map[string]*job)
	}
	if len(m.jobs) >= 256 {
		return nil, connect.NewError(connect.CodeResourceExhausted, "too many retained jobs")
	}
	j := &job{entry: entryOf(ctx), request: r, changed: make(chan struct{}), expires: time.Now().Add(m.lease())}
	p, err := (Local{}).Start(context.Background(), ExecSpec{Dir: r.Ref.Dir, Argv: r.Argv, Env: r.Env, Stdout: j, Stderr: j})
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err.Error())
	}
	j.proc = p
	m.jobs[r.Ref.Id] = j
	go func() {
		code := int32(ExitCode(p.Wait()))
		j.mu.Lock()
		defer j.mu.Unlock()
		j.code = &code
		j.expires = time.Now().Add(retention)
		j.notify()
	}()
	go m.reap(j)
	return &pb.StartProcessResponse{}, nil
}

func (m *Processes) lookup(ctx context.Context, ref *pb.ProcessRef) (*job, error) {
	if m == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "no process manager")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[ref.GetId()]
	if j == nil || j.entry != entryOf(ctx) || !proto.Equal(j.request.Ref, ref) {
		return nil, connect.NewError(connect.CodeNotFound, "unknown process")
	}
	return j, nil
}

func (s Service) AttachProcess(ctx context.Context, r *pb.AttachProcessRequest) (*pb.AttachProcessResponse, error) {
	j, err := s.Processes.lookup(ctx, r.Ref)
	if err != nil {
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.code == nil {
		j.expires = time.Now().Add(s.Processes.lease())
		if r.Offset == j.offset+uint64(len(j.output)) {
			ch := j.changed
			j.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-ch:
			case <-time.After(5 * time.Second):
			}
			j.mu.Lock()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	off := max(j.offset, r.Offset)
	if off-j.offset > uint64(len(j.output)) {
		return nil, connect.NewError(connect.CodeOutOfRange, "invalid offset")
	}
	b := j.output[off-j.offset:]
	return &pb.AttachProcessResponse{Offset: off, Output: append([]byte(nil), b...), ExitCode: j.code}, nil
}

func (s Service) SignalProcess(ctx context.Context, r *pb.SignalProcessRequest) (*pb.SignalProcessResponse, error) {
	j, err := s.Processes.lookup(ctx, r.Ref)
	if err != nil {
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.code == nil {
		if r.Kill {
			err = j.proc.Kill()
		} else {
			err = j.proc.Terminate()
		}
	}
	return &pb.SignalProcessResponse{}, err
}

// managedProc only replays reads. Never retry Start after an ambiguous
// transport failure, even when a reconnect lands on a restarted node.
type managedProc struct {
	node  *Node
	ref   *pb.ProcessRef
	done  chan struct{}
	err   error
	retry sync.Once
}

func (p *managedProc) Wait() error      { <-p.done; return p.err }
func (p *managedProc) Terminate() error { return p.signal(false) }
func (p *managedProc) Kill() error {
	err := p.signal(true)
	if err != nil {
		// A stop during a link outage must not turn into a fresh start or
		// renew the job lease. Retry only this idempotent signal.
		p.retry.Do(func() {
			go func() {
				deadline := time.Now().Add(90 * time.Second)
				for time.Now().Before(deadline) {
					time.Sleep(time.Second)
					if p.signal(true) == nil {
						return
					}
				}
			}()
		})
	}
	return err
}
func (p *managedProc) signal(kill bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := p.node.api.SignalProcess(ctx, &pb.SignalProcessRequest{Ref: p.ref, Kill: kill})
	if connect.CodeOf(err) == connect.CodeNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
	}
	return nil
}

func (n *Node) startManaged(ctx context.Context, s ExecSpec) (Proc, error) {
	if n.transport != nil {
		if err := n.Check(ctx); err != nil {
			return nil, fmt.Errorf("command could not be started: %w", err)
		}
	}
	ref := &pb.ProcessRef{Id: rand.Text(), Owner: s.Owner, Dir: s.Dir}
	p := &managedProc{node: n, ref: ref, done: make(chan struct{})}
	start, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := n.api.StartProcess(start, &pb.StartProcessRequest{Ref: ref, Argv: s.Argv, Env: s.Env})
	if err != nil {
		switch connect.CodeOf(err) {
		case connect.CodeUnimplemented:
			s.Owner = ""
			return n.Start(ctx, s)
		case connect.CodeFailedPrecondition, connect.CodeInvalidArgument, connect.CodeResourceExhausted:
			return nil, err
		}
		if ctx.Err() != nil {
			p.Kill()
			return nil, ErrOutcomeUnknown
		}
		// The start acknowledgement may have been lost. Probe the same ID
		// before claiming that a background command started.
		probe, stop := context.WithTimeout(ctx, 7*time.Second)
		_, probeErr := n.api.AttachProcess(probe, &pb.AttachProcessRequest{Ref: ref})
		stop()
		if probeErr != nil {
			if ctx.Err() != nil {
				p.Kill()
			}
			return nil, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
		}
	}
	go func() { defer close(p.done); p.err = p.follow(ctx, s) }()
	return p, nil
}

func (p *managedProc) follow(ctx context.Context, s ExecSpec) error {
	req := &pb.AttachProcessRequest{Ref: p.ref}
	last := time.Now()
	for {
		if ctx.Err() != nil {
			if err := p.Kill(); err != nil {
				return err
			}
			return ctx.Err()
		}
		poll, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := p.node.api.AttachProcess(poll, req)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			if connect.CodeOf(err) == connect.CodeNotFound || time.Since(last) > 90*time.Second {
				return fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
			continue
		}
		last = time.Now()
		if s.Stdout != nil {
			if res.Offset > req.Offset {
				fmt.Fprintf(s.Stdout, "\n[remote output truncated by %d bytes]\n", res.Offset-req.Offset)
			}
			if _, err = s.Stdout.Write(res.Output); err != nil {
				p.Kill()
				return err
			}
		}
		req.Offset = res.Offset + uint64(len(res.Output))
		if res.ExitCode != nil {
			if *res.ExitCode < 0 {
				return errors.New("remote process stopped by signal")
			}
			if *res.ExitCode != 0 {
				return remoteExit(*res.ExitCode)
			}
			return nil
		}
	}
}
