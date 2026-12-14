package session

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/node/driver"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Fork branches a session at req.CutoffTurn (0 = latest completed turn).
// When forking at the latest turn on a driver with native branching (Codex
// thread/fork or Claude --fork-session), native branching is used; otherwise
// timeline items up to cutoff are copied and a deterministic handoff context
// is attached as pending_context so the branch resumes seamlessly.
func (m *Manager) Fork(ctx context.Context, req *nodev1.ForkSessionRequest) (*nodev1.Session, error) {
	src, err := m.Get(req.Session)
	if err != nil {
		return nil, err
	}

	var (
		srcData       *nodev1.Session
		srcHandle     string
		clonedItems   []*nodev1.Item
		actualCutoff  int
		totalTurns    int
		nativeForked  string
		claudeForkSrc bool
		forker        driver.Forker
	)
	if err := src.do(ctx, func() error {
		if src.data.CodexCloudThreadId != "" {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Fork the Cloud thread in the Codex app"))
		}
		if src.data.Agent == DiscussionAgentID {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Discussion rooms can't be forked"))
		}
		if src.data.State == nodev1.SessionState_SESSION_STATE_RUNNING {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The session is running; wait for this turn to end before forking"))
		}
		srcData = proto.Clone(src.data).(*nodev1.Session)
		srcHandle = cmp.Or(src.handle, src.forkFrom)
		turns := ExtractTurns(src.items)
		totalTurns = len(turns)
		cutoff := int(req.CutoffTurn)
		if cutoff <= 0 || cutoff > totalTurns {
			cutoff = totalTurns
		}
		actualCutoff = cutoff

		allowedTurns := make(map[string]bool, cutoff)
		for i := 0; i < cutoff && i < len(turns); i++ {
			allowedTurns[turns[i].TurnID] = true
		}
		for _, it := range src.items {
			if cutoff == totalTurns || it.Turn == "" || allowedTurns[it.Turn] {
				clonedItems = append(clonedItems, proto.Clone(it).(*nodev1.Item))
			}
		}

		atLatest := cutoff == totalTurns
		if atLatest && src.conn != nil {
			if f, ok := src.conn.(driver.Forker); ok {
				forker = f
			}
		}
		if atLatest && forker == nil && srcData.Agent == "claude" && srcHandle != "" {
			claudeForkSrc = true
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if forker != nil {
		if id, ferr := forker.Fork(ctx); ferr == nil && id != "" {
			nativeForked = id
		} else if ferr != nil {
			slog.Warn("native thread/fork failed, falling back to context fork", "session", src.id, "err", ferr)
		}
	}

	var pendingCtx string
	var forkHandle, forkFrom string
	switch {
	case nativeForked != "":
		forkHandle = nativeForked
	case claudeForkSrc:
		forkFrom = srcHandle
	case actualCutoff > 0:
		cwd := srcData.WorktreePath
		if cwd == "" {
			cwd, _ = m.workspaces.Path(srcData.Workspace)
		}
		ctxText, _, berr := BuildHandoff(HandoffInput{
			SourceNodeID:  m.LocalNodeID(),
			SourceSession: srcData.Name,
			SourceAgent:   srcData.Agent,
			SourceModel:   srcData.Model,
			SourceCwd:     cwd,
			TargetAgent:   srcData.Agent,
			TargetModel:   srcData.Model,
			CutoffTurn:    actualCutoff,
			Items:         clonedItems,
		})
		if berr == nil {
			pendingCtx = ctxText
		}
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		base := strings.TrimSpace(srcData.Title)
		if base == "" {
			base = l10n.T("Session")
		}
		if actualCutoff > 0 && actualCutoff < totalTurns {
			title = fmt.Sprintf(l10n.T("%s (fork at turn %d)"), base, actualCutoff)
		} else {
			title = base + l10n.T(" (fork)")
		}
	}

	now := timestamppb.Now()
	newID := ids.New()
	newData := &nodev1.Session{
		Name:           "sessions/" + newID,
		Workspace:      srcData.Workspace,
		Agent:          srcData.Agent,
		Model:          srcData.Model,
		Mode:           srcData.Mode,
		Title:          title,
		State:          nodev1.SessionState_SESSION_STATE_IDLE,
		Rev:            uint64(len(clonedItems)),
		CreateTime:     now,
		UpdateTime:     now,
		Options:        maps.Clone(srcData.Options),
		Plan:           srcData.Plan,
		WorktreePath:   srcData.WorktreePath,
		WorktreeBranch: srcData.WorktreeBranch,
		ForkedFrom:     srcData.Name,
		ForkedAtTurn:   int32(actualCutoff),
	}

	if err := m.store.PutSession(newID, newData, forkHandle); err != nil {
		return nil, err
	}
	if pendingCtx != "" {
		if err := m.store.PutPendingContext(newID, pendingCtx); err != nil {
			_ = m.store.DeleteSession(newID)
			return nil, err
		}
	}
	if forkFrom != "" {
		if err := m.store.PutForkFrom(newID, forkFrom); err != nil {
			_ = m.store.DeleteSession(newID)
			return nil, err
		}
	}
	if err := m.store.ShareAttachments(src.id, newID); err != nil {
		_ = m.store.DeleteSession(newID)
		return nil, err
	}
	if err := m.store.PutItems(newID, clonedItems); err != nil {
		_ = m.store.DeleteSession(newID)
		return nil, err
	}

	sess := newSession(m, newData, forkHandle, pendingCtx, nil)
	sess.titleLocked = true
	sess.forkFrom = forkFrom
	m.mu.Lock()
	m.sessions[newID] = sess
	m.mu.Unlock()
	go sess.run()

	snap := proto.Clone(newData).(*nodev1.Session)
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Session{Session: &nodev1.SessionChanged{Session: snap}}})
	return snap, nil
}

// Rewind rolls an idle session back to toTurn (1-based; 0 clears all turns).
func (s *Session) Rewind(ctx context.Context, toTurn int32) (*nodev1.Session, int32, error) {
	var (
		out          *nodev1.Session
		droppedTurns int32
	)
	err := s.do(ctx, func() error {
		if s.data.CodexCloudThreadId != "" {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Manage Cloud thread history in the Codex app"))
		}
		if s.data.Agent == DiscussionAgentID {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Discussion rooms can't be rolled back"))
		}
		if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING {
			return connect.NewError(connect.CodeFailedPrecondition, l10n.T("The session is running; stop it before rolling back"))
		}
		turns := ExtractTurns(s.items)
		total := len(turns)
		target := int(toTurn)
		if target < 0 || target >= total {
			return connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid rollback turn %d (there are %d turns)"), target, total)
		}
		dropCount := total - target
		droppedTurns = int32(dropCount)

		keepTurns := make(map[string]bool, target)
		for i := 0; i < target; i++ {
			keepTurns[turns[i].TurnID] = true
		}

		var kept []*nodev1.Item
		var removedIDs []string
		for _, it := range s.items {
			if it.Turn == "" || keepTurns[it.Turn] {
				kept = append(kept, it)
			} else {
				removedIDs = append(removedIDs, it.Id)
			}
		}

		// Try native driver rollback first (Codex thread/revert).
		rolledBackNatively := false
		if s.conn != nil {
			if rb, ok := s.conn.(driver.Rollbacker); ok {
				if rerr := rb.Rollback(ctx, dropCount); rerr == nil {
					rolledBackNatively = true
				} else {
					slog.Warn("native rollback failed, resetting driver context", "session", s.id, "err", rerr)
				}
			}
		}
		if !rolledBackNatively {
			if s.conn != nil {
				s.closeConn()
			}
			s.handle, s.forkFrom = "", ""
			_ = s.mgr.store.PutForkFrom(s.id, "")
			if target > 0 {
				cwd := s.data.WorktreePath
				if cwd == "" {
					cwd, _ = s.mgr.workspaces.Path(s.data.Workspace)
				}
				if ctxText, _, berr := BuildHandoff(HandoffInput{
					SourceNodeID:  s.mgr.LocalNodeID(),
					SourceSession: s.data.Name,
					SourceAgent:   s.data.Agent,
					SourceModel:   s.data.Model,
					SourceCwd:     cwd,
					TargetAgent:   s.data.Agent,
					TargetModel:   s.data.Model,
					CutoffTurn:    target,
					Items:         kept,
				}); berr == nil {
					s.pendingContext = ctxText
					_ = s.mgr.store.PutPendingContext(s.id, ctxText)
				}
			} else {
				s.pendingContext = ""
				_ = s.mgr.store.PutPendingContext(s.id, "")
			}
		}

		if err := s.mgr.store.DeleteItems(s.id, removedIDs); err != nil {
			return err
		}
		s.items = kept
		s.index = make(map[string]int, len(kept))
		for i, it := range kept {
			s.index[it.Id] = i
		}
		// Clear queued messages when rewinding so stale follow-ups don't fire unexpectedly.
		s.data.QueuedMessages = nil
		s.data.Error, s.data.UsageLimit = "", nil
		s.data.State = nodev1.SessionState_SESSION_STATE_IDLE
		s.data.Attention = s.pendingPrompt()

		msg := fmt.Sprintf(l10n.T("Rolled back to turn %d (removed %d turns)"), target, dropCount)
		if target == 0 {
			msg = fmt.Sprintf(l10n.T("Cleared all %d turns of the conversation"), dropCount)
		}
		infoItem := &nodev1.Item{
			Id:         "notice-" + ids.New(),
			CreateTime: timestamppb.Now(),
			Body:       &nodev1.Item_Notice{Notice: &nodev1.Notice{Level: nodev1.NoticeLevel_NOTICE_LEVEL_INFO, Text: msg}},
		}
		s.index[infoItem.Id] = len(s.items)
		s.items = append(s.items, infoItem)
		s.mgr.persistItem(s.id, infoItem)

		s.data.Rev++
		s.mgr.publish(&nodev1.Event{Kind: &nodev1.Event_Items{Items: &nodev1.ItemsChanged{
			Session: s.data.Name,
			Rev:     s.data.Rev,
			Upsert:  []*nodev1.Item{proto.Clone(infoItem).(*nodev1.Item)},
			Remove:  removedIDs,
		}}})
		s.changed()
		out = proto.Clone(s.data).(*nodev1.Session)
		return nil
	})
	return out, droppedTurns, err
}
