package session

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

type historyTestDriver struct {
	*nativeTestDriver
	read func(context.Context, string) (driver.NativeSnapshot, error)
}

func (*historyTestDriver) NativePolicy(string) driver.NativePolicy {
	return driver.NativePolicy{Mode: driver.NativeHistory, ReleaseIdle: true}
}

func (d *historyTestDriver) ReadNativeHistory(ctx context.Context, handle string) (driver.NativeSnapshot, error) {
	return d.read(ctx, handle)
}

func historyFixture(t *testing.T, read func(context.Context, string) (driver.NativeSnapshot, error)) (*nativeTestDriver, *Session, func() PreparedTerminal) {
	t.Helper()
	d, s, attach := nativeFixture(t, false)
	d.conns[0].events <- driver.TurnEnded{}
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	s.mgr.SetDriver(d.id, &historyTestDriver{d, read})
	return d, s, func() PreparedTerminal {
		t.Helper()
		p, err := attach(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Release)
		return p
	}
}

func terminalSnapshot(id string) driver.NativeSnapshot {
	now := time.Now()
	return driver.NativeSnapshot{Turns: []driver.NativeTurn{{ID: id, UserText: "terminal question", AssistantText: id, StartedAt: now, EndedAt: now}}}
}

func TestNativeHistoryManagedSend(t *testing.T) {
	var unavailable atomic.Bool
	var snapshot atomic.Value
	snapshot.Store(driver.NativeSnapshot{Busy: true})
	d, s, attach := historyFixture(t, func(ctx context.Context, handle string) (driver.NativeSnapshot, error) {
		if unavailable.Load() {
			return driver.NativeSnapshot{}, os.ErrNotExist
		}
		if handle != "selected" {
			return driver.NativeSnapshot{}, errors.New("wrong conversation")
		}
		return snapshot.Load().(driver.NativeSnapshot), nil
	})
	p := attach()
	if p.Mode != driver.NativeHistory {
		t.Fatal(p.Mode)
	}
	send := func() error {
		_, err := s.SendWithMode(t.Context(), "web", nil, nodev1.SendMode_SEND_MODE_QUEUE)
		return err
	}
	if err := send(); connect.CodeOf(err) != connect.CodeFailedPrecondition || len(d.specs) != 1 {
		t.Fatalf("busy send: %v, starts %d", err, len(d.specs))
	}
	unavailable.Store(true)
	if err := send(); connect.CodeOf(err) != connect.CodeFailedPrecondition || len(d.specs) != 1 {
		t.Fatalf("unreadable history: %v, starts %d", err, len(d.specs))
	}
	unavailable.Store(false)
	snapshot.Store(driver.NativeSnapshot{})
	if err := send(); err != nil || len(d.specs) != 2 {
		t.Fatalf("idle send: %v, starts %d", err, len(d.specs))
	}
	d.conns[1].events <- driver.TurnEnded{}
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	snapshot.Store(terminalSnapshot("external"))
	if err := send(); err != nil || len(d.specs) != 3 || d.specs[2].Resume != "selected" {
		t.Fatalf("restart: %v, starts %d", err, len(d.specs))
	}
	d.conns[2].events <- driver.TurnEnded{}
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
}

func TestNativeHistoryMissing(t *testing.T) {
	_, s, attach := historyFixture(t, func(context.Context, string) (driver.NativeSnapshot, error) {
		return driver.NativeSnapshot{}, os.ErrNotExist
	})
	p := attach()
	if p.Mode != driver.NativeResume {
		t.Fatal(p.Mode)
	}
	if _, err := s.SendWithMode(t.Context(), "blocked", nil, nodev1.SendMode_SEND_MODE_QUEUE); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("exclusive resume: %v", err)
	}
	p.Release()
	if _, err := s.SendWithMode(t.Context(), "after", nil, nodev1.SendMode_SEND_MODE_QUEUE); err != nil {
		t.Fatal(err)
	}
}

func TestNativeHistoryLastDetach(t *testing.T) {
	var complete atomic.Bool
	_, s, attach := historyFixture(t, func(context.Context, string) (driver.NativeSnapshot, error) {
		if complete.Load() {
			return terminalSnapshot("final"), nil
		}
		return driver.NativeSnapshot{}, nil
	})
	p, q := attach(), attach()
	p.Release()
	if err := s.look(t.Context(), func() error {
		if s.nativeHistory == nil || s.terminalClients != 1 {
			return errors.New("observer stopped too early")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	complete.Store(true)
	q.Release()
	if err := s.look(t.Context(), func() error {
		if s.nativeHistory != nil || s.terminalClients != 0 {
			return errors.New("observer leaked")
		}
		if _, ok := s.index["native-final-end"]; !ok {
			return errors.New("final exchange missing")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNativeHistoryReattach(t *testing.T) {
	started := make(chan context.Context, 1)
	returned := make(chan struct{})
	unblock := make(chan struct{})
	releasePoll := sync.OnceFunc(func() { close(unblock) })
	defer releasePoll()
	var reads atomic.Int32
	_, s, attach := historyFixture(t, func(ctx context.Context, handle string) (driver.NativeSnapshot, error) {
		if handle == "replacement" {
			return terminalSnapshot("new"), nil
		}
		if reads.Add(1) == 2 {
			started <- ctx
			<-unblock
			defer close(returned)
			return terminalSnapshot("stale"), nil
		}
		return driver.NativeSnapshot{}, nil
	})
	p := attach()
	var poll context.Context
	select {
	case poll = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("missing history poll")
	}
	if err := s.do(t.Context(), func() error { s.apply(driver.Handle{Value: "replacement"}); return nil }); err != nil {
		t.Fatal(err)
	}
	p.Release()
	if poll.Err() == nil {
		t.Fatal("old observer was not canceled")
	}
	q := attach()
	releasePoll()
	<-returned
	q.Release()
	if err := s.look(t.Context(), func() error {
		if _, ok := s.index["native-stale-end"]; ok {
			return errors.New("stale history applied")
		}
		if _, ok := s.index["native-new-end"]; !ok {
			return errors.New("new history missing")
		}
		if reads.Load() != 2 {
			return errors.New("old handle read during detach")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
