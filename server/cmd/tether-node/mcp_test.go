package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/kheesu/tether/server/internal/orch"
)

func TestMCPServerRoundTrip(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tether_nodes","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tether_delegate_start","arguments":{"agent":"codex","task":"run tests","watch":true}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"tether_thread_cancel","arguments":{"ref":"vps-89/sessions/s9"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"tether_thread_unwatch","arguments":{"ref":"vps-89/sessions/s9"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"tether_discuss_start","arguments":{"preset":"committee","topic":"compare A vs B","participants":[{"agent":"claude"},{"agent":"codex"}],"watch":true}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"tether_discuss_read","arguments":{"ref":"sessions/d1"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"tether_thread_archive","arguments":{"ref":"vps-89/sessions/s9"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"tether_file_pull","arguments":{"node":"vps-89","workspace":"workspaces/w1","path":"paper/main.tex","dest":"main.tex","force":true}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"tether_file_push","arguments":{"path":"figures","node":"vps-89","workspace":"workspaces/w1"}}}`,
	}, "\n") + "\n"

	var (
		mu     sync.Mutex
		called []string
	)
	invoke := func(ctx context.Context, method string, body any, out any) error {
		mu.Lock()
		called = append(called, method)
		mu.Unlock()
		switch method {
		case orch.MethodNodesList:
			*(out.(*orch.NodesListResponse)) = orch.NodesListResponse{
				LocalNodeID: "local",
				Nodes:       []orch.NodeSummary{{ID: "local", Title: "Mac mini", Online: true}},
			}
			return nil
		case orch.MethodDelegateStart:
			req := body.(orch.DelegateStartRequest)
			if req.Agent != "codex" || req.Task != "run tests" || !req.Watch {
				t.Errorf("unexpected delegate req: %+v", req)
			}
			*(out.(*orch.DelegateStartResponse)) = orch.DelegateStartResponse{
				NodeID: "local", Session: "sessions/c1", Agent: "codex", WatchState: "watching",
			}
			return nil
		case orch.MethodThreadCancel:
			return errors.New("session not running")
		case orch.MethodThreadArchive:
			req := body.(orch.ThreadArchiveRequest)
			if req.TargetNode != "vps-89" || req.Session != "sessions/s9" {
				t.Errorf("unexpected archive req: %+v", req)
			}
			*(out.(*orch.ThreadArchiveResponse)) = orch.ThreadArchiveResponse{NodeID: "vps-89", Session: "sessions/s9", Archived: true}
			return nil
		case orch.MethodThreadUnwatch:
			req := body.(orch.ThreadUnwatchRequest)
			if req.TargetNode != "vps-89" || req.Session != "sessions/s9" {
				t.Errorf("unexpected unwatch req: %+v", req)
			}
			*(out.(*orch.ThreadUnwatchResponse)) = orch.ThreadUnwatchResponse{Removed: true}
			return nil
		case orch.MethodDiscussStart:
			req := body.(orch.DiscussStartRequest)
			if req.Preset != "committee" || len(req.Participants) != 2 || !req.Watch {
				t.Errorf("unexpected discuss.start req: %+v", req)
			}
			*(out.(*orch.DiscussStartResponse)) = orch.DiscussStartResponse{
				NodeID: "local", Session: "sessions/d1", Preset: "committee", WatchState: "watching",
			}
			return nil
		case orch.MethodDiscussRead:
			req := body.(orch.DiscussReadRequest)
			if req.Session != "sessions/d1" {
				t.Errorf("unexpected discuss.read req: %+v", req)
			}
			*(out.(*orch.DiscussReadResponse)) = orch.DiscussReadResponse{
				NodeID: "local", Session: "sessions/d1", Preset: "committee", State: "idle", Synthesis: "final answer",
			}
			return nil
		case orch.MethodFilePull:
			req := body.(orch.FilePullRequest)
			if req.SourceNode != "vps-89" || req.SourceWorkspace != "workspaces/w1" || req.SourcePath != "paper/main.tex" || req.DestPath != "main.tex" || !req.Force {
				t.Errorf("unexpected file.pull req: %+v", req)
			}
			*(out.(*orch.FileTransferResponse)) = orch.FileTransferResponse{
				Kind: "file", SourceNode: "vps-89", SourceWorkspace: "workspaces/w1", SourcePath: "paper/main.tex",
				TargetNode: "local", DestPath: "main.tex", FilesCopied: 1, BytesCopied: 42,
			}
			return nil
		case orch.MethodFilePush:
			req := body.(orch.FilePushRequest)
			if req.SourcePath != "figures" || req.TargetNode != "vps-89" || req.TargetWorkspace != "workspaces/w1" {
				t.Errorf("unexpected file.push req: %+v", req)
			}
			*(out.(*orch.FileTransferResponse)) = orch.FileTransferResponse{
				Kind: "dir", SourcePath: "figures", TargetNode: "vps-89", TargetWorkspace: "workspaces/w1",
				DestPath: "figures", FilesCopied: 3, BytesCopied: 1024,
			}
			return nil
		default:
			t.Errorf("unexpected method %s", method)
			return nil
		}
	}

	var out bytes.Buffer
	if err := runMCPServer(context.Background(), strings.NewReader(input), &out, invoke); err != nil {
		t.Fatalf("runMCPServer: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 11 {
		t.Fatalf("got %d responses, want 11:\n%s", len(lines), out.String())
	}
	if len(called) != 9 {
		t.Fatalf("called = %v", called)
	}
	byID := map[string]string{}
	for _, line := range lines {
		var env struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatal(err)
		}
		byID[string(env.ID)] = line
	}
	// Verify tools/list returns all 21 tools (12 thread/delegate + 4 discuss + 5 file).
	var listResp struct {
		Result struct {
			Tools []mcpTool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(byID["2"]), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 21 {
		t.Fatalf("tools count = %d, want 21", len(listResp.Result.Tools))
	}
	// Verify error tool call sets isError: true cleanly.
	var errResp struct {
		Result mcpCallResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(byID["5"]), &errResp); err != nil {
		t.Fatal(err)
	}
	if !errResp.Result.IsError || !strings.Contains(errResp.Result.Content[0].Text, "session not running") {
		t.Fatalf("errResp = %+v", errResp.Result)
	}
}
