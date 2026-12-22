// Package hub is the central service on the always-on machine: it serves
// the web UI and the public API and drives every node.
package hub

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/proto"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/hub/auth"
	"github.com/kheesu/tether/server/hub/nodes"
	"github.com/kheesu/tether/server/hub/sshx"
	"github.com/kheesu/tether/server/hub/store"
	"github.com/kheesu/tether/server/hub/webui"
	"github.com/kheesu/tether/server/internal/buildid"
	"github.com/kheesu/tether/server/internal/eventlog"
	"github.com/kheesu/tether/server/internal/nodeauth"
	"github.com/kheesu/tether/server/internal/sysproc"
	"github.com/kheesu/tether/server/internal/version"

	"github.com/kheesu/tether/server/internal/l10n"
)

const (
	// The entry's own events kept for clients that reconnect: an hour's, as
	// nodes keep theirs. Nodes' events stay on the nodes.
	eventMaxBytes = 4 << 20
	eventMaxAge   = time.Hour
	// Clients take 25 seconds without an event for a dead stream, which
	// leaves room for one heartbeat arriving late.
	heartbeatInterval = 10 * time.Second
)

type Config struct {
	// DataDir holds the hub's database, identity key, admin socket and ssh
	// control sockets. One hub at a time owns it.
	DataDir string
	// Origins are the web origins, like "https://code.example.com", that
	// browsers may use passkeys from.
	Origins []string
	// Origin is the first origin the owner configured, which the entry's
	// member of the roster carries; empty when there is none.
	Origin string
	// Local is how the hub runs the node on its own machine.
	Local nodes.LocalDialer
	// NoLocalNode disables registering or launching the local node.
	NoLocalNode bool
	// Dist holds the node program for the platforms of ssh and WSL nodes.
	Dist nodes.Dist
	// RemoteDir is where ssh and WSL nodes keep the node program and state.
	RemoteDir string
	// SSHConfig replaces ~/.ssh/config when set.
	SSHConfig string
}

type Hub struct {
	relay             *http.Server
	cfg               Config
	ctx               context.Context
	lock              *os.File
	store             *store.Store
	auth              *auth.Auth
	roster            *entryRoster
	enrollment        *enrollmentManager
	ssh               *sshx.Client
	events            *eventlog.Log[*hubv1.Event]
	nodes             *nodes.Registry
	localInstanceHash string
	// localNode is the id of the node on the hub's own machine, empty with
	// Config.NoLocalNode.
	localNode string
}

