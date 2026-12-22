package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/net/http2"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub/nodes"
	hubstore "github.com/kheesu/tether/server/hub/store"
	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/node"
)

type realNodePipeDialer struct{ handler http.Handler }

func (d realNodePipeDialer) Transport() string { return "pipe" }
func (d realNodePipeDialer) Reset()            {}

func (d realNodePipeDialer) Dial(_ context.Context, _ func(string)) (*nodes.Link, error) {
	clientConn, serverConn := net.Pipe()
	h2s := &http2.Server{}
	go h2s.ServeConn(serverConn, &http2.ServeConnOpts{Handler: d.handler})
	return &nodes.Link{Conn: clientConn}, nil
}

func TestCrossNodeFileAccessAndWritePolicies(t *testing.T) {
	ctx := t.Context()

	// Start two real nodes connected to a real hub via in-memory pipes.
	nodeA, err := node.Open(ctx, node.Layout{Root: filepath.Join(t.TempDir(), "node-a")}, func() {})
	if err != nil {
		t.Fatalf("nodeA: %v", err)
	}
	t.Cleanup(func() { _ = nodeA.Close() })

	nodeB, err := node.Open(ctx, node.Layout{Root: filepath.Join(t.TempDir(), "node-b")}, func() {})
	if err != nil {
		t.Fatalf("nodeB: %v", err)
	}
	t.Cleanup(func() { _ = nodeB.Close() })

	hst, err := hubstore.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hst.Close() })

	online := make(chan string, 4)
	var h *Hub
	reg := nodes.NewRegistry(func(ev *hubv1.Event) {
		if n := ev.GetNode().GetNode(); n != nil && n.State == hubv1.NodeState_NODE_STATE_ONLINE {
			online <- n.Name
		}
	}, nil)
	t.Cleanup(reg.Close)
	h = &Hub{store: hst, nodes: reg}
	reg.SetBridgeHandler(h.handleBridgeCall)

	reg.Add(ctx, "node-a", "Laptop", realNodePipeDialer{handler: nodeA.Handler()})
	reg.Add(ctx, "node-b", "Lab Server", realNodePipeDialer{handler: nodeB.Handler()})

	seen := map[string]bool{}
	deadline := time.After(5 * time.Second)
	for len(seen) < 2 {
		select {
		case name := <-online:
			seen[name] = true
		case <-deadline:
			t.Fatalf("nodes did not come online: %v", seen)
		}
	}

	// Verify external proxy blocks /internal/transfer/* with 403.
	proxyRec := httptest.NewRecorder()
	proxyReq := httptest.NewRequest(http.MethodGet, "/nodes/node-b/internal/transfer/export?workspace=workspaces/x&path=main.tex", nil)
	reg.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusForbidden {
		t.Fatalf("external /internal/transfer/export status = %d, want 403", proxyRec.Code)
	}

	// Create workspaces on nodeA (wsA1, wsA2) and nodeB (wsB).
	wsADir1 := t.TempDir()
	wsADir2 := t.TempDir()
	wsBDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(wsBDir, "paper", "figures"), 0o755); err != nil {
		t.Fatal(err)
	}
	mainTex := "\\documentclass{article}\n\\title{Remote Paper}\n"
	if err := os.WriteFile(filepath.Join(wsBDir, "paper", "main.tex"), []byte(mainTex), 0o644); err != nil {
		t.Fatal(err)
	}
	figBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x42}
	if err := os.WriteFile(filepath.Join(wsBDir, "paper", "figures", "plot.png"), figBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsBDir, "paper", "figures", "caption.tex"), []byte("Figure 1"), 0o644); err != nil {
		t.Fatal(err)
	}

	clientA, err := reg.Client("node-a")
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := reg.Client("node-b")
	if err != nil {
		t.Fatal(err)
	}
	wsA1Res, err := nodev1connect.NewWorkspaceServiceClient(clientA).CreateWorkspace(ctx, &nodev1.CreateWorkspaceRequest{Path: wsADir1, Title: "local-paper"})
	if err != nil {
		t.Fatal(err)
	}
	wsA2Res, err := nodev1connect.NewWorkspaceServiceClient(clientA).CreateWorkspace(ctx, &nodev1.CreateWorkspaceRequest{Path: wsADir2, Title: "local-scratch"})
	if err != nil {
		t.Fatal(err)
	}
	wsBRes, err := nodev1connect.NewWorkspaceServiceClient(clientB).CreateWorkspace(ctx, &nodev1.CreateWorkspaceRequest{Path: wsBDir, Title: "remote-paper"})
	if err != nil {
		t.Fatal(err)
	}
	wsA1 := wsA1Res.Workspace.Name
	wsA2 := wsA2Res.Workspace.Name
	wsB := wsBRes.Workspace.Name

	// Create a caller session on nodeA in wsA1 and mint its orch token.
	sessAClient := nodev1connect.NewSessionServiceClient(clientA)
	created, err := sessAClient.CreateSession(ctx, &nodev1.CreateSessionRequest{
		Workspace: wsA1,
		Agent:     "claude",
		Title:     "Caller",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessName := created.Session.Name
	token := nodeA.OrchToken(sessName, 0)

	callOrchA := func(method string, reqBody any, out any) (int, string, string) {
		raw, _ := json.Marshal(reqBody)
		req := httptest.NewRequest(http.MethodPost, "/internal/orch/"+method, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		nodeA.OrchHandler().ServeHTTP(rec, req)
		if rec.Code >= 200 && rec.Code < 300 {
			if out != nil {
				if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
					t.Fatalf("decode %s response: %v (body=%s)", method, err, rec.Body.String())
				}
			}
			return rec.Code, "", ""
		}
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, e.Code, e.Message
	}

	// 1. Cross-node file.list, file.search, and file.read require no approval.
	var listRes orch.FileListResponse
	if status, code, msg := callOrchA(orch.MethodFileList, orch.FileListRequest{
		TargetNode:      "node-b",
		TargetWorkspace: wsB,
		Path:            "paper",
	}, &listRes); status != http.StatusOK {
		t.Fatalf("file.list failed: %d %s %s", status, code, msg)
	}
	if len(listRes.Entries) != 2 {
		t.Fatalf("file.list entries = %+v, want 2 (figures + main.tex)", listRes.Entries)
	}

	var searchRes orch.FileSearchResponse
	if status, code, msg := callOrchA(orch.MethodFileSearch, orch.FileSearchRequest{
		TargetNode: "node-b", // sole workspace auto-selected!
		Query:      "main.tex",
	}, &searchRes); status != http.StatusOK {
		t.Fatalf("file.search failed: %d %s %s", status, code, msg)
	}
	if len(searchRes.Matches) == 0 || searchRes.Matches[0].Path != "paper/main.tex" {
		t.Fatalf("file.search matches = %+v", searchRes.Matches)
	}

	var readRes orch.FileReadResponse
	if status, code, msg := callOrchA(orch.MethodFileRead, orch.FileReadRequest{
		TargetNode:      "node-b",
		TargetWorkspace: wsB,
		Path:            "paper/main.tex",
	}, &readRes); status != http.StatusOK {
		t.Fatalf("file.read failed: %d %s %s", status, code, msg)
	}
	if readRes.Text != mainTex {
		t.Fatalf("file.read text = %q, want %q", readRes.Text, mainTex)
	}

	// 2. Cross-node file.pull (single file + directory with binary file) requires no approval.
	var pullFileRes orch.FileTransferResponse
	if status, code, msg := callOrchA(orch.MethodFilePull, orch.FilePullRequest{
		SourceNode:      "node-b",
		SourceWorkspace: wsB,
		SourcePath:      "paper/main.tex",
	}, &pullFileRes); status != http.StatusOK {
		t.Fatalf("file.pull main.tex failed: %d %s %s", status, code, msg)
	}
	if pullFileRes.DestPath != "main.tex" || pullFileRes.FilesCopied != 1 {
		t.Fatalf("unexpected pullFileRes: %+v", pullFileRes)
	}
	if got, err := os.ReadFile(filepath.Join(wsADir1, "main.tex")); err != nil || string(got) != mainTex {
		t.Fatalf("pulled main.tex = %q, err=%v", got, err)
	}

	// Pulling again without --force fails with failed_precondition.
	if status, code, _ := callOrchA(orch.MethodFilePull, orch.FilePullRequest{
		SourceNode:      "node-b",
		SourceWorkspace: wsB,
		SourcePath:      "paper/main.tex",
	}, nil); status == http.StatusOK || code != "failed_precondition" {
		t.Fatalf("expected failed_precondition on pull overwrite without force, got status=%d code=%s", status, code)
	}

	// Pull whole directory paper/figures across nodes.
	var pullDirRes orch.FileTransferResponse
	if status, code, msg := callOrchA(orch.MethodFilePull, orch.FilePullRequest{
		SourceNode:      "node-b",
		SourceWorkspace: wsB,
		SourcePath:      "paper/figures",
	}, &pullDirRes); status != http.StatusOK {
		t.Fatalf("file.pull figures/ failed: %d %s %s", status, code, msg)
	}
	if pullDirRes.Kind != "dir" || pullDirRes.DestPath != "figures" || pullDirRes.FilesCopied != 2 {
		t.Fatalf("unexpected pullDirRes: %+v", pullDirRes)
	}
	if got, err := os.ReadFile(filepath.Join(wsADir1, "figures", "plot.png")); err != nil || !bytes.Equal(got, figBytes) {
		t.Fatalf("pulled plot.png mismatch: %x, err=%v", got, err)
	}

	// 3. Same-machine file.push (wsA1 -> wsA2 on node-a) requires no approval.
	var localPushRes orch.FileTransferResponse
	if status, code, msg := callOrchA(orch.MethodFilePush, orch.FilePushRequest{
		SourcePath:      "main.tex",
		TargetWorkspace: wsA2,
		DestPath:        "copy.tex",
	}, &localPushRes); status != http.StatusOK {
		t.Fatalf("same-machine file.push failed: %d %s %s", status, code, msg)
	}
	if got, err := os.ReadFile(filepath.Join(wsADir2, "copy.tex")); err != nil || string(got) != mainTex {
		t.Fatalf("wsA2 copy.tex = %q, err=%v", got, err)
	}

	type pushOutcome struct {
		status int
		code   string
		msg    string
		res    orch.FileTransferResponse
	}
	waitForPendingPrompt := func(doneCh <-chan pushOutcome) *nodev1.Item {
		t.Helper()
		end := time.Now().Add(3 * time.Second)
		for time.Now().Before(end) {
			select {
			case out := <-doneCh:
				t.Fatalf("push returned early before approval prompt: status=%d code=%s msg=%s res=%+v", out.status, out.code, out.msg, out.res)
			default:
			}
			view, err := sessAClient.GetSessionView(ctx, &nodev1.GetSessionViewRequest{Name: sessName})
			if err == nil {
				for _, it := range view.Items {
					if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
						return it
					}
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("timed out waiting for cross-machine write approval prompt")
		return nil
	}

	// 4. Cross-node file.push under default policy (PROMPT): prompts user, and Allow completes transfer.
	if err := os.WriteFile(filepath.Join(wsADir1, "draft.tex"), []byte("updated draft"), 0o644); err != nil {
		t.Fatal(err)
	}
	pushCh := make(chan pushOutcome, 1)
	go func() {
		var out pushOutcome
		out.status, out.code, out.msg = callOrchA(orch.MethodFilePush, orch.FilePushRequest{
			SourcePath:      "draft.tex",
			TargetNode:      "node-b",
			TargetWorkspace: wsB,
			DestPath:        "incoming/draft.tex",
		}, &out.res)
		pushCh <- out
	}()

	promptItem := waitForPendingPrompt(pushCh)
	if _, err := sessAClient.AnswerPrompt(ctx, &nodev1.AnswerPromptRequest{
		Session: sessName,
		Item:    promptItem.Id,
		Option:  "allow",
	}); err != nil {
		t.Fatalf("AnswerPrompt allow: %v", err)
	}
	gotPush := <-pushCh
	if gotPush.status != http.StatusOK {
		t.Fatalf("cross-node push after allow failed: %d %s %s", gotPush.status, gotPush.code, gotPush.msg)
	}
	if got, err := os.ReadFile(filepath.Join(wsBDir, "incoming", "draft.tex")); err != nil || string(got) != "updated draft" {
		t.Fatalf("remote draft.tex = %q, err=%v", got, err)
	}

	// 5. Cross-node file.push under PROMPT when user clicks Deny: returns permission_denied, writes nothing.
	pushDenyCh := make(chan pushOutcome, 1)
	go func() {
		var out pushOutcome
		out.status, out.code, out.msg = callOrchA(orch.MethodFilePush, orch.FilePushRequest{
			SourcePath:      "draft.tex",
			TargetNode:      "node-b",
			TargetWorkspace: wsB,
			DestPath:        "incoming/denied.tex",
		}, &out.res)
		pushDenyCh <- out
	}()
	promptItem = waitForPendingPrompt(pushDenyCh)
	if _, err := sessAClient.AnswerPrompt(ctx, &nodev1.AnswerPromptRequest{
		Session: sessName,
		Item:    promptItem.Id,
		Option:  "deny",
	}); err != nil {
		t.Fatalf("AnswerPrompt deny: %v", err)
	}
	gotDeny := <-pushDenyCh
	if gotDeny.status != http.StatusForbidden || gotDeny.code != "permission_denied" {
		t.Fatalf("expected permission_denied after deny, got %+v", gotDeny)
	}
	if _, err := os.Stat(filepath.Join(wsBDir, "incoming", "denied.tex")); !os.IsNotExist(err) {
		t.Fatalf("denied.tex should not exist on remote node, err=%v", err)
	}

	// 6. Configuring FleetConfig RemoteFileWritePolicy = ALLOW skips approval prompt completely.
	fleetSvc := fleetService{h: h}
	if _, err := fleetSvc.UpdateFleetConfig(ctx, &hubv1.UpdateFleetConfigRequest{
		Config: &nodev1.FleetConfig{
			RemoteFileWritePolicy: nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_ALLOW,
		},
	}); err != nil {
		t.Fatalf("UpdateFleetConfig ALLOW: %v", err)
	}
	var autoPushRes orch.FileTransferResponse
	if status, code, msg := callOrchA(orch.MethodFilePush, orch.FilePushRequest{
		SourcePath:      "figures",
		TargetNode:      "node-b",
		TargetWorkspace: wsB,
		DestPath:        "pushed-figures",
	}, &autoPushRes); status != http.StatusOK {
		t.Fatalf("cross-node dir push under ALLOW failed: %d %s %s", status, code, msg)
	}
	if autoPushRes.Kind != "dir" || autoPushRes.FilesCopied != 2 {
		t.Fatalf("unexpected autoPushRes: %+v", autoPushRes)
	}
	if got, err := os.ReadFile(filepath.Join(wsBDir, "pushed-figures", "plot.png")); err != nil || !bytes.Equal(got, figBytes) {
		t.Fatalf("remote pushed-figures/plot.png mismatch: %x, err=%v", got, err)
	}

	// 7. Configuring FleetConfig RemoteFileWritePolicy = DENY rejects immediately without prompting.
	if _, err := fleetSvc.UpdateFleetConfig(ctx, &hubv1.UpdateFleetConfigRequest{
		Config: &nodev1.FleetConfig{
			RemoteFileWritePolicy: nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_DENY,
		},
	}); err != nil {
		t.Fatalf("UpdateFleetConfig DENY: %v", err)
	}
	if status, code, _ := callOrchA(orch.MethodFilePush, orch.FilePushRequest{
		SourcePath:      "draft.tex",
		TargetNode:      "node-b",
		TargetWorkspace: wsB,
		DestPath:        "incoming/blocked.tex",
	}, nil); status != http.StatusForbidden || code != "permission_denied" {
		t.Fatalf("expected permission_denied under DENY policy, got status=%d code=%s", status, code)
	}
	// Reading and pulling still work even when writes to other machines are DENIED.
	if status, code, msg := callOrchA(orch.MethodFilePull, orch.FilePullRequest{
		SourceNode:      "node-b",
		SourceWorkspace: wsB,
		SourcePath:      "paper/main.tex",
		DestPath:        "main-again.tex",
	}, &pullFileRes); status != http.StatusOK {
		t.Fatalf("file.pull must still succeed under DENY write policy, got %d %s %s", status, code, msg)
	}

	// Verify connect error code check on unknown workspace.
	if status, code, _ := callOrchA(orch.MethodFileRead, orch.FileReadRequest{
		TargetNode:      "node-b",
		TargetWorkspace: "workspaces/does-not-exist",
		Path:            "paper/main.tex",
	}, nil); status == http.StatusOK || code != connect.CodeNotFound.String() {
		t.Fatalf("expected not_found for missing workspace, got status=%d code=%s", status, code)
	}
}
