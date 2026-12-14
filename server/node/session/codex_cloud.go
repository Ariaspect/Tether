package session

import (
	"cmp"
	"context"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

func (m *Manager) cloudConnector() (driver.CloudConnector, error) {
	m.mu.Lock()
	disabled := m.disabled["codex"]
	m.mu.Unlock()
	c, ok := m.driver("codex").(driver.CloudConnector)
	if disabled || !ok {
		return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Enable the Codex driver on this node"))
	}
	return c, nil
}

func (m *Manager) DiscoverCloud(ctx context.Context, workspace string) ([]*nodev1.NativeSession, error) {
	if _, err := m.workspaces.Path(workspace); err != nil {
		return nil, err
	}
	c, err := m.cloudConnector()
	if err != nil {
		return nil, err
	}
	threads, err := c.CloudConversations(ctx)
	if err != nil {
		return nil, err
	}
	linked := m.importedHandles()
	out := make([]*nodev1.NativeSession, 0, len(threads))
	for _, thread := range threads {
		name := linked["codex:"+thread.Handle]
		out = append(out, &nodev1.NativeSession{
			Agent: "codex", NativeId: thread.ID, Title: strings.TrimSpace(thread.Title), WorkspacePath: thread.Repository,
			UpdateTime: timestamppb.New(thread.Updated), ActiveWrite: thread.Active, CodexCloud: true,
			AlreadyImported: name != "", ImportedSession: name,
		})
	}
	return out, nil
}

func (m *Manager) importCloud(ctx context.Context, req *nodev1.ImportNativeSessionRequest) (*nodev1.Session, error) {
	if _, err := m.workspaces.Path(req.Workspace); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(req.NativeId)
	if id == "" || req.Agent != "codex" {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Choose a Codex Cloud thread to connect"))
	}
	c, err := m.cloudConnector()
	if err != nil {
		return nil, err
	}
	threads, err := c.CloudConversations(ctx)
	if err != nil {
		return nil, err
	}
	for _, thread := range threads {
		if thread.ID == id {
			return m.connectCloudThread(ctx, req.Workspace, c, thread)
		}
	}
	return nil, connect.NewError(connect.CodeNotFound, l10n.T("The Codex Cloud thread was not found"))
}

func (m *Manager) connectCloudThread(ctx context.Context, workspace string, c driver.CloudConnector, thread driver.CloudConversation) (*nodev1.Session, error) {
	m.cloudImportMu.Lock()
	defer m.cloudImportMu.Unlock()
	if name := m.importedHandles()["codex:"+thread.Handle]; name != "" {
		sess, err := m.Get(name)
		if err != nil {
			return nil, err
		}
		var out *nodev1.Session
		err = sess.do(ctx, func() error {
			if sess.conn == nil {
				if err := sess.startConn(ctx); err != nil {
					return err
				}
			}
			sess.data.ArchiveTime = nil
			if title := strings.TrimSpace(thread.Title); title != "" && (sess.data.Title == "Codex Cloud thread" || sess.data.Title == l10n.T("Codex Cloud thread")) {
				sess.data.Title = title
			}
			sess.publish()
			out = proto.Clone(sess.data).(*nodev1.Session)
			return nil
		})
		return out, err
	}
	conn, err := c.ConnectCloud(thread.Handle)
	if err != nil {
		return nil, err
	}
	id := ids.New()
	now := timestamppb.Now()
	data := &nodev1.Session{
		Name: "sessions/" + id, Workspace: workspace, Agent: "codex", Model: thread.Model,
		Title: cmp.Or(strings.TrimSpace(thread.Title), l10n.T("Codex Cloud thread")), CodexCloudThreadId: thread.ID,
		State: nodev1.SessionState_SESSION_STATE_IDLE, CreateTime: now, UpdateTime: timestamppb.New(thread.Updated),
	}
	if err := m.store.PutSession(id, data, thread.Handle); err != nil {
		_ = conn.Close()
		return nil, err
	}
	sess := newSession(m, data, thread.Handle, "", nil)
	sess.conn, sess.titleLocked = conn, true
	sess.index = make(map[string]int)
	m.mu.Lock()
	m.sessions[id] = sess
	m.mu.Unlock()
	snap := proto.Clone(data).(*nodev1.Session)
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Session{Session: &nodev1.SessionChanged{Session: snap}}})
	go sess.run()
	return snap, nil
}

func (s *Session) sendCloud(ctx context.Context, input driver.Input) error {
	if s.conn == nil {
		if err := s.startConn(ctx); err != nil {
			return err
		}
	}
	id, err := s.conn.(driver.CloudConnection).SendCloud(input)
	if err != nil {
		return err
	}
	s.data.ArchiveTime = nil
	s.openExternalTurn(id, time.Now())
	return nil
}

func (s *Session) updateCloud(ctx context.Context, req *nodev1.UpdateSessionRequest) (*nodev1.Session, error) {
	if req.Model != nil || req.Mode != nil || req.Plan != nil || len(req.Options) > 0 || req.KnowledgePins != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Change Cloud session settings in the Codex app"))
	}
	var out *nodev1.Session
	err := s.look(ctx, func() error {
		if req.Title != nil {
			s.data.Title = *req.Title
		}
		if req.Pinned != nil {
			s.data.Pinned = *req.Pinned
		}
		if req.Archived != nil {
			s.data.ArchiveTime = nil
			if *req.Archived {
				s.data.ArchiveTime = timestamppb.Now()
				if s.conn != nil {
					s.closeConn()
				}
				s.turn = ""
				s.data.CodexCloudWaiting = false
				s.setState(nodev1.SessionState_SESSION_STATE_IDLE, "")
				s.sleep()
			}
		}
		s.publish()
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, err
}

func (s *Session) syncCloud(history driver.CloudHistory) {
	changed := s.data.CodexCloudWaiting != history.Waiting
	s.data.CodexCloudWaiting = history.Waiting
	var completed *nodev1.TurnEnd
	var failure string
	for _, item := range history.Items {
		if item.Turn == s.turn && item.Id == "cloud-error-"+s.turn {
			failure = item.GetNotice().GetText()
		}
		index, exists := s.index[item.Id]
		if exists && proto.Equal(s.items[index], item) {
			continue
		}
		s.upsert(item)
		s.lastProgress = s.mgr.now()
		if end := item.GetTurnEnd(); end != nil && !exists {
			changed = true
			s.data.LastTurnOutcome = end.Outcome
			if s.turn == item.Turn {
				completed = end
			} else {
				s.data.TurnSeq++
			}
		}
	}
	if completed != nil {
		s.turn = ""
		s.interrupting = false
		if completed.Outcome == nodev1.TurnOutcome_TURN_OUTCOME_FAILED {
			s.setState(nodev1.SessionState_SESSION_STATE_FAILED, failure)
		} else {
			s.setState(nodev1.SessionState_SESSION_STATE_IDLE, "")
		}
	}
	if history.ActiveTurn != "" && s.turn != history.ActiveTurn && s.turn == "" {
		s.openExternalTurn(history.ActiveTurn, history.StartedAt)
	} else if changed {
		s.publish()
	}
	if completed != nil && history.ActiveTurn == "" && completed.Outcome == nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED {
		s.drainQueued()
	}
	if completed != nil && s.mgr.watches != nil {
		s.mgr.watches.OnTurnEnded()
	}
}