// New opens the hub's state and connects to every node until ctx ends.
func New(ctx context.Context, cfg Config) (*Hub, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(cfg.DataDir, "hub.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	locked, err := sysproc.LockExclusive(lock)
	if err != nil {
		lock.Close()
		return nil, err
	}
	if !locked {
		lock.Close()
		return nil, fmt.Errorf("another hub uses %s", cfg.DataDir)
	}
	// Who finds the lock held learns the holder here: on Windows the locked
	// byte of hub.lock cannot be read.
	if err := os.WriteFile(filepath.Join(cfg.DataDir, "hub.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		lock.Close()
		return nil, err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "hub.db"))
	if err != nil {
		return nil, err
	}
	h := &Hub{
		cfg:    cfg,
		ctx:    ctx,
		lock:   lock,
		store:  st,
		ssh:    &sshx.Client{ConfigFile: cfg.SSHConfig, ControlDir: filepath.Join(cfg.DataDir, "ssh")},
		events: eventlog.New(eventMaxBytes, eventMaxAge, func(ev *hubv1.Event) int { return proto.Size(ev) }),
	}
	if h.auth, err = auth.New(filepath.Join(cfg.DataDir, "identity.pem"), st, cfg.Origins, h.publish); err != nil {
		return nil, err
	}
	var originHosts []string
	for _, origin := range cfg.Origins {
		u, err := url.Parse(origin)
		if err != nil {
			return nil, err
		}
		originHosts = append(originHosts, u.Host)
	}
	h.nodes = nodes.NewRegistry(h.publish, originHosts)
	h.nodes.SetBridgeHandler(h.handleBridgeCall)
	h.enrollment = newEnrollmentManager(h)
	h.auth.SetCodeReserved(h.enrollment.HasCode)
	if h.roster, err = newEntryRoster(h, h.auth.Key()); err != nil {
		return nil, err
	}
	h.auth.SetRoster(h.roster)
	h.nodes.SetRosterHooks(nodes.RosterHooks{
		Online: func(n *hubv1.Node) {
			h.roster.nodeOnline(n)
			h.syncFleetConfigToNode(n)
		},
		Changed: h.roster.sync,
	})
	h.nodes.SetEntry(h.roster.entry)
	if !cfg.NoLocalNode {
		hostname, err := os.Hostname()
		if err != nil {
			return nil, err
		}
		localRoot := cfg.Local.Root
		if localRoot == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, fmt.Errorf("resolve local node root: %w", err)
			}
			localRoot = filepath.Join(home, ".tether", "node")
		}
		if h.localInstanceHash, err = nodeauth.InstanceHash(hostname, localRoot); err != nil {
			return nil, fmt.Errorf("compute local node instance hash: %w", err)
		}
		if h.localNode, err = h.localNodeID(hostname); err != nil {
			return nil, err
		}
		// Only the root entry's local node was "local" before it was named like
		// the others (decentralization-spec S7.4); entries that joined later
		// must not rename "local" to their own machine.
		if bytes.Equal(h.roster.root, h.auth.PublicKeySPKI()) {
			h.nodes.SetRenamed(map[string]string{"local": h.localNode})
		}
		if runtime.GOOS != "windows" {
			if err := h.startRelay(localRoot); err != nil {
				return nil, err
			}
		}
		h.nodes.Add(ctx, h.localNode, hostname, cfg.Local)
	}
	saved, err := st.Nodes()
	if err != nil {
		return nil, err
	}
	for _, n := range saved {
		if n.Kind == store.NodeKindReverse {
			h.addReverseNode(n)
		} else {
			h.addSSHNode(n)
		}
	}
	h.roster.startEntrySync()
	return h, nil
}

// localNodeID returns the id of the node on the hub's own machine: one
// freeID made of the hostname's first label the first time ("Mac-mini" of
// "Mac-mini.local"), kept in the store from then on, as what the nodes
// stored and the clients keep refer to it.
func (h *Hub) localNodeID(hostname string) (string, error) {
	stored, err := h.store.Meta("local_node_id")
	if err != nil {
		return "", err
	}
	if stored != nil {
		return string(stored), nil
	}
	id, err := h.freeID(shortHostname(hostname), "")
	if err != nil {
		return "", err
	}
	return id, h.store.SetMeta("local_node_id", []byte(id))
}

// Close disconnects every node, ends the ssh master connections and closes
// the store. Node daemons keep running on their machines.
func (h *Hub) Close() error {
	if h.relay != nil {
		h.relay.Close()
	}
	h.nodes.Close()
	saved, err := h.store.Nodes()
	if err != nil {
		return err
	}
	for _, n := range saved {
		if n.SSHHost != "" {
			h.ssh.CloseMaster(n.SSHHost)
		}
	}
	defer h.lock.Close()
	return h.store.Close()
}

// AdminSocket is the path of the owner's socket: whoever can open it, which
// the data directory's permissions limit to the hub's user, manages devices.
func AdminSocket(dataDir string) string { return filepath.Join(dataDir, "admin.sock") }

// ListenAdmin listens on the admin socket.
func (h *Hub) ListenAdmin() (net.Listener, error) {
	path := AdminSocket(h.cfg.DataDir)
	// The data directory's lock makes a socket file left behind stale.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return net.Listen("unix", path)
}

