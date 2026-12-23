package session

import (
	"context"
	"log/slog"
	"os"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

// One read-only observer per linked conversation, independent of the number of
// PTYs or browser viewers. Only the session actor may apply a snapshot.
type nativeHistoryState struct {
	reader driver.NativeHistoryReader
	handle string
	cancel context.CancelFunc
}

func (s *Session) prepareNativeHistory(ctx context.Context, d driver.Driver) (driver.NativeMode, error) {
	reader, ok := d.(driver.NativeHistoryReader)
	if !ok {
		return driver.NativeResume, nil
	}
	snapshot, err := reader.ReadNativeHistory(ctx, s.handle)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		// A CLI can resume an existing handle without a readable transcript.
		// Do not advertise history sync or expose a local path to the client.
		slog.Debug("native history unavailable", "session", s.id, "err", err)
		return driver.NativeResume, nil
	}
	s.syncNativeHistory(snapshot.Turns)
	life, cancel := context.WithCancel(context.Background())
	h := &nativeHistoryState{reader: reader, handle: s.handle, cancel: cancel}
	s.nativeHistory = h
	go s.observeNativeHistory(life, h)
	return driver.NativeHistory, nil
}

func (s *Session) observeNativeHistory(ctx context.Context, h *nativeHistoryState) {
	defer h.cancel()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	revisions, _ := h.reader.(driver.NativeHistoryRevisions)
	var last os.FileInfo
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopped:
			return
		case <-tick.C:
		}
		var revision os.FileInfo
		if revisions != nil {
			info, err := revisions.NativeHistoryRevision(h.handle)
			if err != nil {
				last = nil
				continue
			}
			if last != nil && os.SameFile(last, info) && last.Size() == info.Size() && last.ModTime().Equal(info.ModTime()) {
				continue
			}
			revision = info
		}
		snapshot, err := h.reader.ReadNativeHistory(ctx, h.handle)
		if err != nil {
			last = nil
			continue
		}
		applied := false
		if err := s.look(ctx, func() error {
			// A late read from an old attachment must never reach a new one.
			if s.nativeHistory != h || s.handle != h.handle {
				return errStopped
			}
			if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING && s.index != nil {
				s.applyNativeHistory(snapshot)
				applied = true
			}
			return nil
		}); err != nil {
			return
		}
		// Never advance the cursor when a managed turn deferred the read.
		if applied {
			last = revision
		}
	}
}

func (s *Session) applyNativeHistory(snapshot driver.NativeSnapshot) {
	if s.syncNativeHistory(snapshot.Turns) > 0 && s.conn != nil {
		// A managed process that predates a CLI message may have cached its
		// old context. Load the persisted conversation on the next web send.
		s.restart = true
	}
}

func (s *Session) beforeNativeSend(ctx context.Context) error {
	h := s.nativeHistory
	if h == nil {
		return nil
	}
	snapshot, err := h.reader.ReadNativeHistory(ctx, h.handle)
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Cannot read the linked conversation. Close the terminal before sending.")).WithCause(err)
	}
	s.applyNativeHistory(snapshot)
	if snapshot.Busy {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Wait for the terminal turn to finish before sending another message"))
	}
	return nil
}

func (s *Session) finishNativeHistory() {
	h := s.nativeHistory
	if h == nil {
		return
	}
	h.cancel()
	s.nativeHistory = nil
	if s.handle != h.handle || s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING || s.index == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if snapshot, err := h.reader.ReadNativeHistory(ctx, h.handle); err == nil {
		s.applyNativeHistory(snapshot)
	} else {
		slog.Debug("final native history read failed", "session", s.id, "err", err)
		s.restart = true
	}
}
