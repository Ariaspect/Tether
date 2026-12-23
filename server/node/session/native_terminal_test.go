package session

import (
	"context"
	"errors"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

type nativeTestDriver struct {
	shareableTestDriver
	always              bool
	specs               []driver.Spec
	startErr, clientErr error
	cancel              context.CancelFunc
}

func (d *nativeTestDriver) NativePolicy(string) driver.NativePolicy {
	return driver.NativePolicy{Mode: driver.NativeLive, StartServer: d.always, ReleaseIdle: !d.always}
}

func (d *nativeTestDriver) Start(ctx context.Context, spec driver.Spec) (driver.Conn, error) {
	d.specs = append(d.specs, spec)
	if d.startErr != nil {
		return nil, d.startErr
	}
	c, err := d.steerFakeDriver.Start(ctx, spec)
	if !spec.InteractiveServer {
		return c, err
	}
	return &nativeTestConn{c, d}, nil
}

type nativeTestConn struct {
	driver.Conn
	d *nativeTestDriver
}

func (c *nativeTestConn) InteractiveClient(context.Context) ([]string, []string, error) {
	if c.d.cancel != nil {
		c.d.cancel()
	}
	return []string{"--endpoint", "fixture"}, []string{"AUTH=private"}, c.d.clientErr
}

func nativeFixture(t *testing.T, always bool) (*nativeTestDriver, *Session, func(context.Context) (PreparedTerminal, error)) {
	t.Helper()
	d := &nativeTestDriver{shareableTestDriver: shareableTestDriver{&steerFakeDriver{id: "fake"}}, always: always}
	m, _ := openWave2Mgr(t, d.steerFakeDriver)
	m.SetDriver(d.id, d)
	s, data := create(t, m, &nodev1.CreateSessionRequest{Text: "start"})
	if err := s.do(t.Context(), func() error { s.apply(driver.Handle{Value: "selected"}); return nil }); err != nil {
		t.Fatal(err)
	}
	return d, s, func(ctx context.Context) (PreparedTerminal, error) {
		return m.InteractiveIn(ctx, data.Agent, data.Workspace, data.Name)
	}
}

func TestNativeLiveClients(t *testing.T) {
	for _, always := range []bool{false, true} {
		t.Run(map[bool]string{true: "default", false: "on demand"}[always], func(t *testing.T) {
			ctx := t.Context()
			d, s, attach := nativeFixture(t, always)
			if d.specs[0].InteractiveServer != always || d.specs[0].StrictResume {
				t.Fatal("wrong default transport")
			}
			if !always {
				if _, err := attach(ctx); connect.CodeOf(err) != connect.CodeFailedPrecondition {
					t.Fatalf("switched during turn: %v", err)
				}
				d.conns[0].events <- driver.TurnEnded{}
				waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
			}
			first, err := attach(ctx)
			if err != nil || first.Mode != driver.NativeLive || !slices.Equal(first.Argv, []string{"fake", "resume", "selected", "--endpoint", "fixture"}) || !slices.Equal(first.PrivateEnv, []string{"AUTH=private"}) {
				t.Fatalf("attach: %v, %v", first.Argv, err)
			}
			if always {
				d.conns[0].events <- driver.TurnEnded{}
				waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
			} else if len(d.specs) != 2 || !d.specs[1].InteractiveServer || d.specs[1].Resume != "selected" || !d.specs[1].StrictResume {
				t.Fatal("wrong server or resume ID")
			}
			n := len(d.specs)
			second, err := attach(ctx)
			if err != nil || len(d.specs) != n {
				t.Fatalf("second attach: %v", err)
			}
			first.Release()
			first.Release()
			if _, err := s.SendWithMode(ctx, "still linked", nil, nodev1.SendMode_SEND_MODE_QUEUE); err != nil || len(d.specs) != n {
				t.Fatalf("dropped shared connection: %v", err)
			}
			done := make(chan struct{})
			close(done)
			second.ReleaseOnExit(done)
			waitUntil(t, func() bool {
				var detached bool
				_ = s.look(ctx, func() error { detached = s.terminalClients == 0 && s.nativeMode == ""; return nil })
				return detached
			})
			d.conns[n-1].events <- driver.TurnEnded{}
			waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
			if _, err := s.SendWithMode(ctx, "after exit", nil, nodev1.SendMode_SEND_MODE_QUEUE); err != nil {
				t.Fatal(err)
			}
			if always && len(d.specs) != n || !always && (len(d.specs) != n+1 || d.specs[n].InteractiveServer || !d.specs[n].StrictResume) {
				t.Fatal("did not return to default transport")
			}
		})
	}
}

func TestNativeAttachRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d, s, attach := nativeFixture(t, false)
	d.conns[0].events <- driver.TurnEnded{}
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	check := func() {
		t.Helper()
		if err := s.look(t.Context(), func() error {
			if s.conn != nil || s.terminalClients != 0 || s.nativeHandle != "" {
				return errors.New("leaked reserved terminal")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	failure := errors.New("fixture failure")
	d.startErr = failure
	if _, err := attach(ctx); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	check()
	d.startErr = nil
	d.clientErr = failure
	if _, err := attach(ctx); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	check()
	d.clientErr = nil
	p, err := attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.Release()
	other.Release()
	check()
	d.cancel = cancel
	if _, err := attach(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	check()
}

func TestNativeHandleChange(t *testing.T) {
	ctx := t.Context()
	d, s, attach := nativeFixture(t, true)
	p, err := attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release()
	if err := s.do(ctx, func() error { s.apply(driver.Handle{Value: "changed"}); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := attach(ctx); connect.CodeOf(err) != connect.CodeFailedPrecondition || len(d.specs) != 1 {
		t.Fatalf("attached to a different conversation: %v", err)
	}
}

func TestNativeServerLoss(t *testing.T) {
	ctx := t.Context()
	d, s, attach := nativeFixture(t, false)
	d.conns[0].events <- driver.TurnEnded{}
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	p, err := attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.conns[1].Close()
	waitUntil(t, func() bool {
		var lost bool
		_ = s.look(ctx, func() error { lost = s.conn == nil; return nil })
		return lost
	})
	if err := s.Send(ctx, "lost", nil); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("sent to replacement server: %v", err)
	}
	if _, err := attach(ctx); connect.CodeOf(err) != connect.CodeFailedPrecondition || len(d.specs) != 2 {
		t.Fatalf("split live clients: %v", err)
	}
	done := make(chan struct{})
	p.ReleaseOnExit(done)
	close(done)
	waitUntil(t, func() bool {
		var detached bool
		_ = s.look(ctx, func() error { detached = s.terminalClients == 0; return nil })
		return detached
	})
	if err := s.Send(ctx, "after exit", nil); err != nil || len(d.specs) != 3 || !d.specs[2].StrictResume || d.specs[2].InteractiveServer {
		t.Fatalf("resume after client exit: %v", err)
	}
}

func TestNativeBridgeCannotFallBackToResume(t *testing.T) {
	ctx := t.Context()
	d, s, attach := nativeFixture(t, true)
	for _, state := range []*nodev1.ClaudeRemoteControl{
		{Pending: true}, {Enabled: true, Pending: true}, {Enabled: true},
	} {
		if err := s.do(ctx, func() error {
			s.data.ClaudeRemoteControl = state
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// The fixture supports ordinary live attachment, but has no bridge.
		if _, err := attach(ctx); connect.CodeOf(err) != connect.CodeFailedPrecondition || len(d.specs) != 1 {
			t.Fatalf("unexpected attachment for %v: %v", state, err)
		}
	}
}