func (h *Hub) remoteDialer(n store.Node) *nodes.RemoteDialer {
	return &nodes.RemoteDialer{SSH: h.ssh, Host: n.SSHHost, Distro: n.WSLDistro, RemoteDir: h.cfg.RemoteDir, Dist: h.cfg.Dist}
}

func (h *Hub) addSSHNode(n store.Node) *hubv1.Node {
	return h.nodes.AddWithMeta(h.ctx, n.ID, n.Title, h.remoteDialer(n), nodes.NodeMeta{
		LastSeen: n.LastSeen,
		OnSeen: func(t time.Time) {
			if err := h.store.UpdateNodeLastSeen(n.ID, t); err != nil {
				slog.Warn("record node last_seen", "node", n.ID, "err", err)
			}
		},
	})
}

func (h *Hub) expectedNodeBuild(goos, goarch string) (build, ver, path string, root bool) {
	root = bytes.Equal(h.roster.root, h.auth.PublicKeySPKI())
	if h.cfg.Dist.Dir != "" {
		if bin, err := h.cfg.Dist.For(goos, goarch); err == nil {
			b, err := buildid.Of(bin)
			if err != nil {
				slog.Warn("hash dist node binary", "bin", bin, "err", err)
				return "", "", "", false
			}
			return b, version.Version, bin, root
		} else if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("locate dist node binary", "os", goos, "arch", goarch, "err", err)
		}
	}
	if !h.cfg.NoLocalNode && goos == runtime.GOOS && goarch == runtime.GOARCH && h.cfg.Local.Bin != "" {
		b, err := buildid.Of(h.cfg.Local.Bin)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("hash local node binary", "bin", h.cfg.Local.Bin, "err", err)
			}
			return "", "", "", false
		}
		return b, version.Version, h.cfg.Local.Bin, root
	}
	return "", "", "", false
}

// publish appends one of the entry's own events: a node's state or removal,
// pairings or enrollments.
func (h *Hub) publish(ev *hubv1.Event) {
	h.events.Append(func(seq uint64) *hubv1.Event {
		ev.Seq = seq
		return ev
	})
}

// Handler serves the hub API, every node's API under /nodes/{node}/,
// /nodes-connect for reverse nodes and the web UI. Everything except
// AuthService, NodeEnrollmentService, EntryService, /nodes-connect and the
// web UI needs a signed-in device.
func (h *Hub) Handler() http.Handler {
	server := connect.NewServer()
	hubv1connect.RegisterAuthServiceHandler(server, h.auth.AuthService())
	hubv1connect.RegisterDeviceServiceHandler(server, h.auth.DeviceService())
	hubv1connect.RegisterNodeServiceHandler(server, nodeService{h: h})
	hubv1connect.RegisterEventServiceHandler(server, eventService{h})
	hubv1connect.RegisterOrchestrationServiceHandler(server, orchService{h})
	hubv1connect.RegisterUsageServiceHandler(server, usageService{h})
	hubv1connect.RegisterFleetServiceHandler(server, fleetService{h})

	// Keep the enrollment cap except on reconnect, which carries signed roster statements.
	enrollServer := connect.NewServer()
	hubv1connect.RegisterNodeEnrollmentServiceHandler(enrollServer, nodeEnrollmentService{m: h.enrollment})

	entryServer := connect.NewServer()
	hubv1connect.RegisterEntryServiceHandler(entryServer, entryService{h: h})

	passwordServer := connect.NewServer()
	hubv1connect.RegisterPasswordTOTPServiceHandler(passwordServer, h.auth.PasswordTOTPService())

	mux := http.NewServeMux()
	// Most events are a few bytes, which gzip would only delay.
	connecthttp.Mount(mux, server, connecthttp.WithCompressMinBytes(1<<10))
	connecthttp.Mount(mux, enrollServer,
		connecthttp.WithReadMaxBytes(enrollmentReadMaxBytes),
		connecthttp.WithConditionalOptions(func(spec connect.Spec) []connecthttp.Option {
			if spec.Procedure == hubv1connect.NodeEnrollmentServiceStartNodeConnectProcedure {
				return []connecthttp.Option{connecthttp.WithReadMaxBytes(entrySyncReadMaxBytes)}
			}
			return nil
		}),
	)
	connecthttp.Mount(mux, entryServer, connecthttp.WithReadMaxBytes(entrySyncReadMaxBytes))
	connecthttp.Mount(mux, passwordServer, connecthttp.WithReadMaxBytes(8<<10))
	mux.HandleFunc("GET /nodes-connect", h.enrollment.HandleNodeConnect)
	mux.Handle("/nodes/", h.nodes)
	mux.Handle("/", webui.Handler())
	return h.auth.Wrap(mux, public)
}

