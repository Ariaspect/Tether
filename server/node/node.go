// Package node is the per-machine daemon: it runs agent sessions and serves
// the tether.node.v1 API to the hub.
package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub/sshx"
	"github.com/kheesu/tether/server/internal/buildid"
	"github.com/kheesu/tether/server/internal/eventlog"
	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/browser"
	"github.com/kheesu/tether/server/node/files"
	"github.com/kheesu/tether/server/node/knowledge"
	"github.com/kheesu/tether/server/node/review"
	"github.com/kheesu/tether/server/node/session"
	"github.com/kheesu/tether/server/node/store"
	wstarget "github.com/kheesu/tether/server/node/target"
	"github.com/kheesu/tether/server/node/terminal"

	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/sockpath"
)

const (
	eventMaxBytes = 16 << 20
	eventMaxAge   = time.Hour
	// unsentAttachmentAge is how long an upload may wait for its message to
	// be sent before the node, when it starts, removes it.
	unsentAttachmentAge = 24 * time.Hour
)

type Node struct {
	processes wstarget.Processes
	layout    Layout
	stop      func()
	// targets are the machines of workspaces not on this node.
	targets *wstarget.Registry
	// forwards reach the servers of remote workspaces.
	forwards *portForwards
	// targetWatch checks that the machines of remote workspaces answer.
	targetWatch *targetWatch
	// restart is the program InstallBuild placed for main to switch to once
	// Serve returns.
	restart atomic.Pointer[string]
	// connectors keep the reverse connections to the entries
	// (decentralization-spec S9.2).
	connectors  *connectors
	roster      *nodeRoster
	info        *nodev1.NodeInfo
	store       *store.Store
	events      *eventlog.Log[*nodev1.Event]
	workspaces  *workspaces
	attachments *files.Attachments
	knowledge   *knowledge.Manager
	review      *review.Manager
	sessions    *session.Manager
	terminals   *terminal.Manager
	browser     *browser.Manager
	rateLimits  *rateLimits
	bridge      *controlBridge
	health      *healthSampler
	factories   map[string]factory
	settings    nodeSettings
	// plugins runs the services of enabled plugins.
	plugins *pluginHost
}

// Open loads the node's state from the layout. stop ends the daemon; the
// Shutdown RPC calls it.
func Open(ctx context.Context, layout Layout, stop func()) (*Node, error) {
	fs, order := factories(layout)
	return open(ctx, layout, stop, fs, order)
}

