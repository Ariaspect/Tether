//go:build !windows

package target

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	pb "github.com/kheesu/tether/server/gen/tether/node/v1"
	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
)

type flakyRelay struct {
	rpc.TargetServiceClient
	svc           Service
	starts, reads int
}

func (f *flakyRelay) StartProcess(ctx context.Context, r *pb.StartProcessRequest) (*pb.StartProcessResponse, error) {
	f.starts++
	if _, err := f.svc.StartProcess(ctx, r); err != nil {
		return nil, err
	}
	return nil, errors.New("lost acknowledgement")
}
func (f *flakyRelay) AttachProcess(ctx context.Context, r *pb.AttachProcessRequest) (*pb.AttachProcessResponse, error) {
	f.reads++
	if f.reads == 2 {
		return nil, errors.New("offline")
	}
	return f.svc.AttachProcess(ctx, r)
}
func TestRecoverLostStartAndOutput(t *testing.T) {
	f := &flakyRelay{svc: Service{Processes: &Processes{}}}
	defer f.svc.Processes.Close()
	n := &Node{api: f}
	dir := t.TempDir()
	var out bytes.Buffer
	p, err := n.Start(t.Context(), ExecSpec{Owner: "a", Dir: dir, Argv: []string{"sh", "-c", "echo run >> count; printf one; sleep .2; printf two;exit 4"}, Stdout: &out})
	if err != nil {
		t.Fatal(err)
	}
	if code := ExitCode(p.Wait()); code != 4 || out.String() != "onetwo" || f.starts != 1 {
		t.Fatalf("exit %d, output %q, starts %d", code, out.String(), f.starts)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "count"))
	if string(b) != "run\n" {
		t.Fatal("duplicate start")
	}
}
func TestJobScopeAndReplay(t *testing.T) {
	s := Service{Processes: &Processes{}}
	defer s.Processes.Close()
	ctx := WithEntry(t.Context(), "entry")
	ref := &pb.ProcessRef{Owner: "a", Dir: t.TempDir(), Id: "123"}
	req := &pb.StartProcessRequest{Ref: ref, Argv: []string{"sh", "-c", "head -c 1200000 /dev/zero;echo done"}}
	for range 2 {
		if _, err := s.StartProcess(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AttachProcess(t.Context(), &pb.AttachProcessRequest{Ref: ref}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatal(err)
	}
	if _, err := s.SignalProcess(ctx, &pb.SignalProcessRequest{Ref: &pb.ProcessRef{Owner: "b", Id: "123", Dir: ref.Dir}}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatal(err)
	}
	poll := &pb.AttachProcessRequest{Ref: ref}
	for {
		r, err := s.AttachProcess(ctx, poll)
		if err != nil {
			t.Fatal(err)
		}
		poll.Offset = r.Offset + uint64(len(r.Output))
		if r.ExitCode != nil {
			break
		}
	}
	r, err := s.AttachProcess(ctx, &pb.AttachProcessRequest{Ref: ref})
	if err != nil || r.Offset != 1200005-replaySize || len(r.Output) != replaySize || !bytes.HasSuffix(r.Output, []byte("done\n")) {
		t.Fatalf("replay: %v offset %d", err, r.GetOffset())
	}
	s.Processes.Revoke("entry")
	if _, err := s.AttachProcess(ctx, poll); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatal(err)
	}
}
func TestLeaseAndCancel(t *testing.T) {
	for _, expire := range []bool{true, false} {
		s := Service{Processes: &Processes{Lease: 100 * time.Millisecond}}
		defer s.Processes.Close()
		ctx := t.Context()
		ref := &pb.ProcessRef{Owner: "a", Dir: t.TempDir(), Id: "123"}
		_, err := s.StartProcess(ctx, &pb.StartProcessRequest{Ref: ref, Argv: []string{"sh", "-c", "sleep 30 & wait"}})
		if err != nil {
			t.Fatal(err)
		}
		j, _ := s.Processes.lookup(ctx, ref)
		j.mu.Lock()
		changed := j.changed
		j.mu.Unlock()
		if !expire {
			if _, err := s.SignalProcess(ctx, &pb.SignalProcessRequest{Ref: ref, Kill: true}); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-changed:
		case <-time.After(2 * time.Second):
			t.Fatal("child survived")
		}
	}
}
