package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/internal/version"
)

const mcpProtocolVersion = "2024-11-05"

type orchInvoker func(ctx context.Context, method string, body any, out any) error

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type mcpTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpCallResult struct {
	Content []mcpTextContent `json:"content"`
	IsError bool             `json:"isError,omitempty"`
}

func runMCPServer(ctx context.Context, r io.Reader, w io.Writer, invoke orchInvoker) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var writeMu sync.Mutex
	var writeErr error
	writeResp := func(resp rpcResponse) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if writeErr != nil {
			return writeErr
		}
		if err := enc.Encode(resp); err != nil {
			writeErr = err
			return err
		}
		return nil
	}

	var wg sync.WaitGroup
	defer wg.Wait()

	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if err := writeResp(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			}); err != nil {
				return err
			}
			continue
		}
		// Notifications have no id and expect no response.
		if len(req.ID) == 0 || strings.TrimSpace(string(req.ID)) == "null" {
			continue
		}
		// Dispatch tools/call concurrently so long-running waits (tether_thread_wait)
		// never head-of-line block ping or parallel tool calls.
		if req.Method == "tools/call" {
			wg.Add(1)
			go func(r rpcRequest) {
				defer wg.Done()
				_ = writeResp(handleMCPRequest(ctx, r, invoke))
			}(req)
			continue
		}
		if err := writeResp(handleMCPRequest(ctx, req, invoke)); err != nil {
			return err
		}
	}
	wg.Wait()
	if writeErr != nil {
		return writeErr
	}
	return scanner.Err()
}