func public(path string) bool {
	if strings.HasPrefix(path, "/"+hubv1connect.AuthServiceName+"/") ||
		strings.HasPrefix(path, "/"+hubv1connect.PasswordTOTPServiceName+"/") ||
		strings.HasPrefix(path, "/"+hubv1connect.NodeEnrollmentServiceName+"/") ||
		strings.HasPrefix(path, "/"+hubv1connect.EntryServiceName+"/") ||
		path == "/nodes-connect" {
		return true
	}
	return !strings.HasPrefix(path, "/tether.") && !strings.HasPrefix(path, "/nodes/")
}

// AdminHandler serves DeviceService and NodeService to the owner on the admin socket.
func (h *Hub) AdminHandler() http.Handler {
	server := connect.NewServer()
	hubv1connect.RegisterDeviceServiceHandler(server, h.auth.AdminDeviceService(h.cfg.Origin))
	hubv1connect.RegisterNodeServiceHandler(server, nodeService{h: h, admin: true})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	return mux
}

type nodeService struct {
	h     *Hub
	admin bool
}

func (s nodeService) ListNodes(ctx context.Context, _ *hubv1.ListNodesRequest) (*hubv1.ListNodesResponse, error) {
	return &hubv1.ListNodesResponse{Nodes: s.h.nodes.List()}, nil
}

func (s nodeService) ListSshHosts(ctx context.Context, _ *hubv1.ListSshHostsRequest) (*hubv1.ListSshHostsResponse, error) {
	path := s.h.cfg.SSHConfig
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, ".ssh", "config")
	}
	hosts, err := sshx.ConfigHosts(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	res := &hubv1.ListSshHostsResponse{}
	for _, host := range hosts {
		res.Hosts = append(res.Hosts, &hubv1.SshHost{Alias: host.Alias, Hostname: host.HostName, User: host.User, Port: host.Port})
	}
	return res, nil
}

