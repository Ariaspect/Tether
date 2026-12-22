package hub

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/node/session"

	"github.com/kheesu/tether/server/internal/l10n"
)

type orchService struct{ h *Hub }

// HandoffSession packages context deterministically on source_node and creates
// a new session seeded with that context on target_node (same or remote).
func (s orchService) HandoffSession(ctx context.Context, req *hubv1.HandoffSessionRequest) (*hubv1.HandoffSessionResponse, error) {
	sourceNode := strings.TrimSpace(req.SourceNode)
	if sourceNode == "" || req.SourceSession == "" || req.TargetAgent == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("source_node, source_session and target_agent can't be empty"))
	}
	targetNode := strings.TrimSpace(req.TargetNode)
	if targetNode == "" {
		targetNode = sourceNode
	}

	srcClient, err := s.h.nodes.Client(sourceNode)
	if err != nil {
		return nil, err
	}
	srcSessions := nodev1connect.NewSessionServiceClient(srcClient)
	built, err := srcSessions.BuildHandoffContext(ctx, &nodev1.BuildHandoffContextRequest{
		Session:      req.SourceSession,
		CutoffTurn:   req.CutoffTurn,
		SourceNodeId: sourceNode,
		TargetAgent:  req.TargetAgent,
		TargetModel:  req.TargetModel,
	})
	if err != nil {
		return nil, err
	}
	// The summary and not the view: a long session's timeline is more than
	// a client reads in one message.
	source, err := srcSessions.ReadSessionSummary(ctx, &nodev1.ReadSessionSummaryRequest{Session: req.SourceSession})
	if err != nil {
		return nil, err
	}

	dstClient, err := s.h.nodes.Client(targetNode)
	if err != nil {
		return nil, err
	}
	targetWS := strings.TrimSpace(req.TargetWorkspace)
	if targetWS == "" {
		if targetNode == sourceNode {
			targetWS = built.SourceWorkspace
		} else {
			wsList, err := nodev1connect.NewWorkspaceServiceClient(dstClient).ListWorkspaces(ctx, &nodev1.ListWorkspacesRequest{})
			if err != nil {
				return nil, err
			}
			if len(wsList.Workspaces) == 1 {
				targetWS = wsList.Workspaces[0].Name
			} else {
				return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Give a target workspace for a cross-node handoff"))
			}
		}
	}

	title := source.Session.Title
	if title == "" {
		title = l10n.T("Handoff session")
	}
	created, err := nodev1connect.NewSessionServiceClient(dstClient).CreateSession(ctx, &nodev1.CreateSessionRequest{
		Workspace:      targetWS,
		Agent:          req.TargetAgent,
		Model:          req.TargetModel,
		Mode:           req.TargetMode,
		Options:        req.TargetOptions,
		Title:          title,
		Handoff:        built.Handoff,
		PendingContext: built.ContextText,
	})
	if err != nil {
		return nil, err
	}
	return &hubv1.HandoffSessionResponse{
		TargetNode: targetNode,
		Session:    created.Session,
	}, nil
}

// bridgeNodeClient looks up targetNode for a cross-node control bridge call.
// Missing nodes are reported as Unavailable rather than NotFound so callers
// such as watch delivery retry while a node is temporarily absent.
func (h *Hub) bridgeNodeClient(targetNode string) (*connect.Client, error) {
	c, err := h.nodes.Client(targetNode)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return nil, connect.Errorf(connect.CodeUnavailable, l10n.T("Node %q is unavailable for now"), targetNode)
	}
	return c, err
}

