package hub_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub"
	"github.com/kheesu/tether/server/internal/sockpath"
	"github.com/kheesu/tether/server/node"
	"github.com/kheesu/tether/server/node/target"
)

// TestReverseNodeEnrollSessionAndRevoke exercises the full phase-1 reverse
// enrollment lifecycle against a real hub over httptest:
//  1. Node joins interactively and prints the 6-digit code + hub fingerprint;
//  2. Owner sees NodeEnrollmentsChanged on the event stream and approves it;
//  3. Node writes entries.json (0600) and connects via /nodes-connect over WebSocket + h2c;
//  4. Client runs a fakeclaude session on the reverse node (including tool approval);
//  5. Owner removes the node; the hub closes the WS and the node enters REVOKED and backs off.
func TestReverseNodeEnrollSessionAndRevoke(t *testing.T) {
	testReverseLifecycle(t, false)
}

func TestReverseTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix relay")
	}
	testReverseLifecycle(t, true)
}

func testReverseLifecycle(t *testing.T, relay bool) {
	bin := tools(t)
	config := hub.Config{NoLocalNode: !relay}
	if relay {
		// The reverse daemon runs in this test binary. Advertise that exact
		// build so automatic updates do not replace the in-process test fixture.
		config.Dist.Dir = t.TempDir()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(exe, filepath.Join(config.Dist.Dir, "tether-node_"+runtime.GOOS+"_"+runtime.GOARCH)); err != nil {
			t.Fatal(err)
		}
	}
	th := startHub(t, bin, config)
	if relay {
		waitFor(t, th.events, "local node ready", nodeHello("nodes/"+th.local))
	}

	revLayout := node.Layout{Root: t.TempDir()}
	codeCh := make(chan string, 1)
	var joinOut bytes.Buffer

	joinDone := make(chan struct {
		cfg node.Entries
		err error
	}, 1)
	go func() {
		cfg, err := node.Join(th.ctx, revLayout, node.JoinOptions{
			HubURL: th.url,
			Title:  "Reverse Test Box",
			Out:    &joinOut,
			OnCode: func(code, _ string) {
				codeCh <- code
			},
		})
		joinDone <- struct {
			cfg node.Entries
			err error
		}{cfg, err}
	}()

	var code string
	select {
	case code = <-codeCh:
	case r := <-joinDone:
		t.Fatalf("Join returned early: err=%v out=%s", r.err, joinOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for enrollment code")
	}

	// Owner receives NodeEnrollmentsChanged with proven=true (and redacted code).
	var enrollmentID string
	waitFor(t, th.events, "proven node enrollment event", func(ev *hubv1.Event) bool {
		for _, e := range ev.GetNodeEnrollments().GetEnrollments() {
			if e.Title == "Reverse Test Box" && e.Proven {
				if e.Code != "" {
					t.Errorf("NodeEnrollmentsChanged leaked code %q to public event stream", e.Code)
				}
				enrollmentID = e.Enrollment
				return true
			}
		}
		return false
	})

	// Owner approves the node via NodeService, supplying the 6-digit code printed by the node.
	hubNodes := hubv1connect.NewNodeServiceClient(th.client(""))
	decRes, err := hubNodes.DecideNodeEnrollment(th.ctx, &hubv1.DecideNodeEnrollmentRequest{
		Enrollment: enrollmentID,
		Approve:    true,
		Code:       code,
	})
	if err != nil {
		t.Fatalf("DecideNodeEnrollment: %v", err)
	}
	if decRes.Node.State != hubv1.NodeState_NODE_STATE_OFFLINE {
		t.Fatalf("newly approved reverse node state = %v, want OFFLINE", decRes.Node.State)
	}

	var cfg node.Bootstrap
	select {
	case r := <-joinDone:
		if r.err != nil {
			t.Fatalf("Join failed: %v", r.err)
		}
		cfg = r.cfg.Bootstrap
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Join to finish")
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{revLayout.Key(), revLayout.Entries()} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", p, err)
			}
			if perm := st.Mode().Perm(); perm != 0o600 {
				t.Fatalf("%s permissions = %04o, want 0600", p, perm)
			}
		}
	}

	// Start in-process node + ReverseConnector so we can observe the REVOKED state directly.
	nodeCtx, cancelNode := context.WithCancel(th.ctx)
	t.Cleanup(cancelNode)
	n, err := node.Open(nodeCtx, revLayout, cancelNode)
	if err != nil {
		t.Fatalf("node.Open: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	key, _, err := node.LoadOrCreateNodeKey(revLayout.Key())
	if err != nil {
		t.Fatalf("LoadOrCreateNodeKey: %v", err)
	}
	revoked := make(chan struct{}, 1)
	connector := &node.ReverseConnector{
		Origin:     cfg.Origin,
		EntryKey:   cfg.PublicKey,
		NodeID:     cfg.NodeID,
		Key:        key,
		MinBackoff: 50 * time.Millisecond,
		MaxBackoff: 200 * time.Millisecond,
		OnState: func(st node.ConnectState, _ error) {
			if st == node.ConnectStateRevoked {
				select {
				case revoked <- struct{}{}:
				default:
				}
			}
		},
	}
	go connector.Run(nodeCtx, n.Handler())

	nodeName := "nodes/" + cfg.NodeID
	waitFor(t, th.events, "reverse node online", nodeOnline(nodeName))

	var dest *target.Node
	if relay {
		dest, err = target.OpenNode("node:"+cfg.NodeID, sockpath.Relay(th.cfg.Local.Root))
		if err != nil {
			t.Fatal(err)
		}
		defer dest.Close()
		if err = dest.Check(th.ctx); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		var out bytes.Buffer
		job, err := dest.Start(th.ctx, target.ExecSpec{Owner: "sessions/reverse", Dir: dir, Argv: []string{"sh", "-c", "printf managed"}, Stdout: &out})
		if err != nil {
			t.Fatal(err)
		}
		if err := job.Wait(); err != nil || out.String() != "managed" {
			t.Fatalf("reverse process %q: %v", out.String(), err)
		}
		local := th.client("/nodes/" + th.local)
		ws, err := nodev1connect.NewWorkspaceServiceClient(local).CreateWorkspace(th.ctx, &nodev1.CreateWorkspaceRequest{Target: dest.ID(), Path: dir})
		if err != nil {
			t.Fatal(err)
		}
		created, err := nodev1connect.NewSessionServiceClient(local).CreateSession(th.ctx, &nodev1.CreateSessionRequest{Workspace: ws.Workspace.Name, Agent: "claude", Text: "relay session"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, th.events, "MCP write", itemText("echo: relay session"))
		waitFor(t, th.events, "relay idle", sessionIdle(created.Session.Name))
		if data, e := os.ReadFile(filepath.Join(dir, "from-hub.txt")); e != nil || string(data) != "through MCP" {
			t.Fatalf("MCP output %q: %v", data, e)
		}
	}
	// Run a fakeclaude session on the reverse node through the hub.
	sessions := nodev1connect.NewSessionServiceClient(th.client("/nodes/" + cfg.NodeID))
	sessionName := createSession(t, th, cfg.NodeID, "please run on reverse node")

	var promptID string
	waitFor(t, th.events, "pending prompt on reverse node", func(ev *hubv1.Event) bool {
		ne := ev.GetNodeEvent()
		if ne == nil || ne.Node != nodeName {
			return false
		}
		for _, it := range ne.GetEvent().GetItems().GetUpsert() {
			if it.GetPrompt().GetState() == nodev1.PromptState_PROMPT_STATE_PENDING {
				promptID = it.Id
				return true
			}
		}
		return false
	})
	if _, err := sessions.AnswerPrompt(th.ctx, &nodev1.AnswerPromptRequest{
		Session: sessionName,
		Item:    promptID,
		Option:  "allow",
	}); err != nil {
		t.Fatalf("AnswerPrompt: %v", err)
	}
	waitFor(t, th.events, "idle session on reverse node", sessionIdle(sessionName))

	// Remove the reverse node: hub closes WS and the node enters REVOKED and backs off.
	if _, err := hubNodes.RemoveNode(th.ctx, &hubv1.RemoveNodeRequest{Name: nodeName}); err != nil {
		t.Fatalf("RemoveNode: %v", err)
	}
	waitFor(t, th.events, "node removed event", func(ev *hubv1.Event) bool {
		return ev.GetNodeRemoved().GetName() == nodeName
	})

	if relay && dest.Check(th.ctx) == nil {
		t.Fatal("removed destination remains reachable")
	}
	select {
	case <-revoked:
	case <-time.After(10 * time.Second):
		t.Fatal("reverse node connector did not enter REVOKED after RemoveNode")
	}
}
