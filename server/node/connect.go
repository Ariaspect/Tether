package node

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/coder/websocket"
	"golang.org/x/net/http2"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/internal/nodeauth"
	"github.com/kheesu/tether/server/internal/roster"

	"github.com/kheesu/tether/server/internal/l10n"
	wstarget "github.com/kheesu/tether/server/node/target"
)

const (
	defaultPingInterval   = 30 * time.Second
	defaultPingTimeout    = 10 * time.Second
	defaultMinBackoff     = time.Second
	defaultMaxBackoff     = 30 * time.Second
	defaultStableAfter    = 60 * time.Second
	innerTLSHandshakeWait = 15 * time.Second
	// revokedBackoff is how long a connector waits once its entry says it
	// does not know the node (decentralization-spec S9.2): the node may be
	// removed there, or the entry may not hold the roster admitting it yet.
	// It also waits as long when the entry reaches the node over its owner
	// channel, until that link stops the connector.
	revokedBackoff = 5 * time.Minute
)

// ConnectState is the lifecycle state of a reverse node's outbound connection.
type ConnectState string

const (
	ConnectStateDisconnected ConnectState = "DISCONNECTED"
	ConnectStateHandshaking  ConnectState = "HANDSHAKING"
	ConnectStateConnected    ConnectState = "CONNECTED"
	ConnectStateRevoked      ConnectState = "REVOKED"
)

// ReverseConnector maintains an outbound WebSocket carrying an inner pinned-key
// TLS 1.3 mutual tunnel and h2c to one entry.
type ReverseConnector struct {
	// Origin is where the entry is reached.
	Origin string
	// EntryKey is the entry's identity key, SPKI DER, which the handshake
	// pins.
	EntryKey []byte
	// NodeID is the id the node connects under.
	NodeID string
	Key    *ecdsa.PrivateKey
	// Statements returns the roster statements the node holds, sent on
	// StartNodeConnect so an entry can learn of a node another entry admitted.
	Statements   func() []*rosterv1.Signed
	HTTPClient   *http.Client
	PingInterval time.Duration
	PingTimeout  time.Duration
	MinBackoff   time.Duration
	MaxBackoff   time.Duration
	StableAfter  time.Duration
	OnState      func(ConnectState, error)
}

var (
	errRevoked      = errors.New(l10n.T("The entry refused the reverse connection: this node isn't in its roster (it may have been removed, or the entry hasn't synced this node's join yet). Retrying in 5 minutes"))
	errOwnerChannel = errors.New(l10n.T("The entry manages this node directly through its own machine or SSH, so no reverse connection is needed; checking again in 5 minutes"))
)