// open is Open with the agents' driver factories, in the order agents are
// presented.
func open(ctx context.Context, layout Layout, stop func(), fs map[string]factory, order []string) (*Node, error) {
	info, err := nodeInfo()
	if err != nil {
		return nil, err
	}
	key, spki, err := LoadOrCreateNodeKey(layout.Key())
	if err != nil {
		return nil, fmt.Errorf(l10n.T("Couldn't read the node key: %w"), err)
	}
	info.PublicKey = spki
	entries, err := loadEntries(layout)
	if err != nil {
		return nil, fmt.Errorf(l10n.T("Couldn't read the entry configuration: %w"), err)
	}
	st, err := store.Open(layout.DB())
	if err != nil {
		return nil, err
	}
	n := &Node{
		layout:      layout,
		stop:        stop,
		info:        info,
		store:       st,
		events:      eventlog.New(eventMaxBytes, eventMaxAge, func(ev *nodev1.Event) int { return proto.Size(ev) }),
		attachments: files.NewAttachments(layout.Attachments()),
		bridge:      newControlBridge(),
		factories:   fs,
		plugins:     newPluginHost(ctx, layout.PluginSocket(), layout.PluginData()),
	}
	n.review = review.NewManager(st, layout.ReviewBlobs(), n.publish, func(workspace string) (wstarget.Target, error) {
		t, _, err := n.workspaces.Place(workspace)
		return t, err
	})
	n.terminals = terminal.NewManager(n.publish)
	n.terminals.EnablePersistence(st, filepath.Join(filepath.Dir(layout.Socket()), "tmux.sock"))
	n.targets = wstarget.NewRegistry(&sshx.Client{ControlDir: layout.SSHControl()})
	n.targets.RelaySocket = sockpath.Relay(layout.Root)
	n.forwards = newPortForwards(n.targets.SSH)
	if n.workspaces, err = loadWorkspaces(st, n.publish, layout.Scripts(), n.targets); err != nil {
		st.Close()
		return nil, err
	}
	if n.settings.current, err = st.NodeSettings(); err != nil {
		st.Close()
		return nil, err
	}
	if n.settings.fleet, err = st.FleetConfig(); err != nil {
		st.Close()
		return nil, err
	}
	// The manager reads which agents are off from the store itself.
	if n.sessions, err = session.NewManager(ctx, st, n.publish, n.workspaces, n.attachments, drivers(fs, n.settings.current), order); err != nil {
		n.review.Close()
		st.Close()
		return nil, err
	}
	n.sessions.SetReviewer(n.review)
	n.knowledge = knowledge.NewManager(st, n.workspaces, n.publish, n.sessions.KnownAgents)
	n.sessions.SetKnowledge(sessionKnowledge{n.knowledge})
	// What was uploaded for a message that was never sent is nobody's.
	kept, err := st.Attachments()
	if err == nil {
		err = n.attachments.Sweep(kept, time.Now().Add(-unsentAttachmentAge))
	}
	if err != nil {
		n.sessions.Close()
		n.review.Close()
		st.Close()
		return nil, err
	}
	n.connectors = newConnectors(ctx, key, spki, entries.Bootstrap)
	n.connectors.revoke = n.processes.Revoke
	if n.roster, err = openRoster(st, n.publish, n.sessions, spki, entries.Root, n.connectors); err != nil {
		n.sessions.Close()
		n.review.Close()
		st.Close()
		return nil, err
	}
	n.sessions.SetNodeRoot(layout.Root)
	n.sessions.SetCLIEnv(layout.OrchCLI(), layout.OrchSocket())
	n.applyFleetLocked(nil, n.settings.fleet)
	n.applyPluginsLocked(n.settings.current, n.settings.fleet)
	n.sessions.SetRemoteWatchDeliverer(func(ctx context.Context, targetNodeID, targetSession string, callbacks []*nodev1.WatchCallback) (bool, error) {
		req := orch.WatchDeliverRequest{TargetNode: targetNodeID, TargetSession: targetSession}
		for _, cb := range callbacks {
			req.Callbacks = append(req.Callbacks, orch.WatchCallback{
				NodeID:  cb.NodeId,
				Session: cb.Session,
				Title:   cb.Title,
				Agent:   cb.Agent,
				Outcome: int32(cb.Outcome),
				Note:    cb.Note,
				Detail:  cb.Detail,
			})
		}
		var res orch.WatchDeliverResponse
		if err := n.bridge.Call(ctx, orch.MethodWatchDeliver, req, &res); err != nil {
			return true, err
		}
		return res.Busy, nil
	})
	n.health = newHealthSampler(info.HomeDir)
	n.browser = browser.NewManager(layout.BrowserProfile(), n.attachments, n.publish)
	n.rateLimits = newRateLimits(n.sessions, n.publish)
	n.sessions.SetRateLimits(n.rateLimits)
	n.targetWatch = newTargetWatch(n.workspaces, n.targets)
	return n, nil
}

func (n *Node) publish(ev *nodev1.Event) {
	n.events.Append(func(seq uint64) *nodev1.Event {
		ev.Seq = seq
		return ev
	})
}

