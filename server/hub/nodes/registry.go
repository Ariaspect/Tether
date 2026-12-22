package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub/auth"

	"github.com/kheesu/tether/server/internal/l10n"
)

// BridgeHandler handles a cross-node orchestration call sent by a node over
// its OpenControlBridge stream.
type BridgeHandler func(ctx context.Context, fromNodeID, method string, payload []byte) ([]byte, error)

// RosterHooks keep the hub's roster in step with the nodes'
// (decentralization-spec S8.6). Each is called on a goroutine of its own.
type RosterHooks struct {
	// Online is called with a node that came online.
	Online func(*hubv1.Node)
	// Changed is called with the id of a node whose events say its roster
	// changed.
	Changed func(id string)
}

// Registry holds the hub's nodes and proxies their APIs.
type Registry struct {
	publish func(*hubv1.Event)
	// originPatterns are the hosts, besides the request's own, that browsers
	// may open terminal WebSockets from.
	originPatterns []string

	mu     sync.Mutex
	bridge BridgeHandler
	roster RosterHooks
	// entry returns the key and roster id of the entry, which every control
	// bridge hello carries (decentralization-spec S9.3).
	entry func() (key []byte, id string)
	// renamed are the one-time renames of node ids, old to new, that every
	// control bridge hello carries (decentralization-spec S7.4).
	renamed map[string]string
	nodes   map[string]*Node
	order   []string
}

func NewRegistry(publish func(*hubv1.Event), originPatterns []string) *Registry {
	return &Registry{
		publish:        publish,
		originPatterns: originPatterns,
		roster:         RosterHooks{Online: func(*hubv1.Node) {}, Changed: func(string) {}},
		entry:          func() ([]byte, string) { return nil, "" },
		nodes:          make(map[string]*Node),
	}
}

// SetBridgeHandler installs the callback that handles cross-node control calls
// initiated by connected nodes.
func (r *Registry) SetBridgeHandler(fn BridgeHandler) {
	r.mu.Lock()
	r.bridge = fn
	r.mu.Unlock()
}

func (r *Registry) bridgeHandler() BridgeHandler {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bridge
}

// SetRosterHooks installs the hooks that keep the hub's roster in step with
// the nodes'.
func (r *Registry) SetRosterHooks(h RosterHooks) {
	r.mu.Lock()
	r.roster = h
	r.mu.Unlock()
}

func (r *Registry) rosterHooks() RosterHooks {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.roster
}

// SetRenamed sets the renames of node ids, old to new, that the nodes apply
// to what they stored.
func (r *Registry) SetRenamed(renamed map[string]string) {
	r.mu.Lock()
	r.renamed = renamed
	r.mu.Unlock()
}

// Renamed returns the renames of node ids, old to new, carried in control
// bridge hellos.
func (r *Registry) Renamed() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.renamed
}

// SetEntry sets what returns the entry's key, SPKI DER, and its id on the
// roster, from which the nodes learn who opens a control bridge.
func (r *Registry) SetEntry(entry func() (key []byte, id string)) {
	r.mu.Lock()
	r.entry = entry
	r.mu.Unlock()
}

func (r *Registry) entryIdentity() ([]byte, string) {
	r.mu.Lock()
	entry := r.entry
	r.mu.Unlock()
	return entry()
}

// Client returns a Connect client talking to node id over its active h2c link.
func (r *Registry) Client(id string) (*connect.Client, error) {
	hc, err := r.HTTPClient(id)
	if err != nil {
		return nil, err
	}
	return connect.NewClient(connecthttp.NewTransport(hc, "http://node")), nil
}

// HTTPClient returns an *http.Client talking to node id over its active h2c link.
func (r *Registry) HTTPClient(id string) (*http.Client, error) {
	r.mu.Lock()
	n, ok := r.nodes[id]
	r.mu.Unlock()
	if !ok {
		return nil, connect.Errorf(connect.CodeNotFound, l10n.T("Node %q not found"), id)
	}
	if !n.online() {
		return nil, connect.Errorf(connect.CodeUnavailable, l10n.T("%s is offline"), n.title)
	}
	return &http.Client{Transport: n}, nil
}

// NodeMeta carries optional persisted metadata for a node registered with the hub.
type NodeMeta struct {
	KeyFingerprint string
	LastSeen       time.Time
	OnSeen         func(time.Time)
}

// Add registers a node and keeps it connected until ctx ends or the node is removed.
func (r *Registry) Add(ctx context.Context, id, title string, d Dialer) *hubv1.Node {
	return r.AddWithMeta(ctx, id, title, d, NodeMeta{})
}

// AddWithMeta registers a node with persisted metadata and publishes its initial state.
func (r *Registry) AddWithMeta(ctx context.Context, id, title string, d Dialer, meta NodeMeta) *hubv1.Node {
	ctx, cancel := context.WithCancel(ctx)
	initialState := hubv1.NodeState_NODE_STATE_CONNECTING
	if _, isReverse := d.(*ReverseDialer); isReverse {
		initialState = hubv1.NodeState_NODE_STATE_OFFLINE
	}
	n := &Node{
		id:             id,
		title:          title,
		keyFingerprint: meta.KeyFingerprint,
		dialer:         d,
		publish:        r.publish,
		onBridge:       r.bridgeHandler,
		onRoster:       r.rosterHooks,
		renamed:        r.Renamed,
		entry:          r.entryIdentity,
		onSeen:         meta.OnSeen,
		cancel:         cancel,
		done:           make(chan struct{}),
		state:          initialState,
		lastSeen:       meta.LastSeen,
	}
	if n.onSeen == nil {
		n.onSeen = func(time.Time) {}
	}
	n.proxy = newProxy(n)
	r.mu.Lock()
	r.nodes[id] = n
	r.order = append(r.order, id)
	r.mu.Unlock()
	protoNode := n.proto()
	if initialState == hubv1.NodeState_NODE_STATE_OFFLINE {
		// Reverse nodes stay OFFLINE until they dial in, so announce the new
		// node immediately to connected clients.
		r.publish(&hubv1.Event{Kind: &hubv1.Event_Node{Node: &hubv1.NodeChanged{Node: protoNode}}})
	}
	go n.run(ctx)
	return protoNode
}