// Run connects to the entry and serves handler over inner mTLS + h2c until
// ctx ends, reconnecting with backoff, and with a longer one while the entry
// says it does not know the node.
func (c *ReverseConnector) Run(ctx context.Context, handler http.Handler) {
	hubPub, err := nodeauth.ParseP256PublicKey(c.EntryKey)
	if err != nil {
		c.setState(ConnectStateRevoked, fmt.Errorf(l10n.T("Invalid entry public key: %w"), err))
		return
	}
	nodeCert, err := nodeauth.SelfSignedCert(c.Key, "tether-node")
	if err != nil {
		c.setState(ConnectStateDisconnected, fmt.Errorf(l10n.T("Couldn't generate the node's TLS certificate: %w"), err))
		return
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	pingInterval := c.PingInterval
	if pingInterval <= 0 {
		pingInterval = defaultPingInterval
	}
	pingTimeout := c.PingTimeout
	if pingTimeout <= 0 {
		pingTimeout = defaultPingTimeout
	}
	minBackoff := c.MinBackoff
	if minBackoff <= 0 {
		minBackoff = defaultMinBackoff
	}
	maxBackoff := c.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultMaxBackoff
	}
	stableAfter := c.StableAfter
	if stableAfter <= 0 {
		stableAfter = defaultStableAfter
	}

	enrollClient := hubv1connect.NewNodeEnrollmentServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpClient, c.Origin)),
	)
	wsURL := wsConnectURL(c.Origin)
	h2 := &http2.Server{}

	backoff := minBackoff
	for ctx.Err() == nil {
		connectedAt, err := c.connectOnce(ctx, enrollClient, httpClient, wsURL, hubPub, nodeCert, h2, handler, pingInterval, pingTimeout)
		if ctx.Err() != nil {
			c.setState(ConnectStateDisconnected, nil)
			return
		}
		if !connectedAt.IsZero() && time.Since(connectedAt) >= stableAfter {
			backoff = minBackoff
		}
		delay := jitter(backoff)
		state, level, msg := ConnectStateDisconnected, slog.LevelWarn, "reverse connection ended; reconnecting"
		switch {
		case errors.Is(err, errRevoked):
			state, delay = ConnectStateRevoked, revokedBackoff
		case errors.Is(err, errOwnerChannel):
			level, msg, delay = slog.LevelInfo, "entry reaches this node over its owner channel; no reverse connection needed", revokedBackoff
		}
		c.setState(state, err)
		slog.Log(ctx, level, msg, "node", c.NodeID, "hub", c.Origin, "err", err, "retry_in", delay.Round(time.Millisecond))
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (c *ReverseConnector) connectOnce(
	ctx context.Context,
	enrollClient hubv1connect.NodeEnrollmentServiceClient,
	httpClient *http.Client,
	wsURL string,
	hubPub *ecdsa.PublicKey,
	nodeCert tls.Certificate,
	h2 *http2.Server,
	handler http.Handler,
	pingInterval, pingTimeout time.Duration,
) (connectedAt time.Time, err error) {
	c.setState(ConnectStateHandshaking, nil)

	var stmts []*rosterv1.Signed
	if c.Statements != nil {
		stmts = c.Statements()
	}
	clientNonce := nodeauth.RandomBytes(32)
	startRes, err := enrollClient.StartNodeConnect(ctx, &hubv1.StartNodeConnectRequest{
		NodeId:      c.NodeID,
		ClientNonce: clientNonce,
		Statements:  stmts,
	})
	if err != nil {
		// Only CodeNotFound from StartNodeConnect is an explicit hub-confirmed
		// revocation, and CodeFailedPrecondition says the entry reaches the
		// node over its owner channel. Proxy/WAF 403s (PermissionDenied), 5xx,
		// and network errors are transient and retried with backoff.
		switch connect.CodeOf(err) {
		case connect.CodeNotFound:
			return time.Time{}, fmt.Errorf("%w (%v)", errRevoked, err)
		case connect.CodeFailedPrecondition:
			return time.Time{}, errOwnerChannel
		}
		return time.Time{}, err
	}

	if !nodeauth.Verify(hubPub, nodeauth.ConnectHubMessage(startRes.ConnectId, clientNonce, startRes.Challenge), startRes.HubSignature) {
		return time.Time{}, errors.New(l10n.T("The hub's identity signature didn't verify; refusing to connect (possible man-in-the-middle, or the hub's key changed)"))
	}

	nodeMsg := nodeauth.ConnectNodeMessage(c.NodeID, startRes.ConnectId, startRes.Challenge, c.EntryKey)
	nodeSig, err := nodeauth.Sign(c.Key, nodeMsg)
	if err != nil {
		return time.Time{}, err
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, 20*time.Second)
	ws, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: httpClient,
		HTTPHeader: http.Header{
			nodeauth.HeaderConnectID:     {startRes.ConnectId},
			nodeauth.HeaderNodeSignature: {nodeauth.B64(nodeSig)},
		},
	})
	dialCancel()
	if err != nil {
		// Enter REVOKED strictly when the hub confirms revocation via
		// X-Tether-Revoked: 1. Expired challenges (409), proxy/WAF 403s, and
		// 5xx errors stay retryable.
		if resp != nil && resp.StatusCode == http.StatusForbidden && resp.Header.Get(nodeauth.HeaderRevoked) == "1" {
			return time.Time{}, fmt.Errorf("%w (HTTP %d)", errRevoked, resp.StatusCode)
		}
		return time.Time{}, err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)

	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()

	// Bind the pinned hub and node keys cryptographically to the WebSocket byte
	// stream via TLS 1.3 mutual authentication before serving any HTTP/2 frames.
	rawConn := newActivityConn(websocket.NetConn(connCtx, ws, websocket.MessageBinary))
	tlsConn := tls.Client(rawConn, nodeauth.ClientTLSConfig(nodeCert, c.EntryKey))
	hsCtx, hsCancel := context.WithTimeout(connCtx, innerTLSHandshakeWait)
	hsErr := tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	if hsErr != nil {
		_ = tlsConn.Close()
		return time.Time{}, fmt.Errorf(l10n.T("Mutual TLS check on the reverse channel failed (possible man-in-the-middle): %w"), hsErr)
	}

	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				// Skip probing while bytes are actively arriving from the hub:
				// during large hub->node streams (e.g. InstallBuild over a slow
				// tunnel), WebSocket Pong frames queue behind buffered data
				// frames and can miss pingTimeout even though the link is alive.
				if time.Since(rawConn.lastReadTime()) < pingInterval {
					continue
				}
				pingSent := time.Now()
				pCtx, pCancel := context.WithTimeout(connCtx, pingTimeout)
				pErr := ws.Ping(pCtx)
				pCancel()
				if pErr != nil {
					if errors.Is(pErr, context.DeadlineExceeded) && !rawConn.lastReadTime().Before(pingSent) {
						slog.Debug("reverse websocket pong delayed while receiving data", "node", c.NodeID)
						continue
					}
					slog.Warn("reverse websocket ping failed", "node", c.NodeID, "err", pErr)
					connCancel()
					_ = ws.CloseNow()
					return
				}
			}
		}
	}()

	connectedAt = time.Now()
	c.setState(ConnectStateConnected, nil)
	slog.Info("connected to hub", "node", c.NodeID, "hub", c.Origin)

	h2.ServeConn(tlsConn, &http2.ServeConnOpts{
		Context:    connCtx,
		Handler:    handler,
		BaseConfig: &http.Server{},
	})
	connCancel()
	_ = tlsConn.Close()
	_ = ws.CloseNow()
	<-pingDone
	return connectedAt, errors.New("connection closed")
}