// sshHost accepts config aliases and [user@]host destinations; anything
// starting with "-" would reach ssh as an option.
var sshHost = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.@:\-]*$`)

// wslDistro is a name WSL gives a distribution. It also passes through
// cmd.exe and PowerShell unquoted, as the command lines to ssh nodes on
// Windows need.
var wslDistro = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// hubOS is the system the hub runs on: only one on Windows has WSL.
var hubOS = runtime.GOOS

func (s nodeService) AddNode(ctx context.Context, req *hubv1.AddNodeRequest) (*hubv1.AddNodeResponse, error) {
	switch {
	case req.SshHost == "" && req.WslDistro == "":
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Needs an ssh target or a WSL distribution"))
	case req.SshHost != "" && !sshHost.MatchString(req.SshHost):
		return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("%q isn't an ssh target"), req.SshHost)
	case req.WslDistro != "" && !wslDistro.MatchString(req.WslDistro):
		return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("%q isn't a WSL distribution name; names contain only letters, digits and ._-"), req.WslDistro)
	case req.SshHost == "" && hubOS != "windows":
		return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("The hub isn't on Windows, so this machine has no WSL; to use a WSL distribution on another Windows machine, give its ssh target"))
	}
	id, err := s.h.freeID(req.SshHost, req.WslDistro)
	if err != nil {
		return nil, err
	}
	n := store.Node{
		ID:        id,
		Title:     cmp.Or(strings.TrimSpace(req.Title), nodeTitle(req.SshHost, req.WslDistro)),
		Kind:      store.NodeKindSSH,
		SSHHost:   req.SshHost,
		WSLDistro: req.WslDistro,
	}
	if err := s.h.store.AddNode(n); err != nil {
		return nil, err
	}
	return &hubv1.AddNodeResponse{Node: s.h.addSSHNode(n)}, nil
}

// nodeTitle names a node for people, e.g. "win-pc · WSL Ubuntu".
func nodeTitle(host, distro string) string {
	switch {
	case distro == "":
		return host
	case host == "":
		return "WSL " + distro
	}
	return host + " · WSL " + distro
}

func (s nodeService) RemoveNode(ctx context.Context, req *hubv1.RemoveNodeRequest) (*hubv1.RemoveNodeResponse, error) {
	id, ok := strings.CutPrefix(req.Name, "nodes/")
	if !ok {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a node name", req.Name)
	}
	if id == s.h.localNode {
		return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("The local node can't be removed"))
	}
	// An ssh node that never reported its key is not on the roster.
	if s.h.roster.Current().FindID(rosterv1.Role_ROLE_NODE, id) == nil {
		return &hubv1.RemoveNodeResponse{}, s.h.dropNode(id)
	}
	return &hubv1.RemoveNodeResponse{}, s.h.roster.Remove(rosterv1.Role_ROLE_NODE, id)
}

// dropNode disconnects a node, forgets it and deletes its transport settings.
func (h *Hub) dropNode(id string) error {
	h.enrollment.ClearNodeChallenges(id)
	if err := h.nodes.Remove(id); err != nil {
		return err
	}
	return h.store.DeleteNode(id)
}

func (s nodeService) ListNodeEnrollments(ctx context.Context, _ *hubv1.ListNodeEnrollmentsRequest) (*hubv1.ListNodeEnrollmentsResponse, error) {
	return &hubv1.ListNodeEnrollmentsResponse{Enrollments: s.h.enrollment.List(s.admin)}, nil
}

func (s nodeService) DecideNodeEnrollment(ctx context.Context, req *hubv1.DecideNodeEnrollmentRequest) (*hubv1.DecideNodeEnrollmentResponse, error) {
	node, err := s.h.enrollment.Decide(req.Enrollment, req.Code, req.Approve)
	if err != nil {
		return nil, err
	}
	return &hubv1.DecideNodeEnrollmentResponse{Node: node}, nil
}

var slugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// freeID derives a node id from an ssh destination and WSL distribution,
// e.g. "root@vps-hk" → "vps-hk", "win-pc" and "Ubuntu" → "win-pc-ubuntu",
// "" and "Ubuntu" → "wsl-ubuntu". It checks the live registry, the roster's
// nodes and the persisted store so an ID is never collided across restarts
// or races.
func (h *Hub) freeID(host, distro string) (string, error) {
	if _, after, ok := strings.Cut(host, "@"); ok {
		host = after
	}
	name := host
	switch {
	case distro != "" && host == "":
		name = "wsl-" + distro
	case distro != "":
		name = host + "-" + distro
	}
	base := strings.Trim(slugUnsafe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if base == "" {
		base = "node"
	}
	id := base
	for i := 2; ; i++ {
		if !h.nodes.Has(id) && h.roster.Current().FindID(rosterv1.Role_ROLE_NODE, id) == nil {
			inStore, err := h.store.HasNode(id)
			if err != nil {
				return "", err
			}
			if !inStore {
				return id, nil
			}
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
}