// Handler serves the node API.
func (n *Node) Handler() http.Handler {
	server := connect.NewServer()
	nodev1connect.RegisterTargetServiceHandler(server, targetService{n: n, Service: wstarget.Service{Processes: &n.processes}})
	nodev1connect.RegisterSystemServiceHandler(server, systemService{n: n})
	nodev1connect.RegisterAgentServiceHandler(server, agentService{n})
	nodev1connect.RegisterWorkspaceServiceHandler(server, workspaceService{n: n})
	nodev1connect.RegisterSessionServiceHandler(server, sessionService{n: n})
	nodev1connect.RegisterTerminalServiceHandler(server, terminalService{n: n})
	nodev1connect.RegisterPreviewServiceHandler(server, previewService{})
	nodev1connect.RegisterPortServiceHandler(server, portService{n: n})
	nodev1connect.RegisterBrowserServiceHandler(server, browserService{n: n})
	nodev1connect.RegisterEventServiceHandler(server, eventService{n})
	nodev1connect.RegisterFileServiceHandler(server, fileService{n: n})
	nodev1connect.RegisterReviewServiceHandler(server, reviewService{n: n})
	nodev1connect.RegisterGitServiceHandler(server, gitService{n: n})
	nodev1connect.RegisterUsageServiceHandler(server, usageService{n: n})
	nodev1connect.RegisterKnowledgeServiceHandler(server, knowledgeService{n: n})
	mux := http.NewServeMux()
	// Most messages, like events and terminal output, are a few bytes, which
	// gzip would only delay.
	connecthttp.Mount(mux, server, connecthttp.WithCompressMinBytes(1<<10))
	mux.Handle("GET /raw", rawHandler{n})
	mux.Handle("POST /raw", uploadRawHandler{n})
	mux.Handle("GET /internal/transfer/export", exportTransferHandler{n})
	mux.Handle("POST /internal/transfer/import", importTransferHandler{n})
	mux.Handle("GET /media", mediaHandler{})
	mux.Handle("POST /attachments", n.attachments.UploadHandler())
	mux.Handle("GET /attachments/{id}", n.attachments.ServeHandler())
	mux.HandleFunc("GET /internal/connect-status", func(w http.ResponseWriter, r *http.Request) {
		if !isOwner(r.Context()) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(n.connectors.snapshot())
	})
	return mux
}

// OrchHandler serves only the agent orchestration endpoints on <root>/orch/s.sock.
func (n *Node) OrchHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /internal/orch/{method}", orchHandler{n})
	return mux
}

// OrchToken mints a session-scoped orchestration token for OrchHandler.
func (n *Node) OrchToken(sessionName string, hopCount int) string {
	return n.sessions.IssueToken(sessionName, hopCount)
}

// Close stops every agent process and terminal and closes the store.
func (n *Node) Close() error {
	n.processes.Close()
	n.plugins.close()
	n.browser.Close()
	n.health.Close()
	n.terminals.Close()
	n.sessions.Close()
	n.rateLimits.Close()
	n.review.Close()
	n.forwards.Close()
	n.targetWatch.Close()
	n.targets.Close()
	return n.store.Close()
}

func (n *Node) excludedPortPIDs() map[int]bool {
	out := map[int]bool{os.Getpid(): true}
	for _, pid := range n.browser.PIDs() {
		out[pid] = true
	}
	for _, pid := range n.forwards.pids() {
		out[pid] = true
	}
	return out
}

func nodeInfo() (*nodev1.NodeInfo, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	build, err := buildid.Of(exe)
	if err != nil {
		return nil, err
	}
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	hostname, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	static := readStaticInfo()
	return &nodev1.NodeInfo{
		NodeTargets: wstarget.Supported(),
		Version:     version.Version,
		Hostname:    hostname,
		Os:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		HomeDir:     filepath.ToSlash(home),
		StartTime:   timestamppb.Now(),
		Build:       build,
		User:        u.Username,
		Kernel:      static.Kernel,
		OsName:      static.OSName,
		CpuModel:    static.CPUModel,
		CpuCores:    static.CPUCores,
	}, nil
}