// connectors runs a reverse connector to each entry the node reaches
// (decentralization-spec S9.2): every effective entry of the roster with an
// origin, or before the node holds a roster, the bootstrap entry of
// entries.json. An entry whose control bridge reaches the node over the
// owner socket is skipped while it does, and none runs once the roster
// removes the node.
type connectors struct {
	revoke func(string)
	// ctx ends with the daemon, or by stop once the roster removes the node.
	ctx  context.Context
	stop context.CancelFunc
	key  *ecdsa.PrivateKey
	// self is the node key's SPKI DER.
	self []byte
	boot Bootstrap

	mu sync.Mutex
	// handler serves what entries ask; none runs while it is nil, before
	// start and after wait.
	handler    http.Handler
	roster     *roster.Roster
	statements []*rosterv1.Signed
	// skipped counts each entry's owner socket bridges, by entry key.
	skipped map[string]int
	// running holds the running connectors by entry key.
	running map[string]*entryConnector
	wg      sync.WaitGroup
}

type entryConnector struct {
	target
	cancel  context.CancelFunc
	state   ConnectState
	lastErr string
}

// ConnectorStatus describes one reverse connector's current state.
type ConnectorStatus struct {
	Origin string       `json:"origin"`
	NodeID string       `json:"node_id"`
	State  ConnectState `json:"state"`
	Error  string       `json:"error,omitempty"`
}

func (c *connectors) snapshot() []ConnectorStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ConnectorStatus, 0, len(c.running))
	for _, run := range c.running {
		out = append(out, ConnectorStatus{
			Origin: run.origin,
			NodeID: run.nodeID,
			State:  run.state,
			Error:  run.lastErr,
		})
	}
	return out
}

// target is where the node reaches an entry and the id it connects under.
type target struct{ origin, nodeID string }

func newConnectors(ctx context.Context, key *ecdsa.PrivateKey, self []byte, boot Bootstrap) *connectors {
	ctx, stop := context.WithCancel(ctx)
	return &connectors{ctx: ctx, stop: stop, key: key, self: self, boot: boot, skipped: map[string]int{}, running: map[string]*entryConnector{}}
}

// start runs the connectors, serving handler to the entries.
func (c *connectors) start(handler http.Handler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handler = handler
	c.reconcile()
}

// wait starts no more connectors and waits until the running ones, which
// end with the daemon, have.
func (c *connectors) wait() {
	c.mu.Lock()
	c.handler = nil
	c.mu.Unlock()
	c.wg.Wait()
}

// setRoster has the connectors follow the entries r lists and carry stmts
// on StartNodeConnect.
func (c *connectors) setRoster(r *roster.Roster, stmts []*rosterv1.Signed) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revoke != nil && c.roster != nil && r.Epoch > 0 {
		for key := range c.targets() {
			if r.FindKey(rosterv1.Role_ROLE_ENTRY, []byte(key)) == nil {
				c.revoke(key)
			}
		}
	}
	c.roster = r
	c.statements = stmts
	c.reconcile()
}

func (c *connectors) currentStatements() []*rosterv1.Signed {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statements
}

// skip holds off the connector to the entry with key until the returned
// func is called, while the entry's bridge reaches the node over the owner
// socket.
func (c *connectors) skip(key []byte) (resume func()) {
	k := string(key)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skipped[k]++
	c.reconcile()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.skipped[k]--; c.skipped[k] == 0 {
			delete(c.skipped, k)
		}
		c.reconcile()
	}
}