// AcceptReverse hands an authenticated inbound connection to a registered
// reverse node's ReverseDialer, replacing any prior connection.
func (r *Registry) AcceptReverse(id string, conn net.Conn) error {
	r.mu.Lock()
	n, ok := r.nodes[id]
	r.mu.Unlock()
	if !ok {
		conn.Close()
		return connect.Errorf(connect.CodeNotFound, "nodes/%s not found", id)
	}
	rev, ok := n.dialer.(*ReverseDialer)
	if !ok {
		conn.Close()
		return connect.Errorf(connect.CodeFailedPrecondition, "nodes/%s is not a reverse node", id)
	}
	return rev.Accept(conn)
}

// Has tells whether a node has the id.
func (r *Registry) Has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.nodes[id]
	return ok
}

// Remove disconnects a node and forgets it.
func (r *Registry) Remove(id string) error {
	r.mu.Lock()
	n, ok := r.nodes[id]
	if ok {
		delete(r.nodes, id)
		r.order = slices.DeleteFunc(r.order, func(o string) bool { return o == id })
	}
	r.mu.Unlock()
	if !ok {
		return connect.Errorf(connect.CodeNotFound, "nodes/%s not found", id)
	}
	n.stop()
	r.publish(&hubv1.Event{Kind: &hubv1.Event_NodeRemoved{NodeRemoved: &hubv1.NodeRemoved{Name: n.Name()}}})
	return nil
}

// Close disconnects every node.
func (r *Registry) Close() {
	r.mu.Lock()
	all := make([]*Node, 0, len(r.nodes))
	for _, n := range r.nodes {
		all = append(all, n)
	}
	r.mu.Unlock()
	var wg sync.WaitGroup
	for _, n := range all {
		wg.Go(n.stop)
	}
	wg.Wait()
}

func (r *Registry) List() []*hubv1.Node {
	r.mu.Lock()
	nodes := make([]*Node, 0, len(r.order))
	for _, id := range r.order {
		nodes = append(nodes, r.nodes[id])
	}
	r.mu.Unlock()
	out := make([]*hubv1.Node, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.proto())
	}
	return out
}

const proxyPrefix = "/nodes/"

// ServeHTTP proxies /nodes/{node}/{procedure} to that node's API, unchanged
// but for the path, and bridges terminal WebSockets. Mount it at "/nodes/".
func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	id, procedure, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, proxyPrefix), "/")
	r.mu.Lock()
	n, ok := r.nodes[id]
	r.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no node "+id)
		return
	}
	if isProxyForbidden(procedure) {
		writeError(w, http.StatusForbidden, "permission_denied", "forbidden")
		return
	}
	if "/"+procedure == attachProcedure && strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		n.attachTerminal(w, req, r.originPatterns)
		return
	}
	if "/"+procedure == previewDialProcedure && strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		n.dialPreview(w, req, r.originPatterns)
		return
	}
	if "/"+procedure == browserAttachProcedure && strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		n.attachBrowser(w, req, r.originPatterns)
		return
	}
	n.proxy.ServeHTTP(w, req)
}

func isProxyForbidden(procedure string) bool {
	if strings.HasPrefix(procedure, "internal/") || strings.HasPrefix(procedure, "tether.node.v1.TargetService/") {
		return true
	}
	switch "/" + procedure {
	case nodev1connect.SystemServiceShutdownProcedure,
		nodev1connect.SystemServiceOpenControlBridgeProcedure,
		nodev1connect.SystemServiceSyncRosterProcedure,
		nodev1connect.SystemServiceSyncFleetConfigProcedure,
		nodev1connect.SystemServiceInstallBuildProcedure:
		return true
	}
	return false
}

func newProxy(n *Node) *httputil.ReverseProxy {
	prefix := proxyPrefix + n.id
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "node"
			pr.Out.URL.Path = strings.TrimPrefix(pr.In.URL.Path, prefix)
			pr.Out.URL.RawPath = ""
			pr.Out.Host = "node"
			// Never forward hub device credentials to a node: a compromised
			// node must not learn the owner's Bearer token or session cookie.
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
		},
		ModifyResponse: func(res *http.Response) error {
			// Enforce response isolation at the hub trust boundary so a
			// compromised node cannot set cookies, hand out tickets or run
			// scripts under the hub's origin.
			res.Header.Del("Set-Cookie")
			res.Header.Del(auth.TicketHeader)
			res.Header.Set("X-Content-Type-Options", "nosniff")
			res.Header.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'")
			res.Header.Set("Cross-Origin-Resource-Policy", "same-origin")
			return nil
		},
		Transport:     n,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, ErrOffline) {
				writeError(w, http.StatusServiceUnavailable, "unavailable", n.title+l10n.T(" is offline"))
				return
			}
			writeError(w, http.StatusBadGateway, "unavailable", err.Error())
		},
	}
}

// writeError answers in the Connect protocol's error format.
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message})
}

// TargetAvailable only consults negotiated state. A reverse node may be on
// an older build even when its connection is healthy.
func (r *Registry) TargetAvailable(id string) bool {
	r.mu.Lock()
	n := r.nodes[id]
	r.mu.Unlock()
	if n == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cc != nil && n.info.GetNodeTargets()
}