func handleMCPRequest(ctx context.Context, req rpcRequest, invoke orchInvoker) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "tether-orchestration",
					"version": version.Version,
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": mcpTools()},
		}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		res, err := dispatchMCPTool(ctx, params.Name, params.Arguments, invoke)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: mcpCallResult{
					Content: []mcpTextContent{{Type: "text", Text: err.Error()}},
					IsError: true,
				},
			}
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: mcpCallResult{
				Content: []mcpTextContent{{Type: "text", Text: string(raw)}},
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func dispatchMCPTool(ctx context.Context, name string, rawArgs json.RawMessage, invoke orchInvoker) (any, error) {
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	}
	switch name {
	case "tether_nodes":
		var res orch.NodesListResponse
		return res, invoke(ctx, orch.MethodNodesList, struct{}{}, &res)

	case "tether_delegate_start":
		var args struct {
			Agent          string `json:"agent"`
			Task           string `json:"task"`
			Node           string `json:"node"`
			Workspace      string `json:"workspace"`
			Model          string `json:"model"`
			Mode           string `json:"mode"`
			TaskName       string `json:"taskName"`
			WorktreeBranch string `json:"worktreeBranch"`
			WorktreeBase   string `json:"worktreeBase"`
			Watch          bool   `json:"watch"`
			Note           string `json:"note"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.DelegateStartResponse
		return res, invoke(ctx, orch.MethodDelegateStart, orch.DelegateStartRequest{
			TargetNode:      args.Node,
			TargetWorkspace: args.Workspace,
			Agent:           args.Agent,
			Model:           args.Model,
			Mode:            args.Mode,
			Title:           args.TaskName,
			Task:            args.Task,
			WorktreeBranch:  args.WorktreeBranch,
			WorktreeBase:    args.WorktreeBase,
			Watch:           args.Watch,
			Note:            args.Note,
		}, &res)

	case "tether_thread_list":
		var args struct {
			Node          string `json:"node"`
			ParentSession string `json:"parentSession"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.ThreadListResponse
		return res, invoke(ctx, orch.MethodThreadList, orch.ThreadListRequest{
			TargetNode:    args.Node,
			ParentSession: args.ParentSession,
		}, &res)

	case "tether_thread_read":
		var args struct {
			Ref             string `json:"ref"`
			IncludeMessages bool   `json:"includeMessages"`
			FromTurn        int32  `json:"fromTurn"`
			ToTurn          int32  `json:"toTurn"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := splitSessionRef(args.Ref)
		var res orch.ThreadReadResponse
		return res, invoke(ctx, orch.MethodThreadRead, orch.ThreadReadRequest{
			TargetNode:      nodeID,
			Session:         sess,
			IncludeMessages: args.IncludeMessages,
			FromTurn:        args.FromTurn,
			ToTurn:          args.ToTurn,
		}, &res)

	case "tether_thread_wait":
		var args struct {
			Ref        string `json:"ref"`
			TimeoutSec int    `json:"timeoutSec"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		timeout := 300 * time.Second
		if args.TimeoutSec > 0 {
			timeout = time.Duration(args.TimeoutSec) * time.Second
		}
		nodeID, sess := splitSessionRef(args.Ref)
		deadline := time.Now().Add(timeout)
		for {
			var res orch.ThreadReadResponse
			if err := invoke(ctx, orch.MethodThreadRead, orch.ThreadReadRequest{
				TargetNode: nodeID,
				Session:    sess,
			}, &res); err != nil {
				return nil, err
			}
			if res.State != "running" || len(res.PendingQuestions) > 0 {
				return res, nil
			}
			if time.Now().After(deadline) {
				return map[string]any{"timedOut": true, "session": res}, nil
			}
			select {
			case <-time.After(250 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

	case "tether_thread_send":
		var args struct {
			Ref       string `json:"ref"`
			Text      string `json:"text"`
			Interrupt bool   `json:"interrupt"`
			Watch     bool   `json:"watch"`
			Note      string `json:"note"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := splitSessionRef(args.Ref)
		var res orch.ThreadSendResponse
		return res, invoke(ctx, orch.MethodThreadSend, orch.ThreadSendRequest{
			TargetNode: nodeID,
			Session:    sess,
			Text:       args.Text,
			Interrupt:  args.Interrupt,
			Watch:      args.Watch,
			Note:       args.Note,
		}, &res)

	case "tether_thread_answer":
		var args struct {
			Ref     string     `json:"ref"`
			Item    string     `json:"item"`
			Option  string     `json:"option"`
			Text    string     `json:"text"`
			Answers [][]string `json:"answers"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := splitSessionRef(args.Ref)
		var res orch.ThreadAnswerResponse
		return res, invoke(ctx, orch.MethodThreadAnswer, orch.ThreadAnswerRequest{
			TargetNode: nodeID,
			Session:    sess,
			ItemID:     args.Item,
			Option:     args.Option,
			Text:       args.Text,
			Answers:    args.Answers,
		}, &res)

	case "tether_thread_cancel":
		var args struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := splitSessionRef(args.Ref)
		var res orch.ThreadCancelResponse
		return res, invoke(ctx, orch.MethodThreadCancel, orch.ThreadCancelRequest{
			TargetNode: nodeID,
			Session:    sess,
		}, &res)

	case "tether_thread_archive":
		var args struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := splitSessionRef(args.Ref)
		var res orch.ThreadArchiveResponse
		return res, invoke(ctx, orch.MethodThreadArchive, orch.ThreadArchiveRequest{
			TargetNode: nodeID,
			Session:    sess,
		}, &res)

	case "tether_thread_watch":
		var args struct {
			Ref  string `json:"ref"`
			Note string `json:"note"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := splitSessionRef(args.Ref)
		var res orch.ThreadWatchResponse
		return res, invoke(ctx, orch.MethodThreadWatch, orch.ThreadWatchRequest{
			TargetNode: nodeID,
			Session:    sess,
			Note:       args.Note,
		}, &res)

	case "tether_thread_unwatch":
		var args struct {
			Ref     string `json:"ref"`
			WatchID string `json:"watchId"`
			Node    string `json:"node"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		nodeID, sess := "", ""
		if args.Ref != "" {
			nodeID, sess = splitSessionRef(args.Ref)
		}
		if args.Node != "" {
			nodeID = args.Node
		}
		var res orch.ThreadUnwatchResponse
		return res, invoke(ctx, orch.MethodThreadUnwatch, orch.ThreadUnwatchRequest{
			TargetNode: nodeID,
			Session:    sess,
			WatchID:    args.WatchID,
		}, &res)

	case "tether_thread_watches":
		var res orch.ThreadWatchesResponse
		return res, invoke(ctx, orch.MethodThreadWatches, struct{}{}, &res)

	case "tether_discuss_start":
		var args struct {
			Preset             string                        `json:"preset"`
			Title              string                        `json:"title"`
			Topic              string                        `json:"topic"`
			Workspace          string                        `json:"workspace"`
			Participants       []orch.DiscussParticipantSpec `json:"participants"`
			MaxRounds          int32                         `json:"maxRounds"`
			MaxWallSeconds     int32                         `json:"maxWallSeconds"`
			MaxCostUSD         float64                       `json:"maxCostUsd"`
			ChairParticipantID string                        `json:"chairParticipantId"`
			Watch              bool                          `json:"watch"`
			Note               string                        `json:"note"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.DiscussStartResponse
		return res, invoke(ctx, orch.MethodDiscussStart, orch.DiscussStartRequest{
			TargetWorkspace:    args.Workspace,
			Title:              args.Title,
			Preset:             args.Preset,
			Topic:              args.Topic,
			Participants:       args.Participants,
			MaxRounds:          args.MaxRounds,
			MaxWallSeconds:     args.MaxWallSeconds,
			MaxCostUSD:         args.MaxCostUSD,
			ChairParticipantID: args.ChairParticipantID,
			Watch:              args.Watch,
			Note:               args.Note,
		}, &res)

	case "tether_discuss_post":
		var args struct {
			Ref       string `json:"ref"`
			Text      string `json:"text"`
			Steer     bool   `json:"steer"`
			Summarize bool   `json:"summarize"`
			Watch     bool   `json:"watch"`
			Note      string `json:"note"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		_, sess := splitSessionRef(args.Ref)
		var res orch.DiscussPostResponse
		return res, invoke(ctx, orch.MethodDiscussPost, orch.DiscussPostRequest{
			Session:   sess,
			Text:      args.Text,
			Steer:     args.Steer,
			Summarize: args.Summarize,
			Watch:     args.Watch,
			Note:      args.Note,
		}, &res)

	case "tether_discuss_read":
		var args struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		_, sess := splitSessionRef(args.Ref)
		var res orch.DiscussReadResponse
		return res, invoke(ctx, orch.MethodDiscussRead, orch.DiscussReadRequest{
			Session: sess,
		}, &res)

	case "tether_discuss_stop":
		var args struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		_, sess := splitSessionRef(args.Ref)
		var res orch.DiscussStopResponse
		return res, invoke(ctx, orch.MethodDiscussStop, orch.DiscussStopRequest{
			Session: sess,
		}, &res)

	case "tether_file_list":
		var args struct {
			Node      string `json:"node"`
			Workspace string `json:"workspace"`
			Path      string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.FileListResponse
		return res, invoke(ctx, orch.MethodFileList, orch.FileListRequest{
			TargetNode:      args.Node,
			TargetWorkspace: args.Workspace,
			Path:            args.Path,
		}, &res)

	case "tether_file_search":
		var args struct {
			Node      string `json:"node"`
			Workspace string `json:"workspace"`
			Query     string `json:"query"`
			Limit     int32  `json:"limit"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.FileSearchResponse
		return res, invoke(ctx, orch.MethodFileSearch, orch.FileSearchRequest{
			TargetNode:      args.Node,
			TargetWorkspace: args.Workspace,
			Query:           args.Query,
			Limit:           args.Limit,
		}, &res)

	case "tether_file_read":
		var args struct {
			Node      string `json:"node"`
			Workspace string `json:"workspace"`
			Path      string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.FileReadResponse
		return res, invoke(ctx, orch.MethodFileRead, orch.FileReadRequest{
			TargetNode:      args.Node,
			TargetWorkspace: args.Workspace,
			Path:            args.Path,
		}, &res)

	case "tether_file_pull":
		var args struct {
			Node      string `json:"node"`
			Workspace string `json:"workspace"`
			Path      string `json:"path"`
			Dest      string `json:"dest"`
			Force     bool   `json:"force"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.FileTransferResponse
		return res, invoke(ctx, orch.MethodFilePull, orch.FilePullRequest{
			SourceNode:      args.Node,
			SourceWorkspace: args.Workspace,
			SourcePath:      args.Path,
			DestPath:        args.Dest,
			Force:           args.Force,
		}, &res)

	case "tether_file_push":
		var args struct {
			Path      string `json:"path"`
			Node      string `json:"node"`
			Workspace string `json:"workspace"`
			Dest      string `json:"dest"`
			Force     bool   `json:"force"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return nil, err
		}
		var res orch.FileTransferResponse
		return res, invoke(ctx, orch.MethodFilePush, orch.FilePushRequest{
			SourcePath:      args.Path,
			TargetNode:      args.Node,
			TargetWorkspace: args.Workspace,
			DestPath:        args.Dest,
			Force:           args.Force,
		}, &res)

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func mcpTools() []mcpTool {
	obj := func(props map[string]any, req ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			m["required"] = req
		}
		return m
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	boolProp := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	intProp := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }

	return []mcpTool{
		{
			Name:        "tether_nodes",
			Description: "List online machines, workspaces, and available coding agents connected to the Tether hub.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "tether_delegate_start",
			Description: "Delegate a sub-task to a coding agent on the current node or a remote node (1-hop max), optionally in an isolated git worktree and with automatic completion watch.",
			InputSchema: obj(map[string]any{
				"agent":          str("Target agent id (e.g. claude, codex, antigravity, opencode, copilot)."),
				"task":           str("Self-contained task prompt for the delegated session."),
				"node":           str("Optional target node id from tether_nodes (defaults to current node)."),
				"workspace":      str("Optional target workspace resource name."),
				"model":          str("Optional model override."),
				"mode":           str("Optional permission mode override."),
				"taskName":       str("Short human-readable child session title."),
				"worktreeBranch": str("Optional git branch name to run the child inside an isolated worktree."),
				"worktreeBase":   str("Optional git base ref for the worktree (defaults to HEAD)."),
				"watch":          boolProp("Subscribe to the delegated turn until it ends; notifies on needs_input, stall, and completion without needing to re-watch."),
				"note":           str("Optional note included in the watch callback."),
			}, "agent", "task"),
		},
		{
			Name:        "tether_thread_list",
			Description: "List sessions on this node or a target node, optionally filtered by parent session.",
			InputSchema: obj(map[string]any{
				"node":          str("Optional target node id."),
				"parentSession": str("Optional parent session resource name."),
			}),
		},
		{
			Name:        "tether_thread_read",
			Description: "Read a session's latest result, pending questions, or a 1-based turn range.",
			InputSchema: obj(map[string]any{
				"ref":             str("Session reference (sessions/<id> or <node>/sessions/<id>)."),
				"includeMessages": boolProp("When true, include turn-by-turn messages."),
				"fromTurn":        intProp("Optional 1-based start turn."),
				"toTurn":          intProp("Optional 1-based end turn."),
			}, "ref"),
		},
		{
			Name:        "tether_thread_wait",
			Description: "Wait for a delegated session to reach idle/failed/needs-input state.",
			InputSchema: obj(map[string]any{
				"ref":        str("Session reference (sessions/<id> or <node>/sessions/<id>)."),
				"timeoutSec": intProp("Maximum seconds to wait (default 300)."),
			}, "ref"),
		},
		{
			Name:        "tether_thread_send",
			Description: "Send a follow-up message to a delegated session.",
			InputSchema: obj(map[string]any{
				"ref":       str("Session reference."),
				"text":      str("Follow-up instructions."),
				"interrupt": boolProp("Interrupt an active turn before sending."),
				"watch":     boolProp("Subscribe until this turn finishes; stays active across intermediate needs_input and stall notifications."),
				"note":      str("Optional note included in the watch callback."),
			}, "ref", "text"),
		},
		{
			Name:        "tether_thread_answer",
			Description: "Answer a pending approval, plan, or question prompt on a delegated session.",
			InputSchema: obj(map[string]any{
				"ref":    str("Session reference."),
				"item":   str("Pending prompt item id."),
				"option": str("Optional chosen option id; omit to select the primary allow/submit option automatically."),
				"text":   str("Optional free-form answer or rejection reason text."),
				"answers": map[string]any{
					"type":        "array",
					"description": "Structured answers for question prompts (one array of chosen labels/strings per question).",
					"items": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"},
					},
				},
			}, "ref", "item"),
		},
		{
			Name:        "tether_thread_cancel",
			Description: "Interrupt a running turn on a delegated session.",
			InputSchema: obj(map[string]any{
				"ref": str("Session reference."),
			}, "ref"),
		},
		{
			Name:        "tether_thread_archive",
			Description: "Archive a finished child session spawned by this session and release its idle agent process.",
			InputSchema: obj(map[string]any{
				"ref": str("Session reference (sessions/<id> or <node>/sessions/<id>)."),
			}, "ref"),
		},
		{
			Name:        "tether_thread_watch",
			Description: "Subscribe to a session's active turn until completion (intermediate needs_input and stall notices do not consume the watch).",
			InputSchema: obj(map[string]any{
				"ref":  str("Session reference."),
				"note": str("Optional callback note."),
			}, "ref"),
		},
		{
			Name:        "tether_thread_unwatch",
			Description: "Cancel an active or undeliverable watch subscription by session reference or watchId.",
			InputSchema: obj(map[string]any{
				"ref":     str("Session reference (sessions/<id> or <node>/sessions/<id>)."),
				"watchId": str("Optional watch id to cancel directly."),
				"node":    str("Optional target node id when cancelling by watchId on a remote node."),
			}),
		},
		{
			Name:        "tether_thread_watches",
			Description: "List active delegation watches registered by this session.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "tether_discuss_start",
			Description: "Start a multi-agent discussion room on the current node with a deterministic moderator (blind round -> cross-examine -> chair synthesis). All participants default to read-only.",
			InputSchema: obj(map[string]any{
				"preset":             str("Discussion mode id (default: committee; see `discuss modes`)."),
				"title":              str("Optional human-readable discussion title."),
				"topic":              str("Topic or question to discuss."),
				"workspace":          str("Optional workspace resource name (defaults to caller's workspace)."),
				"maxRounds":          intProp("Optional max non-synthesis rounds (0 uses preset default)."),
				"maxWallSeconds":     intProp("Optional wall-clock budget in seconds."),
				"maxCostUsd":         map[string]any{"type": "number", "description": "Optional USD cost cap."},
				"chairParticipantId": str("Optional chair participant id."),
				"watch":              boolProp("Subscribe until the discussion finishes (notifies on needs_input, stall, and completion)."),
				"note":               str("Optional note included in the watch callback."),
				"participants": map[string]any{
					"type":        "array",
					"description": "Participants on this node (minimum 2).",
					"items": obj(map[string]any{
						"id":                str("Optional participant id (e.g. p1)."),
						"name":              str("Optional display name and @mention alias."),
						"agent":             str("Agent id (e.g. claude, codex, antigravity, opencode, copilot)."),
						"model":             str("Optional model override."),
						"mode":              str("Optional permission mode override (defaults to read-only)."),
						"role":              str("Optional role id defined by the discussion mode."),
						"customInstruction": str("Optional custom stance or focus instruction."),
					}, "agent"),
				},
			}, "topic", "participants"),
		},
		{
			Name:        "tether_discuss_post",
			Description: "Post a follow-up, mid-round steer, @mention, or immediate synthesis request to a discussion room.",
			InputSchema: obj(map[string]any{
				"ref":       str("Discussion room session reference (sessions/<id>)."),
				"text":      str("Message text (supports @participant mentions)."),
				"steer":     boolProp("Inject into the next round while running."),
				"summarize": boolProp("Immediately stop remaining rounds and trigger chair synthesis."),
				"watch":     boolProp("Subscribe until the discussion turn finishes."),
				"note":      str("Optional callback note."),
			}, "ref"),
		},
		{
			Name:        "tether_discuss_read",
			Description: "Read a discussion room's state, participants, structured entries (with stance/confidence/status), chair synthesis, and pending questions.",
			InputSchema: obj(map[string]any{
				"ref": str("Discussion room session reference (sessions/<id>)."),
			}, "ref"),
		},
		{
			Name:        "tether_discuss_stop",
			Description: "Stop an active discussion room turn.",
			InputSchema: obj(map[string]any{
				"ref": str("Discussion room session reference (sessions/<id>)."),
			}, "ref"),
		},
		{
			Name:        "tether_file_list",
			Description: "List files and directories in any workspace on this machine or a remote node connected to the Tether hub.",
			InputSchema: obj(map[string]any{
				"node":      str("Optional target node id (defaults to current node)."),
				"workspace": str("Optional workspace resource name (workspaces/<id>)."),
				"path":      str("Optional directory path relative to the workspace root."),
			}),
		},
		{
			Name:        "tether_file_search",
			Description: "Fuzzy-search file paths in any workspace on this machine or a remote node.",
			InputSchema: obj(map[string]any{
				"node":      str("Optional target node id (defaults to current node)."),
				"workspace": str("Optional workspace resource name (workspaces/<id>)."),
				"query":     str("Fuzzy path query string."),
				"limit":     intProp("Optional max matches (default 50)."),
			}, "query"),
		},
		{
			Name:        "tether_file_read",
			Description: "Read a text file (up to 1 MiB) from any workspace on this machine or a remote node without spawning a remote agent.",
			InputSchema: obj(map[string]any{
				"node":      str("Optional target node id (defaults to current node)."),
				"workspace": str("Optional workspace resource name (workspaces/<id>)."),
				"path":      str("File path relative to the workspace root."),
			}, "path"),
		},
		{
			Name:        "tether_file_pull",
			Description: "Copy a file or directory (text or binary) from another workspace or machine into the current session's workspace or worktree. Requires no approval.",
			InputSchema: obj(map[string]any{
				"node":      str("Optional source node id (defaults to current node)."),
				"workspace": str("Optional source workspace resource name (workspaces/<id>)."),
				"path":      str("Source file or directory path relative to the source workspace ('.' for the whole workspace)."),
				"dest":      str("Optional destination path in the current workspace (defaults to the source base name)."),
				"force":     boolProp("Overwrite existing files at the destination."),
			}, "path"),
		},
		{
			Name:        "tether_file_push",
			Description: "Copy a file or directory from the current session's workspace or worktree into another workspace or machine. Pushing to a different machine follows the configured remote file write policy (prompts the user for approval by default).",
			InputSchema: obj(map[string]any{
				"path":      str("Source file or directory path relative to the current workspace."),
				"node":      str("Optional target node id (defaults to current node)."),
				"workspace": str("Optional target workspace resource name (workspaces/<id>)."),
				"dest":      str("Optional destination path in the target workspace (defaults to the source base name)."),
				"force":     boolProp("Overwrite existing files at the destination."),
			}, "path"),
		},
	}
}