// reconcile starts and stops connectors to match targets. c.mu is held.
func (c *connectors) reconcile() {
	handler := c.handler
	if handler == nil {
		return
	}
	want := c.targets()
	for k, run := range c.running {
		if want[k] != run.target {
			run.cancel()
			delete(c.running, k)
		}
	}
	for k, t := range want {
		if c.running[k] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(c.ctx)
		ec := &entryConnector{target: t, cancel: cancel, state: ConnectStateDisconnected}
		c.running[k] = ec
		rc := &ReverseConnector{
			Origin:     t.origin,
			EntryKey:   []byte(k),
			NodeID:     t.nodeID,
			Key:        c.key,
			Statements: c.currentStatements,
			OnState: func(st ConnectState, err error) {
				c.mu.Lock()
				if st == ConnectStateRevoked && c.revoke != nil {
					c.revoke(k)
				}
				ec.state = st
				if err != nil {
					ec.lastErr = err.Error()
				} else {
					ec.lastErr = ""
				}
				c.mu.Unlock()
			},
		}
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			rc.Run(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r.WithContext(wstarget.WithEntry(r.Context(), k)))
			}))
		}()
	}
}

// targets returns the entries to connect to, by key. The node connects under
// its id in the roster, or until the roster names it, the one the bootstrap
// entry gave it. c.mu is held.
func (c *connectors) targets() map[string]target {
	id := c.boot.NodeID
	if m := c.roster.FindKey(rosterv1.Role_ROLE_NODE, c.self); m != nil {
		id = m.ID
	}
	if id == "" {
		return nil
	}
	want := make(map[string]target)
	if c.roster.Epoch == 0 {
		want[string(c.boot.PublicKey)] = target{c.boot.Origin, id}
	}
	for _, m := range c.roster.Members(rosterv1.Role_ROLE_ENTRY) {
		origin := m.Proto.Origin
		// An entry migrated without --origin is still reached where the
		// node joined it.
		if origin == "" && bytes.Equal(m.Proto.PublicKey, c.boot.PublicKey) {
			origin = c.boot.Origin
		}
		if origin != "" {
			want[string(m.Proto.PublicKey)] = target{origin, id}
		}
	}
	for k := range c.skipped {
		delete(want, k)
	}
	return want
}

func (c *ReverseConnector) setState(st ConnectState, err error) {
	if c.OnState != nil {
		c.OnState(st, err)
	}
}

func wsConnectURL(origin string) string {
	switch {
	case strings.HasPrefix(origin, "https://"):
		return "wss://" + strings.TrimPrefix(origin, "https://") + "/nodes-connect"
	case strings.HasPrefix(origin, "http://"):
		return "ws://" + strings.TrimPrefix(origin, "http://") + "/nodes-connect"
	default:
		return origin + "/nodes-connect"
	}
}

// jitter applies ±25% random jitter to d.
func jitter(d time.Duration) time.Duration {
	factor := 0.75 + rand.Float64()*0.5
	return time.Duration(float64(d) * factor)
}

// WaitConnected polls the local node daemon over its owner socket until at
// least one reverse connector reaches ConnectStateConnected.
func WaitConnected(ctx context.Context, layout Layout, timeout time.Duration) (ConnectorStatus, error) {
	deadline := time.Now().Add(timeout)
	var lastErr string
	for {
		st, err := queryConnectStatus(ctx, layout)
		if err == nil {
			for _, s := range st {
				if s.State == ConnectStateConnected {
					return s, nil
				}
				if s.State == ConnectStateRevoked {
					return s, errors.New(s.Error)
				}
				if s.Error != "" {
					lastErr = s.Error
				}
			}
		} else {
			lastErr = err.Error()
		}
		if time.Now().After(deadline) {
			if lastErr != "" {
				return ConnectorStatus{}, fmt.Errorf(l10n.T("Timed out waiting for the node to connect back (%s): %s"), timeout, lastErr)
			}
			return ConnectorStatus{}, fmt.Errorf(l10n.T("Timed out waiting for the node to connect back (%s)"), timeout)
		}
		select {
		case <-ctx.Done():
			return ConnectorStatus{}, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func queryConnectStatus(ctx context.Context, layout Layout) ([]ConnectorStatus, error) {
	conn, err := dial(layout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	cc, err := (&http2.Transport{AllowHTTP: true}).NewClientConn(conn)
	if err != nil {
		return nil, err
	}
	defer cc.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/internal/connect-status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: cc, Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out []ConnectorStatus
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// activityConn wraps a net.Conn and records the most recent time bytes were
// read from the peer so the reverse WebSocket keepalive does not tear down a
// link that is actively receiving data.
type activityConn struct {
	net.Conn
	lastRead atomic.Int64
}

func newActivityConn(c net.Conn) *activityConn {
	ac := &activityConn{Conn: c}
	ac.lastRead.Store(time.Now().UnixNano())
	return ac
}

func (c *activityConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.lastRead.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c *activityConn) lastReadTime() time.Time {
	return time.Unix(0, c.lastRead.Load())
}