// handleBridgeCall routes cross-node orchestration calls initiated by sessions
// running on any connected node.
func (h *Hub) handleBridgeCall(ctx context.Context, fromNodeID, method string, payload []byte) ([]byte, error) {
	switch method {
	case orch.MethodNodesList:
		var req orch.NodesListRequest
		_ = json.Unmarshal(payload, &req)
		all := h.nodes.List()
		out := orch.NodesListResponse{LocalNodeID: fromNodeID, Nodes: make([]orch.NodeSummary, len(all))}
		var wg sync.WaitGroup
		for i, n := range all {
			id := strings.TrimPrefix(n.Name, "nodes/")
			out.Nodes[i] = orch.NodeSummary{
				ID:     id,
				Title:  n.Title,
				Online: n.State == hubv1.NodeState_NODE_STATE_ONLINE,
			}
			if !out.Nodes[i].Online {
				continue
			}
			wg.Add(1)
			go func(idx int, nodeID string) {
				defer wg.Done()
				c, err := h.nodes.Client(nodeID)
				if err != nil {
					return
				}
				if wsRes, err := nodev1connect.NewWorkspaceServiceClient(c).ListWorkspaces(ctx, &nodev1.ListWorkspacesRequest{}); err == nil {
					for _, w := range wsRes.Workspaces {
						out.Nodes[idx].Workspaces = append(out.Nodes[idx].Workspaces, orch.WorkspaceSummary{
							Name: w.Name, Title: w.Title, Path: w.Path, Target: w.Target,
						})
					}
				}
				if !req.SkipAgents {
					if agRes, err := nodev1connect.NewAgentServiceClient(c).ListAgents(ctx, &nodev1.ListAgentsRequest{}); err == nil {
						for _, a := range agRes.Agents {
							if a.UnavailableReason == "" {
								out.Nodes[idx].Agents = append(out.Nodes[idx].Agents, orch.AgentSummary{
									ID: a.Id, Title: a.Title, DefaultModel: a.DefaultModel, DefaultMode: a.DefaultMode,
								})
							}
						}
					}
				}
			}(i, id)
		}
		wg.Wait()
		return json.Marshal(out)

	case orch.MethodDelegateStart:
		var req orch.DelegateStartRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid delegation request: %v"), err)
		}
		if req.CallerHop >= orch.MaxCrossNodeHops {
			return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("Cross-node delegation allows at most 1 hop"))
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		targetWS := req.TargetWorkspace
		if targetWS == "" {
			wsRes, err := nodev1connect.NewWorkspaceServiceClient(c).ListWorkspaces(ctx, &nodev1.ListWorkspacesRequest{})
			if err != nil {
				return nil, err
			}
			if len(wsRes.Workspaces) == 1 {
				targetWS = wsRes.Workspaces[0].Name
			} else {
				return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Target node %s has several workspaces; choose one with --workspace"), req.TargetNode)
			}
		}

		// Default delegated sessions to the target agent's auto posture when neither
		// explicit mode nor target delegation default is configured.
		mode := req.Mode
		model := req.Model
		if mode == "" || model == "" {
			agRes, _ := nodev1connect.NewAgentServiceClient(c).ListAgents(ctx, &nodev1.ListAgentsRequest{})
			setRes, _ := nodev1connect.NewSystemServiceClient(c).GetSettings(ctx, &nodev1.GetSettingsRequest{})
			var targetAgent *nodev1.Agent
			for _, a := range agRes.GetAgents() {
				if a.Id == req.Agent {
					targetAgent = a
					break
				}
			}
			if targetAgent != nil {
				as := setRes.GetSettings().GetAgents()[targetAgent.Id]
				if model == "" {
					model = session.ResolveDelegationModel(targetAgent, "", as.GetDelegationModel())
				}
				if mode == "" {
					mode = session.ResolveDelegationMode(targetAgent, "", as.GetDelegationMode(), req.ParentAgent, req.ParentMode)
				}
			}
		}

		sessionsAPI := nodev1connect.NewSessionServiceClient(c)
		title := strings.TrimSpace(req.Title)
		if title == "" {
			line, _, _ := strings.Cut(strings.TrimSpace(req.Task), "\n")
			if r := []rune(line); len(r) > 48 {
				line = string(r[:48]) + "…"
			}
			title = line
		}
		initialText := req.Task
		if req.Watch {
			initialText = ""
		}
		created, err := sessionsAPI.CreateSession(ctx, &nodev1.CreateSessionRequest{
			Workspace: targetWS,
			Agent:     req.Agent,
			Model:     model,
			Mode:      mode,
			Title:     title,
			Text:      initialText,
			Parent: &nodev1.SessionParent{
				NodeId:   fromNodeID,
				Session:  req.CallerSession,
				HopCount: int32(req.CallerHop + 1),
			},
			WorktreeBranch: req.WorktreeBranch,
			WorktreeBase:   req.WorktreeBase,
		})
		if err != nil {
			return nil, err
		}
		out := orch.DelegateStartResponse{
			NodeID:         req.TargetNode,
			Session:        created.Session.Name,
			Title:          created.Session.Title,
			Agent:          created.Session.Agent,
			Model:          created.Session.Model,
			Mode:           created.Session.Mode,
			Workspace:      created.Session.Workspace,
			WorktreePath:   created.Session.WorktreePath,
			WorktreeBranch: created.Session.WorktreeBranch,
		}
		if req.Watch {
			sendRes, err := sessionsAPI.SendMessage(ctx, &nodev1.SendMessageRequest{
				Session: created.Session.Name,
				Text:    req.Task,
			})
			if err != nil {
				return nil, err
			}
			wres, werr := sessionsAPI.WatchSession(ctx, &nodev1.WatchSessionRequest{
				Session:       created.Session.Name,
				NotifyNodeId:  fromNodeID,
				NotifySession: req.CallerSession,
				Note:          req.Note,
				ArmedTurn:     sendRes.TurnSeq,
			})
			if werr != nil {
				return nil, werr
			}
			out.WatchID = wres.WatchId
			out.WatchState = orch.WatchStateString(wres.State)
		}
		return json.Marshal(out)

	case orch.MethodThreadList:
		var req orch.ThreadListRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		list, err := nodev1connect.NewSessionServiceClient(c).ListSessions(ctx, &nodev1.ListSessionsRequest{})
		if err != nil {
			return nil, err
		}
		out := orch.ThreadListResponse{}
		for _, s := range list.Sessions {
			if s.ArchiveTime != nil {
				continue
			}
			if req.ParentSession != "" && s.GetParent().GetSession() != req.ParentSession {
				continue
			}
			out.Threads = append(out.Threads, orch.ThreadListItem{
				NodeID:         req.TargetNode,
				Session:        s.Name,
				Title:          s.Title,
				Agent:          s.Agent,
				Workspace:      s.Workspace,
				State:          orch.SessionStateString(s.State),
				Attention:      s.Attention,
				ParentNodeID:   s.GetParent().GetNodeId(),
				ParentSession:  s.GetParent().GetSession(),
				WorktreeBranch: s.WorktreeBranch,
			})
		}
		return json.Marshal(out)

	case orch.MethodThreadRead:
		var req orch.ThreadReadRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		sum, err := nodev1connect.NewSessionServiceClient(c).ReadSessionSummary(ctx, &nodev1.ReadSessionSummaryRequest{
			Session:         req.Session,
			IncludeMessages: req.IncludeMessages,
			FromTurn:        req.FromTurn,
			ToTurn:          req.ToTurn,
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.ConvertSummary(req.TargetNode, sum))

	case orch.MethodThreadSend:
		var req orch.ThreadSendRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		api := nodev1connect.NewSessionServiceClient(c)
		if req.Interrupt {
			_, _ = api.Interrupt(ctx, &nodev1.InterruptRequest{Session: req.Session})
			deadline := time.Now().Add(30 * time.Second)
			idle := false
			for time.Now().Before(deadline) {
				v, verr := api.ReadSessionSummary(ctx, &nodev1.ReadSessionSummaryRequest{Session: req.Session})
				if verr != nil {
					return nil, verr
				}
				if v.Session.State != nodev1.SessionState_SESSION_STATE_RUNNING {
					idle = true
					break
				}
				select {
				case <-time.After(80 * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if !idle {
				return nil, connect.NewError(connect.CodeDeadlineExceeded, l10n.T("Timed out waiting for the remote session to stop"))
			}
		}
		sendRes, err := api.SendMessage(ctx, &nodev1.SendMessageRequest{Session: req.Session, Text: req.Text})
		if err != nil {
			return nil, err
		}
		out := orch.ThreadSendResponse{NodeID: req.TargetNode, Session: req.Session}
		if req.Watch {
			wres, werr := api.WatchSession(ctx, &nodev1.WatchSessionRequest{
				Session:       req.Session,
				NotifyNodeId:  fromNodeID,
				NotifySession: req.CallerSession,
				Note:          req.Note,
				ArmedTurn:     sendRes.TurnSeq,
			})
			if werr != nil {
				return nil, werr
			}
			out.WatchID = wres.WatchId
			out.WatchState = orch.WatchStateString(wres.State)
		}
		return json.Marshal(out)

	case orch.MethodThreadAnswer:
		var req orch.ThreadAnswerRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		var answers []*nodev1.QuestionAnswer
		for _, a := range req.Answers {
			answers = append(answers, &nodev1.QuestionAnswer{Answer: a})
		}
		if _, err := nodev1connect.NewSessionServiceClient(c).AnswerPrompt(ctx, &nodev1.AnswerPromptRequest{
			Session: req.Session,
			Item:    req.ItemID,
			Option:  req.Option,
			Text:    req.Text,
			Answers: answers,
		}); err != nil {
			return nil, err
		}
		return json.Marshal(orch.ThreadAnswerResponse{OK: true})

	case orch.MethodThreadCancel:
		var req orch.ThreadCancelRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		if _, err := nodev1connect.NewSessionServiceClient(c).Interrupt(ctx, &nodev1.InterruptRequest{Session: req.Session}); err != nil {
			return nil, err
		}
		return json.Marshal(orch.ThreadCancelResponse{OK: true})

	case orch.MethodThreadArchive:
		var req orch.ThreadArchiveRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if strings.TrimSpace(req.Session) == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("session can't be empty"))
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		api := nodev1connect.NewSessionServiceClient(c)
		sum, err := api.ReadSessionSummary(ctx, &nodev1.ReadSessionSummaryRequest{Session: req.Session})
		if err != nil {
			return nil, err
		}
		p := sum.Session.GetParent()
		if p == nil || p.NodeId != fromNodeID || p.Session != req.CallerSession {
			return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("Only child sessions spawned by this session can be archived"))
		}
		if sum.Session.State == nodev1.SessionState_SESSION_STATE_RUNNING {
			return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("The child session is still running; wait for it to finish or stop it with thread cancel before archiving"))
		}
		if _, err := api.UnwatchSession(ctx, &nodev1.UnwatchSessionRequest{
			Session:       req.Session,
			NotifyNodeId:  fromNodeID,
			NotifySession: req.CallerSession,
		}); err != nil {
			return nil, err
		}
		if sum.Session.ArchiveTime == nil {
			archived := true
			if _, err := api.UpdateSession(ctx, &nodev1.UpdateSessionRequest{
				Name:     req.Session,
				Archived: &archived,
			}); err != nil {
				return nil, err
			}
		}
		return json.Marshal(orch.ThreadArchiveResponse{
			NodeID:   req.TargetNode,
			Session:  req.Session,
			Archived: true,
		})

	case orch.MethodThreadWatch:
		var req orch.ThreadWatchRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		wres, err := nodev1connect.NewSessionServiceClient(c).WatchSession(ctx, &nodev1.WatchSessionRequest{
			Session:       req.Session,
			NotifyNodeId:  fromNodeID,
			NotifySession: req.CallerSession,
			Note:          req.Note,
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.ThreadWatchResponse{
			WatchID:          wres.WatchId,
			State:            orch.WatchStateString(wres.State),
			Outcome:          orch.WatchOutcomeString(wres.Outcome),
			PendingQuestions: orch.ConvertPendingQuestions(wres.PendingQuestions),
		})

	case orch.MethodThreadUnwatch:
		var req orch.ThreadUnwatchRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		ures, err := nodev1connect.NewSessionServiceClient(c).UnwatchSession(ctx, &nodev1.UnwatchSessionRequest{
			WatchId:       req.WatchID,
			Session:       req.Session,
			NotifyNodeId:  fromNodeID,
			NotifySession: req.CallerSession,
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.ThreadUnwatchResponse{Removed: ures.Removed})

	case orch.MethodThreadWatches:
		var req orch.ThreadWatchesRequest
		_ = json.Unmarshal(payload, &req)
		all := h.nodes.List()
		var (
			mu  sync.Mutex
			wg  sync.WaitGroup
			out orch.ThreadWatchesResponse
		)
		for _, n := range all {
			if n.State != hubv1.NodeState_NODE_STATE_ONLINE {
				continue
			}
			nodeID := strings.TrimPrefix(n.Name, "nodes/")
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				c, err := h.nodes.Client(id)
				if err != nil {
					return
				}
				res, err := nodev1connect.NewSessionServiceClient(c).ListWatches(ctx, &nodev1.ListWatchesRequest{
					NotifySession: req.CallerSession,
				})
				if err != nil {
					return
				}
				mu.Lock()
				for _, w := range res.Watches {
					if w.NotifyNodeId != "" && w.NotifyNodeId != fromNodeID {
						continue
					}
					out.Watches = append(out.Watches, orch.ConvertWatchRecord(id, w))
				}
				mu.Unlock()
			}(nodeID)
		}
		wg.Wait()
		return json.Marshal(out)

	case orch.MethodWatchDeliver:
		var req orch.WatchDeliverRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid callback request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		var cbs []*nodev1.WatchCallback
		for _, cb := range req.Callbacks {
			cbs = append(cbs, &nodev1.WatchCallback{
				NodeId:  cb.NodeID,
				Session: cb.Session,
				Title:   cb.Title,
				Agent:   cb.Agent,
				Outcome: nodev1.WatchOutcome(cb.Outcome),
				Note:    cb.Note,
				Detail:  cb.Detail,
			})
		}
		res, err := nodev1connect.NewSessionServiceClient(c).DeliverWatchNotice(ctx, &nodev1.DeliverWatchNoticeRequest{
			Session:   req.TargetSession,
			Callbacks: cbs,
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.WatchDeliverResponse{Busy: res.Busy})

	case orch.MethodFileList,
		orch.MethodFileSearch,
		orch.MethodFileRead,
		orch.MethodFilePull,
		orch.MethodFilePush:
		return h.handleBridgeFileCall(ctx, fromNodeID, method, payload)

	default:
		return nil, connect.Errorf(connect.CodeNotFound, "unknown bridge method %q", method)
	}
}
