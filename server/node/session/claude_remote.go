package session

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

func (s *Session) SetClaudeRemoteControl(ctx context.Context, enabled bool) (*nodev1.Session, error) {
	var out *nodev1.Session
	err := s.do(ctx, func() error {
		if s.data.Agent != "claude" || s.data.ArchiveTime != nil || s.data.ReadOnly {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Remote Control requires an unarchived Claude Code session with writable permissions"))
		}
		state := s.data.ClaudeRemoteControl
		if state.GetPending() || state.GetEnabled() == enabled {
			out = proto.Clone(s.data).(*nodev1.Session)
			return nil
		}
		if enabled && s.terminalClients > 0 {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Close the linked terminal before enabling Claude Remote Control"))
		}
		if s.conn == nil {
			if err := s.startConn(ctx); err != nil {
				return connect.NewError(connect.CodeFailedPrecondition, err.Error())
			}
		}
		controller, ok := s.conn.(driver.ClaudeRemoteController)
		if !ok {
			return connect.NewError(connect.CodeUnimplemented, l10n.T("The Claude driver does not support Remote Control"))
		}
		if err := controller.SetRemoteControl(enabled, s.data.Title); err != nil {
			return err
		}
		s.data.ClaudeRemoteControl = &nodev1.ClaudeRemoteControl{Enabled: state.GetEnabled(), SessionUrl: state.GetSessionUrl(), Pending: true}
		s.changed()
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, err
}

// prepareBridge replaces local resume only for an explicitly enabled
// bridge. Never launch a second writer during a Remote Control transition.
func (s *Session) prepareBridge(p *PreparedTerminal) error {
	state := s.data.ClaudeRemoteControl
	if state.GetPending() {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Wait for Claude Remote Control to finish updating"))
	}
	if !state.GetEnabled() {
		return nil
	}
	bridge, ok := s.conn.(driver.InteractiveBridgeConn)
	if !ok || s.data.ReadOnly || s.data.ArchiveTime != nil {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The agent could not provide a live terminal connection"))
	}
	args, done, err := bridge.InteractiveBridge(p.Agent.Version)
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	}
	p.Argv = append(p.Argv, args...)
	p.BridgeDone = done
	return nil
}

func (s *Session) recordExternalUser(ev driver.ExternalUserMessage) {
	id := s.data.Agent + "-remote-" + ev.ID
	if _, exists := s.index[id]; exists {
		return
	}
	if s.data.State != nodev1.SessionState_SESSION_STATE_RUNNING {
		s.beginExternalTurn()
	}
	s.upsert(&nodev1.Item{Id: id, Body: &nodev1.Item_User{User: &nodev1.UserMessage{Text: ev.Text}}})
}

func (s *Session) beginExternalTurn() {
	s.openExternalTurn(ids.New(), time.Now())
	if r, dir := s.reviewTarget(); r != nil {
		r.OnTurnStart(context.Background(), s.data.Workspace, dir)
	}
}

func (s *Session) openExternalTurn(id string, started time.Time) {
	s.data.TurnSeq++
	s.turn, s.turnStart, s.lastProgress, s.genStart, s.genElapsed = id, started, s.mgr.now(), time.Time{}, 0
	if s.turnIDBySeq == nil {
		s.turnIDBySeq = make(map[int64]string)
	}
	s.turnIDBySeq[s.data.TurnSeq] = id
	s.interrupting = false
	s.setState(nodev1.SessionState_SESSION_STATE_RUNNING, "")
}
